package native

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Interface type names (PW_TYPE_INTERFACE_*).
const (
	IfacePrefix   = "PipeWire:Interface:"
	IfaceNode     = IfacePrefix + "Node"
	IfacePort     = IfacePrefix + "Port"
	IfaceLink     = IfacePrefix + "Link"
	IfaceDevice   = IfacePrefix + "Device"
	IfaceClient   = IfacePrefix + "Client"
	IfaceModule   = IfacePrefix + "Module"
	IfaceMetadata = IfacePrefix + "Metadata"
	IfaceRegistry = IfacePrefix + "Registry"
)

// bindVersion is the interface version PipeFire speaks for each type.
var bindVersion = map[string]uint32{
	IfaceNode: 3, IfacePort: 3, IfaceLink: 3, IfaceDevice: 3,
	IfaceClient: 3, IfaceModule: 3, IfaceMetadata: 3,
}

// Global is one registry entry.
type Global struct {
	ID, Permissions, Version uint32
	Type                     string
	Props                    map[string]string
}

// Serial is the global's object.serial (never reused, unlike ids).
func (g Global) Serial() uint64 {
	s, _ := strconv.ParseUint(g.Props["object.serial"], 10, 64)
	return s
}

// Client is a connection with a live view of the registry.
type Client struct {
	*Conn
	regID uint32

	gmu     sync.RWMutex
	globals map[uint32]Global
	order   map[uint32]uint64 // arrival order, like pw-dump lists objects
	nextOrd uint64
}

// Connect dials the PipeWire socket (see SocketCandidates), says hello and
// reads the registry.
func Connect(ctx context.Context, paths []string) (*Client, error) {
	ctx, cancel := deadline(ctx, 5*time.Second)
	defer cancel()
	conn, err := Dial(ctx, paths)
	if err != nil {
		return nil, err
	}
	c := &Client{Conn: conn, globals: map[uint32]Global{}, order: map[uint32]uint64{}}
	if err := conn.hello(ctx); err != nil {
		conn.Close()
		return nil, err
	}
	c.regID = conn.NewID(c.registryEvent)
	if _, err := conn.Send(coreID, coreGetRegistry, func(uint32) Pod {
		return Struct{Int(versionRegistry), Int(int32(c.regID))}
	}); err != nil {
		conn.Close()
		return nil, err
	}
	if err := conn.Sync(ctx); err != nil {
		conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) registryEvent(op uint8, body Pod) {
	s, ok := body.(Struct)
	if !ok || len(s) == 0 {
		return
	}
	id, _ := s[0].(Int)
	switch op {
	case registryEvGlobal:
		if len(s) < 5 {
			return
		}
		perms, _ := s[1].(Int)
		typ, _ := s[2].(String)
		ver, _ := s[3].(Int)
		g := Global{ID: uint32(id), Permissions: uint32(perms), Type: string(typ), Version: uint32(ver), Props: ParseDict(s[4])}
		c.gmu.Lock()
		c.globals[g.ID] = g
		c.nextOrd++
		c.order[g.ID] = c.nextOrd
		c.gmu.Unlock()
	case registryEvGlobalRemove:
		c.gmu.Lock()
		delete(c.globals, uint32(id))
		delete(c.order, uint32(id))
		c.gmu.Unlock()
	}
}

// Globals returns the current registry in the order the server announced it.
func (c *Client) Globals() []Global {
	type entry struct {
		g   Global
		ord uint64
	}
	c.gmu.RLock()
	es := make([]entry, 0, len(c.globals))
	for id, g := range c.globals {
		es = append(es, entry{g, c.order[id]})
	}
	c.gmu.RUnlock()
	sort.Slice(es, func(i, j int) bool { return es[i].ord < es[j].ord })
	out := make([]Global, len(es))
	for i, e := range es {
		out[i] = e.g
	}
	return out
}

// Global returns the registry entry with id.
func (c *Client) Global(id uint32) (Global, bool) {
	c.gmu.RLock()
	defer c.gmu.RUnlock()
	g, ok := c.globals[id]
	return g, ok
}

// Find returns the first global of typ whose props match all of want.
func (c *Client) Find(typ string, want map[string]string) (Global, bool) {
	for _, g := range c.Globals() {
		if g.Type != typ {
			continue
		}
		ok := true
		for k, v := range want {
			if g.Props[k] != v {
				ok = false
				break
			}
		}
		if ok {
			return g, true
		}
	}
	return Global{}, false
}

// Proxy collects what a bound proxy reports: info, params and, for
// metadata, its properties.
type Proxy struct {
	Global Global
	ID     uint32

	mu        sync.Mutex
	info      Struct
	props     map[string]string
	params    map[uint32][]Pod
	paramInfo map[uint32]uint32 // param id -> flags
	meta      []MetaProp
}

// MetaProp is one metadata entry.
type MetaProp struct {
	Subject          uint32
	Key, Type, Value string
	HasValue         bool
}

// Info returns the last info event and the merged props.
func (o *Proxy) Info() (Struct, map[string]string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.info, o.props
}

// Params returns the params received for id.
func (o *Proxy) Params(id uint32) []Pod {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]Pod(nil), o.params[id]...)
}

// Readable reports whether the object lists param id as readable.
func (o *Proxy) Readable(id uint32) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.paramInfo[id]&ParamInfoRead != 0
}

// Meta returns the metadata entries (in arrival order, removals applied).
func (o *Proxy) Meta() []MetaProp {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]MetaProp(nil), o.meta...)
}

