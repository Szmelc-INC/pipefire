package paths

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func setXDG(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	return root
}

func TestGuardRefusesSystemPaths(t *testing.T) {
	setXDG(t)
	for _, p := range []string{
		"/etc/pipewire/pipewire.conf",
		"/usr/share/wireplumber/main.lua.d/x.lua",
		"/tmp/elsewhere",
		"relative/path",
	} {
		if err := Guard(p); !errors.Is(err, ErrForbidden) {
			t.Errorf("Guard(%q) = %v, want ErrForbidden", p, err)
		}
	}
}

func TestGuardAllowsXDG(t *testing.T) {
	setXDG(t)
	for _, p := range []string{
		filepath.Join(PipeWireUserDir(), "pipewire.conf.d", "50-pipefire.conf"),
		filepath.Join(WirePlumberUserDir(), "wireplumber.conf.d", "50-pipefire.conf"),
		filepath.Join(SnapshotDir(), "x.json"),
	} {
		if err := Guard(p); err != nil {
			t.Errorf("Guard(%q) = %v", p, err)
		}
	}
	if err := Guard(ConfigHome()); err == nil {
		t.Error("the XDG root itself must not be a write target")
	}
}

func TestGuardFollowsSymlinks(t *testing.T) {
	setXDG(t)
	dir := PipeWireUserDir()
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", dir); err != nil {
		t.Skip("symlink unsupported:", err)
	}
	if err := Guard(filepath.Join(dir, "pipewire.conf")); !errors.Is(err, ErrForbidden) {
		t.Fatalf("symlink into /etc must be refused, got %v", err)
	}
}

func TestGuardRefusesXDGPointingAtEtc(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/etc")
	if err := Guard("/etc/pipewire/x.conf"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("XDG_CONFIG_HOME=/etc must not open /etc, got %v", err)
	}
}

func TestWriteFileAtomic(t *testing.T) {
	setXDG(t)
	p := filepath.Join(SnapshotDir(), "a.json")
	if err := WriteFile(p, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil || string(b) != "{}\n" {
		t.Fatalf("read back %q %v", b, err)
	}
	if err := WriteFile("/etc/pipefire-test", []byte("x"), 0o644); !errors.Is(err, ErrForbidden) {
		t.Fatalf("want ErrForbidden, got %v", err)
	}
}
