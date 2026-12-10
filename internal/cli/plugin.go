package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/pipefire/internal/paths"
	"github.com/Szmelc-INC/pipefire/internal/plugin"
	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/state"
	"github.com/Szmelc-INC/pipefire/internal/ui"
	"github.com/Szmelc-INC/pipefire/internal/wp"
)

// gitTimeout bounds one clone or fetch (far above the PipeWire tool timeout).
const gitTimeout = 3 * time.Minute

func pluginStatePath() string { return filepath.Join(paths.StateDir(), "plugins.json") }
func pluginScriptDir(name string) string {
	return filepath.Join(paths.WirePlumberUserDir(), wp.ScriptDir, "plugins", name)
}
func pluginParkDir(name string) string {
	return filepath.Join(paths.StateDir(), "plugins", "disabled", name)
}
func pluginCacheDir() string { return filepath.Join(paths.CacheHome(), paths.App, "plugins") }

func loadPlugins() (*plugin.State, error) {
	b, err := os.ReadFile(pluginStatePath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return plugin.ParseState(b)
}

// savePluginsAction writes the state file as the last step of a change.
func savePluginsAction(st *plugin.State) state.Action {
	return state.Action{Desc: "record the plugin state", Cmd: "write " + pluginStatePath(),
		Run: func(context.Context) error {
			b, err := st.Marshal()
			if err != nil {
				return err
			}
			return paths.WriteFile(pluginStatePath(), b, 0o644)
		}}
}

// allRules returns every rule WirePlumber loads, in load order: the user's
// rules (61-…) first, then enabled plugins' rules (62-…).
func allRules(ents []wp.Entry) []wp.Rule {
	rules := readableRules(ents)
	if st, err := loadPlugins(); err == nil {
		rules = append(rules, st.EnabledRules()...)
	}
	return rules
}

// pluginsNeedHook reports whether an installed, enabled plugin ships rules
// (the routing hook must stay installed for them).
func pluginsNeedHook() bool {
	st, err := loadPlugins()
	return err == nil && len(st.EnabledRules()) > 0
}

func (a *App) pluginCmd() *cobra.Command {
	c := &cobra.Command{
		Use:     "plugin",
		Aliases: []string{"plugins", "workshop"},
		Short:   "Plugin workshop: WirePlumber scripts, rules and virtual nodes from Git",
		Long: "A plugin is a Git repository (or a local directory) with a pipefire-plugin.toml that ships\n" +
			"WirePlumber Lua scripts, routing rules and virtual nodes. PipeFire renders every file\n" +
			"itself: no raw config, no shared objects. Installs are pinned to a commit and shown for\n" +
			"review first; nothing is written without --yes. Lua scripts run inside WirePlumber with\n" +
			"your privileges: read them before you confirm.",
	}
	c.AddCommand(a.pluginInstallCmd(), a.pluginListCmd(), a.pluginShowCmd(), a.pluginToggleCmd(true),
		a.pluginToggleCmd(false), a.pluginUpdateCmd(), a.pluginRemoveCmd(), a.pluginSearchCmd())
	return c
}

// fetched is one resolved plugin revision.
type fetched struct {
	source, ref, commit string
	m                   plugin.Manifest
	scripts             map[string][]byte
}

// fetch resolves source (URL, path or index name) to a pinned revision.
func (a *App) fetch(cmd *cobra.Command, source, ref string, notes *[]string) (*fetched, error) {
	kind, norm, err := plugin.Classify(source)
	if err != nil {
		return nil, err
	}
	if kind == plugin.KindIndex {
		e, err := a.indexLookup(cmd, norm)
		if err != nil {
			return nil, err
		}
		*notes = append(*notes, fmt.Sprintf("%s found in index %s", e.Name, e.Index))
		if ref == "" {
			ref = e.Ref
		}
		if kind, norm, err = plugin.Classify(e.Source); err != nil || kind == plugin.KindIndex || kind == plugin.KindDir {
			return nil, fmt.Errorf("index entry %s has an unusable source %q", e.Name, e.Source)
		}
	}
	f := &fetched{source: norm, ref: ref}
	var tree plugin.Tree
	if kind == plugin.KindDir {
		if ref != "" {
			return nil, errors.New("--ref needs a Git source")
		}
		tree = plugin.DirTree{Root: norm}
		*notes = append(*notes, "local directory: not pinned to a commit; `plugin update` re-reads it")
	} else {
		if !a.Runner.Has("git") {
			return nil, &pw.Diagnosis{Summary: "git is not installed", Fix: "install git"}
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), gitTimeout)
		defer cancel()
		dir := filepath.Join(pluginCacheDir(), "src", plugin.CacheKey(norm))
		if err := paths.MkdirAll(filepath.Dir(dir)); err != nil {
			return nil, err
		}
		g := plugin.Git{R: a.Runner, Dir: dir}
		if err := g.Sync(ctx, norm); err != nil {
			return nil, &pw.Diagnosis{Summary: "could not fetch " + norm, Hint: err.Error(), Fix: "check the URL and your access"}
		}
		sha, err := g.Resolve(ctx, ref)
		if err != nil {
			return nil, err
		}
		if tree, err = g.Tree(ctx, sha); err != nil {
			return nil, err
		}
	}
	f.commit = tree.Commit()
	if f.m, f.scripts, err = plugin.Load(tree); err != nil {
		return nil, err
	}
	return f, nil
}

