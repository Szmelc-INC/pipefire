// Package tui is PipeFire's interactive terminal UI (bubbletea + lipgloss +
// bubbles + glamour). It reads the graph in the background, never blocks the
// UI on a tool call, and performs every mutation through the same backend,
// snapshot store and mutator as the CLI.
package tui

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/Szmelc-INC/pipefire/internal/cli"
	"github.com/Szmelc-INC/pipefire/internal/doctor"
	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/state"
	"github.com/Szmelc-INC/pipefire/internal/ui"
)

type view int

const (
	vOverview view = iota
	vGraph
	vMixer
	vDevices
	vDoctor
	vLog
	numViews
)

var viewNames = [...]string{"overview", "graph", "mixer", "devices", "wizard", "log"}

func viewByName(s string) (view, bool) {
	if s == "doctor" { // old name, still valid in configs and scripts
		return vDoctor, true
	}
	for i, n := range viewNames {
		if n == s || (len(s) >= 2 && strings.HasPrefix(n, s)) {
			return view(i), true
		}
	}
	return 0, false
}

type overlay int

const (
	ovNone overlay = iota
	ovHelp
	ovPalette
	ovConfirm
	ovOutput
)

// event is one line in the live log.
type event struct {
	at    time.Time
	level ui.Level
	text  string
}

type confirmState struct {
	prompt  string
	reason  string
	actions []state.Action
}

// Model is the root bubbletea model.
type Model struct {
	a       *cli.App
	refresh time.Duration
	color   bool

	w, h int
	view view

	g       *pw.Graph
	gErr    error
	rep     doctor.Report
	at      time.Time
	loading bool

	events []event

	vp     viewport.Model
	outVP  viewport.Model
	cursor [numViews]int
	prof   map[int]int // device id -> candidate profile index (position)
	ports  bool
	all    bool

	overlay overlay
	input   textinput.Model
	sugSel  int
	confirm *confirmState
	output  string
	outCmd  string

	msg      string
	msgLevel ui.Level
	msgAt    time.Time

	helpCache struct {
		width int
		text  string
	}
}

// Messages.
type (
	graphMsg struct {
		g   *pw.Graph
		err error
		rep doctor.Report
		at  time.Time
	}
	tickMsg   time.Time
	actionMsg struct {
		text string
		err  error
	}
	execMsg struct {
		cmdline string
		out     string
		code    int
	}
)

// New builds the model.
func New(a *cli.App) Model {
	ti := textinput.New()
	ti.Prompt = ": "
	ti.Placeholder = "command (tab completes, enter runs, esc cancels)"
	ti.CharLimit = 512
	start := vOverview
	if v, ok := viewByName(a.Cfg.TUI.StartView); ok {
		start = v
	}
	refresh := a.Cfg.TUI.Refresh.Duration
	if refresh <= 0 {
		refresh = 2 * time.Second
	}
	m := Model{
		a: a, refresh: refresh, view: start, input: ti,
		prof:  map[int]int{},
		vp:    viewport.New(80, 20),
		outVP: viewport.New(80, 20),
		color: ui.ColorEnabled(),
	}
	m.vp.MouseWheelEnabled = true
	return m
}

// Run starts the TUI on the terminal.
func Run(a *cli.App) error {
	ui.Setup(a.ColorMode(), a.Palette(), os.Stdout)
	p := tea.NewProgram(New(a), tea.WithAltScreen(), tea.WithMouseCellMotion())
	_, err := p.Run()
	return err
}

// Render produces one frame without a terminal: it reads the graph once,
// switches to view and returns View(). It never mutates anything.
func Render(a *cli.App, w, h int, viewName string) (string, error) {
	m := New(a)
	if viewName != "" {
		v, ok := viewByName(viewName)
		if !ok {
			return "", fmt.Errorf("unknown view %q (want %s)", viewName, strings.Join(viewNames[:], ", "))
		}
		m.view = v
	}
	nm, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	nm, _ = nm.Update(m.fetch()())
	return nm.View(), nil
}

// Init implements tea.Model.
func (m Model) Init() tea.Cmd {
	return tea.Batch(m.fetch(), m.tick())
}

func (m Model) tick() tea.Cmd {
	return tea.Tick(m.refresh, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// fetch reads the graph and runs the doctor off the UI goroutine.
func (m Model) fetch() tea.Cmd {
	a := m.a
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), a.Timeout)
		defer cancel()
		g, err := a.B.Dump(ctx)
		return graphMsg{g: g, err: err, rep: a.Doctor(g, err), at: time.Now()}
	}
}

