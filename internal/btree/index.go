package btree

import "github.com/kawakami-o3/go-sqlite3-utils/internal/pager"

// OpenIndex opens a cursor on the index B-tree rooted at page root. compare
// returns the comparison with a whole entry, with which the cursor finds its
// entry again after a write moved it. See OpenTable.
func OpenIndex(p *pager.Pager, root uint32, peers Peers, compare func(entry []byte) KeyCompare) *Cursor {
	return &Cursor{p: p, root: root, peers: peers, eof: true, index: true, compare: compare}
}

// KeyCompare compares an index entry with the key sought: negative when the
// entry is less than it, positive when it is greater. The error is that of
// a corrupt entry.
type KeyCompare func(entry []byte) (int, error)

// IndexMoveto is sqlite3BtreeIndexMoveto: it seeks the entry for which cmp
// is 0. The result is 0 when there is one, which the cursor is then on, on
// a leaf or not. Otherwise it is that of the last comparison, and the
// cursor is on the entry compared, on the leaf where the key would go: just
// after that entry when the result is negative, and just before it when it
// is positive. In an empty index it is -1, and the cursor is at EOF.
func (c *Cursor) IndexMoveto(cmp KeyCompare) (int, error) {
	// A cursor on the last leaf stays there when the key belongs on it.
	if c.onLastLeaf() {
		f := &c.stack[len(c.stack)-1]
		if f.idx == f.nCells-1 {
			if r, ok := c.compareLocal(f, f.idx, cmp); ok && r <= 0 {
				return r, nil
			}
		}
		if len(c.stack) > 1 {
			if r, ok := c.compareLocal(f, 0, cmp); ok && r <= 0 {
				c.validNKey, c.validOvfl, c.atLast = false, false, false
				return c.searchIndex(cmp)
			}
		}
	}
	if err := c.toRoot(); err != nil {
		return 0, err
	}
	if f := &c.stack[0]; f.leaf && f.nCells == 0 {
		c.eof = true
		return -1, nil
	}
	return c.searchIndex(cmp)
}

// onLastLeaf reports whether the cursor is on an entry of the right-most
// leaf (CURSOR_VALID and cursorOnLastPage).
func (c *Cursor) onLastLeaf() bool {
	if !c.valid() || !c.stack[len(c.stack)-1].leaf {
		return false
	}
	for _, f := range c.stack[:len(c.stack)-1] {
		if f.idx < f.nCells {
			return false
		}
	}
	return true
}

// localKey returns the entry at cell i of f when it is all on the page and
// its size takes at most 2 bytes, as sqlite3BtreeIndexMoveto tests it. ok
// is false for any other cell; past is set for one that runs off the page.
func (c *Cursor) localKey(f *frame, i int) (key []byte, ok, past bool) {
	off, err := f.cellOffset(i)
	if err != nil {
		return nil, false, true
	}
	if !f.leaf {
		off += 4
	}
	d := f.page
	if off+1 >= len(d) {
		return nil, false, true
	}
	maxLocal := c.btree().maxLocal
	n := int(d[off])
	if n <= min(127, maxLocal) {
		if off+n >= len(d) {
			return nil, false, true
		}
		return d[off+1 : off+1+n], true, false // what follows is in its capacity
	}
	if d[off+1]&0x80 == 0 {
		if n = (n&0x7f)<<7 + int(d[off+1]); n <= maxLocal && off+n < len(d) {
			return d[off+2 : min(off+2+n, len(d))], true, false
		}
	}
	return nil, false, false
}

// compareLocal is indexCellCompare: ok is false when the entry is not
// compared, or is corrupt.
func (c *Cursor) compareLocal(f *frame, i int, cmp KeyCompare) (r int, ok bool) {
	key, ok, _ := c.localKey(f, i)
	if !ok {
		return 0, false
	}
	r, err := cmp(key)
	return r, err == nil
}

