package vdbe

// rowSet is sqlite3's RowSet as OP_RowSetTest uses it: integers inserted
// in batches, each batch numbered. sqlite3RowSetTest moves the entries
// into its search forest when the batch number changes, so a test finds
// only the entries inserted before the latest change.
type rowSet struct {
	batch int           // pRowSet->iBatch, 0 at first
	set   map[int64]int // each entry, with the batch number when inserted
}

// test is sqlite3RowSetTest.
func (s *rowSet) test(batch int, v int64) bool {
	s.batch = batch
	b, ok := s.set[v]
	return ok && b != batch
}

// insert is sqlite3RowSetInsert.
func (s *rowSet) insert(v int64) {
	if _, ok := s.set[v]; !ok {
		s.set[v] = s.batch
	}
}
