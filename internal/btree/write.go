package btree

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/pager"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// The functions in this file and in balance.go port btree.c of sqlite3
// 3.54.1 function by function, in the same order of steps: the bytes of
// every page after an insert must match what sqlite3 writes, down to the
// unused space, the order in which free slots are taken and which page
// number each buffer ends up with. Comments name the sqlite3 function
// (and line in the 3.54.1 amalgamation) each Go function follows.

// Page type flags (PTF_*).
const (
	ptfIntKey   = 0x01
	ptfZeroData = 0x02
	ptfLeafData = 0x04
	ptfLeaf     = 0x08
)

func get2(b []byte) int    { return int(binary.BigEndian.Uint16(b)) }
func put2(b []byte, v int) { binary.BigEndian.PutUint16(b, uint16(v)) }
func get2NotZero(b []byte) int {
	if v := get2(b); v != 0 {
		return v
	}
	return 65536
}
func get4(b []byte) uint32    { return binary.BigEndian.Uint32(b) }
func put4(b []byte, v uint32) { binary.BigEndian.PutUint32(b, v) }

// bt is the part of sqlite3's BtShared the B-tree code needs: the pager
// and the sizes, and for a write its cursors.
type bt struct {
	p                *pager.Pager
	pageSize, usable int
	maxLeaf, minLeaf int
	// maxLocal and minLocal are those of index pages.
	maxLocal, minLocal int
	// The cursor that writes, the table it writes and the other cursors.
	writer *Cursor
	root   uint32
	peers  Peers
}

func newBt(p *pager.Pager) *bt {
	u := p.UsableSize()
	return &bt{
		p:        p,
		pageSize: p.PageSize(),
		usable:   u,
		maxLeaf:  u - 35,
		minLeaf:  (u-12)*32/255 - 23,
		maxLocal: (u-12)*64/255 - 23,
		minLocal: (u-12)*32/255 - 23,
	}
}

// newBtFor is newBt for a write through cursor c.
func newBtFor(c *Cursor) *bt {
	b := newBt(c.p)
	b.writer, b.root, b.peers = c, c.root, c.peers
	return b
}

// memPage is sqlite3's MemPage: what is known of a cached page. As in
// sqlite3 it lives with the page in the page cache (pager.Extra), so the
// page a cursor holds (with its overflow cells) is the one balance_nonroot
// finds among the siblings.
type memPage struct {
	bt *bt
	// isInit is set once the page has been read as a B-tree page. It
	// stays when the page is released, and when the statement ends.
	isInit     bool
	pgno       uint32
	data       []byte // the whole page, the pager's buffer
	hdrOffset  int    // 100 on page 1, else 0
	leaf       bool
	intKey     bool
	intKeyLeaf bool
	// childPtrSize is 4 on interior pages, 0 on leaves.
	childPtrSize int
	nCell        int
	cellOffset   int // offset of the cell pointer array
	nFree        int // free bytes, -1 until computed
	// Cells that did not fit (apOvfl), and the index each would have
	// (aiOvfl).
	nOverflow          int
	apOvfl             [4][]byte
	aiOvfl             [4]int
	maxLocal, minLocal int
}

// page is btreePageFromDbPage: the memPage of page pgno, which is
// referenced and holds data.
func (b *bt) page(pgno uint32, data []byte) *memPage {
	pg, _ := b.p.Extra(pgno).(*memPage)
	if pg == nil {
		pg = &memPage{pgno: pgno}
		if pgno == 1 {
			pg.hdrOffset = 100
		}
		b.p.SetExtra(pgno, pg)
	}
	pg.bt, pg.data = b, data
	return pg
}

// Reinit is pageReinit: a rollback has put back the page's content.
func (pg *memPage) Reinit(shared bool) {
	if pg.isInit {
		pg.isInit = false
		if shared {
			_ = pg.init()
		}
	}
}

// getPage is btreeGetPage (without PAGER_GET_NOCONTENT): the page with a
// reference, which the caller gives back (release).
func (b *bt) getPage(pgno uint32) (*memPage, error) {
	d, err := b.p.Get(pgno)
	if err != nil {
		return nil, err
	}
	return b.page(pgno, d), nil
}

// release is releasePage.
func (b *bt) release(pgno uint32) { b.p.Unref(pgno) }

// refs is sqlite3PagerPageRefcount.
func (b *bt) refs(pgno uint32) int { return b.p.Refcount(pgno) }