func (m *Model) flash(level ui.Level, format string, args ...any) {
	m.msg = fmt.Sprintf(format, args...)
	m.msgLevel = level
	m.msgAt = time.Now()
}

func (m *Model) logEvent(level ui.Level, format string, args ...any) {
	m.events = append(m.events, event{at: time.Now(), level: level, text: fmt.Sprintf(format, args...)})
	if len(m.events) > 500 {
		m.events = m.events[len(m.events)-500:]
	}
}

// Update implements tea.Model.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.layout()
		m.syncContent()
		return m, nil
	case tickMsg:
		cmds := []tea.Cmd{m.tick()}
		if !m.loading {
			m.loading = true
			cmds = append(cmds, m.fetch())
		}
		return m, tea.Batch(cmds...)
	case graphMsg:
		m.loading = false
		m.diff(msg.g, msg.err)
		m.g, m.gErr, m.rep, m.at = msg.g, msg.err, msg.rep, msg.at
		m.clampCursors()
		m.syncContent()
		return m, nil
	case actionMsg:
		if msg.err != nil {
			d := pw.Translate(msg.err)
			m.flash(ui.Fail, "%s", d.Summary)
			m.logEvent(ui.Fail, "%s: %s", msg.text, d.Summary)
		} else {
			m.flash(ui.OK, "%s", msg.text)
			m.logEvent(ui.OK, "%s", msg.text)
		}
		m.loading = true
		return m, m.fetch()
	case execMsg:
		m.output, m.outCmd = msg.out, msg.cmdline
		m.overlay = ovOutput
		m.outVP.SetContent(m.clip(msg.out, m.outVP.Width))
		m.outVP.GotoTop()
		lvl := ui.OK
		if msg.code != 0 {
			lvl = ui.Fail
		}
		m.logEvent(lvl, ":%s (exit %d)", msg.cmdline, msg.code)
		m.loading = true
		return m, m.fetch()
	case tea.MouseMsg:
		if m.overlay != ovNone {
			return m, nil
		}
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		return m, cmd
	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m *Model) openHelp() {
	m.overlay = ovHelp
	bw, _ := m.overlayBox()
	m.helpTextCached(bw - 6)
}

// layout sizes the viewports: one header row, one tab row, one status row.
func (m *Model) layout() {
	bodyH := m.h - 3
	if bodyH < 1 {
		bodyH = 1
	}
	m.vp.Width, m.vp.Height = m.w, bodyH
	ow, oh := m.overlayBox()
	m.outVP.Width, m.outVP.Height = ow-4, oh-4
}

func (m Model) overlayBox() (int, int) {
	w := m.w - 6
	if w > 110 {
		w = 110
	}
	h := m.h - 5
	if w < 20 {
		w = 20
	}
	if h < 6 {
		h = 6
	}
	return w, h
}

// diff compares the new graph with the previous one and logs changes.
func (m *Model) diff(g *pw.Graph, err error) {
	switch {
	case err != nil && m.gErr == nil:
		m.logEvent(ui.Fail, "graph unreadable: %s", pw.Translate(err).Summary)
		return
	case err == nil && m.gErr != nil:
		m.logEvent(ui.OK, "graph readable again")
	}
	if g == nil || m.g == nil {
		if g != nil && m.g == nil {
			m.logEvent(ui.Info, "connected to PipeWire %s: %d nodes, %d links", g.Core.Version, len(g.Nodes), len(g.Links))
		}
		return
	}
	old := map[int]*pw.Node{}
	for _, n := range m.g.Nodes {
		old[n.Serial] = n
	}
	seen := map[int]bool{}
	for _, n := range g.Nodes {
		seen[n.Serial] = true
		o, ok := old[n.Serial]
		switch {
		case !ok:
			m.logEvent(ui.Info, "node added: %s (%s)", n.Label(), n.Kind())
		case o.State != n.State:
			lvl := ui.Info
			if n.State == "error" {
				lvl = ui.Fail
			}
			m.logEvent(lvl, "%s: %s → %s", n.Label(), o.State, n.State)
		}
		if ok && o.Mute != n.Mute {
			m.logEvent(ui.Info, "%s mute: %t", n.Label(), n.Mute)
		}
	}
	for s, n := range old {
		if !seen[s] {
			m.logEvent(ui.Info, "node removed: %s", n.Label())
		}
	}
	oldL := map[int]bool{}
	for _, l := range m.g.Links {
		oldL[l.Serial] = true
	}
	newL := map[int]bool{}
	added := 0
	for _, l := range g.Links {
		newL[l.Serial] = true
		if !oldL[l.Serial] {
			added++
		}
	}
	removed := 0
	for s := range oldL {
		if !newL[s] {
			removed++
		}
	}
	if added > 0 || removed > 0 {
		m.logEvent(ui.Info, "links: +%d −%d (now %d)", added, removed, len(g.Links))
	}
	if a, b := m.g.DefaultNodeName("default.audio.sink"), g.DefaultNodeName("default.audio.sink"); a != b {
		m.logEvent(ui.Info, "default sink → %s", b)
	}
}

