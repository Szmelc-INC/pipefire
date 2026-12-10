package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Szmelc-INC/pipefire/internal/initsys"
	"github.com/Szmelc-INC/pipefire/internal/pw"
)

type nopProc struct{}

func (nopProc) List() ([]initsys.Process, error)    { return nil, nil }
func (nopProc) Signal(int, syscall.Signal) error    { return nil }
func (nopProc) Alive(int) bool                      { return false }
func (nopProc) Spawn([]string, string) (int, error) { return 0, nil }
func (nopProc) FileExists(string) bool              { return false }
func (nopProc) PID1() string                        { return "init" }

type harness struct {
	t   *testing.T
	f   *pw.FakeRunner
	out *bytes.Buffer
	err *bytes.Buffer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "c"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "s"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "k"))
	t.Setenv("XDG_RUNTIME_DIR", root)
	b, err := os.ReadFile("../../testdata/dump.json")
	if err != nil {
		t.Fatal(err)
	}
	f := pw.NewFakeRunner()
	f.On("pw-dump", string(b))
	return &harness{t: t, f: f, out: &bytes.Buffer{}, err: &bytes.Buffer{}}
}

func (h *harness) run(args ...string) int {
	h.out.Reset()
	h.err.Reset()
	app := &App{
		Out: h.out, Err: h.err, Runner: h.f,
		Init:  &initsys.Manager{R: h.f, P: nopProc{}, Sleep: func(time.Duration) {}},
		Procs: func() []string { return nil },
	}
	return Execute(app, append([]string{"--no-color"}, args...))
}

func (h *harness) mustContain(s ...string) {
	h.t.Helper()
	all := h.out.String() + h.err.String()
	for _, x := range s {
		if !strings.Contains(all, x) {
			h.t.Errorf("output missing %q:\n%s", x, all)
		}
	}
}

