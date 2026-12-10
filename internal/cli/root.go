// Package cli implements the pipefire command-line interface.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/pipefire/internal/config"
	"github.com/Szmelc-INC/pipefire/internal/initsys"
	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/pw/native"
	"github.com/Szmelc-INC/pipefire/internal/state"
	"github.com/Szmelc-INC/pipefire/internal/ui"
)

// Version is set at build time with -ldflags "-X .../cli.Version=x.y.z".
var Version = "0.1.0-dev"

// App holds dependencies shared by every command. Tests replace Runner,
// Init and the writers.
type App struct {
	Out    io.Writer
	Err    io.Writer
	Runner pw.Runner
	Init   *initsys.Manager
	Now    func() time.Time
	// Procs lists the user's process names (doctor conflict check).
	Procs func() []string

	// RunTUI starts the interactive UI; nil means not available.
	RunTUI func(a *App) error
	// RenderTUI renders one headless TUI frame (tui --render).
	RenderTUI func(a *App, w, h int, view string) (string, error)

	Cfg     config.Config
	CfgPath string
	JSON    bool
	NoColor bool
	Color   string
	Timeout time.Duration
	// ReadyTimeout bounds the wait for the stack after a restart (default 15s).
	ReadyTimeout time.Duration
	cfgFlag      string
	// inheritStyle makes Execute leave the global colour state alone; set
	// for in-process runs from the TUI, which owns that state.
	inheritStyle bool

	// Driver overrides the graph driver; the TUI hands its own to in-process
	// runs so they share one connection. When nil, --backend / [backend]
	// mode decide, and an injected Runner (tests, embedders) always gets the
	// stock-tools driver so nothing reaches a live PipeWire socket.
	Driver      pw.Driver
	backendFlag string

	B *pw.Backend
}

// exitError carries a process exit code without printing anything extra.
type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

// Groups for the help screen.
const (
	gInspect = "inspect"
	gRoute   = "route"
	gRepair  = "repair"
	gSetup   = "setup"
)

// NewRoot builds the command tree.
func NewRoot(a *App) *cobra.Command {
	if a.Out == nil {
		a.Out = os.Stdout
	}
	if a.Err == nil {
		a.Err = os.Stderr
	}
	if a.Now == nil {
		a.Now = time.Now
	}
	root := &cobra.Command{
		Use:   "pipefire",
		Short: "Control plane, router and self-healing doctor for PipeWire + WirePlumber",
		Long: "PipeFire unifies the PipeWire stack behind one tool: inspect the graph, route anything\n" +
			"to anything, mix, switch profiles, snapshot and roll back, and repair broken states in flight.\n" +
			"Run without arguments on a terminal to open the TUI.",
		Version:       Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			return a.setup(cmd)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.RunTUI != nil && isTerminal(a.Out) && !a.JSON {
				return a.RunTUI(a)
			}
			return cmd.Help()
		},
	}
	root.SetOut(a.Out)
	root.SetErr(a.Err)
	pf := root.PersistentFlags()
	pf.BoolVar(&a.JSON, "json", false, "machine-readable JSON output")
	pf.BoolVar(&a.NoColor, "no-color", false, "disable colours (also honours NO_COLOR)")
	pf.StringVar(&a.Color, "color", "", "colour mode: auto, always or never (overrides config)")
	pf.StringVar(&a.cfgFlag, "config", "", "config file (default $XDG_CONFIG_HOME/pipefire/config.toml)")
	pf.DurationVar(&a.Timeout, "timeout", 0, "timeout for each PipeWire call (default from config, 8s)")
	pf.StringVar(&a.backendFlag, "backend", "", "auto, native (PipeWire protocol) or tools (pw-* programs); overrides config")
	_ = root.RegisterFlagCompletionFunc("backend", cobra.FixedCompletions(
		[]cobra.Completion{"auto", "native", "tools"}, cobra.ShellCompDirectiveNoFileComp))

	root.AddGroup(
		&cobra.Group{ID: gInspect, Title: "Inspect"},
		&cobra.Group{ID: gRoute, Title: "Route & mix"},
		&cobra.Group{ID: gRepair, Title: "Repair & lifecycle"},
		&cobra.Group{ID: gSetup, Title: "Setup"},
	)
	add := func(group string, cmds ...*cobra.Command) {
		for _, c := range cmds {
			c.GroupID = group
			root.AddCommand(c)
		}
	}
	add(gInspect, a.statusCmd(), a.graphCmd(), a.topCmd(), a.deviceCmd())
	add(gRoute, a.linkCmd(), a.unlinkCmd(), a.volumeCmd(), a.muteCmd(), a.defaultCmd(), a.clockCmd(),
		a.createCmd(), a.virtualCmd(), a.ruleCmd())
	add(gRepair, a.doctorCmd(), a.snapshotCmd(), a.servicesCmd(), a.reloadCmd(), a.restartCmd())
	add(gSetup, a.tuiCmd(), a.pluginCmd(), a.configCmd(), a.versionCmd())
	root.SetHelpCommandGroupID(gSetup)
	root.SetCompletionCommandGroupID(gSetup)
	installHelp(root)
	return root
}

