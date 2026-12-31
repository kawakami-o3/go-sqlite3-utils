package vdbe

import (
	"maps"
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// rowSet is sqlite3's RowSet. OP_RowSetTest has integers inserted
// in batches, each batch numbered. sqlite3RowSetTest moves the entries
// into its search forest when the batch number changes, so a test finds
// only the entries inserted before the latest change.
type rowSet struct {
	batch int           // pRowSet->iBatch, 0 at first
	set   map[int64]int // each entry, with the batch number when inserted
	rest  []int64       // once next is called, the entries it has not returned
}

// next is sqlite3RowSetNext: it takes out the smallest entry. Nothing is
// inserted after the first call.
func (s *rowSet) next() (int64, bool) {
	if s.rest == nil {
		s.rest = slices.Sorted(maps.Keys(s.set))
	}
	if len(s.rest) == 0 {
		return 0, false
	}
	v := s.rest[0]
	s.rest = s.rest[1:]
	return v, true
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

// rowSet returns the RowSet of register r. A register that holds none gets an
// empty one (the BLOB marks it, as MEM_Blob does in sqlite3).
func (vm *VM) rowSet(r int) *rowSet {
	if vm.regs[r].Type != record.Blob || vm.rowSets[r] == nil {
		if vm.rowSets == nil {
			vm.rowSets = map[int]*rowSet{}
		}
		vm.rowSets[r] = &rowSet{set: map[int64]int{}}
		vm.regs[r] = record.BlobValue(nil)
	}
	return vm.rowSets[r]
}
