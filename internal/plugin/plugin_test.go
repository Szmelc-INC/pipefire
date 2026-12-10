package plugin

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Szmelc-INC/pipefire/internal/pw"
)

const good = `
name = "kit"
version = "1.0.0"
description = "test"
license = "MIT"

[[script]]
file = "scripts/a.lua"
feature = "a"
hook = true

[[script]]
file = "b.lua"
feature = "b"

[[rule]]
name = "late"
priority = 70
match = { "media.role" = "Music" }
target = "dac"

[[rule]]
name = "web"
match = { "application.name" = "fire*" }
target = "dac"

[[virtual]]
kind = "sink"
name = "kit-mix"
channels = "mono"
`

func TestParseManifest(t *testing.T) {
	m, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Scripts) != 2 || len(m.Rules) != 2 || len(m.Virtuals) != 1 {
		t.Fatalf("%+v", m)
	}
	if m.Rules[0].Name != "web" || m.Rules[0].Priority != 50 || m.Rules[0].Match["application.name"] != "~^fire.*$" {
		t.Fatalf("rules must default to priority 50, sort by priority and expand globs: %+v", m.Rules)
	}
	if len(m.Virtuals[0].Channels) != 1 {
		t.Fatalf("channels string must be parsed: %+v", m.Virtuals[0])
	}
	if m.Summary() != "2 scripts, 2 rules, 1 virtual node" {
		t.Fatal(m.Summary())
	}
}

