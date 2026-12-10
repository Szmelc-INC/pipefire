package cli

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Szmelc-INC/pipefire/internal/pw"
	"github.com/Szmelc-INC/pipefire/internal/state"
	"github.com/Szmelc-INC/pipefire/internal/ui"
)

// endpoint is one side of a link request: a whole node or a single port.
type endpoint struct {
	node *pw.Node
	port *pw.Port
}

// resolveEndpoint parses "node", "node:port" or a port id for direction dir.
func resolveEndpoint(g *pw.Graph, q, dir string) (endpoint, error) {
	if strings.Contains(q, ":") {
		if p, err := g.FindPort(q, dir); err == nil {
			return endpoint{node: g.Node(p.NodeID), port: p}, nil
		}
	}
	if id, err := strconv.Atoi(q); err == nil {
		if p := g.Port(id); p != nil {
			if p.Direction != dir {
				return endpoint{}, &pw.Diagnosis{
					Summary: fmt.Sprintf("port %d is an %s port, need %s", id, p.Direction, dir),
					Hint:    "Links go from an output port to an input port.", Fix: "pipefire graph --ports"}
			}
			return endpoint{node: g.Node(p.NodeID), port: p}, nil
		}
	}
	n, err := g.FindNodeFiltered(q, func(n *pw.Node) bool { return len(g.PortsOf(n.ID, dir)) > 0 })
	if err != nil {
		return endpoint{}, err
	}
	return endpoint{node: n}, nil
}

// sourcePorts returns the output ports of a node, preferring real outputs
// over monitor ports (a sink only has monitors, which is what you want when
// routing "from" a sink).
func sourcePorts(g *pw.Graph, n *pw.Node) []*pw.Port {
	outs := g.PortsOf(n.ID, "out")
	var real []*pw.Port
	for _, p := range outs {
		if !p.Monitor {
			real = append(real, p)
		}
	}
	if len(real) > 0 {
		return real
	}
	return outs
}

// planLinks maps output ports to input ports. Channels are matched by name
// first (FL→FL); otherwise mono fans out to every input (splitter), many
// outputs fold into a single input (mixer), and remaining ports pair by
// index modulo the smaller side.
func planLinks(g *pw.Graph, src, dst endpoint) ([][2]*pw.Port, error) {
	outs := []*pw.Port{src.port}
	if src.port == nil {
		outs = sourcePorts(g, src.node)
	}
	ins := []*pw.Port{dst.port}
	if dst.port == nil {
		ins = g.PortsOf(dst.node.ID, "in")
	}
	if len(outs) == 0 {
		return nil, &pw.Diagnosis{Summary: src.node.Label() + " has no output ports", Hint: "Pick a source, a playback stream or a sink monitor.", Fix: "pipefire graph --ports"}
	}
	if len(ins) == 0 {
		return nil, &pw.Diagnosis{Summary: dst.node.Label() + " has no input ports", Hint: "Pick a sink, a capture stream or a filter input.", Fix: "pipefire graph --ports"}
	}
	var pairs [][2]*pw.Port
	byCh := map[string]*pw.Port{}
	for _, p := range ins {
		if p.Channel != "" {
			byCh[strings.ToUpper(p.Channel)] = p
		}
	}
	matched := 0
	for _, o := range outs {
		if i, ok := byCh[strings.ToUpper(o.Channel)]; ok && o.Channel != "" {
			pairs = append(pairs, [2]*pw.Port{o, i})
			matched++
		}
	}
	if matched == len(outs) && matched > 0 {
		return pairs, nil
	}
	pairs = pairs[:0]
	switch {
	case len(outs) == 1:
		for _, i := range ins {
			pairs = append(pairs, [2]*pw.Port{outs[0], i})
		}
	case len(ins) == 1:
		for _, o := range outs {
			pairs = append(pairs, [2]*pw.Port{o, ins[0]})
		}
	default:
		n := len(outs)
		if len(ins) > n {
			n = len(ins)
		}
		for k := 0; k < n; k++ {
			pairs = append(pairs, [2]*pw.Port{outs[k%len(outs)], ins[k%len(ins)]})
		}
	}
	return pairs, nil
}

