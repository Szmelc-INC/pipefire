// Package ui holds PipeFire's terminal styling: the palette, status glyphs,
// aligned tables and colour switching shared by the CLI and the TUI.
package ui

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// Palette is the set of colours every surface uses. Defaults follow the
// project colour rules: teal accent, dark-red danger, silver secondary, one
// aquamarine highlight, neutral greys for everything else. Values can be
// overridden from the config file.
type Palette struct {
	Accent     string `toml:"accent" json:"accent"`           // fills (badges, selected rows)
	AccentText string `toml:"accent_text" json:"accent_text"` // text and links on dark
	Danger     string `toml:"danger" json:"danger"`
	DangerText string `toml:"danger_text" json:"danger_text"`
	Silver     string `toml:"silver" json:"silver"`
	Highlight  string `toml:"highlight" json:"highlight"` // aquamarine, use sparingly, black text
	Bg         string `toml:"bg" json:"bg"`
	Panel      string `toml:"panel" json:"panel"`
	Raised     string `toml:"raised" json:"raised"`
	Line       string `toml:"line" json:"line"`
	Muted      string `toml:"muted" json:"muted"`
	Text       string `toml:"text" json:"text"`
}

// DefaultPalette returns the built-in palette.
func DefaultPalette() Palette {
	return Palette{
		Accent:     "#105c5c",
		AccentText: "#1f8a8a",
		Danger:     "#750f0f",
		DangerText: "#b83a3a",
		Silver:     "#c0c0c0",
		Highlight:  "#7fffd4",
		Bg:         "#0b0b0b",
		Panel:      "#131313",
		Raised:     "#1b1b1b",
		Line:       "#262626",
		Muted:      "#6e6e6e",
		Text:       "#e4e4e4",
	}
}

// Merge returns p with every non-empty field of o applied on top.
func (p Palette) Merge(o Palette) Palette {
	set := func(dst *string, v string) {
		if v != "" {
			*dst = v
		}
	}
	set(&p.Accent, o.Accent)
	set(&p.AccentText, o.AccentText)
	set(&p.Danger, o.Danger)
	set(&p.DangerText, o.DangerText)
	set(&p.Silver, o.Silver)
	set(&p.Highlight, o.Highlight)
	set(&p.Bg, o.Bg)
	set(&p.Panel, o.Panel)
	set(&p.Raised, o.Raised)
	set(&p.Line, o.Line)
	set(&p.Muted, o.Muted)
	set(&p.Text, o.Text)
	return p
}

// Styles are the lipgloss styles derived from a palette.
type Styles struct {
	P        Palette
	Title    lipgloss.Style
	Header   lipgloss.Style
	Accent   lipgloss.Style
	Badge    lipgloss.Style
	Danger   lipgloss.Style
	DangerBg lipgloss.Style
	Silver   lipgloss.Style
	Muted    lipgloss.Style
	Bold     lipgloss.Style
	Mark     lipgloss.Style
	Line     lipgloss.Style
}

// S is the active style set. Call Setup once at startup.
var S = NewStyles(DefaultPalette())

// NewStyles builds styles from a palette.
func NewStyles(p Palette) Styles {
	c := func(s string) lipgloss.Color { return lipgloss.Color(s) }
	return Styles{
		P:        p,
		Title:    lipgloss.NewStyle().Bold(true).Foreground(c("#ffffff")).Background(c(p.Accent)).Padding(0, 1),
		Header:   lipgloss.NewStyle().Bold(true).Foreground(c(p.AccentText)),
		Accent:   lipgloss.NewStyle().Foreground(c(p.AccentText)),
		Badge:    lipgloss.NewStyle().Foreground(c("#ffffff")).Background(c(p.Accent)).Padding(0, 1),
		Danger:   lipgloss.NewStyle().Foreground(c(p.DangerText)),
		DangerBg: lipgloss.NewStyle().Foreground(c("#ffffff")).Background(c(p.Danger)).Padding(0, 1),
		Silver:   lipgloss.NewStyle().Foreground(c(p.Silver)),
		Muted:    lipgloss.NewStyle().Foreground(c(p.Muted)),
		Bold:     lipgloss.NewStyle().Bold(true),
		Mark:     lipgloss.NewStyle().Foreground(c("#000000")).Background(c(p.Highlight)).Padding(0, 1),
		Line:     lipgloss.NewStyle().Foreground(c(p.Line)),
	}
}

// ColorMode selects when to emit ANSI colours.
type ColorMode string

const (
	ColorAuto   ColorMode = "auto"
	ColorAlways ColorMode = "always"
	ColorNever  ColorMode = "never"
)