func (a *App) setup(cmd *cobra.Command) error {
	cfg, path, err := config.Load(a.cfgFlag)
	a.Cfg, a.CfgPath = cfg, path
	if !a.inheritStyle {
		mode := ui.ColorMode(cfg.UI.Color)
		if a.Color != "" {
			mode = ui.ColorMode(a.Color)
		}
		if a.NoColor {
			mode = ui.ColorNever
		}
		ui.Setup(mode, ui.DefaultPalette().Merge(cfg.UI.Colors), outFile(a.Out))
	}
	if err != nil {
		// `config` subcommands must still run to help fix a broken file.
		if cmd == nil || (cmd.Name() != "config" && (cmd.Parent() == nil || cmd.Parent().Name() != "config")) {
			return err
		}
	}
	if a.Timeout <= 0 {
		a.Timeout = cfg.Exec.Timeout.Duration
	}
	injected := a.Runner != nil
	if a.Runner == nil {
		a.Runner = pw.ExecRunner{}
	}
	a.B = pw.New(a.Runner)
	mode := cfg.Backend.Mode
	if a.backendFlag != "" {
		if !config.ValidBackend(a.backendFlag) {
			return fmt.Errorf("--backend must be auto, native or tools, got %q", a.backendFlag)
		}
		mode = a.backendFlag
	}
	switch {
	case a.Driver != nil:
		a.B.D = a.Driver
	case !injected && mode != config.BackendTools:
		d := &native.Driver{Timeout: a.Timeout}
		if mode == config.BackendAuto {
			d.Fallback = a.B.D
		}
		a.B.D, a.Driver = d, d
	}
	if a.Init == nil {
		a.Init = initsys.New(a.Runner)
	}
	return nil
}

// Prepare loads configuration and builds the backend outside of cobra (used
// by tests and embedders).
func (a *App) Prepare() error {
	if a.Out == nil {
		a.Out = os.Stdout
	}
	if a.Err == nil {
		a.Err = os.Stderr
	}
	if a.Now == nil {
		a.Now = time.Now
	}
	return a.setup(nil)
}

// ctx returns a context bounded by the tool timeout.
func (a *App) ctx(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, a.Timeout)
}

// graph reads the live graph with the configured timeout.
func (a *App) graph(cmd *cobra.Command) (*pw.Graph, error) {
	ctx, cancel := a.ctx(cmd.Context())
	defer cancel()
	return a.B.Dump(ctx)
}

func (a *App) store() state.Store { return state.DefaultStore(a.Cfg.Snapshots.Keep) }

func (a *App) mutator(dry bool) state.Mutator {
	return state.Mutator{B: a.B, Store: a.store(), DryRun: dry, Now: a.Now}
}

// emitJSON writes v as indented JSON.
func (a *App) emitJSON(v any) error {
	enc := json.NewEncoder(a.Out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func (a *App) printf(format string, args ...any) { fmt.Fprintf(a.Out, format, args...) }

// Execute runs the CLI and returns the process exit code.
func Execute(a *App, args []string) int {
	if !a.inheritStyle {
		earlyColor(args)
	}
	root := NewRoot(a)
	root.SetArgs(args)
	err := root.Execute()
	if err == nil {
		return 0
	}
	var ee exitError
	if errors.As(err, &ee) {
		return ee.code
	}
	printError(a, err)
	return 1
}

// earlyColor applies --no-color before cobra renders help, which bypasses
// PersistentPreRun.
func earlyColor(args []string) {
	mode := ui.ColorAuto
	for _, s := range args {
		switch {
		case s == "--no-color":
			mode = ui.ColorNever
		case strings.HasPrefix(s, "--color="):
			mode = ui.ColorMode(strings.TrimPrefix(s, "--color="))
		}
	}
	ui.Setup(mode, ui.DefaultPalette(), os.Stdout)
}

func printError(a *App, err error) {
	d := pw.Translate(err)
	if a.JSON {
		_ = json.NewEncoder(a.Err).Encode(map[string]any{"error": d})
		return
	}
	fmt.Fprintf(a.Err, "%s %s\n", ui.Glyph(ui.Fail), ui.S.Bold.Render(d.Summary))
	if d.Raw != "" && d.Raw != d.Summary {
		fmt.Fprintf(a.Err, "  %s\n", ui.S.Muted.Render(d.Raw))
	}
	if d.Hint != "" {
		fmt.Fprintf(a.Err, "  %s\n", d.Hint)
	}
	if d.Fix != "" {
		fmt.Fprintf(a.Err, "  %s %s\n", ui.S.Silver.Render("fix:"), ui.S.Accent.Render(d.Fix))
	}
}

func outFile(w io.Writer) *os.File {
	if f, ok := w.(*os.File); ok {
		return f
	}
	return nil
}

func isTerminal(w io.Writer) bool {
	f := outFile(w)
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
