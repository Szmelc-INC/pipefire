package doctor

import (
	"strings"
	"testing"

	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/ui"
)

// nativeStub poses as the native driver without a connection.
type nativeStub struct {
	pw.Tools
	detail string
}

func (nativeStub) Name() string             { return "native" }
func (n nativeStub) Status() (bool, string) { return true, n.detail }
func (fallbackStub) Status() (bool, string) { return false, "dial unix: no such file" }
func (fallbackStub) Name() string           { return "tools" }

type fallbackStub struct{ pw.Tools }

func TestBackendCheckAndToolsUnderNativeDriver(t *testing.T) {
	e, _ := env(t)
	// No pw-* tool installed at all.
	none := pw.NewFakeRunner()
	for _, tl := range pw.AllTools {
		none.Missing[tl.Name] = true
	}
	e.B = &pw.Backend{R: none, D: nativeStub{detail: "/run/user/1/pipewire-0-manager"}}
	for _, c := range checkTools(e) {
		if c.Level == ui.Fail {
			t.Errorf("native driver: missing pw-dump must not fail: %+v", c)
		}
	}
	if c := checkBackend(e)[0]; c.Level != ui.OK || !strings.Contains(c.Detail, "pipewire-0-manager") {
		t.Errorf("native: %+v", c)
	}

	e.B = &pw.Backend{R: none, D: fallbackStub{}}
	if c := checkBackend(e)[0]; c.Level != ui.Info || !strings.Contains(c.Detail, "no such file") {
		t.Errorf("fallback: %+v", c)
	}
	failed := false
	for _, c := range checkTools(e) {
		failed = failed || c.Level == ui.Fail
	}
	if !failed {
		t.Error("tools driver without pw-dump must fail the tools check")
	}
}
