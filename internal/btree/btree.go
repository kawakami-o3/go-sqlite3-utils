// Package btree walks the B-trees stored in a database file.
//
// For now it supports only table B-trees whose root page is a leaf and whose
// cells fit in the page (no overflow pages).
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

// ErrCorrupt reports a malformed B-tree page.
var ErrCorrupt = errors.New("database disk image is malformed")

// Cursor iterates over the rows of a table B-tree in rowid order.
type Cursor struct {
	p      *pager.Pager
	page   []byte
	hdr    int // offset of the B-tree page header in page
	nCells int
	idx    int
}

// OpenTable opens a cursor on the table B-tree rooted at page root.
// The cursor is positioned nowhere until First is called.
func OpenTable(p *pager.Pager, root uint32) (*Cursor, error) {
	page, err := p.Page(root)
	if err != nil {
		return nil, err
	}
	hdr := 0
	if root == 1 {
		hdr = 100
	}
	switch page[hdr] {
	case leafTable:
	case interiorTable:
		return nil, fmt.Errorf("unsupported: table spans more than one page (root page %d)", root)
	case leafIndex, interiorIndex:
		return nil, fmt.Errorf("btree: page %d is an index page, not a table", root)
	default:
		return nil, fmt.Errorf("%w: page %d has type %#x", ErrCorrupt, root, page[hdr])
	}
	return &Cursor{
		p:      p,
		page:   page,
		hdr:    hdr,
		nCells: int(binary.BigEndian.Uint16(page[hdr+3:])),
	}, nil
}

// First moves to the first row.
func (c *Cursor) First() { c.idx = 0 }

// Next moves to the next row.
func (c *Cursor) Next() { c.idx++ }

// Eof reports whether the cursor is past the last row.
func (c *Cursor) Eof() bool { return c.idx >= c.nCells }

// cell parses the current cell: rowid and local payload.
func (c *Cursor) cell() (rowid int64, payload []byte, err error) {
	if c.Eof() {
		return 0, nil, errors.New("btree: cursor is not on a row")
	}
	ptrAt := c.hdr + 8 + 2*c.idx // leaf pages have an 8-byte header
	if ptrAt+2 > len(c.page) {
		return 0, nil, fmt.Errorf("%w: cell pointer out of page", ErrCorrupt)
	}
	off := int(binary.BigEndian.Uint16(c.page[ptrAt:]))
	if off >= len(c.page) {
		return 0, nil, fmt.Errorf("%w: cell offset out of page", ErrCorrupt)
	}
	b := c.page[off:]
	size, n := record.Varint(b)
	if n == 0 {
		return 0, nil, fmt.Errorf("%w: bad cell", ErrCorrupt)
	}
	b = b[n:]
	r, n := record.Varint(b)
	if n == 0 {
		return 0, nil, fmt.Errorf("%w: bad cell", ErrCorrupt)
	}
	b = b[n:]
	// A payload larger than U-35 spills onto overflow pages.
	if size > uint64(c.p.UsableSize()-35) {
		return 0, nil, fmt.Errorf("unsupported: row with rowid %d uses overflow pages", int64(r))
	}
	if size > uint64(len(b)) {
		return 0, nil, fmt.Errorf("%w: payload out of page", ErrCorrupt)
	}
	return int64(r), b[:size], nil
}

// Rowid returns the rowid of the current row.
func (c *Cursor) Rowid() (int64, error) {
	r, _, err := c.cell()
	return r, err
}

// Payload returns the record of the current row. It shares memory with the
// page.
func (c *Cursor) Payload() ([]byte, error) {
	_, p, err := c.cell()
	return p, err
}