// mixerNodes are the rows of the mixer view.
func (m Model) mixerNodes() []*pw.Node {
	if m.g == nil {
		return nil
	}
	var out []*pw.Node
	for _, k := range []string{"sink", "source", "playback", "capture"} {
		for _, n := range m.g.Nodes {
			if n.Kind() == k && n.HasVolume {
				out = append(out, n)
			}
		}
	}
	return out
}

func (m Model) devices() []*pw.Device {
	if m.g == nil {
		return nil
	}
	return m.g.Devices
}

func (m Model) itemCount(v view) int {
	switch v {
	case vMixer:
		return len(m.mixerNodes())
	case vDevices:
		return len(m.devices())
	case vDoctor:
		return len(m.rep.Checks)
	}
	return 0
}

func (m *Model) clampCursors() {
	for v := view(0); v < numViews; v++ {
		n := m.itemCount(v)
		if m.cursor[v] >= n {
			m.cursor[v] = n - 1
		}
		if m.cursor[v] < 0 {
			m.cursor[v] = 0
		}
	}
}

// ---------------------------------------------------------------- keys

func (m Model) handleKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch m.overlay {
	case ovHelp:
		switch k.String() {
		case "esc", "?", "q", "enter":
			m.overlay = ovNone
		}
		return m, nil
	case ovOutput:
		switch k.String() {
		case "esc", "q", "enter":
			m.overlay = ovNone
			return m, nil
		}
		var cmd tea.Cmd
		m.outVP, cmd = m.outVP.Update(k)
		return m, cmd
	case ovConfirm:
		switch k.String() {
		case "y", "Y", "enter":
			c := m.confirm
			m.overlay, m.confirm = ovNone, nil
			return m, m.applyCmd(c)
		case "n", "N", "esc", "q":
			m.overlay, m.confirm = ovNone, nil
			m.flash(ui.Info, "cancelled")
		}
		return m, nil
	case ovPalette:
		return m.paletteKey(k)
	}

	switch k.String() {
	case "ctrl+c", "q":
		return m, tea.Quit
	case "?", "f1":
		m.openHelp()
		return m, nil
	case ":":
		m.overlay = ovPalette
		m.input.SetValue("")
		m.sugSel = 0
		return m, m.input.Focus()
	case "tab", "L":
		m.view = (m.view + 1) % numViews
	case "shift+tab", "H":
		m.view = (m.view + numViews - 1) % numViews
	case "1", "2", "3", "4", "5", "6":
		m.view = view(k.String()[0] - '1')
	case "r", "ctrl+r":
		m.loading = true
		m.flash(ui.Info, "refreshing…")
		return m, m.fetch()
	case "j", "down":
		if n := m.itemCount(m.view); n > 0 {
			m.cursor[m.view] = min(m.cursor[m.view]+1, n-1)
		} else {
			m.vp.ScrollDown(1)
		}
	case "k", "up":
		if m.itemCount(m.view) > 0 {
			m.cursor[m.view] = max(m.cursor[m.view]-1, 0)
		} else {
			m.vp.ScrollUp(1)
		}
	case "g", "home":
		m.cursor[m.view] = 0
		m.vp.GotoTop()
	case "G", "end":
		m.cursor[m.view] = max(m.itemCount(m.view)-1, 0)
		m.vp.GotoBottom()
	case "pgdown", "ctrl+d":
		m.vp.HalfPageDown()
	case "pgup", "ctrl+u":
		m.vp.HalfPageUp()
	default:
		if cmd := m.viewKey(k.String()); cmd != nil {
			return m, cmd
		}
	}
	m.syncContent()
	return m, nil
}

