package native

import (
	"context"
	"errors"
	"math"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Szmelc-INC/pipefire/internal/pw"
)

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return c
}

func TestSocketCandidates(t *testing.T) {
	env := func(m map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	}
	cases := []struct {
		env  map[string]string
		want []string
	}{
		{map[string]string{"XDG_RUNTIME_DIR": "/run/user/1"},
			[]string{"/run/user/1/pipewire-0-manager", "/run/pipewire/pipewire-0-manager", "/run/user/1/pipewire-0", "/run/pipewire/pipewire-0"}},
		// A private daemon's runtime dir wins over XDG_RUNTIME_DIR, never both.
		{map[string]string{"XDG_RUNTIME_DIR": "/run/user/1", "PIPEWIRE_RUNTIME_DIR": "/tmp/pf"},
			[]string{"/tmp/pf/pipewire-0-manager", "/run/pipewire/pipewire-0-manager", "/tmp/pf/pipewire-0", "/run/pipewire/pipewire-0"}},
		{map[string]string{"PIPEWIRE_REMOTE": "/abs/sock"}, []string{"/abs/sock-manager", "/abs/sock"}},
		{map[string]string{"PIPEWIRE_REMOTE": `[ "a-manager", b ]`, "XDG_RUNTIME_DIR": "/r"},
			[]string{"/r/a-manager", "/run/pipewire/a-manager", "/r/b-manager", "/run/pipewire/b-manager", "/r/b", "/run/pipewire/b"}},
	}
	for _, c := range cases {
		got := SocketCandidates(env(c.env))
		if strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("%v:\n got  %v\n want %v", c.env, got, c.want)
		}
	}
}

func TestDumpFromFakeServer(t *testing.T) {
	s := newFakeServer(t)
	s.populate()
	d := s.driver()
	defer d.Close()
	g, err := d.Dump(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if g.Core.Rate != 48000 || g.Core.Quantum != 1024 || g.Core.Version != "1.6.0" {
		t.Errorf("core = %+v", g.Core)
	}
	sink := g.NodeByName("alsa_output.usb-dac")
	if sink == nil || sink.State != "running" || !sink.HasVolume || math.Abs(sink.Volume-0.5) > 1e-6 || sink.DeviceID != 10 {
		t.Fatalf("sink = %+v", sink)
	}
	if len(g.Ports) != 4 || len(g.Links) != 1 || g.Links[0].State != "active" || g.Links[0].OutPort != 22 {
		t.Errorf("ports=%d links=%+v", len(g.Ports), g.Links)
	}
	for _, p := range g.Ports {
		if (p.ID == 22 && p.Direction != "out") || (p.ID == 24 && p.Direction != "in") {
			t.Errorf("port %d direction %q", p.ID, p.Direction)
		}
	}
	if len(g.Devices) != 1 || g.Devices[0].Profile == nil || g.Devices[0].Profile.Name != "output:analog-stereo" ||
		len(g.Devices[0].Profiles) != 2 || g.Devices[0].Profiles[1].Available != "yes" || g.Devices[0].Profiles[1].Priority != 6500 {
		t.Errorf("device = %+v", g.Devices)
	}
	if name := g.DefaultNodeName("default.configured.audio.sink"); name != "alsa_output.usb-dac" {
		t.Errorf("default sink %q", name)
	}
	if d.Name() != "native" {
		t.Errorf("name %q", d.Name())
	}
}

func TestLinkUsesLinkFactoryWithLinger(t *testing.T) {
	s := newFakeServer(t)
	s.populate()
	d := s.driver()
	defer d.Close()
	if _, err := d.Dump(ctx(t)); err != nil {
		t.Fatal(err)
	}
	if err := d.Link(ctx(t), 23, 25); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.Created) != 1 {
		t.Fatalf("created %v", s.Created)
	}
	want := map[string]string{"link.output.node": "21", "link.output.port": "23", "link.input.node": "20", "link.input.port": "25", "object.linger": "true"}
	for k, v := range want {
		if s.Created[0][k] != v {
			t.Errorf("%s = %q, want %q", k, s.Created[0][k], v)
		}
	}
}

func TestUnlinkDestroysGlobal(t *testing.T) {
	s := newFakeServer(t)
	s.populate()
	d := s.driver()
	defer d.Close()
	if _, err := d.Dump(ctx(t)); err != nil {
		t.Fatal(err)
	}
	if err := d.Unlink(ctx(t), 26); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.Destroyed) != 1 || s.Destroyed[0] != 26 {
		t.Errorf("destroyed %v", s.Destroyed)
	}
}

