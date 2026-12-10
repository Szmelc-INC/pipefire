package tui

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/Szmelc-INC/pipefire/internal/cli"
	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/state"
	"github.com/Szmelc-INC/pipefire/internal/ui"
)

// View implements tea.Model.
func (m Model) View() string {
	if m.w == 0 {
		return "starting PipeFire…"
	}
	header := m.header()
	tabs := m.tabs()
	body := m.vp.View()
	if m.overlay != ovNone {
		body = lipgloss.Place(m.w, m.vp.Height, lipgloss.Center, lipgloss.Center, m.overlayView(),
			lipgloss.WithWhitespaceChars(" "))
	}
	return lipgloss.JoinVertical(lipgloss.Left, header, tabs, body, m.statusBar())
}

func (m Model) header() string {
	left := ui.S.Title.Render("🔥 PipeFire")
	right := ""
	if m.g != nil {
		right = ui.S.Muted.Render(fmt.Sprintf("PipeWire %s · %d Hz · q%d ", m.g.Core.Version, m.g.Core.Rate, m.g.Core.Quantum))
		f, w := m.rep.Counts[ui.Fail], m.rep.Counts[ui.Warn]
		switch {
		case f > 0:
			right += ui.S.DangerBg.Render(fmt.Sprintf("%d fail", f))
		case w > 0:
			right += ui.S.Silver.Bold(true).Render(fmt.Sprintf("▲ %d warn", w))
		default:
			right += ui.S.Accent.Render("✔ healthy")
		}
	} else if m.gErr != nil {
		right = ui.S.DangerBg.Render("daemon unreachable")
	}
	gap := m.w - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		gap = 1
	}
	return ansi.Truncate(left+strings.Repeat(" ", gap)+right, m.w, "…")
}

func (m Model) tabs() string {
	var parts []string
	for i, n := range viewNames {
		label := fmt.Sprintf(" %d %s ", i+1, n)
		if view(i) == m.view {
			parts = append(parts, ui.S.Badge.Render(strings.TrimSpace(label)))
		} else {
			parts = append(parts, ui.S.Muted.Render(label))
		}
	}
	return ansi.Truncate(strings.Join(parts, " "), m.w, "…")
}

func (m Model) statusBar() string {
	left := ""
	if m.msg != "" {
		left = ui.Glyph(m.msgLevel) + " " + m.msg
	} else if !m.at.IsZero() {
		left = ui.S.Muted.Render("refreshed " + m.at.Format("15:04:05"))
	}
	if m.loading {
		left += ui.S.Muted.Render(" ⟳")
	}
	hint := ui.S.Muted.Render("? help · : command · tab views · q quit")
	gap := m.w - lipgloss.Width(left) - lipgloss.Width(hint)
	if gap < 1 {
		return ansi.Truncate(left, m.w, "…")
	}
	return left + strings.Repeat(" ", gap) + hint
}

// syncContent renders the current view into the viewport and keeps the
// cursor row visible.
func (m *Model) syncContent() {
	if m.w == 0 {
		return
	}
	content, cursorLine := m.render()
	m.vp.SetContent(m.clip(content, m.vp.Width))
	if cursorLine >= 0 {
		if cursorLine < m.vp.YOffset {
			m.vp.SetYOffset(cursorLine)
		} else if cursorLine >= m.vp.YOffset+m.vp.Height {
			m.vp.SetYOffset(cursorLine - m.vp.Height + 1)
		}
	}
	if m.view == vLog {
		m.vp.GotoBottom()
	}
}

// clip truncates every line to width so wide content never wraps.
func (m Model) clip(s string, width int) string {
	if width <= 0 {
		return s
	}
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = ansi.Truncate(l, width, "…")
	}
	return strings.Join(lines, "\n")
}

