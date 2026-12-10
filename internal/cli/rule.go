package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/pipefire/internal/doctor"
	"github.com/Szmelc-INC/pipefire/internal/paths"
	"github.com/Szmelc-INC/pipefire/internal/plugin"
	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/state"
	"github.com/Szmelc-INC/pipefire/internal/ui"
	"github.com/Szmelc-INC/pipefire/internal/virt"
	"github.com/Szmelc-INC/pipefire/internal/wp"
)

// changeJSON is the --json result of rule and plugin changes.
type changeJSON struct {
	Op     string            `json:"op"`
	DryRun bool              `json:"dry_run"`
	Rule   *wp.Rule          `json:"rule,omitempty"`
	Plugin *plugin.Installed `json:"plugin,omitempty"`
	Review map[string]string `json:"review,omitempty"` // file -> content shown before --yes
	// NeedsConfirmation: nothing was installed; re-run with --yes.
	NeedsConfirmation bool         `json:"needs_confirmation,omitempty"`
	Path              string       `json:"path,omitempty"`
	Content           string       `json:"content,omitempty"`
	Validated         bool         `json:"validated"`
	Planned           []string     `json:"planned"`
	Done              bool         `json:"done"`
	Backups           []string     `json:"backups,omitempty"`
	Notes             []string     `json:"notes,omitempty"`
	Restart           *restartJSON `json:"restart,omitempty"`
	Reverted          bool         `json:"reverted,omitempty"`
	Error             string       `json:"error,omitempty"`
}

// hookStatus describes the installed routing hook.
type hookStatus struct {
	Installed bool   `json:"installed"`
	Current   bool   `json:"current"`
	Script    string `json:"script"`
	ScriptOK  bool   `json:"script_ok"`
	Error     string `json:"error,omitempty"`
}

func ruleScriptPath() string {
	return filepath.Join(paths.WirePlumberUserDir(), wp.ScriptDir, wp.ScriptName)
}

func ruleHookPath() string { return filepath.Join(paths.WirePlumberDropInDir(), wp.HookFile) }

// scanRules reads the managed rule fragments.
func scanRules() ([]wp.Entry, error) {
	dir := paths.WirePlumberDropInDir()
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, e := range ents {
		n := e.Name()
		if e.Type().IsRegular() && strings.HasPrefix(n, wp.RulePrefix) && strings.HasSuffix(n, ".conf") {
			b, err := os.ReadFile(filepath.Join(dir, n))
			if err != nil {
				return nil, err
			}
			files[n] = b
		}
	}
	return wp.Scan(dir, files), nil
}

// readableRules returns the parsed rules in load order.
func readableRules(ents []wp.Entry) []wp.Rule {
	var out []wp.Rule
	for _, e := range ents {
		if e.Rule != nil {
			out = append(out, *e.Rule)
		}
	}
	return out
}

// inspectHook reports whether the hook fragment and script are installed and
// match this binary's copy.
func inspectHook() hookStatus {
	st := hookStatus{Script: ruleScriptPath()}
	if b, err := os.ReadFile(st.Script); err == nil {
		st.ScriptOK = bytes.Equal(b, wp.RouteScript)
	}
	data, err := os.ReadFile(ruleHookPath())
	if errors.Is(err, os.ErrNotExist) {
		return st
	}
	if err != nil {
		st.Error = err.Error()
		return st
	}
	st.Installed = true
	h, err := wp.ParseHook(data)
	if err != nil {
		st.Error = err.Error()
		return st
	}
	want, _ := wp.RenderHook(st.Script)
	st.Current = h.Sum == wp.ScriptSum() && h.Script == st.Script && bytes.Equal(data, want) && st.ScriptOK
	return st
}

// hookActions installs or refreshes the script and its loader fragment. It
// refuses to overwrite a foreign file that happens to use the hook's name.
func (a *App) hookActions() ([]state.Action, error) {
	st := inspectHook()
	if st.Installed && st.Error != "" {
		return nil, &pw.Diagnosis{Summary: ruleHookPath() + " exists but is not PipeFire's (" + st.Error + ")",
			Fix: "move it away, then run the command again"}
	}
	var acts []state.Action
	script := st.Script
	if !st.ScriptOK {
		acts = append(acts, state.Action{Desc: "install the routing hook script", Cmd: "write " + script,
			Run: func(context.Context) error { return paths.WriteFile(script, wp.RouteScript, 0o644) }})
	}
	if !st.Current {
		content, err := wp.RenderHook(script)
		if err != nil {
			return nil, err
		}
		hp := ruleHookPath()
		acts = append(acts, state.Action{Desc: "register the hook with WirePlumber", Cmd: "write " + hp,
			Run: func(context.Context) error { return paths.WriteFile(hp, content, 0o644) }})
	}
	return acts, nil
}