// viewKey handles keys that only mean something in the current view.
func (m *Model) viewKey(key string) tea.Cmd {
	switch m.view {
	case vGraph:
		switch key {
		case "p":
			m.ports = !m.ports
		case "a":
			m.all = !m.all
		}
	case vMixer:
		nodes := m.mixerNodes()
		if len(nodes) == 0 {
			return nil
		}
		n := nodes[m.cursor[vMixer]]
		b := m.a.B
		id, label, vol, mute := n.ID, n.Label(), n.Volume, n.Mute
		step := func(d float64) tea.Cmd {
			v := vol + d
			if v < 0 {
				v = 0
			}
			if v > 1.5 {
				v = 1.5
			}
			return m.do(fmt.Sprintf("%s volume %.0f%%", label, v*100), func(ctx context.Context) error { return b.SetVolume(ctx, id, v) })
		}
		switch key {
		case "l", "right", "+", "=":
			return step(0.05)
		case "h", "left", "-":
			return step(-0.05)
		case "m", " ":
			return m.do(fmt.Sprintf("%s mute %t", label, !mute), func(ctx context.Context) error { return b.SetMute(ctx, id, !mute) })
		case "d":
			if !n.IsAudioDevice() {
				m.flash(ui.Warn, "%s is a stream; only sinks and sources can be default", label)
				return nil
			}
			m.confirm = &confirmState{
				prompt: fmt.Sprintf("Make **%s** the default %s?", label, n.Kind()),
				reason: "set default",
				actions: []state.Action{{Desc: "make " + label + " the default", Cmd: fmt.Sprintf("wpctl set-default %d", id),
					Run: func(ctx context.Context) error { return b.SetDefault(ctx, id) }}},
			}
			m.overlay = ovConfirm
		}
	case vDevices:
		devs := m.devices()
		if len(devs) == 0 {
			return nil
		}
		d := devs[m.cursor[vDevices]]
		cur := m.profCursor(d)
		switch key {
		case "l", "right", "]":
			if cur < len(d.Profiles)-1 {
				m.prof[d.ID] = cur + 1
			}
		case "h", "left", "[":
			if cur > 0 {
				m.prof[d.ID] = cur - 1
			}
		case "enter":
			if len(d.Profiles) == 0 {
				return nil
			}
			p := d.Profiles[cur]
			if d.Profile != nil && d.Profile.Index == p.Index {
				m.flash(ui.Info, "%s already uses %s", d.Label(), p.Name)
				return nil
			}
			id, idx, b := d.ID, p.Index, m.a.B
			m.confirm = &confirmState{
				prompt: fmt.Sprintf("Switch **%s** to profile **%s**?", d.Label(), p.Name),
				reason: "device profile",
				actions: []state.Action{{Desc: fmt.Sprintf("switch %s to %s", d.Label(), p.Name), Cmd: fmt.Sprintf("wpctl set-profile %d %d", id, idx),
					Run: func(ctx context.Context) error { return b.SetProfile(ctx, id, idx) }}},
			}
			m.overlay = ovConfirm
		}
	case vDoctor:
		if key == "f" || key == "F" {
			fixes := m.rep.Fixes()
			if len(fixes) == 0 {
				m.flash(ui.OK, "nothing to repair automatically")
				return nil
			}
			var lines []string
			for _, f := range fixes {
				lines = append(lines, "- "+f.Desc+"  `"+f.Cmd+"`")
			}
			m.confirm = &confirmState{
				prompt:  "Apply these repairs?\n\n" + strings.Join(lines, "\n"),
				reason:  "wizard --fix (tui)",
				actions: fixes,
			}
			m.overlay = ovConfirm
		}
	}
	return nil
}

// profCursor returns the candidate profile position for a device, starting
// at the active profile.
func (m Model) profCursor(d *pw.Device) int {
	if p, ok := m.prof[d.ID]; ok && p < len(d.Profiles) {
		return p
	}
	if d.Profile != nil {
		for i, p := range d.Profiles {
			if p.Index == d.Profile.Index {
				return i
			}
		}
	}
	return 0
}

// do runs a quick, instantly reversible change (volume, mute) without a
// snapshot.
func (m Model) do(text string, f func(context.Context) error) tea.Cmd {
	a := m.a
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), a.Timeout)
		defer cancel()
		return actionMsg{text: text, err: f(ctx)}
	}
}

// applyCmd runs confirmed actions through the snapshot-first mutator.
func (m Model) applyCmd(c *confirmState) tea.Cmd {
	a, g := m.a, m.g
	return func() tea.Msg {
		if g == nil {
			return actionMsg{text: c.reason, err: fmt.Errorf("graph not loaded yet")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), a.Timeout*time.Duration(len(c.actions)+3))
		defer cancel()
		res, err := a.Mutator(false).Apply(ctx, c.reason, g, c.actions)
		text := fmt.Sprintf("%s: %d applied", c.reason, len(res.Applied))
		if res.SnapshotID != "" {
			text += " · undo: :snapshot restore " + res.SnapshotID
		}
		return actionMsg{text: text, err: err}
	}
}

