package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/Szmelc-INC/pipefire/internal/pw"
)

// defaultTimeout bounds one operation when the caller's context has no
// deadline.
const defaultTimeout = 8 * time.Second

// Driver is the pw.Driver over the native protocol.
//
// Registry ids are reused by PipeWire, so the driver remembers the
// object.serial and a name key (node.name, node.name+port.name, ...) of every
// object in the last Dump. Before an operation on an id it checks the live
// registry: if the id now belongs to a different object (or is gone), the id
// is re-resolved by name once; if that fails the operation is refused with
// ESTALE instead of touching the wrong object.
type Driver struct {
	// Fallback serves every call when the very first connection fails
	// ("auto" mode). Nil makes the driver strict ("native" mode).
	Fallback pw.Driver
	// Sockets lists the socket paths to try (default: SocketCandidates).
	Sockets func() []string
	// Timeout bounds one operation without a context deadline.
	Timeout time.Duration

	mu        sync.Mutex
	c         *Client
	connected bool  // a connection succeeded once
	fellBack  error // why Fallback is in use, nil when it is not
	seen      map[uint32]seenObj
}

type seenObj struct {
	serial uint64
	kind   string
	key    string
}

var _ pw.Driver = (*Driver)(nil)

// Name implements pw.Driver.
func (d *Driver) Name() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fellBack != nil && d.Fallback != nil {
		return d.Fallback.Name()
	}
	return "native"
}

// Status describes the driver for status/doctor: the socket in use, or why
// the fallback is active. It does not connect.
func (d *Driver) Status() (native bool, detail string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case d.fellBack != nil:
		return false, d.fellBack.Error()
	case d.c != nil:
		return true, d.c.Path
	}
	return true, "not connected yet"
}

// Close drops the connection.
func (d *Driver) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.c != nil {
		err := d.c.Close()
		d.c = nil
		return err
	}
	return nil
}

// client returns a live connection, reconnecting after a daemon restart. It
// returns (nil, nil) when the call must go to the fallback. d.mu is held.
func (d *Driver) client(ctx context.Context) (*Client, error) {
	if d.fellBack != nil {
		return nil, nil
	}
	if d.c != nil && d.c.Err() == nil {
		return d.c, nil
	}
	if d.c != nil {
		d.c.Close()
		d.c = nil
		d.seen = nil // ids from a previous daemon mean nothing now
	}
	paths := SocketCandidates(nil)
	if d.Sockets != nil {
		paths = d.Sockets()
	}
	c, err := Connect(ctx, paths)
	if err != nil {
		if !d.connected && d.Fallback != nil {
			d.fellBack = err
			return nil, nil
		}
		return nil, err
	}
	d.c, d.connected = c, true
	return c, nil
}

// begin locks the driver and returns a connection and a bounded context;
// fb is true when the call goes to the fallback.
func (d *Driver) begin(ctx context.Context) (c *Client, cctx context.Context, done func(), fb bool, err error) {
	d.mu.Lock()
	t := d.Timeout
	if t <= 0 {
		t = defaultTimeout
	}
	cctx, cancel := deadline(ctx, t)
	done = func() { cancel(); d.mu.Unlock() }
	c, err = d.client(cctx)
	if err != nil {
		done()
		return nil, nil, nil, false, err
	}
	if c == nil {
		done()
		return nil, ctx, nil, true, nil // callers reassign ctx: hand theirs back
	}
	return c, cctx, done, false, nil
}

// alive turns a lost connection or an expired context into the error to
// return; server errors about single objects are not fatal to a dump.
func alive(c *Client, ctx context.Context) error {
	if err := c.Err(); err != nil {
		return err
	}
	return ctx.Err()
}

var nodeStates = map[int32]string{-1: "error", 0: "creating", 1: "suspended", 2: "idle", 3: "running"}
var linkStates = map[int32]string{-2: "error", -1: "unlinked", 0: "init", 1: "negotiating", 2: "allocating", 3: "paused", 4: "active"}

// Dump implements pw.Driver.
func (d *Driver) Dump(ctx context.Context) (*pw.Graph, error) {
	c, ctx, done, fb, err := d.begin(ctx)
	if fb {
		return d.Fallback.Dump(ctx)
	}
	if err != nil {
		return nil, err
	}
	defer done()
	g, seen, err := dump(ctx, c)
	if err != nil {
		return nil, err
	}
	d.seen = seen
	return g, nil
}