// PipeWire reuses ids. An id from the last dump that now names another
// object must be re-resolved by name, or refused with ESTALE.
func TestReusedIDIsResolvedByNameOrRefused(t *testing.T) {
	s := newFakeServer(t)
	s.populate()
	d := s.driver()
	defer d.Close()
	if _, err := d.Dump(ctx(t)); err != nil {
		t.Fatal(err)
	}
	// Port 23 (spotify output_FR) goes away; the same port comes back as 40
	// and id 23 is reused for an unrelated port.
	s.removeGlobal(23)
	fr := map[string]string{"node.id": "21", "port.name": "output_FR", "port.direction": "out"}
	g := s.add(&fakeGlobal{id: 40, typ: IfacePort, props: fr, info: portInfo(40, 1, fr)})
	s.broadcastGlobal(g)
	other := map[string]string{"node.id": "20", "port.name": "monitor_FL", "port.direction": "out"}
	s.replace(&fakeGlobal{id: 23, typ: IfacePort, props: other, info: portInfo(23, 1, other)})

	if err := d.Link(ctx(t), 23, 25); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	got := s.Created[0]["link.output.port"]
	s.mu.Unlock()
	if got != "40" {
		t.Fatalf("linked from port %s, want the re-resolved 40", got)
	}

	// The input port vanishes entirely: ESTALE, translated for the user.
	s.removeGlobal(25)
	err := d.Link(ctx(t), 40, 25)
	var e *Error
	if !errors.As(err, &e) || e.Errno() != syscall.ESTALE {
		t.Fatalf("err = %v, want ESTALE", err)
	}
	if diag := pw.Translate(err); diag == nil || !strings.Contains(diag.Hint, "ESTALE") {
		t.Errorf("diagnosis = %+v", diag)
	}
}

// node.name is not unique in PipeWire. An object whose name was shared at
// dump time must never be "recovered" onto another object with that name.
func TestAmbiguousNameIsRefusedNotGuessed(t *testing.T) {
	s := newFakeServer(t)
	s.populate()
	twin := map[string]string{"node.name": "spotify", "media.class": "Stream/Output/Audio"}
	s.add(&fakeGlobal{id: 28, typ: IfaceNode, props: twin, info: nodeInfo(28, twin, 3, ParamProps),
		params: map[uint32][]Pod{ParamProps: {propsParam(1, false, 2)}}})
	d := s.driver()
	defer d.Close()
	if _, err := d.Dump(ctx(t)); err != nil {
		t.Fatal(err)
	}
	s.removeGlobal(21) // one "spotify" goes away; the other (28) stays
	err := d.SetMute(ctx(t), 21, true)
	var e *Error
	if !errors.As(err, &e) || e.Errno() != syscall.ESTALE {
		t.Fatalf("err = %v, want ESTALE (not a guess onto node 28)", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.SetParams) != 0 {
		t.Errorf("a param was set on %d", s.SetParams[0].Global)
	}
}

func TestSetDefaultWritesWirePlumberMetadata(t *testing.T) {
	s := newFakeServer(t)
	s.populate()
	d := s.driver()
	defer d.Close()
	if _, err := d.Dump(ctx(t)); err != nil {
		t.Fatal(err)
	}
	if err := d.SetDefault(ctx(t), 20); err != nil {
		t.Fatal(err)
	}
	if err := d.SetDefault(ctx(t), 21); err == nil {
		t.Error("a stream cannot be a default device")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.MetaSets) != 1 {
		t.Fatalf("meta sets %+v", s.MetaSets)
	}
	m := s.MetaSets[0]
	if m.Global != 27 || m.Subject != 0 || m.Key != "default.configured.audio.sink" || *m.Type != "Spa:String:JSON" ||
		*m.Value != `{ "name": "alsa_output.usb-dac" }` {
		t.Errorf("meta set %+v %q %q", m, *m.Type, *m.Value)
	}
}

func TestDeleteMetadataSendsNull(t *testing.T) {
	s := newFakeServer(t)
	s.populate()
	d := s.driver()
	defer d.Close()
	if err := d.DeleteMetadata(ctx(t), "default", 0, "default.configured.audio.sink"); err != nil {
		t.Fatal(err)
	}
	if err := d.SetMetadata(ctx(t), "default", 0, "clock.force-rate", "48000", ""); err != nil {
		t.Fatal(err)
	}
	if err := d.SetMetadata(ctx(t), "nope", 0, "k", "v", ""); err == nil {
		t.Error("unknown metadata object: want error")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.MetaSets) != 2 || s.MetaSets[0].Value != nil || s.MetaSets[0].Type != nil ||
		*s.MetaSets[1].Value != "48000" || s.MetaSets[1].Type != nil {
		t.Errorf("meta sets %+v", s.MetaSets)
	}
}

func TestSetProfile(t *testing.T) {
	s := newFakeServer(t)
	s.populate()
	d := s.driver()
	defer d.Close()
	if err := d.SetProfile(ctx(t), 10, 0); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.SetParams) != 1 || s.SetParams[0].Global != 10 || s.SetParams[0].ID != ParamProfile {
		t.Fatalf("set params %+v", s.SetParams)
	}
	o := s.SetParams[0].Param.(Object)
	if o.ObjType != ObjParamProfile || o.Prop(ProfileIndex) != Int(0) || o.Prop(ProfileSave) != Bool(true) {
		t.Errorf("profile param %+v", o)
	}
}

