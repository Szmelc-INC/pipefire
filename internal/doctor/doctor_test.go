package doctor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/state"
	"github.com/Szmelc-INC/pipefire/internal/ui"
)

func env(t *testing.T) (*Env, *pw.FakeRunner) {
	t.Helper()
	b, err := os.ReadFile("../../testdata/dump.json")
	if err != nil {
		t.Fatal(err)
	}
	g, err := pw.ParseDump(b)
	if err != nil {
		t.Fatal(err)
	}
	f := pw.NewFakeRunner()
	f.On("pw-dump", string(b))
	return &Env{
		B:        pw.New(f),
		G:        g,
		Exists:   func(string) bool { return true },
		IsSocket: func(string) bool { return true },
		Top: []pw.TopRow{
			{ID: 40, Name: "alsa_output", Quantum: 1024, Errors: 2, BusyQ: 0.1},
		},
	}, f
}

func byID(r Report, id string) []Check {
	var out []Check
	for _, c := range r.Checks {
		if c.ID == id {
			out = append(out, c)
		}
	}
	return out
}

func TestDoctorFindsFixtureProblems(t *testing.T) {
	e, _ := env(t)
	r := Run(e)
	want := map[string]ui.Level{
		"tools":              ui.OK,
		"socket":             ui.OK,
		"daemon":             ui.OK,
		"session-manager":    ui.OK,
		"pulse-bridge":       ui.OK,
		"default-sink":       ui.OK,
		"default-sink-level": ui.Warn,
		"clock-forced":       ui.Warn,
		"node-errors":        ui.Fail,
		"link-errors":        ui.Warn,
		"bluetooth-profile":  ui.Warn,
		"xruns":              ui.Warn,
	}
	for id, lvl := range want {
		cs := byID(r, id)
		if len(cs) == 0 || cs[0].Level != lvl {
			t.Errorf("%s: got %+v, want level %s", id, cs, lvl)
		}
	}
	if r.Worst() != ui.Fail {
		t.Fatalf("worst %s", r.Worst())
	}
	if xr := byID(r, "xruns")[0]; !strings.Contains(xr.FixCmd, "--quantum 2048") {
		t.Fatalf("xrun advice %q", xr.FixCmd)
	}
}

func TestDoctorFixPlanRunsThroughMutator(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "s"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "c"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "k"))
	e, f := env(t)
	r := Run(e)
	fixes := r.Fixes()
	m := state.Mutator{B: e.B, Store: state.DefaultStore(5)}
	res, err := m.Apply(context.Background(), "doctor --fix", e.G, fixes)
	if err != nil {
		t.Fatal(err)
	}
	if res.SnapshotID == "" {
		t.Fatal("fix must be snapshot-backed")
	}
	got := strings.Join(f.Calls, "\n")
	for _, want := range []string{
		"wpctl set-mute 40 0",
		"pw-metadata -n settings 0 clock.force-quantum 0",
		"pw-link -d 202",
		"wpctl set-profile 31 1",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing fix %q in:\n%s", want, got)
		}
	}
	// Node 80 has no device, so no profile power-cycle is attempted.
	if strings.Contains(got, "set-profile 0 ") {
		t.Errorf("bogus device fix:\n%s", got)
	}
}

func TestDoctorDaemonDown(t *testing.T) {
	e, _ := env(t)
	e.G = nil
	e.DumpErr = &pw.ToolError{Tool: "pw-dump", Stderr: "can't connect: Host is down"}
	e.IsSocket = func(string) bool { return false }
	restarted := 0
	e.Restart = func(...string) []state.Action {
		restarted++
		return []state.Action{{Desc: "restart", Cmd: "restart", Run: func(context.Context) error { return nil }}}
	}
	r := Run(e)
	d := byID(r, "daemon")[0]
	if d.Level != ui.Fail || d.Detail != "PipeWire daemon is not reachable" || !d.Fixable() {
		t.Fatalf("daemon check %+v", d)
	}
	if len(r.Fixes()) != 1 {
		t.Fatalf("restart fix must be deduplicated, got %d", len(r.Fixes()))
	}
	if restarted == 0 {
		t.Fatal("restart provider not used")
	}
}

func TestDoctorSkipAndConflicts(t *testing.T) {
	e, _ := env(t)
	e.Skip = map[string]bool{"clock-forced": true}
	e.Procs = []string{"bash", "pulseaudio"}
	r := Run(e)
	if c := byID(r, "clock-forced"); c[0].Level != ui.Skip {
		t.Fatalf("skip ignored: %+v", c)
	}
	if c := byID(r, "conflicts"); c[0].Level != ui.Fail || c[0].Fixable() {
		t.Fatalf("pulseaudio conflict must fail and stay manual: %+v", c)
	}
}

func TestDoctorMissingRequiredTool(t *testing.T) {
	e, f := env(t)
	f.Missing["pw-dump"] = true
	r := Run(e)
	if c := byID(r, "tools")[0]; c.Level != ui.Fail {
		t.Fatalf("tools %+v", c)
	}
	var te *pw.ToolError
	if _, err := e.B.Dump(context.Background()); !errors.As(err, &te) {
		t.Fatal("dump must fail gracefully")
	}
}
