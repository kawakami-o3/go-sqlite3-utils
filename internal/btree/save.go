package btree

// A write to a table B-tree first saves the position of every other cursor
// on that table (saveAllCursors), of this statement or another one on the
// connection: the write may move the cells under them. A saved cursor
// holds no pages, and seeks its row again when it is next moved or read
// (btreeRestoreCursorPosition). Cursors on other tables keep their pages,
// which the write does not change.

// SaveAll is saveAllCursors(pBt, iRoot, pExcept): every cursor of peers
// on the table rooted at root, or on every table when root is 0, except
// except, saves its position.
func SaveAll(peers Peers, root uint32, except *Cursor) error {
	if peers == nil {
		return nil
	}
	var err error
	peers.EachCursor(func(c *Cursor) {
		if err == nil && c != except && (root == 0 || c.root == root) {
			err = c.save()
		}
	})
	return err
}

// save is saveCursorPosition for a cursor on a row (CURSOR_VALID or
// CURSOR_SKIPNEXT, whose skipNext it keeps), and btreeReleaseAllCursorPages
// for any other: either way the cursor holds no pages afterwards.
func (c *Cursor) save() error {
	if c.requireSeek {
		return nil
	}
	if c.eof || len(c.stack) == 0 {
		c.releaseAll()
		c.positioned = false
		return nil
	}
	leaf := &c.stack[len(c.stack)-1]
	idx, skip := leaf.idx, c.skipNext
	if skip > 0 && idx >= leaf.nCells {
		// After Delete past the last cell of the leaf, sqlite3 leaves the
		// cursor on the last cell with skipNext -1 (sqlite3BtreeDelete).
		idx, skip = idx-1, -1
	}
	if idx < 0 || idx >= leaf.nCells {
		c.releaseAll()
		c.positioned = false
		return nil
	}
	leaf.idx = idx
	if err := c.saveKey(); err != nil {
		return err
	}
	c.oldSkip = skip
	c.releaseAll()
	c.eof, c.requireSeek = true, true
	return nil
}

// saveKey is saveCursorKey: it keeps the rowid, or the whole index entry,
// that the cursor is on.
func (c *Cursor) saveKey() (err error) {
	top := &c.stack[len(c.stack)-1]
	if !c.index {
		c.savedKey, err = top.key(top.idx)
		return err
	}
	n, err := c.PayloadSize()
	if err == nil {
		c.savedEntry, err = c.ReadPayload(0, n)
	}
	return err
}

// Fault makes every later use of the cursor fail with err (CURSOR_FAULT in
// sqlite3BtreeTripAllCursors).
func (c *Cursor) Fault(err error) {
	c.releaseAll()
	c.fault, c.eof, c.requireSeek, c.positioned = err, true, true, false
}

// Moved reports whether the cursor's position was saved, so that it must
// seek its row again before it is read (sqlite3BtreeCursorHasMoved for a
// cursor in CURSOR_REQUIRESEEK).
func (c *Cursor) Moved() bool { return c.requireSeek }

// Restore is btreeRestoreCursorPosition: the cursor seeks the key it
// saved. It reports whether it is on that row again (sqlite3's
// *pDifferentRow is the opposite). When the row is gone, the cursor is on
// the first row after it, or past the end of the leaf, with skipNext
// positive so that Next does not move it again; sqlite3 is on a neighbour
// of the key with skipNext the sign of the comparison, and Next and Prev
// end on the same rows. An index cursor is as sqlite3's.
func (c *Cursor) Restore() (bool, error) {
	if !c.requireSeek {
		return c.skipNext == 0 && !c.eof, nil
	}
	if c.fault != nil {
		return false, c.fault
	}
	c.requireSeek = false
	if c.index {
		c.eof = true
		res, err := c.IndexMoveto(c.compare(c.savedEntry))
		if err != nil {
			return false, err
		}
		if res == 0 {
			res = int(c.oldSkip)
		}
		if !c.eof {
			c.skipNext, c.oldSkip = int8(res), int8(res)
		}
		return res == 0 && !c.eof, nil
	}
	cmp, err := c.moveTo(c.savedKey)
	if err != nil {
		return false, err
	}
	if cmp == 0 {
		c.skipNext = c.oldSkip
		return c.skipNext == 0, nil
	}
	c.skipNext, c.oldSkip = 1, cmp
	return false, nil
}
