package record

import (
	"errors"
	"fmt"
	"math"
	"testing"
)

func TestVarintRoundTrip(t *testing.T) {
	for _, v := range []uint64{0, 1, 127, 128, 16383, 16384, 1 << 21, 1<<56 - 1, 1 << 56, math.MaxUint64, 0xff00000000000000} {
		b := AppendVarint(nil, v)
		if len(b) != VarintLen(v) {
			t.Errorf("%d: len %d, VarintLen %d", v, len(b), VarintLen(v))
		}
		got, n := Varint(b)
		if got != v || n != len(b) {
			t.Errorf("%d: decoded %d (%d bytes of %d)", v, got, n, len(b))
		}
	}
}

func TestEncodeRoundTrip(t *testing.T) {
	vals := []Value{{}, IntValue(0), IntValue(1), IntValue(-1), IntValue(200), IntValue(-40000),
		IntValue(1 << 40), IntValue(math.MinInt64), RealValue(2.5), TextValue("héllo"), BlobValue([]byte{1, 2})}
	for _, f4 := range []bool{false, true} {
		got, err := Decode(Encode(vals, f4))
		if err != nil {
			t.Fatal(err)
		}
		for i := range vals {
			if got[i].Type != vals[i].Type || got[i].Int != vals[i].Int || got[i].Float != vals[i].Float || string(got[i].Bytes) != string(vals[i].Bytes) {
				t.Errorf("format4=%v %d: got %+v want %+v", f4, i, got[i], vals[i])
			}
		}
	}
}

// TestRowColumn checks Row against what sqlite3's OP_Column does with the
// same bytes: the header read only as far as the field asked for.
func TestRowColumn(t *testing.T) {
	type want struct {
		col     int
		v       string // "" for a missing field; "err" for corrupt
		present bool
	}
	str := func(v Value) string {
		switch v.Type {
		case Null:
			return "NULL"
		case Integer:
			return fmt.Sprint(v.Int)
		}
		return string(v.Bytes)
	}
	for _, c := range []struct {
		name    string
		payload []byte
		first   byte
		reads   []want
	}{
		{"header size 0", []byte{0, 1, 2}, 0, []want{{0, "", false}, {1, "", false}}},
		{"empty, first 0", nil, 0, []want{{0, "", false}}},
		{"empty, first 5", nil, 5, []want{{0, "err", false}}},
		{"header size 1", []byte{1}, 0, []want{{0, "err", false}}},
		{"two fields", []byte{3, 1, 0x13, 5, 'a', 'b', 'c'}, 0, []want{{1, "abc", true}, {0, "5", true}, {2, "", false}}},
		{"body left over: the first field reads", []byte{3, 1, 1, 5, 6, 7}, 0, []want{{0, "5", true}, {1, "err", false}}},
		{"body left over: the second field first", []byte{3, 1, 1, 5, 6, 7}, 0, []want{{1, "err", false}}},
		{"body short in the second field", []byte{3, 1, 6, 5}, 0, []want{{0, "5", true}, {1, "err", false}}},
		{"type past the header", []byte{2, 0x81, 1, 5}, 0, []want{{0, "err", false}}},
		{"header past the body", []byte{5, 1, 1}, 0, []want{{0, "err", false}}},
		{"reserved types", []byte{3, 10, 11}, 0, []want{{0, "NULL", true}, {1, "NULL", true}}},
		{"NaN", []byte{2, 7, 0x7f, 0xf8, 0, 0, 0, 0, 0, 1}, 0, []want{{0, "NULL", true}}},
		// A header of more than 98307 bytes is corrupt even within the
		// payload (sqlite3 checks it when the header passes the cell).
		{"header of 98308 bytes", append(AppendVarint(nil, 98308), make([]byte, 100000)...), 0, []want{{0, "err", false}}},
		{"header of 98307 bytes", append(AppendVarint(nil, 98307), make([]byte, 100000)...), 0, []want{{0, "NULL", true}}},
	} {
		r := NewRow(c.payload, c.first)
		for _, w := range c.reads {
			v, ok, err := r.Column(w.col)
			got := ""
			switch {
			case err != nil:
				if !errors.Is(err, ErrCorrupt) {
					t.Errorf("%s: column %d: %v, not ErrCorrupt", c.name, w.col, err)
				}
				got = "err"
			case ok:
				got = str(v)
			}
			if got != w.v || ok != w.present {
				t.Errorf("%s: column %d = %q, %v; want %q, %v", c.name, w.col, got, ok, w.v, w.present)
			}
		}
	}
}
