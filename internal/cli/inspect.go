package cli

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/pipefire/internal/doctor"
	"github.com/Szmelc-INC/pipefire/internal/initsys"
	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/state"
	"github.com/Szmelc-INC/pipefire/internal/ui"
)

// ---------------------------------------------------------------- status

// backendLine describes how PipeFire reaches PipeWire.
func backendLine(b *pw.Backend) string {
	name, detail := b.DriverDetail()
	switch {
	case name == "native":
		return "native protocol  " + ui.S.Muted.Render(detail)
	case detail != "":
		return "stock tools  " + ui.S.Muted.Render("(native unavailable: "+detail+")")
	}
	return "stock tools"
}

type statusJSON struct {
	Core      pw.Core                `json:"core"`
	Init      initsys.Kind           `json:"init"`
	Services  []initsys.ServiceState `json:"services"`
	Session   string                 `json:"session_manager"`
	Bridges   map[string]bool        `json:"bridges"`
	Forced    map[string]string      `json:"forced_clock,omitempty"`
	DefaultIn *pw.Node               `json:"default_source,omitempty"`
	DefOut    *pw.Node               `json:"default_sink,omitempty"`
	Counts    map[string]int         `json:"counts"`
	Health    map[ui.Level]int       `json:"health"`
	Backend   string                 `json:"backend"`
}

func (a *App) statusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Summary of daemons, clock, defaults and health",
		Example: `pipefire status
pipefire status --json | jq .health`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			g, err := a.graph(cmd)
			ctx, cancel := a.ctx(cmd.Context())
			defer cancel()
			kind, svcs, _ := a.Init.Inspect(ctx)
			if err != nil {
				if a.JSON {
					_ = a.emitJSON(map[string]any{"init": kind, "services": svcs, "error": pw.Translate(err)})
					return exitError{1}
				}
				ui.Section(a.Out, "PipeFire status")
				a.printServices(kind, svcs)
				return err
			}
			rep := doctor.Run(a.doctorEnv(g, nil, nil))
			s := statusJSON{
				Core: g.Core, Init: kind, Services: svcs,
				Bridges:   bridges(g, rep),
				Forced:    map[string]string{},
				DefOut:    g.DefaultNode("default.audio.sink"),
				DefaultIn: g.DefaultNode("default.audio.source"),
				Counts: map[string]int{
					"nodes": len(g.Nodes), "ports": len(g.Ports), "links": len(g.Links),
					"devices": len(g.Devices), "clients": len(g.Clients),
				},
				Health:  rep.Counts,
				Backend: a.B.DriverName(),
			}
			for _, app := range []string{"WirePlumber", "pipewire-media-session"} {
				if g.ClientByApp(app) != nil {
					s.Session = app
				}
			}
			for _, k := range state.SettingsKeys {
				if v, ok := g.Meta("settings", k); ok && v != "0" && v != "" {
					s.Forced[k] = v
				}
			}
			if a.JSON {
				return a.emitJSON(s)
			}
			ui.Section(a.Out, "PipeFire status")
			sess := ui.S.Danger.Render("none — nothing links new streams")
			if s.Session != "" {
				sess = ui.Glyph(ui.OK) + " " + s.Session
			}
			clock := fmt.Sprintf("%d Hz · quantum %d (min %d / max %d)", g.Core.Rate, g.Core.Quantum, g.Core.MinQuant, g.Core.MaxQuant)
			for k, v := range s.Forced {
				clock += " " + ui.S.Silver.Bold(true).Render(fmt.Sprintf("[%s=%s]", strings.TrimPrefix(k, "clock."), v))
			}
			var br []string
			for _, k := range []string{"pulse", "alsa", "jack"} {
				gl := ui.Glyph(ui.OK)
				if !s.Bridges[k] {
					gl = ui.Glyph(ui.Skip)
				}
				br = append(br, gl+" "+k)
			}
			ui.KV(a.Out, [][2]string{
				{"Daemon", fmt.Sprintf("PipeWire %s · %s@%s · pid %d", g.Core.Version, g.Core.User, g.Core.Host, g.Core.DaemonPID)},
				{"Session", sess},
				{"Backend", backendLine(a.B)},
				{"Bridges", strings.Join(br, "   ")},
				{"Init", string(kind) + "  " + ui.S.Muted.Render(svcSummary(svcs))},
				{"Clock", clock},
				{"Default out", nodeLine(s.DefOut)},
				{"Default in", nodeLine(s.DefaultIn)},
				{"Graph", fmt.Sprintf("%d nodes · %d ports · %d links · %d devices · %d clients",
					len(g.Nodes), len(g.Ports), len(g.Links), len(g.Devices), len(g.Clients))},
				{"Health", healthLine(rep)},
			})
			return nil
		},
	}
}

