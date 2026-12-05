// Package record decodes SQLite's record format: varints, serial types and
// the values they encode. It depends on nothing else in the module.
//
// See https://www.sqlite.org/fileformat2.html#record_format.
package record

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// Type is the storage class of a value.
type Type uint8

const (
	Null Type = iota
	Integer
	Real
	Text
	Blob
)

func (t Type) String() string {
	switch t {
	case Null:
		return "null"
	case Integer:
		return "integer"
	case Real:
		return "real"
	case Text:
		return "text"
	case Blob:
		return "blob"
	}
	return fmt.Sprintf("Type(%d)", t)
}

// Value is one SQL value. Only the field matching Type is meaningful:
// Int for Integer, Float for Real, Bytes for Text and Blob.
type Value struct {
	Type  Type
	Int   int64
	Float float64
	Bytes []byte
}

func IntValue(i int64) Value       { return Value{Type: Integer, Int: i} }
func RealValue(f float64) Value    { return Value{Type: Real, Float: f} }
func TextValue(s string) Value     { return Value{Type: Text, Bytes: []byte(s)} }
func BlobValue(b []byte) Value     { return Value{Type: Blob, Bytes: b} }
func (v Value) IsNull() bool       { return v.Type == Null }
func (v Value) TextString() string { return string(v.Bytes) }

// ErrCorrupt reports a malformed record or varint.
var ErrCorrupt = errors.New("record: malformed")

// Varint decodes the varint at the start of b and returns it with the number
// of bytes read. n is 0 if b ends before the varint does.
//
// A varint is 1 to 9 bytes, big-endian. The first 8 bytes carry 7 bits each
// and a continuation flag in the high bit; a 9th byte carries all 8 bits.
func Varint(b []byte) (v uint64, n int) {
	for i := 0; i < 8; i++ {
		if i >= len(b) {
			return 0, 0
		}
		v = v<<7 | uint64(b[i]&0x7f)
		if b[i]&0x80 == 0 {
			return v, i + 1
		}
	}
	if len(b) < 9 {
		return 0, 0
	}
	return v<<8 | uint64(b[8]), 9
}

// SerialSize returns the number of body bytes used by serial type t.
func SerialSize(t uint64) (int, error) {
	switch {
	case t <= 4:
		return int(t), nil // 0: NULL, 1-4: 1-4 byte integers
	case t == 5:
		return 6, nil
	case t == 6, t == 7:
		return 8, nil
	case t == 8, t == 9:
		return 0, nil
	case t == 10, t == 11:
		return 0, fmt.Errorf("%w: reserved serial type %d", ErrCorrupt, t)
	}
	return int((t - 12) / 2), nil
}

// decodeValue decodes body bytes b (exactly SerialSize(t) long) of serial type t.
func decodeValue(t uint64, b []byte) Value {
	switch {
	case t == 0:
		return Value{}
	case t <= 6:
		// Big-endian two's complement integer, sign-extended.
		var v int64
		if b[0]&0x80 != 0 {
			v = -1
		}
		for _, c := range b {
			v = v<<8 | int64(c)
		}
		return IntValue(v)
	case t == 7:
		return RealValue(math.Float64frombits(binary.BigEndian.Uint64(b)))
	case t == 8:
		return IntValue(0)
	case t == 9:
		return IntValue(1)
	case t%2 == 0:
		return BlobValue(b)
	}
	return Value{Type: Text, Bytes: b}
}

// Decode decodes a whole record. The returned Text and Blob values share
// memory with payload.
func Decode(payload []byte) ([]Value, error) {
	hdrSize, n := Varint(payload)
	if n == 0 || hdrSize < uint64(n) || hdrSize > uint64(len(payload)) {
		return nil, fmt.Errorf("%w: bad header size", ErrCorrupt)
	}
	hdr := payload[n:hdrSize]
	body := payload[hdrSize:]
	var vals []Value
	for len(hdr) > 0 {
		t, n := Varint(hdr)
		if n == 0 {
			return nil, fmt.Errorf("%w: truncated header", ErrCorrupt)
		}
		hdr = hdr[n:]
		size, err := SerialSize(t)
		if err != nil {
			return nil, err
		}
		if size > len(body) {
			return nil, fmt.Errorf("%w: body too short", ErrCorrupt)
		}
		vals = append(vals, decodeValue(t, body[:size]))
		body = body[size:]
	}
	return vals, nil
}
