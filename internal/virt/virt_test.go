package virt

import (
	"strings"
	"testing"
)

func mustRender(t *testing.T, s Spec) string {
	t.Helper()
	if err := s.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	b, err := Render(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func contains(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
}

func TestRenderSink(t *testing.T) {
	got := mustRender(t, Spec{Kind: Sink, Name: "stream-mix", Description: "Stream mix"})
	contains(t, got,
		"context.objects = [",
		"factory.name         = support.null-audio-sink",
		`node.name            = "stream-mix"`,
		`node.description     = "Stream mix"`,
		`media.class          = "Audio/Sink"`,
		"audio.position       = [ FL FR ]",
	)
	if strings.Contains(got, "context.modules") {
		t.Error("a null sink is an object, not a module")
	}
}

func TestRenderSource(t *testing.T) {
	got := mustRender(t, Spec{Kind: Source, Name: "vmic", Channels: []string{"MONO"}})
	contains(t, got, `media.class          = "Audio/Source/Virtual"`, "audio.position       = [ MONO ]", `node.description     = "vmic"`)
}

func TestRenderLoopbackModes(t *testing.T) {
	sink := mustRender(t, Spec{Kind: Loopback, Name: "music", To: "alsa_output.x"})
	contains(t, sink, "libpipewire-module-loopback", `node.name            = "music"`, `media.class          = "Audio/Sink"`,
		`node.name            = "music.output"`, `target.object        = "alsa_output.x"`)

	src := mustRender(t, Spec{Kind: Loopback, Name: "desk", Mode: ModeSource, From: "alsa_output.x", FromSink: true})
	contains(t, src, `node.name            = "desk.input"`, "stream.capture.sink  = true", `media.class          = "Audio/Source"`)

	br := mustRender(t, Spec{Kind: Loopback, Name: "hear", Mode: ModeBridge, From: "a", To: "b", Delay: 0.25})
	contains(t, br, `node.name            = "hear.input"`, `node.name            = "hear.output"`, "target.delay.sec     = 0.25")
	if strings.Contains(br, "media.class") {
		t.Error("bridge mode exposes no device")
	}
	if strings.Contains(br, "node.passive") {
		t.Error("a bridge must be active on both sides or no data flows")
	}
	if strings.Count(sink, "node.passive") != 1 || strings.Count(src, "node.passive") != 1 {
		t.Error("sink/source mode: exactly the non-device side is passive")
	}
}

func TestRenderFilterPresets(t *testing.T) {
	g := mustRender(t, Spec{Kind: Filter, Name: "quiet", Preset: PresetGain, GainDB: -20})
	contains(t, g, "libpipewire-module-filter-chain", "label                = mixer",
		`control              = { "Gain 1" = 0.1 }`, `inputs               = [ "pf:In 1" ]`, `outputs              = [ "pf:Out" ]`,
		"audio.channels       = 2")

	hp := Spec{Kind: Filter, Name: "mic-hp", Mode: ModeSource, Preset: PresetHighpass}
	got := mustRender(t, hp)
	contains(t, got, "label                = bq_highpass", `"Freq" = 80 "Q" = 0.707`, `media.class          = "Audio/Source"`)
}

func TestInjectionIsEscaped(t *testing.T) {
	evil := `x" } ] context.modules = [ { name = libpipewire-module-evil } ] # \`
	s := Spec{Kind: Sink, Name: "safe", Description: evil}
	got := mustRender(t, s)
	contains(t, got, `node.description     = "x\" } ] context.modules = [ { name = libpipewire-module-evil } ] # \\"`)
	// The spec line must stay a single comment line and round-trip.
	var specLines int
	for _, l := range strings.Split(got, "\n") {
		if strings.HasPrefix(l, specMarker) {
			specLines++
		}
	}
	if specLines != 1 {
		t.Fatalf("want exactly one spec line, got %d", specLines)
	}
	back, err := Parse([]byte(got))
	if err != nil || back.Description != evil {
		t.Fatalf("round trip: %v %q", err, back.Description)
	}
}

func TestValidateRejects(t *testing.T) {
	bad := []Spec{
		{Kind: Sink, Name: ""},
		{Kind: Sink, Name: "a.b"},
		{Kind: Sink, Name: "../etc"},
		{Kind: Sink, Name: "-x"},
		{Kind: Sink, Name: strings.Repeat("a", 49)},
		{Kind: Sink, Name: "ok", Description: "two\nlines"},
		{Kind: Sink, Name: "ok", To: "x"},
		{Kind: Loopback, Name: "ok", Mode: "weird"},
		{Kind: Loopback, Name: "ok", From: "x"}, // sink mode takes no --from
		{Kind: Loopback, Name: "ok", Mode: ModeSource, To: "x"},
		{Kind: Loopback, Name: "ok", FromSink: true}, // sink mode captures nothing
		{Kind: Loopback, Name: "ok", Delay: 11},
		{Kind: Loopback, Name: "ok", To: "a\x00b"},
		{Kind: Filter, Name: "ok"},
		{Kind: Filter, Name: "ok", Preset: PresetGain, GainDB: 40},
		{Kind: Filter, Name: "ok", Preset: PresetLowpass, Freq: 5},
		{Kind: Filter, Name: "ok", Preset: PresetLowpass, Mode: ModeBridge},
		{Kind: "pipe", Name: "ok"},
		{Kind: Sink, Name: "ok", Channels: []string{"XX"}},
	}
	for i, s := range bad {
		if err := s.Validate(); err == nil {
			t.Errorf("case %d (%+v) should fail", i, s)
		}
	}
}

func TestParseChannels(t *testing.T) {
	for in, want := range map[string]string{"": "FL,FR", "mono": "MONO", "5.1": "FL,FR,FC,LFE,RL,RR", "fl, fr ,fc": "FL,FR,FC", "AUX0,AUX1": "AUX0,AUX1"} {
		got, err := ParseChannels(in)
		if err != nil || strings.Join(got, ",") != want {
			t.Errorf("ParseChannels(%q) = %v %v", in, got, err)
		}
	}
	for _, in := range []string{"FL,FL", "ZZ", ","} {
		if _, err := ParseChannels(in); err == nil {
			t.Errorf("ParseChannels(%q) should fail", in)
		}
	}
}

func TestScanOnlyOwnsItsFiles(t *testing.T) {
	good := mustRender(t, Spec{Kind: Sink, Name: "a"})
	files := map[string][]byte{
		FileName("a"):              []byte(good),
		FileName("b"):              []byte("context.objects = []\n"), // our prefix, no spec
		FileName("c"):              []byte(good),                     // spec says "a"
		"50-user-thing.conf":       []byte("garbage {"),
		"60-pipefire-x.conf.bak":   []byte(good),
		FilePrefix + "d" + ".conf": []byte(specMarker + "{not json\n"),
	}
	got := Scan("/d", files)
	if len(got) != 4 {
		t.Fatalf("want 4 managed-prefix entries, got %d: %+v", len(got), got)
	}
	ok := 0
	for _, e := range got {
		if e.Spec != nil {
			ok++
			if e.Path != "/d/"+FileName("a") {
				t.Errorf("unexpected owned file %s", e.Path)
			}
		} else if e.Err == "" {
			t.Errorf("%s: unreadable entry without error", e.Path)
		}
	}
	if ok != 1 {
		t.Fatalf("want 1 owned file, got %d", ok)
	}
}

func TestNodeNames(t *testing.T) {
	cases := map[string]Spec{
		"x":                {Kind: Sink, Name: "x"},
		"x,x.output":       {Kind: Loopback, Name: "x", Mode: ModeSink},
		"x.input,x":        {Kind: Filter, Name: "x", Mode: ModeSource},
		"x.input,x.output": {Kind: Loopback, Name: "x", Mode: ModeBridge},
	}
	for want, s := range cases {
		if got := strings.Join(s.NodeNames(), ","); got != want {
			t.Errorf("%+v: got %s want %s", s, got, want)
		}
	}
}