// lookup is btreePageLookup: the page with a reference if it is in the
// page cache, else nil.
func (b *bt) lookup(pgno uint32) *memPage {
	d, ok := b.p.Lookup(pgno)
	if !ok {
		return nil
	}
	return b.page(pgno, d)
}

// getAndInitPage is getAndInitPage. The page may be an index page.
func (b *bt) getAndInitPage(pgno uint32) (*memPage, error) {
	if pgno == 0 || pgno > b.p.PageCount() {
		return nil, corruptf("page %d of %d", pgno, b.p.PageCount())
	}
	pg, err := b.getPage(pgno)
	if err != nil {
		return nil, err
	}
	if !pg.isInit {
		if err := pg.init(); err != nil {
			b.release(pgno)
			return nil, err
		}
	}
	return pg, nil
}

// pathPage is the memPage of a page on the writing cursor's path, which
// the cursor already holds (pCur->apPage).
func (b *bt) pathPage(pgno uint32) (*memPage, error) {
	d, err := b.p.Page(pgno)
	if err != nil {
		return nil, err
	}
	pg := b.page(pgno, d)
	if !pg.isInit {
		if err := pg.init(); err != nil {
			return nil, err
		}
	}
	return pg, nil
}

// unused is the check of btreeGetUnusedPage on a page just taken: no
// other reference.
func (b *bt) unused(pgno uint32) error {
	if b.refs(pgno) > 1 {
		b.release(pgno)
		return corruptf("page %d to allocate is in use", pgno)
	}
	return nil
}

// write is sqlite3PagerWrite on the page. The pager hands back the buffer
// the page already holds.
func (pg *memPage) write() error {
	d, err := pg.bt.p.Writable(pg.pgno)
	if err != nil {
		return err
	}
	if &d[0] != &pg.data[0] {
		return fmt.Errorf("btree: page %d changed buffer", pg.pgno)
	}
	return nil
}

// decodeFlags is decodeFlags.
func (pg *memPage) decodeFlags(flagByte byte) error {
	b := pg.bt
	switch flagByte {
	case ptfLeafData | ptfIntKey | ptfLeaf:
		pg.leaf, pg.childPtrSize = true, 0
		pg.intKeyLeaf, pg.intKey = true, true
		pg.maxLocal, pg.minLocal = b.maxLeaf, b.minLeaf
	case ptfLeafData | ptfIntKey:
		pg.leaf, pg.childPtrSize = false, 4
		pg.intKeyLeaf, pg.intKey = false, true
		pg.maxLocal, pg.minLocal = b.maxLeaf, b.minLeaf
	case ptfZeroData | ptfLeaf:
		pg.leaf, pg.childPtrSize = true, 0
		pg.intKeyLeaf, pg.intKey = false, false
		pg.maxLocal, pg.minLocal = b.maxLocal, b.minLocal
	case ptfZeroData:
		pg.leaf, pg.childPtrSize = false, 4
		pg.intKeyLeaf, pg.intKey = false, false
		pg.maxLocal, pg.minLocal = b.maxLocal, b.minLocal
	default:
		return corruptf("page %d has type %#x", pg.pgno, flagByte)
	}
	return nil
}

// init is btreeInitPage.
func (pg *memPage) init() error {
	hdr := pg.hdrOffset
	if err := pg.decodeFlags(pg.data[hdr]); err != nil {
		return err
	}
	pg.nOverflow = 0
	pg.cellOffset = hdr + 8 + pg.childPtrSize
	pg.nCell = get2(pg.data[hdr+3:])
	if pg.nCell > (pg.bt.pageSize-8)/6 {
		return corruptf("page %d: too many cells", pg.pgno)
	}
	pg.nFree = -1
	pg.isInit = true
	return nil
}

// zeroPage is zeroPage (without secure_delete): it sets up an empty page
// of the given type, leaving the rest of the page as it is.
func (pg *memPage) zeroPage(flags byte) {
	d, hdr := pg.data, pg.hdrOffset
	d[hdr] = flags
	first := hdr + 8
	if flags&ptfLeaf == 0 {
		first = hdr + 12
	}
	clear(d[hdr+1 : hdr+5])
	d[hdr+7] = 0
	put2(d[hdr+5:], pg.bt.usable)
	pg.nFree = pg.bt.usable - first
	_ = pg.decodeFlags(flags)
	pg.cellOffset = first
	pg.nOverflow = 0
	pg.nCell = 0
	pg.isInit = true
}

