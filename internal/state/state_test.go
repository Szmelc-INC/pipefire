package state

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Szmelc-INC/pipefire/internal/pw"
)

func fixtureJSON(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("../../testdata/dump.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// withExtraLink returns the fixture plus a link Firefox:FL -> Music Bus:FL.
func withExtraLink(t *testing.T) []byte {
	var objs []any
	if err := json.Unmarshal(fixtureJSON(t), &objs); err != nil {
		t.Fatal(err)
	}
	objs = append(objs, map[string]any{
		"id": 210, "type": "PipeWire:Interface:Link",
		"info": map[string]any{"output-node-id": 60, "output-port-id": 131, "input-node-id": 70, "input-port-id": 141, "state": "active", "props": map[string]any{"object.serial": 9100}},
	})
	b, _ := json.Marshal(objs)
	return b
}

func parse(t *testing.T, b []byte) *pw.Graph {
	g, err := pw.ParseDump(b)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func xdg(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "c"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "s"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "k"))
}

func TestCaptureUsesNames(t *testing.T) {
	g := parse(t, fixtureJSON(t))
	s := Capture(g, "unit test", time.Unix(0, 0))
	if len(s.Links) != 3 {
		t.Fatalf("links %d", len(s.Links))
	}
	if s.Links[0].OutNode == "" || strings.ContainsAny(s.Links[0].OutPort, "0123456789") && s.Links[0].OutPort == "131" {
		t.Fatalf("links must be name-based: %+v", s.Links[0])
	}
	if s.Settings["clock.force-quantum"] != "256" {
		t.Fatalf("settings %+v", s.Settings)
	}
	if s.Profiles["bluez_card.AA_BB_CC_DD_EE_FF"] != "headset-head-unit" {
		t.Fatalf("profiles %+v", s.Profiles)
	}
	if lv := s.Levels["alsa_output.pci-0000_00_1f.3.analog-stereo"]; !lv.Mute || lv.Volume != 0.5 {
		t.Fatalf("levels %+v", s.Levels)
	}
	if !strings.HasSuffix(s.ID, "-unit-test") {
		t.Fatalf("id %q", s.ID)
	}
}

func TestRestorePlan(t *testing.T) {
	snap := Capture(parse(t, fixtureJSON(t)), "before", time.Now())
	now := parse(t, withExtraLink(t))
	// Drift: unmute the sink, clear the forced quantum, drop a link.
	now.Node(40).Mute = false
	now.Metadata["settings"][3].Value = "0"
	now.Links = now.Links[1:]
	f := pw.NewFakeRunner()
	actions, _ := RestorePlan(snap, now, pw.New(f))
	var cmds []string
	for _, a := range actions {
		cmds = append(cmds, a.Cmd)
	}
	got := strings.Join(cmds, "\n")
	for _, want := range []string{
		"pw-link 131 101",
		"pw-link -d 210",
		"pw-metadata -n settings 0 clock.force-quantum 256",
		"wpctl set-mute 40 1",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("plan missing %q:\n%s", want, got)
		}
	}
	if len(f.Calls) != 0 {
		t.Fatal("planning must not run anything")
	}
}

func TestMutatorDryRunRunsNothing(t *testing.T) {
	xdg(t)
	f := pw.NewFakeRunner()
	b := pw.New(f)
	g := parse(t, fixtureJSON(t))
	ran := false
	m := Mutator{B: b, Store: DefaultStore(10), DryRun: true}
	res, err := m.Apply(context.Background(), "x", g, []Action{{Desc: "a", Run: func(context.Context) error { ran = true; return nil }}})
	if err != nil || ran || res.SnapshotID != "" || len(f.Calls) != 0 {
		t.Fatalf("dry run did something: %+v %v ran=%v calls=%v", res, err, ran, f.Calls)
	}
}

func TestMutatorRollsBackOnFailure(t *testing.T) {
	xdg(t)
	f := pw.NewFakeRunner()
	f.On("pw-dump", string(withExtraLink(t)))
	b := pw.New(f)
	g := parse(t, fixtureJSON(t))
	m := Mutator{B: b, Store: DefaultStore(10)}
	actions := []Action{
		{Desc: "link", Run: func(ctx context.Context) error { return b.Link(ctx, 131, 141) }},
		{Desc: "boom", Run: func(context.Context) error { return errors.New("Invalid argument") }},
	}
	res, err := m.Apply(context.Background(), "link test", g, actions)
	if err == nil {
		t.Fatal("want error")
	}
	if res.SnapshotID == "" || res.Failed != "boom" || !res.RolledBack {
		t.Fatalf("result %+v", res)
	}
	if len(f.CallsWithPrefix("pw-link -d 210")) != 1 {
		t.Fatalf("rollback did not remove the new link: %v", f.Calls)
	}
	list, _ := m.Store.List()
	if len(list) != 1 || list[0].Reason != "link test" {
		t.Fatalf("snapshot not stored: %+v", list)
	}
}

func TestStoreLoadAndPrune(t *testing.T) {
	xdg(t)
	st := DefaultStore(0)
	g := parse(t, fixtureJSON(t))
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 4; i++ {
		if _, err := st.Save(Capture(g, "n", base.Add(time.Duration(i)*time.Second))); err != nil {
			t.Fatal(err)
		}
	}
	latest, err := st.Load("latest")
	if err != nil || !latest.Time.Equal(base.Add(3*time.Second)) {
		t.Fatalf("latest %v %v", latest, err)
	}
	if _, err := st.Load("2026"); err == nil {
		t.Fatal("ambiguous prefix should fail")
	}
	n, err := st.Prune(2)
	if err != nil || n != 2 {
		t.Fatalf("prune %d %v", n, err)
	}
	list, _ := st.List()
	if len(list) != 2 {
		t.Fatalf("left %d", len(list))
	}
}
