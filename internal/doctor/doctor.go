// Package doctor audits the PipeWire stack and proposes snapshot-backed fixes.
//
// Checks are pure functions of an Env (graph, tool availability, processes,
// files), so every check and every fix plan is unit-tested without a live
// daemon. Fixes are state.Actions; the caller runs them through a
// state.Mutator so each repair is preceded by a snapshot.
package doctor

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/Szmelc-INC/pipefire/internal/paths"
	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/state"
	"github.com/Szmelc-INC/pipefire/internal/ui"
	"github.com/Szmelc-INC/pipefire/internal/wp"
)

// Check is the outcome of one audit.
type Check struct {
	ID     string         `json:"id"`
	Title  string         `json:"title"`
	Level  ui.Level       `json:"level"`
	Detail string         `json:"detail,omitempty"`
	Hint   string         `json:"hint,omitempty"`
	FixCmd string         `json:"fix_cmd,omitempty"`
	Fixes  []state.Action `json:"fixes,omitempty"`
}

// Fixable reports whether --fix can repair the check automatically.
func (c Check) Fixable() bool { return len(c.Fixes) > 0 && (c.Level == ui.Warn || c.Level == ui.Fail) }

// Env is everything the checks look at.
type Env struct {
	B        *pw.Backend
	G        *pw.Graph // nil when the graph could not be read
	DumpErr  error
	Top      []pw.TopRow
	Procs    []string // comm names of the user's processes
	Exists   func(path string) bool
	IsSocket func(path string) bool
	// Restart returns actions that restart the named services; nil disables
	// restart-based fixes.
	Restart func(names ...string) []state.Action
	Skip    map[string]bool
	// Rules is the state of PipeFire's routing rules; nil skips the check.
	Rules *RulesInfo
}

// RulesInfo describes the routing rules and their WirePlumber hook.
type RulesInfo struct {
	Rules         []wp.Rule
	Unreadable    []string // rule files that do not parse
	HookInstalled bool
	HookCurrent   bool
	HookForeign   bool // the hook file exists but is not PipeFire's
	// Sync (re)installs the hook; prepared by the caller, run only by --fix.
	Sync []state.Action
}

// Report is a full doctor run.
type Report struct {
	Checks []Check          `json:"checks"`
	Counts map[ui.Level]int `json:"counts"`
}

// Worst returns the most severe level in the report.
func (r Report) Worst() ui.Level {
	switch {
	case r.Counts[ui.Fail] > 0:
		return ui.Fail
	case r.Counts[ui.Warn] > 0:
		return ui.Warn
	}
	return ui.OK
}

// Fixes collects the auto-fix actions of every fixable check, deduplicated
// by command.
func (r Report) Fixes() []state.Action {
	seen := map[string]bool{}
	var out []state.Action
	for _, c := range r.Checks {
		if !c.Fixable() {
			continue
		}
		for _, a := range c.Fixes {
			if seen[a.Cmd] {
				continue
			}
			seen[a.Cmd] = true
			out = append(out, a)
		}
	}
	return out
}

type checkFn func(*Env) []Check

// registry is the ordered list of checks. Ids are stable and can be skipped
// from the config file.
var registry = []struct {
	id string
	fn checkFn
}{
	{"backend", checkBackend},
	{"tools", checkTools},
	{"socket", checkSocket},
	{"daemon", checkDaemon},
	{"session-manager", checkSessionManager},
	{"pulse-bridge", checkPulse},
	{"alsa-bridge", checkALSA},
	{"jack-bridge", checkJACK},
	{"conflicts", checkConflicts},
	{"default-sink", checkDefaultSink},
	{"default-sink-level", checkDefaultLevel},
	{"clock-forced", checkClock},
	{"node-errors", checkNodeErrors},
	{"link-errors", checkLinkErrors},
	{"bluetooth-profile", checkBluetooth},
	{"xruns", checkXruns},
	{"routing-rules", checkRules},
}

// IDs returns every check id in run order.
func IDs() []string {
	out := make([]string, len(registry))
	for i, r := range registry {
		out[i] = r.id
	}
	return out
}

