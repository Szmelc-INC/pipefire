package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/Szmelc-INC/pipefire/internal/virt"
	"github.com/Szmelc-INC/pipefire/internal/wp"
)

// File layout. Fragments load after the user's own rules (61-), so a user
// rule always wins over a plugin rule; plugin drop-ins never use virt's 60-
// prefix, so `pipefire virtual` never lists or removes them.
const (
	FragmentPrefix = "62-pipefire-plugin-" // wireplumber.conf.d
	VirtualPrefix  = "65-pipefire-plugin-" // pipewire.conf.d
	marker         = "# pipefire-plugin: "
)

// FragmentName is the plugin's WirePlumber fragment (scripts + rules).
func FragmentName(name string) string { return FragmentPrefix + name + ".conf" }

// VirtualFile is the drop-in of one of the plugin's virtual nodes.
func VirtualFile(plugin, node string) string { return VirtualPrefix + plugin + "--" + node + ".conf" }

// Group is the required virtual feature that wants every script.
func Group(plugin string) string { return "hooks.pipefire.plugin." + plugin }

// Feature is the feature a script component provides.
func Feature(plugin string, s Script) string {
	if s.Hook {
		return Group(plugin) + "." + s.Feature
	}
	return "script.pipefire.plugin." + plugin + "." + s.Feature
}

// Header identifies a rendered file as a plugin's.
type Header struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Commit  string `json:"commit,omitempty"`
	Source  string `json:"source"`
}

func (h Header) line() (string, error) {
	b, err := json.Marshal(h)
	if err != nil {
		return "", err
	}
	return marker + string(b) + "\n", nil
}

// ParseHeader reads the marker line of a plugin file.
func ParseHeader(data []byte) (Header, error) {
	for _, l := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(l, marker); ok {
			var h Header
			if err := json.Unmarshal([]byte(rest), &h); err != nil {
				return Header{}, fmt.Errorf("unreadable pipefire-plugin line: %w", err)
			}
			return h, nil
		}
	}
	return Header{}, errors.New("not a PipeFire plugin file (no pipefire-plugin line)")
}