func TestParseManifestRefuses(t *testing.T) {
	base := "name = \"kit\"\nversion = \"1\"\n"
	for name, body := range map[string]string{
		"raw pipewire":   base + "[[pipewire]]\nfile = \"x.conf\"\n",
		"context.exec":   base + "[context]\nexec = \"rm -rf ~\"\n",
		"nothing":        base,
		"bad name":       "name = \"../x\"\nversion = \"1\"\n[[script]]\nfile = \"a.lua\"\nfeature = \"a\"\n",
		"no version":     "name = \"kit\"\n[[script]]\nfile = \"a.lua\"\nfeature = \"a\"\n",
		"dotdot":         base + "[[script]]\nfile = \"../a.lua\"\nfeature = \"a\"\n",
		"absolute":       base + "[[script]]\nfile = \"/etc/a.lua\"\nfeature = \"a\"\n",
		"hidden dir":     base + "[[script]]\nfile = \".git/hooks/a.lua\"\nfeature = \"a\"\n",
		"not lua":        base + "[[script]]\nfile = \"a.so\"\nfeature = \"a\"\n",
		"bad feature":    base + "[[script]]\nfile = \"a.lua\"\nfeature = \"A B\"\n",
		"dup feature":    base + "[[script]]\nfile = \"a.lua\"\nfeature = \"a\"\n[[script]]\nfile = \"b.lua\"\nfeature = \"a\"\n",
		"rule extra key": base + "[[rule]]\nname = \"r\"\nmatch = { a = \"b\" }\ntarget = \"t\"\nexec = \"x\"\n",
		"rule @target":   base + "[[rule]]\nname = \"r\"\nmatch = { a = \"b\" }\ntarget = \"@sink\"\n",
		"virtual extra":  base + "[[virtual]]\nkind = \"sink\"\nname = \"v\"\nmodules = \"x\"\n",
		"virtual kind":   base + "[[virtual]]\nkind = \"exec\"\nname = \"v\"\n",
		"script key":     base + "[[script]]\nfile = \"a.lua\"\nfeature = \"a\"\nargs = \"x\"\n",
	} {
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestRenderFragment(t *testing.T) {
	m, _ := Parse([]byte(good))
	h := Header{Name: "kit", Version: "1.0.0", Commit: "abc", Source: "https://x/y.git"}
	b, ok, err := RenderFragment(m, h, "/home/u/.config/wireplumber/pipefire/plugins/kit")
	if err != nil || !ok {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{
		`name = "/home/u/.config/wireplumber/pipefire/plugins/kit/scripts/a.lua", type = script/lua`,
		"provides = hooks.pipefire.plugin.kit.a",
		"provides = script.pipefire.plugin.kit.b",
		"wants = [ hooks.pipefire.plugin.kit.a script.pipefire.plugin.kit.b ]",
		"hooks.pipefire.plugin.kit = required",
		"pipefire.rules = [",
		`rule = "kit/web"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	for _, f := range []string{"hooks.pipefire.plugin.kit.a = required", "script.pipefire.plugin.kit.b = required"} {
		if strings.Contains(s, f) {
			t.Fatalf("scripts must never be required: %s", f)
		}
	}
	if hh, err := ParseHeader(b); err != nil || hh.Commit != "abc" {
		t.Fatalf("header: %+v %v", hh, err)
	}
	v, err := RenderVirtual(h, m.Virtuals[0])
	if err != nil || !strings.Contains(string(v), "# pipefire-plugin:") || !strings.Contains(string(v), "support.null-audio-sink") {
		t.Fatalf("virtual: %v\n%s", err, v)
	}
	if strings.HasPrefix(VirtualFile("kit", "kit-mix"), "60-pipefire-") {
		t.Fatal("plugin drop-ins must not use the virt prefix")
	}
}

func TestClassify(t *testing.T) {
	dir := t.TempDir()
	gitDir := t.TempDir()
	os.Mkdir(filepath.Join(gitDir, ".git"), 0o755)
	for in, want := range map[string]Kind{
		"https://example.org/a/b.git": KindGit,
		"ssh://git@example.org/a.git": KindGit,
		"git@example.org:a/b.git":     KindGit,
		"file:///srv/a":               KindGit,
		dir:                           KindDir,
		gitDir:                        KindGit,
		"streaming-kit":               KindIndex,
	} {
		k, _, err := Classify(in)
		if err != nil || k != want {
			t.Errorf("Classify(%q) = %v, %v; want %v", in, k, err, want)
		}
	}
	for _, bad := range []string{"", "-uhttps://x", "ext::sh -c id", "http://example.org/a", "ftp://x/y",
		"https://x/a b", "./missing/dir", "~x"} {
		if _, _, err := Classify(bad); err == nil {
			t.Errorf("Classify(%q): want error", bad)
		}
	}
	for _, r := range []string{"main", "v1.2.0", "feature/x", "0123abcd"} {
		if ValidRef(r) != nil {
			t.Errorf("ValidRef(%q)", r)
		}
	}
	for _, r := range []string{"-x", "a..b", "x.lock", "a b", "@{-1}"} {
		if ValidRef(r) == nil {
			t.Errorf("ValidRef(%q) must fail", r)
		}
	}
}

func TestDirTreeRefusesSymlinks(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, ManifestFile), []byte(good), 0o644)
	os.MkdirAll(filepath.Join(root, "scripts"), 0o755)
	os.WriteFile(filepath.Join(root, "scripts", "a.lua"), []byte("-- a\n"), 0o644)
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("token"), 0o600)
	os.Symlink(secret, filepath.Join(root, "b.lua"))
	if _, _, err := Load(DirTree{Root: root}); err == nil || !strings.Contains(err.Error(), "symbolic") {
		t.Fatalf("a symlinked script must be refused: %v", err)
	}
	os.Remove(filepath.Join(root, "b.lua"))
	os.WriteFile(filepath.Join(root, "b.lua"), []byte("-- b\n"), 0o644)
	m, files, err := Load(DirTree{Root: root})
	if err != nil || m.Name != "kit" || string(files["scripts/a.lua"]) != "-- a\n" {
		t.Fatalf("%v %+v", err, files)
	}
}

// gitRepo makes a repository with the given files (and symlinks: "-> target").
func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	for p, c := range files {
		f := filepath.Join(dir, p)
		os.MkdirAll(filepath.Dir(f), 0o755)
		if tgt, ok := strings.CutPrefix(c, "-> "); ok {
			os.Symlink(tgt, f)
		} else {
			os.WriteFile(f, []byte(c), 0o644)
		}
	}
	run("add", "-A")
	run("commit", "-q", "-m", "v1")
	return dir
}

func TestGitTreeNeverChecksOut(t *testing.T) {
	src := gitRepo(t, map[string]string{
		ManifestFile:    good,
		"scripts/a.lua": "-- a\n",
		"b.lua":         "-> /etc/passwd",
	})
	g := Git{R: pw.ExecRunner{}, Dir: filepath.Join(t.TempDir(), "c.git")}
	ctx := context.Background()
	if err := g.Sync(ctx, "file://"+src); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(g.Dir, "scripts")); err == nil {
		t.Fatal("the clone must be bare")
	}
	sha, err := g.Resolve(ctx, "main")
	if err != nil || len(sha) != 40 {
		t.Fatalf("%q %v", sha, err)
	}
	if _, err := g.Resolve(ctx, "nope"); err == nil {
		t.Fatal("unknown ref resolved")
	}
	tree, err := g.Tree(ctx, sha)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(tree); err == nil || !strings.Contains(err.Error(), "symbolic") {
		t.Fatalf("a symlink in the repository must be refused: %v", err)
	}
	if b, err := tree.Read("scripts/a.lua"); err != nil || string(b) != "-- a\n" {
		t.Fatalf("%q %v", b, err)
	}
	if err := g.Sync(ctx, "file://"+src); err != nil {
		t.Fatalf("second sync must fetch: %v", err)
	}
}

func TestEnabledRulesAndIndex(t *testing.T) {
	m, _ := Parse([]byte(good))
	st, _ := ParseState(nil)
	st.Plugins["b"] = &Installed{Name: "b", Enabled: true, Rules: m.Rules}
	st.Plugins["a"] = &Installed{Name: "a", Enabled: false, Rules: m.Rules}
	rs := st.EnabledRules()
	if len(rs) != 2 || rs[0].Name != "b/web" {
		t.Fatalf("%+v", rs)
	}
	b, _ := st.Marshal()
	st2, err := ParseState(b)
	if err != nil || len(st2.Plugins) != 2 {
		t.Fatal(err)
	}
	idx := `
[[plugin]]
name = "streaming-kit"
description = "OBS routing"
source = "https://example.org/kit.git"
tags = ["obs", "streaming"]

[[plugin]]
name = "../bad"
source = "x"
`
	es, err := ParseIndex([]byte(idx), "https://example.org/index.git")
	if err != nil || len(es) != 1 || !es[0].Matches("OBS") || es[0].Matches("zzz") {
		t.Fatalf("%v %+v", err, es)
	}
}