// plan renders every file of a revision: path -> content.
func (a *App) plan(cmd *cobra.Command, f *fetched) (map[string][]byte, []string, error) {
	h := plugin.Header{Name: f.m.Name, Version: f.m.Version, Commit: f.commit, Source: f.source}
	files := map[string][]byte{}
	sdir := pluginScriptDir(f.m.Name)
	for _, s := range f.m.Scripts {
		files[filepath.Join(sdir, filepath.FromSlash(s.File))] = f.scripts[s.File]
	}
	frag, ok, err := plugin.RenderFragment(f.m, h, sdir)
	if err != nil {
		return nil, nil, err
	}
	if ok {
		p := filepath.Join(paths.WirePlumberDropInDir(), plugin.FragmentName(f.m.Name))
		if err := a.checkConf(cmd.Context(), plugin.FragmentName(f.m.Name), frag); err != nil {
			return nil, nil, err
		}
		files[p] = frag
	}
	var nodes []string
	for _, v := range f.m.Virtuals {
		b, err := plugin.RenderVirtual(h, v)
		if err != nil {
			return nil, nil, err
		}
		base := plugin.VirtualFile(f.m.Name, v.Name)
		if err := a.checkConf(cmd.Context(), base, b); err != nil {
			return nil, nil, err
		}
		files[filepath.Join(paths.PipeWireDropInDir(), base)] = b
		nodes = append(nodes, v.NodeNames()...)
	}
	return files, nodes, nil
}

// collisions refuses virtual node names that exist already (live graph,
// the user's virtual nodes, other plugins).
func (a *App) collisions(cmd *cobra.Command, name string, nodes []string, st *plugin.State, notes *[]string) error {
	taken := map[string]string{}
	if ents, err := scanVirtual(); err == nil {
		for _, e := range ents {
			if e.Spec != nil {
				for _, n := range e.Spec.NodeNames() {
					taken[n] = "virtual node " + e.Spec.Name
				}
			}
		}
	}
	for pn, p := range st.Plugins {
		if pn == name {
			continue
		}
		for _, n := range p.Nodes {
			taken[n] = "plugin " + pn
		}
	}
	own := map[string]bool{}
	if p := st.Plugins[name]; p != nil {
		for _, n := range p.Nodes {
			own[n] = true
		}
	}
	g, gerr := a.graph(cmd)
	if gerr != nil {
		*notes = append(*notes, "graph not readable; live node names not checked")
	}
	for _, n := range nodes {
		if by, ok := taken[n]; ok {
			return fmt.Errorf("node name %q is already used by %s", n, by)
		}
		if gerr == nil && !own[n] && g.NodeByName(n) != nil {
			return fmt.Errorf("a node named %q already exists in the graph", n)
		}
	}
	return nil
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	if s == "" {
		return "local"
	}
	return s
}

