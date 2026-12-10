package pw

import (
	"context"
	"sort"
	"strconv"
)

// Tool names the adapter depends on. Each one maps to a capability so a
// missing program disables only the features that need it.
const (
	ToolDump     = "pw-dump"
	ToolLink     = "pw-link"
	ToolMetadata = "pw-metadata"
	ToolTop      = "pw-top"
	ToolWpctl    = "wpctl"
	ToolCli      = "pw-cli"
	ToolJack     = "pw-jack"
	ToolConfig   = "pw-config"
)

// AllTools lists every external program the adapter can use, with the feature
// it powers.
var AllTools = []struct {
	Name     string
	Feature  string
	Required bool
}{
	{ToolDump, "graph inspection (status, graph, devices, doctor)", true},
	{ToolLink, "link / unlink", false},
	{ToolMetadata, "defaults, clock settings, snapshots", false},
	{ToolWpctl, "volume, mute, default device, profiles", false},
	{ToolTop, "live DSP load and xruns (top)", false},
	{ToolCli, "low-level object control", false},
	{ToolJack, "JACK bridge for pro-audio apps", false},
	{ToolConfig, "syntax check of virtual node drop-ins", false},
}

// Backend performs operations against the PipeWire stack.
type Backend struct {
	R Runner
}

// New returns a Backend using r, or the real ExecRunner when r is nil.
func New(r Runner) *Backend {
	if r == nil {
		r = ExecRunner{}
	}
	return &Backend{R: r}
}

// Capabilities reports which tools are available.
func (b *Backend) Capabilities() map[string]bool {
	out := make(map[string]bool, len(AllTools))
	for _, t := range AllTools {
		out[t.Name] = b.R.Has(t.Name)
	}
	return out
}

// Dump reads the whole registry.
func (b *Backend) Dump(ctx context.Context) (*Graph, error) {
	out, err := b.R.Run(ctx, ToolDump)
	if err != nil {
		return nil, err
	}
	return ParseDump(out)
}

// Link connects an output port to an input port (registry ids).
func (b *Backend) Link(ctx context.Context, outPort, inPort int) error {
	_, err := b.R.Run(ctx, ToolLink, strconv.Itoa(outPort), strconv.Itoa(inPort))
	return err
}

// Unlink destroys a link by registry id.
func (b *Backend) Unlink(ctx context.Context, linkID int) error {
	_, err := b.R.Run(ctx, ToolLink, "-d", strconv.Itoa(linkID))
	return err
}

// SetMetadata writes key=value on subject in the named metadata object.
func (b *Backend) SetMetadata(ctx context.Context, name string, subject int, key, value, typ string) error {
	args := []string{"-n", name, strconv.Itoa(subject), key, value}
	if typ != "" {
		args = append(args, typ)
	}
	_, err := b.R.Run(ctx, ToolMetadata, args...)
	return err
}

// DeleteMetadata removes key on subject in the named metadata object.
func (b *Backend) DeleteMetadata(ctx context.Context, name string, subject int, key string) error {
	_, err := b.R.Run(ctx, ToolMetadata, "-n", name, "-d", strconv.Itoa(subject), key)
	return err
}

// SetMute sets the mute state of a node.
func (b *Backend) SetMute(ctx context.Context, id int, mute bool) error {
	v := "0"
	if mute {
		v = "1"
	}
	_, err := b.R.Run(ctx, ToolWpctl, "set-mute", strconv.Itoa(id), v)
	return err
}

// SetVolume sets the volume of a node (1.0 = 100%, cubic scale like wpctl).
func (b *Backend) SetVolume(ctx context.Context, id int, vol float64) error {
	if vol < 0 {
		vol = 0
	}
	_, err := b.R.Run(ctx, ToolWpctl, "set-volume", strconv.Itoa(id), strconv.FormatFloat(vol, 'f', 3, 64))
	return err
}

// SetDefault makes a node the default sink or source.
func (b *Backend) SetDefault(ctx context.Context, id int) error {
	_, err := b.R.Run(ctx, ToolWpctl, "set-default", strconv.Itoa(id))
	return err
}

// SetProfile switches a device to the profile with the given index.
func (b *Backend) SetProfile(ctx context.Context, deviceID, index int) error {
	_, err := b.R.Run(ctx, ToolWpctl, "set-profile", strconv.Itoa(deviceID), strconv.Itoa(index))
	return err
}

// Top samples per-node DSP statistics.
func (b *Backend) Top(ctx context.Context) ([]TopRow, error) {
	out, err := b.R.Run(ctx, ToolTop, "-b", "-n", "3")
	if err != nil && len(out) == 0 {
		return nil, err
	}
	return ParseTop(out), nil
}

// BestProfile returns the available profile with the highest priority whose
// name passes keep, or nil.
func BestProfile(d *Device, keep func(Profile) bool) *Profile {
	var c []Profile
	for _, p := range d.Profiles {
		if p.Name == "off" || p.Available == "no" {
			continue
		}
		if keep == nil || keep(p) {
			c = append(c, p)
		}
	}
	if len(c) == 0 {
		return nil
	}
	sort.SliceStable(c, func(i, j int) bool { return c[i].Priority > c[j].Priority })
	return &c[0]
}