// Run executes every check that is not skipped.
func Run(env *Env) Report {
	if env.Exists == nil {
		env.Exists = func(p string) bool { _, err := os.Stat(p); return err == nil }
	}
	if env.IsSocket == nil {
		env.IsSocket = func(p string) bool {
			fi, err := os.Stat(p)
			return err == nil && fi.Mode()&os.ModeSocket != 0
		}
	}
	rep := Report{Counts: map[ui.Level]int{}}
	for _, r := range registry {
		if env.Skip[r.id] {
			rep.Checks = append(rep.Checks, Check{ID: r.id, Title: r.id, Level: ui.Skip, Detail: "skipped by config"})
			rep.Counts[ui.Skip]++
			continue
		}
		for _, c := range r.fn(env) {
			if c.ID == "" {
				c.ID = r.id
			}
			rep.Checks = append(rep.Checks, c)
			rep.Counts[c.Level]++
		}
	}
	return rep
}

// checkBackend reports how PipeFire talks to PipeWire.
func checkBackend(env *Env) []Check {
	name, detail := env.B.DriverDetail()
	switch {
	case name == "native":
		return []Check{{Title: "Backend", Level: ui.OK, Detail: "native PipeWire protocol · " + detail}}
	case detail != "":
		return []Check{{Title: "Backend", Level: ui.Info,
			Detail: "stock tools; the native protocol is unavailable: " + detail,
			FixCmd: "pipefire doctor --backend native"}}
	}
	return []Check{{Title: "Backend", Level: ui.OK, Detail: "stock tools (pw-dump, pw-link, pw-metadata, wpctl)"}}
}

func checkTools(env *Env) []Check {
	caps := env.B.Capabilities()
	native := env.B.DriverName() == "native"
	var missing []string
	for _, t := range pw.AllTools {
		if caps[t.Name] {
			continue
		}
		// The native driver reads the graph itself; pw-dump is then optional.
		if t.Required && !native {
			return []Check{{
				Title:  "PipeWire tools",
				Level:  ui.Fail,
				Detail: t.Name + " is missing; " + t.Feature + " cannot work",
				FixCmd: pw.InstallHint(t.Name),
			}}
		}
		missing = append(missing, t.Name)
	}
	if len(missing) > 0 {
		return []Check{{
			Title:  "PipeWire tools",
			Level:  ui.Info,
			Detail: "optional tools missing: " + strings.Join(missing, ", ") + " (their features are disabled)",
			FixCmd: pw.InstallHint(missing[0]),
		}}
	}
	return []Check{{Title: "PipeWire tools", Level: ui.OK, Detail: "all tools available"}}
}

func checkSocket(env *Env) []Check {
	p := paths.PipeWireSocket("pipewire-0")
	if env.IsSocket(p) {
		return []Check{{Title: "PipeWire socket", Level: ui.OK, Detail: p}}
	}
	c := Check{
		Title:  "PipeWire socket",
		Level:  ui.Fail,
		Detail: p + " does not exist; no PipeWire server is listening",
		Hint:   "Check XDG_RUNTIME_DIR, then start the daemon.",
		FixCmd: "pipefire restart",
	}
	if env.Restart != nil {
		c.Fixes = env.Restart()
	}
	return []Check{c}
}

func checkDaemon(env *Env) []Check {
	if env.DumpErr != nil {
		d := pw.Translate(env.DumpErr)
		c := Check{Title: "PipeWire daemon", Level: ui.Fail, Detail: d.Summary, Hint: d.Hint, FixCmd: d.Fix}
		if env.Restart != nil && d.Fix == "pipefire restart" {
			c.Fixes = env.Restart()
		}
		return []Check{c}
	}
	g := env.G
	return []Check{{
		Title:  "PipeWire daemon",
		Level:  ui.OK,
		Detail: fmt.Sprintf("v%s, %d Hz, quantum %d, %d nodes", g.Core.Version, g.Core.Rate, g.Core.Quantum, len(g.Nodes)),
	}}
}

func checkSessionManager(env *Env) []Check {
	if env.G == nil {
		return nil
	}
	for _, app := range []string{"WirePlumber", "pipewire-media-session"} {
		if env.G.ClientByApp(app) != nil {
			return []Check{{Title: "Session manager", Level: ui.OK, Detail: app + " is connected"}}
		}
	}
	c := Check{
		Title:  "Session manager",
		Level:  ui.Fail,
		Detail: "no WirePlumber client is connected; nothing links new streams or restores devices",
		FixCmd: "pipefire reload",
	}
	if env.Restart != nil {
		c.Fixes = env.Restart("wireplumber")
	}
	return []Check{c}
}

