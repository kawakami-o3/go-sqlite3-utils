// Package pager reads and writes a database file page by page.
//
// Pages are read straight from the file. A write transaction keeps the
// pages it reads, so that each page has one buffer until it is written,
// and the changed pages, which it writes at commit; there is no journal and
// no locking yet.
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
	path       string
	readOnly   bool
	pageSize   int
	usableSize int
	nPages     uint32

	// The write transaction: whether one is open, the changed and new
	// pages, and the page count to go back to on rollback.
	writing bool
	dirty   map[uint32][]byte
	saved   uint32
	// cache holds the unchanged pages read in the write transaction, so
	// that a page keeps one buffer until it is changed. dontWrite marks
	// changed pages not to write (sqlite3PagerDontWrite); hasContent is
	// the pages freed in the transaction (btreeSetHasContent).
	cache     map[uint32][]byte
	dontWrite map[uint32]bool
	// marked is whether DontWrite marked a page in this transaction.
	marked bool
	// origPages is the file's page count when the transaction began
	// (sqlite3's dbOrigSize); unjournaled is whether a page up to it was
	// taken without its content while unchanged (WritableNoContent), which
	// sqlite3 does not journal.
	origPages   uint32
	unjournaled bool
	hasContent  map[uint32]bool
	// pinned is the number of pages that other statements' cursors hold
	// in sqlite3's page cache during this write (SetPinned).
	pinned int

	// pc is the book of sqlite3's page cache, kept for the life of the
	// connection (refs.go). dbFileVers is bytes 24 to 39 of page 1 as last
	// read or written; a transaction that finds them changed empties the
	// cache (pager_reset).
	pc         *pcache
	dbFileVers [16]byte
	// The journal of the write transaction: the pages journaled
	// (pInJournal, including those taken without content) and in which
	// order, and whether the file has been written (PAGER_WRITER_DBMOD).
	inJournal map[uint32]bool
	journal   []uint32
	dbmod     bool
	// page1Held is whether page 1 is referenced for the transaction
	// (BeginRead).
	page1Held bool
}

// Open opens the database file at path and checks its header. The file is
// opened for reading and writing, and created if missing (as sqlite3
// does); if it cannot be written it is opened read-only, and writes fail
// with ErrReadOnly. An empty file is a valid database with no pages.
func Open(path string) (*Pager, error) {
	readOnly := false
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		if f, err = os.Open(path); err != nil {
			return nil, err
		}
		readOnly = true
	}
	p, err := newPager(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	p.path, p.readOnly = path, readOnly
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
	// A file shorter than the header reads as zeros after its end
	// (readDbPage), and is checked as such.
	var h [headerSize]byte
	if _, err := f.ReadAt(h[:], 0); err != nil && !errors.Is(err, io.EOF) {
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
	// lockBtree: the header's page count, when the version-valid-for
	// number says it is current; otherwise the file size, a last partial
	// page counting as a page (pagerPagecount rounds up).
	nPages := uint32((st.Size() + int64(pageSize) - 1) / int64(pageSize))
	if n := binary.BigEndian.Uint32(h[28:32]); n != 0 && string(h[24:28]) == string(h[92:96]) {
		if n > nPages {
			return nil, errors.New("database disk image is malformed")
		}
		nPages = n
	}
	return &Pager{f: f, pageSize: pageSize, usableSize: usable, nPages: nPages}, nil
}

// PageSize returns the page size in bytes.
func (p *Pager) PageSize() int { return p.pageSize }

// UsableSize returns the page size minus the reserved bytes at the end of
// each page.
func (p *Pager) UsableSize() int { return p.usableSize }

// PageCount returns the number of pages in the file.
func (p *Pager) PageCount() uint32 { return p.nPages }

// Page reads page pgno (1-based). Page 1 includes the 100-byte file header.
// In a write transaction a changed page is returned as changed; the caller
// must not modify it (see Writable).
func (p *Pager) Page(pgno uint32) ([]byte, error) {
	if pgno < 1 || pgno > p.nPages {
		return nil, fmt.Errorf("pager: page %d out of range (1..%d)", pgno, p.nPages)
	}
	if d, ok := p.dirty[pgno]; ok {
		return d, nil
	}
	if d, ok := p.cache[pgno]; ok {
		return d, nil
	}
	// A page past the end of the file, in part or whole, reads as zeros
	// there (readDbPage takes SQLITE_IOERR_SHORT_READ as success, the
	// unix VFS zeroing the rest).
	buf := make([]byte, p.pageSize)
	if _, err := p.f.ReadAt(buf, int64(pgno-1)*int64(p.pageSize)); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if p.writing {
		p.cache[pgno] = buf
	}
	return buf, nil
}

// Close closes the file.
func (p *Pager) Close() error { return p.f.Close() }

// Refresh reads the header again at the start of a transaction, as
// sqlite3 does when it takes its shared lock: another connection may have
// changed the file since the last one. It does nothing inside a write
// transaction.
func (p *Pager) Refresh() error {
	if p.writing {
		return nil
	}
	np, err := newPager(p.f)
	if err != nil {
		return err
	}
	if np.pageSize != p.pageSize {
		p.pc = nil
	}
	p.pageSize, p.usableSize, p.nPages = np.pageSize, np.usableSize, np.nPages
	// pagerSharedLock: a new lock (no page referenced) checks dbFileVers.
	if p.pc != nil && p.pc.refs() == 0 {
		var v [16]byte
		if _, err := p.f.ReadAt(v[:], 24); err == nil && v != p.dbFileVers {
			p.pc.truncate(0)
		}
	}
	return nil
}

// SchemaCookie returns the schema cookie (header offset 40), 0 for an
// empty file.
func (p *Pager) SchemaCookie() (uint32, error) {
	if p.nPages == 0 {
		return 0, nil
	}
	h, err := p.Page(1)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint32(h[40:]), nil
}
