package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/pipefire/internal/doctor"
	"github.com/Szmelc-INC/pipefire/internal/initsys"
	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/state"
	"github.com/Szmelc-INC/pipefire/internal/ui"
)

// ---------------------------------------------------------------- doctor

type doctorJSON struct {
	Before doctor.Report  `json:"report"`
	Fix    *state.Result  `json:"fix,omitempty"`
	After  *doctor.Report `json:"after,omitempty"`
}

func (a *App) doctorCmd() *cobra.Command {
	var fix, dry, list, noTop bool
	c := &cobra.Command{
		Use:     "wizard",
		Aliases: []string{"doctor"},
		Short:   "Audit the stack and optionally repair it (--fix)",
		Long: "Audits sockets, daemons, bridges, competing servers, defaults, clock overrides, broken\n" +
			"nodes and links, Bluetooth profiles and xruns. --fix applies the safe automatic repairs\n" +
			"after taking a snapshot; anything that fails mid-way is rolled back.",
		Example: `pipefire wizard
pipefire wizard --fix --dry-run
pipefire wizard --fix
pipefire wizard --list`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if list {
				if a.JSON {
					return a.emitJSON(doctor.IDs())
				}
				for _, id := range doctor.IDs() {
					a.printf("%s\n", id)
				}
				return nil
			}
			rep := a.runDoctor(cmd, !noTop)
			out := doctorJSON{Before: rep}
			if !a.JSON {
				RenderReport(a.Out, rep)
			}
			if fix {
				res, after, err := a.doctorFix(cmd, rep, dry)
				out.Fix, out.After = res, after
				if !a.JSON && res != nil {
					fmt.Fprintln(a.Out)
					a.reportResult(res)
					if after != nil {
						fmt.Fprintln(a.Out)
						ui.Section(a.Out, "After repair")
						RenderReport(a.Out, *after)
					}
				}
				if after != nil {
					rep = *after
				}
				if err != nil && !a.JSON {
					return err
				}
			}
			if a.JSON {
				if err := a.emitJSON(out); err != nil {
					return err
				}
			}
			if rep.Worst() == ui.Fail {
				return exitError{1}
			}
			return nil
		},
	}
	c.Flags().BoolVarP(&fix, "fix", "f", false, "apply automatic repairs (snapshot first)")
	c.Flags().BoolVarP(&dry, "dry-run", "n", false, "with --fix: show the repair plan only")
	c.Flags().BoolVar(&list, "list", false, "list check ids (for doctor.skip in config)")
	c.Flags().BoolVar(&noTop, "no-top", false, "skip the 2 s pw-top sample (no xrun check)")
	return c
}

func (a *App) runDoctor(cmd *cobra.Command, withTop bool) doctor.Report {
	g, err := a.graph(cmd)
	var top []pw.TopRow
	if err == nil && withTop && a.Runner.Has(pw.ToolTop) {
		ctx, cancel := a.ctx(cmd.Context())
		top, _ = a.B.Top(ctx)
		cancel()
	}
	return doctor.Run(a.doctorEnv(g, err, top))
}

func (a *App) doctorFix(cmd *cobra.Command, rep doctor.Report, dry bool) (*state.Result, *doctor.Report, error) {
	fixes := rep.Fixes()
	if len(fixes) == 0 {
		return &state.Result{DryRun: dry}, nil, nil
	}
	g, err := a.graph(cmd)
	var res *state.Result
	if err != nil {
		// Daemon is down: nothing to snapshot, run the repairs directly.
		res = &state.Result{DryRun: dry, Planned: fixes}
		if !dry {
			ctx, cancel := context.WithTimeout(cmd.Context(), a.Timeout*time.Duration(len(fixes)+3))
			defer cancel()
			for _, f := range fixes {
				if e := f.Run(ctx); e != nil {
					res.Failed, res.Error = f.Desc, pw.Translate(e).Summary
					return res, nil, e
				}
				res.Applied = append(res.Applied, f.Desc)
			}
		}
	} else {
		ctx, cancel := context.WithTimeout(cmd.Context(), a.Timeout*time.Duration(len(fixes)+3))
		defer cancel()
		res, err = a.mutator(dry).Apply(ctx, "wizard --fix", g, fixes)
		if err != nil {
			return res, nil, err
		}
	}
	if dry {
		return res, nil, nil
	}
	a.waitDaemon(cmd, 10*time.Second)
	after := a.runDoctor(cmd, false)
	return res, &after, nil
}