func dump(ctx context.Context, c *Client) (*pw.Graph, map[uint32]seenObj, error) {
	if err := c.Sync(ctx); err != nil {
		return nil, nil, err
	}
	globals := c.Globals()

	// Round trip 1: bind everything PipeFire models. Info events and the
	// metadata properties arrive before the sync completes.
	op := c.Begin()
	var objs []*Proxy
	for _, g := range globals {
		if _, ok := bindVersion[g.Type]; !ok || g.Permissions&permR == 0 {
			continue
		}
		o, err := c.Bind(op, g)
		if err != nil {
			break
		}
		objs = append(objs, o)
	}
	_ = op.End(ctx)
	if err := alive(c, ctx); err != nil {
		return nil, nil, err
	}

	// Round trip 2: the params the graph model reads.
	op = c.Begin()
	for _, o := range objs {
		switch o.Global.Type {
		case IfaceNode:
			if o.Readable(ParamProps) {
				_ = c.EnumParams(op, o, ParamProps)
			}
		case IfaceDevice:
			for _, id := range []uint32{ParamProfile, ParamEnumProfile} {
				if o.Readable(id) {
					_ = c.EnumParams(op, o, id)
				}
			}
		}
	}
	_ = op.End(ctx)
	if err := alive(c, ctx); err != nil {
		return nil, nil, err
	}
	for _, o := range objs {
		c.Release(o)
	}

	out := []pw.DumpObject{coreObject(c)}
	for _, o := range objs {
		if obj, ok := dumpObject(o); ok {
			out = append(out, obj)
		}
	}
	return pw.BuildGraph(out), seenTable(globals), nil
}

// permR is PW_PERM_R.
const permR = 0400

func str(s Struct, i int) string {
	if i < len(s) {
		if v, ok := s[i].(String); ok {
			return string(v)
		}
	}
	return ""
}

func optStr(s Struct, i int) *string {
	if i < len(s) {
		if v, ok := s[i].(String); ok {
			x := string(v)
			return &x
		}
	}
	return nil
}

func i32(s Struct, i int) int32 {
	if i < len(s) {
		switch v := s[i].(type) {
		case Int:
			return int32(v)
		case ID:
			return int32(v)
		}
	}
	return 0
}

// coreObject builds the Core entry from the core info event:
// Struct(Int id, Int cookie, String user, String host, String version,
// String name, Long change_mask, Struct props).
func coreObject(c *Client) pw.DumpObject {
	s := c.CoreInfo()
	info := pw.DumpInfo{UserName: str(s, 2), HostName: str(s, 3), Version: str(s, 4), Name: str(s, 5)}
	if len(s) > 7 {
		info.Props = dumpProps(ParseDict(s[7]))
	}
	return pw.DumpObject{ID: 0, Type: IfacePrefix + "Core", Info: info}
}

func dumpObject(o *Proxy) (pw.DumpObject, bool) {
	g := o.Global
	obj := pw.DumpObject{ID: int(g.ID), Type: g.Type, Props: dumpProps(g.Props)}
	if g.Type == IfaceMetadata {
		for _, m := range o.Meta() {
			obj.Metadata = append(obj.Metadata, pw.DumpMeta{Subject: int(m.Subject), Key: m.Key, Type: m.Type, Value: metaJSON(m)})
		}
		return obj, true
	}
	s, props := o.Info()
	if s == nil {
		return obj, false // removed before its info arrived
	}
	info := pw.DumpInfo{Props: dumpProps(props)}
	switch g.Type {
	case IfaceNode:
		info.State = nodeStates[i32(s, 6)]
		info.Error = optStr(s, 7)
		info.Params = params(o, ParamProps)
	case IfacePort:
		info.Direction = map[int32]string{0: "input", 1: "output"}[i32(s, 1)]
	case IfaceLink:
		info.OutNode, info.OutPort = int(i32(s, 1)), int(i32(s, 2))
		info.InNode, info.InPort = int(i32(s, 3)), int(i32(s, 4))
		info.State = linkStates[i32(s, 6)]
		info.Error = optStr(s, 7)
	case IfaceDevice:
		info.Params = params(o, ParamProfile, ParamEnumProfile)
	case IfaceModule:
		info.Name = str(s, 1)
	}
	obj.Info = info
	return obj, true
}

