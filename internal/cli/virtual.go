package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/pipefire/internal/paths"
	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/state"
	"github.com/Szmelc-INC/pipefire/internal/ui"
	"github.com/Szmelc-INC/pipefire/internal/virt"
)

// toolConfig parses PipeWire config files; used to check a drop-in before
// the daemon ever reads it.
const toolConfig = pw.ToolConfig

// virtualJSON is the --json result of virtual create / remove.
type virtualJSON struct {
	Op        string       `json:"op"`
	DryRun    bool         `json:"dry_run"`
	Spec      *virt.Spec   `json:"spec,omitempty"`
	Path      string       `json:"path"`
	Content   string       `json:"content,omitempty"`
	Validated bool         `json:"validated"`
	Planned   []string     `json:"planned"`
	Done      bool         `json:"done"`
	Backup    string       `json:"backup,omitempty"`
	Notes     []string     `json:"notes,omitempty"`
	Restart   *restartJSON `json:"restart,omitempty"`
	Reverted  bool         `json:"reverted,omitempty"`
	Error     string       `json:"error,omitempty"`
}

// scanVirtual reads the managed drop-ins.
func scanVirtual() ([]virt.Entry, error) {
	dir := paths.PipeWireDropInDir()
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, e := range ents {
		n := e.Name()
		if e.Type().IsRegular() && strings.HasPrefix(n, virt.FilePrefix) && strings.HasSuffix(n, ".conf") {
			b, err := os.ReadFile(filepath.Join(dir, n))
			if err != nil {
				return nil, err
			}
			files[n] = b
		}
	}
	return virt.Scan(dir, files), nil
}

// trashPath is where a replaced or removed drop-in is moved (never deleted).
// The name is unique, so a later backup never overwrites an earlier one.
func (a *App) trashPath(file, suffix string) string {
	base := filepath.Join(paths.StateDir(), "removed", a.Now().Format("20060102-150405")+"-"+filepath.Base(file))
	p := base + suffix
	for i := 2; ; i++ {
		if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
			return p
		}
		p = fmt.Sprintf("%s.%d%s", base, i, suffix)
	}
}

func (a *App) virtualCmd() *cobra.Command {
	c := &cobra.Command{
		Use:     "virtual",
		Aliases: []string{"virt"},
		Short:   "Virtual sinks, sources, loopbacks and filters (persistent drop-ins)",
		Long: "PipeFire writes one drop-in per virtual node to\n" +
			"$XDG_CONFIG_HOME/pipewire/pipewire.conf.d/60-pipefire-<name>.conf. Files persist across\n" +
			"reboots and take effect when the PipeWire daemon restarts (--apply, or `pipefire restart`).\n" +
			"Only files PipeFire wrote are listed or removed; removed files are backed up, not deleted.",
	}
	c.AddCommand(a.createCmd(), a.virtualListCmd(), a.virtualShowCmd(), a.virtualRemoveCmd())
	return c
}

type createOpts struct {
	desc, channels, mode, from, to, preset string
	monitor, dry, apply, replace           bool
	delay, freq, q, gain                   float64
}

// createCmd builds `create <kind> <name>`; it is registered both top-level
// (as in DESIGN.md) and under `virtual`.
func (a *App) createCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "create",
		Short: "Create a virtual sink, source, loopback or filter",
		Long: "Writes a persistent PipeWire drop-in. Nothing changes in the running graph until the\n" +
			"daemon restarts: pass --apply to restart now (running streams drop for a moment), or run\n" +
			"`pipefire restart` later. Use --dry-run to see the file without writing it.",
	}
	for _, k := range virt.Kinds {
		c.AddCommand(a.createKindCmd(k))
	}
	return c
}

