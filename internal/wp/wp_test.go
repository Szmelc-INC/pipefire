package wp

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func rule() Rule {
	return Rule{Name: "music", Priority: 50, Match: map[string]string{"application.name": "Spotify"}, Target: "dac"}
}

func TestGlobValue(t *testing.T) {
	for in, want := range map[string]string{
		"Spotify":     "Spotify",
		"fire*":       "~^fire.*$",
		"a.b?":        `~^a\.b.$`,
		"~^raw[0-9]$": "~^raw[0-9]$",
	} {
		if got := GlobValue(in); got != want {
			t.Errorf("GlobValue(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidate(t *testing.T) {
	bad := map[string]func(*Rule){
		"name":     func(r *Rule) { r.Name = "../x" },
		"priority": func(r *Rule) { r.Priority = 100 },
		"no match": func(r *Rule) { r.Match = nil },
		"key":      func(r *Rule) { r.Match = map[string]string{"a = b": "x"} },
		"newline":  func(r *Rule) { r.Match = map[string]string{"a": "x\ny"} },
		"regex":    func(r *Rule) { r.Match = map[string]string{"a": "~(["} },
		"target@":  func(r *Rule) { r.Target = "@sink" },
		"empty":    func(r *Rule) { r.Target = "" },
	}
	for name, mut := range bad {
		r := rule()
		mut(&r)
		if err := r.Validate(); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	if err := rule().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestRenderParseRoundTripAndEscaping(t *testing.T) {
	r := rule()
	r.Match["media.name"] = `x" } ] evil = { "`
	r.Target = `odd\name"`
	b, err := Render(r)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{
		"pipefire.rules = [",
		`application.name = "Spotify"`,
		`media.name = "x\" } ] evil = { \""`,
		`pipefire-route = { rule = "music", target = "odd\\name\"" }`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	got, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.Target != r.Target || got.Match["media.name"] != r.Match["media.name"] || got.Priority != 50 {
		t.Fatalf("round trip: %+v", got)
	}
	if FileName(r) != "61-pipefire-rule-50-music.conf" {
		t.Fatal(FileName(r))
	}
}

func TestScanOwnership(t *testing.T) {
	good, _ := Render(rule())
	files := map[string][]byte{
		FileName(rule()):                      good,
		"61-pipefire-rule-10-music.conf":      good, // name does not match its rule
		"61-pipefire-rule-50-hand.conf":       []byte("pipefire.rules = []\n"),
		"50-mine.conf":                        []byte("x = 1\n"),
		"61-pipefire-rule-20-other.conf.save": good,
	}
	ents := Scan("/d", files)
	if len(ents) != 3 {
		t.Fatalf("want 3 managed-prefix entries, got %+v", ents)
	}
	var ok, bad int
	for _, e := range ents {
		if e.Rule != nil {
			ok++
		} else {
			bad++
		}
	}
	if ok != 1 || bad != 2 {
		t.Fatalf("ok=%d bad=%d: %+v", ok, bad, ents)
	}
}

func TestMatchesAndPick(t *testing.T) {
	a := Rule{Name: "a", Priority: 10, Match: map[string]string{"application.name": GlobValue("fire*")}, Target: "gone"}
	b := Rule{Name: "b", Priority: 50, Match: map[string]string{"application.process.binary": "firefox"}, Target: "dac"}
	c := Rule{Name: "c", Priority: 60, Match: map[string]string{"media.role": "Music"}, Target: "dac"}
	props := map[string]string{"application.name": "firefox", "application.process.binary": "firefox"}
	if !a.Matches(props) || !b.Matches(props) || c.Matches(props) {
		t.Fatal("matches")
	}
	if a.Matches(map[string]string{"application.name": "Firefox"}) {
		t.Fatal("glob must be case-sensitive and anchored")
	}
	exists := func(n string) bool { return n == "dac" }
	win, matched := Pick([]Rule{a, b, c}, props, exists)
	if win == nil || win.Name != "b" || len(matched) != 2 {
		t.Fatalf("an absent target must fall through to the next rule: %v %v", win, matched)
	}
	if win, _ := Pick([]Rule{a}, props, exists); win != nil {
		t.Fatal("no winner when every target is absent")
	}
}

func TestRenderHook(t *testing.T) {
	if _, err := RenderHook("relative/route.lua"); err == nil {
		t.Fatal("relative path must be refused")
	}
	b, err := RenderHook("/home/u/.config/wireplumber/pipefire/route.lua")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{
		`name = "/home/u/.config/wireplumber/pipefire/route.lua", type = script/lua`,
		"provides = " + Feature,
		"wants = [ " + Feature + " ]",
		Virtual + " = required",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, Feature+" = required") {
		t.Fatal("the script itself must never be required: a broken script would stop WirePlumber")
	}
	h, err := ParseHook(b)
	if err != nil || h.Sum != ScriptSum() {
		t.Fatalf("hook marker: %+v %v", h, err)
	}
}

func TestVersion(t *testing.T) {
	out := "wireplumber\nCompiled with libwireplumber 0.5.19\nLinked with libwireplumber 0.5.19\n"
	maj, minor, ok := ParseVersion(out)
	if !ok || maj != 0 || minor != 5 || !Supported(maj, minor) {
		t.Fatal(maj, minor, ok)
	}
	if Supported(0, 4) {
		t.Fatal("0.4 has no event hooks")
	}
	if _, _, ok := ParseVersion("garbage"); ok {
		t.Fatal("garbage parsed")
	}
}

// The script must agree with the names the renderer writes.
func TestScriptUsesRenderedNames(t *testing.T) {
	s := string(RouteScript)
	for _, want := range []string{`"` + Section + `"`, `"` + Action + `"`, `"linking/find-defined-target"`, "select-target"} {
		if !strings.Contains(s, want) {
			t.Errorf("route.lua does not mention %s", want)
		}
	}
}

func TestScriptCompiles(t *testing.T) {
	luac := ""
	for _, n := range []string{"luac5.4", "luac"} {
		if p, err := exec.LookPath(n); err == nil {
			luac = p
			break
		}
	}
	if luac == "" {
		t.Skip("luac not installed")
	}
	f := filepath.Join(t.TempDir(), "route.lua")
	if err := os.WriteFile(f, RouteScript, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(luac, "-p", f).CombinedOutput(); err != nil {
		t.Fatalf("luac: %v\n%s", err, out)
	}
}