// printReview shows what a revision would write, scripts in full.
func (a *App) printReview(f *fetched, files map[string][]byte) {
	ui.Section(a.Out, fmt.Sprintf("Plugin %s %s", f.m.Name, f.m.Version))
	kv := [][2]string{{"Source", f.source}, {"Commit", shortSHA(f.commit)}, {"Ships", f.m.Summary()}}
	if f.ref != "" {
		kv = append(kv, [2]string{"Ref", f.ref})
	}
	if f.m.Description != "" {
		kv = append(kv, [2]string{"About", f.m.Description})
	}
	if f.m.License != "" {
		kv = append(kv, [2]string{"License", f.m.License})
	}
	ui.KV(a.Out, kv)
	for _, r := range f.m.Rules {
		a.printf("  %s %s: %s → %s\n", ui.S.Muted.Render("rule"), r.Name, r.MatchText(), r.Target)
	}
	for _, v := range f.m.Virtuals {
		a.printf("  %s %s: %s\n", ui.S.Muted.Render("virtual"), v.Name, v.Summary())
	}
	var ps []string
	for p := range files {
		ps = append(ps, p)
	}
	sort.Strings(ps)
	a.printf("\n  %s\n", ui.S.Muted.Render("files to write:"))
	for _, p := range ps {
		a.printf("    %s\n", p)
	}
	for _, s := range f.m.Scripts {
		ui.Section(a.Out, "script "+s.File+" (runs inside WirePlumber)")
		for _, l := range strings.Split(strings.TrimRight(string(f.scripts[s.File]), "\n"), "\n") {
			a.printf("  %s\n", ui.S.Muted.Render(l))
		}
	}
}

// review fills the JSON review and, without --yes, stops before writing.
func (a *App) review(out *changeJSON, f *fetched, files map[string][]byte, yes bool) bool {
	out.Review = map[string]string{}
	for _, s := range f.m.Scripts {
		out.Review[s.File] = string(f.scripts[s.File])
	}
	if !a.JSON {
		a.printReview(f, files)
	}
	if yes || out.DryRun {
		return true
	}
	out.NeedsConfirmation = true
	return false
}

type pluginOpts struct {
	ref             string
	yes, dry, apply bool
}

func (o *pluginOpts) flags(c *cobra.Command, withRef bool) {
	f := c.Flags()
	if withRef {
		f.StringVar(&o.ref, "ref", "", "branch, tag or commit (default: the repository's default branch)")
	}
	f.BoolVarP(&o.yes, "yes", "y", false, "write the files after the review (without it, only the review is shown)")
	f.BoolVarP(&o.dry, "dry-run", "n", false, "show the review and the plan; exit 0 without writing")
	f.BoolVar(&o.apply, "apply", false, "restart WirePlumber (or the stack, for virtual nodes) afterwards")
}

// unconfirmed ends a review without --yes: exit 1 so scripts never mistake
// a review for an install.
func (a *App) unconfirmed(out *changeJSON, verb string) error {
	if a.JSON {
		_ = a.emitJSON(out)
		return exitError{1}
	}
	a.printNotes(out.Notes)
	return &pw.Diagnosis{Summary: "nothing was " + verb + ": review the plugin above",
		Fix: "re-run with --yes to " + strings.TrimSuffix(verb, "ed")}
}

// writeActions writes files; replaced live files are backed up first.
func (a *App) writeActions(files map[string][]byte, out *changeJSON) []state.Action {
	var ps []string
	for p := range files {
		ps = append(ps, p)
	}
	sort.Strings(ps)
	var acts []state.Action
	for _, p := range ps {
		p, data := p, files[p]
		if _, err := os.Lstat(p); err == nil {
			dst := a.trashPath(p, "")
			out.Backups = append(out.Backups, dst)
			acts = append(acts, state.Action{Desc: "back up " + filepath.Base(p), Cmd: "mv " + p + " " + dst,
				Run: func(context.Context) error { return paths.Move(p, dst) }})
		}
		acts = append(acts, state.Action{Desc: "write " + filepath.Base(p), Cmd: "write " + p,
			Run: func(context.Context) error { return paths.WriteFile(p, data, 0o644) }})
	}
	return acts
}

