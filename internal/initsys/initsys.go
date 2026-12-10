// Package initsys detects how the PipeWire stack is supervised and builds
// restart plans that work with or without systemd.
//
// Per service, the strategy is chosen from what is actually running:
//   - an active systemd user unit is restarted with `systemctl --user`;
//   - a process whose parent is a supervisor (runit, s6, OpenRC
//     supervise-daemon, dinit) gets SIGTERM and the supervisor respawns it;
//   - a free-standing process gets SIGTERM and is respawned detached with the
//     same command line, logging to $XDG_STATE_HOME/pipefire/logs.
//
// systemctl is never called unless systemd is detected as the user manager.
package initsys

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Szmelc-INC/pipefire/internal/paths"
	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/state"
)

// Kind is the detected init / service manager.
type Kind string

const (
	Systemd    Kind = "systemd"
	OpenRC     Kind = "openrc"
	Runit      Kind = "runit"
	S6         Kind = "s6"
	Dinit      Kind = "dinit"
	Standalone Kind = "standalone"
)

// Services in stop order (session manager first, daemon last).
var Services = []string{"wireplumber", "pipewire-pulse", "pipewire"}

// supervisors are parent process names that respawn their children.
var supervisors = map[string]bool{
	"runsv": true, "s6-supervise": true, "supervise-daemon": true, "dinit": true,
}

// Process is one running stack process.
type Process struct {
	PID     int      `json:"pid"`
	Name    string   `json:"name"`
	Argv    []string `json:"argv"`
	Parent  string   `json:"parent"`
	Managed bool     `json:"supervised"`
}

// ProcOps abstracts the process table so plans are testable.
type ProcOps interface {
	List() ([]Process, error)
	Signal(pid int, sig syscall.Signal) error
	Alive(pid int) bool
	Spawn(argv []string, logPath string) (int, error)
	FileExists(path string) bool
	PID1() string
}

// Manager inspects and restarts the stack.
type Manager struct {
	R     pw.Runner
	P     ProcOps
	Sleep func(time.Duration)
}

// New returns a Manager for the real system.
func New(r pw.Runner) *Manager {
	if r == nil {
		r = pw.ExecRunner{}
	}
	return &Manager{R: r, P: RealProc{Root: "/proc"}, Sleep: time.Sleep}
}

// Detect returns the user-level service manager.
func (m *Manager) Detect(ctx context.Context) Kind {
	if m.P.FileExists("/run/systemd/system") && m.R.Has("systemctl") {
		if _, err := m.R.Run(ctx, "systemctl", "--user", "show-environment"); err == nil {
			return Systemd
		}
	}
	switch m.P.PID1() {
	case "runit":
		return Runit
	case "s6-svscan":
		return S6
	case "dinit":
		return Dinit
	case "openrc-init":
		return OpenRC
	}
	if m.P.FileExists("/run/openrc") {
		return OpenRC
	}
	return Standalone
}

// ResetFailed clears systemd's failed/start-limit state of the stack's user
// units, so a restart right after a crash loop is not refused with "start
// request repeated too quickly". It does nothing outside systemd.
func (m *Manager) ResetFailed(ctx context.Context) error {
	if m.Detect(ctx) != Systemd {
		return nil
	}
	args := []string{"--user", "reset-failed"}
	for _, s := range Services {
		args = append(args, s+".service")
	}
	_, err := m.R.Run(ctx, "systemctl", args...)
	return err
}

// ServiceState reports how one service runs right now.
type ServiceState struct {
	Name     string    `json:"name"`
	Running  bool      `json:"running"`
	Unit     string    `json:"systemd_unit,omitempty"` // "active", "inactive", ...
	Strategy string    `json:"strategy"`               // systemd | supervisor | process | none
	PIDs     []int     `json:"pids,omitempty"`
	Procs    []Process `json:"-"`
}

// Inspect reports the state of every stack service.
func (m *Manager) Inspect(ctx context.Context) (Kind, []ServiceState, error) {
	kind := m.Detect(ctx)
	procs, err := m.P.List()
	if err != nil {
		return kind, nil, err
	}
	var out []ServiceState
	for _, name := range Services {
		st := ServiceState{Name: name, Strategy: "none"}
		for _, p := range procs {
			if p.Name == name {
				st.Running = true
				st.PIDs = append(st.PIDs, p.PID)
				st.Procs = append(st.Procs, p)
			}
		}
		if kind == Systemd {
			o, _ := m.R.Run(ctx, "systemctl", "--user", "is-active", name+".service")
			st.Unit = strings.TrimSpace(string(o))
		}
		switch {
		case st.Unit == "active" || st.Unit == "activating" || st.Unit == "failed" || (kind == Systemd && !st.Running && st.Unit != "" && st.Unit != "unknown"):
			st.Strategy = "systemd"
		case st.Running && allSupervised(st.Procs):
			st.Strategy = "supervisor"
		case st.Running:
			st.Strategy = "process"
		}
		out = append(out, st)
	}
	return kind, out, nil
}

