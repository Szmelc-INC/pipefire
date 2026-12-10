package pw

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Graph is a point-in-time view of the PipeWire object registry.
//
// Objects carry both the registry id (reused by PipeWire after an object goes
// away) and object.serial (never reused). Anything stored across time, such as
// snapshots, must key by serial or by name, never by id.
type Graph struct {
	Core     Core                   `json:"core"`
	Nodes    []*Node                `json:"nodes"`
	Ports    []*Port                `json:"ports"`
	Links    []*Link                `json:"links"`
	Devices  []*Device              `json:"devices"`
	Clients  []*Client              `json:"clients"`
	Modules  []*Module              `json:"modules"`
	Metadata map[string][]MetaEntry `json:"metadata"`

	nodeByID map[int]*Node
	portByID map[int]*Port
}

// Core describes the PipeWire daemon.
type Core struct {
	Version   string `json:"version"`
	Name      string `json:"name"`
	User      string `json:"user"`
	Host      string `json:"host"`
	Rate      int    `json:"rate"`
	Quantum   int    `json:"quantum"`
	MinQuant  int    `json:"min_quantum"`
	MaxQuant  int    `json:"max_quantum"`
	DaemonPID int    `json:"daemon_pid"`
}

// Node is a PipeWire node: a device endpoint, an application stream, a filter
// or a driver.
type Node struct {
	ID          int     `json:"id"`
	Serial      int     `json:"serial"`
	Name        string  `json:"name"`
	Nick        string  `json:"nick,omitempty"`
	Description string  `json:"description,omitempty"`
	MediaClass  string  `json:"media_class,omitempty"`
	State       string  `json:"state"`
	Error       string  `json:"error,omitempty"`
	AppName     string  `json:"app_name,omitempty"`
	DeviceID    int     `json:"device_id,omitempty"`
	ClientID    int     `json:"client_id,omitempty"`
	Volume      float64 `json:"volume"`
	HasVolume   bool    `json:"has_volume"`
	Mute        bool    `json:"mute"`
	Channels    int     `json:"channels,omitempty"`
	Priority    int     `json:"priority_session,omitempty"`
	Virtual     bool    `json:"virtual,omitempty"`
	Managed     bool    `json:"pipefire_managed,omitempty"`
	// Props holds every node property as a string (for rule matching).
	Props map[string]string `json:"-"`
}

// Label returns the most human-friendly name of the node.
func (n *Node) Label() string {
	for _, s := range []string{n.Description, n.Nick, n.AppName, n.Name} {
		if s != "" {
			return s
		}
	}
	return fmt.Sprintf("node-%d", n.ID)
}

// Kind classifies the node for display and policy.
func (n *Node) Kind() string {
	mc := n.MediaClass
	switch {
	case mc == "Audio/Sink" || mc == "Audio/Duplex":
		return "sink"
	case mc == "Audio/Source" || mc == "Audio/Source/Virtual":
		return "source"
	case strings.HasPrefix(mc, "Stream/Output/Audio"):
		return "playback"
	case strings.HasPrefix(mc, "Stream/Input/Audio"):
		return "capture"
	case strings.HasPrefix(mc, "Video/"):
		return "video"
	case strings.HasPrefix(mc, "Stream/") && strings.Contains(mc, "Video"):
		return "video-stream"
	case strings.HasPrefix(mc, "Midi"):
		return "midi"
	case mc == "":
		return "driver"
	}
	return "other"
}

// IsAudioDevice reports whether the node is a hardware or virtual sink/source.
func (n *Node) IsAudioDevice() bool {
	k := n.Kind()
	return k == "sink" || k == "source"
}

// Port is an input or output port of a node.
type Port struct {
	ID        int    `json:"id"`
	Serial    int    `json:"serial"`
	NodeID    int    `json:"node_id"`
	Name      string `json:"name"`
	Alias     string `json:"alias,omitempty"`
	Direction string `json:"direction"` // "in" or "out"
	Channel   string `json:"channel,omitempty"`
	Monitor   bool   `json:"monitor,omitempty"`
	Physical  bool   `json:"physical,omitempty"`
}

// Link connects an output port to an input port.
type Link struct {
	ID      int    `json:"id"`
	Serial  int    `json:"serial"`
	OutNode int    `json:"out_node"`
	OutPort int    `json:"out_port"`
	InNode  int    `json:"in_node"`
	InPort  int    `json:"in_port"`
	State   string `json:"state"`
	Error   string `json:"error,omitempty"`
}

// Device is a card-like object (ALSA card, Bluetooth device, camera).
type Device struct {
	ID          int       `json:"id"`
	Serial      int       `json:"serial"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	API         string    `json:"api"`
	Bus         string    `json:"bus,omitempty"`
	Profile     *Profile  `json:"profile,omitempty"`
	Profiles    []Profile `json:"profiles,omitempty"`
}

// Label returns the most human-friendly device name.
func (d *Device) Label() string {
	if d.Description != "" {
		return d.Description
	}
	return d.Name
}

// Profile is a device profile such as "output:analog-stereo" or "a2dp-sink".
type Profile struct {
	Index       int    `json:"index"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Priority    int    `json:"priority"`
	Available   string `json:"available,omitempty"`
}