// RenderReport writes a doctor report.
func RenderReport(w io.Writer, rep doctor.Report) {
	ui.Section(w, "PipeFire wizard")
	tw := 0
	for _, c := range rep.Checks {
		if l := len(c.Title); l > tw {
			tw = l
		}
	}
	for _, c := range rep.Checks {
		line := fmt.Sprintf("  %s %s  %s", ui.Glyph(c.Level), ui.S.Bold.Render(fmt.Sprintf("%-*s", tw, c.Title)), c.Detail)
		if c.Fixable() {
			line += " " + ui.S.Badge.Render("auto-fix")
		}
		fmt.Fprintf(w, "%s\n", line)
		pad := strings.Repeat(" ", tw+6)
		if c.Hint != "" && c.Level != ui.OK {
			fmt.Fprintf(w, "%s%s\n", pad, ui.S.Muted.Render(c.Hint))
		}
		if c.FixCmd != "" && c.Level != ui.OK {
			fmt.Fprintf(w, "%s%s %s\n", pad, ui.S.Silver.Render("fix:"), ui.S.Accent.Render(c.FixCmd))
		}
	}
	fmt.Fprintf(w, "\n  %s %d ok  %s %d warn  %s %d fail  %s %d info\n",
		ui.Glyph(ui.OK), rep.Counts[ui.OK], ui.Glyph(ui.Warn), rep.Counts[ui.Warn],
		ui.Glyph(ui.Fail), rep.Counts[ui.Fail], ui.Glyph(ui.Info), rep.Counts[ui.Info])
	if n := len(rep.Fixes()); n > 0 {
		fmt.Fprintf(w, "  %s\n", ui.S.Muted.Render(fmt.Sprintf("%s can be repaired automatically: pipefire wizard --fix", plural(n, "issue"))))
	}
}

// waitDaemon polls until the graph is readable and a session manager is
// connected, or until timeout.
func (a *App) waitDaemon(cmd *cobra.Command, timeout time.Duration) (*pw.Graph, error) {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
		g, err := a.B.Dump(ctx)
		cancel()
		if err == nil && g.ClientByApp("WirePlumber") != nil {
			return g, nil
		}
		lastErr = err
		if err == nil {
			lastErr = errors.New("session manager not connected yet")
		}
		time.Sleep(250 * time.Millisecond)
	}
	return nil, lastErr
}

// ---------------------------------------------------------------- snapshot

