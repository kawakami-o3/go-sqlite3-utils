package btree

import (
	"errors"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/pager"
)

// Delete removes the row or index entry the cursor is on
// (sqlite3BtreeDelete, 82600). With savePosition (BTREE_SAVEPOSITION) the
// next Next moves to the one after the deleted one; otherwise the cursor is
// left nowhere.
//
// An entry of an interior page of an index is replaced by the one before
// it, which is always the last of a leaf below.
func (c *Cursor) Delete(savePosition bool) error {
	if c.requireSeek {
		// btreeRestoreCursorPosition; a row that is gone is not deleted.
		if ok, err := c.Restore(); err != nil || !ok {
			return err
		}
	}
	if c.eof || len(c.stack) == 0 {
		return errors.New("btree: cursor is not on a row")
	}
	leaf := &c.stack[len(c.stack)-1]
	b := newBtFor(c)
	// The cursor's path, which it holds while the cell goes and through
	// balance.
	pages, idxs, err := b.path(c)
	if err != nil {
		return err
	}
	iCellDepth := len(pages) - 1
	pg := pages[iCellDepth]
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
		if !pg.leaf || pg.nFree+pg.cellSize(pg.data[pCell:])+2 > b.usable*2/3 || pg.nCell == 1 {
			bPreserve = 1
			if err := c.saveKey(); err != nil {
				return err
			}
		} else {
			bPreserve = 2
		}
	}

	if !pg.leaf {
		// sqlite3BtreePrevious: down to the last cell of the leaf.
		if err := c.child(iCellIdx); err != nil {
			return err
		}
		for {
			f := &c.stack[len(c.stack)-1]
			if f.leaf {
				f.idx = f.nCells - 1
				break
			}
			f.idx = f.nCells
			if err := c.child(f.nCells); err != nil {
				return err
			}
		}
		if pages, idxs, err = b.path(c); err != nil {
			return err
		}
	}

	// saveAllCursors(pBt, pCur->pgnoRoot, pCur) (sqlite3BtreeDelete).
	if err := SaveAll(c.peers, c.root, c); err != nil {
		return err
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
	pLeaf := pages[len(pages)-1]
	if !pg.leaf {
		// The last cell of the leaf takes the place of the deleted one.
		if pLeaf.nFree < 0 {
			if err := pLeaf.computeFreeSpace(); err != nil {
				return err
			}
		}
		at := pLeaf.findCell(pLeaf.nCell - 1)
		if at < 4 {
			return corruptf("page %d", pLeaf.pgno)
		}
		nCell := pLeaf.cellSize(pLeaf.data[at:])
		if err := pLeaf.write(); err != nil {
			return err
		}
		sz := nCell
		if pLeaf.data[at] == 2 {
			sz-- // padded to 4 bytes on the leaf only
		}
		if at+sz > len(pLeaf.data) {
			return corruptf("page %d", pLeaf.pgno)
		}
		if err := pg.insertCell(iCellIdx, pLeaf.data[at-4:at+sz], pages[iCellDepth+1].pgno); err != nil {
			return err
		}
		if err := pLeaf.dropCell(pLeaf.nCell-1, nCell); err != nil {
			return err
		}
	}
	// The leaf first, which may balance the pages above it too; then the
	// page the entry was deleted from, unless that was reached.
	held := pages
	stay := pg.leaf && pLeaf.nFree*3 <= b.usable*2 // the path does not change
	if pLeaf.nFree*3 > b.usable*2 {
		held, err = b.balance(pages, idxs)
	}
	if err == nil && len(held)-1 > iCellDepth {
		for len(held)-1 > iCellDepth {
			b.release(held[len(held)-1].pgno)
			held = held[:len(held)-1]
		}
		held, err = b.balance(held, idxs)
	}
	if !stay {
		c.adopt(held)
	}
	if err != nil {
		return err
	}

	if bPreserve == 2 {
		// The cells after the deleted one moved down: the cursor's index
		// already names the next cell (skipNext 1), or is past the last
		// cell (skipNext -1, then Next moves to the next leaf).
		leaf.nCells--
		c.skipNext, c.oldSkip = 1, 1
		if leaf.idx >= leaf.nCells {
			c.oldSkip = -1
		}
		return nil
	}
	// moveToRoot; with bPreserve, btreeReleaseAllCursorPages and
	// CURSOR_REQUIRESEEK on the saved key.
	for len(c.stack) > 1 {
		c.pop()
	}
	c.stack = c.stack[:0]
	c.rootHeld = true
	c.validNKey, c.atLast = false, false
	c.eof = true
	if bPreserve == 1 {
		c.releaseAll()
		c.requireSeek = true
	}
	return nil
}

