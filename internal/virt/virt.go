// Package virt describes PipeFire-managed virtual nodes (null sinks, virtual
// sources, loopbacks and filter-chains) and renders them as PipeWire drop-in
// config files.
//
// Every managed file lives in $XDG_CONFIG_HOME/pipewire/pipewire.conf.d as
// "60-pipefire-<name>.conf" and carries its Spec as a one-line JSON comment,
// so PipeFire can list, show and remove exactly the files it wrote and never
// touches anything else. The package is pure: it renders and parses bytes;
// callers do the I/O through internal/paths.
package virt

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Kind is the type of virtual node.
type Kind string

// Supported kinds.
const (
	Sink     Kind = "sink"     // null sink: apps play into it, its monitor can be recorded
	Source   Kind = "source"   // virtual microphone: link audio into it, apps record from it
	Loopback Kind = "loopback" // libpipewire-module-loopback
	Filter   Kind = "filter"   // libpipewire-module-filter-chain with a builtin preset
)

// Kinds lists every kind in help order.
var Kinds = []Kind{Sink, Source, Loopback, Filter}

// Loopback and filter modes: which side is exposed as a device.
const (
	ModeSink   = "sink"   // capture side is an Audio/Sink apps can pick
	ModeSource = "source" // playback side is an Audio/Source apps can record
	ModeBridge = "bridge" // plain stream pair from --from to --to (loopback only)
)

// Filter presets (all use PipeWire's builtin filter-graph plugin, no LADSPA).
const (
	PresetGain     = "gain"
	PresetLowpass  = "lowpass"
	PresetHighpass = "highpass"
)

// Presets lists the filter presets in help order.
var Presets = []string{PresetGain, PresetLowpass, PresetHighpass}

// Spec is everything needed to render one managed drop-in.
type Spec struct {
	Kind        Kind     `json:"kind"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Channels    []string `json:"channels"`
	Mode        string   `json:"mode,omitempty"`      // loopback / filter
	From        string   `json:"from,omitempty"`      // capture target.object
	FromSink    bool     `json:"from_sink,omitempty"` // capture a sink's monitor (the default sink when From is empty)
	To          string   `json:"to,omitempty"`        // playback target.object
	Delay       float64  `json:"delay,omitempty"`     // loopback, seconds
	Preset      string   `json:"preset,omitempty"`    // filter
	Freq        float64  `json:"freq,omitempty"`      // filter lowpass/highpass, Hz
	Q           float64  `json:"q,omitempty"`         // filter lowpass/highpass
	GainDB      float64  `json:"gain_db,omitempty"`   // filter gain, dB
}

// FilePrefix starts every managed drop-in file name.
const FilePrefix = "60-pipefire-"

// specMarker starts the comment line that stores the Spec.
const specMarker = "# pipefire-spec: "

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,47}$`)

// positions are the channel names PipeWire accepts in audio.position.
var positions = map[string]bool{}

func init() {
	for _, p := range strings.Fields("MONO FL FR FC LFE SL SR FLC FRC RC RL RR TC TFL TFC TFR TRL TRC TRR " +
		"RLC RRC FLW FRW LFE2 FLH FCH FRH TFLC TFRC TSL TSR LLFE RLFE BC BLC BRC") {
		positions[p] = true
	}
	for i := 0; i < 64; i++ {
		positions["AUX"+strconv.Itoa(i)] = true
	}
}

// ParseChannels turns "stereo", "mono", "5.1", "7.1" or a comma list such as
// "FL,FR,FC" into audio positions.
func ParseChannels(s string) ([]string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "stereo", "2":
		return []string{"FL", "FR"}, nil
	case "mono", "1":
		return []string{"MONO"}, nil
	case "5.1", "6":
		return []string{"FL", "FR", "FC", "LFE", "RL", "RR"}, nil
	case "7.1", "8":
		return []string{"FL", "FR", "FC", "LFE", "RL", "RR", "SL", "SR"}, nil
	}
	var out []string
	seen := map[string]bool{}
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		p := strings.ToUpper(f)
		if !positions[p] {
			return nil, fmt.Errorf("unknown channel position %q (use stereo, mono, 5.1, 7.1 or names like FL,FR)", f)
		}
		if seen[p] {
			return nil, fmt.Errorf("channel %s listed twice", p)
		}
		seen[p] = true
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, errors.New("no channels given")
	}
	return out, nil
}