// RenderFragment produces the WirePlumber fragment for the plugin's scripts
// (installed under scriptDir, an absolute path) and rules. ok is false when
// the plugin has neither.
func RenderFragment(m Manifest, h Header, scriptDir string) (data []byte, ok bool, err error) {
	if len(m.Scripts) == 0 && len(m.Rules) == 0 {
		return nil, false, nil
	}
	if !strings.HasPrefix(scriptDir, "/") {
		return nil, false, fmt.Errorf("script dir %q must be absolute", scriptDir)
	}
	hl, err := h.line()
	if err != nil {
		return nil, false, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# PipeFire plugin %q %s, managed by `pipefire plugin`. Do not edit.\n", m.Name, m.Version)
	b.WriteString(hl)
	if len(m.Scripts) > 0 {
		b.WriteString("wireplumber.components = [\n")
		var wants []string
		for _, s := range m.Scripts {
			f := Feature(m.Name, s)
			wants = append(wants, f)
			fmt.Fprintf(&b, "  {\n    name = %s, type = script/lua\n    provides = %s\n  }\n",
				wp.Quote(scriptDir+"/"+s.File), f)
		}
		b.WriteString("  # wanted, not required: a script that fails to load never stops WirePlumber\n")
		fmt.Fprintf(&b, "  {\n    type = virtual, provides = %s\n    wants = [ %s ]\n  }\n", Group(m.Name), strings.Join(wants, " "))
		b.WriteString("]\n")
		fmt.Fprintf(&b, "wireplumber.profiles = {\n  main = {\n    %s = required\n  }\n}\n", Group(m.Name))
	}
	if len(m.Rules) > 0 {
		b.WriteString(wp.RenderSection(m.Rules, m.Name+"/"))
	}
	return []byte(b.String()), true, nil
}

// RenderVirtual produces the drop-in for one of the plugin's virtual nodes.
func RenderVirtual(h Header, s virt.Spec) ([]byte, error) {
	body, err := virt.Render(s)
	if err != nil {
		return nil, err
	}
	hl, err := h.line()
	if err != nil {
		return nil, err
	}
	return append([]byte(hl), body...), nil
}

// Installed is one plugin in the state file.
type Installed struct {
	Name        string    `json:"name"`
	Version     string    `json:"version"`
	Description string    `json:"description,omitempty"`
	Source      string    `json:"source"`
	Ref         string    `json:"ref,omitempty"`
	Commit      string    `json:"commit,omitempty"` // empty for a local directory
	Enabled     bool      `json:"enabled"`
	Installed   time.Time `json:"installed"`
	Updated     time.Time `json:"updated,omitempty"`
	Summary     string    `json:"summary"`
	Rules       []wp.Rule `json:"rules,omitempty"`
	Nodes       []string  `json:"nodes,omitempty"` // node.names of its virtual nodes
	// Files are the live files PipeFire wrote (absolute paths); Disabled
	// holds the activating files while the plugin is disabled.
	Files    []string          `json:"files"`
	Disabled map[string]string `json:"disabled,omitempty"` // live path -> parked path
}

// State is $XDG_STATE_HOME/pipefire/plugins.json.
type State struct {
	Version int                   `json:"version"`
	Plugins map[string]*Installed `json:"plugins"`
}

// ParseState reads the state file; empty data is an empty state.
func ParseState(data []byte) (*State, error) {
	s := &State{Version: 1, Plugins: map[string]*Installed{}}
	if len(strings.TrimSpace(string(data))) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(data, s); err != nil {
		return nil, fmt.Errorf("plugins.json: %w", err)
	}
	if s.Plugins == nil {
		s.Plugins = map[string]*Installed{}
	}
	return s, nil
}

// Marshal renders the state file.
func (s *State) Marshal() ([]byte, error) {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// Names returns the installed plugin names sorted.
func (s *State) Names() []string {
	var out []string
	for n := range s.Plugins {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// EnabledRules returns the rules of enabled plugins in load order (by
// plugin name, then the plugin's own order), labelled "plugin/name".
func (s *State) EnabledRules() []wp.Rule {
	var out []wp.Rule
	for _, n := range s.Names() {
		p := s.Plugins[n]
		if !p.Enabled {
			continue
		}
		for _, r := range p.Rules {
			r.Name = n + "/" + r.Name
			out = append(out, r)
		}
	}
	return out
}

// IndexFile is read from an index repository's root.
const IndexFile = "pipefire-index.toml"

// IndexEntry is one plugin listed by an index.
type IndexEntry struct {
	Name        string   `toml:"name" json:"name"`
	Description string   `toml:"description" json:"description,omitempty"`
	Source      string   `toml:"source" json:"source"`
	Ref         string   `toml:"ref" json:"ref,omitempty"`
	Tags        []string `toml:"tags" json:"tags,omitempty"`
	Index       string   `toml:"-" json:"index"`
}

// ParseIndex reads an index file ([[plugin]] tables).
func ParseIndex(data []byte, index string) ([]IndexEntry, error) {
	var raw struct {
		Plugin []IndexEntry `toml:"plugin"`
	}
	if _, err := toml.Decode(string(data), &raw); err != nil {
		return nil, fmt.Errorf("%s: %w", IndexFile, err)
	}
	var out []IndexEntry
	for _, e := range raw.Plugin {
		if virt.ValidName(e.Name) != nil || e.Source == "" || text("description", e.Description, 256, false) != nil {
			continue // skip malformed entries instead of failing the whole index
		}
		e.Index = index
		out = append(out, e)
	}
	return out, nil
}

// Matches reports whether the entry matches a search term (case-insensitive
// substring of name, description or a tag).
func (e IndexEntry) Matches(term string) bool {
	term = strings.ToLower(term)
	if term == "" || strings.Contains(strings.ToLower(e.Name), term) || strings.Contains(strings.ToLower(e.Description), term) {
		return true
	}
	for _, t := range e.Tags {
		if strings.Contains(strings.ToLower(t), term) {
			return true
		}
	}
	return false
}