func params(o *Proxy, ids ...uint32) map[string][]map[string]any {
	out := map[string][]map[string]any{}
	for _, id := range ids {
		for _, p := range o.Params(id) {
			if m := ParamMap(p); m != nil {
				out[paramNames[id]] = append(out[paramNames[id]], m)
			}
		}
	}
	return out
}

// metaJSON renders a metadata value like pw-dump's metadata_dump.
func metaJSON(m MetaProp) json.RawMessage {
	if m.Type == "Spa:String:JSON" {
		return spaJSON(m.Value)
	}
	return valueJSON(m.Value)
}

// seenTable records serials and name keys of the globals a dump saw.
func seenTable(globals []Global) map[uint32]seenObj {
	keys := unique(keyIndex(globals))
	out := make(map[uint32]seenObj, len(globals))
	for _, g := range globals {
		out[g.ID] = seenObj{serial: g.Serial(), kind: shortType(g.Type), key: keys[g.ID]}
	}
	return out
}

// unique drops keys shared by several objects: node.name is not unique in
// PipeWire (two OBS streams, two portal captures), and re-resolving such a
// key could pick the wrong object, so those objects are never re-resolved.
func unique(keys map[uint32]string) map[uint32]string {
	n := map[string]int{}
	for _, k := range keys {
		n[k]++
	}
	out := make(map[uint32]string, len(keys))
	for id, k := range keys {
		if k != "" && n[k] == 1 {
			out[id] = k
		}
	}
	return out
}

// keyIndex computes a stable name key for nodes, ports, links and devices.
func keyIndex(globals []Global) map[uint32]string {
	byID := make(map[uint32]Global, len(globals))
	for _, g := range globals {
		byID[g.ID] = g
	}
	nodeName := func(id string) string {
		n, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return ""
		}
		return byID[uint32(n)].Props["node.name"]
	}
	keys := map[uint32]string{}
	portKey := func(g Global) string {
		nn := nodeName(g.Props["node.id"])
		if nn == "" || g.Props["port.name"] == "" {
			return ""
		}
		return "port:" + nn + "\x00" + g.Props["port.name"] + "\x00" + g.Props["port.direction"]
	}
	for _, g := range globals {
		switch g.Type {
		case IfaceNode:
			if n := g.Props["node.name"]; n != "" {
				keys[g.ID] = "node:" + n
			}
		case IfaceDevice:
			if n := g.Props["device.name"]; n != "" {
				keys[g.ID] = "device:" + n
			}
		case IfacePort:
			keys[g.ID] = portKey(g)
		}
	}
	for _, g := range globals {
		if g.Type != IfaceLink {
			continue
		}
		o, i := linkPorts(g)
		if ko, ki := keys[o], keys[i]; ko != "" && ki != "" {
			keys[g.ID] = "link:" + ko + "\x01" + ki
		}
	}
	return keys
}

func linkPorts(g Global) (out, in uint32) {
	o, _ := strconv.ParseUint(g.Props["link.output.port"], 10, 32)
	i, _ := strconv.ParseUint(g.Props["link.input.port"], 10, 32)
	return uint32(o), uint32(i)
}

// staleError is what an operation on a vanished or replaced object returns;
// pw.Translate turns it into the ESTALE diagnosis.
func staleError(kind string, id uint32) error {
	return &Error{ID: id, Res: -int32(syscall.ESTALE), Message: fmt.Sprintf("%s %d is gone or was replaced", kind, id)}
}

// resolve returns the live global for an id from the last dump. When the id
// now names another object (PipeWire reused it) or nothing, the object is
// looked up again by its name key; failing that, ESTALE.
func (d *Driver) resolve(c *Client, id uint32, typ string) (Global, error) {
	g, live := c.Global(id)
	s, known := d.seen[id]
	if live && g.Type == typ && (!known || g.Serial() == s.serial) {
		return g, nil
	}
	if known && s.key != "" {
		// Exactly one live object may carry the key; with none or several
		// the right one cannot be told apart, so refuse.
		globals := c.Globals()
		keys := keyIndex(globals)
		var match []Global
		for _, ng := range globals {
			if ng.Type == typ && keys[ng.ID] == s.key {
				match = append(match, ng)
			}
		}
		if len(match) == 1 {
			ng := match[0]
			d.seen[ng.ID] = seenObj{serial: ng.Serial(), kind: s.kind, key: s.key}
			return ng, nil
		}
	}
	return Global{}, staleError(shortType(typ), id)
}