func portLabel(g *pw.Graph, p *pw.Port) string {
	n := g.Node(p.NodeID)
	if n == nil {
		return strconv.Itoa(p.ID)
	}
	return n.Label() + ":" + portShort(p)
}

func (a *App) linkCmd() *cobra.Command {
	var dry bool
	c := &cobra.Command{
		Use:   "link <source> <destination>",
		Short: "Connect nodes or ports (any-to-any, channel-aware)",
		Long: "Connect a node or port to another. Either side may be a node (id, #serial, name or\n" +
			"description), \"node:port\" (port name or channel), or a port id. Channels are matched by\n" +
			"name; mono fans out to every input and multichannel folds into a mono input.",
		Example: `pipefire link Firefox "Music Bus"
pipefire link "Built-in Audio Analog Stereo:FL" 141
pipefire link alsa_input.usb-mic.mono-fallback OBS --dry-run`,
		Args:              cobra.ExactArgs(2),
		ValidArgsFunction: a.completeNodes,
		RunE: func(cmd *cobra.Command, args []string) error {
			g, err := a.graph(cmd)
			if err != nil {
				return err
			}
			src, err := resolveEndpoint(g, args[0], "out")
			if err != nil {
				return err
			}
			dst, err := resolveEndpoint(g, args[1], "in")
			if err != nil {
				return err
			}
			pairs, err := planLinks(g, src, dst)
			if err != nil {
				return err
			}
			var actions []state.Action
			for _, p := range pairs {
				if g.LinkBetween(p[0].ID, p[1].ID) != nil {
					continue
				}
				o, i := p[0].ID, p[1].ID
				actions = append(actions, state.Action{
					Desc: "link " + portLabel(g, p[0]) + " → " + portLabel(g, p[1]),
					Cmd:  fmt.Sprintf("pw-link %d %d", o, i),
					Run:  func(ctx contextT) error { return a.B.Link(ctx, o, i) },
				})
			}
			return a.apply(cmd, "link", g, dry, actions)
		},
	}
	c.Flags().BoolVarP(&dry, "dry-run", "n", false, "print the plan without changing anything")
	return c
}

func (a *App) unlinkCmd() *cobra.Command {
	var dry bool
	var ids []int
	c := &cobra.Command{
		Use:   "unlink [<source> [<destination>]]",
		Short: "Remove links between nodes or ports, or by link id",
		Long: "With two arguments, removes every link from source to destination. With one argument,\n" +
			"removes every link touching that node or port. --id removes links by id.",
		Example: `pipefire unlink Firefox "Built-in Audio"
pipefire unlink "Music Bus"
pipefire unlink --id 202 --id 203`,
		Args:              cobra.MaximumNArgs(2),
		ValidArgsFunction: a.completeNodes,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 && len(ids) == 0 {
				return fmt.Errorf("give a node, two nodes, or --id")
			}
			g, err := a.graph(cmd)
			if err != nil {
				return err
			}
			var targets []*pw.Link
			for _, id := range ids {
				found := false
				for _, l := range g.Links {
					if l.ID == id {
						targets = append(targets, l)
						found = true
					}
				}
				if !found {
					return &pw.NotFoundError{Kind: "link", Query: strconv.Itoa(id)}
				}
			}
			if len(args) > 0 {
				match := func(e endpoint, node, port int) bool {
					if e.port != nil {
						return e.port.ID == port
					}
					return e.node.ID == node
				}
				if len(args) == 1 {
					e, err := resolveEndpoint(g, args[0], "out")
					if err != nil {
						if e, err = resolveEndpoint(g, args[0], "in"); err != nil {
							return err
						}
					}
					for _, l := range g.Links {
						if match(e, l.OutNode, l.OutPort) || match(e, l.InNode, l.InPort) {
							targets = append(targets, l)
						}
					}
				} else {
					src, err := resolveEndpoint(g, args[0], "out")
					if err != nil {
						return err
					}
					dst, err := resolveEndpoint(g, args[1], "in")
					if err != nil {
						return err
					}
					for _, l := range g.Links {
						if match(src, l.OutNode, l.OutPort) && match(dst, l.InNode, l.InPort) {
							targets = append(targets, l)
						}
					}
				}
			}
			var actions []state.Action
			seen := map[int]bool{}
			for _, l := range targets {
				if seen[l.ID] {
					continue
				}
				seen[l.ID] = true
				id := l.ID
				desc := fmt.Sprintf("unlink %d", id)
				if op, ip := g.Port(l.OutPort), g.Port(l.InPort); op != nil && ip != nil {
					desc = "unlink " + portLabel(g, op) + " → " + portLabel(g, ip)
				}
				actions = append(actions, state.Action{
					Desc: desc,
					Cmd:  fmt.Sprintf("pw-link -d %d", id),
					Run:  func(ctx contextT) error { return a.B.Unlink(ctx, id) },
				})
			}
			return a.apply(cmd, "unlink", g, dry, actions)
		},
	}
	c.Flags().BoolVarP(&dry, "dry-run", "n", false, "print the plan without changing anything")
	c.Flags().IntSliceVar(&ids, "id", nil, "link id to remove (repeatable)")
	return c
}