// findCell returns the offset of cell i (findCell).
func (pg *memPage) findCell(i int) int {
	return (pg.bt.pageSize - 1) & get2(pg.data[pg.cellOffset+2*i:])
}

// at returns c[i], or 0 past the end of c. sqlite3 reads cells through
// pointers and may look a few bytes past a corrupt cell.
func at(c []byte, i int) byte {
	if i < len(c) {
		return c[i]
	}
	return 0
}

// cellSize is xCellSize: cellSizePtrTableLeaf on a table leaf (74267),
// cellSizePtrNoPayload on an interior table page (74246), and
// cellSizePtrIdxLeaf and cellSizePtr on the pages of an index.
func (pg *memPage) cellSize(c []byte) int {
	if pg.intKey && !pg.leaf {
		i := 4
		for {
			v := at(c, i)
			i++
			if v&0x80 == 0 || i >= 4+9 {
				break
			}
		}
		return i
	}
	i := pg.childPtrSize
	nSize := uint32(at(c, i))
	if nSize >= 0x80 {
		nSize &= 0x7f
		for end := i + 8; ; {
			i++
			nSize = nSize<<7 | uint32(at(c, i)&0x7f)
			if !(at(c, i) >= 0x80 && i < end) {
				break
			}
		}
	}
	i++
	if pg.intKey {
		// The rowid: up to 8 bytes with the high bit set, then one more.
		k := 0
		for ; k < 8; k++ {
			v := at(c, i)
			i++
			if v&0x80 == 0 {
				break
			}
		}
		if k == 8 {
			i++
		}
	}
	if nSize <= uint32(pg.maxLocal) {
		nSize += uint32(i)
		if nSize < 4 {
			nSize = 4
		}
	} else {
		minLocal := uint32(pg.minLocal)
		nSize = minLocal + (nSize-minLocal)%uint32(pg.bt.usable-4)
		if nSize > uint32(pg.maxLocal) {
			nSize = minLocal
		}
		nSize += 4 + uint32(i)
	}
	return int(uint16(nSize))
}

// cellInfo is CellInfo. nKey is the rowid, or 0 for an index cell, whose
// key is its payload.
type cellInfo struct {
	nKey     int64
	nPayload uint32
	nLocal   int
	nSize    int
	payload  int // offset of the payload in the cell (pPayload)
}

// parseCell is btreeParseCellPtr for a table leaf cell, and
// btreeParseCellPtrIndex for an index cell. The cells of interior table
// pages have no payload and are not parsed.
func (pg *memPage) parseCell(c []byte) cellInfo {
	i := pg.childPtrSize
	nPayload := uint64(at(c, i))
	if nPayload >= 0x80 {
		nPayload &= 0x7f
		for end := i + 8; ; {
			i++
			nPayload = nPayload<<7 | uint64(at(c, i)&0x7f)
			if !(at(c, i) >= 0x80 && i < end) {
				break
			}
		}
		nPayload &= 0xffffffff
	}
	i++
	info := cellInfo{nPayload: uint32(nPayload)}
	if pg.intKey {
		var key [9]byte
		for k := range key {
			key[k] = at(c, i+k)
		}
		nKey, n := record.Varint(key[:])
		i += n
		info.nKey = int64(nKey)
	}
	info.payload = i
	if nPayload <= uint64(pg.maxLocal) {
		info.nLocal = int(nPayload)
		info.nSize = int(nPayload) + i
		if info.nSize < 4 {
			info.nSize = 4
		}
		return info
	}
	// btreeParseSpill
	minLocal := pg.minLocal
	surplus := minLocal + int((nPayload-uint64(minLocal))%uint64(pg.bt.usable-4))
	if surplus <= pg.maxLocal {
		info.nLocal = surplus
	} else {
		info.nLocal = minLocal
	}
	info.nSize = info.nLocal + i + 4
	return info
}