// searchIndex seeks from the page at the top of the stack down.
func (c *Cursor) searchIndex(cmp KeyCompare) (int, error) {
	for {
		f := &c.stack[len(c.stack)-1]
		lwr, upr := 0, f.nCells-1
		idx := upr >> 1
		var r int
		for {
			key, ok, past := c.localKey(f, idx)
			if past {
				return 0, corruptf("page %d: cell %d out of page", f.pgno, idx)
			}
			var err error
			if !ok {
				// Part of the entry is on overflow pages.
				f.idx = idx
				if key, err = c.wholeKey(); err != nil {
					return 0, err
				}
			}
			if r, err = cmp(key); err != nil {
				return 0, err
			}
			if r == 0 {
				f.idx = idx
				return 0, nil
			}
			if r < 0 {
				lwr = idx + 1
			} else {
				upr = idx - 1
			}
			if lwr > upr {
				break
			}
			idx = (lwr + upr) >> 1
		}
		if f.leaf {
			f.idx = idx
			return r, nil
		}
		f.idx = lwr
		if err := c.child(lwr); err != nil {
			return 0, err
		}
	}
}

// wholeKey reads the entry the cursor is on, with its overflow pages.
func (c *Cursor) wholeKey() ([]byte, error) {
	leaf := &c.stack[len(c.stack)-1]
	n, err := c.PayloadSize()
	if err != nil {
		return nil, err
	}
	if n < 2 || n/uint64(c.p.UsableSize()) > uint64(c.p.PageCount()) {
		return nil, corruptf("page %d: an entry of %d bytes", leaf.pgno, n)
	}
	key, err := c.ReadPayload(0, n)
	c.validOvfl = false
	return key, err
}

// PayloadSize is sqlite3BtreePayloadSize.
func (c *Cursor) PayloadSize() (uint64, error) {
	_, n, _, err := c.cell()
	return n & 0xffffffff, err
}

// Entry returns the entry the cursor is on, of the size PayloadSize gives
// (sqlite3VdbeMemFromBtreeZeroOffset): the bytes of the page, valid until the
// cursor moves, when they are all there.
func (c *Cursor) Entry(size uint64) ([]byte, error) {
	_, n, b, err := c.cell()
	if err != nil {
		return nil, err
	}
	if local := uint64(c.localSize(n)); size <= local && size <= uint64(len(b)) {
		return b[:size], nil
	}
	return c.ReadPayload(0, size)
}

// SeekEnd moves to the last entry (OP_SeekEnd), after which InsertKey with a
// seekResult of -1 appends one. A cursor on an entry stays there: it is the one
// appended last.
func (c *Cursor) SeekEnd() error {
	if c.valid() {
		return nil
	}
	if err := c.Last(); err != nil || !c.eof {
		return err
	}
	// An empty index: the entry goes on its root.
	return c.toRoot()
}

// InsertKey adds an entry to the index: the index branch of
// sqlite3BtreeInsert. seekResult, when not 0, is what IndexMoveto returned
// for the key, the cursor not having moved since; otherwise the place is
// sought with cmp. An equal entry is replaced.
func (c *Cursor) InsertKey(key []byte, cmp KeyCompare, seekResult int) error {
	if err := SaveAll(c.peers, c.root, c); err != nil {
		return err
	}
	loc := seekResult
	if loc == 0 {
		var err error
		if loc, err = c.IndexMoveto(cmp); err != nil {
			return err
		}
	}
	if len(c.stack) == 0 {
		return corruptf("index %d: no place for the entry", c.root)
	}
	b := newBtFor(c)
	if loc == 0 {
		leaf := &c.stack[len(c.stack)-1]
		pg, err := b.pathPage(leaf.pgno)
		if err != nil {
			return err
		}
		if leaf.idx >= pg.nCell {
			return corruptf("page %d", pg.pgno)
		}
		off := pg.findCell(leaf.idx)
		if info := pg.parseCell(pg.data[off:]); info.nPayload == uint32(len(key)) {
			return b.overwriteCell(pg, off, info, key)
		}
	}
	return c.put(b, 0, key, loc, false)
}