// moveAway backs up files that will no longer be written.
func (a *App) moveAway(files []string, keep map[string][]byte, out *changeJSON) []state.Action {
	var acts []state.Action
	for _, p := range files {
		if _, still := keep[p]; still {
			continue
		}
		if _, err := os.Lstat(p); err != nil {
			continue
		}
		p, dst := p, a.trashPath(p, "")
		out.Backups = append(out.Backups, dst)
		acts = append(acts, state.Action{Desc: "remove " + filepath.Base(p) + " (backed up)", Cmd: "mv " + p + " " + dst,
			Run: func(context.Context) error { return paths.Move(p, dst) }})
	}
	return acts
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (a *App) pluginInstallCmd() *cobra.Command {
	var o pluginOpts
	c := &cobra.Command{
		Use:   "install <source>",
		Short: "Install a plugin from a Git URL, a local path or an index name (review first)",
		Long: "Without --yes the plugin is fetched, validated and shown (commit, files, every script in\n" +
			"full) and nothing is written; the command then exits 1. With --dry-run it exits 0.",
		Example: `pipefire plugin install https://example.org/you/pf-streaming.git
pipefire plugin install https://example.org/you/pf-streaming.git --ref v1.2.0 --yes --apply
pipefire plugin install ./my-plugin --yes
pipefire plugin install streaming-kit          # name from a configured index`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := &changeJSON{Op: "plugin install", DryRun: o.dry, Validated: a.Runner.Has(toolConfig)}
			f, err := a.fetch(cmd, args[0], o.ref, &out.Notes)
			if err != nil {
				return err
			}
			st, err := loadPlugins()
			if err != nil {
				return err
			}
			if st.Plugins[f.m.Name] != nil {
				return &pw.Diagnosis{Summary: fmt.Sprintf("plugin %q is already installed", f.m.Name),
					Fix: "pipefire plugin update " + f.m.Name}
			}
			return a.installRevision(cmd, out, st, f, nil, o)
		},
	}
	o.flags(c, true)
	return c
}

// installRevision writes revision f (a new install, or an update of prev).
func (a *App) installRevision(cmd *cobra.Command, out *changeJSON, st *plugin.State, f *fetched, prev *plugin.Installed, o pluginOpts) error {
	files, nodes, err := a.plan(cmd, f)
	if err != nil {
		return err
	}
	if err := a.collisions(cmd, f.m.Name, nodes, st, &out.Notes); err != nil {
		return err
	}
	if len(f.m.Rules) > 0 {
		if err := a.checkWirePlumber(cmd.Context(), &out.Notes); err != nil {
			return err
		}
	}
	now := a.Now()
	inst := &plugin.Installed{
		Name: f.m.Name, Version: f.m.Version, Description: f.m.Description, Source: f.source, Ref: f.ref,
		Commit: f.commit, Enabled: true, Installed: now, Summary: f.m.Summary(), Rules: f.m.Rules, Nodes: nodes,
		Files: keys(files),
	}
	if prev != nil {
		inst.Installed, inst.Updated, inst.Enabled = prev.Installed, now, prev.Enabled
	}
	out.Plugin = inst
	if !a.review(out, f, files, o.yes) {
		return a.unconfirmed(out, map[bool]string{true: "updated", false: "installed"}[prev != nil])
	}

	var acts []state.Action
	if prev != nil {
		if !prev.Enabled {
			// A disabled plugin stays disabled: only its parked copies change.
			return errors.New("enable the plugin before updating it (pipefire plugin enable " + prev.Name + ")")
		}
		acts = append(acts, a.moveAway(prev.Files, files, out)...)
	}
	if len(f.m.Rules) > 0 {
		hook, err := a.hookActions()
		if err != nil {
			return err
		}
		acts = append(acts, hook...)
	}
	acts = append(acts, a.writeActions(files, out)...)
	st.Plugins[inst.Name] = inst
	acts = append(acts, savePluginsAction(st))
	stack := len(f.m.Virtuals) > 0 || (prev != nil && len(prev.Nodes) > 0)
	return a.runChange(cmd, out, acts, o.apply, nil, stack)
}