// render returns the body of the current view and the line of the cursor
// (-1 when the view has no cursor).
func (m Model) render() (string, int) {
	if m.g == nil {
		if m.gErr != nil {
			d := pw.Translate(m.gErr)
			return fmt.Sprintf("\n  %s %s\n  %s\n  %s %s\n\n  %s",
				ui.Glyph(ui.Fail), ui.S.Bold.Render(d.Summary), d.Hint,
				ui.S.Silver.Render("fix:"), ui.S.Accent.Render(d.Fix),
				ui.S.Muted.Render("Press : and run the fix (e.g. restart), or 5 for the doctor view.")), -1
		}
		return "\n  " + ui.S.Muted.Render("reading the graph…"), -1
	}
	var b bytes.Buffer
	switch m.view {
	case vOverview:
		return m.renderOverview(), -1
	case vGraph:
		cli.RenderGraph(&b, m.g, m.ports, m.all, "")
		b.WriteString(ui.S.Muted.Render("  p ports · a drivers/midi"))
		return b.String(), -1
	case vMixer:
		return m.renderMixer()
	case vDevices:
		return m.renderDevices()
	case vDoctor:
		return m.renderDoctor()
	case vLog:
		return m.renderLog(), -1
	}
	return "", -1
}

func (m Model) renderOverview() string {
	g := m.g
	var b bytes.Buffer
	sess := ui.S.Danger.Render("none")
	for _, app := range []string{"WirePlumber", "pipewire-media-session"} {
		if g.ClientByApp(app) != nil {
			sess = ui.Glyph(ui.OK) + " " + app
		}
	}
	forced := ""
	for _, k := range state.SettingsKeys {
		if v, ok := g.Meta("settings", k); ok && v != "0" && v != "" {
			forced += " " + ui.S.Silver.Bold(true).Render("["+strings.TrimPrefix(k, "clock.")+"="+v+"]")
		}
	}
	b.WriteString("\n")
	ui.KV(&b, [][2]string{
		{"Daemon", fmt.Sprintf("PipeWire %s · %s@%s", g.Core.Version, g.Core.User, g.Core.Host)},
		{"Session", sess},
		{"Clock", fmt.Sprintf("%d Hz · quantum %d%s", g.Core.Rate, g.Core.Quantum, forced)},
		{"Default out", nodeBrief(g.DefaultNode("default.audio.sink"))},
		{"Default in", nodeBrief(g.DefaultNode("default.audio.source"))},
		{"Graph", fmt.Sprintf("%d nodes · %d links · %d devices · %d clients", len(g.Nodes), len(g.Links), len(g.Devices), len(g.Clients))},
		{"Health", fmt.Sprintf("%s %d ok  %s %d warn  %s %d fail", ui.Glyph(ui.OK), m.rep.Counts[ui.OK],
			ui.Glyph(ui.Warn), m.rep.Counts[ui.Warn], ui.Glyph(ui.Fail), m.rep.Counts[ui.Fail])},
	})
	var problems []string
	for _, c := range m.rep.Checks {
		if c.Level == ui.Fail || c.Level == ui.Warn {
			problems = append(problems, fmt.Sprintf("  %s %s — %s", ui.Glyph(c.Level), c.Title, c.Detail))
		}
	}
	if len(problems) > 0 {
		b.WriteString("\n" + ui.S.Header.Render("  Problems") + ui.S.Muted.Render("  (5 doctor · f repair)") + "\n")
		b.WriteString(strings.Join(problems, "\n") + "\n")
	}
	if n := len(m.events); n > 0 {
		b.WriteString("\n" + ui.S.Header.Render("  Recent events") + "\n")
		for _, e := range m.events[max(0, n-6):] {
			b.WriteString(fmt.Sprintf("  %s %s %s\n", ui.S.Muted.Render(e.at.Format("15:04:05")), ui.Glyph(e.level), e.text))
		}
	}
	return b.String()
}

func nodeBrief(n *pw.Node) string {
	if n == nil {
		return ui.S.Danger.Render("none")
	}
	s := n.Label()
	if n.HasVolume {
		s += "  " + ui.Bar(n.Volume, 16) + " " + ui.Pct(n.Volume)
	}
	if n.Mute {
		s += " " + ui.S.DangerBg.Render("MUTED")
	}
	return s
}