func checkPulse(env *Env) []Check {
	if env.G == nil {
		return nil
	}
	for _, c := range env.G.Clients {
		if c.ConfigName == "pipewire-pulse.conf" {
			return []Check{{Title: "PulseAudio bridge", Level: ui.OK, Detail: "pipewire-pulse is running"}}
		}
	}
	if env.G.HasModule("libpipewire-module-protocol-pulse") || env.IsSocket(paths.RuntimeDir()+"/pulse/native") {
		return []Check{{Title: "PulseAudio bridge", Level: ui.OK, Detail: "pulse protocol socket present"}}
	}
	c := Check{
		Title:  "PulseAudio bridge",
		Level:  ui.Warn,
		Detail: "pipewire-pulse is not running; PulseAudio apps (browsers, games) have no sound",
	}
	if env.B.R.Has("pipewire-pulse") {
		c.FixCmd = "pipefire restart pipewire-pulse"
		if env.Restart != nil {
			c.Fixes = env.Restart("pipewire-pulse")
		}
	} else {
		c.FixCmd = "install the pipewire-pulse package"
	}
	return []Check{c}
}

var alsaConfigs = []string{
	"/etc/alsa/conf.d/99-pipewire-default.conf",
	"/usr/share/alsa/alsa.conf.d/99-pipewire-default.conf",
	"/usr/share/alsa/alsa.conf.d/50-pipewire.conf",
}

func checkALSA(env *Env) []Check {
	for _, p := range alsaConfigs {
		if env.Exists(p) {
			return []Check{{Title: "ALSA bridge", Level: ui.OK, Detail: "pipewire-alsa routes ALSA apps through PipeWire"}}
		}
	}
	return []Check{{
		Title:  "ALSA bridge",
		Level:  ui.Info,
		Detail: "pipewire-alsa is not installed; raw ALSA apps may grab devices directly",
		FixCmd: "install the pipewire-alsa package",
	}}
}

func checkJACK(env *Env) []Check {
	if env.B.R.Has(pw.ToolJack) {
		return []Check{{Title: "JACK bridge", Level: ui.OK, Detail: "pw-jack available for pro-audio apps"}}
	}
	return []Check{{Title: "JACK bridge", Level: ui.Info, Detail: "pipewire-jack is not installed (only needed for JACK apps)"}}
}

func checkConflicts(env *Env) []Check {
	has := map[string]bool{}
	for _, p := range env.Procs {
		has[p] = true
	}
	var out []Check
	if has["pulseaudio"] {
		out = append(out, Check{
			Title:  "Competing sound server",
			Level:  ui.Fail,
			Detail: "a real PulseAudio daemon is running next to PipeWire and fights for devices",
			Hint:   "Stop it and keep it from auto-spawning (autospawn = no in pulse/client.conf).",
			FixCmd: "pulseaudio --kill",
		})
	}
	if has["jackd"] || has["jackdbus"] {
		out = append(out, Check{
			Title:  "Competing sound server",
			Level:  ui.Warn,
			Detail: "jackd is running and may hold an ALSA device exclusively",
			Hint:   "PipeWire provides JACK itself; run JACK apps with pw-jack instead.",
			FixCmd: "pkill -x jackd",
		})
	}
	if len(out) == 0 {
		return []Check{{Title: "Competing sound server", Level: ui.OK, Detail: "none"}}
	}
	return out
}

func sinks(g *pw.Graph) []*pw.Node {
	var out []*pw.Node
	for _, n := range g.Nodes {
		if n.MediaClass == "Audio/Sink" && n.State != "error" {
			out = append(out, n)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Priority > out[j].Priority })
	return out
}

