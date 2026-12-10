package native

import (
	"os"
	"path/filepath"
	"strings"
)

// DefaultRemote is libpipewire's PW_DEFAULT_REMOTE.
const DefaultRemote = "pipewire-0"

// systemRuntimeDir is libpipewire's DEFAULT_SYSTEM_RUNTIME_DIR.
const systemRuntimeDir = "/run/pipewire"

// SocketCandidates returns the socket paths to try, in order, resolved the
// way libpipewire does it (module-protocol-native/local-socket.c):
//
//   - the remote name is $PIPEWIRE_REMOTE (a name, a path, an @abstract
//     name, or a JSON array of those), else "pipewire-0";
//   - as a manager, "<name>-manager" is tried before "<name>";
//   - a relative name is looked up in $PIPEWIRE_RUNTIME_DIR (or, only when
//     that is unset, $XDG_RUNTIME_DIR, then $USERPROFILE), then in
//     /run/pipewire.
//
// So a private daemon started with its own PIPEWIRE_RUNTIME_DIR is the one
// PipeFire talks to, never the user's.
func SocketCandidates(getenv func(string) (string, bool)) []string {
	if getenv == nil {
		getenv = os.LookupEnv
	}
	remote, _ := getenv("PIPEWIRE_REMOTE")
	if remote == "" {
		remote = DefaultRemote
	}
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, name := range remoteNames(remote) {
		names := []string{name}
		if !strings.HasSuffix(name, "-manager") {
			names = []string{name + "-manager", name}
		}
		for _, n := range names {
			if strings.HasPrefix(n, "/") || strings.HasPrefix(n, "@") {
				add(n)
				continue
			}
			dir, ok := getenv("PIPEWIRE_RUNTIME_DIR")
			if !ok {
				if dir, ok = getenv("XDG_RUNTIME_DIR"); !ok {
					dir, ok = getenv("USERPROFILE")
				}
			}
			if ok && dir != "" {
				add(filepath.Join(dir, n))
			}
			add(filepath.Join(systemRuntimeDir, n))
		}
	}
	return out
}

// remoteNames splits a remote that may be a JSON array ("[ a, \"b\" ]").
func remoteNames(remote string) []string {
	s := strings.TrimSpace(remote)
	if !strings.HasPrefix(s, "[") {
		return []string{remote}
	}
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		if f = strings.Trim(f, `"`); f != "" {
			out = append(out, f)
		}
	}
	return out
}
