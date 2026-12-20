package record

import (
	"fmt"
	"math"
)

// Row reads the fields of a record as OP_Column does: the header only as
// far as the field asked for, with sqlite3's checks for a corrupt record.
// A field past a corrupt part of the header can be unreadable while the
// fields before it read fine.
type Row struct {
	payload []byte
	first   byte // the header size byte of an empty payload
	started bool
	hdrSize uint64   // aOffset[0]
	iHdr    uint64   // iHdrOffset: the next header byte to parse
	types   []uint64 // aType of the fields parsed
	offsets []uint64 // aOffset: offsets[i] is where field i starts
}

// NewRow returns a Row for payload, the whole payload of a B-tree cell.
// first is the byte at the payload's place on the page, which sqlite3 reads
// as the header size when the payload is empty (0 at the end of the page).
func NewRow(payload []byte, first byte) *Row {
	return &Row{payload: payload, first: first}
}

// maxHeader is the largest header sqlite3 accepts: a 3-byte type for each
// of 32768 columns and 3 bytes for the header size (98307).
const maxHeader = 32768*3 + 3

// at is the payload byte at i; past the payload sqlite3 reads bytes it
// does not use, given here as 0.
func (r *Row) at(i uint64) byte {
	if i < uint64(len(r.payload)) {
		return r.payload[i]
	}
	if i == 0 {
		return r.first
	}
	return 0
}

// varint32 is sqlite3GetVarint32 at offset i: the value (capped at
// 0xffffffff) and its length.
func (r *Row) varint32(i uint64) (uint64, uint64) {
	var b [9]byte
	for k := range b {
		b[k] = r.at(i + uint64(k))
	}
	v, n := Varint(b[:])
	if v > math.MaxUint32 {
		v = math.MaxUint32
	}
	return v, uint64(n)
}

// typeLen is sqlite3VdbeSerialTypeLen: the reserved types 10 and 11 take
// no bytes.
func typeLen(t uint64) uint64 {
	if t >= 12 {
		return (t - 12) / 2
	}
	return [12]uint64{0, 1, 2, 3, 4, 6, 8, 8, 0, 0, 0, 0}[t]
}

func corrupt(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrCorrupt}, args...)...)
}

// Column returns field i, and whether the record has it (a record may have
// fewer fields than the table has columns: the caller then uses the
// column's default or NULL).
func (r *Row) Column(i int) (Value, bool, error) {
	p2 := uint64(i)
	size := uint64(len(r.payload))
	parse := false
	if !r.started {
		r.started = true
		r.hdrSize, r.iHdr = uint64(r.at(0)), 1
		if r.hdrSize >= 0x80 {
			r.hdrSize, r.iHdr = r.varint32(0)
		}
		r.offsets = []uint64{r.hdrSize}
		if r.hdrSize > size || r.hdrSize > maxHeader {
			return Value{}, false, corrupt("record header of %d bytes", r.hdrSize)
		}
		// The first read parses even when the header holds no type
		// (a header size of 0 or 1).
		parse = true
	} else if uint64(len(r.types)) <= p2 && r.iHdr < r.hdrSize {
		parse = true
	}
	if parse && uint64(len(r.types)) <= p2 {
		k := uint64(len(r.types))
		off := r.offsets[k]
		h, end := r.iHdr, r.hdrSize
		for {
			t, n := uint64(r.at(h)), uint64(1)
			if t >= 0x80 {
				t, n = r.varint32(h)
			}
			h += n
			off += typeLen(t)
			r.types = append(r.types, t)
			r.offsets = append(r.offsets, off&math.MaxUint32)
			k++
			if k > p2 || h >= end {
				break
			}
		}
		if h >= end && (h > end || off != size) || off > size {
			if r.hdrSize != 0 {
				return Value{}, false, corrupt("record header does not match its body")
			}
			// Accepted for historical reasons: no fields.
			r.types, r.offsets, h = r.types[:0], r.offsets[:1], end
		}
		r.iHdr = h
	}
	if uint64(len(r.types)) <= p2 {
		return Value{}, false, nil
	}
	t := r.types[p2]
	b := r.payload[r.offsets[p2]:r.offsets[p2+1]]
	switch {
	case t == 10 || t == 11:
		return Value{}, true, nil
	case t == 7:
		if v := decodeValue(t, b); !math.IsNaN(v.Float) {
			return v, true, nil
		}
		return Value{}, true, nil
	}
	return decodeValue(t, b), true, nil
}
