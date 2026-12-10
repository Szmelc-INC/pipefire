package cli

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/pipefire/internal/doctor"
	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/state"
	"github.com/Szmelc-INC/pipefire/internal/ui"
)

type contextT = context.Context

// apply runs actions snapshot-first and reports the outcome.
func (a *App) apply(cmd *cobra.Command, reason string, g *pw.Graph, dry bool, actions []state.Action) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), a.Timeout*time.Duration(len(actions)+3))
	defer cancel()
	res, err := a.mutator(dry).Apply(ctx, reason, g, actions)
	if a.JSON {
		if e := a.emitJSON(res); e != nil {
			return e
		}
		if err != nil {
			return exitError{1}
		}
		return nil
	}
	a.reportResult(res)
	return err
}

func (a *App) reportResult(res *state.Result) {
	if len(res.Planned) == 0 {
		a.printf("%s nothing to do\n", ui.Glyph(ui.OK))
		return
	}
	if res.DryRun {
		ui.Section(a.Out, "Plan (dry run, nothing changed)")
		for _, p := range res.Planned {
			a.printf("  %s %s\n    %s\n", ui.S.Accent.Render("•"), p.Desc, ui.S.Muted.Render(p.Cmd))
		}
		return
	}
	for _, d := range res.Applied {
		a.printf("%s %s\n", ui.Glyph(ui.OK), d)
	}
	if res.Failed != "" {
		a.printf("%s %s: %s\n", ui.Glyph(ui.Fail), res.Failed, res.Error)
		switch {
		case len(res.Applied) == 0:
			a.printf("  %s\n", ui.S.Muted.Render("nothing was changed"))
		case res.RolledBack:
			a.printf("  %s\n", ui.S.Accent.Render("partial changes rolled back to snapshot "+res.SnapshotID))
		default:
			a.printf("  %s %s\n", ui.S.Danger.Render("rollback incomplete:"), strings.Join(res.Rollback, "; "))
		}
	}
	if res.SnapshotID != "" {
		a.printf("  %s %s\n", ui.S.Muted.Render("snapshot "+res.SnapshotID+" · undo:"),
			ui.S.Accent.Render("pipefire snapshot restore "+res.SnapshotID))
	}
}

// doctorEnv assembles the doctor environment from live data.
func (a *App) doctorEnv(g *pw.Graph, dumpErr error, top []pw.TopRow) *doctor.Env {
	skip := map[string]bool{}
	for _, s := range a.Cfg.Doctor.Skip {
		skip[s] = true
	}
	return &doctor.Env{
		B: a.B, G: g, DumpErr: dumpErr, Top: top, Skip: skip,
		Procs: a.procs(),
		Rules: a.rulesInfo(),
		Restart: func(names ...string) []state.Action {
			ctx, cancel := context.WithTimeout(context.Background(), a.Timeout)
			defer cancel()
			plan, err := a.Init.RestartPlan(ctx, names, false)
			if err != nil {
				return nil
			}
			return plan
		},
	}
}

func (a *App) procs() []string {
	if a.Procs != nil {
		return a.Procs()
	}
	return doctor.UserProcs()
}

// ---------------------------------------------------------------- completion helpers

func (a *App) completionGraph(cmd *cobra.Command) *pw.Graph {
	if a.B == nil {
		if err := a.setup(cmd); err != nil {
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	g, err := a.B.Dump(ctx)
	if err != nil {
		return nil
	}
	return g
}

func (a *App) completeNodes(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	g := a.completionGraph(cmd)
	if g == nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []string
	for _, n := range g.Nodes {
		if n.Name != "" && n.Kind() != "driver" {
			out = append(out, n.Name+"\t"+n.Label())
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

func (a *App) completeDevices(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	g := a.completionGraph(cmd)
	if g == nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []string
	for _, d := range g.Devices {
		out = append(out, d.Name+"\t"+d.Label())
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

func (a *App) completeDeviceProfile(cmd *cobra.Command, args []string, tc string) ([]string, cobra.ShellCompDirective) {
	if len(args) == 0 {
		return a.completeDevices(cmd, args, tc)
	}
	if len(args) > 1 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	g := a.completionGraph(cmd)
	if g == nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	d, err := g.FindDevice(args[0])
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []string
	for _, p := range d.Profiles {
		out = append(out, p.Name+"\t"+p.Description)
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func plural(n int, s string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, s)
	}
	return fmt.Sprintf("%d %ss", n, s)
}