// A device node's volume goes to the device Route (with save), like
// WirePlumber's mixer-api; a stream's goes to its own Props.
func TestVolumeRouteAndProps(t *testing.T) {
	s := newFakeServer(t)
	s.populate()
	d := s.driver()
	defer d.Close()
	if err := d.SetVolume(ctx(t), 20, 0.5); err != nil {
		t.Fatal(err)
	}
	if err := d.SetMute(ctx(t), 21, true); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.SetParams) != 2 {
		t.Fatalf("set params %+v", s.SetParams)
	}
	r := s.SetParams[0]
	if r.Global != 10 || r.ID != ParamRoute {
		t.Fatalf("volume went to %d/%d, want device 10 Route", r.Global, r.ID)
	}
	ro := r.Param.(Object)
	props := ro.Prop(RouteProps).(Object)
	vols := props.Prop(PropChannelVolumes).(Array)
	if ro.Prop(RouteIndex) != Int(3) || ro.Prop(RouteDevice) != Int(4) || ro.Prop(RouteSave) != Bool(true) ||
		len(vols.Items) != 2 || vols.Items[0] != Float(0.125) {
		t.Errorf("route param %+v", ro)
	}
	m := s.SetParams[1]
	if m.Global != 21 || m.ID != ParamProps || m.Param.(Object).Prop(PropMute) != Bool(true) {
		t.Errorf("mute param %+v", m)
	}
}

func TestPingFdsAndChunkedFrames(t *testing.T) {
	s := newFakeServer(t)
	s.chunked, s.sendFd = true, true
	s.populate()
	d := s.driver()
	defer d.Close()
	if _, err := d.Dump(ctx(t)); err != nil {
		t.Fatal(err)
	}
	s.ping()
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.mu.Lock()
		p := s.Pongs
		s.mu.Unlock()
		if p > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no pong")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestReconnectAfterDaemonRestart(t *testing.T) {
	s := newFakeServer(t)
	s.populate()
	d := s.driver()
	defer d.Close()
	if _, err := d.Dump(ctx(t)); err != nil {
		t.Fatal(err)
	}
	s.dropClients()
	// Wait until the client has seen the connection die (no fixed sleep:
	// CI under -race is slow).
	for deadline := time.Now().Add(3 * time.Second); d.c.Err() == nil; {
		if time.Now().After(deadline) {
			t.Fatal("client never noticed the dropped connection")
		}
		time.Sleep(time.Millisecond)
	}
	g, err := d.Dump(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	n := s.accepted
	s.mu.Unlock()
	if n != 2 || g.NodeByName("spotify") == nil {
		t.Errorf("accepted %d connections, graph %v", n, g.Nodes)
	}
}

type stubDriver struct {
	pw.Tools
	dumps int
}

func (s *stubDriver) Dump(context.Context) (*pw.Graph, error) {
	s.dumps++
	return &pw.Graph{}, nil
}

func TestFallbackWhenNoDaemon(t *testing.T) {
	fb := &stubDriver{}
	d := &Driver{Fallback: fb, Sockets: func() []string { return []string{t.TempDir() + "/nothing"} }}
	if _, err := d.Dump(ctx(t)); err != nil || fb.dumps != 1 {
		t.Fatalf("err=%v dumps=%d", err, fb.dumps)
	}
	if d.Name() != "tools" {
		t.Errorf("name %q", d.Name())
	}
	if native, why := d.Status(); native || why == "" {
		t.Errorf("status %v %q", native, why)
	}
	// Strict mode reports the failure instead.
	strict := &Driver{Sockets: func() []string { return []string{t.TempDir() + "/nothing"} }}
	if _, err := strict.Dump(ctx(t)); err == nil {
		t.Error("strict driver without a daemon: want error")
	}
}

func TestSpaJSON(t *testing.T) {
	cases := map[string]string{
		`{ name = "x" level = 0.3 on = true off = null list = [ 1 2.5 a ] }`: `{"name":"x","level":0.3,"on":true,"off":"null","list":[1,2.5,"a"]}`,
		`{ "name": "alsa_output.usb" }`:                                      `{"name":"alsa_output.usb"}`,
		`48000`:                                                              `48000`,
		`# comment` + "\n" + `[ "a", b ]`:                                    `["a","b"]`,
	}
	for in, want := range cases {
		if got := string(spaJSON(in)); got != want {
			t.Errorf("spaJSON(%q) = %s, want %s", in, got, want)
		}
	}
}
