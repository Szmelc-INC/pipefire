// Package wp renders PipeFire's WirePlumber 0.5 drop-ins: a routing hook (a
// fixed Lua script plus the fragment that loads it) and one fragment per
// routing rule. It is pure: callers do the file I/O through internal/paths.
//
// Layout under $XDG_CONFIG_HOME/wireplumber:
//
//	pipefire/route.lua                              the hook script (embedded copy)
//	wireplumber.conf.d/60-pipefire-hook.conf        loads it (by absolute path)
//	wireplumber.conf.d/61-pipefire-rule-NN-<name>.conf   one rule each
//
// WirePlumber concatenates arrays across fragments, so every rule file adds
// one entry to the `pipefire.rules` section, in file-name order. The hook is
// wanted (not required) by a required virtual feature: if the script ever
// fails to load, WirePlumber logs it and keeps routing with its stock hooks.
package wp

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/Szmelc-INC/pipefire/internal/virt"
)

// RouteScript is the hook installed as pipefire/route.lua.
//
//go:embed route.lua
var RouteScript []byte

const (
	// HookFile loads the hook script.
	HookFile = "60-pipefire-hook.conf"
	// RulePrefix starts every rule file name.
	RulePrefix = "61-pipefire-rule-"
	// ScriptDir and ScriptName place the script under the WirePlumber config dir.
	ScriptDir  = "pipefire"
	ScriptName = "route.lua"
	// Section is the config section the rules append to.
	Section = "pipefire.rules"
	// Action is the rule action the hook understands.
	Action = "pipefire-route"
	// Feature is provided by the script component; Virtual wants it.
	Feature = "hooks.pipefire.route"
	Virtual = "hooks.pipefire"
	// DefaultPriority is used when a rule gives none. Lower runs first.
	DefaultPriority = 50

	hookMarker = "# pipefire-hook: "
	ruleMarker = "# pipefire-rule: "
	maxMatch   = 16
)

// keyRe limits property keys to what PipeWire uses, so a key can be written
// unquoted and never break the fragment.
var keyRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Rule routes every stream whose properties match all of Match to the node
// named Target.
type Rule struct {
	Name     string            `json:"name"`
	Priority int               `json:"priority"`
	Match    map[string]string `json:"match"`
	Target   string            `json:"target"`
}

// FileName is the rule's fragment name; the priority sorts the files.
func FileName(r Rule) string {
	return fmt.Sprintf("%s%02d-%s.conf", RulePrefix, r.Priority, r.Name)
}

// GlobValue turns a shell-style pattern (with * or ?) into the anchored
// "~regex" form WirePlumber matches; other values pass through unchanged.
// A value already starting with "~" is a regex and is kept as written.
func GlobValue(s string) string {
	if strings.HasPrefix(s, "~") || !strings.ContainsAny(s, "*?") {
		return s
	}
	var b strings.Builder
	b.WriteString("~^")
	for _, r := range s {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")
	return b.String()
}

func plainText(field, s string) error {
	if s == "" {
		return fmt.Errorf("%s must not be empty", field)
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s must not contain control characters or newlines", field)
		}
	}
	if len(s) > 256 {
		return fmt.Errorf("%s is longer than 256 bytes", field)
	}
	return nil
}

// Validate checks the rule; it must pass before Render.
func (r Rule) Validate() error {
	if err := virt.ValidName(r.Name); err != nil {
		return err
	}
	if r.Priority < 0 || r.Priority > 99 {
		return fmt.Errorf("priority %d out of range 0-99", r.Priority)
	}
	if len(r.Match) == 0 {
		return errors.New("a rule needs at least one match (--app, --binary, --role, --match key=value …)")
	}
	if len(r.Match) > maxMatch {
		return fmt.Errorf("at most %d match properties", maxMatch)
	}
	for k, v := range r.Match {
		if !keyRe.MatchString(k) {
			return fmt.Errorf("invalid property key %q", k)
		}
		if err := plainText("match "+k, v); err != nil {
			return err
		}
		if re, ok := strings.CutPrefix(v, "~"); ok {
			if _, err := regexp.Compile(re); err != nil {
				return fmt.Errorf("match %s: bad regex: %w", k, err)
			}
		}
	}
	if err := plainText("target", r.Target); err != nil {
		return err
	}
	if strings.HasPrefix(r.Target, "@") || strings.HasPrefix(r.Target, "~") {
		return fmt.Errorf("target %q must be a node.name", r.Target)
	}
	return nil
}

