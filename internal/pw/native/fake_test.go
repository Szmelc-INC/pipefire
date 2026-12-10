package native

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fakeServer speaks enough of the native protocol to test the client and
// driver without a PipeWire daemon: registry, bind, info, params, set_param,
// create_object, registry destroy, metadata, ping, footers and fds.
type fakeServer struct {
	t    *testing.T
	ln   *net.UnixListener
	Path string

	mu        sync.Mutex
	globals   map[uint32]*fakeGlobal
	conns     []*fakeConn
	accepted  int
	gen       int64
	nextID    uint32
	nextSer   uint64
	SetParams []fakeSetParam
	Created   []map[string]string
	Destroyed []uint32
	MetaSets  []fakeMetaSet
	Pongs     int
	Hellos    int
	chunked   bool // write messages one byte at a time
	sendFd    bool // attach an fd to the core info event
}

type fakeGlobal struct {
	id     uint32
	typ    string
	props  map[string]string
	info   Struct           // info event body (built by the helpers below)
	params map[uint32][]Pod // param id -> values
	meta   []MetaProp
}

type fakeSetParam struct {
	Global uint32
	ID     uint32
	Param  Pod
}

type fakeMetaSet struct {
	Global      uint32
	Subject     uint32
	Key         string
	Type, Value *string
}

type fakeConn struct {
	s       *fakeServer
	c       *net.UnixConn
	wmu     sync.Mutex
	proxies map[uint32]uint32 // client proxy id -> global id
	regID   uint32
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "pipewire-0")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: p, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeServer{t: t, ln: ln, Path: p, globals: map[uint32]*fakeGlobal{}, nextID: 30, nextSer: 1000, gen: 1}
	s.add(&fakeGlobal{id: 0, typ: IfacePrefix + "Core", props: map[string]string{}})
	go s.accept()
	t.Cleanup(func() {
		ln.Close()
		s.mu.Lock()
		for _, c := range s.conns {
			c.c.Close()
		}
		s.mu.Unlock()
	})
	return s
}

// driver returns a strict Driver pointed at the fake socket.
func (s *fakeServer) driver() *Driver {
	return &Driver{Sockets: func() []string { return []string{s.Path} }, Timeout: 3 * time.Second}
}

func (s *fakeServer) add(g *fakeGlobal) *fakeGlobal {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g.props == nil {
		g.props = map[string]string{}
	}
	s.nextSer++
	g.props["object.serial"] = strconv.FormatUint(s.nextSer, 10)
	s.globals[g.id] = g
	s.gen++
	return g
}

// replace removes id and announces a new object under the same id (what
// PipeWire does when it reuses an id), notifying connected clients.
func (s *fakeServer) replace(g *fakeGlobal) {
	s.removeGlobal(g.id)
	s.add(g)
	s.broadcastGlobal(g)
}

func (s *fakeServer) removeGlobal(id uint32) {
	s.mu.Lock()
	delete(s.globals, id)
	s.gen++
	conns := append([]*fakeConn(nil), s.conns...)
	s.mu.Unlock()
	for _, c := range conns {
		c.send(c.regID, registryEvGlobalRemove, Struct{Int(int32(id))})
	}
}

func (s *fakeServer) broadcastGlobal(g *fakeGlobal) {
	s.mu.Lock()
	conns := append([]*fakeConn(nil), s.conns...)
	s.mu.Unlock()
	for _, c := range conns {
		c.sendGlobal(g)
	}
}

// dropClients closes every connection (a daemon restart).
func (s *fakeServer) dropClients() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		c.c.Close()
	}
	s.conns = nil
}

func (s *fakeServer) accept() {
	for {
		c, err := s.ln.AcceptUnix()
		if err != nil {
			return
		}
		fc := &fakeConn{s: s, c: c, proxies: map[uint32]uint32{}}
		s.mu.Lock()
		s.conns = append(s.conns, fc)
		s.accepted++
		s.mu.Unlock()
		go fc.serve()
	}
}

func (c *fakeConn) send(id uint32, op uint8, body Pod) {
	c.sendFds(id, op, body, nil)
}

