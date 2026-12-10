// Package native is PipeFire's PipeWire client: it speaks the native protocol
// (libpipewire-module-protocol-native, version 3) over the pipewire-0 unix
// socket directly, without libpipewire or cgo.
//
// The wire format is SPA POD (spa/pod/pod.h): every value is a 32-bit body
// size, a 32-bit type and a body padded to 8 bytes.
package native

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// SPA POD types (spa/utils/type.h).
const (
	TypeNone      uint32 = 1
	TypeBool      uint32 = 2
	TypeID        uint32 = 3
	TypeInt       uint32 = 4
	TypeLong      uint32 = 5
	TypeFloat     uint32 = 6
	TypeDouble    uint32 = 7
	TypeString    uint32 = 8
	TypeBytes     uint32 = 9
	TypeRectangle uint32 = 10
	TypeFraction  uint32 = 11
	TypeBitmap    uint32 = 12
	TypeArray     uint32 = 13
	TypeStruct    uint32 = 14
	TypeObject    uint32 = 15
	TypeSequence  uint32 = 16
	TypePointer   uint32 = 17
	TypeFd        uint32 = 18
	TypeChoice    uint32 = 19
	TypePod       uint32 = 20
)

// maxDepth bounds nesting so a hostile or corrupt message cannot recurse
// without limit.
const maxDepth = 32

var le = binary.LittleEndian

// Pod is one SPA POD value.
type Pod interface{ Type() uint32 }

type (
	// None is an empty value (also a NULL string or pod).
	None struct{}
	// Bool is a boolean.
	Bool bool
	// ID is an enumeration value (32 bit).
	ID uint32
	// Int is a 32-bit signed integer.
	Int int32
	// Long is a 64-bit signed integer.
	Long int64
	// Float is a 32-bit float.
	Float float32
	// Double is a 64-bit float.
	Double float64
	// String is a NUL-terminated string.
	String string
	// Bytes is an opaque byte string.
	Bytes []byte
	// Fd is an index into the fds sent with the message.
	Fd int64
	// Struct is an ordered list of values.
	Struct []Pod
)

// Rectangle is a width/height pair.
type Rectangle struct{ Width, Height uint32 }

// Fraction is a numerator/denominator pair.
type Fraction struct{ Num, Denom uint32 }

// Array holds values of one fixed-size type. Child is the element type and
// Items its values (all of that type).
type Array struct {
	Child uint32
	Items []Pod
}

// Prop is one property of an Object.
type Prop struct {
	Key, Flags uint32
	Value      Pod
}

// Object is a typed set of properties (a param, a Props object, ...).
type Object struct {
	ObjType, ObjID uint32
	Props          []Prop
}

// Choice is a set of alternatives (Range, Step, Enum, Flags); Values[0] is
// the default.
type Choice struct {
	Kind, Flags uint32
	Child       uint32
	Values      []Pod
}

// Raw keeps a value of a type PipeFire does not interpret (Bitmap,
// Sequence, Pointer, Pod) so it can be skipped or re-encoded unchanged.
type Raw struct {
	T    uint32
	Body []byte
}

func (None) Type() uint32      { return TypeNone }
func (Bool) Type() uint32      { return TypeBool }
func (ID) Type() uint32        { return TypeID }
func (Int) Type() uint32       { return TypeInt }
func (Long) Type() uint32      { return TypeLong }
func (Float) Type() uint32     { return TypeFloat }
func (Double) Type() uint32    { return TypeDouble }
func (String) Type() uint32    { return TypeString }
func (Bytes) Type() uint32     { return TypeBytes }
func (Fd) Type() uint32        { return TypeFd }
func (Struct) Type() uint32    { return TypeStruct }
func (Rectangle) Type() uint32 { return TypeRectangle }
func (Fraction) Type() uint32  { return TypeFraction }
func (Array) Type() uint32     { return TypeArray }
func (Object) Type() uint32    { return TypeObject }
func (Choice) Type() uint32    { return TypeChoice }
func (r Raw) Type() uint32     { return r.T }

// Prop returns the value of key in the object, or nil.
func (o Object) Prop(key uint32) Pod {
	for _, p := range o.Props {
		if p.Key == key {
			return p.Value
		}
	}
	return nil
}