// Keys returns the match keys sorted.
func (r Rule) Keys() []string {
	ks := make([]string, 0, len(r.Match))
	for k := range r.Match {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// MatchText is a one-line view of the match, e.g. `application.name=~^fire.*$`.
func (r Rule) MatchText() string {
	var parts []string
	for _, k := range r.Keys() {
		parts = append(parts, k+"="+r.Match[k])
	}
	return strings.Join(parts, " ")
}

// Matches reports whether props satisfy every match: an exact value, or a
// "~regex" searched anywhere in the value. A missing property never matches.
// This mirrors WirePlumber's rule engine for the values PipeFire writes.
func (r Rule) Matches(props map[string]string) bool {
	for k, want := range r.Match {
		got, ok := props[k]
		if !ok {
			return false
		}
		if re, isRe := strings.CutPrefix(want, "~"); isRe {
			m, err := regexp.MatchString(re, got)
			if err != nil || !m {
				return false
			}
		} else if got != want {
			return false
		}
	}
	return true
}

// quote renders s as a double-quoted SPA-JSON string; Validate has rejected
// control characters, and quotes and backslashes are escaped.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		if r == '"' || r == '\\' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	b.WriteByte('"')
	return b.String()
}

// Render produces the rule's fragment.
func Render(r Rule) ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	spec, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# PipeFire routing rule %q, managed by `pipefire rule`. Edit it with the CLI.\n", r.Name)
	b.WriteString(ruleMarker + string(spec) + "\n")
	b.WriteString(RenderSection([]Rule{r}, ""))
	return []byte(b.String()), nil
}

// RenderSection renders rules as one `pipefire.rules = [ … ]` block; each
// rule's action carries label+name as its rule id. Rules must be valid.
func RenderSection(rules []Rule, label string) string {
	var b strings.Builder
	b.WriteString(Section + " = [\n")
	for _, r := range rules {
		b.WriteString("  {\n    matches = [\n      {\n")
		for _, k := range r.Keys() {
			fmt.Fprintf(&b, "        %s = %s\n", k, quote(r.Match[k]))
		}
		b.WriteString("      }\n    ]\n    actions = {\n")
		fmt.Fprintf(&b, "      %s = { rule = %s, target = %s }\n", Action, quote(label+r.Name), quote(r.Target))
		b.WriteString("    }\n  }\n")
	}
	b.WriteString("]\n")
	return b.String()
}

// Quote renders s as a double-quoted SPA-JSON string (for other renderers).
func Quote(s string) string { return quote(s) }

// Parse reads a rule back from its fragment's marker line.
func Parse(data []byte) (Rule, error) {
	for _, l := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(l, ruleMarker); ok {
			var r Rule
			if err := json.Unmarshal([]byte(rest), &r); err != nil {
				return Rule{}, fmt.Errorf("unreadable pipefire-rule line: %w", err)
			}
			if err := r.Validate(); err != nil {
				return Rule{}, err
			}
			return r, nil
		}
	}
	return Rule{}, errors.New("not a pipefire-managed file (no pipefire-rule line)")
}

// Entry is one rule file found in wireplumber.conf.d.
type Entry struct {
	Path string `json:"path"`
	Rule *Rule  `json:"rule,omitempty"`
	Err  string `json:"error,omitempty"`
}

