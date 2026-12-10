// Package config loads PipeFire's own settings from
// $XDG_CONFIG_HOME/pipefire/config.toml. A missing file means defaults; a
// malformed file or unknown key is an error so typos never pass silently.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/Szmelc-INC/pipefire/internal/paths"
	"github.com/Szmelc-INC/pipefire/internal/ui"
)

// Config is the whole configuration file.
type Config struct {
	UI        UI        `toml:"ui" json:"ui"`
	Snapshots Snapshots `toml:"snapshots" json:"snapshots"`
	Doctor    Doctor    `toml:"doctor" json:"doctor"`
	Exec      Exec      `toml:"exec" json:"exec"`
	TUI       TUI       `toml:"tui" json:"tui"`
	Plugins   Plugins   `toml:"plugins" json:"plugins"`
	Backend   Backend   `toml:"backend" json:"backend"`
}

// Backend selects how PipeFire talks to PipeWire.
type Backend struct {
	// Mode is auto (native protocol, the stock tools when the socket cannot
	// be reached), native (protocol only) or tools (pw-dump, pw-link, wpctl).
	Mode string `toml:"mode" json:"mode"`
}

// Backend modes.
const (
	BackendAuto   = "auto"
	BackendNative = "native"
	BackendTools  = "tools"
)

// ValidBackend reports whether m is a backend mode.
func ValidBackend(m string) bool {
	return m == BackendAuto || m == BackendNative || m == BackendTools
}

// Plugins configures the plugin workshop.
type Plugins struct {
	// Indexes are Git repositories with a pipefire-index.toml listing
	// plugins for `pipefire plugin search`. None by default.
	Indexes []string `toml:"indexes" json:"indexes"`
}

// UI controls CLI output.
type UI struct {
	Color  string     `toml:"color" json:"color"` // auto | always | never
	Colors ui.Palette `toml:"colors" json:"colors"`
}

// Snapshots controls the snapshot store.
type Snapshots struct {
	Keep int `toml:"keep" json:"keep"`
}

// Doctor controls the audit.
type Doctor struct {
	Skip []string `toml:"skip" json:"skip"`
}

// Exec controls external tool calls.
type Exec struct {
	Timeout Duration `toml:"timeout" json:"timeout"`
}

// TUI controls the interactive interface.
type TUI struct {
	Refresh   Duration `toml:"refresh" json:"refresh"`
	StartView string   `toml:"start_view" json:"start_view"`
}

// Duration is a time.Duration that reads "5s" style strings.
type Duration struct{ time.Duration }

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

// MarshalText implements encoding.TextMarshaler.
func (d Duration) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

// Default returns the built-in configuration.
func Default() Config {
	return Config{
		UI:        UI{Color: "auto"},
		Snapshots: Snapshots{Keep: 50},
		Exec:      Exec{Timeout: Duration{8 * time.Second}},
		TUI:       TUI{Refresh: Duration{2 * time.Second}, StartView: "overview"},
		Backend:   Backend{Mode: BackendAuto},
	}
}

// Load reads path (or the default path when empty). A missing file at the
// default path returns defaults; a missing explicit path is an error.
func Load(path string) (Config, string, error) {
	explicit := path != ""
	if !explicit {
		path = paths.ConfigFile()
	}
	cfg := Default()
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !explicit {
			return cfg, path, nil
		}
		return cfg, path, err
	}
	md, err := toml.Decode(string(b), &cfg)
	if err != nil {
		return Default(), path, fmt.Errorf("%s: %w", path, err)
	}
	if und := md.Undecoded(); len(und) > 0 {
		return Default(), path, fmt.Errorf("%s: unknown key %q", path, und[0].String())
	}
	if err := cfg.Validate(); err != nil {
		return Default(), path, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, path, nil
}

// Validate checks value ranges.
func (c Config) Validate() error {
	switch ui.ColorMode(c.UI.Color) {
	case ui.ColorAuto, ui.ColorAlways, ui.ColorNever:
	default:
		return fmt.Errorf("ui.color must be auto, always or never, got %q", c.UI.Color)
	}
	if c.Snapshots.Keep < 1 {
		return fmt.Errorf("snapshots.keep must be at least 1")
	}
	if c.Exec.Timeout.Duration <= 0 {
		return fmt.Errorf("exec.timeout must be positive")
	}
	if c.TUI.Refresh.Duration < 200*time.Millisecond {
		return fmt.Errorf("tui.refresh must be at least 200ms")
	}
	if !ValidBackend(c.Backend.Mode) {
		return fmt.Errorf("backend.mode must be auto, native or tools, got %q", c.Backend.Mode)
	}
	for _, u := range c.Plugins.Indexes {
		if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "ssh://") && !strings.HasPrefix(u, "file://") {
			return fmt.Errorf("plugins.indexes: %q must be an https://, ssh:// or file:// URL", u)
		}
		if strings.ContainsAny(u, " \t\n") || strings.Contains(u, "::") {
			return fmt.Errorf("plugins.indexes: invalid URL %q", u)
		}
	}
	return nil
}

// Template is the commented default file written by `pipefire config init`.
const Template = `# PipeFire configuration.
# Location: $XDG_CONFIG_HOME/pipefire/config.toml

[ui]
# auto | always | never. NO_COLOR and --no-color also disable colour.
color = "auto"

# Override any palette colour (hex). Defaults shown.
[ui.colors]
# accent      = "#105c5c"
# accent_text = "#1f8a8a"
# danger      = "#750f0f"
# danger_text = "#b83a3a"
# silver      = "#c0c0c0"
# highlight   = "#7fffd4"

[snapshots]
# How many snapshots to keep in $XDG_STATE_HOME/pipefire/snapshots.
keep = 50

[doctor]
# Check ids to skip (see: pipefire doctor --list).
skip = []

[backend]
# auto: the native PipeWire protocol, falling back to the stock tools when the
#       socket cannot be reached; native: protocol only; tools: pw-dump,
#       pw-link, pw-metadata and wpctl. --backend overrides it.
mode = "auto"

[exec]
# Timeout for each PipeWire call (protocol round trip or tool run).
timeout = "8s"

[tui]
refresh = "2s"
# overview | graph | mixer | devices | doctor | log
start_view = "overview"

[plugins]
# Git repositories with a pipefire-index.toml, searched by ` + "`pipefire plugin search`" + `.
# None by default; add only indexes you trust.
indexes = []
`

// Encode renders c as TOML.
func Encode(c Config) (string, error) {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(c); err != nil {
		return "", err
	}
	return buf.String(), nil
}
