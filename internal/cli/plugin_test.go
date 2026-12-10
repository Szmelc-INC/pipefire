package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Szmelc-INC/pipefire/internal/paths"
	"github.com/Szmelc-INC/pipefire/internal/plugin"
	"github.com/Szmelc-INC/pipefire/internal/pw"
)

const kitManifest = `
name = "kit"
version = "1.0.0"
description = "test kit"

[[script]]
file = "scripts/hello.lua"
feature = "hello"
hook = true

[[rule]]
name = "web"
match = { "application.name" = "Firefox" }
target = "alsa_output.pci-0000_00_1f.3.analog-stereo"

[[virtual]]
kind = "sink"
name = "kit-mix"
`

// pluginDir writes a plugin source directory.
func pluginDir(t *testing.T, manifest, script string) string {
	t.Helper()
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "scripts"), 0o755)
	os.WriteFile(filepath.Join(d, plugin.ManifestFile), []byte(manifest), 0o644)
	os.WriteFile(filepath.Join(d, "scripts", "hello.lua"), []byte(script), 0o644)
	return d
}

func fragPath(name string) string {
	return filepath.Join(paths.WirePlumberDropInDir(), plugin.FragmentName(name))
}

func TestPluginInstallNeedsReview(t *testing.T) {
	h := newHarness(t)
	src := pluginDir(t, kitManifest, "-- SCRIPT-BODY\n")

	if code := h.run("plugin", "install", src); code == 0 {
		t.Fatal("an install without --yes must not succeed")
	}
	h.mustContain("SCRIPT-BODY", "nothing was installed", "--yes", "1 script, 1 rule, 1 virtual node")
	if exists(fragPath("kit")) || exists(pluginStatePath()) || exists(ruleHookPath()) {
		t.Fatal("review wrote files")
	}
	if code := h.run("--json", "plugin", "install", src); code == 0 {
		t.Fatal("json review must exit non-zero")
	}
	var out changeJSON
	if err := json.Unmarshal(h.out.Bytes(), &out); err != nil || !out.NeedsConfirmation || out.Done ||
		out.Review["scripts/hello.lua"] != "-- SCRIPT-BODY\n" {
		t.Fatalf("review json: %v %+v", err, out)
	}
	if code := h.run("plugin", "install", src, "--dry-run"); code != 0 || exists(fragPath("kit")) {
		t.Fatalf("dry run: exit %d", code)
	}

	if code := h.run("plugin", "install", src, "--yes"); code != 0 {
		t.Fatalf("exit %d: %s %s", code, h.out, h.err)
	}
	frag, _ := os.ReadFile(fragPath("kit"))
	script := filepath.Join(pluginScriptDir("kit"), "scripts", "hello.lua")
	vfile := filepath.Join(paths.PipeWireDropInDir(), plugin.VirtualFile("kit", "kit-mix"))
	if !strings.Contains(string(frag), script) || !exists(script) || !exists(vfile) || !exists(ruleHookPath()) {
		t.Fatalf("files missing; fragment:\n%s", frag)
	}
	h.mustContain("pipefire restart") // virtual node: the stack must restart
	if len(h.f.CallsWithPrefix("pw-config -N -n ")) < 2 {
		t.Fatal("fragment and drop-in must be syntax-checked")
	}

	// The user's virtual-node list never shows plugin drop-ins.
	h.run("virtual", "list")
	if strings.Contains(h.out.String(), "kit-mix") {
		t.Fatal("plugin drop-in listed as a user virtual node")
	}
	h.run("--json", "plugin", "list")
	var rows []plugin.Installed
	if err := json.Unmarshal(h.out.Bytes(), &rows); err != nil || len(rows) != 1 || !rows[0].Enabled || rows[0].Commit != "" {
		t.Fatalf("list: %v %+v", err, rows)
	}
	// Plugin rules count for rule list / test.
	h.run("rule", "test")
	h.mustContain("kit/web", "routed")

	if code := h.run("plugin", "install", src, "--yes"); code == 0 {
		t.Fatal("a second install must point to update")
	}
	h.mustContain("plugin update kit")
}

func TestPluginRefusesNodeCollisions(t *testing.T) {
	h := newHarness(t)
	live := strings.Replace(kitManifest, `name = "kit-mix"`, `name = "Firefox"`, 1)
	if code := h.run("plugin", "install", pluginDir(t, live, "--\n"), "--yes"); code == 0 {
		t.Fatal("a node name in the live graph must be refused")
	}
	if code := h.run("create", "sink", "kit-mix"); code != 0 {
		t.Fatal(h.err)
	}
	if code := h.run("plugin", "install", pluginDir(t, kitManifest, "--\n"), "--yes"); code == 0 {
		t.Fatal("a node name of a user virtual node must be refused")
	}
	h.mustContain("already used by virtual node kit-mix")
	if exists(fragPath("kit")) {
		t.Fatal("files written despite the collision")
	}
}

