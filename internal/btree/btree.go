// Package btree reads and writes the B-trees stored in a database file.
//
// It reads table B-trees and inserts rows into them; index B-trees are
// not supported yet.
//
// See https://www.sqlite.org/fileformat2.html#b_tree_pages.
package btree

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/pager"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// Page types (the first byte of the B-tree page header).
const (
	interiorIndex = 0x02
	interiorTable = 0x05
	leafIndex     = 0x0a
	leafTable     = 0x0d
)

// maxDepth is the deepest B-tree a cursor follows, as in sqlite3
// (BTCURSOR_MAX_DEPTH). A deeper tree means a corrupt file whose child
// pointers loop back to an ancestor.
const maxDepth = 20

// ErrCorrupt reports a malformed database file. The message matches sqlite3.
var ErrCorrupt = record.ErrCorrupt

func corruptf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrCorrupt}, args...)...)
}

// frame is one page on the path from the root to the current leaf.
type frame struct {
	pgno   uint32
	page   []byte
	hdr    int // offset of the B-tree page header in page (100 on page 1)
	leaf   bool
	nCells int
	// idx is the current cell on a leaf, or the child being visited on an
	// interior page: 0..nCells-1 for the left child of cell idx, nCells for
	// the right-most child.
	idx int
}

// cellOffset returns the offset in the page of cell i.
func (f *frame) cellOffset(i int) (int, error) {
	hdrSize := 8
	if !f.leaf {
		hdrSize = 12
	}
	at := f.hdr + hdrSize + 2*i
	if at+2 > len(f.page) {
		return 0, corruptf("page %d: cell pointer %d out of page", f.pgno, i)
	}
	off := int(binary.BigEndian.Uint16(f.page[at:]))
	if off < f.hdr+hdrSize || off >= len(f.page) {
		return 0, corruptf("page %d: cell %d offset %d out of page", f.pgno, i, off)
	}
	return off, nil
}

// child returns the page number of child i of an interior page.
func (f *frame) child(i int) (uint32, error) {
	if i == f.nCells {
		return binary.BigEndian.Uint32(f.page[f.hdr+8:]), nil
	}
	off, err := f.cellOffset(i)
	if err != nil {
		return 0, err
	}
	if off+4 > len(f.page) {
		return 0, corruptf("page %d: cell %d out of page", f.pgno, i)
	}
	return binary.BigEndian.Uint32(f.page[off:]), nil
}

// key returns the integer key of cell i: the rowid on a leaf, or the largest
// rowid of the left child on an interior page.
func (f *frame) key(i int) (int64, error) {
	off, err := f.cellOffset(i)
	if err != nil {
		return 0, err
	}
	b := f.page[off:]
	if f.leaf {
		_, n := record.Varint(b)
		if n == 0 {
			return 0, corruptf("page %d: bad cell", f.pgno)
		}
		b = b[n:]
	} else {
		if len(b) < 4 {
			return 0, corruptf("page %d: cell %d out of page", f.pgno, i)
		}
		b = b[4:]
	}
	k, n := record.Varint(b)
	if n == 0 {
		return 0, corruptf("page %d: bad cell", f.pgno)
	}
	return int64(k), nil
}

