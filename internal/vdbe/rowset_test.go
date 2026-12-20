package vdbe

import "testing"

// TestRowSetBatches follows sqlite3RowSetTest: a test finds only what was
// inserted before the batch number last changed.
func TestRowSetBatches(t *testing.T) {
	s := &rowSet{set: map[int64]int{}}
	// Batch 0 (the first OR alternative) inserts without testing.
	s.insert(1)
	s.insert(2)
	for _, c := range []struct {
		batch int
		v     int64
		want  bool
		add   bool
	}{
		{1, 1, true, false}, // inserted in batch 0
		{1, 3, false, true}, // new: inserted in batch 1
		{1, 3, false, true}, // same batch: not found again
		{2, 3, true, false}, // the batch changed
		{2, 4, false, true},
		{-1, 4, true, false}, // the last batch tests only
		{-1, 5, false, false},
	} {
		if got := s.test(c.batch, c.v); got != c.want {
			t.Errorf("test(%d, %d) = %v, want %v", c.batch, c.v, got, c.want)
		}
		if c.add {
			s.insert(c.v)
		}
	}
}