func checkDefaultSink(env *Env) []Check {
	g := env.G
	if g == nil {
		return nil
	}
	if n := g.DefaultNode("default.audio.sink"); n != nil {
		return []Check{{Title: "Default output", Level: ui.OK, Detail: n.Label()}}
	}
	ss := sinks(g)
	c := Check{Title: "Default output", Level: ui.Warn, Detail: "no default sink is set or it no longer exists"}
	if len(ss) == 0 {
		c.Level = ui.Fail
		c.Detail = "there is no usable output device at all"
		c.Hint = "Check the device profile; a card set to 'off' exposes no sinks."
		c.FixCmd = "pipefire device list"
		return []Check{c}
	}
	best := ss[0]
	id := best.ID
	c.FixCmd = fmt.Sprintf("pipefire default %d", id)
	c.Fixes = []state.Action{{
		Desc: "make " + best.Label() + " the default output",
		Cmd:  fmt.Sprintf("wpctl set-default %d", id),
		Run:  func(ctx context.Context) error { return env.B.SetDefault(ctx, id) },
	}}
	return []Check{c}
}

func checkDefaultLevel(env *Env) []Check {
	if env.G == nil {
		return nil
	}
	n := env.G.DefaultNode("default.audio.sink")
	if n == nil || !n.HasVolume {
		return nil
	}
	id := n.ID
	var out []Check
	if n.Mute {
		out = append(out, Check{
			Title:  "Default output level",
			Level:  ui.Warn,
			Detail: n.Label() + " is muted",
			FixCmd: fmt.Sprintf("pipefire mute %d off", id),
			Fixes: []state.Action{{
				Desc: "unmute " + n.Label(),
				Cmd:  fmt.Sprintf("wpctl set-mute %d 0", id),
				Run:  func(ctx context.Context) error { return env.B.SetMute(ctx, id, false) },
			}},
		})
	}
	if n.Volume < 0.01 {
		out = append(out, Check{
			Title:  "Default output level",
			Level:  ui.Warn,
			Detail: n.Label() + " volume is 0%",
			FixCmd: fmt.Sprintf("pipefire volume %d 30%%", id),
			Fixes: []state.Action{{
				Desc: "set " + n.Label() + " volume to 30%",
				Cmd:  fmt.Sprintf("wpctl set-volume %d 0.300", id),
				Run:  func(ctx context.Context) error { return env.B.SetVolume(ctx, id, 0.3) },
			}},
		})
	}
	if len(out) == 0 {
		return []Check{{Title: "Default output level", Level: ui.OK, Detail: fmt.Sprintf("%s at %.0f%%", n.Label(), n.Volume*100)}}
	}
	return out
}

func checkClock(env *Env) []Check {
	if env.G == nil {
		return nil
	}
	var out []Check
	for _, k := range state.SettingsKeys {
		v, ok := env.G.Meta("settings", k)
		if !ok || v == "0" || v == "" {
			continue
		}
		k := k
		out = append(out, Check{
			Title:  "Clock override",
			Level:  ui.Warn,
			Detail: fmt.Sprintf("%s is pinned to %s; every stream is forced to it", k, v),
			Hint:   "Leftover overrides from a DAW session cause latency or resampling. Skip this check in config if it is intended.",
			FixCmd: "pipefire clock --reset",
			Fixes: []state.Action{{
				Desc: "reset " + k,
				Cmd:  fmt.Sprintf("pw-metadata -n settings 0 %s 0", k),
				Run:  func(ctx context.Context) error { return env.B.SetMetadata(ctx, "settings", 0, k, "0", "") },
			}},
		})
	}
	if len(out) == 0 {
		return []Check{{Title: "Clock override", Level: ui.OK, Detail: "rate and quantum follow the graph"}}
	}
	return out
}