func allSupervised(ps []Process) bool {
	for _, p := range ps {
		if !p.Managed {
			return false
		}
	}
	return len(ps) > 0
}

// RestartPlan builds the actions that restart the named services (all
// services when names is empty). With clean, WirePlumber's saved state is
// moved to a timestamped backup before it starts again.
func (m *Manager) RestartPlan(ctx context.Context, names []string, clean bool) ([]state.Action, error) {
	_, states, err := m.Inspect(ctx)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	sel := func(n string) bool { return len(want) == 0 || want[n] }

	var stops, starts []state.Action
	var units []string
	for _, st := range states { // stop order
		if !sel(st.Name) {
			continue
		}
		switch st.Strategy {
		case "systemd":
			units = append(units, st.Name+".service")
		case "supervisor":
			for _, p := range st.Procs {
				p := p
				stops = append(stops, state.Action{
					Desc: fmt.Sprintf("signal %s (pid %d) — %s respawns it", p.Name, p.PID, p.Parent),
					Cmd:  fmt.Sprintf("kill -TERM %d", p.PID),
					Run:  func(context.Context) error { return m.P.Signal(p.PID, syscall.SIGTERM) },
				})
			}
		case "process":
			for _, p := range st.Procs {
				p := p
				stops = append(stops, state.Action{
					Desc: fmt.Sprintf("stop %s (pid %d)", p.Name, p.PID),
					Cmd:  fmt.Sprintf("kill -TERM %d", p.PID),
					Run:  func(context.Context) error { return m.stop(p.PID) },
				})
				starts = append([]state.Action{{
					Desc: "start " + p.Name + " standalone",
					Cmd:  strings.Join(p.Argv, " ") + " &",
					Run: func(context.Context) error {
						_, err := m.P.Spawn(p.Argv, filepath.Join(paths.LogDir(), p.Name+".log"))
						m.Sleep(300 * time.Millisecond)
						return err
					},
				}}, starts...)
			}
		case "none":
			starts = append(starts, m.startFresh(st.Name)...)
		}
	}
	var plan []state.Action
	if len(units) > 0 {
		args := append([]string{"--user", "restart"}, units...)
		if clean {
			// Stop, clean, then start so WirePlumber cannot rewrite state in between.
			plan = append(plan, state.Action{
				Desc: "stop systemd user units " + strings.Join(units, ", "),
				Cmd:  "systemctl --user stop " + strings.Join(units, " "),
				Run: func(ctx context.Context) error {
					_, err := m.R.Run(ctx, "systemctl", append([]string{"--user", "stop"}, units...)...)
					return err
				},
			})
		} else {
			plan = append(plan, state.Action{
				Desc: "restart systemd user units " + strings.Join(units, ", "),
				Cmd:  "systemctl " + strings.Join(args, " "),
				Run: func(ctx context.Context) error {
					_, err := m.R.Run(ctx, "systemctl", args...)
					return err
				},
			})
		}
	}
	plan = append(plan, stops...)
	if clean && sel("wireplumber") {
		plan = append(plan, m.cleanAction())
	}
	if clean && len(units) > 0 {
		rev := make([]string, len(units))
		for i, u := range units {
			rev[len(units)-1-i] = u
		}
		plan = append(plan, state.Action{
			Desc: "start systemd user units " + strings.Join(rev, ", "),
			Cmd:  "systemctl --user start " + strings.Join(rev, " "),
			Run: func(ctx context.Context) error {
				_, err := m.R.Run(ctx, "systemctl", append([]string{"--user", "start"}, rev...)...)
				return err
			},
		})
	}
	plan = append(plan, starts...)
	return plan, nil
}

