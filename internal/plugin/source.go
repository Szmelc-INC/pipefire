package plugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Szmelc-INC/pipefire/internal/pw"
)

// Kind is where a plugin comes from.
type Kind int

const (
	KindGit   Kind = iota // a Git URL or a local Git repository
	KindDir               // a plain local directory (plugin authoring)
	KindIndex             // a name to look up in the configured indexes
)

var (
	scpRe  = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:[A-Za-z0-9._/~-]+$`)
	refRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)
	nameOK = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,47}$`)
)

// Classify decides what a source argument is. URLs are limited to https,
// ssh, scp-like and file transports; anything that could be read as a git
// option or a remote helper (ext::) is refused.
func Classify(s string) (Kind, string, error) {
	if s == "" || strings.HasPrefix(s, "-") || strings.Contains(s, "::") {
		return 0, "", fmt.Errorf("refusing source %q", s)
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return 0, "", fmt.Errorf("source %q contains spaces or control characters", s)
		}
	}
	for _, p := range []string{"https://", "ssh://", "file://"} {
		if strings.HasPrefix(s, p) {
			return KindGit, s, nil
		}
	}
	if strings.Contains(s, "://") {
		return 0, "", fmt.Errorf("unsupported transport in %q (use https://, ssh://, file:// or a path)", s)
	}
	if scpRe.MatchString(s) {
		return KindGit, s, nil
	}
	if fi, err := os.Stat(s); err == nil && fi.IsDir() {
		abs, err := filepath.Abs(s)
		if err != nil {
			return 0, "", err
		}
		if _, err := os.Stat(filepath.Join(abs, ".git")); err == nil {
			return KindGit, abs, nil
		}
		return KindDir, abs, nil
	}
	if strings.ContainsAny(s, "/.~") {
		return 0, "", fmt.Errorf("%q is not a directory or a supported URL", s)
	}
	if !nameOK.MatchString(s) {
		return 0, "", fmt.Errorf("invalid plugin name %q", s)
	}
	return KindIndex, s, nil
}

// ValidRef accepts branch, tag and commit names.
func ValidRef(ref string) error {
	if !refRe.MatchString(ref) || strings.Contains(ref, "..") || strings.HasSuffix(ref, ".lock") {
		return fmt.Errorf("invalid ref %q", ref)
	}
	return nil
}

// CacheKey names the bare clone of a URL in the cache.
func CacheKey(url string) string {
	s := sha256.Sum256([]byte(url))
	return hex.EncodeToString(s[:8]) + ".git"
}

// Tree is a read-only view of one plugin revision.
type Tree interface {
	// Commit is the pinned commit, or "" for a local directory.
	Commit() string
	// Read returns a regular file's content; symlinks, submodules and
	// directories are refused.
	Read(path string) ([]byte, error)
}

// Git drives git through a Runner on a bare clone at Dir. The untrusted
// tree is never checked out: files are read from the object store, so no
// checkout filter, hook or symlink ever runs or lands on disk.
type Git struct {
	R   pw.Runner
	Dir string
}

// base hardens every call: only https/ssh/file transports, no hooks.
func (g Git) args(args ...string) []string {
	out := []string{
		"-c", "protocol.allow=never",
		"-c", "protocol.https.allow=always",
		"-c", "protocol.ssh.allow=always",
		"-c", "protocol.file.allow=always",
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "submodule.recurse=false",
	}
	if g.Dir != "" {
		out = append(out, "--git-dir="+g.Dir)
	}
	return append(out, args...)
}

func (g Git) run(ctx context.Context, args ...string) ([]byte, error) {
	o, err := g.R.Run(ctx, "git", g.args(args...)...)
	if err != nil {
		var te *pw.ToolError
		if errors.As(err, &te) && strings.TrimSpace(te.Stderr) != "" {
			return o, fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(lastLine(te.Stderr)))
		}
		return o, err
	}
	return o, nil
}

func lastLine(s string) string {
	ls := strings.Split(strings.TrimSpace(s), "\n")
	return ls[len(ls)-1]
}