// computeFreeSpace is btreeComputeFreeSpace.
func (pg *memPage) computeFreeSpace() error {
	d, hdr := pg.data, pg.hdrOffset
	usable := pg.bt.usable
	iCellFirst := hdr + 8 + pg.childPtrSize + 2*pg.nCell
	top := get2NotZero(d[hdr+5:])
	nFree := int(d[hdr+7]) + top
	pc := get2(d[hdr+1:])
	if pc > 0 {
		if pc < top {
			return corruptf("page %d: freeblock before content", pg.pgno)
		}
		for {
			if pc > usable-4 {
				return corruptf("page %d: freeblock out of page", pg.pgno)
			}
			next := get2(d[pc:])
			size := get2(d[pc+2:])
			if size < 4 {
				return corruptf("page %d: freeblock of %d bytes", pg.pgno, size)
			}
			nFree += size
			if next <= pc+size+3 {
				if next != 0 {
					return corruptf("page %d: freeblocks overlap", pg.pgno)
				}
				if pc+size > usable {
					return corruptf("page %d: freeblock out of page", pg.pgno)
				}
				break
			}
			pc = next
		}
	}
	if nFree > usable || nFree < iCellFirst {
		return corruptf("page %d: bad free space", pg.pgno)
	}
	pg.nFree = nFree - iCellFirst
	return nil
}