func (a *App) snapshotCmd() *cobra.Command {
	c := &cobra.Command{
		Use:     "snapshot",
		Aliases: []string{"snap"},
		Short:   "List, create and restore graph snapshots",
		Long: "Snapshots record links (by node and port name), configured defaults, forced clock,\n" +
			"device profiles and device volumes. Every PipeFire mutation takes one first.",
	}
	list := &cobra.Command{
		Use: "list", Aliases: []string{"ls"}, Short: "Stored snapshots, newest first", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			l, err := a.store().List()
			if err != nil {
				return err
			}
			if a.JSON {
				if l == nil {
					l = []state.Entry{}
				}
				return a.emitJSON(l)
			}
			if len(l) == 0 {
				a.printf("%s no snapshots yet in %s\n", ui.Glyph(ui.Info), a.store().Dir)
				return nil
			}
			t := ui.Table{Headers: []string{"ID", "TIME", "REASON", "LINKS"}, Indent: 2}
			for _, e := range l {
				t.Rows = append(t.Rows, []string{e.ID, e.Time.Local().Format("2006-01-02 15:04:05"), e.Reason, strconv.Itoa(e.Links)})
			}
			ui.Section(a.Out, fmt.Sprintf("Snapshots (%d)", len(l)))
			fmt.Fprint(a.Out, t.Render())
			return nil
		},
	}
	show := &cobra.Command{
		Use: "show [id|latest]", Short: "Show a snapshot's contents", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := "latest"
			if len(args) == 1 {
				id = args[0]
			}
			s, err := a.store().Load(id)
			if err != nil {
				return err
			}
			if a.JSON {
				return a.emitJSON(s)
			}
			ui.Section(a.Out, "Snapshot "+s.ID)
			ui.KV(a.Out, [][2]string{
				{"Time", s.Time.Local().Format(time.RFC1123)},
				{"Reason", s.Reason},
				{"Links", strconv.Itoa(len(s.Links))},
				{"Profiles", strconv.Itoa(len(s.Profiles))},
				{"Levels", strconv.Itoa(len(s.Levels))},
			})
			for _, l := range s.Links {
				a.printf("    %s\n", l.String())
			}
			for k, v := range s.Settings {
				a.printf("    %s = %s\n", k, v)
			}
			for k, v := range s.Defaults {
				a.printf("    %s = %s\n", k, v)
			}
			return nil
		},
	}
	create := &cobra.Command{
		Use: "create [reason]", Aliases: []string{"save"}, Short: "Take a snapshot now", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			g, err := a.graph(cmd)
			if err != nil {
				return err
			}
			reason := "manual"
			if len(args) == 1 {
				reason = args[0]
			}
			s := state.Capture(g, reason, a.Now())
			p, err := a.store().Save(s)
			if err != nil {
				return err
			}
			if a.JSON {
				return a.emitJSON(map[string]string{"id": s.ID, "path": p})
			}
			a.printf("%s snapshot %s (%s)\n", ui.Glyph(ui.OK), s.ID, plural(len(s.Links), "link"))
			return nil
		},
	}
	var dry bool
	restore := &cobra.Command{
		Use:   "restore [id|latest]",
		Short: "Bring the graph back to a snapshot (snapshots the current state first)",
		Example: `pipefire snapshot restore --dry-run
pipefire snapshot restore 20261210T101500`,
		Args: cobra.MaximumNArgs(1),
		ValidArgsFunction: func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
			l, _ := a.store().List()
			out := []string{"latest"}
			for _, e := range l {
				out = append(out, e.ID+"\t"+e.Reason)
			}
			return out, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			id := "latest"
			if len(args) == 1 {
				id = args[0]
			}
			s, err := a.store().Load(id)
			if err != nil {
				return err
			}
			g, err := a.graph(cmd)
			if err != nil {
				return err
			}
			actions, notes := state.RestorePlan(s, g, a.B)
			if !a.JSON {
				for _, n := range notes {
					a.printf("%s %s\n", ui.Glyph(ui.Info), ui.S.Muted.Render(n))
				}
			}
			return a.apply(cmd, "before restore of "+s.ID, g, dry, actions)
		},
	}
	restore.Flags().BoolVarP(&dry, "dry-run", "n", false, "print the plan without changing anything")
	var keep int
	prune := &cobra.Command{
		Use: "prune", Short: "Delete old snapshots", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			k := keep
			if k <= 0 {
				k = a.Cfg.Snapshots.Keep
			}
			n, err := a.store().Prune(k)
			if err != nil {
				return err
			}
			if a.JSON {
				return a.emitJSON(map[string]int{"removed": n, "kept": k})
			}
			a.printf("%s removed %s, keeping the newest %d\n", ui.Glyph(ui.OK), plural(n, "snapshot"), k)
			return nil
		},
	}
	prune.Flags().IntVar(&keep, "keep", 0, "how many to keep (default from config)")
	c.AddCommand(list, show, create, restore, prune)
	return c
}

// ---------------------------------------------------------------- services