// Sync clones url into Dir (bare) or fetches it again. The caller has
// checked Dir's parent with the path guard.
func (g Git) Sync(ctx context.Context, url string) error {
	if _, err := os.Stat(filepath.Join(g.Dir, "HEAD")); err == nil {
		_, err := g.run(ctx, "fetch", "--quiet", "--prune", "--force", "--tags", "--", url,
			"+refs/heads/*:refs/heads/*")
		return err
	}
	dir := g.Dir
	g.Dir = ""
	_, err := g.run(ctx, "clone", "--bare", "--quiet", "--", url, dir)
	return err
}

// Resolve turns a ref ("" = the default branch) into a commit id.
func (g Git) Resolve(ctx context.Context, ref string) (string, error) {
	if ref == "" {
		ref = "HEAD"
	} else if err := ValidRef(ref); err != nil {
		return "", err
	}
	o, err := g.run(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	sha := strings.TrimSpace(string(o))
	if err != nil || len(sha) < 40 {
		return "", fmt.Errorf("ref %q not found in the repository", ref)
	}
	return sha, nil
}

// Tree lists the files of commit sha.
func (g Git) Tree(ctx context.Context, sha string) (Tree, error) {
	o, err := g.run(ctx, "ls-tree", "-r", "-z", "--full-tree", sha)
	if err != nil {
		return nil, err
	}
	t := &gitTree{g: g, ctx: ctx, sha: sha, modes: map[string]string{}}
	for _, ent := range bytes.Split(o, []byte{0}) {
		meta, p, ok := strings.Cut(string(ent), "\t")
		if !ok {
			continue
		}
		if f := strings.Fields(meta); len(f) == 3 {
			t.modes[p] = f[0]
		}
	}
	return t, nil
}

type gitTree struct {
	g     Git
	ctx   context.Context
	sha   string
	modes map[string]string
}

func (t *gitTree) Commit() string { return t.sha }

func (t *gitTree) Read(p string) ([]byte, error) {
	switch t.modes[p] {
	case "100644", "100755":
	case "":
		return nil, fmt.Errorf("%s: not in commit %.12s", p, t.sha)
	case "120000":
		return nil, fmt.Errorf("%s: symbolic links are not allowed", p)
	default:
		return nil, fmt.Errorf("%s: not a regular file", p)
	}
	o, err := t.g.run(t.ctx, "cat-file", "blob", t.sha+":"+p)
	if err != nil {
		return nil, err
	}
	if len(o) > maxScriptSize {
		return nil, fmt.Errorf("%s: larger than %d KiB", p, maxScriptSize>>10)
	}
	return o, nil
}

// DirTree reads a plain local directory (no commit pinning).
type DirTree struct{ Root string }

// Commit implements Tree.
func (DirTree) Commit() string { return "" }

// Read implements Tree.
func (d DirTree) Read(p string) ([]byte, error) {
	if p != ManifestFile {
		if err := ValidFile(p); err != nil {
			return nil, err
		}
	}
	f := filepath.Join(d.Root, filepath.FromSlash(p))
	cur := d.Root
	for _, part := range strings.Split(p, "/") {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%s: symbolic links are not allowed", p)
		}
	}
	fi, err := os.Lstat(f)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", p)
	}
	if fi.Size() > maxScriptSize {
		return nil, fmt.Errorf("%s: larger than %d KiB", p, maxScriptSize>>10)
	}
	return os.ReadFile(f)
}

// Load reads the manifest and the listed scripts of a tree.
func Load(t Tree) (Manifest, map[string][]byte, error) {
	data, err := t.Read(ManifestFile)
	if err != nil {
		return Manifest{}, nil, fmt.Errorf("no usable %s: %w", ManifestFile, err)
	}
	m, err := Parse(data)
	if err != nil {
		return Manifest{}, nil, err
	}
	files := map[string][]byte{}
	for _, s := range m.Scripts {
		b, err := t.Read(s.File)
		if err != nil {
			return Manifest{}, nil, err
		}
		if !isText(b) {
			return Manifest{}, nil, fmt.Errorf("%s: not a text file", s.File)
		}
		files[s.File] = b
	}
	return m, files, nil
}

func isText(b []byte) bool {
	return !bytes.ContainsRune(b, 0)
}