func (a *App) pluginUpdateCmd() *cobra.Command {
	var o pluginOpts
	c := &cobra.Command{
		Use:   "update <name>",
		Short: "Fetch a plugin again; show the new commit for review, write it with --yes",
		Args:  cobra.ExactArgs(1), ValidArgsFunction: pluginNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := loadPlugins()
			if err != nil {
				return err
			}
			prev := st.Plugins[args[0]]
			if prev == nil {
				return &pw.Diagnosis{Summary: fmt.Sprintf("no plugin named %q", args[0]), Fix: "pipefire plugin list"}
			}
			ref := prev.Ref
			if o.ref != "" {
				ref = o.ref
			}
			out := &changeJSON{Op: "plugin update", DryRun: o.dry, Validated: a.Runner.Has(toolConfig)}
			f, err := a.fetch(cmd, prev.Source, ref, &out.Notes)
			if err != nil {
				return err
			}
			if f.m.Name != prev.Name {
				return fmt.Errorf("the source now names itself %q, not %q; remove and install it instead", f.m.Name, prev.Name)
			}
			if f.commit != "" && f.commit == prev.Commit {
				out.Plugin = prev
				if a.JSON {
					return a.emitJSON(out)
				}
				a.printf("%s %s is up to date (%s)\n", ui.Glyph(ui.OK), prev.Name, shortSHA(prev.Commit))
				return nil
			}
			if !a.JSON {
				a.printf("%s %s: %s → %s\n", ui.Glyph(ui.Info), prev.Name, shortSHA(prev.Commit), shortSHA(f.commit))
			}
			return a.installRevision(cmd, out, st, f, prev, o)
		},
	}
	o.flags(c, true)
	return c
}

func pluginNames(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	st, _ := loadPlugins()
	var out []string
	if st != nil {
		for _, n := range st.Names() {
			out = append(out, n+"\t"+st.Plugins[n].Summary)
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

func (a *App) findPlugin(name string) (*plugin.State, *plugin.Installed, error) {
	st, err := loadPlugins()
	if err != nil {
		return nil, nil, err
	}
	p := st.Plugins[name]
	if p == nil {
		return nil, nil, &pw.Diagnosis{Summary: fmt.Sprintf("no plugin named %q", name), Fix: "pipefire plugin list"}
	}
	return st, p, nil
}

// activating returns the plugin's files that make WirePlumber/PipeWire load
// it (fragment and drop-ins), not its scripts.
func activating(p *plugin.Installed) []string {
	var out []string
	for _, f := range p.Files {
		if strings.HasSuffix(f, ".conf") {
			out = append(out, f)
		}
	}
	return out
}

func (a *App) pluginToggleCmd(enable bool) *cobra.Command {
	var dry, apply bool
	use, short := "disable <name>", "Disable a plugin (its config is parked, scripts stay)"
	if enable {
		use, short = "enable <name>", "Enable a disabled plugin"
	}
	c := &cobra.Command{
		Use: use, Short: short, Args: cobra.ExactArgs(1), ValidArgsFunction: pluginNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			st, p, err := a.findPlugin(args[0])
			if err != nil {
				return err
			}
			out := &changeJSON{Op: map[bool]string{true: "plugin enable", false: "plugin disable"}[enable], DryRun: dry, Plugin: p, Validated: true}
			if p.Enabled == enable {
				out.Notes = append(out.Notes, fmt.Sprintf("%s is already %s", p.Name, map[bool]string{true: "enabled", false: "disabled"}[enable]))
				return a.runChange(cmd, out, nil, false, nil, false)
			}
			var acts []state.Action
			if enable {
				if len(p.Rules) > 0 {
					hook, err := a.hookActions()
					if err != nil {
						return err
					}
					acts = append(acts, hook...)
				}
				for live, parked := range p.Disabled {
					live, parked := live, parked
					acts = append(acts, state.Action{Desc: "restore " + filepath.Base(live), Cmd: "mv " + parked + " " + live,
						Run: func(context.Context) error { return paths.Move(parked, live) }})
				}
				p.Disabled = nil
			} else {
				p.Disabled = map[string]string{}
				for _, live := range activating(p) {
					if _, err := os.Lstat(live); err != nil {
						continue
					}
					live, parked := live, filepath.Join(pluginParkDir(p.Name), filepath.Base(live))
					p.Disabled[live] = parked
					acts = append(acts, state.Action{Desc: "park " + filepath.Base(live), Cmd: "mv " + live + " " + parked,
						Run: func(context.Context) error { return paths.Move(live, parked) }})
				}
			}
			p.Enabled = enable
			acts = append(acts, savePluginsAction(st))
			return a.runChange(cmd, out, acts, apply, nil, len(p.Nodes) > 0)
		},
	}
	c.Flags().BoolVarP(&dry, "dry-run", "n", false, "print the plan without changing anything")
	c.Flags().BoolVar(&apply, "apply", false, "restart WirePlumber (or the stack, for virtual nodes) afterwards")
	return c
}

func (a *App) pluginRemoveCmd() *cobra.Command {
	var dry, apply bool
	c := &cobra.Command{
		Use: "remove <name>", Aliases: []string{"rm", "uninstall"}, Args: cobra.ExactArgs(1),
		Short:             "Remove a plugin (every file is backed up, not deleted)",
		ValidArgsFunction: pluginNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			st, p, err := a.findPlugin(args[0])
			if err != nil {
				return err
			}
			out := &changeJSON{Op: "plugin remove", DryRun: dry, Plugin: p, Validated: true}
			files := append([]string{}, p.Files...)
			for _, parked := range p.Disabled {
				files = append(files, parked)
			}
			acts := a.moveAway(files, nil, out)
			delete(st.Plugins, p.Name)
			acts = append(acts, savePluginsAction(st))
			// The routing hook goes too when nothing needs it any more.
			if ents, err := scanRules(); err == nil && len(ents) == 0 && len(st.EnabledRules()) == 0 && len(p.Rules) > 0 {
				acts = append(acts, a.unhookActions(out)...)
			}
			return a.runChange(cmd, out, acts, apply, nil, len(p.Nodes) > 0)
		},
	}
	c.Flags().BoolVarP(&dry, "dry-run", "n", false, "print the plan without changing anything")
	c.Flags().BoolVar(&apply, "apply", false, "restart WirePlumber (or the stack, for virtual nodes) afterwards")
	return c
}

func (a *App) pluginListCmd() *cobra.Command {
	return &cobra.Command{
		Use: "list", Aliases: []string{"ls"}, Args: cobra.NoArgs, Short: "Installed plugins",
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := loadPlugins()
			if err != nil {
				return err
			}
			rows := []*plugin.Installed{}
			for _, n := range st.Names() {
				rows = append(rows, st.Plugins[n])
			}
			if a.JSON {
				return a.emitJSON(rows)
			}
			if len(rows) == 0 {
				a.printf("%s no plugins installed · try %s\n", ui.Glyph(ui.Info), ui.S.Accent.Render("pipefire plugin install <git-url|path>"))
				return nil
			}
			t := ui.Table{Headers: []string{"NAME", "VERSION", "STATE", "COMMIT", "SHIPS", "SOURCE"}, Indent: 2}
			for _, p := range rows {
				stt := ui.S.Accent.Render("enabled")
				if !p.Enabled {
					stt = ui.S.Silver.Render("disabled")
				}
				t.Rows = append(t.Rows, []string{p.Name, p.Version, stt, shortSHA(p.Commit), p.Summary, p.Source})
			}
			ui.Section(a.Out, fmt.Sprintf("Plugins (%d)", len(rows)))
			fmt.Fprint(a.Out, t.Render())
			return nil
		},
	}
}

