// Package paths resolves XDG locations and guards every file PipeFire writes.
//
// Hard rule: PipeFire never writes system configuration. All writes go through
// WriteFile / MkdirAll here, which refuse anything outside the user's XDG
// config, state and cache homes and anything under /etc or /usr.
package paths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// App is the application directory name.
const App = "pipefire"

func home() string {
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return "/"
}

func xdg(env, fallback string) string {
	if v := os.Getenv(env); v != "" && filepath.IsAbs(v) {
		return filepath.Clean(v)
	}
	return filepath.Join(home(), fallback)
}

// ConfigHome is $XDG_CONFIG_HOME or ~/.config.
func ConfigHome() string { return xdg("XDG_CONFIG_HOME", ".config") }

// StateHome is $XDG_STATE_HOME or ~/.local/state.
func StateHome() string { return xdg("XDG_STATE_HOME", ".local/state") }

// CacheHome is $XDG_CACHE_HOME or ~/.cache.
func CacheHome() string { return xdg("XDG_CACHE_HOME", ".cache") }

// RuntimeDir is $XDG_RUNTIME_DIR, or /run/user/<uid> when unset.
func RuntimeDir() string {
	if v := os.Getenv("XDG_RUNTIME_DIR"); v != "" {
		return v
	}
	return fmt.Sprintf("/run/user/%d", os.Getuid())
}

// ConfigDir is PipeFire's own config directory.
func ConfigDir() string { return filepath.Join(ConfigHome(), App) }

// ConfigFile is the default config file path.
func ConfigFile() string { return filepath.Join(ConfigDir(), "config.toml") }

// StateDir is PipeFire's state directory (snapshots, logs, backups).
func StateDir() string { return filepath.Join(StateHome(), App) }

// SnapshotDir holds graph/config snapshots.
func SnapshotDir() string { return filepath.Join(StateDir(), "snapshots") }

// LogDir holds logs of daemons PipeFire spawns standalone.
func LogDir() string { return filepath.Join(StateDir(), "logs") }

// PipeWireUserDir is $XDG_CONFIG_HOME/pipewire.
func PipeWireUserDir() string { return filepath.Join(ConfigHome(), "pipewire") }

// WirePlumberUserDir is $XDG_CONFIG_HOME/wireplumber.
func WirePlumberUserDir() string { return filepath.Join(ConfigHome(), "wireplumber") }

// WirePlumberStateDir is WirePlumber's own state (restored defaults, routes).
func WirePlumberStateDir() string { return filepath.Join(StateHome(), "wireplumber") }

// PipeWireSocket returns the path of a PipeWire socket by name.
func PipeWireSocket(name string) string {
	if d := os.Getenv("PIPEWIRE_RUNTIME_DIR"); d != "" {
		return filepath.Join(d, name)
	}
	return filepath.Join(RuntimeDir(), name)
}

// ErrForbidden is returned for writes outside the allowed roots.
var ErrForbidden = errors.New("refusing to write outside the user's XDG directories")

// forbiddenRoots are never writable, even if an XDG variable points there.
var forbiddenRoots = []string{"/etc", "/usr", "/lib", "/lib64", "/bin", "/sbin", "/boot", "/var/lib", "/opt"}

// allowedRoots returns the directories PipeFire may write under.
func allowedRoots() []string {
	return []string{ConfigHome(), StateHome(), CacheHome()}
}

// Guard returns an error unless path is inside an allowed root and outside
// every forbidden root. Symlinks in the existing part of the path are
// resolved first so a link cannot smuggle a write into /etc.
func Guard(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("%w: %s is not absolute", ErrForbidden, path)
	}
	real := resolveExisting(filepath.Clean(path))
	for _, f := range forbiddenRoots {
		if within(real, f) {
			return fmt.Errorf("%w: %s is under %s", ErrForbidden, path, f)
		}
	}
	for _, a := range allowedRoots() {
		ra := resolveExisting(a)
		if within(real, ra) && real != ra {
			for _, f := range forbiddenRoots {
				if within(ra, f) {
					return fmt.Errorf("%w: XDG root %s is under %s", ErrForbidden, a, f)
				}
			}
			return nil
		}
	}
	return fmt.Errorf("%w: %s", ErrForbidden, path)
}

// resolveExisting resolves symlinks in the longest existing prefix of p and
// re-appends the rest.
func resolveExisting(p string) string {
	rest := ""
	cur := p
	for {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

func within(p, root string) bool {
	root = filepath.Clean(root)
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

// MkdirAll creates dir after checking the guard.
func MkdirAll(dir string) error {
	if err := Guard(dir); err != nil {
		return err
	}
	return os.MkdirAll(dir, 0o755)
}

// WriteFile writes data atomically (temp file + rename) after checking the
// guard. Content is written with LF line endings as given; callers produce
// a trailing newline for text files.
func WriteFile(path string, data []byte, perm os.FileMode) error {
	if err := Guard(path); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}

// Remove deletes one file after checking the guard. Use it only for files
// PipeFire created itself (temporary files); user-visible files are moved to
// a backup with Move instead.
func Remove(path string) error {
	if err := Guard(path); err != nil {
		return err
	}
	return os.Remove(path)
}

// PipeWireDropInDir is the user's pipewire.conf.d drop-in directory.
func PipeWireDropInDir() string { return filepath.Join(PipeWireUserDir(), "pipewire.conf.d") }

// WirePlumberDropInDir is the user's wireplumber.conf.d fragment directory.
func WirePlumberDropInDir() string {
	return filepath.Join(WirePlumberUserDir(), "wireplumber.conf.d")
}

// Move renames src to dst; both ends must pass the guard.
func Move(src, dst string) error {
	if err := Guard(src); err != nil {
		return err
	}
	if err := Guard(dst); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.Rename(src, dst)
}