func checkNodeErrors(env *Env) []Check {
	if env.G == nil {
		return nil
	}
	var out []Check
	for _, n := range env.G.Nodes {
		if n.State != "error" {
			continue
		}
		d := pw.Translate(fmt.Errorf("%s", n.Error))
		c := Check{
			Title:  "Node in error",
			Level:  ui.Fail,
			Detail: fmt.Sprintf("%s (%d): %s", n.Label(), n.ID, n.Error),
			Hint:   d.Hint,
		}
		if dev := env.G.Device(n.DeviceID); dev != nil && dev.Profile != nil {
			id, cur := dev.ID, dev.Profile.Index
			off, err := dev.FindProfile("off")
			if err == nil && off.Index != cur {
				offIdx := off.Index
				c.FixCmd = fmt.Sprintf("pipefire device profile %d off && pipefire device profile %d %d", id, id, cur)
				c.Fixes = []state.Action{
					{Desc: "power-cycle profile of " + dev.Label() + " (off)", Cmd: fmt.Sprintf("wpctl set-profile %d %d", id, offIdx),
						Run: func(ctx context.Context) error { return env.B.SetProfile(ctx, id, offIdx) }},
					{Desc: "power-cycle profile of " + dev.Label() + " (back on)", Cmd: fmt.Sprintf("wpctl set-profile %d %d", id, cur),
						Run: func(ctx context.Context) error { return env.B.SetProfile(ctx, id, cur) }},
				}
			}
		} else if c.FixCmd == "" {
			c.FixCmd = d.Fix
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return []Check{{Title: "Node health", Level: ui.OK, Detail: "no node is in error"}}
	}
	return out
}

func checkLinkErrors(env *Env) []Check {
	if env.G == nil {
		return nil
	}
	var out []Check
	for _, l := range env.G.Links {
		if l.State != "error" {
			continue
		}
		id := l.ID
		on, in := env.G.Node(l.OutNode), env.G.Node(l.InNode)
		label := fmt.Sprintf("link %d", id)
		if on != nil && in != nil {
			label = fmt.Sprintf("%s → %s", on.Label(), in.Label())
		}
		out = append(out, Check{
			Title:  "Broken link",
			Level:  ui.Warn,
			Detail: fmt.Sprintf("%s failed: %s", label, l.Error),
			Hint:   "The ports could not agree on a format. Removing the dead link lets the session manager relink.",
			FixCmd: fmt.Sprintf("pipefire unlink --id %d", id),
			Fixes: []state.Action{{
				Desc: "remove broken link " + label,
				Cmd:  fmt.Sprintf("pw-link -d %d", id),
				Run:  func(ctx context.Context) error { return env.B.Unlink(ctx, id) },
			}},
		})
	}
	if len(out) == 0 {
		return []Check{{Title: "Link health", Level: ui.OK, Detail: fmt.Sprintf("%d links, none failed", len(env.G.Links))}}
	}
	return out
}

func isHeadsetProfile(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "headset") || strings.Contains(n, "hfp") || strings.Contains(n, "hsp")
}