// colorOn records the decision made by Setup.
var colorOn = true

// Setup applies the colour decision and palette. NO_COLOR (any value) and
// mode=never disable colour; auto enables it only on a terminal.
func Setup(mode ColorMode, p Palette, out *os.File) {
	on := true
	switch {
	case mode == ColorNever:
		on = false
	case os.Getenv("NO_COLOR") != "" && mode != ColorAlways:
		on = false
	case mode == ColorAlways:
		on = true
	default:
		on = out != nil && termenv.NewOutput(out).Profile != termenv.Ascii
	}
	colorOn = on
	if on {
		if mode == ColorAlways {
			lipgloss.SetColorProfile(termenv.TrueColor)
		}
	} else {
		lipgloss.SetColorProfile(termenv.Ascii)
	}
	S = NewStyles(p)
}

// ColorEnabled reports whether colour output is on.
func ColorEnabled() bool { return colorOn }

// Level is a check or message severity.
type Level string

const (
	OK   Level = "ok"
	Info Level = "info"
	Warn Level = "warn"
	Fail Level = "fail"
	Skip Level = "skip"
)

// Glyph returns the coloured status marker for a level.
func Glyph(l Level) string {
	switch l {
	case OK:
		return S.Accent.Render("✔")
	case Warn:
		return S.Silver.Bold(true).Render("▲")
	case Fail:
		return S.Danger.Bold(true).Render("✖")
	case Skip:
		return S.Muted.Render("○")
	}
	return S.Muted.Render("•")
}

// LevelText renders a level word in its colour, padded to 4 cells.
func LevelText(l Level) string {
	w := fmt.Sprintf("%-4s", strings.ToUpper(string(l)))
	switch l {
	case OK:
		return S.Accent.Render(w)
	case Warn:
		return S.Silver.Bold(true).Render(w)
	case Fail:
		return S.Danger.Bold(true).Render(w)
	}
	return S.Muted.Render(w)
}

// Section prints a section title.
func Section(w io.Writer, title string) {
	fmt.Fprintln(w, S.Title.Render(title))
}

// KV prints aligned key/value lines.
func KV(w io.Writer, pairs [][2]string) {
	width := 0
	for _, p := range pairs {
		if l := lipgloss.Width(p[0]); l > width {
			width = l
		}
	}
	for _, p := range pairs {
		pad := strings.Repeat(" ", width-lipgloss.Width(p[0]))
		fmt.Fprintf(w, "  %s%s  %s\n", S.Silver.Render(p[0]), pad, p[1])
	}
}

// Table renders rows in aligned columns with a coloured header. Cells may
// already contain ANSI styling; widths are measured visually.
type Table struct {
	Headers []string
	Rows    [][]string
	Indent  int
}

// Render returns the table as a string.
func (t Table) Render() string {
	cols := len(t.Headers)
	for _, r := range t.Rows {
		if len(r) > cols {
			cols = len(r)
		}
	}
	widths := make([]int, cols)
	for i, h := range t.Headers {
		widths[i] = lipgloss.Width(h)
	}
	for _, r := range t.Rows {
		for i, c := range r {
			if w := lipgloss.Width(c); w > widths[i] {
				widths[i] = w
			}
		}
	}
	ind := strings.Repeat(" ", t.Indent)
	var b strings.Builder
	line := func(cells []string, style func(string) string) {
		b.WriteString(ind)
		for i := 0; i < cols; i++ {
			c := ""
			if i < len(cells) {
				c = cells[i]
			}
			if style != nil {
				c = style(c)
			}
			b.WriteString(c)
			if i < cols-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-lipgloss.Width(c)+2))
			}
		}
		b.WriteString("\n")
	}
	if len(t.Headers) > 0 {
		line(t.Headers, func(s string) string { return S.Header.Render(s) })
	}
	for _, r := range t.Rows {
		line(r, nil)
	}
	return strings.TrimRight(b.String(), " ")
}

// Bar renders a horizontal level bar of width cells for v in [0,1].
func Bar(v float64, width int) string {
	if v < 0 {
		v = 0
	}
	over := v > 1
	if v > 1 {
		v = 1
	}
	n := int(v*float64(width) + 0.5)
	full := strings.Repeat("█", n)
	empty := strings.Repeat("░", width-n)
	if over {
		return S.Danger.Render(full) + S.Line.Render(empty)
	}
	return S.Accent.Render(full) + S.Line.Render(empty)
}

// Pct formats a 0..1 volume as a percentage.
func Pct(v float64) string { return fmt.Sprintf("%3.0f%%", v*100) }
