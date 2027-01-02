package vdbe

import "sort"

// ephemeral is a cursor on the table OP_OpenEphemeral opens: the rowids of a
// two-pass UPDATE, or the rows of a view or subquery. sqlite3 keeps it in a
// B-tree of its own (a temporary file or memory), apart from the database file
// and its page cache, so its form does not show in the file.
type ephemeral struct {
	*ephemeralData
	idx int // the current row; outside of keys at the end
}

// ephemeralData is the content of an ephemeral table, which an OP_OpenDup cursor
// shares with the cursor it duplicates: the rowids in increasing order, and the
// record of each.
type ephemeralData struct {
	keys []int64
	rows [][]byte
}

// insert adds a row; one of the same rowid is replaced.
func (e *ephemeral) insert(rowid int64, row []byte) {
	n := len(e.keys)
	i := n
	if n > 0 && e.keys[n-1] >= rowid {
		i = sort.Search(n, func(i int) bool { return e.keys[i] >= rowid })
		if e.keys[i] == rowid {
			e.rows[i] = row
			return
		}
	}
	e.keys, e.rows = append(e.keys, 0), append(e.rows, nil)
	copy(e.keys[i+1:], e.keys[i:])
	copy(e.rows[i+1:], e.rows[i:])
	e.keys[i], e.rows[i] = rowid, row
}

// deleteFirst deletes the first row, which the cursor is on.
func (e *ephemeral) deleteFirst() {
	e.rows[0] = nil
	e.keys, e.rows = e.keys[1:], e.rows[1:]
}

// newRowid is the rowid after the last one.
func (e *ephemeral) newRowid() int64 {
	if n := len(e.keys); n > 0 {
		return e.keys[n-1] + 1
	}
	return 1
}

func (e *ephemeral) first()       { e.idx = 0 }
func (e *ephemeral) last()        { e.idx = len(e.keys) - 1 }
func (e *ephemeral) next()        { e.idx++ }
func (e *ephemeral) prev()        { e.idx-- }
func (e *ephemeral) end()         { e.idx = len(e.keys) }
func (e *ephemeral) eof() bool    { return e.idx < 0 || e.idx >= len(e.keys) }
func (e *ephemeral) rowid() int64 { return e.keys[e.idx] }
