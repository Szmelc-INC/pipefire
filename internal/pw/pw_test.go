package pw

import (
	"context"
	"errors"
	"math"
	"os"
	"strings"
	"testing"
)

func loadFixture(t *testing.T) *Graph {
	t.Helper()
	b, err := os.ReadFile("../../testdata/dump.json")
	if err != nil {
		t.Fatal(err)
	}
	g, err := ParseDump(b)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestParseDump(t *testing.T) {
	g := loadFixture(t)
	if g.Core.Version != "1.6.12" || g.Core.Rate != 48000 || g.Core.Quantum != 1024 {
		t.Fatalf("core: %+v", g.Core)
	}
	if len(g.Nodes) != 7 || len(g.Ports) != 11 || len(g.Links) != 3 || len(g.Devices) != 2 {
		t.Fatalf("counts nodes=%d ports=%d links=%d devices=%d", len(g.Nodes), len(g.Ports), len(g.Links), len(g.Devices))
	}
	sink := g.Node(40)
	if sink == nil || sink.Kind() != "sink" || !sink.Mute || !sink.HasVolume {
		t.Fatalf("sink: %+v", sink)
	}
	if math.Abs(sink.Volume-0.5) > 1e-9 {
		t.Fatalf("cubic volume = %v, want 0.5", sink.Volume)
	}
	if ff := g.Node(60); ff.Serial != 6000 || ff.Kind() != "playback" || ff.Label() != "Firefox" {
		t.Fatalf("firefox: %+v", ff)
	}
	if v := g.Node(70); !v.Virtual || !v.Managed {
		t.Fatalf("virtual: %+v", v)
	}
	if e := g.Node(80); e.State != "error" || e.Error == "" {
		t.Fatalf("error node: %+v", e)
	}
	if g.DefaultNode("default.audio.sink") != sink {
		t.Fatal("default sink not resolved")
	}
	if v, _ := g.Meta("settings", "clock.force-quantum"); v != "256" {
		t.Fatalf("force-quantum=%q", v)
	}
	bt := g.Device(31)
	if bt.Profile == nil || bt.Profile.Name != "headset-head-unit" || len(bt.Profiles) != 3 {
		t.Fatalf("bt: %+v", bt)
	}
	if p := g.Port(103); !p.Monitor || p.Direction != "out" {
		t.Fatalf("monitor port: %+v", p)
	}
	if g.ClientByApp("wireplumber") == nil {
		t.Fatal("wireplumber client missing")
	}
}

func TestFindNode(t *testing.T) {
	g := loadFixture(t)
	cases := map[string]int{
		"40":                               40,
		"#6000":                            60,
		"Firefox":                          60,
		"music":                            70,
		"broken":                           80,
		"bluez_output.AA_BB_CC_DD_EE_FF.1": 50,
	}
	for q, want := range cases {
		n, err := g.FindNode(q)
		if err != nil || n.ID != want {
			t.Errorf("FindNode(%q) = %v, %v; want %d", q, n, err, want)
		}
	}
	var amb *AmbiguousError
	if _, err := g.FindNode("built-in"); !errors.As(err, &amb) {
		t.Errorf("want ambiguity, got %v", err)
	}
	var nf *NotFoundError
	if _, err := g.FindNode("nope"); !errors.As(err, &nf) {
		t.Errorf("want not found, got %v", err)
	}
	if _, err := g.FindNode("999"); !errors.As(err, &nf) {
		t.Errorf("want not found for id, got %v", err)
	}
}

func TestFindPortAndProfile(t *testing.T) {
	g := loadFixture(t)
	p, err := g.FindPort("Firefox:FR", "out")
	if err != nil || p.ID != 132 {
		t.Fatalf("port = %v, %v", p, err)
	}
	if _, err := g.FindPort("Firefox:FR", "in"); err == nil {
		t.Fatal("wrong direction should fail")
	}
	d, err := g.FindDevice("headphones")
	if err != nil || d.ID != 31 {
		t.Fatalf("device %v %v", d, err)
	}
	pr, err := d.FindProfile("a2dp-sink")
	if err != nil || pr.Index != 1 {
		t.Fatalf("profile %v %v", pr, err)
	}
	best := BestProfile(d, func(p Profile) bool { return strings.HasPrefix(p.Name, "a2dp") })
	if best == nil || best.Index != 1 {
		t.Fatalf("best %v", best)
	}
}

func TestBackendCommands(t *testing.T) {
	f := NewFakeRunner()
	b := New(f)
	ctx := context.Background()
	_ = b.Link(ctx, 131, 141)
	_ = b.Unlink(ctx, 200)
	_ = b.SetMetadata(ctx, "settings", 0, "clock.force-quantum", "0", "")
	_ = b.DeleteMetadata(ctx, "default", 0, "default.configured.audio.sink")
	_ = b.SetMute(ctx, 40, false)
	_ = b.SetVolume(ctx, 40, 0.75)
	_ = b.SetProfile(ctx, 31, 1)
	want := []string{
		"pw-link 131 141",
		"pw-link -d 200",
		"pw-metadata -n settings 0 clock.force-quantum 0",
		"pw-metadata -n default -d 0 default.configured.audio.sink",
		"wpctl set-mute 40 0",
		"wpctl set-volume 40 0.750",
		"wpctl set-profile 31 1",
	}
	if strings.Join(f.Calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s", strings.Join(f.Calls, "\n"))
	}
}

func TestParseTop(t *testing.T) {
	out := `S   ID  QUANT   RATE    WAIT    BUSY   W/Q   B/Q  ERR FORMAT           NAME
C   29      0      0    ---     ---   ---   ---     0                  Dummy-Driver
S   ID  QUANT   RATE    WAIT    BUSY   W/Q   B/Q  ERR FORMAT           NAME
I   29      0      0   0.0us   0.0us  ???   ???     0                  Dummy-Driver
R   59   1024  48000  56.1us   1.6us  0.00  0.00    0    S16LE 1 48000 alsa_input.usb-mic.mono-fallback
R  158   1200  48000  13.4us  11.1us  0.01  0.02    3    S16LE 1 48000  + OBS
R   79      0      0   0.0us   0.0us  ???   ???     0   BGRA 1920x1080 xdg-desktop-portal
`
	rows := ParseTop([]byte(out))
	if len(rows) != 4 {
		t.Fatalf("rows=%d %+v", len(rows), rows)
	}
	if rows[1].Name != "alsa_input.usb-mic.mono-fallback" || rows[1].Quantum != 1024 || rows[1].Format != "S16LE 1 48000" {
		t.Fatalf("driver row %+v", rows[1])
	}
	if !rows[2].Follower || rows[2].Name != "OBS" || rows[2].Errors != 3 || rows[2].BusyQ != 0.02 {
		t.Fatalf("follower row %+v", rows[2])
	}
	if rows[3].Name != "xdg-desktop-portal" || rows[3].Format != "BGRA 1920x1080" {
		t.Fatalf("video row %+v", rows[3])
	}
}

func TestTranslate(t *testing.T) {
	cases := []struct {
		err  error
		want string
		fix  string
	}{
		{&ToolError{Tool: "pw-dump", Stderr: "can't connect: Host is down"}, "not reachable", "pipefire restart"},
		{&ToolError{Tool: "pw-link", Stderr: "failed to link ports: File exists"}, "already exists", ""},
		{&ToolError{Tool: "pw-link", Stderr: "Stale file handle"}, "disappeared", "pipefire graph"},
		{&ToolError{Tool: "wpctl", Err: ErrToolMissing}, "not installed", ""},
		{context.DeadlineExceeded, "did not answer", "pipefire restart"},
		{&NotFoundError{Kind: "device", Query: "x"}, "no device", "pipefire device list"},
	}
	for _, c := range cases {
		d := Translate(c.err)
		if !strings.Contains(d.Summary, c.want) {
			t.Errorf("Translate(%v).Summary = %q, want contains %q", c.err, d.Summary, c.want)
		}
		if c.fix != "" && d.Fix != c.fix {
			t.Errorf("Translate(%v).Fix = %q, want %q", c.err, d.Fix, c.fix)
		}
	}
	if Translate(nil) != nil {
		t.Error("nil error must translate to nil")
	}
}

func TestGracefulMissingTool(t *testing.T) {
	f := NewFakeRunner()
	f.Missing[ToolDump] = true
	b := New(f)
	if _, err := b.Dump(context.Background()); !errors.Is(err, ErrToolMissing) {
		t.Fatalf("want ErrToolMissing, got %v", err)
	}
	if b.Capabilities()[ToolDump] {
		t.Fatal("capability should be false")
	}
}