func (a *App) pluginShowCmd() *cobra.Command {
	return &cobra.Command{
		Use: "show <name>", Short: "Show an installed plugin and its files", Args: cobra.ExactArgs(1),
		ValidArgsFunction: pluginNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, p, err := a.findPlugin(args[0])
			if err != nil {
				return err
			}
			if a.JSON {
				return a.emitJSON(p)
			}
			ui.Section(a.Out, "Plugin "+p.Name)
			kv := [][2]string{{"Version", p.Version}, {"Enabled", fmt.Sprint(p.Enabled)}, {"Source", p.Source},
				{"Commit", shortSHA(p.Commit)}, {"Ships", p.Summary}, {"Installed", p.Installed.Format(time.DateTime)}}
			if p.Ref != "" {
				kv = append(kv, [2]string{"Ref", p.Ref})
			}
			if p.Description != "" {
				kv = append(kv, [2]string{"About", p.Description})
			}
			ui.KV(a.Out, kv)
			for _, r := range p.Rules {
				a.printf("  %s %s: %s → %s\n", ui.S.Muted.Render("rule"), r.Name, r.MatchText(), r.Target)
			}
			if len(p.Nodes) > 0 {
				a.printf("  %s %s\n", ui.S.Muted.Render("nodes"), strings.Join(p.Nodes, ", "))
			}
			a.printf("\n")
			for _, f := range p.Files {
				if parked, ok := p.Disabled[f]; ok {
					f += ui.S.Muted.Render(" (parked: " + parked + ")")
				}
				a.printf("  %s\n", f)
			}
			return nil
		},
	}
}