func (c *fakeConn) sendFds(id uint32, op uint8, body Pod, fds []int) {
	c.s.mu.Lock()
	gen, chunked := c.s.gen, c.s.chunked
	c.s.mu.Unlock()
	payload := Marshal(body)
	payload = append(payload, Marshal(Struct{ID(0), Struct{Long(gen)}})...)
	msg := le.AppendUint32(nil, id)
	msg = le.AppendUint32(msg, uint32(op)<<24|uint32(len(payload)))
	msg = le.AppendUint32(msg, 0)
	msg = le.AppendUint32(msg, uint32(len(fds)))
	msg = append(msg, payload...)
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if len(fds) > 0 {
		_, _, _ = c.c.WriteMsgUnix(msg[:1], syscall.UnixRights(fds...), nil)
		msg = msg[1:]
	}
	if chunked {
		for i := range msg {
			if _, err := c.c.Write(msg[i : i+1]); err != nil {
				return
			}
		}
		return
	}
	_, _ = c.c.Write(msg)
}

func (c *fakeConn) sendGlobal(g *fakeGlobal) {
	c.send(c.regID, registryEvGlobal, Struct{Int(int32(g.id)), Int(0o777), String(g.typ), Int(3), Dict(g.props)})
}

func (c *fakeConn) errorFor(id uint32, seq uint32, errno syscall.Errno, msg string) {
	c.send(coreID, coreEvError, Struct{Int(int32(id)), Int(int32(seq)), Int(-int32(errno)), String(msg)})
}

func (c *fakeConn) serve() {
	var data []byte
	buf := make([]byte, 4096)
	for {
		n, err := c.c.Read(buf)
		if err != nil {
			return
		}
		data = append(data, buf[:n]...)
		for len(data) >= hdrSize {
			size := int(le.Uint32(data[4:]) & maxMsg)
			if len(data) < hdrSize+size {
				break
			}
			id, op, seq := le.Uint32(data), uint8(le.Uint32(data[4:])>>24), le.Uint32(data[8:])
			body, _, err := Unmarshal(data[hdrSize : hdrSize+size])
			if err != nil {
				c.s.t.Errorf("fake server: bad message: %v", err)
				return
			}
			c.handle(id, op, seq, body.(Struct))
			data = data[hdrSize+size:]
		}
	}
}

