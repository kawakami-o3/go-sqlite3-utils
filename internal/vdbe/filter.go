package vdbe

import (
	"encoding/binary"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// filterHash is filterHash: the hash of a key in a Bloom filter. Values that
// compare equal as BINARY have the same.
func filterHash(regs []record.Value) uint64 {
	var h uint64
	for _, v := range regs {
		switch v.Type {
		case record.Integer:
			h += uint64(v.Int)
		case record.Real:
			h += uint64(IntValue(v))
		case record.Text, record.Blob:
			b := v.Bytes
			h += uint64(len(b))
			var first [8]byte
			copy(first[:], b)
			h += binary.LittleEndian.Uint64(first[:])
			if v.Type == record.Text && len(b) >= 8 {
				h += binary.LittleEndian.Uint64(b[len(b)-8:])
			}
		}
	}
	return h
}