// ValidName reports whether name can be used for a managed node.
func ValidName(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("invalid name %q: use 1-48 letters, digits, '-' or '_', starting with a letter or digit", name)
	}
	return nil
}

// plainText rejects control characters (newlines included) so a value can
// always be written as one quoted config string.
func plainText(field, s string) error {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s must not contain control characters or newlines", field)
		}
	}
	if len(s) > 256 {
		return fmt.Errorf("%s is longer than 256 bytes", field)
	}
	return nil
}

// Validate checks the spec and fills defaults (mode, channels, filter
// parameters). It must be called before Render.
func (s *Spec) Validate() error {
	if err := ValidName(s.Name); err != nil {
		return err
	}
	if err := plainText("description", s.Description); err != nil {
		return err
	}
	for f, v := range map[string]string{"--from": s.From, "--to": s.To} {
		if err := plainText(f, v); err != nil {
			return err
		}
	}
	if len(s.Channels) == 0 {
		s.Channels = []string{"FL", "FR"}
	}
	for _, c := range s.Channels {
		if !positions[c] {
			return fmt.Errorf("unknown channel position %q", c)
		}
	}
	finite := func(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }
	switch s.Kind {
	case Sink, Source:
		if s.Mode != "" || s.From != "" || s.FromSink || s.To != "" || s.Delay != 0 || s.Preset != "" {
			return fmt.Errorf("a %s takes only a name, --description and --channels", s.Kind)
		}
	case Loopback:
		if s.Mode == "" {
			s.Mode = ModeSink
		}
		if s.Mode != ModeSink && s.Mode != ModeSource && s.Mode != ModeBridge {
			return fmt.Errorf("invalid loopback mode %q (want sink, source or bridge)", s.Mode)
		}
		if !finite(s.Delay) || s.Delay < 0 || s.Delay > 10 {
			return errors.New("--delay must be between 0 and 10 seconds")
		}
		if s.Preset != "" {
			return errors.New("--preset applies only to filters")
		}
	case Filter:
		if s.Mode == "" {
			s.Mode = ModeSink
		}
		if s.Mode != ModeSink && s.Mode != ModeSource {
			return fmt.Errorf("invalid filter mode %q (want sink or source)", s.Mode)
		}
		if s.Delay != 0 {
			return errors.New("--delay applies only to loopbacks")
		}
		if !finite(s.Freq) || !finite(s.Q) || !finite(s.GainDB) {
			return errors.New("filter parameters must be finite numbers")
		}
		switch s.Preset {
		case PresetGain:
			if s.GainDB < -60 || s.GainDB > 24 {
				return errors.New("--gain must be between -60 and +24 dB")
			}
			s.Freq, s.Q = 0, 0
		case PresetLowpass, PresetHighpass:
			if s.Freq == 0 {
				s.Freq = map[string]float64{PresetLowpass: 8000, PresetHighpass: 80}[s.Preset]
			}
			if s.Q == 0 {
				s.Q = 0.707
			}
			if s.Freq < 10 || s.Freq > 24000 {
				return errors.New("--freq must be between 10 and 24000 Hz")
			}
			if s.Q < 0.1 || s.Q > 20 {
				return errors.New("--q must be between 0.1 and 20")
			}
			s.GainDB = 0
		default:
			return fmt.Errorf("unknown filter preset %q (want %s)", s.Preset, strings.Join(Presets, ", "))
		}
	default:
		return fmt.Errorf("unknown kind %q", s.Kind)
	}
	if s.Kind == Loopback || s.Kind == Filter {
		if s.Mode == ModeSink && (s.From != "" || s.FromSink) {
			return errors.New("in sink mode apps play into the node; --from applies to source and bridge modes")
		}
		if s.Mode == ModeSource && s.To != "" {
			return errors.New("in source mode apps record from the node; --to applies to sink and bridge modes")
		}
	}
	return nil
}

// FileName is the drop-in file name for name.
func FileName(name string) string { return FilePrefix + name + ".conf" }

