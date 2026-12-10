package native

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"os"
	"reflect"
	"strings"
	"testing"
)

// golden loads testdata/golden.txt (bytes from libspa's spa_pod_builder).
func golden(t *testing.T) map[string][]byte {
	t.Helper()
	f, err := os.Open("testdata/golden.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string][]byte{}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		name, hx, ok := strings.Cut(sc.Text(), " ")
		if !ok {
			continue
		}
		b, err := hex.DecodeString(hx)
		if err != nil {
			t.Fatal(err)
		}
		out[name] = b
	}
	return out
}

func TestGoldenPods(t *testing.T) {
	g := golden(t)
	want := map[string]Pod{
		"scalars": Struct{Int(7), String("hi"), None{}, Long(-2), ID(3), Bool(true), Float(0.5), Double(1.25),
			Fraction{1, 48000}, Rectangle{640, 480}, Bytes("abc")},
		"route": Object{ObjType: ObjParamRoute, ObjID: ParamRoute, Props: []Prop{
			{Key: RouteIndex, Value: Int(1)},
			{Key: RouteDevice, Value: Int(2)},
			{Key: RouteProps, Value: Object{ObjType: ObjProps, ObjID: ParamProps, Props: []Prop{
				{Key: PropChannelVolumes, Value: Array{Child: TypeFloat, Items: []Pod{Float(0.125), Float(0.125)}}},
				{Key: PropMute, Value: Bool(false)},
			}}},
			{Key: RouteSave, Value: Bool(true)},
		}},
		"profile": Object{ObjType: ObjParamProfile, ObjID: ParamProfile, Props: []Prop{
			{Key: ProfileIndex, Value: Int(4)},
			{Key: ProfileSave, Value: Bool(true)},
		}},
		"dict": Struct{Int(1), String("node.name"), String("x")},
		"choice": Struct{
			Choice{Kind: 3, Child: TypeInt, Values: []Pod{Int(44100), Int(44100), Int(48000)}},
			Array{Child: TypeID, Items: []Pod{ID(2), ID(8), ID(9)}},
		},
	}
	for name, w := range want {
		raw, ok := g[name]
		if !ok {
			t.Fatalf("golden %s missing", name)
		}
		got, n, err := Unmarshal(raw)
		if err != nil || n != len(raw) {
			t.Fatalf("%s: decode: %v (n=%d of %d)", name, err, n, len(raw))
		}
		if !reflect.DeepEqual(got, w) {
			t.Errorf("%s: decoded\n%#v\nwant\n%#v", name, got, w)
		}
		if enc := Marshal(w); !bytes.Equal(enc, raw) {
			t.Errorf("%s: encoded\n%x\nwant (libspa)\n%x", name, enc, raw)
		}
	}
}

func TestUnmarshalRejectsGarbage(t *testing.T) {
	cases := map[string][]byte{
		"short header":   {1, 2, 3},
		"size too large": Marshal(Int(1))[:6],
		"string no nul":  {3, 0, 0, 0, 8, 0, 0, 0, 'a', 'b', 'c', 0, 0, 0, 0, 0},
	}
	cases["size too large"] = append([]byte{0xff, 0, 0, 0, 4, 0, 0, 0}, 0, 0, 0, 0)
	for name, b := range cases {
		if _, _, err := Unmarshal(b); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	// Deep nesting is refused instead of recursing without bound.
	p := Pod(Int(1))
	for range maxDepth + 2 {
		p = Struct{p}
	}
	if _, _, err := Unmarshal(Marshal(p)); err == nil {
		t.Error("deep nesting: want error")
	}
}
