package cli

import (
	"bytes"
	"sync"

	"github.com/Szmelc-INC/pipefire/internal/doctor"
	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/state"
	"github.com/Szmelc-INC/pipefire/internal/ui"
)

// This file is the small surface the TUI uses. Everything goes through the
// same backend, snapshot store, mutator and doctor as the CLI.

// Store returns the snapshot store.
func (a *App) Store() state.Store { return a.store() }

// Mutator returns a snapshot-first mutator.
func (a *App) Mutator(dry bool) state.Mutator { return a.mutator(dry) }

// Doctor runs every check without the slow pw-top sample.
func (a *App) Doctor(g *pw.Graph, dumpErr error) doctor.Report {
	return doctor.Run(a.doctorEnv(g, dumpErr, nil))
}

// Palette returns the configured palette.
func (a *App) Palette() ui.Palette { return ui.DefaultPalette().Merge(a.Cfg.UI.Colors) }

// ColorMode returns the effective colour mode of this invocation.
func (a *App) ColorMode() ui.ColorMode {
	switch {
	case a.NoColor:
		return ui.ColorNever
	case a.Color != "":
		return ui.ColorMode(a.Color)
	}
	return ui.ColorMode(a.Cfg.UI.Color)
}

// execMu serialises in-process runs: cobra and the command tree share
// package state, and palette commands can overlap.
var execMu sync.Mutex

// Exec runs a pipefire command line in-process and captures its output. The
// TUI's command palette uses it, so every CLI command is available there.
// It inherits the caller's colour state and never changes it, so it is safe
// to call from a goroutine while the TUI renders.
func (a *App) Exec(args []string) (string, int) {
	execMu.Lock()
	defer execMu.Unlock()
	var buf bytes.Buffer
	sub := &App{
		Out: &buf, Err: &buf, Runner: a.Runner, Init: a.Init, Now: a.Now, Procs: a.Procs,
		cfgFlag: a.cfgFlag, inheritStyle: true, Driver: a.Driver, backendFlag: a.backendFlag,
	}
	code := Execute(sub, append([]string{}, args...))
	return buf.String(), code
}