func (a *App) servicesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "services",
		Short: "Detected init system and how each daemon is supervised",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := a.ctx(cmd.Context())
			defer cancel()
			kind, svcs, err := a.Init.Inspect(ctx)
			if err != nil {
				return err
			}
			if a.JSON {
				return a.emitJSON(map[string]any{"init": kind, "services": svcs})
			}
			ui.Section(a.Out, "Services · init: "+string(kind))
			t := ui.Table{Headers: []string{"SERVICE", "RUNNING", "STRATEGY", "UNIT", "PIDS"}, Indent: 2}
			for _, s := range svcs {
				run := ui.Glyph(ui.OK) + " yes"
				if !s.Running {
					run = ui.Glyph(ui.Fail) + " no"
				}
				var pids []string
				for _, p := range s.PIDs {
					pids = append(pids, strconv.Itoa(p))
				}
				t.Rows = append(t.Rows, []string{s.Name, run, s.Strategy, orDash(s.Unit), orDash(strings.Join(pids, ","))})
			}
			fmt.Fprint(a.Out, t.Render())
			return nil
		},
	}
}

func (a *App) reloadCmd() *cobra.Command {
	var dry, noRestore bool
	c := &cobra.Command{
		Use:   "reload",
		Short: "Reload session policy: restart WirePlumber only, then restore routing",
		Long: "Restarts only the session manager. The PipeWire daemon and its streams keep running;\n" +
			"WirePlumber re-reads its configuration and scripts and re-applies linking. PipeFire then\n" +
			"re-creates the links recorded in the pre-reload snapshot.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.restartFlow(cmd, []string{"wireplumber"}, false, dry, noRestore)
		},
	}
	c.Flags().BoolVarP(&dry, "dry-run", "n", false, "print the plan without changing anything")
	c.Flags().BoolVar(&noRestore, "no-restore", false, "do not re-create links afterwards")
	return c
}

func (a *App) restartCmd() *cobra.Command {
	var dry, clean, noRestore bool
	c := &cobra.Command{
		Use:   "restart [service...]",
		Short: "Restart the stack (systemd or standalone) and restore routing",
		Long: "Restarts pipewire, pipewire-pulse and wireplumber (or the named ones) with whatever\n" +
			"supervises them: systemd user units, runit/s6/OpenRC supervisors, or plain processes that\n" +
			"PipeFire respawns. A snapshot is taken first and links are re-created afterwards.\n" +
			"--clean also moves WirePlumber's saved state aside (backed up, not deleted).",
		Example: `pipefire restart
pipefire restart pipewire-pulse
pipefire restart --clean --dry-run`,
		ValidArgs: initsys.Services,
		RunE: func(cmd *cobra.Command, args []string) error {
			for _, s := range args {
				ok := false
				for _, v := range initsys.Services {
					ok = ok || s == v
				}
				if !ok {
					return fmt.Errorf("unknown service %q (want %s)", s, strings.Join(initsys.Services, ", "))
				}
			}
			return a.restartFlow(cmd, args, clean, dry, noRestore)
		},
	}
	c.Flags().BoolVarP(&dry, "dry-run", "n", false, "print the plan without changing anything")
	c.Flags().BoolVar(&clean, "clean", false, "back up and reset WirePlumber saved state")
	c.Flags().BoolVar(&noRestore, "no-restore", false, "do not re-create links afterwards")
	return c
}

type restartJSON struct {
	Snapshot string        `json:"snapshot_id,omitempty"`
	Restart  *state.Result `json:"restart"`
	Ready    bool          `json:"ready"`
	Restore  *state.Result `json:"restore,omitempty"`
	Error    string        `json:"error,omitempty"`
}

func (a *App) restartFlow(cmd *cobra.Command, names []string, clean, dry, noRestore bool) error {
	out, err := a.doRestart(cmd, names, clean, dry, noRestore)
	if a.JSON && out != nil {
		if err != nil && out.Error == "" {
			out.Error = err.Error()
		}
		if e := a.emitJSON(out); e != nil {
			return e
		}
		if err != nil {
			return exitError{1}
		}
		return nil
	}
	return err
}

