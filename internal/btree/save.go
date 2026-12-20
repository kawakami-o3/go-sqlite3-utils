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
		c.stack = c.stack[:0]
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
		c.stack = c.stack[:0]
		c.positioned = false
		return nil
	}
	k, err := leaf.key(idx)
	if err != nil {
		return err
	}
	c.savedKey, c.skipNext = k, skip
	c.stack = c.stack[:0]
	c.eof, c.requireSeek = true, true
	return nil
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
// end on the same rows.
func (c *Cursor) Restore() (bool, error) {
	if !c.requireSeek {
		return c.skipNext == 0 && !c.eof, nil
	}
	c.requireSeek = false
	skip := c.skipNext
	if err := c.moveTo(c.savedKey); err != nil {
		return false, err
	}
	leaf := &c.stack[len(c.stack)-1]
	if leaf.idx < leaf.nCells {
		k, err := leaf.key(leaf.idx)
		if err != nil {
			return false, err
		}
		if k == c.savedKey {
			c.skipNext = skip
			return skip == 0, nil
		}
	}
	c.skipNext = 1
	return false, nil
}