// unhookActions moves the hook fragment (only if it is PipeFire's) and the
// script (PipeFire's own directory) to the backup directory.
func (a *App) unhookActions(out *changeJSON) []state.Action {
	st := inspectHook()
	var targets []string
	if st.Installed && st.Error == "" {
		targets = append(targets, ruleHookPath())
	}
	if _, err := os.Lstat(st.Script); err == nil {
		targets = append(targets, st.Script)
	}
	var acts []state.Action
	for _, p := range targets {
		p, dst := p, a.trashPath(p, "")
		out.Backups = append(out.Backups, dst)
		acts = append(acts, state.Action{Desc: "remove " + filepath.Base(p) + " (backed up)", Cmd: "mv " + p + " " + dst,
			Run: func(context.Context) error { return paths.Move(p, dst) }})
	}
	return acts
}

// rulesInfo collects the rule state for the doctor (nil when unreadable).
func (a *App) rulesInfo() *doctor.RulesInfo {
	ents, err := scanRules()
	if err != nil {
		return nil
	}
	st := inspectHook()
	ri := &doctor.RulesInfo{
		Rules:         allRules(ents),
		HookInstalled: st.Installed,
		HookCurrent:   st.Current,
		HookForeign:   st.Installed && st.Error != "",
	}
	for _, e := range ents {
		if e.Rule == nil {
			ri.Unreadable = append(ri.Unreadable, filepath.Base(e.Path))
		}
	}
	if !ri.HookForeign {
		ri.Sync, _ = a.hookActions()
	}
	return ri
}

// checkWirePlumber refuses versions older than 0.5 (different hook API).
func (a *App) checkWirePlumber(ctx context.Context, notes *[]string) error {
	if !a.Runner.Has("wireplumber") {
		*notes = append(*notes, "wireplumber is not installed; the rule is written but nothing applies it")
		return nil
	}
	cctx, cancel := a.ctx(ctx)
	defer cancel()
	o, err := a.Runner.Run(cctx, "wireplumber", "--version")
	maj, minor, ok := wp.ParseVersion(string(o))
	switch {
	case err != nil || !ok:
		*notes = append(*notes, "could not read the WirePlumber version; rules need 0.5 or newer")
	case !wp.Supported(maj, minor):
		return &pw.Diagnosis{Summary: fmt.Sprintf("WirePlumber %d.%d is too old for routing rules", maj, minor),
			Hint: "rules are WirePlumber 0.5 event hooks", Fix: "upgrade wireplumber to 0.5 or newer"}
	}
	return nil
}

func (a *App) ruleCmd() *cobra.Command {
	c := &cobra.Command{
		Use:     "rule",
		Aliases: []string{"rules"},
		Short:   "Persistent routing rules (a WirePlumber hook): send matching streams to a node",
		Long: "A rule sends every stream whose properties match to a fixed node, now and after every\n" +
			"restart. PipeFire installs one Lua hook into WirePlumber 0.5 and writes one fragment per\n" +
			"rule to $XDG_CONFIG_HOME/wireplumber/wireplumber.conf.d/61-pipefire-rule-NN-<name>.conf.\n\n" +
			"Order: an app's own target and a stream you moved by hand (WirePlumber remembers it)\n" +
			"win over rules; among rules the lowest priority, then the name, wins; a rule whose\n" +
			"target is missing is skipped and the default device is used. Changes apply when\n" +
			"WirePlumber restarts (--apply restarts only WirePlumber; audio keeps running).",
	}
	c.AddCommand(a.ruleAddCmd(), a.ruleListCmd(), a.ruleShowCmd(), a.ruleRemoveCmd(), a.ruleTestCmd(), a.ruleSyncCmd())
	return c
}

type ruleOpts struct {
	to, app, binary, role, class, node string
	match                              []string
	prio                               int
	replace, dry, apply                bool
}