// doRestart runs a restart and prints human progress; in JSON mode it prints
// nothing and the caller emits the returned result.
func (a *App) doRestart(cmd *cobra.Command, names []string, clean, dry, noRestore bool) (*restartJSON, error) {
	ctx, cancel := a.ctx(cmd.Context())
	plan, err := a.Init.RestartPlan(ctx, names, clean)
	cancel()
	if err != nil {
		return nil, err
	}
	out := restartJSON{Restart: &state.Result{DryRun: dry, Planned: plan}}
	g, gerr := a.graph(cmd)
	var snap *state.Snapshot
	if gerr == nil {
		snap = state.Capture(g, "before restart", a.Now())
	} else if s, err := a.store().Load("latest"); err == nil {
		snap = s // daemon is down: fall back to the newest stored snapshot
	}
	if dry {
		if a.JSON {
			return &out, nil
		}
		a.reportResult(out.Restart)
		if snap != nil && !noRestore {
			a.printf("  %s\n", ui.S.Muted.Render("then: wait for the daemon and re-create links from snapshot"))
		}
		return &out, nil
	}
	if gerr == nil {
		if _, err := a.store().Save(snap); err != nil {
			return &out, fmt.Errorf("snapshot before restart failed, nothing changed: %w", err)
		}
		out.Snapshot = snap.ID
	}
	rctx, rcancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer rcancel()
	for _, s := range plan {
		if err := s.Run(rctx); err != nil {
			out.Restart.Failed, out.Restart.Error = s.Desc, pw.Translate(err).Summary
			out.Error = out.Restart.Error
			if !a.JSON {
				a.reportResult(out.Restart)
			}
			return &out, err
		}
		out.Restart.Applied = append(out.Restart.Applied, s.Desc)
	}
	out.Restart.SnapshotID = out.Snapshot
	if !a.JSON {
		a.reportResult(out.Restart)
	}
	ready := a.ReadyTimeout
	if ready <= 0 {
		ready = 15 * time.Second
	}
	ng, err := a.waitDaemon(cmd, ready)
	out.Ready = err == nil
	if err != nil {
		out.Error = "stack did not come back: " + pw.Translate(err).Summary
		return &out, &pw.Diagnosis{Summary: "the stack did not come back after restart", Hint: pw.Translate(err).Summary, Fix: "pipefire wizard"}
	}
	if !a.JSON {
		a.printf("%s PipeWire %s is back\n", ui.Glyph(ui.OK), ng.Core.Version)
	}
	if snap != nil && !noRestore {
		time.Sleep(time.Second) // let the session manager finish its own linking
		if g2, err := a.graph(cmd); err == nil {
			ng = g2
		}
		// Streams a routing rule wins for are WirePlumber's to link; restoring
		// their old links would undo the rule.
		actions, _ := state.RestorePlan(exceptStreams(snap, ruleRoutedStreams(ng)), ng, a.B)
		// Only links: profiles/levels/defaults are WirePlumber's to restore.
		var linkActs []state.Action
		for _, x := range actions {
			if strings.HasPrefix(x.Cmd, "pw-link") || strings.HasPrefix(x.Cmd, "pw-metadata -n settings") {
				linkActs = append(linkActs, x)
			}
		}
		res := &state.Result{Planned: linkActs}
		lctx, lcancel := context.WithTimeout(cmd.Context(), a.Timeout*time.Duration(len(linkActs)+2))
		defer lcancel()
		for _, x := range linkActs {
			if err := x.Run(lctx); err != nil {
				res.Rollback = append(res.Rollback, x.Desc+": "+pw.Translate(err).Summary)
				continue
			}
			res.Applied = append(res.Applied, x.Desc)
		}
		out.Restore = res
		if !a.JSON {
			if len(linkActs) == 0 {
				a.printf("%s routing already matches the snapshot\n", ui.Glyph(ui.OK))
			}
			for _, d := range res.Applied {
				a.printf("%s %s\n", ui.Glyph(ui.OK), d)
			}
			for _, e := range res.Rollback {
				a.printf("%s %s\n", ui.Glyph(ui.Warn), e)
			}
		}
	}
	return &out, nil
}