// Client is a process connected to PipeWire.
type Client struct {
	ID         int    `json:"id"`
	AppName    string `json:"app_name"`
	Binary     string `json:"binary,omitempty"`
	PID        int    `json:"pid,omitempty"`
	ConfigName string `json:"config_name,omitempty"`
}

// Module is a loaded PipeWire module.
type Module struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// MetaEntry is one metadata key on one subject.
type MetaEntry struct {
	Subject int    `json:"subject"`
	Key     string `json:"key"`
	Type    string `json:"type,omitempty"`
	Value   string `json:"value"`
}

func (g *Graph) index() {
	g.nodeByID = make(map[int]*Node, len(g.Nodes))
	for _, n := range g.Nodes {
		g.nodeByID[n.ID] = n
	}
	g.portByID = make(map[int]*Port, len(g.Ports))
	for _, p := range g.Ports {
		g.portByID[p.ID] = p
	}
}

// Node returns the node with registry id, or nil.
func (g *Graph) Node(id int) *Node {
	if g.nodeByID == nil {
		g.index()
	}
	return g.nodeByID[id]
}

// Port returns the port with registry id, or nil.
func (g *Graph) Port(id int) *Port {
	if g.portByID == nil {
		g.index()
	}
	return g.portByID[id]
}

// NodeByName returns the node with node.name, or nil.
func (g *Graph) NodeByName(name string) *Node {
	for _, n := range g.Nodes {
		if n.Name == name {
			return n
		}
	}
	return nil
}

// Device returns the device with registry id, or nil.
func (g *Graph) Device(id int) *Device {
	for _, d := range g.Devices {
		if d.ID == id {
			return d
		}
	}
	return nil
}

