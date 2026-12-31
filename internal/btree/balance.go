package btree

import (
	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// nb is NB, the number of siblings balance_nonroot works on.
const nb = 3

// cellRef is a pointer to a cell, as sqlite3's u8*: the buffer the cell
// is in and its offset there. A cell on a page points into the page's
// buffer, so that what balance_nonroot does to a page is seen through
// every cell on it, exactly as in sqlite3, and the tests sqlite3 makes on
// pointers (is this cell on this page?) can be made on buffers.
type cellRef struct {
	buf []byte
	off int
}

func (c cellRef) bytes() []byte { return c.buf[c.off:] }

func sameBuf(a, b []byte) bool { return len(a) > 0 && len(b) > 0 && &a[0] == &b[0] }

// cellArray is CellArray: the cells being balanced and their sizes.
type cellArray struct {
	nCell  int
	pRef   *memPage
	apCell []cellRef
	szCell []int
}

// size is cachedCellSize: the size of cell i, computed when it is first
// needed. On a corrupt page, where editPage may write over a cell it keeps,
// the size depends on when that is.
func (b *cellArray) size(i int) int {
	if b.szCell[i] == 0 {
		b.szCell[i] = b.pRef.cellSize(b.apCell[i].bytes())
	}
	return b.szCell[i]
}

// pageSizeOK is the check sqlite3 makes with apEnd/ixNx: a cell on a page
// must not run past the end of the page.
func (b *cellArray) pageSizeOK(i, sz int) bool {
	c := b.apCell[i]
	return c.off+sz <= len(c.buf)
}

// balance is balance (81889): starting from the cursor's leaf, it splits
// or merges pages until no page on the path to the root has overflow cells
// and none is less than a third full. pages are the cursor's pages from
// the root, idxs the child index taken on each; the cursor holds them. It
// returns the pages the cursor holds when it ends, the root first: it gives
// back each page it has balanced (releasePage, pCur->iPage--).
func (b *bt) balance(pages []*memPage, idxs []int) ([]*memPage, error) {
	iPage := len(pages) - 1
	for {
		pPage := pages[iPage]
		if pPage.nFree < 0 {
			if err := pPage.computeFreeSpace(); err != nil {
				return pages[:iPage+1], err
			}
		}
		if pPage.nOverflow == 0 && pPage.nFree*3 <= b.usable*2 {
			return pages[:iPage+1], nil
		}
		if iPage == 0 {
			if pPage.nOverflow == 0 {
				return pages[:1], nil
			}
			child, err := b.balanceDeeper(pPage)
			if err != nil {
				return pages[:1], err
			}
			// The new child, with the reference allocate took, is the
			// cursor's apPage[1].
			pages = []*memPage{pPage, child}
			idxs = []int{0, 0}
			iPage = 1
			continue
		}
		// A page other than the root with another reference is one of its
		// own ancestors, or in another cursor's path.
		if b.refs(pPage.pgno) > 1 {
			return pages[:iPage+1], corruptf("page %d to balance is in use", pPage.pgno)
		}
		pParent := pages[iPage-1]
		iIdx := idxs[iPage-1]
		if err := pParent.write(); err != nil {
			return pages[:iPage+1], err
		}
		if pParent.nFree < 0 {
			if err := pParent.computeFreeSpace(); err != nil {
				return pages[:iPage+1], err
			}
		}
		var err error
		if pPage.intKeyLeaf && pPage.nOverflow == 1 && pPage.aiOvfl[0] == pPage.nCell &&
			pParent.pgno != 1 && pParent.nCell == iIdx {
			err = b.balanceQuick(pParent, pPage)
		} else {
			err = b.balanceNonroot(pParent, iIdx, iPage == 1)
		}
		if err != nil {
			return pages[:iPage+1], err
		}
		pPage.nOverflow = 0
		b.release(pPage.pgno) // releasePage(pPage); pCur->iPage--
		iPage--
	}
}

// balanceQuick is balance_quick (80766): a new right-most leaf for the
// one cell that overflowed off the end of the right-most leaf.
func (b *bt) balanceQuick(pParent, pPage *memPage) error {
	if pPage.nCell == 0 {
		return corruptf("page %d: no cells", pPage.pgno)
	}
	pNew, err := b.allocate(0)
	if err != nil {
		return err
	}
	defer b.release(pNew.pgno)
	pCell := pPage.apOvfl[0]
	szCell := pPage.cellSize(pCell)
	pNew.zeroPage(ptfIntKey | ptfLeafData | ptfLeaf)
	arr := &cellArray{nCell: 1, pRef: pPage, apCell: []cellRef{{pCell, 0}}, szCell: []int{szCell}}
	if err := rebuildPage(arr, 0, 1, pNew); err != nil {
		return err
	}
	pNew.nFree = b.usable - pNew.cellOffset - 2 - szCell

	// The divider: 4 bytes for the child pointer, then the rowid of the
	// last cell left on pPage, copied as it is.
	space := make([]byte, 4, 13)
	c := pPage.data[pPage.findCell(pPage.nCell-1):]
	i := 0
	for {
		v := at(c, i)
		i++
		if v&0x80 == 0 || i >= 9 {
			break
		}
	}
	stop := i + 9
	for {
		v := at(c, i)
		space = append(space, v)
		i++
		if v&0x80 == 0 || i >= stop {
			break
		}
	}
	if err := pParent.insertCell(pParent.nCell, space, pPage.pgno); err != nil {
		return err
	}
	put4(pParent.data[pParent.hdrOffset+8:], pNew.pgno)
	return nil
}

// copyNodeContent is copyNodeContent (80922).
func (b *bt) copyNodeContent(pFrom, pTo *memPage) error {
	aFrom, aTo := pFrom.data, pTo.data
	iFromHdr := pFrom.hdrOffset
	iToHdr := 0
	if pTo.pgno == 1 {
		// Not reached yet: only sqlite_schema has page 1 as its root, and
		// this package only adds rows to it (CREATE TABLE), at the right
		// end of the tree, which splits pages but never puts the root's
		// children back on one page (balance_shallower). DROP TABLE will
		// reach it; add a test against sqlite3 then.
		iToHdr = 100
	}
	iData := get2(aFrom[iFromHdr+5:])
	copy(aTo[iData:b.usable], aFrom[iData:b.usable])
	// sqlite3 copies cellOffset+2*nCell bytes from the header, which on
	// page 1 includes 100 bytes past the cell pointers.
	copy(aTo[iToHdr:], aFrom[iFromHdr:iFromHdr+pFrom.cellOffset+2*pFrom.nCell])
	pTo.isInit = false
	if err := pTo.init(); err != nil {
		return err
	}
	return pTo.computeFreeSpace()
}

// balanceDeeper is balance_deeper (81808): the root's content moves to a
// new child, and the root becomes an interior page with that one child.
func (b *bt) balanceDeeper(pRoot *memPage) (*memPage, error) {
	if err := pRoot.write(); err != nil {
		return nil, err
	}
	pChild, err := b.allocate(pRoot.pgno)
	if err != nil {
		return nil, err
	}
	if err := b.copyNodeContent(pRoot, pChild); err != nil {
		return nil, err
	}
	pChild.aiOvfl = pRoot.aiOvfl
	pChild.apOvfl = pRoot.apOvfl
	pChild.nOverflow = pRoot.nOverflow
	pRoot.zeroPage(pChild.data[0] &^ ptfLeaf)
	put4(pRoot.data[pRoot.hdrOffset+8:], pChild.pgno)
	return pChild, nil
}

// rebuildPage is rebuildPage (80403): page pPg gets cells iFirst to
// iFirst+nCell-1, packed from the end of the page.
func rebuildPage(arr *cellArray, iFirst, nCell int, pPg *memPage) error {
	hdr := pPg.hdrOffset
	aData := pPg.data
	usable := pPg.bt.usable
	i := iFirst
	iEnd := i + nCell
	pCellptr := pPg.cellOffset
	j := get2(aData[hdr+5:])
	if j > usable {
		// Only for a corrupt content offset, which computeFreeSpace has
		// already reported for the pages rebuilt here (tried on a file
		// with reserved bytes: both engines stop there).
		j = 0
	}
	pTmp := make([]byte, len(aData))
	copy(pTmp[j:usable], aData[j:usable])
	pData := usable
	for {
		c := arr.apCell[i]
		sz := arr.szCell[i]
		src := c.bytes()
		if sameBuf(c.buf, aData) && c.off >= j && c.off < usable {
			if c.off+sz > usable {
				return corruptf("page %d", pPg.pgno)
			}
			src = pTmp[c.off:]
		} else if !arr.pageSizeOK(i, sz) {
			return corruptf("page %d", pPg.pgno)
		}
		pData -= sz
		if pData < pCellptr+2 {
			return corruptf("page %d", pPg.pgno)
		}
		put2(aData[pCellptr:], pData)
		pCellptr += 2
		copy(aData[pData:pData+sz], src[:sz])
		i++
		if i >= iEnd {
			break
		}
	}
	pPg.nCell = nCell
	pPg.nOverflow = 0
	put2(aData[hdr+1:], 0)
	put2(aData[hdr+3:], pPg.nCell)
	put2(aData[hdr+5:], pData)
	aData[hdr+7] = 0
	return nil
}

// pageInsertArray is pageInsertArray (80496): it adds cells iFirst to
// iFirst+nCell-1 to pPg, taking free slots first and then space below
// *pData, writing their pointers from pCellptr. It reports false when the
// cells do not fit.
func pageInsertArray(pPg *memPage, pBegin int, pData *int, pCellptr, iFirst, nCell int, arr *cellArray) bool {
	i := iFirst
	aData := pPg.data
	data := *pData
	iEnd := iFirst + nCell
	if iEnd <= iFirst {
		return true
	}
	for {
		sz := arr.szCell[i]
		pSlot := 0
		// sqlite3 tests aData[1] and aData[2], not the header's freeblock
		// pointer; this is never page 1.
		if !(aData[1] == 0 && aData[2] == 0) {
			pSlot, _ = pPg.findSlot(sz)
		}
		if pSlot == 0 {
			if data-pBegin < sz {
				return false
			}
			data -= sz
			pSlot = data
		}
		if !arr.pageSizeOK(i, sz) {
			// A cell that runs past the end of its page: assert(CORRUPT_DB)
			// in sqlite3, never for a sound file.
			return false
		}
		copy(aData[pSlot:pSlot+sz], arr.apCell[i].bytes()[:sz])
		put2(aData[pCellptr:], pSlot)
		pCellptr += 2
		i++
		if i >= iEnd {
			break
		}
	}
	*pData = data
	return true
}

// pageFreeArray is pageFreeArray (80562): it frees the space of the cells
// iFirst to iFirst+nCell-1 that are on pPg, and returns how many were.
func pageFreeArray(pPg *memPage, iFirst, nCell int, arr *cellArray) int {
	aData := pPg.data
	pEnd := pPg.bt.usable
	pStart := pPg.hdrOffset + 8 + pPg.childPtrSize
	nRet := 0
	iEnd := iFirst + nCell
	nFree := 0
	var aOfst, aAfter [10]int
	for i := iFirst; i < iEnd; i++ {
		c := arr.apCell[i]
		if !sameBuf(c.buf, aData) || c.off < pStart || c.off >= pEnd {
			continue
		}
		sz := arr.szCell[i]
		iOfst := c.off & 0xffff
		iAfter := iOfst + sz
		j := 0
		for ; j < nFree; j++ {
			if aOfst[j] == iAfter {
				aOfst[j] = iOfst
				break
			} else if aAfter[j] == iOfst {
				aAfter[j] = iAfter
				break
			}
		}
		if j >= nFree {
			if nFree >= len(aOfst) {
				for j := 0; j < nFree; j++ {
					_ = pPg.freeSpace(aOfst[j], aAfter[j]-aOfst[j])
				}
				nFree = 0
			}
			aOfst[nFree] = iOfst
			aAfter[nFree] = iAfter
			if iAfter > pEnd {
				// A cell past the end of the page, only in a corrupt file.
				return 0
			}
			nFree++
		}
		nRet++
	}
	for j := 0; j < nFree; j++ {
		_ = pPg.freeSpace(aOfst[j], aAfter[j]-aOfst[j])
	}
	return nRet
}

// editPage is editPage (80632): page pPg, which holds cells iOld to
// iOld+nCell+nOverflow-1, is changed to hold cells iNew to iNew+nNew-1,
// moving as little as it can; when the cells do not fit it is rebuilt.
func editPage(pPg *memPage, iOld, iNew, nNew int, arr *cellArray) error {
	aData := pPg.data
	hdr := pPg.hdrOffset
	cellIdx := pPg.cellOffset
	pBegin := cellIdx + nNew*2
	nCell := pPg.nCell
	iOldEnd := iOld + pPg.nCell + pPg.nOverflow
	iNewEnd := iNew + nNew
	ok := func() bool {
		if iOld < iNew {
			nShift := pageFreeArray(pPg, iOld, iNew-iOld, arr)
			if nShift > nCell {
				// NEVER(nShift>nCell) in sqlite3.
				return false
			}
			memmove(aData, cellIdx, cellIdx+nShift*2, nCell*2)
			nCell -= nShift
		}
		if iNewEnd < iOldEnd {
			nTail := pageFreeArray(pPg, iNewEnd, iOldEnd-iNewEnd, arr)
			nCell -= nTail
		}
		pData := get2(aData[hdr+5:])
		if pData < pBegin || pData > len(aData) {
			return false
		}
		if iNew < iOld {
			nAdd := min(nNew, iOld-iNew)
			memmove(aData, cellIdx+nAdd*2, cellIdx, nCell*2)
			if !pageInsertArray(pPg, pBegin, &pData, cellIdx, iNew, nAdd, arr) {
				return false
			}
			nCell += nAdd
		}
		for i := 0; i < pPg.nOverflow; i++ {
			iCell := (iOld + pPg.aiOvfl[i]) - iNew
			if iCell >= 0 && iCell < nNew {
				pCellptr := cellIdx + iCell*2
				if nCell > iCell {
					memmove(aData, pCellptr+2, pCellptr, (nCell-iCell)*2)
				}
				nCell++
				arr.size(iCell + iNew)
				if !pageInsertArray(pPg, pBegin, &pData, pCellptr, iCell+iNew, 1, arr) {
					return false
				}
			}
		}
		if !pageInsertArray(pPg, pBegin, &pData, cellIdx+nCell*2, iNew+nCell, nNew-nCell, arr) {
			return false
		}
		pPg.nCell = nNew
		pPg.nOverflow = 0
		put2(aData[hdr+3:], pPg.nCell)
		put2(aData[hdr+5:], pData)
		return true
	}()
	if ok {
		return nil
	}
	// editpage_fail
	if nNew < 1 {
		return corruptf("page %d", pPg.pgno)
	}
	for i := iNew; i < iNew+nNew; i++ {
		arr.size(i) // populateCellCache
	}
	return rebuildPage(arr, iNew, nNew, pPg)
}

// memmove copies n bytes of d from src to dst, as memmove does. It stops
// at the end of the page, past which sqlite3 would read its own memory.
func memmove(d []byte, dst, src, n int) {
	if n <= 0 {
		return
	}
	end := min(src+n, len(d))
	if src >= end || dst >= len(d) {
		// Only for offsets past the page, which a sound page does not have.
		return
	}
	copy(d[dst:], d[src:end])
}

// balanceNonroot is balance_nonroot (81004): the page at
// iParentIdx of pParent and up to two siblings are redistributed over as
// many pages as they need (at most NB+2), with new dividers in the parent.
func (b *bt) balanceNonroot(pParent *memPage, iParentIdx int, isRoot bool) error {
	bBulk := 0
	if b.writer != nil && b.writer.Bulk {
		bBulk = 1
	}
	var (
		apOld  [nb]*memPage
		apNew  [nb + 2]*memPage
		apDiv  [nb - 1]cellRef
		cntNew [nb + 3]int
		cntOld [nb + 3]int
		szNew  [nb + 3]int
		abDone [nb + 2]bool
		nNew   int
	)
	// balance_cleanup: the old pages not reused and the new pages are
	// released, by the numbers they have then.
	defer func() {
		for _, pg := range apOld {
			if pg != nil {
				b.release(pg.pgno)
			}
		}
		for _, pg := range apNew[:nNew] {
			b.release(pg.pgno)
		}
	}()

	// Find the siblings: the page and the ones on either side of it.
	i := pParent.nOverflow + pParent.nCell
	nxDiv := 0
	if i >= 2 {
		if iParentIdx == 0 {
			nxDiv = 0
		} else if iParentIdx == i {
			nxDiv = i - 2 + bBulk
		} else {
			nxDiv = iParentIdx - 1
		}
		i = 2 - bBulk
	}
	nOld := i + 1
	var pRight int // offset in pParent of the right sibling's pointer
	if i+nxDiv-pParent.nOverflow == pParent.nCell {
		pRight = pParent.hdrOffset + 8
	} else {
		pRight = pParent.findCell(i + nxDiv - pParent.nOverflow)
	}
	pgno := get4(pParent.data[pRight:])
	for {
		pg, err := b.getAndInitPage(pgno)
		if err != nil {
			return err
		}
		apOld[i] = pg
		if pg.nFree < 0 {
			if err := pg.computeFreeSpace(); err != nil {
				return err
			}
		}
		if i == 0 {
			break
		}
		i--
		if pParent.nOverflow > 0 && i+nxDiv == pParent.aiOvfl[0] {
			// Index B-trees only: the parent still holds an overflow cell
			// when sqlite3BtreeDelete has replaced an interior cell (btree.c
			// 8319). A table deletes from its leaves only, and balance fixes
			// one level before it moves up.
			apDiv[i] = cellRef{pParent.apOvfl[0], 0}
			pgno = get4(apDiv[i].bytes())
			szNew[i] = pParent.cellSize(apDiv[i].bytes())
			pParent.nOverflow = 0
		} else {
			apDiv[i] = cellRef{pParent.data, pParent.findCell(i + nxDiv - pParent.nOverflow)}
			pgno = get4(apDiv[i].bytes())
			szNew[i] = pParent.cellSize(apDiv[i].bytes())
			if err := pParent.dropCell(i+nxDiv-pParent.nOverflow, szNew[i]); err != nil {
				return err
			}
		}
	}

	// Gather the cells of the siblings (and, between interior pages, the
	// dividers) in order.
	arr := &cellArray{pRef: apOld[0]}
	leafCorrection := 0
	if arr.pRef.leaf {
		leafCorrection = 4
	}
	leafData := arr.pRef.intKeyLeaf
	notLeafData := 1
	if leafData {
		notLeafData = 0
	}
	for i := 0; i < nOld; i++ {
		pOld := apOld[i]
		limit := pOld.nCell
		aData := pOld.data
		if pOld.data[0] != apOld[0].data[0] {
			return corruptf("page %d: sibling of another type", pOld.pgno)
		}
		piCell := pOld.cellOffset
		add := func(c cellRef) {
			arr.apCell = append(arr.apCell, c)
			arr.szCell = append(arr.szCell, 0)
			arr.nCell++
		}
		if pOld.nOverflow > 0 {
			if limit < pOld.aiOvfl[0] {
				return corruptf("page %d", pOld.pgno)
			}
			limit = pOld.aiOvfl[0]
			for j := 0; j < limit; j++ {
				add(cellRef{aData, (b.pageSize - 1) & get2(aData[piCell:])})
				piCell += 2
			}
			for k := 0; k < pOld.nOverflow; k++ {
				add(cellRef{pOld.apOvfl[k], 0})
			}
		}
		piEnd := pOld.cellOffset + 2*pOld.nCell
		for piCell < piEnd {
			add(cellRef{aData, (b.pageSize - 1) & get2(aData[piCell:])})
			piCell += 2
		}
		cntOld[i] = arr.nCell
		if i < nOld-1 && !leafData {
			sz := szNew[i]
			pTemp := make([]byte, sz)
			copy(pTemp, apDiv[i].bytes()[:sz])
			add(cellRef{pTemp, leafCorrection})
			arr.szCell[arr.nCell-1] = sz - leafCorrection
			if !pOld.leaf {
				copy(pTemp[0:4], pOld.data[8:12])
			} else {
				// A cell of the leaf below is at least 4 bytes.
				for arr.szCell[arr.nCell-1] < 4 {
					pTemp = append(pTemp, 0)
					arr.apCell[arr.nCell-1].buf = pTemp
					arr.szCell[arr.nCell-1]++
				}
			}
		}
	}

	// Decide how many pages the cells need and which cells go on each:
	// fill pages from the left, then move cells right while that makes
	// the pages more even.
	usableSpace := b.usable - 12 + leafCorrection
	for i := 0; i < nOld; i++ {
		p := apOld[i]
		szNew[i] = usableSpace - p.nFree
		for j := 0; j < p.nOverflow; j++ {
			szNew[i] += 2 + p.cellSize(p.apOvfl[j])
		}
		cntNew[i] = cntOld[i]
	}
	k := nOld
	for i := 0; i < k; i++ {
		for szNew[i] > usableSpace {
			if i+1 >= k {
				k = i + 2
				if k > nb+2 {
					return corruptf("balance needs more than %d pages", nb+2)
				}
				szNew[k-1] = 0
				cntNew[k-1] = arr.nCell
			}
			sz := 2 + arr.size(cntNew[i]-1)
			szNew[i] -= sz
			if !leafData {
				if cntNew[i] < arr.nCell {
					sz = 2 + arr.size(cntNew[i])
				} else {
					sz = 0
				}
			}
			szNew[i+1] += sz
			cntNew[i]--
		}
		for cntNew[i] < arr.nCell {
			sz := 2 + arr.size(cntNew[i])
			if szNew[i]+sz > usableSpace {
				break
			}
			szNew[i] += sz
			cntNew[i]++
			if !leafData {
				if cntNew[i] < arr.nCell {
					sz = 2 + arr.size(cntNew[i])
				} else {
					sz = 0
				}
			}
			szNew[i+1] -= sz
		}
		if cntNew[i] >= arr.nCell {
			k = i + 1
		} else {
			prev := 0
			if i > 0 {
				prev = cntNew[i-1]
			}
			if cntNew[i] <= prev {
				return corruptf("balance: page %d gets no cells", i)
			}
		}
	}
	for i := k - 1; i > 0; i-- {
		szRight := szNew[i]
		szLeft := szNew[i-1]
		r := cntNew[i-1] - 1
		d := r + notLeafData // r + 1 - leafData
		arr.size(d)
		for {
			szR := arr.size(r)
			szD := arr.szCell[d]
			extra := 2
			if i == k-1 {
				extra = 0
			}
			if szRight != 0 && (bBulk != 0 || szRight+szD+2 > szLeft-(szR+extra)) {
				break
			}
			szRight += szD + 2
			szLeft -= szR + 2
			cntNew[i-1] = r
			r--
			d--
			if r < 0 {
				// The left page gave its last cell away: corrupt, as the
				// check below the loop reports (do … while( r>=0 ) in
				// sqlite3).
				break
			}
		}
		szNew[i] = szRight
		szNew[i-1] = szLeft
		prev := 0
		if i > 1 {
			prev = cntNew[i-2]
		}
		if cntNew[i-1] <= prev {
			return corruptf("balance: page %d gets no cells", i-1)
		}
	}

	// Reuse the old pages and allocate the rest.
	pageFlags := apOld[0].data[0]
	for i := 0; i < k; i++ {
		if i < nOld {
			pNew := apOld[i]
			apNew[i] = pNew
			apOld[i] = nil
			nNew++
			if err := pNew.write(); err != nil {
				return err
			}
			// The reference apOld took, and the cursor's on its own page.
			want := 1
			if i == iParentIdx-nxDiv {
				want = 2
			}
			if b.refs(pNew.pgno) != want {
				return corruptf("page %d to reuse is in use", pNew.pgno)
			}
		} else {
			nearby := pgno
			if bBulk != 0 {
				nearby = 1
			}
			pNew, err := b.allocate(nearby)
			if err != nil {
				return err
			}
			apNew[i] = pNew
			nNew++
			pgno = pNew.pgno
			pNew.zeroPage(pageFlags)
			cntOld[i] = arr.nCell
		}
	}

	// Give the new pages their numbers in increasing order. The buffers
	// stay with their memPage; the numbers move (sqlite3PagerRekey).
	for i := 0; i < nNew-1; i++ {
		iB := i
		for j := i + 1; j < nNew; j++ {
			if apNew[j].pgno < apNew[iB].pgno {
				iB = j
			}
		}
		if iB != i {
			pgnoA, pgnoB := apNew[i].pgno, apNew[iB].pgno
			if err := b.p.Swap(pgnoA, pgnoB); err != nil {
				return err
			}
			// The references and memPages move with the pages
			// (sqlite3PagerRekey).
			apNew[i].pgno, apNew[iB].pgno = pgnoB, pgnoA
		}
	}

	put4(pParent.data[pRight:], apNew[nNew-1].pgno)
	if pageFlags&ptfLeaf == 0 && nOld != nNew {
		var pOld *memPage
		if nNew > nOld {
			pOld = apNew[nOld-1]
		} else {
			pOld = apOld[nOld-1]
		}
		copy(apNew[nNew-1].data[8:12], pOld.data[8:12])
	}

	// The dividers for the new pages go into the parent.
	for i := 0; i < nNew-1; i++ {
		pNew := apNew[i]
		j := cntNew[i]
		pCell := arr.apCell[j]
		sz := arr.szCell[j] + leafCorrection
		if !pNew.leaf {
			copy(pNew.data[8:12], pCell.bytes()[:4])
		} else if leafData {
			// The divider is the rowid of the last cell on the left page.
			j--
			info := pNew.parseCell(arr.apCell[j].bytes())
			cell := record.AppendVarint(make([]byte, 4), uint64(info.nKey))
			pCell = cellRef{cell, 0}
			sz = len(cell)
		} else {
			// An index leaf: the cell gets a child pointer. One of 4 bytes
			// may be padded, which it is not on an interior page.
			// insertCell sets the pointer; sqlite3 keeps 4 spare bytes
			// before a cell that is not on a page.
			if pCell.off < 4 {
				pCell = cellRef{append(make([]byte, 4), pCell.bytes()...), 4}
			}
			pCell.off -= 4
			if arr.szCell[j] == 4 {
				sz = pParent.cellSize(pCell.bytes())
			}
		}
		if pCell.off+sz > len(pCell.buf) {
			return corruptf("balance: divider out of page")
		}
		if err := pParent.insertCell(nxDiv+i, pCell.bytes()[:sz], pNew.pgno); err != nil {
			return err
		}
	}

	// Edit the pages in an order that never overwrites a cell before it
	// is copied: down the pages whose first cells move left, then up.
	for i := 1 - nNew; i < nNew; i++ {
		iPg := i
		if iPg < 0 {
			iPg = -i
		}
		if abDone[iPg] {
			continue
		}
		if i >= 0 || cntOld[iPg-1] >= cntNew[iPg-1] {
			var iNew, iOld, nNewCell int
			if iPg == 0 {
				iNew, iOld = 0, 0
				nNewCell = cntNew[0]
			} else {
				if iPg < nOld {
					iOld = cntOld[iPg-1] + notLeafData
				} else {
					iOld = arr.nCell
				}
				iNew = cntNew[iPg-1] + notLeafData
				nNewCell = cntNew[iPg] - iNew
			}
			if err := editPage(apNew[iPg], iOld, iNew, nNewCell, arr); err != nil {
				return err
			}
			abDone[iPg] = true
			apNew[iPg].nFree = usableSpace - szNew[iPg]
		}
	}

	if isRoot && pParent.nCell == 0 && pParent.hdrOffset <= apNew[0].nFree {
		// The root has no cells left: its one child moves into it
		// (balance_shallower).
		if err := apNew[0].defragment(-1); err != nil {
			return err
		}
		if err := b.copyNodeContent(apNew[0], pParent); err != nil {
			return err
		}
		if err := b.freePage(apNew[0], apNew[0].pgno); err != nil {
			return err
		}
	}
	for i := nNew; i < nOld; i++ {
		if err := b.freePage(apOld[i], apOld[i].pgno); err != nil {
			return err
		}
	}
	return nil
}