// Link implements pw.Driver: link-factory with object.linger, like pw-link.
func (d *Driver) Link(ctx context.Context, outPort, inPort int) error {
	c, ctx, done, fb, err := d.begin(ctx)
	if fb {
		return d.Fallback.Link(ctx, outPort, inPort)
	}
	if err != nil {
		return err
	}
	defer done()
	if err := c.Sync(ctx); err != nil {
		return err
	}
	op, err := d.resolve(c, uint32(outPort), IfacePort)
	if err != nil {
		return err
	}
	ip, err := d.resolve(c, uint32(inPort), IfacePort)
	if err != nil {
		return err
	}
	o := c.Begin()
	id, _ := c.CreateObject(o, "link-factory", IfaceLink, 3, map[string]string{
		"link.output.node": op.Props["node.id"],
		"link.output.port": strconv.Itoa(int(op.ID)),
		"link.input.node":  ip.Props["node.id"],
		"link.input.port":  strconv.Itoa(int(ip.ID)),
		"object.linger":    "true",
	})
	err = o.End(ctx)
	c.Release(&Proxy{ID: id})
	return err
}

// Unlink implements pw.Driver (registry destroy, like pw-link -d).
func (d *Driver) Unlink(ctx context.Context, linkID int) error {
	c, ctx, done, fb, err := d.begin(ctx)
	if fb {
		return d.Fallback.Unlink(ctx, linkID)
	}
	if err != nil {
		return err
	}
	defer done()
	if err := c.Sync(ctx); err != nil {
		return err
	}
	g, err := d.resolve(c, uint32(linkID), IfaceLink)
	if err != nil {
		return err
	}
	o := c.Begin()
	_ = c.DestroyGlobal(o, g.ID)
	return o.End(ctx)
}

// withMetadata binds the metadata object called name and runs fn on it.
func (d *Driver) withMetadata(ctx context.Context, c *Client, name string, fn func(o *Op, m *Proxy) error) error {
	if err := c.Sync(ctx); err != nil {
		return err
	}
	g, ok := c.Find(IfaceMetadata, map[string]string{"metadata.name": name})
	if !ok {
		return fmt.Errorf("metadata %q not found (is the session manager running?)", name)
	}
	o := c.Begin()
	m, err := c.Bind(o, g)
	if err == nil {
		err = fn(o, m)
	}
	if e := o.End(ctx); err == nil {
		err = e
	}
	c.Release(m)
	return err
}

// subject re-validates a metadata subject (a node id) when the last dump
// knew it.
func (d *Driver) subject(c *Client, subject int) (uint32, error) {
	if subject <= 0 {
		return uint32(subject), nil
	}
	s, known := d.seen[uint32(subject)]
	if !known {
		return uint32(subject), nil
	}
	g, err := d.resolve(c, uint32(subject), IfacePrefix+s.kind)
	return g.ID, err
}

// SetMetadata implements pw.Driver (like pw-metadata).
func (d *Driver) SetMetadata(ctx context.Context, name string, subject int, key, value, typ string) error {
	c, ctx, done, fb, err := d.begin(ctx)
	if fb {
		return d.Fallback.SetMetadata(ctx, name, subject, key, value, typ)
	}
	if err != nil {
		return err
	}
	defer done()
	return d.setMeta(ctx, c, name, subject, key, &value, typ)
}

func (d *Driver) setMeta(ctx context.Context, c *Client, name string, subject int, key string, value *string, typ string) error {
	return d.withMetadata(ctx, c, name, func(o *Op, m *Proxy) error {
		subj, err := d.subject(c, subject)
		if err != nil {
			return err
		}
		var t *string
		if typ != "" && value != nil {
			t = &typ
		}
		return c.SetMetadata(o, m, subj, key, t, value)
	})
}

