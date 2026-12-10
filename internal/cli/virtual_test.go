package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/pipefire/internal/initsys"
	"github.com/Szmelc-INC/pipefire/internal/paths"
	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/virt"
)

func dropIn(name string) string {
	return filepath.Join(paths.PipeWireDropInDir(), virt.FileName(name))
}

func removedFiles(t *testing.T) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(paths.StateDir(), "removed", "*"))
	return m
}

func TestCreateDryRunWritesNothing(t *testing.T) {
	h := newHarness(t)
	if code := h.run("create", "sink", "stream-mix", "-d", "Stream mix", "--dry-run"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	h.mustContain("dry run", "support.null-audio-sink", `node.description     = "Stream mix"`)
	if _, err := os.Stat(dropIn("stream-mix")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dry run must not write the drop-in")
	}
	if len(h.f.CallsWithPrefix("pw-config -N -n ")) != 1 {
		t.Fatalf("the drop-in must be syntax-checked: %v", h.f.Calls)
	}
}

func TestCreateListShowRemove(t *testing.T) {
	h := newHarness(t)
	if code := h.run("virtual", "create", "sink", "game"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	b, err := os.ReadFile(dropIn("game"))
	if err != nil || !strings.Contains(string(b), `node.name            = "game"`) {
		t.Fatalf("drop-in not written: %v\n%s", err, b)
	}
	h.mustContain("pipefire restart")
	if len(h.f.CallsWithPrefix("systemctl")) != 0 || len(h.f.Calls) == 0 {
		t.Fatal("create without --apply must not restart anything")
	}

	// A foreign file in the same directory is never listed or touched.
	foreign := filepath.Join(paths.PipeWireDropInDir(), "10-mine.conf")
	if err := os.WriteFile(foreign, []byte("context.properties = {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	h.run("virtual", "list")
	h.mustContain("game", "sink", "pending restart")
	if strings.Contains(h.out.String(), "10-mine") {
		t.Fatal("foreign drop-in listed")
	}
	h.run("--json", "virtual", "list")
	var rows []map[string]any
	if err := json.Unmarshal(h.out.Bytes(), &rows); err != nil || len(rows) != 1 || rows[0]["live"] != false {
		t.Fatalf("json list: %v %s", err, h.out)
	}

	h.run("virtual", "show", "game")
	h.mustContain("Virtual node game", "pipefire-spec")

	if code := h.run("create", "sink", "game"); code == 0 {
		t.Fatal("re-creating without --replace must fail")
	}
	if code := h.run("create", "sink", "game", "-d", "Game v2", "--replace"); code != 0 {
		t.Fatalf("replace: %s", h.err)
	}
	if len(removedFiles(t)) != 1 {
		t.Fatal("replace must back up the previous file")
	}

	if code := h.run("virtual", "rm", "game"); code != 0 {
		t.Fatalf("remove: %s", h.err)
	}
	if _, err := os.Stat(dropIn("game")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("drop-in still present after remove")
	}
	if n := len(removedFiles(t)); n != 2 {
		t.Fatalf("replace + remove in the same second must keep both backups, have %d", n)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatal("foreign file was touched")
	}
	if code := h.run("virtual", "rm", "10-mine"); code == 0 {
		t.Fatal("removing a non-managed name must fail")
	}
}

func TestCreateRefusesGraphCollision(t *testing.T) {
	h := newHarness(t)
	// "Firefox" is a live node in testdata/dump.json.
	if code := h.run("create", "sink", "Firefox"); code == 0 {
		t.Fatal("must refuse a node name that already exists")
	}
	h.mustContain("already exists")
	if _, err := os.Stat(dropIn("Firefox")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("file written despite collision")
	}
}

func TestLoopbackResolvesTargets(t *testing.T) {
	h := newHarness(t)
	// 40 is a sink: --from must pin its node.name and capture its monitor.
	if code := h.run("--json", "create", "loopback", "desk", "--mode", "source", "--from", "40", "--dry-run"); code != 0 {
		t.Fatalf("exit %d: %s %s", code, h.out, h.err)
	}
	var out virtualJSON
	if err := json.Unmarshal(h.out.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Spec.From != "alsa_output.pci-0000_00_1f.3.analog-stereo" || !out.Spec.FromSink || !out.Validated {
		t.Fatalf("spec: %+v", out.Spec)
	}
	if !strings.Contains(out.Content, "stream.capture.sink  = true") {
		t.Fatalf("content:\n%s", out.Content)
	}
	// @sink follows the default output instead of pinning today's device.
	if code := h.run("--json", "create", "loopback", "desk", "--mode", "source", "--from", "@sink", "--dry-run"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	out = virtualJSON{}
	if err := json.Unmarshal(h.out.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Spec.From != "" || !out.Spec.FromSink || strings.Contains(out.Content, "target.object") {
		t.Fatalf("@sink must not pin a target: %+v\n%s", out.Spec, out.Content)
	}
	if code := h.run("create", "loopback", "x", "--to", "9999"); code == 0 {
		t.Fatal("an unknown id must not be written as a target")
	}
	if code := h.run("create", "loopback", "x", "--to", "some.unplugged.dac", "--dry-run"); code != 0 {
		t.Fatalf("an absent node.name is allowed: %s", h.err)
	}
	h.mustContain("not in the graph now")
}

func TestCreateRejectedByPwConfig(t *testing.T) {
	h := newHarness(t)
	tmp := filepath.Join(paths.CacheHome(), paths.App, "check-"+virt.FileName("bad"))
	h.f.Fail("pw-config -N -n "+tmp+" list", "error in config: Mismatched bracket")
	if code := h.run("create", "filter", "bad", "--preset", "gain", "--gain", "-6"); code == 0 {
		t.Fatal("must fail when pw-config rejects the file")
	}
	h.mustContain("rejected", "Mismatched bracket")
	if _, err := os.Stat(dropIn("bad")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("rejected drop-in was written")
	}
	if _, err := os.Stat(tmp); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("temporary check file left behind")
	}
}

// brokenOnFile fails pw-dump while the named drop-in exists: a daemon that
// will not start with that file.
type brokenOnFile struct {
	*pw.FakeRunner
	file string
}

func (b brokenOnFile) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == pw.ToolDump {
		if _, err := os.Stat(b.file); err == nil {
			b.FakeRunner.Run(ctx, name, args...)
			return nil, &pw.ToolError{Tool: name, Err: errors.New("connection refused")}
		}
	}
	return b.FakeRunner.Run(ctx, name, args...)
}

func runWith(h *harness, r pw.Runner, args ...string) int {
	h.out.Reset()
	h.err.Reset()
	app := &App{
		Out: h.out, Err: h.err, Runner: r, ReadyTimeout: 300 * time.Millisecond,
		Init:  &initsys.Manager{R: r, P: nopProc{}, Sleep: func(time.Duration) {}},
		Procs: func() []string { return nil },
	}
	return Execute(app, append([]string{"--no-color"}, args...))
}

func TestApplyRevertsDropInWhenStackWontStart(t *testing.T) {
	h := newHarness(t)
	r := brokenOnFile{FakeRunner: h.f, file: dropIn("boom")}
	code := runWith(h, r, "--json", "create", "sink", "boom", "--apply")
	if code == 0 {
		t.Fatalf("must fail: %s", h.out)
	}
	var out virtualJSON
	if err := json.Unmarshal(h.out.Bytes(), &out); err != nil {
		t.Fatalf("one JSON document expected: %v\n%s", err, h.out)
	}
	if !out.Reverted || !out.Done {
		t.Fatalf("want reverted: %+v", out)
	}
	if _, err := os.Stat(dropIn("boom")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("broken drop-in still active")
	}
	m := removedFiles(t)
	if len(m) != 1 || !strings.HasSuffix(m[0], ".broken") {
		t.Fatalf("broken drop-in not kept for inspection: %v", m)
	}
	if len(h.f.CallsWithPrefix("systemctl")) != 0 {
		t.Fatal("systemctl must not be used without systemd")
	}
}

func TestApplyRestartsStack(t *testing.T) {
	h := newHarness(t)
	code := runWith(h, h.f, "create", "sink", "fine", "--apply")
	if code != 0 {
		t.Fatalf("exit %d: %s %s", code, h.out, h.err)
	}
	h.mustContain("is back")
	if _, err := os.Stat(dropIn("fine")); err != nil {
		t.Fatal("drop-in missing after successful apply")
	}
}