// Scan parses the rule files among files (base name → content), sorted like
// WirePlumber loads them. Files with the prefix that do not parse, or whose
// name does not match their rule, carry Err and are never rewritten.
func Scan(dir string, files map[string][]byte) []Entry {
	var names []string
	for n := range files {
		if strings.HasPrefix(n, RulePrefix) && strings.HasSuffix(n, ".conf") {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var out []Entry
	for _, n := range names {
		e := Entry{Path: dir + "/" + n}
		r, err := Parse(files[n])
		switch {
		case err != nil:
			e.Err = err.Error()
		case FileName(r) != n:
			e.Err = fmt.Sprintf("file name does not match its rule (%s)", FileName(r))
		default:
			e.Rule = &r
		}
		out = append(out, e)
	}
	return out
}

// Pick mirrors the hook: among rules (in load order) that match props, the
// first whose target exists wins. matched lists every matching rule.
func Pick(rules []Rule, props map[string]string, exists func(node string) bool) (win *Rule, matched []Rule) {
	for _, r := range rules {
		if !r.Matches(props) {
			continue
		}
		matched = append(matched, r)
		if win == nil && exists(r.Target) {
			r := r
			win = &r
		}
	}
	return win, matched
}

// ScriptSum identifies the embedded script version.
func ScriptSum() string {
	s := sha256.Sum256(RouteScript)
	return hex.EncodeToString(s[:8])
}

// Hook describes an installed hook fragment.
type Hook struct {
	Script string `json:"script"`
	Sum    string `json:"sum"`
}

// RenderHook produces the fragment that loads the script at scriptPath.
func RenderHook(scriptPath string) ([]byte, error) {
	if !strings.HasPrefix(scriptPath, "/") {
		return nil, fmt.Errorf("script path %q must be absolute", scriptPath)
	}
	if err := plainText("script path", scriptPath); err != nil {
		return nil, err
	}
	spec, err := json.Marshal(Hook{Script: scriptPath, Sum: ScriptSum()})
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString("# PipeFire routing hook, managed by `pipefire rule`; removed with the last rule.\n")
	b.WriteString(hookMarker + string(spec) + "\n")
	b.WriteString("wireplumber.components = [\n")
	fmt.Fprintf(&b, "  {\n    name = %s, type = script/lua\n    provides = %s\n  }\n", quote(scriptPath), Feature)
	b.WriteString("  # wanted, not required: a script that fails to load never stops WirePlumber\n")
	fmt.Fprintf(&b, "  {\n    type = virtual, provides = %s\n    wants = [ %s ]\n  }\n", Virtual, Feature)
	b.WriteString("]\n")
	fmt.Fprintf(&b, "wireplumber.profiles = {\n  main = {\n    %s = required\n  }\n}\n", Virtual)
	return []byte(b.String()), nil
}

// ParseHook reads the marker line of a hook fragment.
func ParseHook(data []byte) (Hook, error) {
	for _, l := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(l, hookMarker); ok {
			var h Hook
			if err := json.Unmarshal([]byte(rest), &h); err != nil {
				return Hook{}, fmt.Errorf("unreadable pipefire-hook line: %w", err)
			}
			return h, nil
		}
	}
	return Hook{}, errors.New("not a pipefire-managed file (no pipefire-hook line)")
}

var versionRe = regexp.MustCompile(`libwireplumber (\d+)\.(\d+)(?:\.(\d+))?`)

// ParseVersion extracts major and minor from `wireplumber --version`.
func ParseVersion(out string) (major, minor int, ok bool) {
	m := versionRe.FindStringSubmatch(out)
	if m == nil {
		return 0, 0, false
	}
	fmt.Sscan(m[1], &major)
	fmt.Sscan(m[2], &minor)
	return major, minor, true
}

// Supported reports whether a WirePlumber version understands the hook.
func Supported(major, minor int) bool { return major > 0 || minor >= 5 }