func bridges(g *pw.Graph, rep doctor.Report) map[string]bool {
	out := map[string]bool{}
	for _, c := range rep.Checks {
		switch c.ID {
		case "pulse-bridge":
			out["pulse"] = c.Level == ui.OK
		case "alsa-bridge":
			out["alsa"] = c.Level == ui.OK
		case "jack-bridge":
			out["jack"] = c.Level == ui.OK
		}
	}
	return out
}

func svcSummary(svcs []initsys.ServiceState) string {
	var p []string
	for _, s := range svcs {
		st := s.Strategy
		if !s.Running && st != "systemd" {
			st = "stopped"
		}
		p = append(p, s.Name+":"+st)
	}
	return strings.Join(p, " ")
}

func (a *App) printServices(kind initsys.Kind, svcs []initsys.ServiceState) {
	ui.KV(a.Out, [][2]string{{"Init", string(kind)}, {"Services", svcSummary(svcs)}})
}

func nodeLine(n *pw.Node) string {
	if n == nil {
		return ui.S.Danger.Render("none")
	}
	s := n.Label() + ui.S.Muted.Render(fmt.Sprintf("  (id %d)", n.ID))
	if n.HasVolume {
		s += "  " + ui.Bar(n.Volume, 12) + " " + ui.Pct(n.Volume)
	}
	if n.Mute {
		s += " " + ui.S.DangerBg.Render("MUTED")
	}
	return s
}

func healthLine(rep doctor.Report) string {
	f, w := rep.Counts[ui.Fail], rep.Counts[ui.Warn]
	if f == 0 && w == 0 {
		return ui.Glyph(ui.OK) + " healthy"
	}
	return fmt.Sprintf("%s %d fail  %s %d warn  %s", ui.Glyph(ui.Fail), f, ui.Glyph(ui.Warn), w,
		ui.S.Muted.Render("→ pipefire doctor"))
}

// ---------------------------------------------------------------- graph

var kindOrder = []struct{ kind, title string }{
	{"sink", "Sinks"},
	{"source", "Sources"},
	{"playback", "Playback streams"},
	{"capture", "Capture streams"},
	{"video", "Video sources"},
	{"video-stream", "Video streams"},
	{"midi", "MIDI"},
	{"other", "Other"},
	{"driver", "Drivers"},
}