// PortsOf returns the ports of a node in one direction ("in", "out", or "" for
// both), sorted by id.
func (g *Graph) PortsOf(nodeID int, dir string) []*Port {
	var out []*Port
	for _, p := range g.Ports {
		if p.NodeID == nodeID && (dir == "" || p.Direction == dir) {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// LinkBetween returns the link from port out to port in, or nil.
func (g *Graph) LinkBetween(out, in int) *Link {
	for _, l := range g.Links {
		if l.OutPort == out && l.InPort == in {
			return l
		}
	}
	return nil
}

// Meta returns a metadata value from the named metadata object for subject 0.
func (g *Graph) Meta(name, key string) (string, bool) {
	for _, e := range g.Metadata[name] {
		if e.Subject == 0 && e.Key == key {
			return e.Value, true
		}
	}
	return "", false
}

// DefaultNodeName returns the node.name stored in a default.* metadata key
// such as "default.audio.sink".
func (g *Graph) DefaultNodeName(key string) string {
	v, ok := g.Meta("default", key)
	if !ok {
		return ""
	}
	return metaName(v)
}

// DefaultNode resolves a default.* key to a live node, or nil.
func (g *Graph) DefaultNode(key string) *Node {
	name := g.DefaultNodeName(key)
	if name == "" {
		return nil
	}
	return g.NodeByName(name)
}

// ClientByApp returns the first client whose application.name matches
// (case-insensitive), or nil.
func (g *Graph) ClientByApp(app string) *Client {
	for _, c := range g.Clients {
		if strings.EqualFold(c.AppName, app) {
			return c
		}
	}
	return nil
}

// HasModule reports whether a module with the given name is loaded.
func (g *Graph) HasModule(name string) bool {
	for _, m := range g.Modules {
		if m.Name == name {
			return true
		}
	}
	return false
}

// FindNode resolves a user query to exactly one node. The query may be a
// registry id, "#serial", an exact node.name, or a case-insensitive substring
// of the name, description, nick or application name. Ambiguous substring
// matches return an error that lists the candidates.
func (g *Graph) FindNode(q string) (*Node, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, fmt.Errorf("empty node query")
	}
	if strings.HasPrefix(q, "#") {
		s, err := strconv.Atoi(q[1:])
		if err == nil {
			for _, n := range g.Nodes {
				if n.Serial == s {
					return n, nil
				}
			}
			return nil, &NotFoundError{Kind: "node", Query: q}
		}
	}
	if id, err := strconv.Atoi(q); err == nil {
		if n := g.Node(id); n != nil {
			return n, nil
		}
		return nil, &NotFoundError{Kind: "node", Query: q}
	}
	for _, n := range g.Nodes {
		if n.Name == q {
			return n, nil
		}
	}
	lq := strings.ToLower(q)
	var exact, sub []*Node
	for _, n := range g.Nodes {
		for _, s := range []string{n.Description, n.Nick, n.AppName} {
			if s == "" {
				continue
			}
			ls := strings.ToLower(s)
			if ls == lq {
				exact = append(exact, n)
				break
			}
		}
	}
	if len(exact) == 1 {
		return exact[0], nil
	}
	for _, n := range g.Nodes {
		for _, s := range []string{n.Name, n.Description, n.Nick, n.AppName} {
			if s != "" && strings.Contains(strings.ToLower(s), lq) {
				sub = append(sub, n)
				break
			}
		}
	}
	cands := exact
	if len(cands) == 0 {
		cands = sub
	}
	switch len(cands) {
	case 0:
		return nil, &NotFoundError{Kind: "node", Query: q}
	case 1:
		return cands[0], nil
	}
	names := make([]string, 0, len(cands))
	for _, n := range cands {
		names = append(names, fmt.Sprintf("%d (%s)", n.ID, n.Name))
	}
	return nil, &AmbiguousError{Kind: "node", Query: q, Candidates: names}
}

// FindNodeFiltered is FindNode, but when the query is ambiguous it narrows the
// candidates with keep, then prefers sinks/sources over streams. It resolves
// "ATH" to the headphone sink when the other matches cannot take the link.
func (g *Graph) FindNodeFiltered(q string, keep func(*Node) bool) (*Node, error) {
	n, err := g.FindNode(q)
	var amb *AmbiguousError
	if err == nil || !errors.As(err, &amb) {
		return n, err
	}
	lq := strings.ToLower(strings.TrimSpace(q))
	var cands []*Node
	for _, n := range g.Nodes {
		if !keep(n) {
			continue
		}
		for _, s := range []string{n.Name, n.Description, n.Nick, n.AppName} {
			if s != "" && strings.Contains(strings.ToLower(s), lq) {
				cands = append(cands, n)
				break
			}
		}
	}
	if len(cands) > 1 {
		var dev []*Node
		for _, c := range cands {
			if c.IsAudioDevice() {
				dev = append(dev, c)
			}
		}
		if len(dev) > 0 {
			cands = dev
		}
	}
	if len(cands) == 1 {
		return cands[0], nil
	}
	return nil, err
}

// FindPort resolves "node:port" (port name, alias or channel) or a port id.
func (g *Graph) FindPort(q string, dir string) (*Port, error) {
	if id, err := strconv.Atoi(q); err == nil {
		if p := g.Port(id); p != nil && (dir == "" || p.Direction == dir) {
			return p, nil
		}
		return nil, &NotFoundError{Kind: "port", Query: q}
	}
	i := strings.LastIndex(q, ":")
	if i <= 0 || i == len(q)-1 {
		return nil, &NotFoundError{Kind: "port", Query: q}
	}
	n, err := g.FindNode(q[:i])
	if err != nil {
		return nil, err
	}
	pq := q[i+1:]
	for _, p := range g.PortsOf(n.ID, dir) {
		if p.Name == pq || p.Alias == pq || strings.EqualFold(p.Channel, pq) {
			return p, nil
		}
	}
	return nil, &NotFoundError{Kind: "port", Query: q}
}

// FindDevice resolves a device by id, "#serial", name or description substring.
func (g *Graph) FindDevice(q string) (*Device, error) {
	if strings.HasPrefix(q, "#") {
		if s, err := strconv.Atoi(q[1:]); err == nil {
			for _, d := range g.Devices {
				if d.Serial == s {
					return d, nil
				}
			}
		}
		return nil, &NotFoundError{Kind: "device", Query: q}
	}
	if id, err := strconv.Atoi(q); err == nil {
		if d := g.Device(id); d != nil {
			return d, nil
		}
		return nil, &NotFoundError{Kind: "device", Query: q}
	}
	lq := strings.ToLower(q)
	var cands []*Device
	for _, d := range g.Devices {
		if d.Name == q {
			return d, nil
		}
		if strings.Contains(strings.ToLower(d.Name), lq) || strings.Contains(strings.ToLower(d.Description), lq) {
			cands = append(cands, d)
		}
	}
	switch len(cands) {
	case 0:
		return nil, &NotFoundError{Kind: "device", Query: q}
	case 1:
		return cands[0], nil
	}
	names := make([]string, 0, len(cands))
	for _, d := range cands {
		names = append(names, fmt.Sprintf("%d (%s)", d.ID, d.Name))
	}
	return nil, &AmbiguousError{Kind: "device", Query: q, Candidates: names}
}

// FindProfile resolves a profile by index, exact name or description.
func (d *Device) FindProfile(q string) (*Profile, error) {
	if idx, err := strconv.Atoi(q); err == nil {
		for i := range d.Profiles {
			if d.Profiles[i].Index == idx {
				return &d.Profiles[i], nil
			}
		}
	}
	for i := range d.Profiles {
		if d.Profiles[i].Name == q || strings.EqualFold(d.Profiles[i].Description, q) {
			return &d.Profiles[i], nil
		}
	}
	return nil, &NotFoundError{Kind: "profile", Query: q}
}

// NotFoundError means a query matched nothing.
type NotFoundError struct {
	Kind  string
	Query string
}

func (e *NotFoundError) Error() string { return fmt.Sprintf("no %s matches %q", e.Kind, e.Query) }

// AmbiguousError means a query matched more than one object.
type AmbiguousError struct {
	Kind       string
	Query      string
	Candidates []string
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("%q matches %d %ss: %s", e.Query, len(e.Candidates), e.Kind, strings.Join(e.Candidates, ", "))
}
