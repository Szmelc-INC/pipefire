package tui

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Szmelc-INC/pipefire/internal/cli"
	"github.com/Szmelc-INC/pipefire/internal/initsys"
	"github.com/Szmelc-INC/pipefire/internal/pw"
)

type nopProc struct{}

func (nopProc) List() ([]initsys.Process, error)    { return nil, nil }
func (nopProc) Signal(int, syscall.Signal) error    { return nil }
func (nopProc) Alive(int) bool                      { return false }
func (nopProc) Spawn([]string, string) (int, error) { return 0, nil }
func (nopProc) FileExists(string) bool              { return false }
func (nopProc) PID1() string                        { return "init" }

func setup(t *testing.T) (Model, *pw.FakeRunner, *cli.App) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "c"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "s"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "k"))
	t.Setenv("XDG_RUNTIME_DIR", root)
	b, err := os.ReadFile("../../testdata/dump.json")
	if err != nil {
		t.Fatal(err)
	}
	f := pw.NewFakeRunner()
	f.On("pw-dump", string(b))
	a := &cli.App{
		Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Runner: f, NoColor: true,
		Init:  &initsys.Manager{R: f, P: nopProc{}, Sleep: func(time.Duration) {}},
		Procs: func() []string { return nil },
	}
	if err := a.Prepare(); err != nil {
		t.Fatal(err)
	}
	m := New(a)
	m = step(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	m = step(t, m, m.fetch()())
	return m, f, a
}

func step(t *testing.T, m Model, msg tea.Msg) Model {
	t.Helper()
	nm, _ := m.Update(msg)
	return nm.(Model)
}

// press sends a key and runs the resulting command chain one level deep,
// feeding its message back, like the bubbletea runtime would.
func press(t *testing.T, m Model, key string) Model {
	t.Helper()
	var k tea.KeyMsg
	switch key {
	case "enter":
		k = tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		k = tea.KeyMsg{Type: tea.KeyEsc}
	case "tab":
		k = tea.KeyMsg{Type: tea.KeyTab}
	default:
		k = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
	}
	nm, cmd := m.Update(k)
	m = nm.(Model)
	if cmd != nil {
		if msg := cmd(); msg != nil {
			if _, isBatch := msg.(tea.BatchMsg); !isBatch {
				if _, quit := msg.(tea.QuitMsg); !quit {
					m = step(t, m, msg)
				}
			}
		}
	}
	return m
}

func typeText(t *testing.T, m Model, s string) Model {
	nm, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
	return nm.(Model)
}

func TestOverviewRenders(t *testing.T) {
	m, _, _ := setup(t)
	v := m.View()
	for _, want := range []string{"PipeFire", "PipeWire 1.6.12", "fail", "1 overview", "Problems", "Node in error"} {
		if !strings.Contains(v, want) {
			t.Errorf("overview missing %q:\n%s", want, v)
		}
	}
	for i, l := range strings.Split(v, "\n") {
		if w := lipgloss.Width(l); w > 120 {
			t.Errorf("line %d is %d cells wide (> 120)", i, w)
		}
	}
}

func TestViewSwitching(t *testing.T) {
	m, _, _ := setup(t)
	m = press(t, m, "2")
	if m.view != vGraph || !strings.Contains(m.View(), "Sinks (4)") {
		t.Fatalf("graph view:\n%s", m.View())
	}
	m = press(t, m, "tab")
	if m.view != vMixer {
		t.Fatalf("tab did not advance: %v", m.view)
	}
	m = press(t, m, "6")
	if m.view != vLog || !strings.Contains(m.View(), "connected to PipeWire") {
		t.Fatalf("log view:\n%s", m.View())
	}
}

func TestMixerVolumeAndMute(t *testing.T) {
	m, f, _ := setup(t)
	m = press(t, m, "3")
	if !strings.Contains(m.View(), "MUTED") || !strings.Contains(m.View(), "Firefox") {
		t.Fatalf("mixer:\n%s", m.View())
	}
	m = press(t, m, "l")
	if len(f.CallsWithPrefix("wpctl set-volume 40 0.550")) != 1 {
		t.Fatalf("volume up not sent: %v", f.Calls)
	}
	m = press(t, m, "m")
	if len(f.CallsWithPrefix("wpctl set-mute 40 0")) != 1 {
		t.Fatalf("unmute not sent: %v", f.Calls)
	}
	if !strings.Contains(m.msg, "mute") {
		t.Fatalf("no status message: %q", m.msg)
	}
}

