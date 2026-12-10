package btree

import (
	"encoding/binary"
	"errors"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/pager"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// The functions in this file follow btree.c of sqlite3 3.54.1 closely
// (zeroPage, cellSizePtr, allocateSpace, pageFindSlot, defragmentPage,
// freeSpace, dropCell, insertCell, sqlite3BtreeInsert): the bytes of a
// page after an insert must match what sqlite3 writes.

// ErrPageSplit and ErrOverflow refuse inserts that need a page split or
// overflow pages, which are not written yet.
var (
	ErrPageSplit = errors.New("unsupported: page split")
	ErrOverflow  = errors.New("unsupported: overflow pages")
)

func get2(b []byte) int    { return int(binary.BigEndian.Uint16(b)) }
func put2(b []byte, v int) { binary.BigEndian.PutUint16(b, uint16(v)) }
func get2NotZero(b []byte) int {
	if v := get2(b); v != 0 {
		return v
	}
	return 65536
}

// CreateTable makes a new, empty table B-tree at the end of the file and
// returns its root page (sqlite3BtreeCreateTable without autovacuum).
func CreateTable(p *pager.Pager) (uint32, error) {
	pgno, err := p.Allocate()
	if err != nil {
		return 0, err
	}
	d, err := p.Writable(pgno)
	if err != nil {
		return 0, err
	}
	d[0] = leafTable
	put2(d[5:], p.UsableSize()&0xffff)
	return pgno, nil
}

// leafPage is a table leaf being changed (part of sqlite3's MemPage).
type leafPage struct {
	pgno   uint32
	data   []byte
	hdr    int
	usable int
	nCell  int
	nFree  int
}

func (pg *leafPage) cellOffset() int { return pg.hdr + 8 }

// cellSize is cellSizePtrTableLeaf.
func (pg *leafPage) cellSize(pc int) (int, error) {
	if pc >= pg.usable {
		return 0, corruptf("page %d: cell offset %d out of page", pg.pgno, pc)
	}
	b := pg.data[pc:pg.usable]
	size, n1 := record.Varint(b)
	if n1 == 0 {
		return 0, corruptf("page %d: bad cell", pg.pgno)
	}
	_, n2 := record.Varint(b[n1:])
	if n2 == 0 {
		return 0, corruptf("page %d: bad cell", pg.pgno)
	}
	hdr := n1 + n2
	local := localSize(pg.usable, size)
	n := hdr + local
	if uint64(local) < size {
		n += 4
	}
	if n < 4 {
		n = 4
	}
	return n, nil
}

// computeFreeSpace is btreeComputeFreeSpace.
func (pg *leafPage) computeFreeSpace() error {
	d, hdr := pg.data, pg.hdr
	iCellFirst := pg.cellOffset() + 2*pg.nCell
	top := get2NotZero(d[hdr+5:])
	nFree := int(d[hdr+7]) + top
	pc := get2(d[hdr+1:])
	if pc > 0 {
		if pc < top {
			return corruptf("page %d: freeblock before content", pg.pgno)
		}
		for {
			if pc > pg.usable-4 {
				return corruptf("page %d: freeblock out of page", pg.pgno)
			}
			next := get2(d[pc:])
			size := get2(d[pc+2:])
			nFree += size
			if next <= pc+size+3 {
				if next != 0 {
					return corruptf("page %d: freeblocks overlap", pg.pgno)
				}
				if pc+size > pg.usable {
					return corruptf("page %d: freeblock out of page", pg.pgno)
				}
				break
			}
			pc = next
		}
	}
	if nFree > pg.usable || nFree < iCellFirst {
		return corruptf("page %d: bad free space", pg.pgno)
	}
	pg.nFree = nFree - iCellFirst
	return nil
}

// defragmentPage is defragmentPage.
func (pg *leafPage) defragment(nMaxFrag int) error {
	d, hdr := pg.data, pg.hdr
	cellOffset := pg.cellOffset()
	nCell := pg.nCell
	iCellFirst := cellOffset + 2*nCell
	usable := pg.usable
	var cbrk int
	done := false
	if int(d[hdr+7]) <= nMaxFrag {
		iFree := get2(d[hdr+1:])
		if iFree > usable-4 {
			return corruptf("page %d", pg.pgno)
		}
		if iFree != 0 {
			iFree2 := get2(d[iFree:])
			if iFree2 > usable-4 {
				return corruptf("page %d", pg.pgno)
			}
			if iFree2 == 0 || d[iFree2] == 0 && d[iFree2+1] == 0 {
				sz2 := 0
				sz := get2(d[iFree+2:])
				top := get2(d[hdr+5:])
				if top >= iFree {
					return corruptf("page %d", pg.pgno)
				}
				if iFree2 != 0 {
					if iFree+sz > iFree2 {
						return corruptf("page %d", pg.pgno)
					}
					sz2 = get2(d[iFree2+2:])
					if iFree2+sz2 > usable {
						return corruptf("page %d", pg.pgno)
					}
					copy(d[iFree+sz+sz2:], d[iFree+sz:iFree2])
					sz += sz2
				} else if iFree+sz > usable {
					return corruptf("page %d", pg.pgno)
				}
				cbrk = top + sz
				copy(d[cbrk:], d[top:iFree])
				for a := cellOffset; a < iCellFirst; a += 2 {
					pc := get2(d[a:])
					if pc < iFree {
						put2(d[a:], pc+sz)
					} else if pc < iFree2 {
						put2(d[a:], pc+sz2)
					}
				}
				done = true
			}
		}
	}
	if !done {
		cbrk = usable
		iCellLast := usable - 4
		iCellStart := get2(d[hdr+5:])
		if nCell > 0 {
			src := append([]byte(nil), d[:usable]...)
			tmp := &leafPage{pgno: pg.pgno, data: src, usable: usable}
			for i := 0; i < nCell; i++ {
				a := cellOffset + 2*i
				pc := get2(d[a:])
				if pc > iCellLast {
					return corruptf("page %d", pg.pgno)
				}
				size, err := tmp.cellSize(pc)
				if err != nil {
					return err
				}
				cbrk -= size
				if cbrk < iCellStart || pc+size > usable {
					return corruptf("page %d", pg.pgno)
				}
				put2(d[a:], cbrk)
				copy(d[cbrk:], src[pc:pc+size])
			}
		}
		d[hdr+7] = 0
	}
	if int(d[hdr+7])+cbrk-iCellFirst != pg.nFree {
		return corruptf("page %d: free space mismatch", pg.pgno)
	}
	put2(d[hdr+5:], cbrk)
	d[hdr+1], d[hdr+2] = 0, 0
	clear(d[iCellFirst:cbrk])
	return nil
}

// findSlot is pageFindSlot: it returns the offset of nByte bytes taken
// from a freeblock, or 0.
func (pg *leafPage) findSlot(nByte int) (int, error) {
	d, hdr := pg.data, pg.hdr
	iAddr := hdr + 1
	pc := get2(d[iAddr:])
	maxPC := pg.usable - nByte
	for pc <= maxPC {
		size := get2(d[pc+2:])
		if x := size - nByte; x >= 0 {
			if x < 4 {
				if d[hdr+7] > 57 {
					return 0, nil
				}
				copy(d[iAddr:iAddr+2], d[pc:pc+2])
				d[hdr+7] += byte(x)
				return pc, nil
			} else if x+pc > maxPC {
				return 0, corruptf("page %d", pg.pgno)
			}
			put2(d[pc+2:], x)
			return pc + x, nil
		}
		iAddr = pc
		pc = get2(d[pc:])
		if pc <= iAddr {
			if pc != 0 {
				return 0, corruptf("page %d", pg.pgno)
			}
			return 0, nil
		}
	}
	if pc > maxPC+nByte-4 {
		return 0, corruptf("page %d", pg.pgno)
	}
	return 0, nil
}

// allocateSpace is allocateSpace.
func (pg *leafPage) allocateSpace(nByte int) (int, error) {
	d, hdr := pg.data, pg.hdr
	gap := pg.cellOffset() + 2*pg.nCell
	top := get2(d[hdr+5:])
	if gap > top {
		if top == 0 && pg.usable == 65536 {
			top = 65536
		} else {
			return 0, corruptf("page %d", pg.pgno)
		}
	} else if top > pg.usable {
		return 0, corruptf("page %d", pg.pgno)
	}
	if (d[hdr+2] != 0 || d[hdr+1] != 0) && gap+2 <= top {
		idx, err := pg.findSlot(nByte)
		if err != nil {
			return 0, err
		}
		if idx != 0 {
			if idx <= gap {
				return 0, corruptf("page %d", pg.pgno)
			}
			return idx, nil
		}
	}
	if gap+2+nByte > top {
		if err := pg.defragment(min(4, pg.nFree-(2+nByte))); err != nil {
			return 0, err
		}
		top = get2NotZero(d[hdr+5:])
	}
	top -= nByte
	put2(d[hdr+5:], top)
	return top, nil
}

// freeSpace is freeSpace (without secure_delete).
func (pg *leafPage) freeSpace(iStart, iSize int) error {
	d, hdr := pg.data, pg.hdr
	iOrigSize := iSize
	iEnd := iStart + iSize
	iPtr := hdr + 1
	iFreeBlk := 0
	nFrag := 0
	if !(d[iPtr+1] == 0 && d[iPtr] == 0) {
		for {
			iFreeBlk = get2(d[iPtr:])
			if iFreeBlk >= iStart {
				break
			}
			if iFreeBlk <= iPtr {
				if iFreeBlk == 0 {
					break
				}
				return corruptf("page %d", pg.pgno)
			}
			iPtr = iFreeBlk
		}
		if iFreeBlk > pg.usable-4 {
			return corruptf("page %d", pg.pgno)
		}
		if iFreeBlk != 0 && iEnd+3 >= iFreeBlk {
			nFrag = iFreeBlk - iEnd
			if iEnd > iFreeBlk {
				return corruptf("page %d", pg.pgno)
			}
			iEnd = iFreeBlk + get2(d[iFreeBlk+2:])
			if iEnd > pg.usable {
				return corruptf("page %d", pg.pgno)
			}
			iSize = iEnd - iStart
			iFreeBlk = get2(d[iFreeBlk:])
		}
		if iPtr > hdr+1 {
			iPtrEnd := iPtr + get2(d[iPtr+2:])
			if iPtrEnd+3 >= iStart {
				if iPtrEnd > iStart {
					return corruptf("page %d", pg.pgno)
				}
				nFrag += iStart - iPtrEnd
				iSize = iEnd - iPtr
				iStart = iPtr
			}
		}
		if nFrag > int(d[hdr+7]) {
			return corruptf("page %d", pg.pgno)
		}
		d[hdr+7] -= byte(nFrag)
	}
	x := get2(d[hdr+5:])
	if iStart <= x {
		if iStart < x || iPtr != hdr+1 {
			return corruptf("page %d", pg.pgno)
		}
		put2(d[hdr+1:], iFreeBlk)
		put2(d[hdr+5:], iEnd)
	} else {
		put2(d[iPtr:], iStart)
		put2(d[iStart:], iFreeBlk)
		put2(d[iStart+2:], iSize)
	}
	pg.nFree += iOrigSize
	return nil
}

// dropCell is dropCell.
func (pg *leafPage) dropCell(idx, sz int) error {
	d, hdr := pg.data, pg.hdr
	ptr := pg.cellOffset() + 2*idx
	pc := get2(d[ptr:])
	if pc+sz > pg.usable {
		return corruptf("page %d", pg.pgno)
	}
	if err := pg.freeSpace(pc, sz); err != nil {
		return err
	}
	pg.nCell--
	if pg.nCell == 0 {
		clear(d[hdr+1 : hdr+5])
		d[hdr+7] = 0
		put2(d[hdr+5:], pg.usable&0xffff)
		pg.nFree = pg.usable - pg.hdr - 8
	} else {
		copy(d[ptr:], d[ptr+2:pg.cellOffset()+2*(pg.nCell+1)])
		put2(d[hdr+3:], pg.nCell)
		pg.nFree += 2
	}
	return nil
}

// insertCell is insertCellFast; the caller has checked that the cell fits.
func (pg *leafPage) insertCell(i int, cell []byte) error {
	idx, err := pg.allocateSpace(len(cell))
	if err != nil {
		return err
	}
	pg.nFree -= 2 + len(cell)
	d := pg.data
	copy(d[idx:], cell)
	ins := pg.cellOffset() + 2*i
	end := pg.cellOffset() + 2*pg.nCell
	copy(d[ins+2:end+2], d[ins:end])
	put2(d[ins:], idx)
	pg.nCell++
	d[pg.hdr+4]++
	if d[pg.hdr+4] == 0 {
		d[pg.hdr+3]++
	}
	return nil
}

// Insert writes the row (rowid, payload) into the table, replacing a row
// with the same rowid (sqlite3BtreeInsert on a table). The cursor is left
// on the new row.
func (c *Cursor) Insert(rowid int64, payload []byte) error {
	u := c.p.UsableSize()
	if len(payload) > u-35 {
		return ErrOverflow
	}
	cell := record.AppendVarint(nil, uint64(len(payload)))
	cell = record.AppendVarint(cell, uint64(rowid))
	cell = append(cell, payload...)
	for len(cell) < 4 {
		cell = append(cell, 0)
	}
	if err := c.moveTo(rowid); err != nil {
		return err
	}
	f := &c.stack[len(c.stack)-1]
	idx := f.idx
	d, err := c.p.Writable(f.pgno)
	if err != nil {
		return err
	}
	pg := &leafPage{pgno: f.pgno, data: d, hdr: f.hdr, usable: u, nCell: f.nCells}
	if err := pg.computeFreeSpace(); err != nil {
		return err
	}
	if idx < pg.nCell {
		if k, err := f.key(idx); err != nil {
			return err
		} else if k == rowid {
			pc := get2(d[pg.cellOffset()+2*idx:])
			old, err := pg.cellSize(pc)
			if err != nil {
				return err
			}
			// A cell with overflow pages is never overwritten in place
			// (info.nLocal==info.nPayload).
			if old == len(cell) && !pg.hasOverflow(pc) {
				copy(d[pc:], cell)
				return c.reseek(rowid)
			}
			if pg.hasOverflow(pc) {
				return errors.New("unsupported: replacing a row with overflow pages")
			}
			if err := pg.dropCell(idx, old); err != nil {
				return err
			}
		}
	}
	if len(cell)+2 > pg.nFree {
		return ErrPageSplit
	}
	if err := pg.insertCell(idx, cell); err != nil {
		return err
	}
	return c.reseek(rowid)
}

// hasOverflow reports whether the cell at pc spills to overflow pages.
func (pg *leafPage) hasOverflow(pc int) bool {
	size, _ := record.Varint(pg.data[pc:])
	return uint64(localSize(pg.usable, size)) < size
}

// reseek reloads the cursor's pages after a change and moves it to rowid.
func (c *Cursor) reseek(rowid int64) error {
	_, err := c.SeekRowid(rowid)
	return err
}

// LastRowid returns the largest rowid in the table, or 0 when it is empty
// (for OP_NewRowid).
func (c *Cursor) LastRowid() (int64, bool, error) {
	c.stack = c.stack[:0]
	c.eof = false
	pgno := c.root
	for {
		if len(c.stack) >= maxDepth {
			return 0, false, corruptf("B-tree rooted at page %d is deeper than %d levels", c.root, maxDepth)
		}
		f, err := c.load(pgno)
		if err != nil {
			return 0, false, err
		}
		if f.leaf {
			if f.nCells == 0 {
				c.eof = true
				return 0, false, nil
			}
			f.idx = f.nCells - 1
			c.stack = append(c.stack, f)
			k, err := f.key(f.idx)
			return k, true, err
		}
		f.idx = f.nCells
		c.stack = append(c.stack, f)
		if pgno, err = f.child(f.nCells); err != nil {
			return 0, false, err
		}
	}
}