// ---------------------------------------------------------------- mixer

// parseVolume parses "50%", "0.5", "+5%", "-10%" relative to cur.
func parseVolume(s string, cur float64) (float64, error) {
	s = strings.TrimSpace(s)
	rel := 0
	switch {
	case strings.HasPrefix(s, "+"):
		rel, s = 1, s[1:]
	case strings.HasPrefix(s, "-"):
		rel, s = -1, s[1:]
	case strings.HasSuffix(s, "+"): // wpctl style: 5%+
		rel, s = 1, s[:len(s)-1]
	case strings.HasSuffix(s, "-"): // wpctl style: 5%- (no flag clash)
		rel, s = -1, s[:len(s)-1]
	}
	pct := strings.HasSuffix(s, "%")
	s = strings.TrimSuffix(s, "%")
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("bad volume %q: use 50%%, 0.5, +5%% or 5%%-", s)
	}
	if pct {
		v /= 100
	}
	switch rel {
	case 1:
		v = cur + v
	case -1:
		v = cur - v
	}
	if v < 0 {
		v = 0
	}
	if v > 1.5 {
		return 0, &pw.Diagnosis{Summary: fmt.Sprintf("volume %.0f%% is above the 150%% safety limit", v*100), Hint: "Values above 100% amplify digitally and can clip."}
	}
	return v, nil
}

func (a *App) volumeCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "volume <node> [level]",
		Aliases: []string{"vol"},
		Short:   "Show or set a node volume (50%, 0.5, +5%, 5%-)",
		Long: "Levels: 50%, 0.5, +5% / 5%+ (up), 5%- or -- -5% (down; a bare -5% looks like a flag).\n" +
			"Volume and mute are instantly reversible, so they do not take snapshots.",
		Example: `pipefire volume Firefox
pipefire volume @sink 40%
pipefire vol "Built-in Audio Analog Stereo" +5%
pipefire vol @sink 5%-`,
		Args:              cobra.RangeArgs(1, 2),
		ValidArgsFunction: a.completeNodes,
		RunE: func(cmd *cobra.Command, args []string) error {
			g, err := a.graph(cmd)
			if err != nil {
				return err
			}
			n, err := findNodeAlias(g, args[0])
			if err != nil {
				return err
			}
			if !n.HasVolume {
				return &pw.Diagnosis{Summary: n.Label() + " has no volume control", Hint: "Pick a sink, source or stream."}
			}
			if len(args) == 1 {
				if a.JSON {
					return a.emitJSON(map[string]any{"id": n.ID, "name": n.Name, "volume": n.Volume, "mute": n.Mute})
				}
				a.printf("%s  %s %s\n", n.Label(), ui.Bar(n.Volume, 20), ui.Pct(n.Volume))
				return nil
			}
			v, err := parseVolume(args[1], n.Volume)
			if err != nil {
				return err
			}
			ctx, cancel := a.ctx(cmd.Context())
			defer cancel()
			if err := a.B.SetVolume(ctx, n.ID, v); err != nil {
				return err
			}
			if a.JSON {
				return a.emitJSON(map[string]any{"id": n.ID, "volume": v})
			}
			a.printf("%s %s  %s %s\n", ui.Glyph(ui.OK), n.Label(), ui.Bar(v, 20), ui.Pct(v))
			return nil
		},
	}
}