func (o ruleOpts) matchMap() (map[string]string, error) {
	m := map[string]string{}
	set := func(k, v string) error {
		if _, dup := m[k]; dup {
			return fmt.Errorf("%s is matched twice", k)
		}
		m[k] = wp.GlobValue(v)
		return nil
	}
	for _, kv := range [][2]string{
		{"application.name", o.app}, {"application.process.binary", o.binary},
		{"media.role", o.role}, {"media.class", o.class}, {"node.name", o.node},
	} {
		if kv[1] != "" {
			if err := set(kv[0], kv[1]); err != nil {
				return nil, err
			}
		}
	}
	for _, s := range o.match {
		k, v, ok := strings.Cut(s, "=")
		if !ok || k == "" || v == "" {
			return nil, fmt.Errorf("--match %q: use key=value (value: exact, a glob with * or ?, or ~regex)", s)
		}
		if err := set(strings.TrimSpace(k), v); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func (a *App) ruleAddCmd() *cobra.Command {
	var o ruleOpts
	c := &cobra.Command{
		Use:   "add <name>",
		Short: "Add a rule: route streams matching the given properties to --to",
		Long: "Matches are ANDed. A value is exact, a glob (* and ?, whole value), or ~regex.\n" +
			"--to takes a node id, name or description and stores its node.name; a node that is\n" +
			"not there yet (an unplugged headset) is fine, the rule applies when it appears.",
		Example: `pipefire rule add music --app Spotify --to alsa_output.usb-dac.analog-stereo
pipefire rule add browsers --binary 'firefox*' --to Headphones --priority 10
pipefire rule add calls --role Communication --to headset --apply
pipefire rule add obs --match 'node.name=~^OBS' --to stream-mix --dry-run`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return a.addRule(cmd, args[0], o) },
	}
	f := c.Flags()
	f.StringVar(&o.to, "to", "", "target node (id, node.name or description); required")
	f.StringVar(&o.app, "app", "", "match application.name")
	f.StringVar(&o.binary, "binary", "", "match application.process.binary")
	f.StringVar(&o.role, "role", "", "match media.role (Music, Movie, Communication, …)")
	f.StringVar(&o.class, "class", "", "match media.class (Stream/Output/Audio, Stream/Input/Audio)")
	f.StringVar(&o.node, "node", "", "match the stream's node.name")
	f.StringArrayVar(&o.match, "match", nil, "match any property: key=value (repeatable)")
	f.IntVarP(&o.prio, "priority", "p", wp.DefaultPriority, "0-99; lower is tried first")
	f.BoolVar(&o.replace, "replace", false, "overwrite an existing rule with this name (the old file is backed up)")
	f.BoolVarP(&o.dry, "dry-run", "n", false, "print the fragment and the plan without writing anything")
	f.BoolVar(&o.apply, "apply", false, "restart WirePlumber now so the rule takes effect (audio keeps playing)")
	_ = c.MarkFlagRequired("to")
	_ = c.RegisterFlagCompletionFunc("to", a.completeNodes)
	_ = c.RegisterFlagCompletionFunc("class", cobra.FixedCompletions(
		[]string{"Stream/Output/Audio", "Stream/Input/Audio", "Stream/Output/Video", "Stream/Input/Video"}, cobra.ShellCompDirectiveNoFileComp))
	_ = c.RegisterFlagCompletionFunc("role", cobra.FixedCompletions(
		[]string{"Music", "Movie", "Game", "Communication", "Notification", "Alert", "Phone", "Accessibility", "Production"}, cobra.ShellCompDirectiveNoFileComp))
	return c
}

func (a *App) addRule(cmd *cobra.Command, name string, o ruleOpts) error {
	out := &changeJSON{Op: "add", DryRun: o.dry}
	m, err := o.matchMap()
	if err != nil {
		return err
	}
	if err := virt.ValidName(name); err != nil {
		return err
	}
	r := wp.Rule{Name: name, Priority: o.prio, Match: m}
	if o.to == "" || strings.HasPrefix(o.to, "@") {
		return &pw.Diagnosis{Summary: "--to needs a concrete node",
			Hint: "streams already follow the default device; a rule pins them elsewhere", Fix: "pipefire graph"}
	}
	g, gerr := a.graph(cmd)
	if gerr != nil {
		g = nil
		out.Notes = append(out.Notes, "graph not readable ("+pw.Translate(gerr).Summary+"); --to is used as a node.name")
	}
	var cls string
	if r.Target, cls, err = resolveTarget(g, o.to, &out.Notes); err != nil {
		return fmt.Errorf("--to: %w", err)
	}
	if strings.HasPrefix(cls, "Stream/") {
		out.Notes = append(out.Notes, fmt.Sprintf("%s is an application stream, not a device; rules usually target sinks or sources", r.Target))
	}
	if err := r.Validate(); err != nil {
		return err
	}
	if err := a.checkWirePlumber(cmd.Context(), &out.Notes); err != nil {
		return err
	}
	out.Rule = &r
	out.Path = filepath.Join(paths.WirePlumberDropInDir(), wp.FileName(r))

	ents, err := scanRules()
	if err != nil {
		return err
	}
	var prev string
	for _, e := range ents {
		base := filepath.Base(e.Path)
		if e.Rule == nil {
			if base == wp.FileName(r) {
				return fmt.Errorf("%s exists but is not readable as a PipeFire rule (%s); move it away first", e.Path, e.Err)
			}
			continue
		}
		if e.Rule.Name != r.Name {
			continue
		}
		if !o.replace {
			return &pw.Diagnosis{Summary: fmt.Sprintf("rule %q already exists", r.Name),
				Hint: e.Rule.MatchText() + " → " + e.Rule.Target, Fix: "pipefire rule add " + r.Name + " --replace …"}
		}
		prev = e.Path
	}

	content, err := wp.Render(r)
	if err != nil {
		return err
	}
	out.Content = string(content)
	if err := a.checkConf(cmd.Context(), wp.FileName(r), content); err != nil {
		return err
	}
	out.Validated = a.Runner.Has(toolConfig)
	if !out.Validated {
		out.Notes = append(out.Notes, toolConfig+" not installed; the fragment was not syntax-checked")
	}

	var acts []state.Action
	var backup string
	if prev != "" {
		backup = a.trashPath(prev, "")
		out.Backups = append(out.Backups, backup)
		acts = append(acts, state.Action{Desc: "back up the current rule", Cmd: "mv " + prev + " " + backup,
			Run: func(context.Context) error { return paths.Move(prev, backup) }})
	}
	hook, err := a.hookActions()
	if err != nil {
		return err
	}
	acts = append(acts, hook...)
	desc := fmt.Sprintf("write rule %s: %s → %s", r.Name, r.MatchText(), r.Target)
	acts = append(acts, state.Action{Desc: desc, Cmd: "write " + out.Path,
		Run: func(context.Context) error { return paths.WriteFile(out.Path, content, 0o644) }})
	return a.runRule(cmd, out, acts, o.apply, func() error {
		q := a.trashPath(out.Path, ".broken")
		if err := paths.Move(out.Path, q); err != nil {
			return err
		}
		out.Notes = append(out.Notes, "new rule moved to "+q)
		if backup != "" {
			return paths.Move(backup, prev)
		}
		return nil
	})
}

// runRule runs a rule change; --apply restarts WirePlumber only.
func (a *App) runRule(cmd *cobra.Command, out *changeJSON, acts []state.Action, apply bool, revert func() error) error {
	return a.runChange(cmd, out, acts, apply, revert, false)
}

// runChange prints the plan (dry run) or runs the file actions, then the
// optional restart: WirePlumber only, or the whole stack when stack is set
// (PipeWire drop-ins changed). revert undoes the change when the stack does
// not come back with it.
func (a *App) runChange(cmd *cobra.Command, out *changeJSON, acts []state.Action, apply bool, revert func() error, stack bool) error {
	what, svc, how := "WirePlumber", []string{"wireplumber"}, "pipefire reload --no-restore"
	if stack {
		what, svc, how = "the PipeWire stack", nil, "pipefire restart"
	}
	for _, x := range acts {
		out.Planned = append(out.Planned, x.Desc)
	}
	if apply && len(acts) > 0 {
		out.Planned = append(out.Planned, "restart "+what)
	}
	finish := func(err error) error {
		if err != nil && out.Error == "" {
			out.Error = err.Error()
		}
		if a.JSON {
			if e := a.emitJSON(out); e != nil {
				return e
			}
			if err != nil {
				return exitError{1}
			}
			return nil
		}
		return err
	}
	if out.DryRun {
		if !a.JSON {
			a.printNotes(out.Notes)
			if out.Content != "" {
				ui.Section(a.Out, out.Path)
				for _, l := range strings.Split(strings.TrimRight(out.Content, "\n"), "\n") {
					a.printf("  %s\n", ui.S.Muted.Render(l))
				}
			}
			a.reportResult(&state.Result{DryRun: true, Planned: acts})
			if apply && len(acts) > 0 && stack {
				a.printf("  %s\n", ui.S.Muted.Render("then: restart the PipeWire stack (streams drop briefly) and re-create links"))
			} else if apply && len(acts) > 0 {
				a.printf("  %s\n", ui.S.Muted.Render("then: restart WirePlumber (streams are re-routed, audio keeps running)"))
			}
		}
		return finish(nil)
	}
	for _, x := range acts {
		if err := x.Run(cmd.Context()); err != nil {
			return finish(fmt.Errorf("%s: %w", x.Desc, err))
		}
		if !a.JSON {
			a.printf("%s %s\n", ui.Glyph(ui.OK), x.Desc)
		}
	}
	out.Done = true
	if !a.JSON {
		a.printNotes(out.Notes)
		for _, b := range out.Backups {
			a.printf("  %s\n", ui.S.Muted.Render("backed up to "+b))
		}
		if len(acts) == 0 {
			a.printf("%s nothing to change\n", ui.Glyph(ui.OK))
		}
	}
	if len(acts) == 0 {
		return finish(nil)
	}
	if !apply {
		if !a.JSON {
			a.printf("  %s %s\n", ui.S.Muted.Render("takes effect after restarting "+what+":"), ui.S.Accent.Render(how))
		}
		return finish(nil)
	}
	// A WirePlumber-only restart does not re-create old links: they would pin
	// streams to their previous targets and defeat rules. A full restart
	// restores links, minus the streams rules route (see doRestart).
	r, err := a.doRestart(cmd, svc, false, false, !stack)
	out.Restart = r
	if err != nil && stack && revert != nil {
		if _, gerr := a.graph(cmd); gerr != nil {
			err = nil // the daemon is down: fall through to the revert below
		}
	}
	if err != nil {
		return finish(err)
	}
	alive, known := a.wirePlumberAlive(cmd)
	if stack {
		if _, gerr := a.graph(cmd); gerr != nil {
			alive, known = false, true
		}
	}
	if alive || !known {
		if !known {
			out.Notes = append(out.Notes, "could not confirm that WirePlumber is running; check `pipefire services`")
		}
		return finish(nil)
	}
	if revert == nil {
		return finish(&pw.Diagnosis{Summary: what + " is not running after the restart", Fix: "pipefire doctor"})
	}
	if rerr := revert(); rerr != nil {
		return finish(fmt.Errorf("%s did not come back; undoing the change also failed: %v", what, rerr))
	}
	out.Reverted = true
	if !a.JSON {
		a.printf("%s %s did not start with the change; it was moved aside, restarting again\n", ui.Glyph(ui.Warn), what)
	}
	if rerr := a.Init.ResetFailed(cmd.Context()); rerr != nil {
		out.Notes = append(out.Notes, "systemctl reset-failed: "+pw.Translate(rerr).Summary)
	}
	if r2, err2 := a.doRestart(cmd, svc, false, false, !stack); err2 != nil {
		if r2 != nil {
			out.Restart = r2
		}
		return finish(fmt.Errorf("%s still down after reverting the change: %w", what, err2))
	}
	return finish(fmt.Errorf("the change was reverted because %s would not start with it", what))
}

// wirePlumberAlive waits briefly, then reports whether WirePlumber runs.
// Under systemd only "active" counts: a unit that crashes on a fragment sits
// in "activating" between automatic restarts, so that state is re-checked
// once and then treated as down. known is false when the state is unreadable.
func (a *App) wirePlumberAlive(cmd *cobra.Command) (alive, known bool) {
	for try := 0; try < 2; try++ {
		if a.Init.Sleep != nil {
			a.Init.Sleep(1500 * time.Millisecond)
		}
		ctx, cancel := a.ctx(cmd.Context())
		_, sts, err := a.Init.Inspect(ctx)
		cancel()
		if err != nil {
			return false, false
		}
		for _, s := range sts {
			if s.Name != "wireplumber" {
				continue
			}
			switch {
			case s.Unit == "active":
				return true, true
			case s.Unit == "activating":
				// crash loop or slow start: look once more
			case s.Unit == "failed":
				return false, true
			default:
				return s.Running, true // not run by systemd: the process decides
			}
		}
	}
	return false, true
}

// findRule returns the rule and its file for name.
func findRule(name string) (*wp.Rule, string, []wp.Entry, error) {
	ents, err := scanRules()
	if err != nil {
		return nil, "", nil, err
	}
	for _, e := range ents {
		if e.Rule != nil && e.Rule.Name == name {
			return e.Rule, e.Path, ents, nil
		}
	}
	return nil, "", ents, &pw.Diagnosis{Summary: fmt.Sprintf("no PipeFire rule named %q", name), Fix: "pipefire rule list"}
}

func ruleNames(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ents, _ := scanRules()
	var out []string
	for _, r := range readableRules(ents) {
		out = append(out, r.Name+"\t"+r.MatchText()+" → "+r.Target)
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// streams returns the graph's application stream nodes.
func streams(g *pw.Graph) []*pw.Node {
	var out []*pw.Node
	for _, n := range g.Nodes {
		if strings.HasPrefix(n.MediaClass, "Stream/") {
			out = append(out, n)
		}
	}
	return out
}

// ruleLinkable reports whether the node called name can take stream s, by
// direction, as the hook's direction/canLink check does: playback streams go
// to sinks (or capture streams), capture streams to sources (or to a sink's
// monitor when stream.capture.sink is set).
func ruleLinkable(g *pw.Graph, s *pw.Node) func(string) bool {
	return func(name string) bool {
		t := g.NodeByName(name)
		if t == nil {
			return false
		}
		c := t.MediaClass
		if strings.HasPrefix(s.MediaClass, "Stream/Output") {
			return strings.Contains(c, "Sink") || strings.Contains(c, "Duplex") || strings.HasPrefix(c, "Stream/Input")
		}
		if strings.Contains(c, "Source") || strings.Contains(c, "Duplex") || strings.HasPrefix(c, "Stream/Output") {
			return true
		}
		return strings.Contains(c, "Sink") && s.Props["stream.capture.sink"] == "true"
	}
}

// Rule decisions for one stream, as the hook makes them.
const (
	decRouted   = "routed"     // a rule wins
	decOwn      = "own target" // the stream names its own target; rules are skipped
	decNoTarget = "no target"  // rules match, but no target is there or fits the direction
	decDefault  = "default"    // no rule matches
)

// decide mirrors the hook for stream s.
func decide(g *pw.Graph, rules []wp.Rule, s *pw.Node) (status string, win *wp.Rule, matched []wp.Rule) {
	win, matched = wp.Pick(rules, s.Props, ruleLinkable(g, s))
	switch {
	case s.Props["target.object"] != "" || s.Props["node.target"] != "":
		return decOwn, nil, matched
	case win != nil:
		return decRouted, win, matched
	case len(matched) > 0:
		return decNoTarget, nil, matched
	}
	return decDefault, nil, matched
}

// ruleRoutedStreams returns the node.names of streams a rule wins for in g.
func ruleRoutedStreams(g *pw.Graph) map[string]bool {
	ents, err := scanRules()
	rules := allRules(ents)
	if err != nil || len(rules) == 0 || g == nil {
		return nil
	}
	out := map[string]bool{}
	for _, s := range streams(g) {
		if st, _, _ := decide(g, rules, s); st == decRouted && s.Name != "" {
			out[s.Name] = true
		}
	}
	return out
}

// exceptStreams returns a copy of snap that knows nothing about the named
// nodes, so a link restore neither re-creates their old links nor removes
// the links WirePlumber made for them (routing rules own those streams).
func exceptStreams(snap *state.Snapshot, names map[string]bool) *state.Snapshot {
	if len(names) == 0 {
		return snap
	}
	c := *snap
	c.Nodes = make(map[string]int, len(snap.Nodes))
	for k, v := range snap.Nodes {
		if !names[k] {
			c.Nodes[k] = v
		}
	}
	c.Links = nil
	for _, l := range snap.Links {
		if !names[l.OutNode] && !names[l.InNode] {
			c.Links = append(c.Links, l)
		}
	}
	return &c
}

func (a *App) ruleListCmd() *cobra.Command {
	return &cobra.Command{
		Use: "list", Aliases: []string{"ls"}, Args: cobra.NoArgs,
		Short: "Rules in load order, whether their target exists and which streams they route",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ents, err := scanRules()
			if err != nil {
				return err
			}
			hook := inspectHook()
			g, gerr := a.graph(cmd)
			type row struct {
				wp.Entry
				TargetLive *bool    `json:"target_live,omitempty"`
				Streams    []string `json:"streams"`
			}
			rows := []row{}
			won := map[string][]string{}
			if gerr == nil {
				rules := allRules(ents)
				for _, s := range streams(g) {
					if st, w, _ := decide(g, rules, s); st == decRouted {
						won[w.Name] = append(won[w.Name], s.Label())
					}
				}
			}
			addRow := func(e wp.Entry) {
				r := row{Entry: e, Streams: []string{}}
				if e.Rule != nil && gerr == nil {
					live := g.NodeByName(e.Rule.Target) != nil
					r.TargetLive = &live
					if s := won[e.Rule.Name]; s != nil {
						r.Streams = s
					}
				}
				rows = append(rows, r)
			}
			for _, e := range ents {
				addRow(e)
			}
			// Plugin rules load after the user's (62- after 61-).
			if pst, err := loadPlugins(); err == nil {
				for _, pr := range pst.EnabledRules() {
					pr := pr
					pn, _, _ := strings.Cut(pr.Name, "/")
					addRow(wp.Entry{Path: filepath.Join(paths.WirePlumberDropInDir(), plugin.FragmentName(pn)), Rule: &pr})
				}
			}
			if a.JSON {
				return a.emitJSON(map[string]any{"hook": hook, "rules": rows})
			}
			if len(rows) == 0 {
				a.printf("%s no rules yet · try %s\n", ui.Glyph(ui.Info), ui.S.Accent.Render("pipefire rule add <name> --app <app> --to <node>"))
				if hook.Installed {
					a.printf("  %s %s\n", ui.S.Muted.Render("the hook is still installed:"), ui.S.Accent.Render("pipefire rule sync"))
				}
				return nil
			}
			t := ui.Table{Headers: []string{"PRIO", "NAME", "MATCH", "TARGET", "ROUTES"}, Indent: 2}
			for _, r := range rows {
				if r.Rule == nil {
					t.Rows = append(t.Rows, []string{"?", filepath.Base(r.Path), ui.S.Danger.Render("unreadable"), r.Err, ""})
					continue
				}
				tgt := r.Rule.Target
				switch {
				case r.TargetLive == nil:
				case *r.TargetLive:
					tgt = ui.S.Accent.Render(tgt)
				default:
					tgt = ui.S.Silver.Render(tgt + " (absent)")
				}
				routes := ui.S.Muted.Render("-")
				if len(r.Streams) > 0 {
					routes = strings.Join(r.Streams, ", ")
				}
				t.Rows = append(t.Rows, []string{fmt.Sprintf("%02d", r.Rule.Priority), r.Rule.Name, r.Rule.MatchText(), tgt, routes})
			}
			ui.Section(a.Out, fmt.Sprintf("Routing rules (%d) · %s", len(rows), paths.WirePlumberDropInDir()))
			fmt.Fprint(a.Out, t.Render())
			switch {
			case !hook.Installed:
				a.printf("%s hook not installed; run %s\n", ui.Glyph(ui.Warn), ui.S.Accent.Render("pipefire rule sync --apply"))
			case !hook.Current:
				a.printf("%s hook is outdated; run %s\n", ui.Glyph(ui.Warn), ui.S.Accent.Render("pipefire rule sync --apply"))
			}
			if gerr == nil {
				a.printf("  %s\n", ui.S.Muted.Render("ROUTES: streams the rule wins right now (if WirePlumber has loaded it)"))
			}
			return nil
		},
	}
}

func (a *App) ruleShowCmd() *cobra.Command {
	return &cobra.Command{
		Use: "show <name>", Short: "Show a rule and its fragment", Args: cobra.ExactArgs(1),
		ValidArgsFunction: ruleNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			r, p, _, err := findRule(args[0])
			if err != nil {
				return err
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if a.JSON {
				return a.emitJSON(map[string]any{"path": p, "rule": r, "content": string(data)})
			}
			ui.Section(a.Out, "Rule "+r.Name)
			ui.KV(a.Out, [][2]string{
				{"Priority", fmt.Sprintf("%02d", r.Priority)},
				{"Match", r.MatchText()},
				{"Target", r.Target},
				{"File", p},
			})
			a.printf("\n")
			for _, l := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
				a.printf("  %s\n", ui.S.Muted.Render(l))
			}
			return nil
		},
	}
}

func (a *App) ruleRemoveCmd() *cobra.Command {
	var dry, apply bool
	c := &cobra.Command{
		Use: "remove <name>", Aliases: []string{"rm"}, Args: cobra.ExactArgs(1),
		Short:             "Remove a rule (backed up, not deleted); the last one also removes the hook",
		Example:           "pipefire rule remove music --apply",
		ValidArgsFunction: ruleNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			r, p, ents, err := findRule(args[0])
			if err != nil {
				return err
			}
			out := &changeJSON{Op: "remove", DryRun: dry, Rule: r, Path: p, Validated: true}
			backup := a.trashPath(p, "")
			out.Backups = append(out.Backups, backup)
			acts := []state.Action{{Desc: "remove rule " + r.Name + " (backed up)", Cmd: "mv " + p + " " + backup,
				Run: func(context.Context) error { return paths.Move(p, backup) }}}
			if len(ents) == 1 && !pluginsNeedHook() {
				acts = append(acts, a.unhookActions(out)...)
			}
			return a.runRule(cmd, out, acts, apply, nil)
		},
	}
	c.Flags().BoolVarP(&dry, "dry-run", "n", false, "print the plan without changing anything")
	c.Flags().BoolVar(&apply, "apply", false, "restart WirePlumber now (audio keeps playing)")
	return c
}

