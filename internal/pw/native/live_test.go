//go:build livecheck

// Read-only parity check against the user's live graph: the native dump must
// describe the same graph as pw-dump. It only binds objects and enumerates
// params; it never changes anything. Not part of `make test`:
//
//	go test -tags livecheck -run TestLiveParity -v ./internal/pw/native/
package native

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/Szmelc-INC/pipefire/internal/pw"
)

func summary(g *pw.Graph) map[string]string {
	out := map[string]string{}
	add := func(k string, v ...any) { out[k] = fmt.Sprint(v...) }
	add("core", g.Core.Name, "|", g.Core.Version, "|", g.Core.Rate, "|", g.Core.Quantum, "|", g.Core.DaemonPID)
	for _, n := range g.Nodes {
		vol := ""
		if n.HasVolume {
			vol = fmt.Sprintf("%.3f/%v", math.Round(n.Volume*1000)/1000, n.Mute)
		}
		add(fmt.Sprint("node ", n.ID), n.Serial, "|", n.Name, "|", n.MediaClass, "|", n.State, "|", n.DeviceID, "|", vol, "|", n.Error, "|", len(n.Props))
	}
	for _, p := range g.Ports {
		add(fmt.Sprint("port ", p.ID), p.Serial, "|", p.NodeID, "|", p.Name, "|", p.Direction, "|", p.Channel, "|", p.Monitor, "|", p.Physical)
	}
	for _, l := range g.Links {
		add(fmt.Sprint("link ", l.ID), l.Serial, "|", l.OutNode, ":", l.OutPort, ">", l.InNode, ":", l.InPort, "|", l.State)
	}
	for _, d := range g.Devices {
		prof := ""
		if d.Profile != nil {
			prof = fmt.Sprint(*d.Profile)
		}
		add(fmt.Sprint("device ", d.ID), d.Serial, "|", d.Name, "|", d.API, "|", prof, "|", d.Profiles)
	}
	for _, c := range g.Clients {
		if c.Binary == "pw-dump" {
			continue // pw-dump's own connection exists only while it runs
		}
		add(fmt.Sprint("client ", c.ID), c.AppName, "|", c.Binary, "|", c.PID)
	}
	for _, m := range g.Modules {
		add(fmt.Sprint("module ", m.ID), m.Name)
	}
	for name, es := range g.Metadata {
		for _, e := range es {
			v := e.Value
			var x any
			if json.Unmarshal([]byte(v), &x) == nil {
				b, _ := json.Marshal(x)
				v = string(b)
			}
			add(fmt.Sprint("meta ", name, " ", e.Subject, " ", e.Key), e.Type, "|", v)
		}
	}
	return out
}

// TestLiveVolumePlan checks, read-only, where volume and mute changes would
// go: every device node must resolve to a device Route (as WirePlumber's
// mixer-api does) whose volume is the volume the dump shows. Nothing is set.
func TestLiveVolumePlan(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d := &Driver{}
	defer d.Close()
	g, err := d.Dump(ctx)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, n := range g.Nodes {
		if !n.HasVolume {
			continue
		}
		p, err := d.planMix(ctx, d.c, n.ID)
		if err != nil {
			t.Errorf("node %d %s: %v", n.ID, n.Name, err)
			continue
		}
		_, device := n.Props["card.profile.device"]
		if device && n.Props["device.id"] != "" && !p.viaRoute() {
			t.Errorf("node %d %s is a device node but no Route matched", n.ID, n.Name)
		}
		var sum float64
		vols := p.current.Prop(PropChannelVolumes).(Array).Items
		for _, v := range vols {
			sum += float64(v.(Float))
		}
		got := math.Cbrt(sum / float64(len(vols)))
		// WirePlumber's own reading (mixer-api) is the oracle: the plan must
		// pick the same control wpctl reads.
		out, err := exec.Command("wpctl", "get-volume", strconv.Itoa(n.ID)).Output()
		if err != nil {
			t.Fatalf("wpctl get-volume %d: %v", n.ID, err)
		}
		var want float64
		if _, err := fmt.Sscanf(string(out), "Volume: %f", &want); err != nil {
			t.Fatalf("wpctl output %q", out)
		}
		if math.Abs(got-want) > 0.01 {
			t.Errorf("node %d %s: plan volume %.3f, wpctl %.3f (route=%v)", n.ID, n.Name, got, want, p.viaRoute())
		}
		t.Logf("node %d %-40.40s route=%-5v index=%d device=%d channels=%d volume=%.3f",
			n.ID, n.Name, p.viaRoute(), p.routeIndex, p.routeDevice, p.channels, got)
		p.release(d.c)
		checked++
	}
	if checked == 0 {
		t.Skip("no node with a volume control")
	}
}

// TestLiveKeys checks that ESTALE recovery can work on the real registry:
// every node, port, link and device global gets a unique name key.
func TestLiveKeys(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d := &Driver{}
	defer d.Close()
	if _, err := d.Dump(ctx); err != nil {
		t.Fatal(err)
	}
	globals := d.c.Globals()
	keys := keyIndex(globals)
	usable := unique(keys)
	counts, ambiguous := map[string]int{}, map[string]int{}
	for _, g := range globals {
		switch g.Type {
		case IfaceNode, IfacePort, IfaceLink, IfaceDevice:
		default:
			continue
		}
		counts[shortType(g.Type)]++
		// The registry must carry the props the key is built from.
		if keys[g.ID] == "" {
			t.Errorf("%s %d has no name key (props %v)", shortType(g.Type), g.ID, sortedKeys(g.Props))
		} else if usable[g.ID] == "" {
			ambiguous[shortType(g.Type)]++ // shared name: never re-resolved, ESTALE instead
		}
		if s := d.seen[g.ID]; s.key != usable[g.ID] {
			t.Errorf("%s %d: seen key %q, want %q", shortType(g.Type), g.ID, s.key, usable[g.ID])
		}
	}
	t.Logf("objects %v; ambiguous names (refused instead of re-resolved) %v", counts, ambiguous)
}

func TestLiveParity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d := &Driver{}
	defer d.Close()
	gn, err := d.Dump(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gt, err := pw.Tools{R: pw.ExecRunner{}}.Dump(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, path := d.Status()
	t.Logf("native via %s: %d nodes %d ports %d links %d devices; pw-dump: %d/%d/%d/%d", path,
		len(gn.Nodes), len(gn.Ports), len(gn.Links), len(gn.Devices),
		len(gt.Nodes), len(gt.Ports), len(gt.Links), len(gt.Devices))
	sn, st := summary(gn), summary(gt)
	var keys []string
	for k := range st {
		keys = append(keys, k)
	}
	for k := range sn {
		if _, ok := st[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	diffs := 0
	for _, k := range keys {
		if sn[k] != st[k] {
			diffs++
			t.Errorf("%s\n  native:  %q\n  pw-dump: %q", k, sn[k], st[k])
		}
	}
	t.Logf("%d keys compared, %d differ", len(keys), diffs)
}
