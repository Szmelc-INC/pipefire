package cli

import (
	"bytes"
	"testing"

	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/pw/native"
)

// The whole test suite runs on an injected FakeRunner. Whatever the backend
// mode says, such an App must use the stock-tools driver, so no test can
// reach a live PipeWire socket through the native protocol.
func TestInjectedRunnerNeverUsesNativeDriver(t *testing.T) {
	newHarness(t) // isolated XDG dirs
	for _, mode := range []string{"", "auto", "native", "tools"} {
		a := &App{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Runner: pw.NewFakeRunner(), backendFlag: mode}
		if err := a.Prepare(); err != nil {
			t.Fatal(err)
		}
		if _, ok := a.B.D.(pw.Tools); !ok || a.B.DriverName() != "tools" {
			t.Errorf("mode %q: driver %T", mode, a.B.D)
		}
	}
}

func TestBackendSelection(t *testing.T) {
	newHarness(t)
	for mode, fallback := range map[string]bool{"": true, "auto": true, "native": false} {
		a := &App{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, backendFlag: mode}
		if err := a.Prepare(); err != nil {
			t.Fatal(err)
		}
		d, ok := a.B.D.(*native.Driver)
		if !ok {
			t.Fatalf("mode %q: driver %T, want native", mode, a.B.D)
		}
		if (d.Fallback != nil) != fallback {
			t.Errorf("mode %q: fallback %v", mode, d.Fallback)
		}
	}
	a := &App{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, backendFlag: "tools"}
	if err := a.Prepare(); err != nil || a.B.DriverName() != "tools" {
		t.Errorf("tools mode: %v %s", err, a.B.DriverName())
	}
	bad := &App{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, backendFlag: "pulse"}
	if err := bad.Prepare(); err == nil {
		t.Error("invalid --backend: want error")
	}
	// In-process runs (TUI palette) share the parent's driver.
	shared := &native.Driver{}
	sub := &App{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Runner: pw.NewFakeRunner(), Driver: shared}
	if err := sub.Prepare(); err != nil || sub.B.D != pw.Driver(shared) {
		t.Errorf("shared driver not used: %v %T", err, sub.B.D)
	}
}
