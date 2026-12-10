// Package state captures, stores and restores snapshots of the parts of the
// PipeWire graph that PipeFire can change, and runs every mutation through a
// snapshot-first executor with automatic rollback.
//
// Snapshots identify objects by name (node.name + port.name, device.name),
// never by registry id: ids are reused by PipeWire, names survive restarts.
package state

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Szmelc-INC/pipefire/internal/paths"
	"github.com/Szmelc-INC/pipefire/internal/pw"
)

// SchemaVersion is bumped on incompatible snapshot format changes.
const SchemaVersion = 1

// LinkRef names a link by its endpoints.
type LinkRef struct {
	OutNode string `json:"out_node"`
	OutPort string `json:"out_port"`
	InNode  string `json:"in_node"`
	InPort  string `json:"in_port"`
}

func (l LinkRef) String() string {
	return fmt.Sprintf("%s:%s → %s:%s", l.OutNode, l.OutPort, l.InNode, l.InPort)
}

// Level is a node's volume and mute state.
type Level struct {
	Volume float64 `json:"volume"`
	Mute   bool    `json:"mute"`
}

// Snapshot is the restorable state at one point in time.
type Snapshot struct {
	Version  int               `json:"version"`
	ID       string            `json:"id"`
	Time     time.Time         `json:"time"`
	Reason   string            `json:"reason"`
	Nodes    map[string]int    `json:"nodes"` // node.name -> count present
	Links    []LinkRef         `json:"links"`
	Defaults map[string]string `json:"defaults"`
	Settings map[string]string `json:"settings"`
	Profiles map[string]string `json:"profiles"`
	Levels   map[string]Level  `json:"levels"`
}

// Restorable metadata keys.
var (
	DefaultKeys  = []string{"default.configured.audio.sink", "default.configured.audio.source", "default.configured.video.source"}
	SettingsKeys = []string{"clock.force-rate", "clock.force-quantum"}
)

// Capture records the restorable state of g.
func Capture(g *pw.Graph, reason string, now time.Time) *Snapshot {
	s := &Snapshot{
		Version:  SchemaVersion,
		ID:       now.UTC().Format("20060102T150405.000Z") + "-" + slug(reason),
		Time:     now.UTC(),
		Reason:   reason,
		Nodes:    map[string]int{},
		Defaults: map[string]string{},
		Settings: map[string]string{},
		Profiles: map[string]string{},
		Levels:   map[string]Level{},
	}
	for _, n := range g.Nodes {
		if n.Name != "" {
			s.Nodes[n.Name]++
		}
	}
	for _, l := range g.Links {
		if r, ok := refOf(g, l); ok {
			s.Links = append(s.Links, r)
		}
	}
	sort.Slice(s.Links, func(i, j int) bool { return s.Links[i].String() < s.Links[j].String() })
	for _, k := range DefaultKeys {
		if v, ok := g.Meta("default", k); ok {
			s.Defaults[k] = v
		}
	}
	for _, k := range SettingsKeys {
		if v, ok := g.Meta("settings", k); ok {
			s.Settings[k] = v
		}
	}
	for _, d := range g.Devices {
		if d.Profile != nil && d.Name != "" {
			s.Profiles[d.Name] = d.Profile.Name
		}
	}
	for _, n := range g.Nodes {
		if n.HasVolume && n.IsAudioDevice() && s.Nodes[n.Name] == 1 {
			s.Levels[n.Name] = Level{Volume: round3(n.Volume), Mute: n.Mute}
		}
	}
	return s
}

func refOf(g *pw.Graph, l *pw.Link) (LinkRef, bool) {
	on, op, in, ip := g.Node(l.OutNode), g.Port(l.OutPort), g.Node(l.InNode), g.Port(l.InPort)
	if on == nil || op == nil || in == nil || ip == nil {
		return LinkRef{}, false
	}
	return LinkRef{OutNode: on.Name, OutPort: op.Name, InNode: in.Name, InPort: ip.Name}, true
}

func round3(f float64) float64 { return math.Round(f*1000) / 1000 }

func slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
				b.WriteByte('-')
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 32 {
		out = out[:32]
	}
	if out == "" {
		out = "manual"
	}
	return out
}

// Store persists snapshots as JSON files.
type Store struct {
	Dir  string
	Keep int
}