func (m Model) renderMixer() (string, int) {
	nodes := m.mixerNodes()
	if len(nodes) == 0 {
		return "\n  " + ui.S.Muted.Render("no node with a volume control"), -1
	}
	defOut, defIn := m.g.DefaultNodeName("default.audio.sink"), m.g.DefaultNodeName("default.audio.source")
	labelW := 0
	for _, n := range nodes {
		labelW = max(labelW, lipgloss.Width(n.Label()))
	}
	labelW = min(labelW, max(m.w-50, 12))
	barW := max(min(m.w-labelW-34, 40), 8)
	var lines []string
	lines = append(lines, "", ui.S.Muted.Render("  ←/→ volume ±5% · m mute · d set default · j/k move"), "")
	cursorLine := -1
	lastKind := ""
	for i, n := range nodes {
		if k := n.Kind(); k != lastKind {
			lines = append(lines, ui.S.Header.Render("  "+strings.ToUpper(k)))
			lastKind = k
		}
		mark := "  "
		if i == m.cursor[vMixer] {
			mark = ui.S.Mark.Render("▶") + " "
			cursorLine = len(lines)
		}
		label := ansi.Truncate(n.Label(), labelW, "…")
		label += strings.Repeat(" ", labelW-lipgloss.Width(label))
		star := " "
		if n.Name == defOut || n.Name == defIn {
			star = ui.S.Accent.Render("★")
		}
		mute := ""
		if n.Mute {
			mute = " " + ui.S.DangerBg.Render("MUTED")
		}
		lines = append(lines, fmt.Sprintf("%s %s %s %s %s%s", mark, star, label, ui.Bar(n.Volume, barW), ui.Pct(n.Volume), mute))
	}
	return strings.Join(lines, "\n"), cursorLine
}

func (m Model) renderDevices() (string, int) {
	devs := m.devices()
	if len(devs) == 0 {
		return "\n  " + ui.S.Muted.Render("no devices"), -1
	}
	var lines []string
	lines = append(lines, "", ui.S.Muted.Render("  j/k device · ←/→ pick profile · enter apply (snapshot first)"), "")
	cursorLine := -1
	for i, d := range devs {
		mark := "  "
		if i == m.cursor[vDevices] {
			mark = ui.S.Mark.Render("▶") + " "
			cursorLine = len(lines)
		}
		prof := ui.S.Muted.Render("—")
		if d.Profile != nil {
			prof = d.Profile.Description
			if prof == "" {
				prof = d.Profile.Name
			}
		}
		lines = append(lines, fmt.Sprintf("%s %s %s  %s", mark, ui.S.Silver.Render(fmt.Sprintf("%-6s", d.API)), ui.S.Bold.Render(d.Label()), prof))
		if i != m.cursor[vDevices] {
			continue
		}
		sel := m.profCursor(d)
		for j, p := range d.Profiles {
			cur := " "
			if d.Profile != nil && d.Profile.Index == p.Index {
				cur = ui.S.Accent.Render("●")
			}
			name := p.Name
			if j == sel {
				name = ui.S.Badge.Render(p.Name)
			}
			av := ""
			if p.Available == "no" {
				av = " " + ui.S.Danger.Render("unavailable")
			}
			lines = append(lines, fmt.Sprintf("        %s %s %s%s", cur, name, ui.S.Muted.Render(p.Description), av))
		}
	}
	return strings.Join(lines, "\n"), cursorLine
}

func (m Model) renderDoctor() (string, int) {
	var lines []string
	lines = append(lines, "", ui.S.Muted.Render("  f repair all auto-fixable issues (asks first, snapshot first) · r re-run"), "")
	cursorLine := -1
	tw := 0
	for _, c := range m.rep.Checks {
		tw = max(tw, lipgloss.Width(c.Title))
	}
	for i, c := range m.rep.Checks {
		mark := "  "
		if i == m.cursor[vDoctor] {
			mark = ui.S.Mark.Render("▶") + " "
			cursorLine = len(lines)
		}
		title := c.Title + strings.Repeat(" ", tw-lipgloss.Width(c.Title))
		line := fmt.Sprintf("%s %s %s  %s", mark, ui.Glyph(c.Level), ui.S.Bold.Render(title), c.Detail)
		if c.Fixable() {
			line += " " + ui.S.Badge.Render("auto-fix")
		}
		lines = append(lines, line)
		if i == m.cursor[vDoctor] && c.Level != ui.OK {
			if c.Hint != "" {
				lines = append(lines, "       "+ui.S.Muted.Render(c.Hint))
			}
			if c.FixCmd != "" {
				lines = append(lines, "       "+ui.S.Silver.Render("fix: ")+ui.S.Accent.Render(c.FixCmd))
			}
		}
	}
	return strings.Join(lines, "\n"), cursorLine
}