// ---------------------------------------------------------------- palette

// paletteCommands are offered as suggestions. Anything not built in is run
// as a pipefire CLI command.
var paletteCommands = []struct{ name, desc string }{
	{"quit", "leave PipeFire"},
	{"help", "keys and commands"},
	{"refresh", "re-read the graph now"},
	{"view", "switch view: overview graph mixer devices wizard log"},
	{"fix", "repair everything the wizard can fix (asks first)"},
	{"status", "CLI status summary"},
	{"wizard", "full audit including xruns"},
	{"link", "link <src> <dst> — any-to-any, snapshot first"},
	{"unlink", "unlink <src> [<dst>] | --id N"},
	{"volume", "volume <node> <50%|+5%|-5%>"},
	{"mute", "mute <node> [on|off|toggle]"},
	{"default", "default <node>"},
	{"clock", "clock [--rate N] [--quantum N] [--reset]"},
	{"device", "device list | profiles <dev> | profile <dev> <p>"},
	{"snapshot", "snapshot list | create | restore [id] | show"},
	{"services", "init system and daemon supervision"},
	{"reload", "restart WirePlumber only, keep streams"},
	{"restart", "restart the stack and restore routing"},
	{"top", "pw-top sample"},
	{"graph", "CLI graph tree"},
}

func (m Model) suggestions() []string {
	val := strings.TrimSpace(m.input.Value())
	if strings.Contains(val, " ") {
		return nil
	}
	var out []string
	for _, c := range paletteCommands {
		if strings.HasPrefix(c.name, val) {
			out = append(out, c.name)
		}
	}
	return out
}

func (m Model) paletteKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "esc", "ctrl+c":
		m.overlay = ovNone
		m.input.Blur()
		return m, nil
	case "up", "ctrl+p":
		m.sugSel = max(m.sugSel-1, 0)
		return m, nil
	case "down", "ctrl+n":
		m.sugSel = min(m.sugSel+1, max(len(m.suggestions())-1, 0))
		return m, nil
	case "tab":
		if s := m.suggestions(); len(s) > 0 {
			m.input.SetValue(s[min(m.sugSel, len(s)-1)] + " ")
			m.input.CursorEnd()
			m.sugSel = 0
		}
		return m, nil
	case "enter":
		line := strings.TrimSpace(m.input.Value())
		m.overlay = ovNone
		m.input.Blur()
		return m.runPalette(line)
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(k)
	m.sugSel = 0
	return m, cmd
}

func (m Model) runPalette(line string) (tea.Model, tea.Cmd) {
	args, err := splitArgs(line)
	if err != nil {
		m.flash(ui.Fail, "%s", err)
		return m, nil
	}
	if len(args) == 0 {
		return m, nil
	}
	switch args[0] {
	case "q", "quit", "exit":
		return m, tea.Quit
	case "help", "?":
		m.openHelp()
		return m, nil
	case "refresh", "r":
		m.loading = true
		return m, m.fetch()
	case "fix":
		m.view = vDoctor
		cmd := m.viewKey("f")
		m.syncContent()
		return m, cmd
	case "view", "v":
		if len(args) == 2 {
			if v, ok := viewByName(args[1]); ok {
				m.view = v
				m.syncContent()
				return m, nil
			}
		}
		m.flash(ui.Fail, "views: %s", strings.Join(viewNames[:], ", "))
		return m, nil
	case "tui":
		m.flash(ui.Warn, "already in the TUI")
		return m, nil
	}
	if v, ok := viewByName(args[0]); ok && len(args) == 1 && args[0] != "graph" && args[0] != "wizard" && args[0] != "doctor" {
		m.view = v
		m.syncContent()
		return m, nil
	}
	a := m.a
	m.flash(ui.Info, "running: %s", line)
	return m, func() tea.Msg {
		out, code := a.Exec(args)
		return execMsg{cmdline: line, out: out, code: code}
	}
}

// splitArgs splits a command line with single/double quotes and backslash
// escapes, like a shell would for plain words.
func splitArgs(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	inWord := false
	var quote rune
	esc := false
	for _, r := range s {
		switch {
		case esc:
			cur.WriteRune(r)
			esc = false
		case r == '\\' && quote != '\'':
			esc, inWord = true, true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote, inWord = r, true
		case r == ' ' || r == '\t':
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote")
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out, nil
}