// defragment is defragmentPage.
func (pg *memPage) defragment(nMaxFrag int) error {
	d, hdr := pg.data, pg.hdrOffset
	cellOffset := pg.cellOffset
	nCell := pg.nCell
	iCellFirst := cellOffset + 2*nCell
	usable := pg.bt.usable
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
			src := append([]byte(nil), d...)
			for i := 0; i < nCell; i++ {
				a := cellOffset + 2*i
				pc := get2(d[a:])
				if pc > iCellLast {
					return corruptf("page %d", pg.pgno)
				}
				size := pg.cellSize(src[pc:])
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
func (pg *memPage) findSlot(nByte int) (int, error) {
	d, hdr := pg.data, pg.hdrOffset
	iAddr := hdr + 1
	pc := get2(d[iAddr:])
	maxPC := pg.bt.usable - nByte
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
func (pg *memPage) allocateSpace(nByte int) (int, error) {
	d, hdr := pg.data, pg.hdrOffset
	gap := pg.cellOffset + 2*pg.nCell
	top := get2(d[hdr+5:])
	if gap > top {
		if top == 0 && pg.bt.usable == 65536 {
			top = 65536
		} else {
			return 0, corruptf("page %d", pg.pgno)
		}
	} else if top > pg.bt.usable {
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
func (pg *memPage) freeSpace(iStart, iSize int) error {
	d, hdr := pg.data, pg.hdrOffset
	usable := pg.bt.usable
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
		if iFreeBlk > usable-4 {
			return corruptf("page %d", pg.pgno)
		}
		if iFreeBlk != 0 && iEnd+3 >= iFreeBlk {
			nFrag = iFreeBlk - iEnd
			if iEnd > iFreeBlk {
				return corruptf("page %d", pg.pgno)
			}
			iEnd = iFreeBlk + get2(d[iFreeBlk+2:])
			if iEnd > usable {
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
func (pg *memPage) dropCell(idx, sz int) error {
	d, hdr := pg.data, pg.hdrOffset
	ptr := pg.cellOffset + 2*idx
	pc := get2(d[ptr:])
	if pc+sz > pg.bt.usable {
		return corruptf("page %d", pg.pgno)
	}
	if err := pg.freeSpace(pc, sz); err != nil {
		return err
	}
	pg.nCell--
	if pg.nCell == 0 {
		clear(d[hdr+1 : hdr+5])
		d[hdr+7] = 0
		put2(d[hdr+5:], pg.bt.usable)
		pg.nFree = pg.bt.usable - pg.hdrOffset - pg.childPtrSize - 8
	} else {
		copy(d[ptr:], d[ptr+2:pg.cellOffset+2*(pg.nCell+1)])
		put2(d[hdr+3:], pg.nCell)
		pg.nFree += 2
	}
	return nil
}

// insertCell is insertCell (80090) when iChild is not 0 (an interior
// page), insertCellFast (80187) otherwise. A cell that does not fit is
// kept, copied, in apOvfl for balance. sqlite3 copies it only when given
// a pTemp; the copy here makes no difference to the bytes written.
func (pg *memPage) insertCell(i int, cell []byte, iChild uint32) error {
	sz := len(cell)
	if pg.nOverflow > 0 || sz+2 > pg.nFree {
		c := append([]byte(nil), cell...)
		if iChild != 0 {
			put4(c, iChild)
		}
		j := pg.nOverflow
		pg.nOverflow++
		pg.apOvfl[j] = c
		pg.aiOvfl[j] = i
		return nil
	}
	if err := pg.write(); err != nil {
		return err
	}
	d := pg.data
	idx, err := pg.allocateSpace(sz)
	if err != nil {
		return err
	}
	pg.nFree -= 2 + sz
	if iChild != 0 {
		copy(d[idx+4:idx+sz], cell[4:])
		put4(d[idx:], iChild)
	} else {
		copy(d[idx:idx+sz], cell)
	}
	ins := pg.cellOffset + 2*i
	end := pg.cellOffset + 2*pg.nCell
	copy(d[ins+2:end+2], d[ins:end])
	put2(d[ins:], idx)
	pg.nCell++
	d[pg.hdrOffset+4]++
	if d[pg.hdrOffset+4] == 0 {
		d[pg.hdrOffset+3]++
	}
	return nil
}

// allocate is allocateBtreePage (79273) with BTALLOC_ANY: it takes a page
// off the freelist (a leaf near nearby, or the first trunk when it has no
// leaves) or appends one, and returns it writable. Its memPage is not
// initialized (btreeGetUnusedPage sets isInit to 0).
func (b *bt) allocate(nearby uint32) (*memPage, error) {
	p1, err := b.p.Writable(1)
	if err != nil {
		return nil, err
	}
	mxPage := b.p.PageCount()
	n := get4(p1[36:])
	if n >= mxPage {
		return nil, corruptf("freelist count %d with %d pages", n, mxPage)
	}
	if n == 0 {
		pgno, d, err := b.p.Allocate()
		if err != nil {
			return nil, err
		}
		if err := b.unused(pgno); err != nil {
			return nil, err
		}
		put4(p1[28:], b.p.PageCount())
		pg := b.page(pgno, d)
		pg.isInit = false
		return pg, nil
	}
	put4(p1[36:], n-1)
	iTrunk := get4(p1[32:])
	if iTrunk > mxPage || iTrunk == 0 {
		return nil, corruptf("freelist trunk %d", iTrunk)
	}
	// The trunk is fetched as an unused page too, and held while a leaf is
	// taken from it. The page returned holds a reference for the caller.
	trunk, err := b.getPage(iTrunk)
	if err != nil {
		return nil, err
	}
	if err := b.unused(iTrunk); err != nil {
		return nil, err
	}
	trunk.isInit = false
	k := get4(trunk.data[4:])
	switch {
	case k == 0:
		// The trunk has no leaves: use the trunk page itself.
		if err := trunk.write(); err != nil {
			b.release(iTrunk)
			return nil, err
		}
		copy(p1[32:36], trunk.data[0:4])
		return trunk, nil
	case k > uint32(b.usable/4-2):
		b.release(iTrunk)
		return nil, corruptf("freelist trunk %d has %d leaves", iTrunk, k)
	}
	defer b.release(iTrunk)
	a := trunk.data
	closest := uint32(0)
	if nearby > 0 {
		dist := absInt32(int32(get4(a[8:]) - nearby))
		for i := uint32(1); i < k; i++ {
			if d2 := absInt32(int32(get4(a[8+i*4:]) - nearby)); d2 < dist {
				closest, dist = i, d2
			}
		}
	}
	iPage := get4(a[8+closest*4:])
	if iPage > mxPage || iPage < 2 {
		return nil, corruptf("freelist leaf %d on trunk %d", iPage, iTrunk)
	}
	if err := trunk.write(); err != nil {
		return nil, err
	}
	if closest < k-1 {
		copy(a[8+closest*4:8+closest*4+4], a[4+k*4:4+k*4+4])
	}
	put4(a[4:], k-1)
	var d []byte
	if b.p.HasContent(iPage) {
		if _, err := b.p.Get(iPage); err != nil {
			return nil, err
		}
		if err := b.unused(iPage); err != nil {
			return nil, err
		}
		d, err = b.p.Writable(iPage)
	} else {
		d, err = b.p.WritableNoContent(iPage)
		if err == nil {
			err = b.unused(iPage)
		}
	}
	if err != nil {
		return nil, err
	}
	pg := b.page(iPage, d)
	pg.isInit = false
	return pg, nil
}

// absInt32 is sqlite3AbsInt32.
func absInt32(x int32) int32 {
	if x >= 0 {
		return x
	}
	if x == -0x80000000 {
		return 0x7fffffff
	}
	return -x
}

// freePage is freePage2 (79595) without secure_delete or autovacuum: the
// page becomes a leaf of the first freelist trunk when it has room,
// otherwise the new first trunk. pg is the page, held by the caller, or
// nil when the caller has not fetched it (the last overflow page of a
// cell): then it is looked up in the page cache, and fetched only to
// become the new trunk.
func (b *bt) freePage(pg *memPage, iPage uint32) error {
	if iPage < 2 || iPage > b.p.PageCount() {
		return corruptf("freeing page %d", iPage)
	}
	if pg != nil {
		b.p.Ref(iPage)
	} else {
		pg = b.lookup(iPage)
	}
	var trunk *memPage
	// freepage_out: the page, then the trunk.
	defer func() {
		if pg != nil {
			pg.isInit = false
			b.release(pg.pgno)
		}
		if trunk != nil {
			b.release(trunk.pgno)
		}
	}()
	p1, err := b.p.Writable(1)
	if err != nil {
		return err
	}
	nFree := get4(p1[36:])
	put4(p1[36:], nFree+1)
	iTrunk := uint32(0)
	if nFree != 0 {
		iTrunk = get4(p1[32:])
		if iTrunk > b.p.PageCount() || iTrunk == 0 {
			return corruptf("freelist trunk %d", iTrunk)
		}
		if trunk, err = b.getPage(iTrunk); err != nil {
			return err
		}
		nLeaf := get4(trunk.data[4:])
		if nLeaf > uint32(b.usable/4-2) {
			return corruptf("freelist trunk %d has %d leaves", iTrunk, nLeaf)
		}
		if nLeaf < uint32(b.usable/4-8) {
			if err := trunk.write(); err != nil {
				return err
			}
			put4(trunk.data[4:], nLeaf+1)
			put4(trunk.data[8+nLeaf*4:], iPage)
			if pg != nil {
				b.p.DontWrite(iPage)
			}
			b.p.SetHasContent(iPage)
			return nil
		}
	}
	if pg == nil {
		if pg, err = b.getPage(iPage); err != nil {
			return err
		}
	}
	if err := pg.write(); err != nil {
		return err
	}
	put4(pg.data[0:], iTrunk)
	put4(pg.data[4:], 0)
	put4(p1[32:], iPage)
	return nil
}

// fillInCell is fillInCell (79833): it builds the cell for (rowid,
// payload), or for the index key payload, writing what does not fit in the
// cell to overflow pages. The child pointer of a cell of an interior page
// is left for the caller.
func (b *bt) fillInCell(pg *memPage, rowid int64, payload []byte) ([]byte, error) {
	nPayload := len(payload)
	cell := record.AppendVarint(make([]byte, pg.childPtrSize), uint64(nPayload))
	if pg.intKey {
		cell = record.AppendVarint(cell, uint64(rowid))
	}
	nHeader := len(cell)
	if nPayload <= pg.maxLocal {
		cell = append(cell, payload...)
		for len(cell) < 4 {
			cell = append(cell, 0)
		}
		return cell, nil
	}
	mn := pg.minLocal
	n := mn + (nPayload-mn)%(b.usable-4)
	if n > pg.maxLocal {
		n = mn
	}
	cell = append(cell, make([]byte, n+4)...)
	spaceLeft := n
	prior := cell[nHeader+n:]
	dst := cell[nHeader:]
	src := payload
	pgnoOvfl := uint32(0)
	// pToRelease: the last overflow page, held while the next is allocated.
	toRelease := uint32(0)
	defer func() {
		if toRelease != 0 {
			b.release(toRelease)
		}
	}()
	for {
		n := min(nPayload, spaceLeft)
		copy(dst[:n], src[:n])
		nPayload -= n
		if nPayload <= 0 {
			break
		}
		dst, src = dst[n:], src[n:]
		spaceLeft -= n
		if spaceLeft == 0 {
			ovfl, err := b.allocate(pgnoOvfl)
			if err != nil {
				return nil, err
			}
			if toRelease != 0 {
				b.release(toRelease)
			}
			toRelease = ovfl.pgno
			pgnoOvfl = ovfl.pgno
			put4(prior, pgnoOvfl)
			prior = ovfl.data
			put4(prior, 0)
			dst = ovfl.data[4:]
			spaceLeft = b.usable - 4
		}
	}
	return cell, nil
}

// CreateTree makes a new, empty B-tree, of an index or of a table, and
// returns its root page (sqlite3BtreeCreateTable without autovacuum, 82813).
func CreateTree(p *pager.Pager, index bool) (uint32, error) {
	b := newBt(p)
	pg, err := b.allocate(1)
	if err != nil {
		return 0, err
	}
	flags := byte(ptfIntKey | ptfLeafData | ptfLeaf)
	if index {
		flags = ptfZeroData | ptfLeaf
	}
	pg.zeroPage(flags)
	b.release(pg.pgno)
	return pg.pgno, nil
}

// InsertFlags are what OP_Insert passes to sqlite3BtreeInsert besides the
// row: BTREE_APPEND (Append), BTREE_SAVEPOSITION (SavePosition), and the
// seekResult of OPFLAG_USESEEKRESULT: nonzero when the cursor was left
// where the row goes by a seek that did not find it (SeekRowid).
type InsertFlags struct {
	Append, SavePosition bool
	SeekResult           int
}

// Insert writes the row (rowid, payload) into the table, replacing a row
// with the same rowid: the table branch of sqlite3BtreeInsert (9441). The
// cursor is left on the row; after a balance, it is left nowhere, or with
// SavePosition saved to seek the row again.
func (c *Cursor) Insert(rowid int64, payload []byte, fl InsertFlags) error {
	// saveAllCursors(pBt, pCur->pgnoRoot, pCur) (sqlite3BtreeInsert).
	if err := SaveAll(c.peers, c.root, c); err != nil {
		return err
	}
	if c.requireSeek {
		// eState >= CURSOR_REQUIRESEEK: moveToRoot.
		if err := c.toRoot(); err != nil {
			return err
		}
		c.eof = true
	}
	loc := fl.SeekResult
	b := newBtFor(c)
	if c.validNKey && c.onRow(rowid) {
		// BTCF_ValidNKey with the same key: the cursor is on the row to
		// overwrite. A payload of the same size is written in place.
		leaf := &c.stack[len(c.stack)-1]
		pg, err := b.pathPage(leaf.pgno)
		if err != nil {
			return err
		}
		if leaf.idx >= pg.nCell {
			return corruptf("page %d", pg.pgno)
		}
		off := pg.findCell(leaf.idx)
		info := pg.parseCell(pg.data[off:])
		if info.nPayload == uint32(len(payload)) {
			return b.overwriteCell(pg, off, info, payload)
		}
		loc = 0
	} else if loc == 0 {
		found, err := c.tableMoveto(rowid)
		if err != nil {
			return err
		}
		if !found {
			loc = -1
		}
	}
	return c.put(b, rowid, payload, loc, fl.SavePosition)
}

// put is the rest of sqlite3BtreeInsert, once the cursor is where the row
// goes: it replaces the cell under the cursor when loc is 0, and otherwise
// adds one. A table cursor is on the cell after the new one. An index
// cursor is on the cell it was last compared with, which is before the new
// one when loc is negative.
func (c *Cursor) put(b *bt, rowid int64, payload []byte, loc int, savePosition bool) error {
	// The cursor's path, which it holds while the row goes in and through
	// balance.
	pages, idxs, err := b.path(c)
	if err != nil {
		return err
	}
	leaf := &c.stack[len(c.stack)-1]
	pg := pages[len(pages)-1]
	idx := leaf.idx
	if pg.nFree < 0 {
		if err := pg.computeFreeSpace(); err != nil {
			return err
		}
	}
	// The new cell, with its overflow pages, before the old cell's
	// overflow pages are freed.
	cell, err := b.fillInCell(pg, rowid, payload)
	if err != nil {
		return err
	}
	if loc == 0 {
		if idx >= pg.nCell {
			return corruptf("page %d", pg.pgno)
		}
		if err := pg.write(); err != nil {
			return err
		}
		oldCell := pg.findCell(idx)
		if !pg.leaf {
			copy(cell[:4], pg.data[oldCell:])
		}
		info, err := b.clearCell(pg, oldCell)
		if err != nil {
			return err
		}
		c.validOvfl = false // invalidateOverflowCache
		if info.nSize == len(cell) && uint32(info.nLocal) == info.nPayload {
			// The same cell size: the new cell over the old one.
			if oldCell < pg.hdrOffset+10 || oldCell+len(cell) > b.pageSize {
				return corruptf("page %d", pg.pgno)
			}
			copy(pg.data[oldCell:], cell)
			return nil
		}
		if err := pg.dropCell(idx, info.nSize); err != nil {
			return err
		}
	} else {
		c.validNKey, c.validOvfl = false, false
		if c.index && loc < 0 && pg.nCell > 0 {
			idx++
		}
	}
	if err := pg.insertCell(idx, cell, 0); err != nil {
		return err
	}
	if pg.nOverflow == 0 {
		// The cursor stays on the new row.
		f := pg.frame()
		f.idx = idx
		*leaf = f
		c.eof = false
		return nil
	}
	c.validNKey, c.validOvfl = false, false
	held, err := b.balance(pages, idxs)
	// The page keeps its memPage even if the balance failed, and a page
	// that was not written is not initialized again by the rollback.
	held[len(held)-1].nOverflow = 0
	c.adopt(held)
	if err != nil {
		return err
	}
	// CURSOR_INVALID; with BTREE_SAVEPOSITION, CURSOR_REQUIRESEEK.
	c.eof = true
	if savePosition {
		c.releaseAll()
		c.requireSeek = true
		c.savedKey = rowid
	}
	return nil
}

// path returns the memPages of the cursor's path, from the root, and the
// index taken on each (pCur->apPage and aiIdx). The cursor holds them.
func (b *bt) path(c *Cursor) ([]*memPage, []int, error) {
	pages := make([]*memPage, len(c.stack))
	idxs := make([]int, len(c.stack))
	for i := range c.stack {
		pg, err := b.pathPage(c.stack[i].pgno)
		if err != nil {
			return nil, nil, err
		}
		pages[i], idxs[i] = pg, c.stack[i].idx
	}
	return pages, idxs, nil
}

// adopt makes the pages the cursor's path after balance, which leaves the
// cursor holding them (CURSOR_INVALID): the root and the pages down to
// where balance stopped.
func (c *Cursor) adopt(pages []*memPage) {
	old := c.stack
	c.stack = make([]frame, 0, len(pages))
	for i, pg := range pages {
		f := pg.frame()
		if i < len(old) && old[i].pgno == pg.pgno {
			f.idx = old[i].idx
		}
		c.stack = append(c.stack, f)
	}
}

// onRow reports whether the cursor is on the row with this rowid
// (CURSOR_VALID with BTCF_ValidNKey). The VDBE reads the rowid of the row
// it rewrites (OP_Rowid) before OP_Insert, which sets BTCF_ValidNKey.
func (c *Cursor) onRow(rowid int64) bool {
	if c.eof || c.requireSeek || c.skipNext != 0 || len(c.stack) == 0 {
		return false
	}
	leaf := &c.stack[len(c.stack)-1]
	if !leaf.leaf || leaf.idx >= leaf.nCells {
		return false
	}
	k, err := leaf.key(leaf.idx)
	return err == nil && k == rowid
}

// overwriteCell is btreeOverwriteCell (9391): the payload of the cell at
// off is replaced by one of the same size, the local part and then each
// overflow page, writing only the pages whose content changes.
func (b *bt) overwriteCell(pg *memPage, off int, info cellInfo, payload []byte) error {
	p := off + info.payload
	if p+info.nLocal > b.pageSize || p < pg.cellOffset {
		return corruptf("page %d", pg.pgno)
	}
	if err := overwriteContent(pg, pg.data[p:p+info.nLocal], payload[:info.nLocal]); err != nil {
		return err
	}
	if info.nLocal == len(payload) {
		return nil
	}
	// btreeOverwriteOverflowCell.
	iOffset := info.nLocal
	ovflPgno := get4(pg.data[p+iOffset:])
	ovflPageSize := b.usable - 4
	for iOffset < len(payload) {
		// Unlike clearCell, sqlite3 does not check the number here: a page
		// past the end of the database is written, and the file grows.
		ovfl, err := b.getPage(ovflPgno)
		if err != nil {
			return err
		}
		// The page must have no other reference, and not have been read
		// as a B-tree page since it came into the page cache.
		if b.refs(ovflPgno) != 1 || ovfl.isInit {
			b.release(ovflPgno)
			return corruptf("overflow page %d is in use", ovflPgno)
		}
		n := ovflPageSize
		if iOffset+n < len(payload) {
			ovflPgno = get4(ovfl.data)
		} else {
			n = len(payload) - iOffset
		}
		err = overwriteContent(ovfl, ovfl.data[4:4+n], payload[iOffset:iOffset+n])
		b.release(ovfl.pgno)
		if err != nil {
			return err
		}
		iOffset += n
	}
	return nil
}

// overwriteContent is btreeOverwriteContent (9296): dest becomes src, and
// the page is made writable only if they differ.
func overwriteContent(pg *memPage, dest, src []byte) error {
	if bytes.Equal(dest, src) {
		return nil
	}
	if err := pg.write(); err != nil {
		return err
	}
	copy(dest, src)
	return nil
}
