package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, s string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTemplateParses(t *testing.T) {
	c, _, err := Load(write(t, Template))
	if err != nil {
		t.Fatal(err)
	}
	if c.Snapshots.Keep != 50 || c.Exec.Timeout.Duration != 8*time.Second || c.UI.Color != "auto" {
		t.Fatalf("%+v", c)
	}
}

func TestOverrides(t *testing.T) {
	c, _, err := Load(write(t, "[ui]\ncolor = \"never\"\n[ui.colors]\naccent = \"#000000\"\n[doctor]\nskip = [\"xruns\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.UI.Color != "never" || c.UI.Colors.Accent != "#000000" || c.Doctor.Skip[0] != "xruns" {
		t.Fatalf("%+v", c)
	}
}

func TestUnknownKeyRejected(t *testing.T) {
	_, _, err := Load(write(t, "[ui]\ncolour = \"never\"\n"))
	if err == nil || !strings.Contains(err.Error(), "unknown key") {
		t.Fatalf("got %v", err)
	}
}

func TestInvalidValues(t *testing.T) {
	for _, s := range []string{
		"[ui]\ncolor = \"rainbow\"\n",
		"[snapshots]\nkeep = 0\n",
		"[exec]\ntimeout = \"soon\"\n",
		"[tui]\nrefresh = \"1ms\"\n",
	} {
		if _, _, err := Load(write(t, s)); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestMissingDefaultIsFine(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if _, _, err := Load(""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load("/nonexistent/pipefire.toml"); err == nil {
		t.Fatal("explicit missing path must error")
	}
}