// NodeNames returns every node.name the spec creates; all must be unique in
// the graph.
func (s Spec) NodeNames() []string {
	in, out := s.sides()
	var r []string
	for _, n := range []string{in, out} {
		if n != "" {
			r = append(r, n)
		}
	}
	return r
}

// DeviceName is the node users pick in their apps (or link to).
func (s Spec) DeviceName() string {
	if s.Mode == ModeBridge {
		in, _ := s.sides()
		return in
	}
	return s.Name
}

// sides returns the capture and playback node names.
func (s Spec) sides() (capture, playback string) {
	switch s.Kind {
	case Sink, Source:
		return s.Name, ""
	}
	switch s.Mode {
	case ModeSink:
		return s.Name, s.Name + ".output"
	case ModeSource:
		return s.Name + ".input", s.Name
	}
	return s.Name + ".input", s.Name + ".output"
}

func (s Spec) description() string {
	if s.Description != "" {
		return s.Description
	}
	return s.Name
}

// Summary is a one-line human description.
func (s Spec) Summary() string {
	var b strings.Builder
	switch s.Kind {
	case Sink:
		b.WriteString("virtual sink")
	case Source:
		b.WriteString("virtual source")
	case Loopback:
		b.WriteString("loopback (" + s.Mode + ")")
	case Filter:
		b.WriteString("filter " + s.Preset + " (" + s.Mode + ")")
		switch s.Preset {
		case PresetGain:
			fmt.Fprintf(&b, " %+gdB", s.GainDB)
		default:
			fmt.Fprintf(&b, " %gHz Q%g", s.Freq, s.Q)
		}
	}
	switch {
	case s.From != "":
		b.WriteString(" from " + s.From)
		if s.FromSink {
			b.WriteString(" (monitor)")
		}
	case s.FromSink:
		b.WriteString(" from the default output (monitor)")
	}
	if s.To != "" {
		b.WriteString(" to " + s.To)
	}
	if s.Delay > 0 {
		fmt.Fprintf(&b, " delay %gs", s.Delay)
	}
	b.WriteString(" · " + strings.Join(s.Channels, ","))
	return b.String()
}

// quote renders s as a double-quoted SPA-JSON string. Validate has already
// rejected control characters; quotes and backslashes are escaped so no
// value can break out of its string.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		if r == '"' || r == '\\' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	b.WriteByte('"')
	return b.String()
}