// Cursor iterates over the rows of a table B-tree in rowid order.
type Cursor struct {
	p     *pager.Pager
	root  uint32
	peers Peers
	stack []frame
	eof   bool
	// positioned is set once the cursor has moved to a row or to EOF, from
	// when it holds at least its root (see heldPages).
	positioned bool
	// skipNext is sqlite3's BtCursor.skipNext (CURSOR_SKIPNEXT): when
	// positive, the next Next stays where the cursor is (after Delete,
	// the leaf's index already names the next cell, or is past the last
	// one); when negative, Prev stays. requireSeek (CURSOR_REQUIRESEEK) is
	// set when the cursor's position was saved (save, Delete): it holds
	// no pages, and seeks savedKey again before it moves or is read.
	skipNext    int8
	requireSeek bool
	savedKey    int64
	// rootHeld: the stack is empty but the cursor still references its
	// root, as sqlite3's does at EOF (iPage 0, CURSOR_INVALID). Every page
	// on the stack holds a reference too (pager.Get).
	rootHeld bool
	// validNKey and atLast are sqlite3's BTCF_ValidNKey (the cell under
	// the cursor has been parsed, so its rowid is known) and BTCF_AtLast
	// (the cursor is on the last row of the table, from Last), set and
	// cleared where btree.c does: they let a seek or an append stay put.
	validNKey, atLast bool
	// validOvfl and aOverflow are BTCF_ValidOvfl and BtCursor.aOverflow:
	// the overflow page numbers of the row's cell learned so far, 0 where
	// not yet known (accessPayload).
	validOvfl bool
	aOverflow []uint32
}

// OpenTable opens a cursor on the table B-tree rooted at page root.
// The cursor is positioned nowhere until First is called. peers, which
// may be nil, are the statement's cursors, this one among them once it is
// open: a write through any of them checks the pages the others hold.
//
// The root is read to check its type without a reference: sqlite3's
// OP_OpenRead takes no page, the first move does (moveToRoot).
func OpenTable(p *pager.Pager, root uint32, peers Peers) (*Cursor, error) {
	c := &Cursor{p: p, root: root, peers: peers, eof: true}
	if _, err := c.frameAt(root); err != nil {
		return nil, err
	}
	return c, nil
}

// Close gives back the pages the cursor holds (sqlite3BtreeCloseCursor).
func (c *Cursor) Close() { c.releaseAll() }

// load reads page pgno with a reference (getAndInitPage) and checks that
// it is a table B-tree page.
func (c *Cursor) load(pgno uint32) (frame, error) {
	// getAndInitPage: a page past the end of the database is corrupt.
	if pgno == 0 || pgno > c.p.PageCount() {
		return frame{}, corruptf("page %d of %d", pgno, c.p.PageCount())
	}
	if _, err := c.p.Get(pgno); err != nil {
		return frame{}, err
	}
	f, err := c.frameAt(pgno)
	if err != nil {
		c.p.Unref(pgno)
	}
	return f, err
}

// pop gives back the page at the top of the stack (moveToParent).
func (c *Cursor) pop() {
	c.validNKey, c.validOvfl = false, false
	c.p.Unref(c.stack[len(c.stack)-1].pgno)
	c.stack = c.stack[:len(c.stack)-1]
}

// releaseAll is btreeReleaseAllCursorPages: the root first, the leaf last.
func (c *Cursor) releaseAll() {
	c.validNKey, c.validOvfl, c.atLast = false, false, false
	for _, f := range c.stack {
		c.p.Unref(f.pgno)
	}
	c.stack = c.stack[:0]
	if c.rootHeld {
		c.rootHeld = false
		c.p.Unref(c.root)
	}
}

// toRoot is moveToRoot: a cursor holding its root keeps it, giving back the
// pages below it from the leaf up; one holding nothing takes the root.
func (c *Cursor) toRoot() error {
	c.validNKey, c.validOvfl, c.atLast = false, false, false
	c.eof = false
	c.skipNext, c.requireSeek = 0, false
	c.positioned = true
	if c.rootHeld || len(c.stack) > 0 {
		for len(c.stack) > 1 {
			c.pop()
		}
		if c.rootHeld {
			c.stack = append(c.stack[:0], frame{})
			c.rootHeld = false
		}
		// The root's buffer and cells may have changed since it was read.
		f, err := c.frameAt(c.root)
		if err != nil {
			return err
		}
		c.stack[0] = f
		return nil
	}
	f, err := c.load(c.root)
	if err != nil {
		return err
	}
	c.stack = append(c.stack, f)
	return nil
}