func (a *App) createKindCmd(k virt.Kind) *cobra.Command {
	var o createOpts
	c := &cobra.Command{Use: string(k) + " <name>", Args: cobra.ExactArgs(1)}
	switch k {
	case virt.Sink:
		c.Short = "Null sink: apps play into it, record or link its monitor"
		c.Example = "pipefire create sink stream-mix --description \"Stream mix\"\npipefire create sink game --apply"
	case virt.Source:
		c.Short = "Virtual microphone: link audio into it, apps record from it"
		c.Example = "pipefire create source virtual-mic --channels mono"
	case virt.Loopback:
		c.Short = "Loopback: forward audio between nodes, optionally exposed as a sink or source"
		c.Long = "Modes:\n" +
			"  sink    (default) a new sink apps can play into; audio goes to --to (or the default output)\n" +
			"  source  a new source apps can record; audio comes from --from (a sink's monitor if it is a sink)\n" +
			"  bridge  a plain stream pair from --from to --to, e.g. hear a mic on the speakers"
		c.Example = "pipefire create loopback music --to alsa_output.usb-dac.analog-stereo\n" +
			"pipefire create loopback desktop-mic --mode source --from @sink\n" +
			"pipefire create loopback monitor-mic --mode bridge --from 57 --to @sink --delay 0.1"
	case virt.Filter:
		c.Short = "Filter-chain with a builtin preset: gain, lowpass, highpass"
		c.Long = "Mode sink (default) creates a filtered sink that plays to --to (or the default output);\n" +
			"mode source filters --from (or the default input) into a new source."
		c.Example = "pipefire create filter quiet --preset gain --gain -12\n" +
			"pipefire create filter mic-hp --mode source --preset highpass --freq 100"
	}
	f := c.Flags()
	f.StringVarP(&o.desc, "description", "d", "", "human-readable name shown in apps (default: the name)")
	f.StringVarP(&o.channels, "channels", "c", "stereo", "stereo, mono, 5.1, 7.1 or positions like FL,FR,FC")
	if k == virt.Loopback || k == virt.Filter {
		modes := "sink or source"
		if k == virt.Loopback {
			modes = "sink, source or bridge"
		}
		f.StringVarP(&o.mode, "mode", "m", "sink", "which side becomes a device: "+modes)
		f.StringVar(&o.from, "from", "", "capture from this node (id, name, description); @sink/@source follow the default")
		f.StringVar(&o.to, "to", "", "play to this node (default or @sink: follow the default output)")
		f.BoolVar(&o.monitor, "monitor", false, "capture a sink's monitor (automatic when --from is a sink)")
		_ = c.RegisterFlagCompletionFunc("mode", cobra.FixedCompletions([]string{"sink", "source", "bridge"}, cobra.ShellCompDirectiveNoFileComp))
	}
	if k == virt.Loopback {
		f.Float64Var(&o.delay, "delay", 0, "delay in seconds (0-10)")
	}
	if k == virt.Filter {
		f.StringVarP(&o.preset, "preset", "p", "", "gain, lowpass or highpass (required)")
		f.Float64Var(&o.gain, "gain", 0, "gain preset: level in dB (-60..+24)")
		f.Float64Var(&o.freq, "freq", 0, "lowpass/highpass cutoff in Hz (default 8000 / 80)")
		f.Float64Var(&o.q, "q", 0, "lowpass/highpass Q (default 0.707)")
		_ = c.MarkFlagRequired("preset")
		_ = c.RegisterFlagCompletionFunc("preset", cobra.FixedCompletions(virt.Presets, cobra.ShellCompDirectiveNoFileComp))
	}
	f.BoolVarP(&o.dry, "dry-run", "n", false, "print the drop-in and the plan without writing anything")
	f.BoolVar(&o.apply, "apply", false, "restart the PipeWire stack now so the node appears (streams drop briefly)")
	f.BoolVar(&o.replace, "replace", false, "overwrite an existing PipeFire drop-in with the same name")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		ch, err := virt.ParseChannels(o.channels)
		if err != nil {
			return err
		}
		s := virt.Spec{Kind: k, Name: args[0], Description: o.desc, Channels: ch,
			Mode: o.mode, Delay: o.delay, Preset: o.preset, Freq: o.freq, Q: o.q, GainDB: o.gain}
		if k == virt.Sink || k == virt.Source {
			s.Mode = ""
		}
		return a.createVirtual(cmd, s, o)
	}
	return c
}

// resolveTarget pins a --from/--to argument to a node.name when the graph is
// readable. A name that is not in the graph right now is kept as given (the
// device may be unplugged); ids and descriptions must resolve. @sink/@source
// resolve to no target at all so the stream keeps following the default.
func resolveTarget(g *pw.Graph, q string, notes *[]string) (name, class string, err error) {
	switch q {
	case "":
		return "", "", nil
	case "@sink", "@DEFAULT_SINK@", "@DEFAULT_AUDIO_SINK@":
		// No target.object: the stream follows the default device.
		return "", "Audio/Sink", nil
	case "@source", "@DEFAULT_SOURCE@", "@DEFAULT_AUDIO_SOURCE@":
		return "", "Audio/Source", nil
	}
	if g == nil {
		if strings.HasPrefix(q, "@") || isNumber(q) {
			return "", "", fmt.Errorf("%q can only be resolved while PipeWire is running; give a node.name", q)
		}
		return q, "", nil
	}
	n, ferr := findNodeAlias(g, q)
	if ferr == nil {
		return n.Name, n.MediaClass, nil
	}
	if strings.HasPrefix(q, "@") || strings.ContainsAny(q, " \t") || isNumber(q) {
		return "", "", ferr
	}
	*notes = append(*notes, fmt.Sprintf("%q is not in the graph now; it is used as-is and linked when it appears", q))
	return q, "", nil
}

