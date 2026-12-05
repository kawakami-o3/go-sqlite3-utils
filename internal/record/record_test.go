package record

import (
	"math"
	"testing"
)

func TestVarint(t *testing.T) {
	cases := []struct {
		in   []byte
		want uint64
		n    int
	}{
		{[]byte{0x00}, 0, 1},
		{[]byte{0x7f}, 127, 1},
		{[]byte{0x81, 0x00}, 128, 2},
		{[]byte{0xff, 0x7f}, 1<<14 - 1, 2},
		{[]byte{0x81, 0x80, 0x00}, 1 << 14, 3},
		// 9 bytes: the last byte carries 8 bits.
		{[]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, math.MaxUint64, 9},
		{[]byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01}, 1, 9},
		// Truncated.
		{[]byte{0x81}, 0, 0},
		{[]byte{}, 0, 0},
		{[]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, 0, 0},
	}
	for _, c := range cases {
		got, n := Varint(c.in)
		if got != c.want || n != c.n {
			t.Errorf("Varint(% x) = %d, %d; want %d, %d", c.in, got, n, c.want, c.n)
		}
	}
}

func TestDecodeIntegers(t *testing.T) {
	// Header: size 7, serial types 1..6; then the bodies.
	payload := []byte{7, 1, 2, 3, 4, 5, 6,
		0xff,
		0x80, 0x00,
		0x7f, 0xff, 0xff,
		0x00, 0x00, 0x00, 0x01,
		0xff, 0xff, 0xff, 0xff, 0xff, 0xfe,
		0x80, 0, 0, 0, 0, 0, 0, 0,
	}
	want := []int64{-1, -32768, 1<<23 - 1, 1, -2, math.MinInt64}
	vals, err := Decode(payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(vals) != len(want) {
		t.Fatalf("got %d values, want %d", len(vals), len(want))
	}
	for i, w := range want {
		if vals[i].Type != Integer || vals[i].Int != w {
			t.Errorf("value %d = %+v, want integer %d", i, vals[i], w)
		}
	}
}

func FuzzDecode(f *testing.F) {
	f.Add([]byte{7, 1, 2, 3, 4, 5, 6, 0})
	f.Add([]byte{3, 13, 7, 'a', 0, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{2, 10})
	f.Fuzz(func(t *testing.T, b []byte) {
		Decode(b) // must not panic
	})
}