func (c *fakeConn) handle(id uint32, op uint8, seq uint32, s Struct) {
	s1 := func(i int) uint32 { v, _ := s[i].(Int); return uint32(v) }
	switch {
	case id == coreID && op == coreHello:
		c.s.mu.Lock()
		c.s.Hellos++
		sendFd := c.s.sendFd
		c.s.mu.Unlock()
		info := Struct{Int(0), Int(42), String("user"), String("host"), String("1.6.0"), String("pipewire-0"), Long(0xf),
			Dict(map[string]string{"default.clock.rate": "48000", "default.clock.quantum": "1024"})}
		if sendFd {
			f, err := os.Open(os.DevNull)
			if err == nil {
				c.sendFds(coreID, coreEvInfo, info, []int{int(f.Fd())})
				f.Close()
				return
			}
		}
		c.send(coreID, coreEvInfo, info)
	case id == clientID && op == clientUpdateProperties:
	case id == coreID && op == coreSync:
		c.send(coreID, coreEvDone, Struct{Int(0), s[1]})
	case id == coreID && op == corePong:
		c.s.mu.Lock()
		c.s.Pongs++
		c.s.mu.Unlock()
	case id == coreID && op == coreGetRegistry:
		c.regID = s1(1)
		c.s.mu.Lock()
		var gs []*fakeGlobal
		for _, g := range c.s.globals {
			gs = append(gs, g)
		}
		c.s.mu.Unlock()
		for _, g := range gs {
			c.sendGlobal(g)
		}
	case id == coreID && op == coreDestroy:
		c.send(coreID, coreEvRemoveID, Struct{Int(int32(s1(0)))})
	case id == coreID && op == coreCreateObject:
		newID := s1(4)
		props := ParseDict(s[3])
		c.s.mu.Lock()
		c.s.Created = append(c.s.Created, props)
		c.s.nextID++
		gid := c.s.nextID
		c.s.mu.Unlock()
		if string(s[0].(String)) != "link-factory" {
			c.errorFor(newID, seq, syscall.ENOENT, "unknown factory")
			c.send(coreID, coreEvRemoveID, Struct{Int(int32(newID))})
			return
		}
		g := c.s.add(&fakeGlobal{id: gid, typ: IfaceLink, props: map[string]string{
			"link.output.port": props["link.output.port"], "link.input.port": props["link.input.port"],
		}})
		c.proxies[newID] = gid
		c.send(coreID, coreEvBoundID, Struct{Int(int32(newID)), Int(int32(gid))})
		c.s.broadcastGlobal(g)
	case id == c.regID && op == registryBind:
		gid, newID := s1(0), s1(3)
		c.s.mu.Lock()
		g := c.s.globals[gid]
		c.s.mu.Unlock()
		if g == nil {
			c.errorFor(newID, seq, syscall.ESTALE, "no global any more")
			c.send(coreID, coreEvRemoveID, Struct{Int(int32(newID))})
			return
		}
		c.proxies[newID] = gid
		if g.typ == IfaceMetadata {
			for _, m := range g.meta {
				c.send(newID, metadataEvProperty, Struct{Int(int32(m.Subject)), String(m.Key), String(m.Type), String(m.Value)})
			}
			return
		}
		if g.info != nil {
			c.send(newID, objEvInfo, g.info)
		}
	case id == c.regID && op == registryDestroy:
		gid := s1(0)
		c.s.mu.Lock()
		_, ok := c.s.globals[gid]
		c.s.Destroyed = append(c.s.Destroyed, gid)
		c.s.mu.Unlock()
		if !ok {
			c.errorFor(c.regID, seq, syscall.ENOENT, "no global")
			return
		}
		c.s.removeGlobal(gid)
	default:
		gid, ok := c.proxies[id]
		if !ok {
			c.s.t.Errorf("fake server: message for unknown proxy %d op %d", id, op)
			return
		}
		c.s.mu.Lock()
		g := c.s.globals[gid]
		c.s.mu.Unlock()
		if g == nil {
			return
		}
		switch {
		case g.typ == IfaceMetadata && op == metadataSetProperty:
			opt := func(p Pod) *string {
				if v, ok := p.(String); ok {
					x := string(v)
					return &x
				}
				return nil
			}
			c.s.mu.Lock()
			c.s.MetaSets = append(c.s.MetaSets, fakeMetaSet{Global: gid, Subject: s1(0), Key: string(s[1].(String)), Type: opt(s[2]), Value: opt(s[3])})
			c.s.mu.Unlock()
		case op == objEnumParams:
			pid := uint32(s[1].(ID))
			for i, p := range g.params[pid] {
				c.send(id, objEvParam, Struct{s[0], ID(pid), Int(int32(i)), Int(int32(i + 1)), p})
			}
		case op == objSetParam:
			c.s.mu.Lock()
			c.s.SetParams = append(c.s.SetParams, fakeSetParam{Global: gid, ID: uint32(s[0].(ID)), Param: s[2]})
			c.s.mu.Unlock()
		}
	}
}

// ping sends a ping on every connection.
func (s *fakeServer) ping() {
	s.mu.Lock()
	conns := append([]*fakeConn(nil), s.conns...)
	s.mu.Unlock()
	for _, c := range conns {
		c.send(coreID, coreEvPing, Struct{Int(0), Int(77)})
	}
}

// Info builders with the layouts of protocol-native.c.

func paramInfos(ids ...uint32) Struct {
	s := Struct{Int(int32(len(ids)))}
	for _, id := range ids {
		s = append(s, ID(id), Int(int32(ParamInfoRead|4)))
	}
	return s
}

func nodeInfo(id uint32, props map[string]string, state int32, params ...uint32) Struct {
	return Struct{Int(int32(id)), Int(0), Int(0), Long(0xff), Int(0), Int(0), ID(uint32(state)), None{}, Dict(props), paramInfos(params...)}
}

func portInfo(id uint32, dir int32, props map[string]string) Struct {
	return Struct{Int(int32(id)), Int(dir), Long(0xff), Dict(props), paramInfos()}
}

func deviceInfo(id uint32, props map[string]string, params ...uint32) Struct {
	return Struct{Int(int32(id)), Long(0xff), Dict(props), paramInfos(params...)}
}

func linkInfo(id, on, op, in, ip uint32, state int32) Struct {
	return Struct{Int(int32(id)), Int(int32(on)), Int(int32(op)), Int(int32(in)), Int(int32(ip)), Long(0xff), Int(state), None{}, None{}, Dict(nil)}
}