func (m *Manager) startFresh(name string) []state.Action {
	if !m.R.Has(name) {
		return nil
	}
	return []state.Action{{
		Desc: "start " + name + " standalone (was not running)",
		Cmd:  name + " &",
		Run: func(context.Context) error {
			_, err := m.P.Spawn([]string{name}, filepath.Join(paths.LogDir(), name+".log"))
			m.Sleep(300 * time.Millisecond)
			return err
		},
	}}
}

func (m *Manager) cleanAction() state.Action {
	src := paths.WirePlumberStateDir()
	dst := filepath.Join(paths.StateDir(), "backups", "wireplumber-"+time.Now().UTC().Format("20060102T150405Z"))
	return state.Action{
		Desc: "move WirePlumber saved state to " + dst,
		Cmd:  fmt.Sprintf("mv %s %s", src, dst),
		Run: func(context.Context) error {
			if !m.P.FileExists(src) {
				return nil
			}
			return paths.Move(src, dst)
		},
	}
}

// stop sends SIGTERM, waits up to 3 s, then SIGKILL.
func (m *Manager) stop(pid int) error {
	if err := m.P.Signal(pid, syscall.SIGTERM); err != nil {
		return err
	}
	for i := 0; i < 30; i++ {
		if !m.P.Alive(pid) {
			return nil
		}
		m.Sleep(100 * time.Millisecond)
	}
	return m.P.Signal(pid, syscall.SIGKILL)
}

// RealProc reads the Linux /proc filesystem.
type RealProc struct{ Root string }

// List returns stack processes owned by the current user.
func (r RealProc) List() ([]Process, error) {
	des, err := os.ReadDir(r.Root)
	if err != nil {
		return nil, err
	}
	uid := os.Getuid()
	stack := map[string]bool{}
	for _, s := range Services {
		stack[s] = true
	}
	var out []Process
	for _, de := range des {
		pid, err := strconv.Atoi(de.Name())
		if err != nil {
			continue
		}
		comm := r.comm(pid)
		if !stack[comm] {
			continue
		}
		if fi, err := os.Stat(filepath.Join(r.Root, de.Name())); err == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != uid {
				continue
			}
		}
		argv := r.cmdline(pid)
		if len(argv) == 0 {
			argv = []string{comm}
		}
		parent := r.comm(r.ppid(pid))
		out = append(out, Process{PID: pid, Name: comm, Argv: argv, Parent: parent, Managed: supervisors[parent]})
	}
	return out, nil
}

func (r RealProc) comm(pid int) string {
	b, err := os.ReadFile(filepath.Join(r.Root, strconv.Itoa(pid), "comm"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func (r RealProc) cmdline(pid int) []string {
	b, err := os.ReadFile(filepath.Join(r.Root, strconv.Itoa(pid), "cmdline"))
	if err != nil || len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
}

func (r RealProc) ppid(pid int) int {
	b, err := os.ReadFile(filepath.Join(r.Root, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0
	}
	s := string(b)
	// The comm field is parenthesised and may contain spaces.
	if i := strings.LastIndexByte(s, ')'); i >= 0 && i+2 < len(s) {
		f := strings.Fields(s[i+2:])
		if len(f) >= 2 {
			p, _ := strconv.Atoi(f[1])
			return p
		}
	}
	return 0
}

// Signal implements ProcOps.
func (RealProc) Signal(pid int, sig syscall.Signal) error { return syscall.Kill(pid, sig) }

// Alive implements ProcOps.
func (RealProc) Alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// FileExists implements ProcOps.
func (RealProc) FileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// PID1 implements ProcOps.
func (r RealProc) PID1() string { return r.comm(1) }

// Spawn implements ProcOps: starts argv in a new session, detached, with
// output appended to logPath.
func (RealProc) Spawn(argv []string, logPath string) (int, error) {
	if len(argv) == 0 {
		return 0, fmt.Errorf("empty command")
	}
	if err := paths.MkdirAll(filepath.Dir(logPath)); err != nil {
		return 0, err
	}
	if err := paths.Guard(logPath); err != nil {
		return 0, err
	}
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return 0, err
	}
	defer logf.Close()
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		return 0, err
	}
	defer devnull.Close()
	path := argv[0]
	if !filepath.IsAbs(path) {
		if lp, err := lookPath(path); err == nil {
			path = lp
		}
	}
	pid, err := syscall.ForkExec(path, argv, &syscall.ProcAttr{
		Env:   os.Environ(),
		Files: []uintptr{devnull.Fd(), logf.Fd(), logf.Fd()},
		Sys:   &syscall.SysProcAttr{Setsid: true},
	})
	return pid, err
}