// indexEntries syncs (or reuses) every configured index.
func (a *App) indexEntries(cmd *cobra.Command, refresh bool) ([]plugin.IndexEntry, []string, error) {
	var all []plugin.IndexEntry
	var notes []string
	if len(a.Cfg.Plugins.Indexes) == 0 {
		return nil, nil, &pw.Diagnosis{Summary: "no plugin indexes configured",
			Hint: "install plugins by URL or path, or add trusted indexes", Fix: "pipefire config init, then set [plugins] indexes"}
	}
	if !a.Runner.Has("git") {
		return nil, nil, &pw.Diagnosis{Summary: "git is not installed", Fix: "install git"}
	}
	if err := paths.MkdirAll(filepath.Join(pluginCacheDir(), "index")); err != nil {
		return nil, nil, err
	}
	for _, url := range a.Cfg.Plugins.Indexes {
		ctx, cancel := context.WithTimeout(cmd.Context(), gitTimeout)
		g := plugin.Git{R: a.Runner, Dir: filepath.Join(pluginCacheDir(), "index", plugin.CacheKey(url))}
		_, statErr := os.Stat(filepath.Join(g.Dir, "HEAD"))
		if refresh || statErr != nil {
			if err := g.Sync(ctx, url); err != nil {
				notes = append(notes, url+": "+err.Error())
				cancel()
				continue
			}
		}
		sha, err := g.Resolve(ctx, "")
		var data []byte
		if err == nil {
			var t plugin.Tree
			if t, err = g.Tree(ctx, sha); err == nil {
				data, err = t.Read(plugin.IndexFile)
			}
		}
		cancel()
		if err != nil {
			notes = append(notes, url+": "+err.Error())
			continue
		}
		es, err := plugin.ParseIndex(data, url)
		if err != nil {
			notes = append(notes, url+": "+err.Error())
			continue
		}
		all = append(all, es...)
	}
	return all, notes, nil
}

func (a *App) indexLookup(cmd *cobra.Command, name string) (plugin.IndexEntry, error) {
	es, _, err := a.indexEntries(cmd, false)
	if err != nil {
		return plugin.IndexEntry{}, err
	}
	for _, e := range es {
		if e.Name == name {
			return e, nil
		}
	}
	return plugin.IndexEntry{}, &pw.Diagnosis{Summary: fmt.Sprintf("no plugin %q in the configured indexes", name),
		Fix: "pipefire plugin search --refresh"}
}

func (a *App) pluginSearchCmd() *cobra.Command {
	var refresh bool
	c := &cobra.Command{
		Use: "search [term]", Args: cobra.MaximumNArgs(1),
		Short: "Search the configured plugin indexes ([plugins] indexes in the config)",
		RunE: func(cmd *cobra.Command, args []string) error {
			es, notes, err := a.indexEntries(cmd, refresh)
			if err != nil {
				return err
			}
			term := ""
			if len(args) == 1 {
				term = args[0]
			}
			hits := []plugin.IndexEntry{}
			for _, e := range es {
				if e.Matches(term) {
					hits = append(hits, e)
				}
			}
			if a.JSON {
				return a.emitJSON(map[string]any{"results": hits, "notes": notes})
			}
			a.printNotes(notes)
			if len(hits) == 0 {
				a.printf("%s nothing found\n", ui.Glyph(ui.Info))
				return nil
			}
			t := ui.Table{Headers: []string{"NAME", "DESCRIPTION", "TAGS", "SOURCE"}, Indent: 2}
			for _, e := range hits {
				t.Rows = append(t.Rows, []string{e.Name, e.Description, strings.Join(e.Tags, ","), e.Source})
			}
			ui.Section(a.Out, fmt.Sprintf("Plugins (%d)", len(hits)))
			fmt.Fprint(a.Out, t.Render())
			a.printf("  %s\n", ui.S.Muted.Render("install: pipefire plugin install <name>  (reviewed before anything is written)"))
			return nil
		},
	}
	c.Flags().BoolVar(&refresh, "refresh", false, "fetch the indexes again")
	return c
}