// DeleteMetadata implements pw.Driver (NULL type and value remove the key).
func (d *Driver) DeleteMetadata(ctx context.Context, name string, subject int, key string) error {
	c, ctx, done, fb, err := d.begin(ctx)
	if fb {
		return d.Fallback.DeleteMetadata(ctx, name, subject, key)
	}
	if err != nil {
		return err
	}
	defer done()
	return d.setMeta(ctx, c, name, subject, key, nil, "")
}

// defaultKeys maps a node's media.class to its default.configured key, as
// WirePlumber's default-nodes-api does.
var defaultKeys = map[string]string{
	"Audio/Sink":   "default.configured.audio.sink",
	"Audio/Source": "default.configured.audio.source",
	"Video/Source": "default.configured.video.source",
}

// SetDefault implements pw.Driver: what `wpctl set-default` writes.
func (d *Driver) SetDefault(ctx context.Context, id int) error {
	c, ctx, done, fb, err := d.begin(ctx)
	if fb {
		return d.Fallback.SetDefault(ctx, id)
	}
	if err != nil {
		return err
	}
	defer done()
	if err := c.Sync(ctx); err != nil {
		return err
	}
	g, err := d.resolve(c, uint32(id), IfaceNode)
	if err != nil {
		return err
	}
	key, ok := defaultKeys[g.Props["media.class"]]
	if !ok {
		return fmt.Errorf("node %d (%s) cannot be a default device", id, g.Props["media.class"])
	}
	name := g.Props["node.name"]
	if name == "" {
		return fmt.Errorf("node %d has no node.name", id)
	}
	n, _ := json.Marshal(name)
	value := fmt.Sprintf(`{ "name": %s }`, n)
	return d.setMeta(ctx, c, "default", 0, key, &value, "Spa:String:JSON")
}

// SetProfile implements pw.Driver: Profile {index, save} like wpctl.
func (d *Driver) SetProfile(ctx context.Context, deviceID, index int) error {
	c, ctx, done, fb, err := d.begin(ctx)
	if fb {
		return d.Fallback.SetProfile(ctx, deviceID, index)
	}
	if err != nil {
		return err
	}
	defer done()
	if err := c.Sync(ctx); err != nil {
		return err
	}
	g, err := d.resolve(c, uint32(deviceID), IfaceDevice)
	if err != nil {
		return err
	}
	o := c.Begin()
	dev, err := c.Bind(o, g)
	if err == nil {
		err = c.SetParam(o, dev, ParamProfile, Object{ObjType: ObjParamProfile, ObjID: ParamProfile, Props: []Prop{
			{Key: ProfileIndex, Value: Int(int32(index))},
			{Key: ProfileSave, Value: Bool(true)},
		}})
	}
	if e := o.End(ctx); err == nil {
		err = e
	}
	c.Release(dev)
	return err
}

// SetVolume implements pw.Driver (cubic volume, all channels, like wpctl).
func (d *Driver) SetVolume(ctx context.Context, id int, vol float64) error {
	c, ctx, done, fb, err := d.begin(ctx)
	if fb {
		return d.Fallback.SetVolume(ctx, id, vol)
	}
	if err != nil {
		return err
	}
	defer done()
	v := math.Max(vol, 0)
	lin := Float(float32(v * v * v)) // wpctl's cubic scale
	return d.mix(ctx, c, id, func(channels int) []Prop {
		vols := make([]Pod, channels)
		for i := range vols {
			vols[i] = lin
		}
		return []Prop{{Key: PropChannelVolumes, Value: Array{Child: TypeFloat, Items: vols}}}
	})
}

// SetMute implements pw.Driver.
func (d *Driver) SetMute(ctx context.Context, id int, mute bool) error {
	c, ctx, done, fb, err := d.begin(ctx)
	if fb {
		return d.Fallback.SetMute(ctx, id, mute)
	}
	if err != nil {
		return err
	}
	defer done()
	return d.mix(ctx, c, id, func(int) []Prop { return []Prop{{Key: PropMute, Value: Bool(mute)}} })
}

// ErrNoVolume is returned for nodes without a volume control.
var ErrNoVolume = errors.New("this node has no volume control")