func pad8(n int) int { return (n + 7) &^ 7 }

// Marshal encodes p (header, body and padding).
func Marshal(p Pod) []byte { return appendPod(nil, p) }

func appendHeader(b []byte, size int, typ uint32) []byte {
	b = le.AppendUint32(b, uint32(size))
	return le.AppendUint32(b, typ)
}

func appendPad(b []byte, start int) []byte {
	for len(b)-start < pad8(len(b)-start) {
		b = append(b, 0)
	}
	return b
}

func appendPod(b []byte, p Pod) []byte {
	if p == nil {
		p = None{}
	}
	body := appendBody(nil, p)
	b = appendHeader(b, len(body), p.Type())
	start := len(b)
	b = append(b, body...)
	return appendPad(b, start)
}

// elemSize is the fixed body size of an array/choice element type.
func elemSize(t uint32) int {
	switch t {
	case TypeNone:
		return 0
	case TypeBool, TypeID, TypeInt, TypeFloat:
		return 4
	case TypeLong, TypeDouble, TypeFd, TypeRectangle, TypeFraction:
		return 8
	}
	return -1
}

func appendBody(b []byte, p Pod) []byte {
	switch v := p.(type) {
	case None:
	case Bool:
		x := uint32(0)
		if v {
			x = 1
		}
		b = le.AppendUint32(b, x)
	case ID:
		b = le.AppendUint32(b, uint32(v))
	case Int:
		b = le.AppendUint32(b, uint32(v))
	case Long:
		b = le.AppendUint64(b, uint64(v))
	case Float:
		b = le.AppendUint32(b, math.Float32bits(float32(v)))
	case Double:
		b = le.AppendUint64(b, math.Float64bits(float64(v)))
	case Fd:
		b = le.AppendUint64(b, uint64(v))
	case String:
		b = append(b, v...)
		b = append(b, 0)
	case Bytes:
		b = append(b, v...)
	case Rectangle:
		b = le.AppendUint32(b, v.Width)
		b = le.AppendUint32(b, v.Height)
	case Fraction:
		b = le.AppendUint32(b, v.Num)
		b = le.AppendUint32(b, v.Denom)
	case Struct:
		for _, f := range v {
			b = appendPod(b, f)
		}
	case Object:
		b = le.AppendUint32(b, v.ObjType)
		b = le.AppendUint32(b, v.ObjID)
		for _, pr := range v.Props {
			b = le.AppendUint32(b, pr.Key)
			b = le.AppendUint32(b, pr.Flags)
			b = appendPod(b, pr.Value)
		}
	case Array:
		b = appendHeader(b, max(elemSize(v.Child), 0), v.Child)
		for _, it := range v.Items {
			b = appendBody(b, it)
		}
	case Choice:
		b = le.AppendUint32(b, v.Kind)
		b = le.AppendUint32(b, v.Flags)
		b = appendHeader(b, max(elemSize(v.Child), 0), v.Child)
		for _, it := range v.Values {
			b = appendBody(b, it)
		}
	case Raw:
		b = append(b, v.Body...)
	}
	return b
}

// ErrShort reports a truncated or malformed POD.
var ErrShort = errors.New("spa pod: truncated or malformed")

// Unmarshal decodes the first POD in b and returns it with the number of
// bytes it occupies (padding included, capped at len(b)).
func Unmarshal(b []byte) (Pod, int, error) { return unmarshal(b, 0) }

func unmarshal(b []byte, depth int) (Pod, int, error) {
	if depth > maxDepth {
		return nil, 0, fmt.Errorf("spa pod: nested deeper than %d", maxDepth)
	}
	if len(b) < 8 {
		return nil, 0, ErrShort
	}
	size := int(le.Uint32(b))
	typ := le.Uint32(b[4:])
	if size < 0 || size > len(b)-8 {
		return nil, 0, ErrShort
	}
	p, err := decodeBody(typ, b[8:8+size], depth)
	if err != nil {
		return nil, 0, err
	}
	return p, min(8+pad8(size), len(b)), nil
}