func num(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// writer builds indented SPA-JSON.
type writer struct {
	b     strings.Builder
	depth int
}

func (w *writer) line(format string, args ...any) {
	w.b.WriteString(strings.Repeat("    ", w.depth))
	fmt.Fprintf(&w.b, format, args...)
	w.b.WriteByte('\n')
}
func (w *writer) open(format string, args ...any) { w.line(format, args...); w.depth++ }
func (w *writer) close(s string)                  { w.depth--; w.line("%s", s) }
func (w *writer) kv(k, v string)                  { w.line("%-20s = %s", k, v) }

// Render returns the drop-in file content. s must be validated.
func Render(s Spec) ([]byte, error) {
	meta, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	w := &writer{}
	w.line("# Managed by pipefire. Do not edit by hand: changes are lost on re-create.")
	w.line("# Remove with: pipefire virtual remove %s", s.Name)
	w.line("%s%s", specMarker, meta)
	w.line("")
	pos := "[ " + strings.Join(s.Channels, " ") + " ]"
	capture, playback := s.sides()
	switch s.Kind {
	case Sink, Source:
		w.open("context.objects = [")
		w.open("{   factory = adapter")
		w.open("args = {")
		w.kv("factory.name", "support.null-audio-sink")
		w.kv("node.name", quote(capture))
		w.kv("node.description", quote(s.description()))
		if s.Kind == Sink {
			w.kv("media.class", quote("Audio/Sink"))
			w.kv("monitor.channel-volumes", "true")
		} else {
			w.kv("media.class", quote("Audio/Source/Virtual"))
			w.kv("monitor.passthrough", "true")
		}
		w.kv("audio.position", pos)
		w.close("}")
		w.close("}")
		w.close("]")
	case Loopback, Filter:
		w.open("context.modules = [")
		if s.Kind == Loopback {
			w.open("{   name = libpipewire-module-loopback")
		} else {
			w.open("{   name = libpipewire-module-filter-chain")
		}
		w.open("args = {")
		w.kv("node.description", quote(s.description()))
		w.kv("media.name", quote(s.description()))
		if s.Kind == Filter {
			w.kv("audio.channels", strconv.Itoa(len(s.Channels)))
			renderGraph(w, s)
		}
		w.kv("audio.position", pos)
		if s.Delay > 0 {
			w.kv("target.delay.sec", num(s.Delay))
		}
		w.open("capture.props = {")
		w.kv("node.name", quote(capture))
		// Passive links do not make the graph run: the side that is not
		// the exposed device is passive in sink/source mode so idle devices
		// can suspend; a bridge is an explicit forward and stays active.
		switch s.Mode {
		case ModeSink:
			w.kv("media.class", quote("Audio/Sink"))
		case ModeSource:
			w.kv("node.passive", "true")
		}
		if s.From != "" {
			w.kv("target.object", quote(s.From))
			w.kv("node.dont-reconnect", "true")
		}
		if s.FromSink {
			w.kv("stream.capture.sink", "true")
		}
		w.close("}")
		w.open("playback.props = {")
		w.kv("node.name", quote(playback))
		switch s.Mode {
		case ModeSource:
			w.kv("media.class", quote("Audio/Source"))
		case ModeSink:
			w.kv("node.passive", "true")
		}
		if s.To != "" {
			w.kv("target.object", quote(s.To))
			w.kv("node.dont-reconnect", "true")
		}
		w.close("}")
		w.close("}")
		w.close("}")
		w.close("]")
	}
	return []byte(w.b.String()), nil
}

// renderGraph writes the filter.graph of a filter preset. Builtin plugins are
// mono; filter-chain duplicates the graph for every channel.
func renderGraph(w *writer, s Spec) {
	w.open("filter.graph = {")
	w.open("nodes = [")
	w.open("{")
	w.kv("type", "builtin")
	w.kv("name", "pf")
	in, out := "pf:In", "pf:Out"
	switch s.Preset {
	case PresetGain:
		w.kv("label", "mixer")
		w.kv("control", fmt.Sprintf(`{ "Gain 1" = %s }`, num(math.Round(math.Pow(10, s.GainDB/20)*1e6)/1e6)))
		in = "pf:In 1"
	case PresetLowpass, PresetHighpass:
		w.kv("label", "bq_"+s.Preset)
		w.kv("control", fmt.Sprintf(`{ "Freq" = %s "Q" = %s }`, num(s.Freq), num(s.Q)))
	}
	w.close("}")
	w.close("]")
	w.kv("inputs", "[ "+quote(in)+" ]")
	w.kv("outputs", "[ "+quote(out)+" ]")
	w.close("}")
}

// Parse extracts the Spec from a managed file's content.
func Parse(data []byte) (Spec, error) {
	for _, l := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(l, specMarker); ok {
			var s Spec
			if err := json.Unmarshal([]byte(rest), &s); err != nil {
				return Spec{}, fmt.Errorf("unreadable pipefire-spec line: %w", err)
			}
			if err := s.Validate(); err != nil {
				return Spec{}, err
			}
			return s, nil
		}
	}
	return Spec{}, errors.New("not a pipefire-managed file (no pipefire-spec line)")
}

// Entry is one file found in the drop-in directory.
type Entry struct {
	Path string `json:"path"`
	Spec *Spec  `json:"spec,omitempty"`
	Err  string `json:"error,omitempty"`
}

// Scan parses the managed files among files (base name → content). Files
// without the managed prefix are ignored; files with the prefix that do not
// parse, or whose name does not match their spec, are returned with Err set
// and are never touched by remove.
func Scan(dir string, files map[string][]byte) []Entry {
	var names []string
	for n := range files {
		if strings.HasPrefix(n, FilePrefix) && strings.HasSuffix(n, ".conf") {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var out []Entry
	for _, n := range names {
		e := Entry{Path: dir + "/" + n}
		s, err := Parse(files[n])
		switch {
		case err != nil:
			e.Err = err.Error()
		case FileName(s.Name) != n:
			e.Err = fmt.Sprintf("file name does not match its spec name %q", s.Name)
		default:
			e.Spec = &s
		}
		out = append(out, e)
	}
	return out
}