// mixPlan is where a volume or mute change goes, decided like WirePlumber's
// mixer-api (collect_node_info): a device node (device.id plus
// card.profile.device) uses the device Route whose device matches, any other
// node its own Props.
type mixPlan struct {
	node, dev *Proxy
	// Route target (dev != nil): the route's index and device.
	routeIndex, routeDevice Int
	// Current Props object of the target (route props or node Props).
	current  Object
	channels int
}

func (p *mixPlan) viaRoute() bool { return p.dev != nil }

func (p *mixPlan) release(c *Client) {
	if p.node != nil {
		c.Release(p.node)
	}
	if p.dev != nil {
		c.Release(p.dev)
	}
}

// planMix reads (never writes) what a volume or mute change would touch.
func (d *Driver) planMix(ctx context.Context, c *Client, id int) (*mixPlan, error) {
	if err := c.Sync(ctx); err != nil {
		return nil, err
	}
	ng, err := d.resolve(c, uint32(id), IfaceNode)
	if err != nil {
		return nil, err
	}
	p := &mixPlan{}
	o := c.Begin()
	p.node, _ = c.Bind(o, ng)
	if err := o.End(ctx); err != nil {
		p.release(c)
		return nil, err
	}
	_, props := p.node.Info()
	pdev, hasCard := props["card.profile.device"]
	var dev *Proxy
	if did, err := strconv.ParseUint(props["device.id"], 10, 32); err == nil && hasCard {
		if dg, ok := c.Global(uint32(did)); ok && dg.Type == IfaceDevice {
			o = c.Begin()
			dev, _ = c.Bind(o, dg)
			if err := o.End(ctx); err != nil {
				c.Release(dev)
				p.release(c)
				return nil, err
			}
		}
	}

	o = c.Begin()
	if p.node.Readable(ParamProps) {
		_ = c.EnumParams(o, p.node, ParamProps)
	}
	if dev != nil && dev.Readable(ParamRoute) {
		_ = c.EnumParams(o, dev, ParamRoute)
	}
	if err := o.End(ctx); err != nil {
		if dev != nil {
			c.Release(dev)
		}
		p.release(c)
		return nil, err
	}

	if dev != nil {
		want, _ := strconv.Atoi(pdev)
		for _, prm := range dev.Params(ParamRoute) {
			r, ok := prm.(Object)
			if !ok {
				continue
			}
			idx, ok1 := r.Prop(RouteIndex).(Int)
			rdev, ok2 := r.Prop(RouteDevice).(Int)
			rprops, ok3 := r.Prop(RouteProps).(Object)
			if !ok1 || !ok2 || !ok3 || int(rdev) != want {
				continue
			}
			if n := channelCount(rprops); n > 0 {
				p.dev, p.routeIndex, p.routeDevice, p.current, p.channels = dev, idx, rdev, rprops, n
				return p, nil
			}
		}
		c.Release(dev)
	}
	for _, prm := range p.node.Params(ParamProps) {
		if pr, ok := prm.(Object); ok {
			if n := channelCount(pr); n > 0 {
				p.current, p.channels = pr, n
				return p, nil
			}
		}
	}
	p.release(c)
	return nil, ErrNoVolume
}

// mix applies Props built for the plan's channel count: on the device Route
// with save=true (so it persists, as WirePlumber does) or on the node.
func (d *Driver) mix(ctx context.Context, c *Client, id int, build func(channels int) []Prop) error {
	p, err := d.planMix(ctx, c, id)
	if err != nil {
		return err
	}
	defer p.release(c)
	props := Object{ObjType: ObjProps, ObjID: ParamProps, Props: build(p.channels)}
	o := c.Begin()
	if p.viaRoute() {
		_ = c.SetParam(o, p.dev, ParamRoute, Object{ObjType: ObjParamRoute, ObjID: ParamRoute, Props: []Prop{
			{Key: RouteIndex, Value: p.routeIndex},
			{Key: RouteDevice, Value: p.routeDevice},
			{Key: RouteProps, Value: props},
			{Key: RouteSave, Value: Bool(true)},
		}})
	} else {
		_ = c.SetParam(o, p.node, ParamProps, props)
	}
	return o.End(ctx)
}

func channelCount(props Object) int {
	if a, ok := props.Prop(PropChannelVolumes).(Array); ok {
		return len(a.Items)
	}
	return 0
}
