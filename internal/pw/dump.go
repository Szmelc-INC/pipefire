package pw

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// rawObject mirrors one entry of the pw-dump JSON array.
type rawObject struct {
	ID       int             `json:"id"`
	Type     string          `json:"type"`
	Info     json.RawMessage `json:"info"`
	Props    map[string]any  `json:"props"`
	Metadata []DumpMeta      `json:"metadata"`
}

// DumpObject is one registry object in the shape pw-dump prints it. Both
// drivers produce these (the tools driver by parsing pw-dump, the native one
// from protocol events) and BuildGraph turns them into a Graph.
type DumpObject struct {
	ID       int
	Type     string         // "PipeWire:Interface:Node", ...
	Info     DumpInfo       // info block (zero for objects without one)
	Props    map[string]any // global (registry) props
	Metadata []DumpMeta
}

// DumpMeta is one metadata property; Value is JSON (a string or, for
// Spa:String:JSON entries, the parsed value).
type DumpMeta struct {
	Subject int             `json:"subject"`
	Key     string          `json:"key"`
	Type    string          `json:"type"`
	Value   json.RawMessage `json:"value"`
}

// DumpInfo is an object's info block.
type DumpInfo struct {
	Version   string                      `json:"version"`
	Name      string                      `json:"name"`
	UserName  string                      `json:"user-name"`
	HostName  string                      `json:"host-name"`
	State     string                      `json:"state"`
	Error     *string                     `json:"error"`
	Direction string                      `json:"direction"`
	OutNode   int                         `json:"output-node-id"`
	OutPort   int                         `json:"output-port-id"`
	InNode    int                         `json:"input-node-id"`
	InPort    int                         `json:"input-port-id"`
	Props     map[string]any              `json:"props"`
	Params    map[string][]map[string]any `json:"params"`
}

// ParseDump parses the JSON array printed by `pw-dump`.
func ParseDump(data []byte) (*Graph, error) {
	var raw []rawObject
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse pw-dump output: %w", err)
	}
	objs := make([]DumpObject, 0, len(raw))
	for _, o := range raw {
		var info DumpInfo
		if len(o.Info) > 0 && string(o.Info) != "null" {
			// Params hold heterogeneous values; a failed decode of one object
			// must not sink the whole dump, so decode leniently.
			if err := json.Unmarshal(o.Info, &info); err != nil {
				info = lenientInfo(o.Info)
			}
		}
		objs = append(objs, DumpObject{ID: o.ID, Type: o.Type, Info: info, Props: o.Props, Metadata: o.Metadata})
	}
	return BuildGraph(objs), nil
}