func checkBluetooth(env *Env) []Check {
	g := env.G
	if g == nil {
		return nil
	}
	var out []Check
	for _, d := range g.Devices {
		if d.API != "bluez5" || d.Profile == nil {
			continue
		}
		if !isHeadsetProfile(d.Profile.Name) {
			continue
		}
		micInUse := false
		for _, n := range g.Nodes {
			if n.DeviceID != d.ID || n.Kind() != "source" {
				continue
			}
			for _, l := range g.Links {
				if l.OutNode == n.ID && l.State != "error" {
					micInUse = true
				}
			}
		}
		if micInUse {
			out = append(out, Check{Title: "Bluetooth profile", Level: ui.Info, Detail: d.Label() + " is in headset mode for an active call"})
			continue
		}
		best := pw.BestProfile(d, func(p pw.Profile) bool { return strings.HasPrefix(p.Name, "a2dp") })
		c := Check{
			Title:  "Bluetooth profile",
			Level:  ui.Warn,
			Detail: fmt.Sprintf("%s is stuck in %s (low-quality headset mode) with no app using its microphone", d.Label(), d.Profile.Name),
		}
		if best != nil {
			id, idx := d.ID, best.Index
			c.FixCmd = fmt.Sprintf("pipefire device profile %d %s", id, best.Name)
			c.Fixes = []state.Action{{
				Desc: fmt.Sprintf("switch %s to %s", d.Label(), best.Name),
				Cmd:  fmt.Sprintf("wpctl set-profile %d %d", id, idx),
				Run:  func(ctx context.Context) error { return env.B.SetProfile(ctx, id, idx) },
			}}
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return []Check{{Title: "Bluetooth profile", Level: ui.OK, Detail: "no Bluetooth device stuck in headset mode"}}
	}
	return out
}

func checkXruns(env *Env) []Check {
	if len(env.Top) == 0 {
		return []Check{{Title: "Xruns / DSP load", Level: ui.Skip, Detail: "no pw-top sample"}}
	}
	var xr, hot []string
	maxQ := 0
	for _, r := range env.Top {
		if r.Errors > 0 {
			xr = append(xr, fmt.Sprintf("%s (%d)", r.Name, r.Errors))
		}
		if r.BusyQ > 0.8 {
			hot = append(hot, fmt.Sprintf("%s (%.0f%%)", r.Name, r.BusyQ*100))
		}
		if r.Quantum > maxQ {
			maxQ = r.Quantum
		}
	}
	var out []Check
	if len(xr) > 0 {
		next := 1024
		if maxQ > 0 && maxQ < 8192 {
			next = maxQ * 2
		}
		out = append(out, Check{
			Title:  "Xruns",
			Level:  ui.Warn,
			Detail: "nodes reported xruns: " + strings.Join(xr, ", "),
			Hint:   "A larger quantum trades latency for stability.",
			FixCmd: fmt.Sprintf("pipefire clock --quantum %d", next),
		})
	}
	if len(hot) > 0 {
		out = append(out, Check{
			Title:  "DSP load",
			Level:  ui.Warn,
			Detail: "nodes busy for most of the cycle: " + strings.Join(hot, ", "),
			FixCmd: "pipefire top",
		})
	}
	if len(out) == 0 {
		return []Check{{Title: "Xruns / DSP load", Level: ui.OK, Detail: "no xruns, DSP load normal"}}
	}
	return out
}

// UserProcs returns the comm names of processes owned by the current user.
func UserProcs() []string {
	des, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	uid := os.Getuid()
	var out []string
	for _, de := range des {
		if de.Name()[0] < '0' || de.Name()[0] > '9' {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		if st, ok := statUID(info); ok && st != uid {
			continue
		}
		b, err := os.ReadFile("/proc/" + de.Name() + "/comm")
		if err == nil {
			out = append(out, strings.TrimSpace(string(b)))
		}
	}
	return out
}

// checkRules audits PipeFire's routing rules and their WirePlumber hook.
func checkRules(env *Env) []Check {
	ri := env.Rules
	if ri == nil || (len(ri.Rules) == 0 && len(ri.Unreadable) == 0 && !ri.HookInstalled) {
		return nil
	}
	const title = "Routing rules"
	var out []Check
	switch {
	case ri.HookForeign:
		out = append(out, Check{Title: title, Level: ui.Warn,
			Detail: "the routing hook file exists but was not written by PipeFire; rules are not applied",
			Hint:   "move wireplumber.conf.d/" + wp.HookFile + " away", FixCmd: "pipefire rule sync --apply"})
	case len(ri.Rules) == 0 && len(ri.Unreadable) == 0:
		out = append(out, Check{Title: title, Level: ui.Info,
			Detail: "the routing hook is installed but there are no rules", FixCmd: "pipefire rule sync --apply"})
	case !ri.HookInstalled || !ri.HookCurrent:
		what := "missing"
		if ri.HookInstalled {
			what = "outdated"
		}
		c := Check{Title: title, Level: ui.Warn,
			Detail: fmt.Sprintf("%d rule(s) but the WirePlumber hook is %s; they are not applied", len(ri.Rules), what),
			FixCmd: "pipefire rule sync --apply"}
		if len(ri.Sync) > 0 {
			c.Fixes = append(c.Fixes, ri.Sync...)
			if env.Restart != nil {
				c.Fixes = append(c.Fixes, env.Restart("wireplumber")...)
			}
		}
		out = append(out, c)
	default:
		out = append(out, Check{Title: title, Level: ui.OK, Detail: fmt.Sprintf("%d rule(s), hook current", len(ri.Rules))})
	}
	if len(ri.Unreadable) > 0 {
		out = append(out, Check{Title: title, Level: ui.Warn,
			Detail: "unreadable rule files (ignored by PipeFire, still loaded by WirePlumber): " + strings.Join(ri.Unreadable, ", "),
			Hint:   "fix or move them; `pipefire rule list` shows the error"})
	}
	if env.G != nil {
		var absent []string
		for _, r := range ri.Rules {
			if env.G.NodeByName(r.Target) == nil {
				absent = append(absent, r.Name+" → "+r.Target)
			}
		}
		if len(absent) > 0 {
			out = append(out, Check{Title: title, Level: ui.Info,
				Detail: "targets not in the graph (rules skipped until they appear): " + strings.Join(absent, ", ")})
		}
	}
	return out
}