func (m Model) renderLog() string {
	if len(m.events) == 0 {
		return "\n  " + ui.S.Muted.Render("no events yet — changes in the graph appear here live")
	}
	var b strings.Builder
	b.WriteString("\n")
	for _, e := range m.events {
		b.WriteString(fmt.Sprintf("  %s %s %s\n", ui.S.Muted.Render(e.at.Format("15:04:05")), ui.Glyph(e.level), e.text))
	}
	return b.String()
}

// ---------------------------------------------------------------- overlays

func (m Model) box(title, body string, w int) string {
	st := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(ui.S.P.Accent)).
		Padding(0, 1).
		Width(w - 2)
	return st.Render(ui.S.Title.Render(title) + "\n" + body)
}

func (m Model) overlayView() string {
	bw, bh := m.overlayBox()
	switch m.overlay {
	case ovHelp:
		text := m.helpCache.text
		if m.helpCache.width != bw-6 || text == "" {
			text = m.helpText(bw - 6)
		}
		return m.box("Help", m.clipHeight(text, bh-3), bw)
	case ovPalette:
		var b strings.Builder
		b.WriteString(m.input.View() + "\n")
		sug := m.suggestions()
		for i, s := range sug {
			if i >= bh-6 {
				break
			}
			desc := ""
			for _, c := range paletteCommands {
				if c.name == s {
					desc = c.desc
				}
			}
			name := fmt.Sprintf("%-10s", s)
			if i == m.sugSel {
				name = ui.S.Badge.Render(s) + strings.Repeat(" ", max(10-len(s)-2, 0))
			}
			b.WriteString("  " + name + " " + ui.S.Muted.Render(desc) + "\n")
		}
		return m.box("Command", strings.TrimRight(b.String(), "\n"), bw)
	case ovConfirm:
		body := m.markdown(m.confirm.prompt, bw-6)
		body += "\n" + ui.S.Muted.Render("A snapshot is taken first; failures roll back.") + "\n\n" +
			ui.S.Badge.Render("y") + " apply   " + ui.S.DangerBg.Render("n") + " cancel"
		return m.box("Confirm", body, bw)
	case ovOutput:
		return m.box(":"+m.outCmd, m.outVP.View()+"\n"+ui.S.Muted.Render("j/k scroll · esc close"), bw)
	}
	return ""
}

func (m Model) clipHeight(s string, h int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > h && h > 0 {
		lines = lines[:h]
	}
	return strings.Join(lines, "\n")
}

func (m Model) markdown(src string, width int) string {
	if !m.color {
		return src
	}
	r, err := glamour.NewTermRenderer(glamour.WithStandardStyle("dark"), glamour.WithWordWrap(width))
	if err != nil {
		return src
	}
	out, err := r.Render(src)
	if err != nil {
		return src
	}
	return strings.Trim(out, "\n")
}

func (m *Model) helpTextCached(width int) string {
	if m.helpCache.width == width && m.helpCache.text != "" {
		return m.helpCache.text
	}
	m.helpCache.width, m.helpCache.text = width, m.markdown(helpMarkdown, width)
	return m.helpCache.text
}

func (m Model) helpText(width int) string {
	return m.markdown(helpMarkdown, width)
}

const helpMarkdown = `## Keys

| key | action |
|-----|--------|
| 1–6, tab / shift+tab | switch view |
| j / k, ↑ / ↓ | move or scroll |
| g / G | top / bottom |
| r | refresh now |
| : | command palette (every CLI command) |
| ? | this help |
| q, ctrl+c | quit |

## Views

- **mixer** — ←/→ volume ±5%, **m** mute, **d** make default
- **devices** — ←/→ pick a profile, **enter** apply
- **doctor** — **f** repair everything that is auto-fixable
- **graph** — **p** show ports, **a** drivers and MIDI
- **log** — live changes in the graph

## Command palette

Type a command and press enter. Built-ins: ` + "`quit` `help` `refresh` `view <name>` `fix`" + `.
Anything else runs as a pipefire command, e.g. ` + "`link Firefox \"Music Bus\"`" + `,
` + "`clock --quantum 256`" + `, ` + "`snapshot restore`" + `, ` + "`restart`" + `.

Every change that alters routing, defaults, profiles or the clock takes a
snapshot first. Undo with ` + "`snapshot restore <id>`" + `.
`