// up leaves the top page for its parent; at the root, the cursor keeps
// the root and is at EOF (btreeNext and btreePrevious with iPage 0). It
// reports whether it went up.
func (c *Cursor) up() bool {
	if len(c.stack) == 1 {
		c.stack = c.stack[:0]
		c.rootHeld = true
		c.eof = true
		return false
	}
	c.pop()
	return true
}

// frameAt reads page pgno without a reference and checks that it is a
// table B-tree page.
func (c *Cursor) frameAt(pgno uint32) (frame, error) {
	page, err := c.p.Page(pgno)
	if err != nil {
		return frame{}, err
	}
	f := frame{pgno: pgno, page: page}
	if pgno == 1 {
		f.hdr = 100
	}
	switch page[f.hdr] {
	case leafTable:
		f.leaf = true
	case interiorTable:
	case leafIndex, interiorIndex:
		return frame{}, fmt.Errorf("btree: page %d is an index page, not a table", pgno)
	default:
		return frame{}, corruptf("page %d has type %#x", pgno, page[f.hdr])
	}
	f.nCells = int(binary.BigEndian.Uint16(page[f.hdr+3:]))
	return f, nil
}

// descend pushes page pgno and its left-most descendants down to a leaf.
func (c *Cursor) descend(pgno uint32) error {
	c.validNKey, c.validOvfl = false, false
	for {
		if len(c.stack) >= maxDepth {
			return corruptf("B-tree rooted at page %d is deeper than %d levels", c.root, maxDepth)
		}
		f, err := c.load(pgno)
		if err != nil {
			return err
		}
		c.stack = append(c.stack, f)
		if f.leaf {
			return nil
		}
		if pgno, err = f.child(0); err != nil {
			return err
		}
	}
}

// nextLeaf moves from the current leaf to the first cell of the next leaf,
// or to EOF.
func (c *Cursor) nextLeaf() error {
	for c.up() {
		top := &c.stack[len(c.stack)-1]
		top.idx++
		if top.idx <= top.nCells {
			child, err := top.child(top.idx)
			if err != nil {
				return err
			}
			return c.descend(child)
		}
	}
	return nil
}

// settle skips past leaves with no cells left to visit.
func (c *Cursor) settle() error {
	for !c.eof {
		leaf := &c.stack[len(c.stack)-1]
		if leaf.idx < leaf.nCells {
			return nil
		}
		if err := c.nextLeaf(); err != nil {
			return err
		}
	}
	return nil
}

// First moves to the first row.
func (c *Cursor) First() error {
	if err := c.toRoot(); err != nil {
		return err
	}
	if top := &c.stack[0]; !top.leaf {
		child, err := top.child(0)
		if err != nil {
			return err
		}
		if err := c.descend(child); err != nil {
			return err
		}
	}
	return c.settle()
}

// Next moves to the next row.
func (c *Cursor) Next() error {
	c.validNKey, c.validOvfl = false, false
	if c.requireSeek {
		if _, err := c.Restore(); err != nil {
			return err
		}
	}
	if c.skipNext > 0 {
		c.skipNext = 0
		return c.settle()
	}
	c.skipNext = 0
	if c.eof {
		return nil
	}
	c.stack[len(c.stack)-1].idx++
	return c.settle()
}

// SeekGE moves to the first row whose rowid is at least key, or to EOF.
func (c *Cursor) SeekGE(key int64) error {
	if _, err := c.tableMoveto(key); err != nil {
		return err
	}
	return c.settle()
}

// SeekGT moves to the first row whose rowid is greater than key, or to EOF
// (OP_SeekGT: sqlite3BtreeTableMoveto to key, then sqlite3BtreeNext from
// the row it finds).
func (c *Cursor) SeekGT(key int64) error {
	found, err := c.tableMoveto(key)
	if err != nil {
		return err
	}
	if found {
		return c.Next()
	}
	return c.settle()
}