func TestDeviceProfileNeedsConfirmAndSnapshots(t *testing.T) {
	m, f, a := setup(t)
	m = press(t, m, "4")
	m = press(t, m, "j") // device 31 (headphones)
	m = press(t, m, "h") // headset-head-unit -> a2dp-sink
	m = press(t, m, "enter")
	if m.overlay != ovConfirm || !strings.Contains(m.View(), "Confirm") {
		t.Fatalf("no confirm overlay:\n%s", m.View())
	}
	if len(f.CallsWithPrefix("wpctl set-profile")) != 0 {
		t.Fatal("profile changed before confirmation")
	}
	m = press(t, m, "y")
	if len(f.CallsWithPrefix("wpctl set-profile 31 1")) != 1 {
		t.Fatalf("profile not switched: %v", f.Calls)
	}
	l, _ := a.Store().List()
	if len(l) != 1 {
		t.Fatalf("no snapshot taken: %v", l)
	}
	if !strings.Contains(m.msg, "undo") {
		t.Fatalf("message lacks undo hint: %q", m.msg)
	}
}

func TestConfirmCancel(t *testing.T) {
	m, f, _ := setup(t)
	m = press(t, m, "5")
	m = press(t, m, "f")
	if m.overlay != ovConfirm {
		t.Fatal("fix must ask first")
	}
	m = press(t, m, "n")
	if m.overlay != ovNone || len(f.CallsWithPrefix("wpctl")) != 0 {
		t.Fatalf("cancel still applied: %v", f.Calls)
	}
	m = press(t, m, "f")
	m = press(t, m, "y")
	if len(f.CallsWithPrefix("pw-link -d 202")) != 1 {
		t.Fatalf("fixes not applied: %v", f.Calls)
	}
}

func TestPaletteRunsCLI(t *testing.T) {
	m, _, _ := setup(t)
	m = press(t, m, ":")
	if m.overlay != ovPalette {
		t.Fatal("palette not open")
	}
	m = typeText(t, m, "cl")
	if s := m.suggestions(); len(s) != 1 || s[0] != "clock" {
		t.Fatalf("suggestions %v", s)
	}
	m = press(t, m, "tab")
	m = press(t, m, "enter")
	if m.overlay != ovOutput || !strings.Contains(m.output, "48000 Hz") {
		t.Fatalf("output overlay %v %q", m.overlay, m.output)
	}
	m = press(t, m, "esc")
	m = press(t, m, ":")
	m = typeText(t, m, "view devices")
	m = press(t, m, "enter")
	if m.view != vDevices {
		t.Fatalf("view builtin failed: %v", m.view)
	}
}

func TestHelpOverlay(t *testing.T) {
	m, _, _ := setup(t)
	m = press(t, m, "?")
	if m.overlay != ovHelp || !strings.Contains(m.View(), "Keys") {
		t.Fatalf("help:\n%s", m.View())
	}
	m = press(t, m, "esc")
	if m.overlay != ovNone {
		t.Fatal("esc did not close help")
	}
}

func TestDaemonDownView(t *testing.T) {
	m, f, _ := setup(t)
	f.Fail("pw-dump", "can't connect: Host is down")
	m = step(t, m, m.fetch()())
	m.g = nil
	m.syncContent()
	v := m.View()
	if !strings.Contains(v, "daemon unreachable") && !strings.Contains(v, "not reachable") {
		t.Fatalf("daemon-down view:\n%s", v)
	}
}

func TestTinyTerminalNoPanic(t *testing.T) {
	m, _, _ := setup(t)
	for _, size := range [][2]int{{20, 5}, {40, 10}, {1, 1}} {
		m = step(t, m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for v := 1; v <= 6; v++ {
			m = press(t, m, string(rune('0'+v)))
			_ = m.View()
		}
		m = press(t, m, "?")
		_ = m.View()
		m = press(t, m, "esc")
	}
}

func TestSplitArgs(t *testing.T) {
	got, err := splitArgs(`link Firefox "Music Bus" 'a b' c\ d`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"link", "Firefox", "Music Bus", "a b", "c d"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("%q", got)
	}
	if _, err := splitArgs(`link "open`); err == nil {
		t.Fatal("unterminated quote accepted")
	}
}

// TestPaletteExecDoesNotRaceView runs palette commands off the UI goroutine
// while View() renders, as the bubbletea runtime does. Run with -race.
func TestPaletteExecDoesNotRaceView(t *testing.T) {
	m, _, _ := setup(t)
	m = press(t, m, "2")
	done := make(chan struct{})
	for i := 0; i < 2; i++ {
		_, cmd := m.runPalette("clock")
		go func() {
			defer func() { done <- struct{}{} }()
			_ = cmd()
		}()
	}
	for i := 0; i < 50; i++ {
		_ = m.View()
	}
	<-done
	<-done
}