// findNodeAlias accepts @sink / @source for the current defaults.
func findNodeAlias(g *pw.Graph, q string) (*pw.Node, error) {
	switch q {
	case "@sink", "@DEFAULT_SINK@", "@DEFAULT_AUDIO_SINK@":
		if n := g.DefaultNode("default.audio.sink"); n != nil {
			return n, nil
		}
		return nil, &pw.Diagnosis{Summary: "no default sink", Fix: "pipefire doctor"}
	case "@source", "@DEFAULT_SOURCE@", "@DEFAULT_AUDIO_SOURCE@":
		if n := g.DefaultNode("default.audio.source"); n != nil {
			return n, nil
		}
		return nil, &pw.Diagnosis{Summary: "no default source", Fix: "pipefire doctor"}
	}
	return g.FindNode(q)
}

func (a *App) muteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "mute <node> [on|off|toggle]",
		Short: "Mute, unmute or toggle a node (default: toggle)",
		Example: `pipefire mute @sink
pipefire mute Firefox on`,
		Args:              cobra.RangeArgs(1, 2),
		ValidArgsFunction: a.completeNodes,
		RunE: func(cmd *cobra.Command, args []string) error {
			g, err := a.graph(cmd)
			if err != nil {
				return err
			}
			n, err := findNodeAlias(g, args[0])
			if err != nil {
				return err
			}
			want := !n.Mute
			if len(args) == 2 {
				switch strings.ToLower(args[1]) {
				case "on", "1", "yes", "true":
					want = true
				case "off", "0", "no", "false":
					want = false
				case "toggle":
				default:
					return fmt.Errorf("mute state must be on, off or toggle")
				}
			}
			ctx, cancel := a.ctx(cmd.Context())
			defer cancel()
			if err := a.B.SetMute(ctx, n.ID, want); err != nil {
				return err
			}
			if a.JSON {
				return a.emitJSON(map[string]any{"id": n.ID, "mute": want})
			}
			word := "unmuted"
			if want {
				word = "muted"
			}
			a.printf("%s %s %s\n", ui.Glyph(ui.OK), n.Label(), word)
			return nil
		},
	}
}

func (a *App) defaultCmd() *cobra.Command {
	var dry bool
	c := &cobra.Command{
		Use:               "default <node>",
		Short:             "Make a sink or source the default (snapshot first)",
		Example:           `pipefire default "Test Headphones"`,
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.completeNodes,
		RunE: func(cmd *cobra.Command, args []string) error {
			g, err := a.graph(cmd)
			if err != nil {
				return err
			}
			n, err := g.FindNode(args[0])
			if err != nil {
				return err
			}
			if !n.IsAudioDevice() && !strings.HasPrefix(n.MediaClass, "Video/Source") {
				return &pw.Diagnosis{Summary: n.Label() + " is a " + n.Kind() + ", not a sink or source", Fix: "pipefire graph --class sink"}
			}
			id := n.ID
			return a.apply(cmd, "set default", g, dry, []state.Action{{
				Desc: "make " + n.Label() + " the default " + n.Kind(),
				Cmd:  fmt.Sprintf("wpctl set-default %d", id),
				Run:  func(ctx contextT) error { return a.B.SetDefault(ctx, id) },
			}})
		},
	}
	c.Flags().BoolVarP(&dry, "dry-run", "n", false, "print the plan without changing anything")
	return c
}

// ---------------------------------------------------------------- clock