func decodeBody(typ uint32, body []byte, depth int) (Pod, error) {
	need := func(n int) error {
		if len(body) < n {
			return ErrShort
		}
		return nil
	}
	switch typ {
	case TypeNone:
		return None{}, nil
	case TypeBool:
		if err := need(4); err != nil {
			return nil, err
		}
		return Bool(le.Uint32(body) != 0), nil
	case TypeID:
		if err := need(4); err != nil {
			return nil, err
		}
		return ID(le.Uint32(body)), nil
	case TypeInt:
		if err := need(4); err != nil {
			return nil, err
		}
		return Int(int32(le.Uint32(body))), nil
	case TypeLong:
		if err := need(8); err != nil {
			return nil, err
		}
		return Long(int64(le.Uint64(body))), nil
	case TypeFloat:
		if err := need(4); err != nil {
			return nil, err
		}
		return Float(math.Float32frombits(le.Uint32(body))), nil
	case TypeDouble:
		if err := need(8); err != nil {
			return nil, err
		}
		return Double(math.Float64frombits(le.Uint64(body))), nil
	case TypeFd:
		if err := need(8); err != nil {
			return nil, err
		}
		return Fd(int64(le.Uint64(body))), nil
	case TypeString:
		if len(body) == 0 || body[len(body)-1] != 0 {
			return nil, errors.New("spa pod: string without NUL terminator")
		}
		for i, c := range body {
			if c == 0 {
				return String(body[:i]), nil
			}
		}
	case TypeBytes:
		return Bytes(append([]byte(nil), body...)), nil
	case TypeRectangle:
		if err := need(8); err != nil {
			return nil, err
		}
		return Rectangle{le.Uint32(body), le.Uint32(body[4:])}, nil
	case TypeFraction:
		if err := need(8); err != nil {
			return nil, err
		}
		return Fraction{le.Uint32(body), le.Uint32(body[4:])}, nil
	case TypeStruct:
		var s Struct
		for off := 0; off < len(body); {
			p, n, err := unmarshal(body[off:], depth+1)
			if err != nil {
				return nil, err
			}
			s = append(s, p)
			off += n
		}
		if s == nil {
			s = Struct{}
		}
		return s, nil
	case TypeObject:
		if err := need(8); err != nil {
			return nil, err
		}
		o := Object{ObjType: le.Uint32(body), ObjID: le.Uint32(body[4:])}
		for off := 8; off < len(body); {
			if len(body)-off < 8 {
				return nil, ErrShort
			}
			key, flags := le.Uint32(body[off:]), le.Uint32(body[off+4:])
			p, n, err := unmarshal(body[off+8:], depth+1)
			if err != nil {
				return nil, err
			}
			o.Props = append(o.Props, Prop{Key: key, Flags: flags, Value: p})
			off += 8 + n
		}
		return o, nil
	case TypeArray:
		if err := need(8); err != nil {
			return nil, err
		}
		child, items, err := decodeValues(body, depth)
		if err != nil {
			return nil, err
		}
		return Array{Child: child, Items: items}, nil
	case TypeChoice:
		if err := need(16); err != nil {
			return nil, err
		}
		child, vals, err := decodeValues(body[8:], depth)
		if err != nil {
			return nil, err
		}
		return Choice{Kind: le.Uint32(body), Flags: le.Uint32(body[4:]), Child: child, Values: vals}, nil
	default:
		return Raw{T: typ, Body: append([]byte(nil), body...)}, nil
	}
	return nil, ErrShort
}

// decodeValues reads a child header (size, type) and the packed element
// bodies that follow it (arrays and choices).
func decodeValues(b []byte, depth int) (uint32, []Pod, error) {
	csize, ctype := int(le.Uint32(b)), le.Uint32(b[4:])
	rest := b[8:]
	if csize <= 0 {
		return ctype, nil, nil
	}
	if csize > len(rest) && len(rest) > 0 {
		return 0, nil, ErrShort
	}
	var out []Pod
	for off := 0; off+csize <= len(rest); off += csize {
		p, err := decodeBody(ctype, rest[off:off+csize], depth+1)
		if err != nil {
			return 0, nil, err
		}
		out = append(out, p)
	}
	return ctype, out, nil
}