// clearCell is BTREE_CLEAR_CELL (79812): it parses the cell at
// offset pCell and frees its overflow pages (clearCellOverflow, 79738).
// Each overflow page but the last is fetched to read the next page number
// (getOverflowPage); the last is only looked up in the page cache. No
// overflow page of a cell being deleted is in use elsewhere: if one is, it
// is not an overflow page.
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
	for nOvfl > 0 {
		nOvfl--
		if ovflPgno < 2 || ovflPgno > b.p.PageCount() {
			return info, corruptf("overflow page %d", ovflPgno)
		}
		var ovfl *memPage
		iNext := uint32(0)
		if nOvfl > 0 {
			var err error
			if ovfl, err = b.getPage(ovflPgno); err != nil {
				return info, err
			}
			iNext = get4(ovfl.data)
		} else {
			ovfl = b.lookup(ovflPgno)
		}
		var err error
		if ovfl != nil && b.refs(ovflPgno) != 1 {
			err = corruptf("overflow page %d is in use", ovflPgno)
		} else {
			err = b.freePage(ovfl, ovflPgno)
		}
		if ovfl != nil {
			b.release(ovflPgno)
		}
		if err != nil {
			return info, err
		}
		ovflPgno = iNext
	}
	return info, nil
}

// ClearTable deletes every row of the table or index rooted at root, leaving
// the root an empty leaf (sqlite3BtreeClearTable, 83051). It returns the number
// of rows of a table.
func ClearTable(p *pager.Pager, root uint32, peers Peers) (int64, error) {
	// saveAllCursors(pBt, iTable, 0) (sqlite3BtreeClearTable).
	if err := SaveAll(peers, root, nil); err != nil {
		return 0, err
	}
	b := newBt(p)
	b.root, b.peers = root, peers
	var n int64
	err := b.clearDatabasePage(root, 0, &n)
	return n, err
}

// clearDatabasePage (82979): the children of each cell, then the cell's
// overflow pages, then the right-most child; then the page itself is freed
// (bit 0 of freePageFlag) or, for the root, made an empty leaf. A page in
// use elsewhere, such as an ancestor, is corrupt. It adds the cells of the
// leaves to *nCell.
func (b *bt) clearDatabasePage(pgno uint32, freePageFlag int, nCell *int64) error {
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
	defer b.release(pgno)
	if n := b.refs(pgno); pgno == 1 && n != 2 || pgno != 1 && n != 1 {
		return corruptf("page %d to clear is in use", pgno)
	}
	hdr := pg.hdrOffset
	for i := 0; i < pg.nCell; i++ {
		pCell := pg.findCell(i)
		if !pg.leaf {
			if err := b.clearDatabasePage(get4(pg.data[pCell:]), (freePageFlag+2)|1, nCell); err != nil {
				return err
			}
			if pg.intKey {
				continue // an interior table cell has no payload
			}
		}
		if _, err := b.clearCell(pg, pCell); err != nil {
			return err
		}
	}
	if !pg.leaf {
		if err := b.clearDatabasePage(get4(pg.data[hdr+8:]), (freePageFlag+2)|1, nCell); err != nil {
			return err
		}
	}
	if pg.leaf {
		*nCell += int64(pg.nCell)
	}
	if freePageFlag&1 != 0 {
		return b.freePage(pg, pgno)
	}
	if err := pg.write(); err != nil {
		return err
	}
	pg.zeroPage(pg.data[hdr] | ptfLeaf)
	return nil
}
