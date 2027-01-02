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
	Type Type
	// Subtype tells functions more about the value, 'J' that a text is JSON, or
	// is 0. It is not stored in a record.
	Subtype byte
	Int     int64
	Float   float64
	Bytes   []byte
}

func IntValue(i int64) Value       { return Value{Type: Integer, Int: i} }
func RealValue(f float64) Value    { return Value{Type: Real, Float: f} }
func TextValue(s string) Value     { return Value{Type: Text, Bytes: []byte(s)} }
func BlobValue(b []byte) Value     { return Value{Type: Blob, Bytes: b} }
func (v Value) IsNull() bool       { return v.Type == Null }
func (v Value) TextString() string { return string(v.Bytes) }

// ErrCorrupt reports a malformed record or varint. The message matches
// sqlite3's SQLITE_CORRUPT.
var ErrCorrupt = errors.New("database disk image is malformed")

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

// Field decodes one field of a record: the body bytes b of serial type t,
// SerialSize(t) of them.
func Field(t uint64, b []byte) Value { return decodeValue(t, b) }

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

// AppendVarint appends the varint encoding of v to b (sqlite3PutVarint).
func AppendVarint(b []byte, v uint64) []byte {
	if v <= 0x7f {
		return append(b, byte(v))
	}
	if v&(0xff000000<<32) != 0 {
		// 9 bytes: the last carries 8 bits.
		var buf [9]byte
		buf[8] = byte(v)
		v >>= 8
		for i := 7; i >= 0; i-- {
			buf[i] = byte(v&0x7f) | 0x80
			v >>= 7
		}
		return append(b, buf[:]...)
	}
	var buf [10]byte
	n := 0
	for ; v != 0; v >>= 7 {
		buf[n] = byte(v&0x7f) | 0x80
		n++
	}
	buf[0] &= 0x7f
	for i := n - 1; i >= 0; i-- {
		b = append(b, buf[i])
	}
	return b
}

// VarintLen returns the number of bytes AppendVarint writes for v.
func VarintLen(v uint64) int {
	n := 1
	for i := 0; i < 8 && v > 0x7f; i++ {
		v >>= 7
		n++
	}
	if n > 9 {
		n = 9
	}
	return n
}

// SerialType returns the serial type of v as OP_MakeRecord chooses it, and
// the number of body bytes. With format4 (schema format 4) the integers 0
// and 1 take no body bytes (serial types 8 and 9).
func SerialType(v Value, format4 bool) (uint64, int) {
	switch v.Type {
	case Null:
		return 0, 0
	case Integer:
		i := v.Int
		u := uint64(i)
		if i < 0 {
			u = ^uint64(i)
		}
		switch {
		case u <= 127:
			if i&1 == i && format4 {
				return 8 + u, 0
			}
			return 1, 1
		case u <= 32767:
			return 2, 2
		case u <= 8388607:
			return 3, 3
		case u <= 2147483647:
			return 4, 4
		case u <= 140737488355327:
			return 5, 6
		}
		return 6, 8
	case Real:
		return 7, 8
	case Text:
		return uint64(len(v.Bytes))*2 + 13, len(v.Bytes)
	}
	return uint64(len(v.Bytes))*2 + 12, len(v.Bytes)
}

// Encode builds a record from vals (the second half of OP_MakeRecord).
func Encode(vals []Value, format4 bool) []byte {
	types := make([]uint64, len(vals))
	nHdr, nData := 0, 0
	for i, v := range vals {
		t, n := SerialType(v, format4)
		types[i] = t
		nHdr += VarintLen(t)
		nData += n
	}
	if nHdr <= 126 {
		nHdr++
	} else {
		n := VarintLen(uint64(nHdr))
		nHdr += n
		if n < VarintLen(uint64(nHdr)) {
			nHdr++
		}
	}
	out := make([]byte, 0, nHdr+nData)
	out = AppendVarint(out, uint64(nHdr))
	for _, t := range types {
		out = AppendVarint(out, t)
	}
	for i, v := range vals {
		switch t := types[i]; {
		case t >= 1 && t <= 6:
			size, _ := SerialSize(t)
			for k := size - 1; k >= 0; k-- {
				out = append(out, byte(uint64(v.Int)>>(8*k)))
			}
		case t == 7:
			out = binary.BigEndian.AppendUint64(out, math.Float64bits(v.Float))
		case t >= 12:
			out = append(out, v.Bytes...)
		}
	}
	return out
}