func TestPluginToggleRemoveAndSharedHook(t *testing.T) {
	h := newHarness(t)
	src := pluginDir(t, kitManifest, "--\n")
	if code := h.run("plugin", "install", src, "--yes"); code != 0 {
		t.Fatal(h.err)
	}
	// A user rule comes and goes: the hook stays for the plugin's rule.
	if code := h.run("rule", "add", "mine", "--app", "x", "--to", testSink); code != 0 {
		t.Fatal(h.err)
	}
	if code := h.run("rule", "rm", "mine"); code != 0 {
		t.Fatal(h.err)
	}
	if !exists(ruleHookPath()) {
		t.Fatal("removing the last user rule must keep the hook while a plugin has rules")
	}
	h.run("rule", "sync")
	if !exists(ruleHookPath()) {
		t.Fatal("sync must keep the hook for plugin rules")
	}

	vfile := filepath.Join(paths.PipeWireDropInDir(), plugin.VirtualFile("kit", "kit-mix"))
	if code := h.run("plugin", "disable", "kit"); code != 0 {
		t.Fatal(h.err)
	}
	if exists(fragPath("kit")) || exists(vfile) {
		t.Fatal("disable must park the fragment and drop-ins")
	}
	h.run("--json", "rule", "test")
	if strings.Contains(h.out.String(), "kit/web") {
		t.Fatal("a disabled plugin's rules must not count")
	}
	if code := h.run("plugin", "enable", "kit"); code != 0 {
		t.Fatal(h.err)
	}
	if !exists(fragPath("kit")) || !exists(vfile) {
		t.Fatal("enable must restore the parked files")
	}

	if code := h.run("plugin", "rm", "kit"); code != 0 {
		t.Fatal(h.err)
	}
	if exists(fragPath("kit")) || exists(vfile) || exists(ruleHookPath()) || exists(ruleScriptPath()) {
		t.Fatal("remove must take the plugin and the now unused hook away")
	}
	st, _ := loadPlugins()
	if len(st.Plugins) != 0 {
		t.Fatal("state still lists the plugin")
	}
	if len(removedFiles(t)) < 5 {
		t.Fatalf("every file is backed up: %v", removedFiles(t))
	}
}

// gitRunner runs real git (local repositories only) and fakes the rest.
type gitRunner struct{ *pw.FakeRunner }

func (g gitRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == "git" {
		return pw.ExecRunner{}.Run(ctx, name, args...)
	}
	return g.FakeRunner.Run(ctx, name, args...)
}

func (g gitRunner) Has(name string) bool { return name == "git" || g.FakeRunner.Has(name) }

func gitInit(t *testing.T, dir string) func(args ...string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	run := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	return run
}

func TestPluginUpdateFromGit(t *testing.T) {
	h := newHarness(t)
	src := pluginDir(t, strings.Replace(kitManifest, "[[virtual]]\nkind = \"sink\"\nname = \"kit-mix\"\n", "", 1), "-- v1\n")
	git := gitInit(t, src)
	git("add", "-A")
	git("commit", "-q", "-m", "v1")
	r := gitRunner{h.f}
	url := "file://" + src

	if code := runWith(h, r, "plugin", "install", url, "--yes"); code != 0 {
		t.Fatalf("exit %d: %s %s", code, h.out, h.err)
	}
	st, _ := loadPlugins()
	c1 := st.Plugins["kit"].Commit
	if len(c1) != 40 {
		t.Fatalf("install must pin a commit: %+v", st.Plugins["kit"])
	}
	runWith(h, r, "plugin", "update", "kit")
	h.mustContain("up to date")

	os.WriteFile(filepath.Join(src, "scripts", "hello.lua"), []byte("-- v2\n"), 0o644)
	git("commit", "-q", "-am", "v2")
	if code := runWith(h, r, "plugin", "update", "kit"); code == 0 {
		t.Fatal("an update without --yes is a review")
	}
	h.mustContain("-- v2", "nothing was updated")
	script := filepath.Join(pluginScriptDir("kit"), "scripts", "hello.lua")
	if b, _ := os.ReadFile(script); string(b) != "-- v1\n" {
		t.Fatal("review changed the installed script")
	}
	if code := runWith(h, r, "plugin", "update", "kit", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s %s", code, h.out, h.err)
	}
	st, _ = loadPlugins()
	if b, _ := os.ReadFile(script); string(b) != "-- v2\n" || st.Plugins["kit"].Commit == c1 || st.Plugins["kit"].Updated.IsZero() {
		t.Fatalf("update not applied: %+v", st.Plugins["kit"])
	}
}

func TestPluginSearchAndInstallByName(t *testing.T) {
	h := newHarness(t)
	src := pluginDir(t, strings.Replace(kitManifest, "[[virtual]]\nkind = \"sink\"\nname = \"kit-mix\"\n", "", 1), "--\n")
	git := gitInit(t, src)
	git("add", "-A")
	git("commit", "-q", "-m", "v1")

	idx := t.TempDir()
	gi := gitInit(t, idx)
	os.WriteFile(filepath.Join(idx, plugin.IndexFile), []byte(
		"[[plugin]]\nname = \"kit\"\ndescription = \"Firefox routing kit\"\nsource = \"file://"+src+"\"\ntags = [\"browser\"]\n"), 0o644)
	gi("add", "-A")
	gi("commit", "-q", "-m", "index")
	if err := paths.WriteFile(paths.ConfigFile(), []byte("[plugins]\nindexes = [\"file://"+idx+"\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := gitRunner{h.f}

	if code := runWith(h, r, "plugin", "search", "browser"); code != 0 {
		t.Fatalf("exit %d: %s %s", code, h.out, h.err)
	}
	h.mustContain("kit", "Firefox routing kit")
	if code := runWith(h, r, "plugin", "install", "kit", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s %s", code, h.out, h.err)
	}
	h.mustContain("found in index")
	if !exists(fragPath("kit")) {
		t.Fatal("install by index name wrote nothing")
	}
}

func TestPluginSearchWithoutIndexes(t *testing.T) {
	h := newHarness(t)
	if code := h.run("plugin", "search"); code == 0 {
		t.Fatal("search needs configured indexes")
	}
	h.mustContain("no plugin indexes configured")
}
