// Package plugin is PipeFire's plugin "workshop": a plugin is a Git
// repository (or a local directory) with a pipefire-plugin.toml manifest that
// bundles WirePlumber Lua scripts, routing rules and virtual nodes.
//
// Plugins cannot ship raw config fragments or shared objects. PipeFire
// renders every file itself: scripts are registered the same way as the
// routing hook (wanted, never required), rules go through internal/wp and
// virtual nodes through internal/virt, so a plugin can neither run programs
// from PipeWire's config (context.exec / context.modules) nor stop
// WirePlumber from starting.
//
// The package is pure except for Fetch (git through a pw.Runner) and the
// local-directory reader.
package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/Szmelc-INC/pipefire/internal/virt"
	"github.com/Szmelc-INC/pipefire/internal/wp"
)

// ManifestFile is read from the repository root.
const ManifestFile = "pipefire-plugin.toml"

const (
	maxItems      = 32
	maxScriptSize = 256 << 10
)

var (
	featureRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	fileRe    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*(/[A-Za-z0-9_][A-Za-z0-9._-]*)*$`)
)

// Script is one WirePlumber Lua script.
type Script struct {
	File    string `toml:"file" json:"file"`
	Feature string `toml:"feature" json:"feature"`
	// Hook registers the script before WirePlumber dispatches events (use it
	// for scripts that register event hooks).
	Hook bool `toml:"hook" json:"hook,omitempty"`
}

// Manifest is a validated pipefire-plugin.toml.
type Manifest struct {
	Name        string      `json:"name"`
	Version     string      `json:"version"`
	Description string      `json:"description,omitempty"`
	License     string      `json:"license,omitempty"`
	Scripts     []Script    `json:"scripts,omitempty"`
	Rules       []wp.Rule   `json:"rules,omitempty"`
	Virtuals    []virt.Spec `json:"virtuals,omitempty"`
}

type rawManifest struct {
	Name        string           `toml:"name"`
	Version     string           `toml:"version"`
	Description string           `toml:"description"`
	License     string           `toml:"license"`
	Script      []Script         `toml:"script"`
	Rule        []map[string]any `toml:"rule"`
	Virtual     []map[string]any `toml:"virtual"`
}

func text(field, s string, max int, required bool) error {
	if s == "" {
		if required {
			return fmt.Errorf("%s is required", field)
		}
		return nil
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s must not contain control characters", field)
		}
	}
	if len(s) > max {
		return fmt.Errorf("%s is longer than %d bytes", field, max)
	}
	return nil
}

// ValidFile accepts a clean relative path inside the plugin with plain
// characters, no "..", no leading dot directories.
func ValidFile(p string) error {
	if len(p) > 128 || !fileRe.MatchString(p) || path.Clean(p) != p {
		return fmt.Errorf("invalid file path %q (relative, plain characters, no ..)", p)
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." || part == "." {
			return fmt.Errorf("invalid file path %q", p)
		}
	}
	return nil
}

// strictJSON re-decodes a TOML table into v by its JSON tags, refusing
// unknown keys.
func strictJSON(m map[string]any, v any) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	return d.Decode(v)
}

// Parse reads and validates a manifest.
func Parse(data []byte) (Manifest, error) {
	var raw rawManifest
	md, err := toml.Decode(string(data), &raw)
	if err != nil {
		return Manifest{}, fmt.Errorf("%s: %w", ManifestFile, err)
	}
	var unknown []string
	for _, k := range md.Undecoded() {
		// [[rule]] and [[virtual]] are generic tables re-checked strictly below.
		if len(k) > 1 && (k[0] == "rule" || k[0] == "virtual") {
			continue
		}
		unknown = append(unknown, k.String())
	}
	if len(unknown) > 0 {
		return Manifest{}, fmt.Errorf("%s: unknown keys: %s (plugins may only ship scripts, rules and virtual nodes)",
			ManifestFile, strings.Join(unknown, ", "))
	}
	m := Manifest{Name: raw.Name, Version: raw.Version, Description: raw.Description, License: raw.License, Scripts: raw.Script}
	if err := virt.ValidName(m.Name); err != nil {
		return Manifest{}, fmt.Errorf("plugin name: %w", err)
	}
	if err := text("version", m.Version, 32, true); err != nil {
		return Manifest{}, err
	}
	if err := text("description", m.Description, 256, false); err != nil {
		return Manifest{}, err
	}
	if err := text("license", m.License, 64, false); err != nil {
		return Manifest{}, err
	}
	if len(raw.Script)+len(raw.Rule)+len(raw.Virtual) == 0 {
		return Manifest{}, errors.New("the plugin ships nothing: add [[script]], [[rule]] or [[virtual]]")
	}
	if len(raw.Script) > maxItems || len(raw.Rule) > maxItems || len(raw.Virtual) > maxItems {
		return Manifest{}, fmt.Errorf("at most %d scripts, rules and virtual nodes each", maxItems)
	}

	seen := map[string]bool{}
	for _, s := range m.Scripts {
		if err := ValidFile(s.File); err != nil {
			return Manifest{}, err
		}
		if !strings.HasSuffix(s.File, ".lua") {
			return Manifest{}, fmt.Errorf("script %s: must be a .lua file", s.File)
		}
		if !featureRe.MatchString(s.Feature) {
			return Manifest{}, fmt.Errorf("script %s: feature %q must be 1-32 of a-z, 0-9, '-'", s.File, s.Feature)
		}
		if seen["s:"+s.File] || seen["f:"+s.Feature] {
			return Manifest{}, fmt.Errorf("script %s: duplicate file or feature", s.File)
		}
		seen["s:"+s.File], seen["f:"+s.Feature] = true, true
	}

	for i, t := range raw.Rule {
		if _, ok := t["priority"]; !ok {
			t["priority"] = wp.DefaultPriority
		}
		var r wp.Rule
		if err := strictJSON(t, &r); err != nil {
			return Manifest{}, fmt.Errorf("rule %d: %w", i+1, err)
		}
		for k, v := range r.Match {
			r.Match[k] = wp.GlobValue(v)
		}
		if err := r.Validate(); err != nil {
			return Manifest{}, fmt.Errorf("rule %q: %w", r.Name, err)
		}
		if seen["r:"+r.Name] {
			return Manifest{}, fmt.Errorf("rule %q: duplicate name", r.Name)
		}
		seen["r:"+r.Name] = true
		m.Rules = append(m.Rules, r)
	}
	sort.SliceStable(m.Rules, func(i, j int) bool {
		if m.Rules[i].Priority != m.Rules[j].Priority {
			return m.Rules[i].Priority < m.Rules[j].Priority
		}
		return m.Rules[i].Name < m.Rules[j].Name
	})

	for i, t := range raw.Virtual {
		if ch, ok := t["channels"].(string); ok {
			pos, err := virt.ParseChannels(ch)
			if err != nil {
				return Manifest{}, fmt.Errorf("virtual %d: %w", i+1, err)
			}
			t["channels"] = pos
		}
		var s virt.Spec
		if err := strictJSON(t, &s); err != nil {
			return Manifest{}, fmt.Errorf("virtual %d: %w", i+1, err)
		}
		if err := s.Validate(); err != nil {
			return Manifest{}, fmt.Errorf("virtual %q: %w", s.Name, err)
		}
		for _, n := range s.NodeNames() {
			if seen["n:"+n] {
				return Manifest{}, fmt.Errorf("virtual %q: duplicate node name %s", s.Name, n)
			}
			seen["n:"+n] = true
		}
		m.Virtuals = append(m.Virtuals, s)
	}
	return m, nil
}

// Summary is a one-line view of what the plugin ships.
func (m Manifest) Summary() string {
	var parts []string
	add := func(n int, one string) {
		if n == 1 {
			parts = append(parts, "1 "+one)
		} else if n > 1 {
			parts = append(parts, fmt.Sprintf("%d %ss", n, one))
		}
	}
	add(len(m.Scripts), "script")
	add(len(m.Rules), "rule")
	add(len(m.Virtuals), "virtual node")
	return strings.Join(parts, ", ")
}
