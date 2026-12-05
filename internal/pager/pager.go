// Package pager reads a database file page by page.
//
// For now it reads pages straight from the file with no cache, and only
// supports reading.
//
// See https://www.sqlite.org/fileformat2.html#the_database_header.
package pager

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

const headerSize = 100

var magic = []byte("SQLite format 3\x00")

// ErrNotADatabase is returned for a file that is not an SQLite database.
// The message matches the one sqlite3 prints.
var ErrNotADatabase = errors.New("file is not a database")

// Pager gives access to the pages of one database file.
type Pager struct {
	f          *os.File
	pageSize   int
	usableSize int
	nPages     uint32
}

// Open opens the database file at path for reading and checks its header.
// An empty file is a valid database with no pages.
func Open(path string) (*Pager, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	p, err := newPager(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	return p, nil
}

func newPager(f *os.File) (*Pager, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() == 0 {
		return &Pager{f: f}, nil
	}
	var h [headerSize]byte
	if _, err := f.ReadAt(h[:], 0); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, ErrNotADatabase
		}
		return nil, err
	}
	if string(h[:16]) != string(magic) {
		return nil, ErrNotADatabase
	}
	pageSize := int(binary.BigEndian.Uint16(h[16:18]))
	if pageSize == 1 {
		pageSize = 65536
	}
	if pageSize < 512 || pageSize&(pageSize-1) != 0 {
		return nil, fmt.Errorf("%w: bad page size %d", ErrNotADatabase, pageSize)
	}
	reserved := int(h[20])
	usable := pageSize - reserved
	if usable < 480 {
		return nil, fmt.Errorf("%w: usable size %d too small", ErrNotADatabase, usable)
	}
	// Text encoding: 1 = UTF-8, 2 = UTF-16le, 3 = UTF-16be. 0 means not yet
	// set, which a database without any content may have.
	if enc := binary.BigEndian.Uint32(h[56:60]); enc != 0 && enc != 1 {
		return nil, fmt.Errorf("unsupported: text encoding %d (only UTF-8 is supported)", enc)
	}
	return &Pager{
		f:          f,
		pageSize:   pageSize,
		usableSize: usable,
		// The header's page count is only valid together with the
		// version-valid-for number; the file size is always right for a
		// file we only read.
		nPages: uint32(st.Size() / int64(pageSize)),
	}, nil
}

// PageSize returns the page size in bytes.
func (p *Pager) PageSize() int { return p.pageSize }

// UsableSize returns the page size minus the reserved bytes at the end of
// each page.
func (p *Pager) UsableSize() int { return p.usableSize }

// PageCount returns the number of pages in the file.
func (p *Pager) PageCount() uint32 { return p.nPages }

// Page reads page pgno (1-based). Page 1 includes the 100-byte file header.
func (p *Pager) Page(pgno uint32) ([]byte, error) {
	if pgno < 1 || pgno > p.nPages {
		return nil, fmt.Errorf("pager: page %d out of range (1..%d)", pgno, p.nPages)
	}
	buf := make([]byte, p.pageSize)
	if _, err := p.f.ReadAt(buf, int64(pgno-1)*int64(p.pageSize)); err != nil {
		return nil, err
	}
	return buf, nil
}

// Close closes the file.
func (p *Pager) Close() error { return p.f.Close() }
