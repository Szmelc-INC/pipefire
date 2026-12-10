package native

import (
	"encoding/json"
	"strconv"
	"strings"
)

// The functions here reproduce how pw-dump prints values (src/tools/pw-dump.c),
// so a native dump yields the same Graph as parsing pw-dump.

// dumpValue converts a property string like pw-dump's put_value: "true" and
// "false" become booleans, base-10 integers and floats become numbers, and
// anything else stays a string.
func dumpValue(v string) any {
	switch v {
	case "true":
		return true
	case "false":
		return false
	}
	if i, err := strconv.ParseInt(v, 10, 64); err == nil {
		return float64(i)
	}
	if f, ok := parseFloat(v); ok {
		return f
	}
	return v
}

// parseFloat accepts what spa_json_parse_float does: a plain decimal or
// exponent number, no hex, inf or nan. pw-dump prints it as a float.
func parseFloat(v string) (float64, bool) {
	if v == "" || strings.ContainsAny(v, "xXnN_") || strings.ContainsAny(v[:1], "iI") {
		return 0, false
	}
	f, err := strconv.ParseFloat(v, 32)
	if err != nil {
		return 0, false
	}
	return dumpFloat(f), true
}

// dumpFloat is a number as pw-dump prints it (put_double): cast to float and
// rendered by spa_json_format_float with "%f", i.e. six decimals.
func dumpFloat(f float64) float64 {
	out, _ := strconv.ParseFloat(strconv.FormatFloat(float64(float32(f)), 'f', 6, 32), 64)
	return out
}

func dumpProps(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = dumpValue(v)
	}
	return out
}

// valueJSON renders a put_value result as JSON.
func valueJSON(v string) json.RawMessage {
	b, _ := json.Marshal(dumpValue(v))
	return b
}

// spaJSON converts a SPA JSON value (relaxed syntax: bare keys and words,
// '=' or ':' separators, optional commas, '#' comments) into strict JSON the
// way pw-dump's json_dump does: containers are walked, quoted strings are
// kept, bare words go through put_value (so a bare null becomes "null").
func spaJSON(s string) json.RawMessage {
	t := &spaTok{s: s}
	var b strings.Builder
	if !t.value(&b, t.next(), 0) {
		return valueJSON(s)
	}
	return json.RawMessage(b.String())
}

type spaTok struct {
	s string
	i int
}

// next returns the next token: a bracket, a quoted string or a bare word;
// "" at the end.
func (t *spaTok) next() string {
	for t.i < len(t.s) {
		c := t.s[t.i]
		switch {
		case c == '#':
			for t.i < len(t.s) && t.s[t.i] != '\n' {
				t.i++
			}
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',' || c == ':' || c == '=':
			t.i++
		case c == '{' || c == '}' || c == '[' || c == ']':
			t.i++
			return string(c)
		case c == '"':
			start := t.i
			t.i++
			for t.i < len(t.s) {
				if t.s[t.i] == '\\' {
					t.i += 2
					continue
				}
				if t.s[t.i] == '"' {
					t.i++
					break
				}
				t.i++
			}
			return t.s[start:min(t.i, len(t.s))]
		default:
			start := t.i
			for t.i < len(t.s) && !strings.ContainsRune(" \t\n\r,:={}[]\"#", rune(t.s[t.i])) {
				t.i++
			}
			return t.s[start:t.i]
		}
	}
	return ""
}

func (t *spaTok) value(b *strings.Builder, tok string, depth int) bool {
	if tok == "" || depth > maxDepth {
		return false
	}
	switch tok[0] {
	case '{':
		b.WriteByte('{')
		for n := 0; ; n++ {
			k := t.next()
			if k == "}" {
				break
			}
			if k == "" || k == "]" || k == "{" || k == "[" {
				return false
			}
			if n > 0 {
				b.WriteByte(',')
			}
			key := k
			if k[0] == '"' {
				var s string
				if json.Unmarshal([]byte(k), &s) != nil {
					return false
				}
				key = s
			}
			kb, _ := json.Marshal(key)
			b.Write(kb)
			b.WriteByte(':')
			if !t.value(b, t.next(), depth+1) {
				return false
			}
		}
		b.WriteByte('}')
	case '[':
		b.WriteByte('[')
		for n := 0; ; n++ {
			v := t.next()
			if v == "]" {
				break
			}
			if n > 0 {
				b.WriteByte(',')
			}
			if !t.value(b, v, depth+1) {
				return false
			}
		}
		b.WriteByte(']')
	case '}', ']':
		return false
	case '"':
		if !json.Valid([]byte(tok)) {
			var s string
			_ = json.Unmarshal([]byte(strings.ReplaceAll(tok, `\'`, `'`)), &s)
			sb, _ := json.Marshal(s)
			tok = string(sb)
		}
		b.WriteString(tok)
	default:
		b.Write(valueJSON(tok))
	}
	return true
}