func (a *App) ruleSyncCmd() *cobra.Command {
	var dry, apply bool
	c := &cobra.Command{
		Use: "sync", Args: cobra.NoArgs,
		Short: "Install or refresh the hook for the current rules (removes it when there are none)",
		Long: "Run after upgrading PipeFire, or when `rule list` or `doctor` reports the hook missing or\n" +
			"outdated. Rules themselves are not changed.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ents, err := scanRules()
			if err != nil {
				return err
			}
			out := &changeJSON{Op: "sync", DryRun: dry, Validated: true}
			var acts []state.Action
			if len(ents) > 0 || pluginsNeedHook() {
				if err := a.checkWirePlumber(cmd.Context(), &out.Notes); err != nil {
					return err
				}
				if acts, err = a.hookActions(); err != nil {
					return err
				}
			} else {
				acts = a.unhookActions(out)
			}
			return a.runRule(cmd, out, acts, apply, nil)
		},
	}
	c.Flags().BoolVarP(&dry, "dry-run", "n", false, "print the plan without changing anything")
	c.Flags().BoolVar(&apply, "apply", false, "restart WirePlumber afterwards (audio keeps playing)")
	return c
}

func (a *App) ruleTestCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "test [stream...]",
		Short: "Show which rule would route each live stream (read-only)",
		Long: "Evaluates the rules against the streams in the graph the way the hook does: the first\n" +
			"matching rule whose target exists wins. A stream with its own target.object keeps it.",
		ValidArgsFunction: a.completeNodes,
		RunE: func(cmd *cobra.Command, args []string) error {
			g, err := a.graph(cmd)
			if err != nil {
				return err
			}
			ents, err := scanRules()
			if err != nil {
				return err
			}
			rules := allRules(ents)
			var list []*pw.Node
			if len(args) == 0 {
				list = streams(g)
			}
			for _, q := range args {
				n, err := findNodeAlias(g, q)
				if err != nil {
					return err
				}
				list = append(list, n)
			}
			type row struct {
				ID      int      `json:"id"`
				Stream  string   `json:"stream"`
				App     string   `json:"app,omitempty"`
				Rule    string   `json:"rule,omitempty"`
				Target  string   `json:"target,omitempty"`
				Status  string   `json:"status"`
				Matched []string `json:"matched"`
			}
			rows := []row{}
			for _, n := range list {
				r := row{ID: n.ID, Stream: n.Label(), App: n.Props["application.name"], Matched: []string{}}
				st, win, matched := decide(g, rules, n)
				r.Status = st
				for _, m := range matched {
					r.Matched = append(r.Matched, m.Name)
				}
				switch {
				case win != nil:
					r.Rule, r.Target = win.Name, win.Target
				case st == decNoTarget:
					r.Rule, r.Target = matched[0].Name, matched[0].Target
				}
				rows = append(rows, r)
			}
			if a.JSON {
				return a.emitJSON(rows)
			}
			if len(rows) == 0 {
				a.printf("%s no streams in the graph right now\n", ui.Glyph(ui.Info))
				return nil
			}
			t := ui.Table{Headers: []string{"ID", "STREAM", "RULE", "TARGET", "STATUS"}, Indent: 2}
			for _, r := range rows {
				st := ui.S.Muted.Render(r.Status)
				switch r.Status {
				case decRouted:
					st = ui.S.Accent.Render(r.Status)
				case decNoTarget, decOwn:
					st = ui.S.Silver.Render(r.Status)
				}
				t.Rows = append(t.Rows, []string{fmt.Sprint(r.ID), r.Stream, r.Rule, r.Target, st})
			}
			ui.Section(a.Out, fmt.Sprintf("Rule test · %d rules, %d streams", len(rules), len(rows)))
			fmt.Fprint(a.Out, t.Render())
			return nil
		},
	}
}