func TestHelpIsGrouped(t *testing.T) {
	h := newHarness(t)
	if code := h.run("--help"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	h.mustContain("Inspect", "Route & mix", "Repair & lifecycle", "Setup", "doctor", "completion", "--no-color", "--json")
	if strings.Contains(h.out.String(), "\x1b[") {
		t.Fatal("--no-color help still has ANSI escapes")
	}
}

func TestStatusJSON(t *testing.T) {
	h := newHarness(t)
	if code := h.run("status", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	var s struct {
		Counts map[string]int    `json:"counts"`
		Health map[string]int    `json:"health"`
		Forced map[string]string `json:"forced_clock"`
		Sess   string            `json:"session_manager"`
	}
	if err := json.Unmarshal(h.out.Bytes(), &s); err != nil {
		t.Fatalf("%v\n%s", err, h.out)
	}
	if s.Counts["nodes"] != 7 || s.Health["fail"] == 0 || s.Sess != "WirePlumber" || s.Forced["clock.force-quantum"] != "256" {
		t.Fatalf("%+v", s)
	}
}

func TestStatusHuman(t *testing.T) {
	h := newHarness(t)
	h.run("status")
	h.mustContain("PipeWire 1.6.12", "WirePlumber", "MUTED", "force-quantum=256", "pipefire doctor")
}

func TestGraph(t *testing.T) {
	h := newHarness(t)
	h.run("graph", "--ports")
	h.mustContain("Sinks (4)", "Firefox", "default", "pipefire", "monitor_FL", "Device or resource busy")
	h.run("graph", "--links")
	h.mustContain("Links (3)", "Firefox:FL", "error: no more input formats")
}

func TestLinkDryRunChangesNothing(t *testing.T) {
	h := newHarness(t)
	if code := h.run("link", "Firefox", "Music Bus", "--dry-run"); code != 0 {
		t.Fatalf("exit %d %s", code, h.err)
	}
	h.mustContain("dry run", "pw-link 131 141", "pw-link 132 142")
	if n := len(h.f.CallsWithPrefix("pw-link")); n != 0 {
		t.Fatalf("dry run ran pw-link %d times", n)
	}
}

func TestLinkAppliesWithSnapshot(t *testing.T) {
	h := newHarness(t)
	if code := h.run("link", "Firefox", "music"); code != 0 {
		t.Fatalf("exit %d %s", code, h.err)
	}
	calls := strings.Join(h.f.CallsWithPrefix("pw-link"), ",")
	if calls != "pw-link 131 141,pw-link 132 142" {
		t.Fatalf("calls %q", calls)
	}
	h.mustContain("snapshot", "pipefire snapshot restore")
	h.run("snapshot", "list", "--json")
	var l []map[string]any
	if err := json.Unmarshal(h.out.Bytes(), &l); err != nil || len(l) != 1 || l[0]["reason"] != "link" {
		t.Fatalf("snapshots %v %s", err, h.out)
	}
}

func TestLinkMixerFoldsAndSkipsExisting(t *testing.T) {
	h := newHarness(t)
	// Stereo mic -> mono BT sink: both channels fold into MONO; 111->121 exists.
	h.run("link", "41", "50", "--dry-run")
	h.mustContain("pw-link 112 121")
	if strings.Contains(h.out.String(), "pw-link 111 121") {
		t.Fatalf("existing link re-planned:\n%s", h.out)
	}
}

func TestLinkWrongDirection(t *testing.T) {
	h := newHarness(t)
	if code := h.run("link", "Firefox", "Firefox"); code == 0 {
		t.Fatal("linking into a playback stream must fail")
	}
	h.mustContain("no input ports")
}

func TestUnlinkByID(t *testing.T) {
	h := newHarness(t)
	h.run("unlink", "--id", "202")
	if len(h.f.CallsWithPrefix("pw-link -d 202")) != 1 {
		t.Fatalf("calls %v", h.f.Calls)
	}
	if code := h.run("unlink", "--id", "999"); code == 0 {
		t.Fatal("unknown link id must fail")
	}
}

func TestUnlinkPair(t *testing.T) {
	h := newHarness(t)
	h.run("unlink", "Firefox", "alsa_output.pci-0000_00_1f.3.analog-stereo")
	got := strings.Join(h.f.CallsWithPrefix("pw-link -d"), ",")
	if got != "pw-link -d 200,pw-link -d 201" {
		t.Fatalf("calls %q", got)
	}
}

func TestVolumeAndMute(t *testing.T) {
	h := newHarness(t)
	h.run("volume", "@sink", "+10%")
	if len(h.f.CallsWithPrefix("wpctl set-volume 40 0.600")) != 1 {
		t.Fatalf("calls %v", h.f.Calls)
	}
	if code := h.run("volume", "@sink", "200%"); code == 0 {
		t.Fatal("200% must be refused")
	}
	h.run("mute", "@sink")
	if len(h.f.CallsWithPrefix("wpctl set-mute 40 0")) != 1 {
		t.Fatalf("toggle of muted sink must unmute: %v", h.f.Calls)
	}
}

func TestClock(t *testing.T) {
	h := newHarness(t)
	h.run("clock")
	h.mustContain("48000 Hz", "21.3 ms", "256")
	if code := h.run("clock", "--quantum", "300"); code == 0 {
		t.Fatal("non power of two accepted")
	}
	h.run("clock", "--reset")
	if len(h.f.CallsWithPrefix("pw-metadata -n settings 0 clock.force-quantum 0")) != 1 {
		t.Fatalf("calls %v", h.f.Calls)
	}
	if len(h.f.CallsWithPrefix("pw-metadata -n settings 0 clock.force-rate")) != 0 {
		t.Fatal("force-rate already 0, must not be rewritten")
	}
}

func TestDoctorExitCodeAndFix(t *testing.T) {
	h := newHarness(t)
	if code := h.run("doctor", "--no-top"); code != 1 {
		t.Fatalf("doctor with a failing check must exit 1, got %d", code)
	}
	h.mustContain("Node in error", "auto-fix", "pipefire doctor --fix")
	h.run("doctor", "--no-top", "--fix", "--dry-run")
	if len(h.f.CallsWithPrefix("wpctl")) != 0 {
		t.Fatal("dry run executed fixes")
	}
	h.run("doctor", "--no-top", "--fix")
	got := strings.Join(h.f.Calls, "\n")
	for _, want := range []string{"wpctl set-mute 40 0", "pw-link -d 202", "wpctl set-profile 31 1", "pw-metadata -n settings 0 clock.force-quantum 0"} {
		if !strings.Contains(got, want) {
			t.Errorf("fix %q not applied", want)
		}
	}
	h.mustContain("After repair")
}

func TestDeviceProfile(t *testing.T) {
	h := newHarness(t)
	h.run("device", "profiles", "headphones")
	h.mustContain("a2dp-sink", "headset-head-unit", "▶")
	h.run("device", "profile", "headphones", "a2dp-sink")
	if len(h.f.CallsWithPrefix("wpctl set-profile 31 1")) != 1 {
		t.Fatalf("calls %v", h.f.Calls)
	}
}

func TestMissingToolIsReadable(t *testing.T) {
	h := newHarness(t)
	h.f.Missing["pw-dump"] = true
	if code := h.run("graph"); code != 1 {
		t.Fatalf("exit %d", code)
	}
	h.mustContain("Required program is not installed: pw-dump")
}

func TestDaemonDownIsReadable(t *testing.T) {
	h := newHarness(t)
	h.f.Fail("pw-dump", "can't connect: Host is down")
	h.run("graph", "--json")
	var e map[string]map[string]string
	if err := json.Unmarshal(h.err.Bytes(), &e); err != nil {
		t.Fatalf("%v %s", err, h.err)
	}
	if e["error"]["summary"] != "PipeWire daemon is not reachable" || e["error"]["fix"] != "pipefire restart" {
		t.Fatalf("%v", e)
	}
}

func TestRestartDryRunStandalone(t *testing.T) {
	h := newHarness(t)
	h.run("restart", "--dry-run")
	h.mustContain("dry run")
	if len(h.f.CallsWithPrefix("systemctl")) != 0 {
		t.Fatal("systemctl must not be used without systemd")
	}
}

func TestConfigInitAndShow(t *testing.T) {
	h := newHarness(t)
	if code := h.run("config", "init"); code != 0 {
		t.Fatalf("exit %d %s", code, h.err)
	}
	if code := h.run("config", "init"); code == 0 {
		t.Fatal("second init without --force must fail")
	}
	h.run("config", "show")
	h.mustContain("keep = 50")
}

func TestCompletion(t *testing.T) {
	h := newHarness(t)
	for _, sh := range []string{"bash", "zsh", "fish"} {
		if code := h.run("completion", sh); code != 0 || h.out.Len() < 100 {
			t.Fatalf("%s completion failed", sh)
		}
	}
}

func TestParseVolume(t *testing.T) {
	cases := map[string]float64{"50%": 0.5, "0.25": 0.25, "+10%": 0.6, "10%+": 0.6, "10%-": 0.4, "-10%": 0.4, "-90%": 0}
	for in, want := range cases {
		got, err := parseVolume(in, 0.5)
		if err != nil || got < want-1e-9 || got > want+1e-9 {
			t.Errorf("parseVolume(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"loud", "", "NaN", "151%"} {
		if _, err := parseVolume(bad, 0.5); err == nil {
			t.Errorf("parseVolume(%q) accepted", bad)
		}
	}
	h := newHarness(t)
	if code := h.run("volume", "@sink", "10%-"); code != 0 {
		t.Fatalf("exit %d %s", code, h.err)
	}
	if len(h.f.CallsWithPrefix("wpctl set-volume 40 0.400")) != 1 {
		t.Fatalf("calls %v", h.f.Calls)
	}
	if code := h.run("volume", "@sink", "--", "-10%"); code != 0 {
		t.Fatalf("-- -10%% failed: %s", h.err)
	}
}
