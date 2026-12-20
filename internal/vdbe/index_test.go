package vdbe

import (
	"math/rand"
	"sort"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// sliceIndex is the ephemeral index as one sorted slice, as it was before
// the blocks: the reference the index is compared with.
type sliceIndex struct {
	ki   *KeyInfo
	recs []entry
	idx  int
}

func (x *sliceIndex) insert(e entry, n int) {
	i := sort.Search(len(x.recs), func(i int) bool {
		return recordCompare(x.recs[i].vals, e.vals, x.ki, n, 0) >= 0
	})
	x.idx = i
	if i < len(x.recs) && recordCompare(x.recs[i].vals, e.vals, x.ki, n, 0) == 0 {
		x.recs[i] = e
		return
	}
	x.recs = append(x.recs, entry{})
	copy(x.recs[i+1:], x.recs[i:])
	x.recs[i] = e
	x.idx = i
}

func (x *sliceIndex) found(key []record.Value, n int) bool {
	i := sort.Search(len(x.recs), func(i int) bool {
		return recordCompare(x.recs[i].vals, key, x.ki, n, 0) >= 0
	})
	return i < len(x.recs) && recordCompare(x.recs[i].vals, key, x.ki, n, 0) == 0
}

func (x *sliceIndex) del() { x.recs = append(x.recs[:x.idx], x.recs[x.idx+1:]...) }

// TestIndexBlocks runs random operations on the index and on sliceIndex
// and checks that they agree on every position, record and answer.
func TestIndexBlocks(t *testing.T) {
	for _, bs := range []int{2, 4, 256} {
		restore := blockSize
		blockSize = bs
		// An insert compares the key alone (n 1: an equal key is
		// overwritten) or the whole record, the same n throughout, as
		// each kind of ephemeral index does.
		for n := 1; n <= 2; n++ {
			testIndexBlocks(t, bs, n)
		}
		blockSize = restore
	}
}

func testIndexBlocks(t *testing.T, bs, nInsert int) {
	r := rand.New(rand.NewSource(int64(bs*10 + nInsert)))
	// Two fields: a key with many duplicates (some NULL), descending, and
	// a sequence number, as in ORDER BY ... LIMIT.
	ki := &KeyInfo{NKey: 2, Colls: []Collation{nil, nil}, Flags: []uint8{OrderDesc, 0}}
	rec := func(k, seq int64) entry {
		v := record.Value{Type: record.Integer, Int: k}
		if k < 0 {
			v = record.Value{Type: record.Null}
		}
		return entry{vals: []record.Value{v, {Type: record.Integer, Int: seq}}}
	}
	got := &index{ki: ki}
	want := &sliceIndex{ki: ki}
	check := func(step int, what string) {
		t.Helper()
		if got.eof() != (want.idx >= len(want.recs)) {
			t.Fatalf("block size %d, step %d (%s): eof %v, want %v", bs, step, what, got.eof(), want.idx >= len(want.recs))
		}
		if !got.eof() && recordCompare(got.cur().vals, want.recs[want.idx].vals, ki, 2, 0) != 0 {
			t.Fatalf("block size %d, step %d (%s): current %v, want %v", bs, step, what, got.cur().vals, want.recs[want.idx].vals)
		}
		var all []entry
		for _, blk := range got.blocks {
			if len(blk) == 0 || len(blk) >= 2*bs {
				t.Fatalf("block size %d, step %d (%s): a block of %d", bs, step, what, len(blk))
			}
			all = append(all, blk...)
		}
		if len(all) != len(want.recs) {
			t.Fatalf("block size %d, step %d (%s): %d records, want %d", bs, step, what, len(all), len(want.recs))
		}
		for i := range all {
			if recordCompare(all[i].vals, want.recs[i].vals, ki, 2, 0) != 0 {
				t.Fatalf("block size %d, step %d (%s): record %d is %v, want %v", bs, step, what, i, all[i].vals, want.recs[i].vals)
			}
		}
	}
	var seq int64
	for step := 0; step < 4000; step++ {
		switch op := r.Intn(10); {
		case op < 5:
			e := rec(r.Int63n(50)-3, seq)
			seq++
			got.insert(e, nInsert)
			want.insert(e, nInsert)
			check(step, "insert")
		case op < 6:
			got.last()
			want.idx = max(len(want.recs)-1, 0)
			check(step, "last")
			if !got.eof() {
				got.del()
				want.del()
				check(step, "delete last")
			}
		case op < 7:
			got.first()
			want.idx = 0
			for k := r.Intn(30); k > 0 && !got.eof(); k-- {
				got.next()
				want.idx++
			}
			check(step, "first, next")
			if !got.eof() && r.Intn(2) == 0 {
				got.del()
				want.del()
				check(step, "delete")
			}
		default:
			key := rec(r.Int63n(50)-3, r.Int63n(seq+1)).vals
			n := 1 + r.Intn(2)
			if g, w := got.found(key, n), want.found(key, n); g != w {
				t.Fatalf("block size %d, step %d: found %v = %v, want %v", bs, step, key, g, w)
			}
		}
	}
}