func (a *App) clockCmd() *cobra.Command {
	var rate, quantum int
	var reset, dry bool
	c := &cobra.Command{
		Use:   "clock",
		Short: "Show or force the graph sample rate and quantum, live",
		Long: "Without flags, shows the clock. --rate/--quantum pin clock.force-rate / clock.force-quantum\n" +
			"through the settings metadata; streams keep playing. --reset returns control to the graph.",
		Example: `pipefire clock
pipefire clock --quantum 256
pipefire clock --rate 96000 --quantum 512
pipefire clock --reset`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			g, err := a.graph(cmd)
			if err != nil {
				return err
			}
			if rate == 0 && quantum == 0 && !reset {
				fr, _ := g.Meta("settings", "clock.force-rate")
				fq, _ := g.Meta("settings", "clock.force-quantum")
				ar, _ := g.Meta("settings", "clock.allowed-rates")
				if a.JSON {
					return a.emitJSON(map[string]any{"rate": g.Core.Rate, "quantum": g.Core.Quantum, "min_quantum": g.Core.MinQuant,
						"max_quantum": g.Core.MaxQuant, "force_rate": fr, "force_quantum": fq, "allowed_rates": ar})
				}
				ui.Section(a.Out, "Clock")
				ui.KV(a.Out, [][2]string{
					{"Rate", fmt.Sprintf("%d Hz", g.Core.Rate)},
					{"Quantum", fmt.Sprintf("%d (min %d / max %d) ≈ %.1f ms", g.Core.Quantum, g.Core.MinQuant, g.Core.MaxQuant, latencyMs(g.Core.Quantum, g.Core.Rate))},
					{"Allowed rates", orDash(ar)},
					{"Forced rate", forced(fr)},
					{"Forced quantum", forced(fq)},
				})
				return nil
			}
			set := map[string]int{}
			if reset {
				set["clock.force-rate"], set["clock.force-quantum"] = 0, 0
			}
			if rate != 0 {
				if rate < 8000 || rate > 768000 {
					return fmt.Errorf("rate %d out of range 8000..768000", rate)
				}
				set["clock.force-rate"] = rate
			}
			if quantum != 0 {
				if quantum < 16 || quantum > 8192 || quantum&(quantum-1) != 0 {
					return &pw.Diagnosis{Summary: fmt.Sprintf("quantum %d is invalid", quantum), Hint: "Use a power of two between 16 and 8192."}
				}
				set["clock.force-quantum"] = quantum
			}
			var actions []state.Action
			for _, k := range state.SettingsKeys {
				v, ok := set[k]
				if !ok {
					continue
				}
				if cur, _ := g.Meta("settings", k); cur == strconv.Itoa(v) {
					continue
				}
				k, vs := k, strconv.Itoa(v)
				actions = append(actions, state.Action{
					Desc: fmt.Sprintf("set %s = %s", k, vs),
					Cmd:  fmt.Sprintf("pw-metadata -n settings 0 %s %s", k, vs),
					Run:  func(ctx contextT) error { return a.B.SetMetadata(ctx, "settings", 0, k, vs, "") },
				})
			}
			return a.apply(cmd, "clock", g, dry, actions)
		},
	}
	c.Flags().IntVarP(&rate, "rate", "r", 0, "force sample rate in Hz")
	c.Flags().IntVarP(&quantum, "quantum", "q", 0, "force quantum (buffer size, power of two)")
	c.Flags().BoolVar(&reset, "reset", false, "clear forced rate and quantum")
	c.Flags().BoolVarP(&dry, "dry-run", "n", false, "print the plan without changing anything")
	return c
}

func latencyMs(q, r int) float64 {
	if r == 0 {
		return 0
	}
	return float64(q) / float64(r) * 1000
}

func orDash(s string) string {
	if s == "" {
		return ui.S.Muted.Render("—")
	}
	return s
}

func forced(s string) string {
	if s == "" || s == "0" {
		return ui.S.Muted.Render("no (follows the graph)")
	}
	return ui.S.Silver.Bold(true).Render(s)
}