// DefaultStore uses the XDG state directory.
func DefaultStore(keep int) Store { return Store{Dir: paths.SnapshotDir(), Keep: keep} }

// Entry is a stored snapshot summary.
type Entry struct {
	ID     string    `json:"id"`
	Time   time.Time `json:"time"`
	Reason string    `json:"reason"`
	Links  int       `json:"links"`
	Path   string    `json:"path"`
}

// Save writes the snapshot and prunes old ones.
func (s Store) Save(snap *Snapshot) (string, error) {
	b, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return "", err
	}
	p := filepath.Join(s.Dir, snap.ID+".json")
	if err := paths.WriteFile(p, append(b, '\n'), 0o644); err != nil {
		return "", err
	}
	if s.Keep > 0 {
		_, _ = s.Prune(s.Keep)
	}
	return p, nil
}

// List returns stored snapshots, newest first.
func (s Store) List() ([]Entry, error) {
	des, err := os.ReadDir(s.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Entry
	for _, de := range des {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		p := filepath.Join(s.Dir, de.Name())
		snap, err := readSnap(p)
		if err != nil {
			continue
		}
		out = append(out, Entry{ID: snap.ID, Time: snap.Time, Reason: snap.Reason, Links: len(snap.Links), Path: p})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

// Load returns a snapshot by id, unique id prefix, or "latest".
func (s Store) Load(id string) (*Snapshot, error) {
	list, err := s.List()
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("no snapshots stored in %s", s.Dir)
	}
	if id == "" || id == "latest" {
		return readSnap(list[0].Path)
	}
	var hit []Entry
	for _, e := range list {
		if e.ID == id {
			return readSnap(e.Path)
		}
		if strings.HasPrefix(e.ID, id) {
			hit = append(hit, e)
		}
	}
	switch len(hit) {
	case 0:
		return nil, &pw.NotFoundError{Kind: "snapshot", Query: id}
	case 1:
		return readSnap(hit[0].Path)
	}
	ids := make([]string, len(hit))
	for i, e := range hit {
		ids[i] = e.ID
	}
	return nil, &pw.AmbiguousError{Kind: "snapshot", Query: id, Candidates: ids}
}

// Prune keeps the newest keep snapshots and removes the rest.
func (s Store) Prune(keep int) (int, error) {
	list, err := s.List()
	if err != nil {
		return 0, err
	}
	n := 0
	for i, e := range list {
		if i < keep {
			continue
		}
		if err := paths.Guard(e.Path); err != nil {
			return n, err
		}
		if err := os.Remove(e.Path); err == nil {
			n++
		}
	}
	return n, nil
}

func readSnap(p string) (*Snapshot, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var s Snapshot
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	if s.Version != SchemaVersion {
		return nil, fmt.Errorf("%s: unsupported snapshot version %d", p, s.Version)
	}
	return &s, nil
}

// Action is one mutation step with a human-readable description and the
// equivalent shell command (for --dry-run and logs).
type Action struct {
	Desc string                          `json:"desc"`
	Cmd  string                          `json:"cmd"`
	Run  func(ctx context.Context) error `json:"-"`
}

// RestorePlan computes the actions that bring g back to snap.
//
// Links are restored conservatively: a missing link is re-created when both
// endpoints exist again, and a current link is removed only when both of its
// endpoint nodes already existed (uniquely named) at snapshot time. Links of
// streams that appeared later are left alone.
func RestorePlan(snap *Snapshot, g *pw.Graph, b *pw.Backend) (actions []Action, notes []string) {
	cur := map[string]int{}
	for _, n := range g.Nodes {
		cur[n.Name]++
	}
	uniqueNow := func(name string) *pw.Node {
		if cur[name] != 1 {
			return nil
		}
		return g.NodeByName(name)
	}
	portByName := func(n *pw.Node, name, dir string) *pw.Port {
		for _, p := range g.PortsOf(n.ID, dir) {
			if p.Name == name {
				return p
			}
		}
		return nil
	}

	want := map[LinkRef]bool{}
	for _, r := range snap.Links {
		want[r] = true
	}
	for _, r := range snap.Links {
		on, in := uniqueNow(r.OutNode), uniqueNow(r.InNode)
		if on == nil || in == nil {
			notes = append(notes, "skip link (endpoint missing or ambiguous now): "+r.String())
			continue
		}
		op, ip := portByName(on, r.OutPort, "out"), portByName(in, r.InPort, "in")
		if op == nil || ip == nil {
			notes = append(notes, "skip link (port missing now): "+r.String())
			continue
		}
		if g.LinkBetween(op.ID, ip.ID) != nil {
			continue
		}
		outID, inID := op.ID, ip.ID
		actions = append(actions, Action{
			Desc: "re-create link " + r.String(),
			Cmd:  fmt.Sprintf("pw-link %d %d", outID, inID),
			Run:  func(ctx context.Context) error { return b.Link(ctx, outID, inID) },
		})
	}
	for _, l := range g.Links {
		r, ok := refOf(g, l)
		if !ok || want[r] {
			continue
		}
		if snap.Nodes[r.OutNode] != 1 || snap.Nodes[r.InNode] != 1 || cur[r.OutNode] != 1 || cur[r.InNode] != 1 {
			continue
		}
		id := l.ID
		actions = append(actions, Action{
			Desc: "remove link added after snapshot " + r.String(),
			Cmd:  fmt.Sprintf("pw-link -d %d", id),
			Run:  func(ctx context.Context) error { return b.Unlink(ctx, id) },
		})
	}

	for _, k := range SettingsKeys {
		want, ok := snap.Settings[k]
		if !ok {
			continue
		}
		if have, _ := g.Meta("settings", k); have != want {
			k, v := k, want
			actions = append(actions, Action{
				Desc: fmt.Sprintf("set %s = %s", k, v),
				Cmd:  fmt.Sprintf("pw-metadata -n settings 0 %s %s", k, v),
				Run:  func(ctx context.Context) error { return b.SetMetadata(ctx, "settings", 0, k, v, "") },
			})
		}
	}
	for _, k := range DefaultKeys {
		want, ok := snap.Defaults[k]
		have, hasNow := g.Meta("default", k)
		k := k
		switch {
		case ok && have != want:
			v := want
			actions = append(actions, Action{
				Desc: fmt.Sprintf("restore %s", k),
				Cmd:  fmt.Sprintf("pw-metadata -n default 0 %s '%s' Spa:String:JSON", k, v),
				Run:  func(ctx context.Context) error { return b.SetMetadata(ctx, "default", 0, k, v, "Spa:String:JSON") },
			})
		case !ok && hasNow:
			actions = append(actions, Action{
				Desc: fmt.Sprintf("clear %s (unset at snapshot time)", k),
				Cmd:  fmt.Sprintf("pw-metadata -n default -d 0 %s", k),
				Run:  func(ctx context.Context) error { return b.DeleteMetadata(ctx, "default", 0, k) },
			})
		}
	}
	for _, d := range g.Devices {
		want, ok := snap.Profiles[d.Name]
		if !ok || d.Profile == nil || d.Profile.Name == want {
			continue
		}
		p, err := d.FindProfile(want)
		if err != nil {
			notes = append(notes, fmt.Sprintf("skip profile %q on %s: no longer offered", want, d.Name))
			continue
		}
		id, idx := d.ID, p.Index
		actions = append(actions, Action{
			Desc: fmt.Sprintf("switch %s to profile %s", d.Label(), want),
			Cmd:  fmt.Sprintf("wpctl set-profile %d %d", id, idx),
			Run:  func(ctx context.Context) error { return b.SetProfile(ctx, id, idx) },
		})
	}
	names := make([]string, 0, len(snap.Levels))
	for n := range snap.Levels {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		lv := snap.Levels[name]
		n := uniqueNow(name)
		if n == nil || !n.HasVolume {
			continue
		}
		id := n.ID
		if n.Mute != lv.Mute {
			m := lv.Mute
			actions = append(actions, Action{
				Desc: fmt.Sprintf("set mute=%t on %s", m, n.Label()),
				Cmd:  fmt.Sprintf("wpctl set-mute %d %d", id, b2i(m)),
				Run:  func(ctx context.Context) error { return b.SetMute(ctx, id, m) },
			})
		}
		if math.Abs(n.Volume-lv.Volume) > 0.005 {
			v := lv.Volume
			actions = append(actions, Action{
				Desc: fmt.Sprintf("set volume %.0f%% on %s", v*100, n.Label()),
				Cmd:  fmt.Sprintf("wpctl set-volume %d %.3f", id, v),
				Run:  func(ctx context.Context) error { return b.SetVolume(ctx, id, v) },
			})
		}
	}
	return actions, notes
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
