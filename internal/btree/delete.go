package btree

import (
	"errors"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/pager"
)

// Delete removes the row the cursor is on (sqlite3BtreeDelete on a table,
// 82600). With savePosition (BTREE_SAVEPOSITION) the next Next moves to
// the row after the deleted one; otherwise the cursor is left nowhere.
//
// Table rows live only on leaves, so the branch that deletes from an
// interior page (index B-trees) is not ported.
func (c *Cursor) Delete(savePosition bool) error {
	if c.eof || len(c.stack) == 0 {
		return errors.New("btree: cursor is not on a row")
	}
	leaf := &c.stack[len(c.stack)-1]
	if !leaf.leaf {
		return errors.New("btree: deleting from an interior page")
	}
	rowid, err := leaf.key(leaf.idx)
	if err != nil {
		return err
	}
	b := newBtFor(c)
	// The cursor's path, held while the cell goes and through balance.
	pages := make([]*memPage, len(c.stack))
	idxs := make([]int, len(c.stack))
	for i := range c.stack {
		pg, err := b.getAndInitPage(c.stack[i].pgno)
		if err != nil {
			return err
		}
		pages[i], idxs[i] = pg, c.stack[i].idx
		b.hold(pg.pgno)
	}
	pg := pages[len(pages)-1]
	iCellIdx := leaf.idx
	if pg.nCell <= iCellIdx {
		return corruptf("page %d", pg.pgno)
	}
	pCell := pg.findCell(iCellIdx)
	if pg.nFree < 0 {
		if err := pg.computeFreeSpace(); err != nil {
			return err
		}
	}
	if pCell < pg.cellOffset+2*pg.nCell {
		return corruptf("page %d", pg.pgno)
	}

	// bPreserve: 2 keeps the cursor where it is (CURSOR_SKIPNEXT); 1
	// saves the key to seek it again (saveCursorKey).
	bPreserve := 0
	if savePosition {
		if pg.nFree+pg.cellSize(pg.data[pCell:])+2 > b.usable*2/3 || pg.nCell == 1 {
			bPreserve = 1
		} else {
			bPreserve = 2
		}
	}

	if err := pg.write(); err != nil {
		return err
	}
	info, err := b.clearCell(pg, pCell)
	if err != nil {
		return err
	}
	if err := pg.dropCell(iCellIdx, info.nSize); err != nil {
		return err
	}
	if pg.nFree*3 > b.usable*2 {
		if err := b.balance(pages, idxs); err != nil {
			return err
		}
	}

	if bPreserve == 2 {
		// The cells after the deleted one moved down: the cursor's index
		// already names the next cell (skipNext 1), or is past the last
		// cell (skipNext -1, then Next moves to the next leaf).
		leaf.nCells--
		c.skipNext = true
		return nil
	}
	// moveToRoot; with bPreserve, CURSOR_REQUIRESEEK on the saved key.
	c.stack = c.stack[:0]
	c.eof = true
	c.requireSeek = bPreserve == 1
	c.savedKey = rowid
	return nil
}

// restore is btreeRestoreCursorPosition followed by the skipNext rule of
// sqlite3BtreeNext: the cursor moves to the first row after the deleted
// one, and Next does not move it again.
func (c *Cursor) restore() error {
	c.requireSeek = false
	if err := c.moveTo(c.savedKey); err != nil {
		return err
	}
	return c.settle()
}

// clearCell is BTREE_CLEAR_CELL (79812): it parses the leaf cell at
// offset pCell and frees its overflow pages (clearCellOverflow, 79738).
func (b *bt) clearCell(pg *memPage, pCell int) (cellInfo, error) {
	info := pg.parseCell(pg.data[pCell:])
	if uint32(info.nLocal) == info.nPayload {
		return info, nil
	}
	if pCell+info.nSize > b.pageSize {
		return info, corruptf("page %d", pg.pgno)
	}
	ovflPgno := get4(pg.data[pCell+info.nSize-4:])
	ovflPageSize := uint32(b.usable - 4)
	nOvfl := (info.nPayload - uint32(info.nLocal) + ovflPageSize - 1) / ovflPageSize
	for ; nOvfl > 0; nOvfl-- {
		if ovflPgno < 2 || ovflPgno > b.p.PageCount() {
			return info, corruptf("overflow page %d", ovflPgno)
		}
		// getOverflowPage reads the next page number, except on the last
		// page. No overflow page of a cell being deleted is in use
		// elsewhere: if one is, it is not an overflow page.
		if b.refs(ovflPgno) > 0 {
			return info, corruptf("overflow page %d is in use", ovflPgno)
		}
		ovfl, err := b.getPage(ovflPgno)
		if err != nil {
			return info, err
		}
		b.hold(ovflPgno)
		iNext := uint32(0)
		if nOvfl > 1 {
			iNext = get4(ovfl.data)
		}
		err = b.freePage(ovfl)
		b.release(ovfl.pgno)
		if err != nil {
			return info, err
		}
		ovflPgno = iNext
	}
	return info, nil
}

// ClearTable deletes every row of the table B-tree rooted at root, leaving
// the root an empty leaf (sqlite3BtreeClearTable, 83051).
func ClearTable(p *pager.Pager, root uint32, peers Peers) error {
	b := newBt(p)
	b.root, b.peers = root, peers
	return b.clearDatabasePage(root, 0)
}

// clearDatabasePage (82979): the children of each cell, then the cell's
// overflow pages, then the right-most child; then the page itself is freed
// (bit 0 of freePageFlag) or, for the root, made an empty leaf. A page in
// use elsewhere, such as an ancestor, is corrupt.
func (b *bt) clearDatabasePage(pgno uint32, freePageFlag int) error {
	if pgno > b.p.PageCount() {
		return corruptf("page %d past the end of the file", pgno)
	}
	if freePageFlag>>1 > maxDepth {
		return corruptf("B-tree at page %d is deeper than %d levels", pgno, maxDepth)
	}
	pg, err := b.getAndInitPage(pgno)
	if err != nil {
		return err
	}
	if n := b.refs(pgno); pgno == 1 && n != 1 || pgno != 1 && n != 0 {
		return corruptf("page %d to clear is in use", pgno)
	}
	b.hold(pgno)
	defer b.release(pgno)
	hdr := pg.hdrOffset
	for i := 0; i < pg.nCell; i++ {
		pCell := pg.findCell(i)
		if !pg.leaf {
			if err := b.clearDatabasePage(get4(pg.data[pCell:]), (freePageFlag+2)|1); err != nil {
				return err
			}
			continue // an interior table cell has no payload
		}
		if _, err := b.clearCell(pg, pCell); err != nil {
			return err
		}
	}
	if !pg.leaf {
		if err := b.clearDatabasePage(get4(pg.data[hdr+8:]), (freePageFlag+2)|1); err != nil {
			return err
		}
	}
	if freePageFlag&1 != 0 {
		return b.freePage(pg)
	}
	if err := pg.write(); err != nil {
		return err
	}
	pg.zeroPage(pg.data[hdr] | ptfLeaf)
	return nil
}
