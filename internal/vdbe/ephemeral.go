package vdbe

import "sort"

// ephemeral is the table OP_OpenEphemeral opens for the two-pass UPDATE:
// rowids only, in increasing order. sqlite3 keeps it in a B-tree of its own
// (a temporary file or memory), apart from the database file and its page
// cache, so its form does not show in the file.
type ephemeral struct {
	keys []int64
	idx  int // the current row; len(keys) at the end
}

// insert adds rowid; an existing one is replaced, which leaves the set as
// it was.
func (e *ephemeral) insert(rowid int64) {
	i := sort.Search(len(e.keys), func(i int) bool { return e.keys[i] >= rowid })
	if i < len(e.keys) && e.keys[i] == rowid {
		return
	}
	e.keys = append(e.keys, 0)
	copy(e.keys[i+1:], e.keys[i:])
	e.keys[i] = rowid
}

func (e *ephemeral) first()       { e.idx = 0 }
func (e *ephemeral) next()        { e.idx++ }
func (e *ephemeral) eof() bool    { return e.idx >= len(e.keys) }
func (e *ephemeral) rowid() int64 { return e.keys[e.idx] }