// BuildGraph turns registry objects into the graph model.
func BuildGraph(objs []DumpObject) *Graph {
	g := &Graph{Metadata: map[string][]MetaEntry{}}
	for _, o := range objs {
		info := o.Info
		p := info.Props
		switch strings.TrimPrefix(o.Type, "PipeWire:Interface:") {
		case "Core":
			g.Core = Core{
				Version:   info.Version,
				Name:      info.Name,
				User:      info.UserName,
				Host:      info.HostName,
				Rate:      propInt(p, "default.clock.rate"),
				Quantum:   propInt(p, "default.clock.quantum"),
				MinQuant:  propInt(p, "default.clock.min-quantum"),
				MaxQuant:  propInt(p, "default.clock.max-quantum"),
				DaemonPID: propInt(p, "application.process.id"),
			}
		case "Node":
			n := &Node{
				ID:          o.ID,
				Serial:      propInt(p, "object.serial"),
				Name:        propStr(p, "node.name"),
				Nick:        propStr(p, "node.nick"),
				Description: propStr(p, "node.description"),
				MediaClass:  propStr(p, "media.class"),
				State:       info.State,
				AppName:     propStr(p, "application.name"),
				DeviceID:    propInt(p, "device.id"),
				ClientID:    propInt(p, "client.id"),
				Channels:    propInt(p, "audio.channels"),
				Priority:    propInt(p, "priority.session"),
				Virtual:     propBool(p, "node.virtual") || propStr(p, "factory.name") == "support.null-audio-sink",
				Managed:     propBool(p, "pipefire.managed"),
				Props:       make(map[string]string, len(p)),
			}
			for k, v := range p {
				if s := anyStr(v); s != "" {
					n.Props[k] = s
				}
			}
			if info.Error != nil {
				n.Error = *info.Error
			}
			for _, pr := range info.Params["Props"] {
				vols, ok := pr["channelVolumes"].([]any)
				if !ok || len(vols) == 0 {
					continue
				}
				var sum float64
				for _, v := range vols {
					f, _ := v.(float64)
					sum += f
				}
				// PipeWire stores linear volume; wpctl and mixers show the
				// cubic root, so do the same.
				n.Volume = math.Cbrt(sum / float64(len(vols)))
				n.HasVolume = true
				n.Mute, _ = pr["mute"].(bool)
				break
			}
			g.Nodes = append(g.Nodes, n)
		case "Port":
			dir := "in"
			if info.Direction == "output" || propStr(p, "port.direction") == "out" {
				dir = "out"
			}
			g.Ports = append(g.Ports, &Port{
				ID:        o.ID,
				Serial:    propInt(p, "object.serial"),
				NodeID:    propInt(p, "node.id"),
				Name:      propStr(p, "port.name"),
				Alias:     propStr(p, "port.alias"),
				Direction: dir,
				Channel:   propStr(p, "audio.channel"),
				Monitor:   propBool(p, "port.monitor"),
				Physical:  propBool(p, "port.physical"),
			})
		case "Link":
			l := &Link{
				ID:      o.ID,
				Serial:  propInt(p, "object.serial"),
				OutNode: info.OutNode,
				OutPort: info.OutPort,
				InNode:  info.InNode,
				InPort:  info.InPort,
				State:   info.State,
			}
			if info.Error != nil {
				l.Error = *info.Error
			}
			g.Links = append(g.Links, l)
		case "Device":
			d := &Device{
				ID:          o.ID,
				Serial:      propInt(p, "object.serial"),
				Name:        propStr(p, "device.name"),
				Description: propStr(p, "device.description"),
				API:         propStr(p, "device.api"),
				Bus:         propStr(p, "device.bus"),
			}
			if cur := info.Params["Profile"]; len(cur) > 0 {
				pr := toProfile(cur[0])
				d.Profile = &pr
			}
			for _, e := range info.Params["EnumProfile"] {
				d.Profiles = append(d.Profiles, toProfile(e))
			}
			g.Devices = append(g.Devices, d)
		case "Client":
			g.Clients = append(g.Clients, &Client{
				ID:         o.ID,
				AppName:    propStr(p, "application.name"),
				Binary:     propStr(p, "application.process.binary"),
				PID:        propInt(p, "application.process.id"),
				ConfigName: propStr(p, "config.name"),
			})
		case "Module":
			g.Modules = append(g.Modules, &Module{ID: o.ID, Name: info.Name})
		case "Metadata":
			name := propStr(o.Props, "metadata.name")
			if name == "" {
				continue
			}
			entries := make([]MetaEntry, 0, len(o.Metadata))
			for _, m := range o.Metadata {
				entries = append(entries, MetaEntry{Subject: m.Subject, Key: m.Key, Type: m.Type, Value: rawValue(m.Value)})
			}
			g.Metadata[name] = append(g.Metadata[name], entries...)
		}
	}
	g.index()
	return g
}

// lenientInfo decodes the scalar fields of an info block even when params
// contain shapes the strict struct cannot hold.
func lenientInfo(b json.RawMessage) DumpInfo {
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	var ri DumpInfo
	ri.Props, _ = m["props"].(map[string]any)
	ri.State, _ = m["state"].(string)
	ri.Direction, _ = m["direction"].(string)
	ri.Name, _ = m["name"].(string)
	ri.Version, _ = m["version"].(string)
	if e, ok := m["error"].(string); ok {
		ri.Error = &e
	}
	ri.OutNode = anyInt(m["output-node-id"])
	ri.OutPort = anyInt(m["output-port-id"])
	ri.InNode = anyInt(m["input-node-id"])
	ri.InPort = anyInt(m["input-port-id"])
	return ri
}

func toProfile(m map[string]any) Profile {
	return Profile{
		Index:       anyInt(m["index"]),
		Name:        anyStr(m["name"]),
		Description: anyStr(m["description"]),
		Priority:    anyInt(m["priority"]),
		Available:   anyStr(m["available"]),
	}
}

func rawValue(b json.RawMessage) string {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		return ""
	}
	var str string
	if json.Unmarshal(b, &str) == nil {
		return str
	}
	return s
}

// metaName extracts "name" from a metadata JSON value like {"name":"x"}.
func metaName(v string) string {
	var obj struct {
		Name string `json:"name"`
	}
	if json.Unmarshal([]byte(v), &obj) == nil && obj.Name != "" {
		return obj.Name
	}
	return ""
}

func propStr(p map[string]any, k string) string { return anyStr(p[k]) }
func propInt(p map[string]any, k string) int    { return anyInt(p[k]) }

func propBool(p map[string]any, k string) bool {
	switch v := p[k].(type) {
	case bool:
		return v
	case string:
		return v == "true" || v == "1"
	case float64:
		return v != 0
	}
	return false
}

func anyStr(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	}
	return ""
}

func anyInt(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case string:
		i, _ := strconv.Atoi(t)
		return i
	}
	return 0
}