func (a *App) graphCmd() *cobra.Command {
	var ports, linksOnly, all bool
	var class string
	c := &cobra.Command{
		Use:   "graph",
		Short: "Tree of nodes, ports and links",
		Example: `pipefire graph
pipefire graph --ports --class sink
pipefire graph --links
pipefire graph --json > graph.json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			g, err := a.graph(cmd)
			if err != nil {
				return err
			}
			if a.JSON {
				return a.emitJSON(g)
			}
			if linksOnly {
				RenderLinks(a.Out, g)
				return nil
			}
			RenderGraph(a.Out, g, ports, all, class)
			return nil
		},
	}
	c.Flags().BoolVarP(&ports, "ports", "p", false, "show every port")
	c.Flags().BoolVarP(&linksOnly, "links", "l", false, "show only the link table")
	c.Flags().BoolVarP(&all, "all", "a", false, "include drivers and MIDI")
	c.Flags().StringVarP(&class, "class", "c", "", "only one class: sink, source, playback, capture, video, video-stream, midi, driver")
	_ = c.RegisterFlagCompletionFunc("class", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		var out []string
		for _, k := range kindOrder {
			out = append(out, k.kind)
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	})
	return c
}

// RenderGraph writes the node tree grouped by class.
func RenderGraph(w io.Writer, g *pw.Graph, ports, all bool, class string) {
	defOut, defIn := g.DefaultNodeName("default.audio.sink"), g.DefaultNodeName("default.audio.source")
	for _, k := range kindOrder {
		if class != "" && class != k.kind {
			continue
		}
		if !all && class == "" && (k.kind == "driver" || k.kind == "midi") {
			continue
		}
		var nodes []*pw.Node
		for _, n := range g.Nodes {
			if n.Kind() == k.kind {
				nodes = append(nodes, n)
			}
		}
		if len(nodes) == 0 {
			continue
		}
		ui.Section(w, fmt.Sprintf("%s (%d)", k.title, len(nodes)))
		for _, n := range nodes {
			renderNode(w, g, n, ports, n.Name == defOut || n.Name == defIn)
		}
		fmt.Fprintln(w)
	}
}

func stateGlyph(s string) string {
	switch s {
	case "running":
		return ui.S.Accent.Render("●")
	case "idle":
		return ui.S.Silver.Render("●")
	case "error":
		return ui.S.Danger.Render("✖")
	}
	return ui.S.Muted.Render("○")
}

func renderNode(w io.Writer, g *pw.Graph, n *pw.Node, ports, isDefault bool) {
	line := fmt.Sprintf("  %s %s %s", stateGlyph(n.State), ui.S.Muted.Render(fmt.Sprintf("%4d", n.ID)), ui.S.Bold.Render(n.Label()))
	if n.Label() != n.Name {
		line += " " + ui.S.Muted.Render(n.Name)
	}
	if isDefault {
		line += " " + ui.S.Badge.Render("default")
	}
	if n.Managed {
		line += " " + ui.S.Badge.Render("pipefire")
	}
	if n.HasVolume {
		line += "  " + ui.Pct(n.Volume)
	}
	if n.Mute {
		line += " " + ui.S.Danger.Render("muted")
	}
	if n.State == "error" {
		line += " " + ui.S.Danger.Render(n.Error)
	}
	fmt.Fprintln(w, line)
	// Peers grouped by node.
	type peer struct {
		dir   string
		node  *pw.Node
		pairs []string
	}
	peers := map[string]*peer{}
	var order []string
	for _, l := range g.Links {
		var other int
		var dir string
		switch {
		case l.OutNode == n.ID:
			other, dir = l.InNode, "→"
		case l.InNode == n.ID:
			other, dir = l.OutNode, "←"
		default:
			continue
		}
		on := g.Node(other)
		if on == nil {
			continue
		}
		key := dir + strconv.Itoa(other)
		p, ok := peers[key]
		if !ok {
			p = &peer{dir: dir, node: on}
			peers[key] = p
			order = append(order, key)
		}
		op, ip := g.Port(l.OutPort), g.Port(l.InPort)
		pair := "?"
		if op != nil && ip != nil {
			pair = portShort(op) + "→" + portShort(ip)
		}
		if l.State == "error" {
			pair = ui.S.Danger.Render(pair + "✖")
		}
		p.pairs = append(p.pairs, pair)
	}
	for _, k := range order {
		p := peers[k]
		fmt.Fprintf(w, "        %s %s %s\n", ui.S.Accent.Render(p.dir), p.node.Label(), ui.S.Muted.Render(strings.Join(p.pairs, " ")))
	}
	if ports {
		for _, p := range g.PortsOf(n.ID, "") {
			arrow := "in "
			if p.Direction == "out" {
				arrow = "out"
			}
			extra := ""
			if p.Monitor {
				extra = ui.S.Muted.Render(" monitor")
			}
			fmt.Fprintf(w, "        %s %s %s%s\n", ui.S.Muted.Render(fmt.Sprintf("%4d", p.ID)), ui.S.Silver.Render(arrow), p.Name, extra)
		}
	}
}

func portShort(p *pw.Port) string {
	if p.Channel != "" {
		return p.Channel
	}
	return p.Name
}

// RenderLinks writes the link table.
func RenderLinks(w io.Writer, g *pw.Graph) {
	t := ui.Table{Headers: []string{"ID", "STATE", "FROM", "", "TO"}, Indent: 2}
	for _, l := range g.Links {
		on, op, in, ip := g.Node(l.OutNode), g.Port(l.OutPort), g.Node(l.InNode), g.Port(l.InPort)
		from, to := fmt.Sprintf("%d:%d", l.OutNode, l.OutPort), fmt.Sprintf("%d:%d", l.InNode, l.InPort)
		if on != nil && op != nil {
			from = on.Label() + ":" + portShort(op)
		}
		if in != nil && ip != nil {
			to = in.Label() + ":" + portShort(ip)
		}
		st := ui.S.Accent.Render(l.State)
		if l.State == "error" {
			st = ui.S.Danger.Render("error: " + l.Error)
		}
		t.Rows = append(t.Rows, []string{strconv.Itoa(l.ID), st, from, ui.S.Accent.Render("→"), to})
	}
	ui.Section(w, fmt.Sprintf("Links (%d)", len(g.Links)))
	fmt.Fprint(w, t.Render())
}

// ---------------------------------------------------------------- top

func (a *App) topCmd() *cobra.Command {
	var all bool
	c := &cobra.Command{
		Use:   "top",
		Short: "DSP load, quantum, rate and xruns per node",
		Long:  "Samples pw-top once (about two seconds) and shows per-node timing. Use the TUI for a live view.",
		Example: `pipefire top
pipefire top --all --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := a.ctx(cmd.Context())
			defer cancel()
			rows, err := a.B.Top(ctx)
			if err != nil {
				return err
			}
			if !all {
				kept := rows[:0]
				for _, r := range rows {
					if r.State == "R" || r.Errors > 0 {
						kept = append(kept, r)
					}
				}
				rows = kept
			}
			if a.JSON {
				return a.emitJSON(rows)
			}
			t := ui.Table{Headers: []string{"S", "ID", "QUANT", "RATE", "WAIT", "BUSY", "W/Q", "B/Q", "ERR", "FORMAT", "NAME"}, Indent: 2}
			for _, r := range rows {
				name := r.Name
				if r.Follower {
					name = ui.S.Muted.Render("└ ") + name
				}
				errs := strconv.Itoa(r.Errors)
				if r.Errors > 0 {
					errs = ui.S.Danger.Render(errs)
				}
				bq := fmt.Sprintf("%.2f", r.BusyQ)
				if r.BusyQ > 0.8 {
					bq = ui.S.Danger.Render(bq)
				}
				t.Rows = append(t.Rows, []string{r.State, strconv.Itoa(r.ID), strconv.Itoa(r.Quantum), strconv.Itoa(r.Rate),
					r.Wait, r.Busy, fmt.Sprintf("%.2f", r.WaitQ), bq, errs, r.Format, name})
			}
			ui.Section(a.Out, fmt.Sprintf("pw-top sample (%d nodes)", len(rows)))
			fmt.Fprint(a.Out, t.Render())
			return nil
		},
	}
	c.Flags().BoolVarP(&all, "all", "a", false, "include idle and suspended nodes")
	return c
}