// infoLayout gives, per interface, the index of the props dict and the
// params struct in the info event (from protocol-native.c).
var infoLayout = map[string]struct{ props, params int }{
	IfaceNode:   {8, 9},
	IfacePort:   {3, 4},
	IfaceDevice: {2, 3},
	IfaceClient: {2, -1},
	IfaceModule: {5, -1},
	IfaceLink:   {9, -1},
}

func (o *Proxy) event(op uint8, body Pod) {
	s, _ := body.(Struct)
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.Global.Type == IfaceMetadata {
		if op == metadataEvProperty && len(s) >= 4 {
			o.metaEvent(s)
		}
		return
	}
	switch op {
	case objEvInfo:
		l, ok := infoLayout[o.Global.Type]
		if !ok || len(s) <= l.props {
			return
		}
		o.info = s
		if d := ParseDict(s[l.props]); len(d) > 0 || o.props == nil {
			o.props = d
		}
		if l.params >= 0 && len(s) > l.params {
			if ps, ok := s[l.params].(Struct); ok {
				o.paramInfo = map[uint32]uint32{}
				for i := 1; i+1 < len(ps); i += 2 {
					id, _ := ps[i].(ID)
					fl, _ := ps[i+1].(Int)
					o.paramInfo[uint32(id)] = uint32(fl)
				}
			}
		}
	case objEvParam:
		// Struct(Int seq, Id id, Int index, Int next, Pod param)
		if len(s) < 5 {
			return
		}
		id, _ := s[1].(ID)
		if o.params == nil {
			o.params = map[uint32][]Pod{}
		}
		o.params[uint32(id)] = append(o.params[uint32(id)], s[4])
	}
}

func (o *Proxy) metaEvent(s Struct) {
	subj, _ := s[0].(Int)
	str := func(p Pod) (string, bool) {
		v, ok := p.(String)
		return string(v), ok
	}
	key, hasKey := str(s[1])
	typ, _ := str(s[2])
	val, hasVal := str(s[3])
	// A NULL key clears every entry of the subject; a NULL value removes key.
	kept := o.meta[:0]
	for _, m := range o.meta {
		if m.Subject == uint32(subj) && (!hasKey || m.Key == key) {
			continue
		}
		kept = append(kept, m)
	}
	o.meta = kept
	if hasKey && hasVal {
		o.meta = append(o.meta, MetaProp{Subject: uint32(subj), Key: key, Type: typ, Value: val, HasValue: true})
	}
}

// Bind binds global g as part of op and returns the object that collects
// its events. Errors about the bind (ESTALE, ENOENT) are reported by op.
func (c *Client) Bind(op *Op, g Global) (*Proxy, error) {
	ver := min(g.Version, bindVersion[g.Type])
	if ver == 0 {
		ver = 3
	}
	o := &Proxy{Global: g}
	o.ID = c.NewID(o.event)
	op.Watch(o.ID) // bind errors carry the new proxy's id
	err := op.Send(c.regID, registryBind, func(uint32) Pod {
		return Struct{Int(int32(g.ID)), String(g.Type), Int(int32(ver)), Int(int32(o.ID))}
	})
	return o, err
}

// EnumParams asks a bound node, device or port for all params of id.
func (c *Client) EnumParams(op *Op, o *Proxy, id uint32) error {
	return op.Send(o.ID, objEnumParams, func(seq uint32) Pod {
		return Struct{Int(int32(seq | asyncBit)), ID(id), Int(0), Int(-1), None{}}
	})
}

// SetParam sets a param on a bound node or device.
func (c *Client) SetParam(op *Op, o *Proxy, id uint32, param Pod) error {
	return op.Send(o.ID, objSetParam, func(uint32) Pod {
		return Struct{ID(id), Int(0), param}
	})
}

// Release drops our proxy (Core::Destroy). The global is untouched.
func (c *Client) Release(o *Proxy) {
	_, _ = c.Send(coreID, coreDestroy, func(uint32) Pod { return Struct{Int(int32(o.ID))} })
}

// DestroyGlobal asks the server to destroy a global (a link, ...).
func (c *Client) DestroyGlobal(op *Op, id uint32) error {
	return op.Send(c.regID, registryDestroy, func(uint32) Pod { return Struct{Int(int32(id))} })
}

// CreateObject creates an object through a factory (e.g. link-factory) and
// returns the new proxy id.
func (c *Client) CreateObject(op *Op, factory, typ string, version uint32, props map[string]string) (uint32, error) {
	id := c.NewID(nil)
	op.Watch(id)
	err := op.Send(coreID, coreCreateObject, func(uint32) Pod {
		return Struct{String(factory), String(typ), Int(int32(version)), Dict(props), Int(int32(id))}
	})
	return id, err
}

// SetMetadata sets (or, with value nil, removes) a metadata property.
func (c *Client) SetMetadata(op *Op, o *Proxy, subject uint32, key string, typ, value *string) error {
	opt := func(s *string) Pod {
		if s == nil {
			return None{}
		}
		return String(*s)
	}
	return op.Send(o.ID, metadataSetProperty, func(uint32) Pod {
		return Struct{Int(int32(subject)), String(key), opt(typ), opt(value)}
	})
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// shortType strips the interface prefix ("PipeWire:Interface:Node" -> "Node").
func shortType(t string) string { return strings.TrimPrefix(t, IfacePrefix) }
