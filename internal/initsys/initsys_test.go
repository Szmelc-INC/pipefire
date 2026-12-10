package initsys

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Szmelc-INC/pipefire/internal/pw"
)

type fakeProc struct {
	procs   []Process
	files   map[string]bool
	pid1    string
	signals []string
	spawned []string
	dead    map[int]bool
}

func (f *fakeProc) List() ([]Process, error) { return f.procs, nil }
func (f *fakeProc) Signal(pid int, sig syscall.Signal) error {
	f.signals = append(f.signals, sig.String()+" "+strconv.Itoa(pid))
	if f.dead == nil {
		f.dead = map[int]bool{}
	}
	f.dead[pid] = true
	return nil
}
func (f *fakeProc) Alive(pid int) bool       { return !f.dead[pid] }
func (f *fakeProc) FileExists(p string) bool { return f.files[p] }
func (f *fakeProc) PID1() string             { return f.pid1 }
func (f *fakeProc) Spawn(argv []string, _ string) (int, error) {
	f.spawned = append(f.spawned, strings.Join(argv, " "))
	return 1, nil
}

func itoa(i int) string { return strings.TrimSpace(strings.Repeat(" ", 0) + fmtInt(i)) }
func fmtInt(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for i > 0 {
		s = string(rune('0'+i%10)) + s
		i /= 10
	}
	return s
}

func TestResetFailedOnlyUnderSystemd(t *testing.T) {
	r := pw.NewFakeRunner()
	p := &fakeProc{files: map[string]bool{}, pid1: "runit"}
	if err := newMgr(r, p).ResetFailed(context.Background()); err != nil || len(r.CallsWithPrefix("systemctl")) != 0 {
		t.Fatalf("no systemctl outside systemd: %v %v", err, r.Calls)
	}
	p.files["/run/systemd/system"] = true
	if err := newMgr(r, p).ResetFailed(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := "systemctl --user reset-failed wireplumber.service pipewire-pulse.service pipewire.service"
	if got := r.CallsWithPrefix("systemctl --user reset-failed"); len(got) != 1 || got[0] != want {
		t.Fatalf("got %v", got)
	}
}

func newMgr(r *pw.FakeRunner, p *fakeProc) *Manager {
	return &Manager{R: r, P: p, Sleep: func(time.Duration) {}}
}

func setXDG(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "s"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "c"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "k"))
}

func TestDetectNeverAssumesSystemd(t *testing.T) {
	r := pw.NewFakeRunner()
	p := &fakeProc{files: map[string]bool{}, pid1: "runit"}
	if k := newMgr(r, p).Detect(context.Background()); k != Runit {
		t.Fatalf("kind %s", k)
	}
	if len(r.Calls) != 0 {
		t.Fatalf("systemctl called without /run/systemd/system: %v", r.Calls)
	}
	p.files["/run/systemd/system"] = true
	r.Fail("systemctl --user show-environment", "Failed to connect to bus")
	if k := newMgr(r, p).Detect(context.Background()); k != Runit {
		t.Fatalf("unreachable user manager must not count as systemd, got %s", k)
	}
	r.On("systemctl --user show-environment", "HOME=/x")
	if k := newMgr(r, p).Detect(context.Background()); k != Systemd {
		t.Fatalf("kind %s", k)
	}
}

func TestRestartPlanSystemd(t *testing.T) {
	setXDG(t)
	r := pw.NewFakeRunner()
	r.On("systemctl --user show-environment", "HOME=/x")
	for _, s := range Services {
		r.On("systemctl --user is-active "+s+".service", "active\n")
	}
	p := &fakeProc{files: map[string]bool{"/run/systemd/system": true}, procs: []Process{
		{PID: 10, Name: "pipewire", Argv: []string{"/usr/bin/pipewire"}, Parent: "systemd"},
	}}
	plan, err := newMgr(r, p).RestartPlan(context.Background(), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != 1 || plan[0].Cmd != "systemctl --user restart wireplumber.service pipewire-pulse.service pipewire.service" {
		t.Fatalf("plan %+v", plan)
	}
}

func TestRestartPlanStandaloneRespawns(t *testing.T) {
	setXDG(t)
	r := pw.NewFakeRunner()
	p := &fakeProc{files: map[string]bool{}, pid1: "init", procs: []Process{
		{PID: 10, Name: "pipewire", Argv: []string{"/usr/bin/pipewire"}, Parent: "Hyprland"},
		{PID: 11, Name: "wireplumber", Argv: []string{"/usr/bin/wireplumber"}, Parent: "Hyprland"},
		{PID: 12, Name: "pipewire-pulse", Argv: []string{"/usr/bin/pipewire-pulse"}, Parent: "s6-supervise", Managed: true},
	}}
	m := newMgr(r, p)
	plan, err := m.RestartPlan(context.Background(), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range plan {
		if err := a.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.CallsWithPrefix("systemctl")) != 0 {
		t.Fatalf("systemctl must not run: %v", r.Calls)
	}
	if got := strings.Join(p.spawned, ","); got != "/usr/bin/pipewire,/usr/bin/wireplumber" {
		t.Fatalf("respawn order %q (daemon must start before session manager; supervised pulse must not be respawned)", got)
	}
	if !strings.Contains(strings.Join(p.signals, ","), "terminated 12") {
		t.Fatalf("supervised process not signalled: %v", p.signals)
	}
}

func TestRestartPlanOnlyWirePlumber(t *testing.T) {
	setXDG(t)
	r := pw.NewFakeRunner()
	p := &fakeProc{files: map[string]bool{}, procs: []Process{
		{PID: 10, Name: "pipewire", Argv: []string{"pipewire"}},
		{PID: 11, Name: "wireplumber", Argv: []string{"wireplumber"}},
	}}
	plan, _ := newMgr(r, p).RestartPlan(context.Background(), []string{"wireplumber"}, true)
	var cmds []string
	for _, a := range plan {
		cmds = append(cmds, a.Cmd)
	}
	got := strings.Join(cmds, "\n")
	if strings.Contains(got, "kill -TERM 10") {
		t.Fatalf("pipewire must not be touched:\n%s", got)
	}
	if !strings.Contains(got, "kill -TERM 11") || !strings.Contains(got, "mv ") || !strings.HasSuffix(got, "wireplumber &") {
		t.Fatalf("plan:\n%s", got)
	}
}