// ---------------------------------------------------------------- device

func (a *App) deviceCmd() *cobra.Command {
	c := &cobra.Command{
		Use:     "device",
		Aliases: []string{"dev", "card"},
		Short:   "List devices and switch their profiles",
	}
	list := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "ALSA, Bluetooth and camera devices with their active profile",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			g, err := a.graph(cmd)
			if err != nil {
				return err
			}
			devs := append([]*pw.Device(nil), g.Devices...)
			sort.Slice(devs, func(i, j int) bool { return devs[i].ID < devs[j].ID })
			if a.JSON {
				return a.emitJSON(devs)
			}
			t := ui.Table{Headers: []string{"ID", "API", "DEVICE", "PROFILE", "PROFILES"}, Indent: 2}
			for _, d := range devs {
				prof := ui.S.Muted.Render("—")
				if d.Profile != nil {
					prof = d.Profile.Description
					if prof == "" {
						prof = d.Profile.Name
					}
					if d.Profile.Name == "off" {
						prof = ui.S.Danger.Render(prof)
					}
				}
				t.Rows = append(t.Rows, []string{strconv.Itoa(d.ID), ui.S.Silver.Render(d.API), d.Label(), prof, strconv.Itoa(len(d.Profiles))})
			}
			ui.Section(a.Out, fmt.Sprintf("Devices (%d)", len(devs)))
			fmt.Fprint(a.Out, t.Render())
			return nil
		},
	}
	profiles := &cobra.Command{
		Use:               "profiles <device>",
		Short:             "Profiles a device offers (current one marked)",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.completeDevices,
		RunE: func(cmd *cobra.Command, args []string) error {
			g, err := a.graph(cmd)
			if err != nil {
				return err
			}
			d, err := g.FindDevice(args[0])
			if err != nil {
				return err
			}
			if a.JSON {
				return a.emitJSON(d)
			}
			t := ui.Table{Headers: []string{"", "INDEX", "NAME", "DESCRIPTION", "PRIO", "AVAILABLE"}, Indent: 2}
			for _, p := range d.Profiles {
				mark := " "
				if d.Profile != nil && d.Profile.Index == p.Index {
					mark = ui.S.Accent.Render("▶")
				}
				av := p.Available
				if av == "no" {
					av = ui.S.Danger.Render(av)
				}
				t.Rows = append(t.Rows, []string{mark, strconv.Itoa(p.Index), p.Name, p.Description, strconv.Itoa(p.Priority), av})
			}
			ui.Section(a.Out, d.Label())
			fmt.Fprint(a.Out, t.Render())
			return nil
		},
	}
	var dry bool
	profile := &cobra.Command{
		Use:   "profile <device> <profile>",
		Short: "Switch a device profile (snapshot first)",
		Example: `pipefire device profile "Built-in Audio" pro-audio
pipefire device profile 31 a2dp-sink --dry-run`,
		Args:              cobra.ExactArgs(2),
		ValidArgsFunction: a.completeDeviceProfile,
		RunE: func(cmd *cobra.Command, args []string) error {
			g, err := a.graph(cmd)
			if err != nil {
				return err
			}
			d, err := g.FindDevice(args[0])
			if err != nil {
				return err
			}
			p, err := d.FindProfile(args[1])
			if err != nil {
				return err
			}
			if p.Available == "no" {
				return &pw.Diagnosis{Summary: fmt.Sprintf("profile %s is not available on %s right now", p.Name, d.Label()),
					Hint: "Plug in the jack/port it needs, or pick another profile.", Fix: "pipefire device profiles " + strconv.Itoa(d.ID)}
			}
			id, idx := d.ID, p.Index
			return a.apply(cmd, "device profile", g, dry, []state.Action{{
				Desc: fmt.Sprintf("switch %s to %s", d.Label(), p.Name),
				Cmd:  fmt.Sprintf("wpctl set-profile %d %d", id, idx),
				Run:  func(ctx contextT) error { return a.B.SetProfile(ctx, id, idx) },
			}})
		},
	}
	profile.Flags().BoolVarP(&dry, "dry-run", "n", false, "print the plan without changing anything")
	c.AddCommand(list, profiles, profile)
	return c
}