func isNumber(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

func (a *App) createVirtual(cmd *cobra.Command, s virt.Spec, o createOpts) error {
	out := &virtualJSON{Op: "create", DryRun: o.dry}
	if err := virt.ValidName(s.Name); err != nil {
		return err
	}
	g, gerr := a.graph(cmd)
	if gerr != nil {
		g = nil
		out.Notes = append(out.Notes, "graph not readable ("+pw.Translate(gerr).Summary+"); name collisions and targets not checked")
	}
	var err error
	var cls string
	if s.From, cls, err = resolveTarget(g, o.from, &out.Notes); err != nil {
		return fmt.Errorf("--from: %w", err)
	}
	s.FromSink = o.monitor || strings.HasPrefix(cls, "Audio/Sink")
	if s.To, _, err = resolveTarget(g, o.to, &out.Notes); err != nil {
		return fmt.Errorf("--to: %w", err)
	}
	if err := s.Validate(); err != nil {
		return err
	}
	out.Spec = &s
	out.Path = filepath.Join(paths.PipeWireDropInDir(), virt.FileName(s.Name))

	// Collisions: an existing drop-in of ours, or a live node with one of our names.
	ents, err := scanVirtual()
	if err != nil {
		return err
	}
	var prev *virt.Spec
	for _, e := range ents {
		if filepath.Base(e.Path) != virt.FileName(s.Name) {
			continue
		}
		if e.Spec == nil {
			return fmt.Errorf("%s exists but is not readable as a PipeFire drop-in (%s); move it away first", e.Path, e.Err)
		}
		if !o.replace {
			return &pw.Diagnosis{Summary: fmt.Sprintf("virtual node %q already exists", s.Name),
				Hint: e.Spec.Summary(), Fix: "pipefire create " + string(s.Kind) + " " + s.Name + " --replace …"}
		}
		prev = e.Spec
	}
	if g != nil {
		own := map[string]bool{}
		if prev != nil {
			for _, n := range prev.NodeNames() {
				own[n] = true
			}
		}
		for _, n := range s.NodeNames() {
			if g.NodeByName(n) != nil && !own[n] {
				return fmt.Errorf("a node named %q already exists in the graph; pick another name", n)
			}
		}
	}

	content, err := virt.Render(s)
	if err != nil {
		return err
	}
	out.Content = string(content)
	if err := a.checkDropIn(cmd.Context(), s.Name, content); err != nil {
		return err
	}
	out.Validated = a.Runner.Has(toolConfig)
	if !out.Validated {
		out.Notes = append(out.Notes, toolConfig+" not installed; the file was not syntax-checked")
	}

	var acts []state.Action
	var backup string
	if prev != nil {
		backup = a.trashPath(out.Path, "")
		acts = append(acts, state.Action{Desc: "back up the current drop-in", Cmd: "mv " + out.Path + " " + backup,
			Run: func(context.Context) error { return paths.Move(out.Path, backup) }})
	}
	acts = append(acts, state.Action{Desc: "write " + s.Summary(), Cmd: "write " + out.Path,
		Run: func(context.Context) error { return paths.WriteFile(out.Path, content, 0o644) }})
	return a.runVirtual(cmd, out, acts, o.apply, func() error {
		// Undo for a daemon that will not start with the new file.
		q := a.trashPath(out.Path, ".broken")
		if err := paths.Move(out.Path, q); err != nil {
			return err
		}
		out.Notes = append(out.Notes, "new drop-in moved to "+q)
		if backup != "" {
			return paths.Move(backup, out.Path)
		}
		return nil
	}, backup)
}

// checkDropIn parses content with pw-config before it goes live.
func (a *App) checkDropIn(ctx context.Context, name string, content []byte) error {
	return a.checkConf(ctx, virt.FileName(name), content)
}

// checkConf parses any SPA-JSON config file (PipeWire drop-in or WirePlumber
// fragment) with pw-config; base names the temporary copy.
func (a *App) checkConf(ctx context.Context, base string, content []byte) error {
	if !a.Runner.Has(toolConfig) {
		return nil
	}
	tmp := filepath.Join(paths.CacheHome(), paths.App, "check-"+base)
	if err := paths.WriteFile(tmp, content, 0o600); err != nil {
		return err
	}
	defer func() { _ = paths.Remove(tmp) }()
	cctx, cancel := a.ctx(ctx)
	defer cancel()
	if _, err := a.Runner.Run(cctx, toolConfig, "-N", "-n", tmp, "list"); err != nil {
		d := pw.Translate(err)
		return &pw.Diagnosis{Summary: "PipeWire rejected the generated drop-in; nothing was written",
			Hint: d.Summary, Fix: "please report this as a bug with --dry-run output"}
	}
	return nil
}

// runVirtual prints the plan (dry run) or runs the file actions, then the
// optional stack restart. revert undoes the file change when the daemon does
// not come back with it.
func (a *App) runVirtual(cmd *cobra.Command, out *virtualJSON, acts []state.Action, apply bool, revert func() error, backup string) error {
	for _, x := range acts {
		out.Planned = append(out.Planned, x.Desc)
	}
	if apply {
		out.Planned = append(out.Planned, "restart the PipeWire stack and restore links")
	}
	finish := func(err error) error {
		if err != nil && out.Error == "" {
			out.Error = err.Error()
		}
		if a.JSON {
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
	if out.DryRun {
		if !a.JSON {
			a.printNotes(out.Notes)
			if out.Content != "" {
				ui.Section(a.Out, out.Path)
				for _, l := range strings.Split(strings.TrimRight(out.Content, "\n"), "\n") {
					a.printf("  %s\n", ui.S.Muted.Render(l))
				}
			}
			a.reportResult(&state.Result{DryRun: true, Planned: acts})
			if apply {
				a.printf("  %s\n", ui.S.Muted.Render("then: restart the PipeWire stack (streams drop briefly) and re-create links"))
			}
		}
		return finish(nil)
	}
	for _, x := range acts {
		if err := x.Run(cmd.Context()); err != nil {
			return finish(fmt.Errorf("%s: %w", x.Desc, err))
		}
		if !a.JSON {
			a.printf("%s %s\n", ui.Glyph(ui.OK), x.Desc)
		}
	}
	out.Done = true
	out.Backup = backup
	if !a.JSON {
		a.printNotes(out.Notes)
		if backup != "" {
			a.printf("  %s\n", ui.S.Muted.Render("previous file backed up to "+backup))
		}
	}
	if !apply {
		if !a.JSON {
			a.printf("  %s %s\n", ui.S.Muted.Render("takes effect after a daemon restart:"), ui.S.Accent.Render("pipefire restart"))
		}
		return finish(nil)
	}
	r, err := a.doRestart(cmd, nil, false, false, false)
	out.Restart = r
	if err == nil {
		return finish(nil)
	}
	if _, gerr := a.graph(cmd); gerr == nil || revert == nil {
		return finish(err) // stack is up; the restart problem is not the file
	}
	// The daemon did not come back with the new file: put the old state back.
	if rerr := revert(); rerr != nil {
		return finish(fmt.Errorf("%w; moving the drop-in aside also failed: %v", err, rerr))
	}
	out.Reverted = true
	if !a.JSON {
		a.printf("%s %s\n", ui.Glyph(ui.Warn), "the stack did not start with the new drop-in; it was moved aside, restarting again")
	}
	if rerr := a.Init.ResetFailed(cmd.Context()); rerr != nil {
		out.Notes = append(out.Notes, "systemctl reset-failed: "+pw.Translate(rerr).Summary)
	}
	r2, err2 := a.doRestart(cmd, nil, false, false, false)
	if r2 != nil {
		out.Restart = r2
	}
	if err2 != nil {
		return finish(fmt.Errorf("stack still down after reverting the drop-in: %w", err2))
	}
	return finish(errors.New("the drop-in was reverted because PipeWire would not start with it"))
}

func (a *App) printNotes(notes []string) {
	for _, n := range notes {
		a.printf("%s %s\n", ui.Glyph(ui.Info), n)
	}
}

func (a *App) virtualListCmd() *cobra.Command {
	return &cobra.Command{
		Use: "list", Aliases: []string{"ls"}, Short: "PipeFire-managed virtual nodes and whether they are live", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ents, err := scanVirtual()
			if err != nil {
				return err
			}
			g, gerr := a.graph(cmd)
			type row struct {
				virt.Entry
				Live *bool `json:"live,omitempty"`
			}
			var rows []row
			for _, e := range ents {
				r := row{Entry: e}
				if e.Spec != nil && gerr == nil {
					live := g.NodeByName(e.Spec.DeviceName()) != nil
					r.Live = &live
				}
				rows = append(rows, r)
			}
			if a.JSON {
				if rows == nil {
					rows = []row{}
				}
				return a.emitJSON(rows)
			}
			if len(rows) == 0 {
				a.printf("%s no virtual nodes yet · try %s\n", ui.Glyph(ui.Info), ui.S.Accent.Render("pipefire create sink <name>"))
				return nil
			}
			t := ui.Table{Headers: []string{"NAME", "KIND", "STATE", "DETAILS"}, Indent: 2}
			for _, r := range rows {
				if r.Spec == nil {
					t.Rows = append(t.Rows, []string{filepath.Base(r.Path), "?", ui.S.Danger.Render("unreadable"), r.Err})
					continue
				}
				st := ui.S.Muted.Render("unknown")
				if r.Live != nil && *r.Live {
					st = ui.S.Accent.Render("live")
				} else if r.Live != nil {
					st = ui.S.Silver.Render("pending restart")
				}
				t.Rows = append(t.Rows, []string{r.Spec.Name, string(r.Spec.Kind), st, r.Spec.Summary()})
			}
			ui.Section(a.Out, fmt.Sprintf("Virtual nodes (%d) · %s", len(rows), paths.PipeWireDropInDir()))
			fmt.Fprint(a.Out, t.Render())
			return nil
		},
	}
}

// findVirtual returns the managed spec and path for name.
func findVirtual(name string) (*virt.Spec, string, error) {
	if err := virt.ValidName(name); err != nil {
		return nil, "", err
	}
	ents, err := scanVirtual()
	if err != nil {
		return nil, "", err
	}
	for _, e := range ents {
		if filepath.Base(e.Path) == virt.FileName(name) {
			if e.Spec == nil {
				return nil, e.Path, fmt.Errorf("%s is not readable as a PipeFire drop-in: %s", e.Path, e.Err)
			}
			return e.Spec, e.Path, nil
		}
	}
	return nil, "", &pw.Diagnosis{Summary: fmt.Sprintf("no PipeFire virtual node named %q", name), Fix: "pipefire virtual list"}
}

func virtualNames(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ents, _ := scanVirtual()
	var out []string
	for _, e := range ents {
		if e.Spec != nil {
			out = append(out, e.Spec.Name+"\t"+e.Spec.Summary())
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

func (a *App) virtualShowCmd() *cobra.Command {
	return &cobra.Command{
		Use: "show <name>", Short: "Show a virtual node's spec and drop-in file", Args: cobra.ExactArgs(1),
		ValidArgsFunction: virtualNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, p, err := findVirtual(args[0])
			if err != nil {
				return err
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if a.JSON {
				return a.emitJSON(map[string]any{"path": p, "spec": s, "content": string(data)})
			}
			ui.Section(a.Out, "Virtual node "+s.Name)
			ui.KV(a.Out, [][2]string{
				{"Kind", string(s.Kind)},
				{"Summary", s.Summary()},
				{"Nodes", strings.Join(s.NodeNames(), ", ")},
				{"File", p},
			})
			a.printf("\n")
			for _, l := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
				a.printf("  %s\n", ui.S.Muted.Render(l))
			}
			return nil
		},
	}
}

func (a *App) virtualRemoveCmd() *cobra.Command {
	var dry, apply bool
	c := &cobra.Command{
		Use: "remove <name>", Aliases: []string{"rm"}, Args: cobra.ExactArgs(1),
		Short:             "Remove a virtual node (the drop-in is backed up, not deleted)",
		Example:           "pipefire virtual remove stream-mix --apply",
		ValidArgsFunction: virtualNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, p, err := findVirtual(args[0])
			if err != nil {
				return err
			}
			backup := a.trashPath(p, "")
			out := &virtualJSON{Op: "remove", DryRun: dry, Spec: s, Path: p, Validated: true}
			acts := []state.Action{{Desc: "remove " + s.Summary() + " (backed up)", Cmd: "mv " + p + " " + backup,
				Run: func(context.Context) error { return paths.Move(p, backup) }}}
			return a.runVirtual(cmd, out, acts, apply, nil, backup)
		},
	}
	c.Flags().BoolVarP(&dry, "dry-run", "n", false, "print the plan without changing anything")
	c.Flags().BoolVar(&apply, "apply", false, "restart the PipeWire stack now so the node disappears (streams drop briefly)")
	return c
}