// moveTo descends to the leaf where key is or would be, leaving the leaf's
// idx on the first cell whose rowid is at least key (possibly nCells).
func (c *Cursor) moveTo(key int64) error {
	if err := c.toRoot(); err != nil {
		return err
	}
	for {
		f := &c.stack[len(c.stack)-1]
		// Find the first cell whose key is >= key. On an interior page the
		// cell's key is the largest rowid in its left child.
		lo, hi := 0, f.nCells
		for lo < hi {
			mid := (lo + hi) / 2
			k, err := f.key(mid)
			if err != nil {
				return err
			}
			if k < key {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		f.idx = lo
		if f.leaf {
			return nil
		}
		if err := c.child(lo); err != nil {
			return err
		}
	}
}

// child pushes child i of the interior page at the top of the stack
// (moveToChild).
func (c *Cursor) child(i int) error {
	c.validNKey, c.validOvfl = false, false
	if len(c.stack) >= maxDepth {
		return corruptf("B-tree rooted at page %d is deeper than %d levels", c.root, maxDepth)
	}
	pgno, err := c.stack[len(c.stack)-1].child(i)
	if err != nil {
		return err
	}
	f, err := c.load(pgno)
	if err != nil {
		return err
	}
	c.stack = append(c.stack, f)
	return nil
}

// Last moves to the last row (sqlite3BtreeLast), or to EOF when the table
// is empty.
func (c *Cursor) Last() error {
	if c.valid() && c.atLast {
		return nil
	}
	if err := c.toRoot(); err != nil {
		return err
	}
	for {
		f := &c.stack[len(c.stack)-1]
		f.idx = f.nCells
		if f.leaf {
			if err := c.settleBack(); err != nil || c.eof {
				return err
			}
			c.atLast = true
			return nil
		}
		if err := c.child(f.nCells); err != nil {
			return err
		}
	}
}

// valid is eState == CURSOR_VALID: on a row, not saved or skipping.
func (c *Cursor) valid() bool {
	if c.eof || c.requireSeek || c.skipNext != 0 || len(c.stack) == 0 {
		return false
	}
	leaf := &c.stack[len(c.stack)-1]
	return leaf.leaf && leaf.idx < leaf.nCells
}

// Prev moves to the previous row (sqlite3BtreePrevious), or to EOF before
// the first one. It is used by read-only scans only.
func (c *Cursor) Prev() error {
	c.validNKey, c.validOvfl, c.atLast = false, false, false
	if c.requireSeek {
		if _, err := c.Restore(); err != nil {
			return err
		}
	}
	// CURSOR_SKIPNEXT with skipNext < 0: the cursor is on the row Prev
	// would move to.
	skip := c.skipNext
	c.skipNext = 0
	if c.eof || skip < 0 {
		return nil
	}
	return c.settleBack()
}

// settleBack moves from the current leaf position to the row before it:
// to cell idx-1 of the leaf, or to the last row of the nearest leaf on the
// left, or to EOF.
func (c *Cursor) settleBack() error {
	for {
		leaf := &c.stack[len(c.stack)-1]
		if leaf.idx > 0 {
			leaf.idx--
			return nil
		}
		// Up to the first ancestor with a child on the left of the path.
		for {
			if !c.up() {
				return nil
			}
			top := &c.stack[len(c.stack)-1]
			if top.idx > 0 {
				top.idx--
				break
			}
		}
		// Down the right-most path of that child.
		top := &c.stack[len(c.stack)-1]
		pgno, err := top.child(top.idx)
		if err != nil {
			return err
		}
		for {
			if len(c.stack) >= maxDepth {
				return corruptf("B-tree rooted at page %d is deeper than %d levels", c.root, maxDepth)
			}
			f, err := c.load(pgno)
			if err != nil {
				return err
			}
			f.idx = f.nCells
			c.stack = append(c.stack, f)
			if f.leaf {
				break
			}
			if pgno, err = f.child(f.nCells); err != nil {
				return err
			}
		}
	}
}

// SeekLE moves to the last row whose rowid is at most key, or to EOF.
func (c *Cursor) SeekLE(key int64) error {
	return c.seekBack(key, true)
}

// SeekLT moves to the last row whose rowid is less than key, or to EOF.
func (c *Cursor) SeekLT(key int64) error {
	return c.seekBack(key, false)
}

func (c *Cursor) seekBack(key int64, orEqual bool) error {
	if err := c.moveTo(key); err != nil {
		return err
	}
	leaf := &c.stack[len(c.stack)-1]
	if orEqual && leaf.idx < leaf.nCells {
		k, err := leaf.key(leaf.idx)
		if err != nil {
			return err
		}
		if k == key {
			return nil
		}
	}
	return c.settleBack()
}

// SeekRowid moves to the row with the given rowid and reports whether it
// exists (sqlite3BtreeTableMoveto). When it does not, the cursor is left
// on the leaf where the row would go, at the cell after it, which may be
// past the leaf's last cell.
func (c *Cursor) SeekRowid(key int64) (bool, error) {
	return c.tableMoveto(key)
}

// tableMoveto is sqlite3BtreeTableMoveto. A cursor on a row whose rowid it
// knows stays there for the same rowid, stays on the last row for a larger
// one, and moves to the next row for the next rowid; otherwise it seeks
// from the root. The cursor is left as SeekRowid says.
func (c *Cursor) tableMoveto(key int64) (bool, error) {
	if c.valid() && c.validNKey {
		k, err := c.Rowid()
		if err != nil {
			return false, err
		}
		if k == key {
			return true, nil
		}
		if k < key {
			if c.atLast {
				c.stack[len(c.stack)-1].idx++
				c.validNKey, c.validOvfl = false, false
				return false, nil
			}
			if k+1 == key {
				if err := c.Next(); err != nil {
					return false, err
				}
				if c.valid() {
					k, err := c.Rowid()
					if err != nil || k == key {
						return err == nil, err
					}
				}
			}
		}
	}
	if err := c.moveTo(key); err != nil {
		return false, err
	}
	leaf := &c.stack[len(c.stack)-1]
	if leaf.idx < leaf.nCells {
		k, err := leaf.key(leaf.idx)
		if err != nil {
			return false, err
		}
		if k == key {
			c.validNKey = true
			return true, nil
		}
	}
	return false, nil
}

// Eof reports whether the cursor is past the last row.
func (c *Cursor) Eof() bool { return c.eof }

// cell parses the current leaf cell.
func (c *Cursor) cell() (rowid int64, size uint64, rest []byte, err error) {
	if c.eof {
		return 0, 0, nil, errors.New("btree: cursor is not on a row")
	}
	leaf := &c.stack[len(c.stack)-1]
	c.validNKey = true // getCellInfo
	off, err := leaf.cellOffset(leaf.idx)
	if err != nil {
		return 0, 0, nil, err
	}
	b := leaf.page[off:]
	size, n := record.Varint(b)
	if n == 0 {
		return 0, 0, nil, corruptf("page %d: bad cell", leaf.pgno)
	}
	b = b[n:]
	r, n := record.Varint(b)
	if n == 0 {
		return 0, 0, nil, corruptf("page %d: bad cell", leaf.pgno)
	}
	return int64(r), size, b[n:], nil
}

// Rowid returns the rowid of the current row.
func (c *Cursor) Rowid() (int64, error) {
	r, _, _, err := c.cell()
	return r, err
}

// localSize returns how many bytes of a table leaf payload of size p are
// stored in the cell itself, by the formula in fileformat2.html.
func localSize(u int, p uint64) int {
	x := u - 35
	if p <= uint64(x) {
		return int(p)
	}
	m := (u-12)*32/255 - 23
	k := m + int((p-uint64(m))%uint64(u-4))
	if k <= x {
		return k
	}
	return m
}

// Record returns the record of the current row to read as OP_Column does
// (record.Row): from the part in the cell (sqlite3BtreePayloadFetch), and
// the rest through ReadPayload.
func (c *Cursor) Record() (*record.Row, error) {
	_, size, b, err := c.cell()
	if err != nil {
		return nil, err
	}
	local := localSize(c.p.UsableSize(), size)
	first := byte(0)
	if len(b) > 0 {
		first = b[0]
	}
	if local > len(b) {
		local = len(b)
	}
	return record.NewRowReader(size, b[:local], first, c.ReadPayload), nil
}

// ReadPayload returns amt bytes of the current row's payload from offset:
// accessPayload (79855) for reading. Overflow pages before the range are
// skipped through aOverflow where their numbers are known, and otherwise
// fetched for the next number (getOverflowPage). An overflow page read
// from its start, with at least 4 bytes read before it, is read from the
// file without the page cache when no page is changed
// (SQLITE_DIRECT_OVERFLOW_READ, sqlite3PagerDirectReadOk).
func (c *Cursor) ReadPayload(offset, amt uint64) ([]byte, error) {
	if c.eof || len(c.stack) == 0 {
		return nil, errors.New("btree: cursor is not on a row")
	}
	leaf := &c.stack[len(c.stack)-1]
	if leaf.idx >= leaf.nCells {
		return nil, corruptf("page %d: cell %d", leaf.pgno, leaf.idx)
	}
	// sqlite3VdbeMemFromBtree: the range must be within the file.
	if uint64(c.p.PageSize())*uint64(c.p.PageCount()) < offset+amt {
		return nil, corruptf("payload range past the file")
	}
	_, size, b, err := c.cell()
	if err != nil {
		return nil, err
	}
	u := c.p.UsableSize()
	nLocal := uint64(localSize(u, size))
	payloadAt := len(leaf.page) - len(b)
	if uint64(payloadAt) > uint64(u)-nLocal {
		return nil, corruptf("page %d: payload out of page", leaf.pgno)
	}
	out := make([]byte, amt)
	pos := uint64(0)
	if offset < nLocal {
		a := min(amt, nLocal-offset)
		copy(out, b[offset:offset+a])
		pos, amt, offset = a, amt-a, 0
	} else {
		offset -= nLocal
	}
	if amt == 0 {
		return out, nil
	}
	ovflSize := uint64(u - 4)
	next := binary.BigEndian.Uint32(b[nLocal:])
	iIdx := uint64(0)
	if !c.validOvfl {
		n := (size - nLocal + ovflSize - 1) / ovflSize
		c.aOverflow = make([]uint32, n+1)
		c.validOvfl = true
	} else if k := offset / ovflSize; k < uint64(len(c.aOverflow)) && c.aOverflow[k] != 0 {
		iIdx, next, offset = k, c.aOverflow[k], offset%ovflSize
	}
	for next != 0 {
		if next > c.p.PageCount() || iIdx >= uint64(len(c.aOverflow)) {
			return nil, corruptf("overflow page %d", next)
		}
		c.aOverflow[iIdx] = next
		if offset >= ovflSize {
			if iIdx+1 < uint64(len(c.aOverflow)) && c.aOverflow[iIdx+1] != 0 {
				next = c.aOverflow[iIdx+1]
			} else {
				d, err := c.p.Get(next)
				if err != nil {
					return nil, err
				}
				pg := next
				next = binary.BigEndian.Uint32(d)
				c.p.Unref(pg)
			}
			offset -= ovflSize
		} else {
			a := min(amt, ovflSize-offset)
			if offset == 0 && pos >= 4 && c.p.DirectReadOk() {
				d, err := c.p.Page(next)
				if err != nil {
					return nil, err
				}
				next = binary.BigEndian.Uint32(d)
				copy(out[pos:], d[4:4+a])
			} else {
				d, err := c.p.Get(next)
				if err != nil {
					return nil, err
				}
				pg := next
				next = binary.BigEndian.Uint32(d)
				copy(out[pos:], d[offset+4:offset+4+a])
				c.p.Unref(pg)
				offset = 0
			}
			amt -= a
			pos += a
			if amt == 0 {
				return out, nil
			}
		}
		iIdx++
	}
	return nil, corruptf("overflow chain ends before the payload")
}
