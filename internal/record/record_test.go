package record

import (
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
