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
}

// OpenTable opens a cursor on the table B-tree rooted at page root.
// The cursor is positioned nowhere until First is called. peers, which
// may be nil, are the statement's cursors, this one among them once it is
// open: a write through any of them checks the pages the others hold.
func OpenTable(p *pager.Pager, root uint32, peers Peers) (*Cursor, error) {
	c := &Cursor{p: p, root: root, peers: peers, eof: true}
	if _, err := c.load(root); err != nil {
		return nil, err
	}
	return c, nil
}

// load reads page pgno and checks that it is a table B-tree page.
func (c *Cursor) load(pgno uint32) (frame, error) {
	// getAndInitPage: a page past the end of the database is corrupt.
	if pgno == 0 || pgno > c.p.PageCount() {
		return frame{}, corruptf("page %d of %d", pgno, c.p.PageCount())
	}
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
	c.stack = c.stack[:len(c.stack)-1]
	for len(c.stack) > 0 {
		top := &c.stack[len(c.stack)-1]
		top.idx++
		if top.idx <= top.nCells {
			child, err := top.child(top.idx)
			if err != nil {
				return err
			}
			return c.descend(child)
		}
		c.stack = c.stack[:len(c.stack)-1]
	}
	c.eof = true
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
	c.stack = c.stack[:0]
	c.eof = false
	c.skipNext, c.requireSeek = 0, false
	c.positioned = true
	if err := c.descend(c.root); err != nil {
		return err
	}
	return c.settle()
}

// Next moves to the next row.
func (c *Cursor) Next() error {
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
	if err := c.moveTo(key); err != nil {
		return err
	}
	return c.settle()
}

// moveTo descends to the leaf where key is or would be, leaving the leaf's
// idx on the first cell whose rowid is at least key (possibly nCells).
func (c *Cursor) moveTo(key int64) error {
	c.stack = c.stack[:0]
	c.eof = false
	c.skipNext, c.requireSeek = 0, false
	c.positioned = true
	pgno := c.root
	for {
		if len(c.stack) >= maxDepth {
			return corruptf("B-tree rooted at page %d is deeper than %d levels", c.root, maxDepth)
		}
		f, err := c.load(pgno)
		if err != nil {
			return err
		}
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
		c.stack = append(c.stack, f)
		if f.leaf {
			return nil
		}
		if pgno, err = f.child(lo); err != nil {
			return err
		}
	}
}

// Last moves to the last row (sqlite3BtreeLast), or to EOF when the table
// is empty.
func (c *Cursor) Last() error {
	c.stack = c.stack[:0]
	c.eof = false
	c.skipNext, c.requireSeek = 0, false
	c.positioned = true
	pgno := c.root
	for {
		if len(c.stack) >= maxDepth {
			return corruptf("B-tree rooted at page %d is deeper than %d levels", c.root, maxDepth)
		}
		f, err := c.load(pgno)
		if err != nil {
			return err
		}
		if f.leaf {
			f.idx = f.nCells
			c.stack = append(c.stack, f)
			return c.settleBack()
		}
		f.idx = f.nCells
		c.stack = append(c.stack, f)
		if pgno, err = f.child(f.nCells); err != nil {
			return err
		}
	}
}

// Prev moves to the previous row (sqlite3BtreePrevious), or to EOF before
// the first one. It is used by read-only scans only.
func (c *Cursor) Prev() error {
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
		c.stack = c.stack[:len(c.stack)-1]
		for {
			if len(c.stack) == 0 {
				c.eof = true
				return nil
			}
			top := &c.stack[len(c.stack)-1]
			if top.idx > 0 {
				top.idx--
				break
			}
			c.stack = c.stack[:len(c.stack)-1]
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
// exists. When it does not, the cursor is left on the next row or at EOF.
func (c *Cursor) SeekRowid(key int64) (bool, error) {
	if err := c.SeekGE(key); err != nil || c.eof {
		return false, err
	}
	r, err := c.Rowid()
	return r == key, err
}

// Eof reports whether the cursor is past the last row.
func (c *Cursor) Eof() bool { return c.eof }

// cell parses the current leaf cell.
func (c *Cursor) cell() (rowid int64, size uint64, rest []byte, err error) {
	if c.eof {
		return 0, 0, nil, errors.New("btree: cursor is not on a row")
	}
	leaf := &c.stack[len(c.stack)-1]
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

// PayloadFirst returns the byte at the start of the current row's payload
// on the page, which sqlite3 reads as the record's header size even when
// the payload is empty; 0 when the cell ends the page.
func (c *Cursor) PayloadFirst() (byte, error) {
	_, _, b, err := c.cell()
	if err != nil || len(b) == 0 {
		return 0, err
	}
	return b[0], nil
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

// Payload returns the record of the current row, following overflow pages
// if it does not fit in the cell.
func (c *Cursor) Payload() ([]byte, error) {
	_, size, b, err := c.cell()
	if err != nil {
		return nil, err
	}
	u := c.p.UsableSize()
	local := localSize(u, size)
	if uint64(local) == size {
		if local > len(b) {
			return nil, corruptf("payload out of page")
		}
		return b[:local], nil
	}
	if local+4 > len(b) {
		return nil, corruptf("payload out of page")
	}
	out := make([]byte, size)
	copy(out, b[:local])
	next := binary.BigEndian.Uint32(b[local:])
	// Each overflow page holds U-4 bytes after its 4-byte next pointer.
	// The loop ends because every page fills at least one more byte.
	for filled := local; filled < len(out); {
		if next == 0 {
			return nil, corruptf("overflow chain ends after %d of %d bytes", filled, size)
		}
		page, err := c.p.Page(next)
		if err != nil {
			return nil, corruptf("overflow page: %v", err)
		}
		filled += copy(out[filled:], page[4:u])
		next = binary.BigEndian.Uint32(page)
	}
	return out, nil
}