func propsParam(vol float32, mute bool, n int) Object {
	vols := make([]Pod, n)
	for i := range vols {
		vols[i] = Float(vol)
	}
	return Object{ObjType: ObjProps, ObjID: ParamProps, Props: []Prop{
		{Key: PropVolume, Value: Float(1)},
		{Key: PropMute, Value: Bool(mute)},
		{Key: PropChannelVolumes, Value: Array{Child: TypeFloat, Items: vols}},
	}}
}

func profileParam(index int32, name string, prio int32, avail uint32) Object {
	return Object{ObjType: ObjParamProfile, ObjID: ParamEnumProfile, Props: []Prop{
		{Key: ProfileIndex, Value: Int(index)},
		{Key: ProfileName, Value: String(name)},
		{Key: ProfileDescription, Value: String(name + " desc")},
		{Key: ProfilePriority, Value: Int(prio)},
		{Key: ProfileAvailable, Value: ID(avail)},
	}}
}

func routeParam(index, device int32, vol float32, n int) Object {
	return Object{ObjType: ObjParamRoute, ObjID: ParamRoute, Props: []Prop{
		{Key: RouteIndex, Value: Int(index)},
		{Key: RouteDirection, Value: ID(1)},
		{Key: RouteDevice, Value: Int(device)},
		{Key: RouteName, Value: String("analog-output-headphones")},
		{Key: RouteProps, Value: propsParam(vol, false, n)},
	}}
}

// populate builds a small graph: a USB DAC device with a sink, a player
// stream with its ports and a link, and the default metadata.
func (s *fakeServer) populate() {
	sinkProps := map[string]string{"node.name": "alsa_output.usb-dac", "media.class": "Audio/Sink",
		"device.id": "10", "card.profile.device": "4", "node.description": "USB DAC"}
	streamProps := map[string]string{"node.name": "spotify", "media.class": "Stream/Output/Audio", "application.name": "Spotify"}
	devProps := map[string]string{"device.name": "alsa_card.usb-dac", "device.api": "alsa", "media.class": "Audio/Device"}
	s.add(&fakeGlobal{id: 10, typ: IfaceDevice, props: devProps,
		info: deviceInfo(10, devProps, ParamProfile, ParamEnumProfile, ParamRoute),
		params: map[uint32][]Pod{
			ParamProfile:     {profileParam(1, "output:analog-stereo", 6500, 2)},
			ParamEnumProfile: {profileParam(0, "off", 0, 2), profileParam(1, "output:analog-stereo", 6500, 2)},
			ParamRoute:       {routeParam(3, 4, 0.5, 2)},
		}})
	s.add(&fakeGlobal{id: 20, typ: IfaceNode, props: map[string]string{"node.name": sinkProps["node.name"], "media.class": "Audio/Sink", "device.id": "10"},
		info: nodeInfo(20, sinkProps, 3, ParamProps), params: map[uint32][]Pod{ParamProps: {propsParam(0.125, false, 2)}}})
	s.add(&fakeGlobal{id: 21, typ: IfaceNode, props: map[string]string{"node.name": "spotify", "media.class": "Stream/Output/Audio"},
		info: nodeInfo(21, streamProps, 3, ParamProps), params: map[uint32][]Pod{ParamProps: {propsParam(1, false, 2)}}})
	for _, p := range []struct {
		id, node uint32
		name     string
		dir      int32
	}{{22, 21, "output_FL", 1}, {23, 21, "output_FR", 1}, {24, 20, "playback_FL", 0}, {25, 20, "playback_FR", 0}} {
		dir := map[int32]string{0: "in", 1: "out"}[p.dir]
		props := map[string]string{"node.id": strconv.Itoa(int(p.node)), "port.name": p.name, "port.direction": dir}
		s.add(&fakeGlobal{id: p.id, typ: IfacePort, props: props, info: portInfo(p.id, p.dir, props)})
	}
	s.add(&fakeGlobal{id: 26, typ: IfaceLink, props: map[string]string{"link.output.port": "22", "link.input.port": "24"},
		info: linkInfo(26, 21, 22, 20, 24, 4)})
	s.add(&fakeGlobal{id: 27, typ: IfaceMetadata, props: map[string]string{"metadata.name": "default"},
		meta: []MetaProp{{Subject: 0, Key: "default.configured.audio.sink", Type: "Spa:String:JSON", Value: `{ "name": "alsa_output.usb-dac" }`}}})
}
