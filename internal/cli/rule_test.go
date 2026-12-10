package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Szmelc-INC/pipefire/internal/initsys"
	"github.com/Szmelc-INC/pipefire/internal/paths"
	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/state"
	"github.com/Szmelc-INC/pipefire/internal/wp"
)

const testSink = "alsa_output.pci-0000_00_1f.3.analog-stereo"

func ruleFile(prio int, name string) string {
	return filepath.Join(paths.WirePlumberDropInDir(), wp.FileName(wp.Rule{Name: name, Priority: prio}))
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestRuleAddDryRunWritesNothing(t *testing.T) {
	h := newHarness(t)
	if code := h.run("rule", "add", "web", "--binary", "fire*", "--to", "40", "--dry-run"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	h.mustContain("dry run", `application.process.binary = "~^fire.*$"`, `target = "`+testSink+`"`,
		"install the routing hook script", "register the hook")
	if exists(ruleFile(50, "web")) || exists(ruleHookPath()) || exists(ruleScriptPath()) {
		t.Fatal("dry run wrote files")
	}
	if len(h.f.CallsWithPrefix("pw-config -N -n ")) != 1 {
		t.Fatalf("the fragment must be syntax-checked: %v", h.f.Calls)
	}
}

func TestRuleLifecycle(t *testing.T) {
	h := newHarness(t)
	// A foreign fragment in the same directory is never listed or touched.
	foreign := filepath.Join(paths.WirePlumberDropInDir(), "51-mine.conf")
	if err := paths.WriteFile(foreign, []byte("wireplumber.settings = {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if code := h.run("rule", "add", "web", "--app", "Firefox", "--to", testSink); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	b, err := os.ReadFile(ruleScriptPath())
	if err != nil || string(b) != string(wp.RouteScript) {
		t.Fatal("script not installed")
	}
	hb, err := os.ReadFile(ruleHookPath())
	if err != nil || !strings.Contains(string(hb), ruleScriptPath()) {
		t.Fatalf("hook fragment: %v\n%s", err, hb)
	}
	if !exists(ruleFile(50, "web")) {
		t.Fatal("rule file missing")
	}
	h.mustContain("pipefire reload --no-restore")
	if len(h.f.CallsWithPrefix("systemctl")) != 0 {
		t.Fatal("add without --apply must not restart anything")
	}

	// list: Firefox (a stream in the fixture) is routed by the rule.
	h.run("--json", "rule", "list")
	var l struct {
		Hook  hookStatus
		Rules []struct {
			Rule       *wp.Rule
			TargetLive *bool `json:"target_live"`
			Streams    []string
		}
	}
	if err := json.Unmarshal(h.out.Bytes(), &l); err != nil {
		t.Fatalf("%v\n%s", err, h.out)
	}
	if !l.Hook.Installed || !l.Hook.Current || len(l.Rules) != 1 || !*l.Rules[0].TargetLive ||
		len(l.Rules[0].Streams) != 1 || l.Rules[0].Streams[0] != "Firefox" {
		t.Fatalf("list: %+v", l)
	}
	h.run("rule", "list")
	if strings.Contains(h.out.String(), "51-mine") {
		t.Fatal("foreign fragment listed")
	}

	h.run("rule", "test")
	h.mustContain("Firefox", "web", "routed")

	// Second rule; the hook is current, so only the rule is written.
	if code := h.run("--json", "rule", "add", "calls", "--role", "Communication", "--to", testSink, "-p", "10"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	var out changeJSON
	if err := json.Unmarshal(h.out.Bytes(), &out); err != nil || len(out.Planned) != 1 || !exists(ruleFile(10, "calls")) {
		t.Fatalf("second add: %v %+v", err, out)
	}

	if code := h.run("rule", "add", "web", "--app", "x", "--to", testSink); code == 0 {
		t.Fatal("re-adding without --replace must fail")
	}
	if code := h.run("rule", "add", "web", "--app", "Firefox", "--to", testSink, "-p", "20", "--replace"); code != 0 {
		t.Fatalf("replace: %s", h.err)
	}
	if exists(ruleFile(50, "web")) || !exists(ruleFile(20, "web")) || len(removedFiles(t)) != 1 {
		t.Fatal("replace with a new priority must move the old file to the backup dir")
	}

	h.run("rule", "show", "web")
	h.mustContain("Rule web", "pipefire-rule:")

	if code := h.run("rule", "rm", "calls"); code != 0 {
		t.Fatalf("remove: %s", h.err)
	}
	if !exists(ruleHookPath()) {
		t.Fatal("the hook must stay while rules remain")
	}
	if code := h.run("rule", "rm", "web"); code != 0 {
		t.Fatalf("remove last: %s", h.err)
	}
	if exists(ruleHookPath()) || exists(ruleScriptPath()) {
		t.Fatal("removing the last rule must remove the hook")
	}
	if n := len(removedFiles(t)); n != 5 { // replaced web, calls, web, hook, script
		t.Fatalf("every removed file is backed up, have %d", n)
	}
	if !exists(foreign) {
		t.Fatal("foreign fragment touched")
	}
	if code := h.run("rule", "rm", "51-mine"); code == 0 {
		t.Fatal("removing a non-managed name must fail")
	}
}

func TestRuleAddValidation(t *testing.T) {
	h := newHarness(t)
	for _, args := range [][]string{
		{"rule", "add", "x", "--to", testSink},                       // no match
		{"rule", "add", "x", "--app", "a", "--to", "@sink"},          // default is not a target
		{"rule", "add", "x", "--app", "a", "--to", "9999"},           // unknown id
		{"rule", "add", "x", "--match", "novalue", "--to", testSink}, // bad --match
		{"rule", "add", "x", "--app", "a", "--match", "application.name=b", "--to", testSink},
		{"rule", "add", "../x", "--app", "a", "--to", testSink},
	} {
		if code := h.run(args...); code == 0 {
			t.Errorf("%v: want failure", args)
		}
	}
	if code := h.run("rule", "add", "bt", "--app", "a", "--to", "bluez_output.unplugged", "--dry-run"); code != 0 {
		t.Fatalf("an absent node.name is allowed: %s", h.err)
	}
	h.mustContain("not in the graph now")
}

func TestRuleRefusesOldWirePlumberAndForeignHook(t *testing.T) {
	h := newHarness(t)
	h.f.On("wireplumber --version", "wireplumber\nCompiled with libwireplumber 0.4.17\nLinked with libwireplumber 0.4.17\n")
	if code := h.run("rule", "add", "x", "--app", "a", "--to", testSink); code == 0 {
		t.Fatal("0.4 must be refused")
	}
	h.mustContain("too old")

	h = newHarness(t)
	if err := paths.WriteFile(ruleHookPath(), []byte("# someone else's\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := h.run("rule", "add", "x", "--app", "a", "--to", testSink); code == 0 {
		t.Fatal("a foreign hook file must not be overwritten")
	}
	if b, _ := os.ReadFile(ruleHookPath()); string(b) != "# someone else's\n" {
		t.Fatal("foreign hook overwritten")
	}
	if exists(ruleFile(50, "x")) {
		t.Fatal("rule written despite the refusal")
	}
}

func TestRuleSyncAndDoctor(t *testing.T) {
	h := newHarness(t)
	if code := h.run("rule", "add", "web", "--app", "Firefox", "--to", testSink); code != 0 {
		t.Fatal(h.err)
	}
	// Simulate an upgrade: the installed script differs from this binary's.
	if err := paths.WriteFile(ruleScriptPath(), []byte("-- old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.run("--json", "doctor")
	var d doctorJSON
	if err := json.Unmarshal(h.out.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range d.Before.Checks {
		if c.ID == "routing-rules" {
			found = true
			if !c.Fixable() || !strings.Contains(c.Detail, "outdated") {
				t.Fatalf("check: %+v", c)
			}
		}
	}
	if !found {
		t.Fatal("routing-rules check missing")
	}
	if code := h.run("rule", "sync"); code != 0 {
		t.Fatal(h.err)
	}
	if !inspectHook().Current {
		t.Fatal("sync must refresh the hook")
	}
	h.run("rule", "sync")
	h.mustContain("nothing to change")
}

// wpProc lists a running wireplumber unless dead exists.
type wpProc struct {
	nopProc
	dead string
}

func (p wpProc) List() ([]initsys.Process, error) {
	if p.dead != "" && exists(p.dead) {
		return nil, nil
	}
	return []initsys.Process{{PID: 4242, Name: "wireplumber", Argv: []string{"wireplumber"}}}, nil
}

func (wpProc) Signal(int, syscall.Signal) error { return nil }

func runProc(h *harness, p initsys.ProcOps, args ...string) int {
	h.out.Reset()
	h.err.Reset()
	app := &App{
		Out: h.out, Err: h.err, Runner: h.f, ReadyTimeout: 300 * time.Millisecond,
		Init:  &initsys.Manager{R: h.f, P: p, Sleep: func(time.Duration) {}},
		Procs: func() []string { return nil },
	}
	return Execute(app, append([]string{"--no-color"}, args...))
}

func TestRuleApplyRestartsWirePlumberOnly(t *testing.T) {
	h := newHarness(t)
	if code := runProc(h, wpProc{}, "--json", "rule", "add", "web", "--app", "Firefox", "--to", testSink, "--apply"); code != 0 {
		t.Fatalf("exit %d: %s %s", code, h.out, h.err)
	}
	var out changeJSON
	if err := json.Unmarshal(h.out.Bytes(), &out); err != nil {
		t.Fatalf("%v\n%s", err, h.out)
	}
	if out.Restart == nil || out.Reverted || out.Restart.Restore != nil {
		t.Fatalf("want a WirePlumber restart without link restore: %+v", out.Restart)
	}
	for _, d := range out.Restart.Restart.Applied {
		if strings.Contains(d, "pipewire") && !strings.Contains(d, "wireplumber") {
			t.Fatalf("only WirePlumber may restart: %v", out.Restart.Restart.Applied)
		}
	}
}

func TestRuleApplyRevertsWhenWirePlumberDies(t *testing.T) {
	h := newHarness(t)
	f := ruleFile(50, "boom")
	if code := runProc(h, wpProc{dead: f}, "--json", "rule", "add", "boom", "--app", "x", "--to", testSink, "--apply"); code == 0 {
		t.Fatalf("must fail: %s", h.out)
	}
	var out changeJSON
	if err := json.Unmarshal(h.out.Bytes(), &out); err != nil {
		t.Fatalf("one JSON document expected: %v\n%s", err, h.out)
	}
	if !out.Reverted || !out.Done {
		t.Fatalf("want reverted: %+v", out)
	}
	if exists(f) {
		t.Fatal("rule still active after revert")
	}
	m := removedFiles(t)
	if len(m) != 1 || !strings.HasSuffix(m[0], ".broken") {
		t.Fatalf("broken rule not kept for inspection: %v", m)
	}
}

func TestRuleTestRespectsDirection(t *testing.T) {
	h := newHarness(t)
	if code := h.run("rule", "add", "web", "--app", "Firefox", "--to", testSink); code != 0 {
		t.Fatal(h.err)
	}
	h.run("--json", "rule", "test")
	var rows []struct {
		ID           int
		Status, Rule string
	}
	if err := json.Unmarshal(h.out.Bytes(), &rows); err != nil {
		t.Fatalf("%v\n%s", err, h.out)
	}
	got := map[int]string{}
	for _, r := range rows {
		got[r.ID] = r.Status
	}
	// 61 is Firefox's capture stream (same application.name): a sink cannot take it.
	if got[60] != decRouted || got[61] != decNoTarget {
		t.Fatalf("statuses: %v", got)
	}
}

// A restart's link restore must leave rule-routed streams to WirePlumber:
// otherwise it re-creates the old link and removes the rule's link.
func TestRestoreSkipsRuleRoutedStreams(t *testing.T) {
	h := newHarness(t)
	if code := h.run("rule", "add", "bt", "--app", "Firefox", "--to", "bluez_output.AA_BB_CC_DD_EE_FF.1"); code != 0 {
		t.Fatal(h.err)
	}
	b, _ := os.ReadFile("../../testdata/dump.json")
	g, err := pw.ParseDump(b)
	if err != nil {
		t.Fatal(err)
	}
	snap := state.Capture(g, "test", time.Now())
	routed := ruleRoutedStreams(g)
	if !routed["Firefox"] || routed["firefox-mic"] {
		t.Fatalf("routed: %v", routed)
	}
	// After the restart WirePlumber has moved Firefox off the old sink.
	var links []*pw.Link
	for _, l := range g.Links {
		if l.OutNode != 60 {
			links = append(links, l)
		}
	}
	g.Links = links
	mentions := func(acts []state.Action) bool {
		for _, x := range acts {
			if strings.Contains(x.Desc, "Firefox") {
				return true
			}
		}
		return false
	}
	if plain, _ := state.RestorePlan(snap, g, nil); !mentions(plain) {
		t.Fatal("precondition: a plain restore re-creates Firefox's old link")
	}
	if acts, _ := state.RestorePlan(exceptStreams(snap, routed), g, nil); mentions(acts) {
		t.Fatalf("restore still touches the rule-routed stream: %v", acts)
	}
	if len(snap.Links) == 0 || snap.Nodes["Firefox"] != 1 {
		t.Fatal("exceptStreams must not modify the original snapshot")
	}
}

// sysdProc makes systemd the init and lists no wireplumber process.
type sysdProc struct{ nopProc }

func (sysdProc) FileExists(p string) bool { return p == "/run/systemd/system" }

func TestRuleApplyRevertsOnSystemdCrashLoop(t *testing.T) {
	h := newHarness(t)
	// A unit that crashes on the fragment sits in "activating" between restarts.
	h.f.On("systemctl --user is-active wireplumber.service", "activating\n")
	if code := runProc(h, sysdProc{}, "--json", "rule", "add", "loop", "--app", "x", "--to", testSink, "--apply"); code == 0 {
		t.Fatalf("must fail: %s", h.out)
	}
	var out changeJSON
	if err := json.Unmarshal(h.out.Bytes(), &out); err != nil {
		t.Fatalf("%v\n%s", err, h.out)
	}
	if !out.Reverted || exists(ruleFile(50, "loop")) {
		t.Fatalf("activating must not count as running: %+v", out)
	}
	if len(h.f.CallsWithPrefix("systemctl --user restart wireplumber.service")) == 0 {
		t.Fatalf("restart must go through systemd: %v", h.f.Calls)
	}
}
