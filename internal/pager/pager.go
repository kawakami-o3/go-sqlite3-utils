// Package pager reads and writes a database file page by page.
//
// Pages are read through a page cache that follows sqlite3's (pcache.go,
// refs.go). A write transaction changes them there; the pages sqlite3 would
// write out early, when its cache fills, are kept in memory (Pager.spilled)
// and reach the file at commit or rollback. There is no journal file and no
// locking yet.
//
// See https://www.sqlite.org/fileformat2.html#the_database_header.
package pager

import (
	"bytes"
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

	// The write transaction: whether one is open, and the page count to go
	// back to on rollback.
	writing bool
	// savepoint is whether a statement's savepoint is open (nSavepoint>0).
	savepoint bool
	saved     uint32
	// hasContent is the pages freed in the transaction
	// (btreeSetHasContent).
	hasContent map[uint32]bool
	// origPages is the file's page count when the transaction began
	// (Pager.dbOrigSize), dbSize the count as sqlite3's pager has it now
	// (Pager.dbSize): the file's, which can be more than the B-tree's
	// count nPages, or the last page written.
	origPages, dbSize uint32
	// spilled is what the transaction has written to the file in sqlite3
	// (pagerStress): the content of those pages as of then. The file itself
	// is written only by Commit and Rollback, so that a statement this
	// package refuses partway leaves it as it was (Abandon).
	spilled map[uint32][]byte

	// pc is the book of sqlite3's page cache, kept for the life of the
	// connection (refs.go). dbFileVers is bytes 24 to 39 of page 1 as last
	// read or written; a transaction that finds them changed empties the
	// cache (pager_reset).
	pc         *pcache
	dbFileVers [16]byte
	// The journal of the write transaction: the pages journaled
	// (pInJournal, including those taken without content), and the records
	// in order, of which the first syncedTo are synced (journalHdr).
	// cachemod is whether a page was made writable (PAGER_WRITER_CACHEMOD
	// or later), dbmod whether the file has been written since
	// (PAGER_WRITER_DBMOD).
	inJournal       map[uint32]bool
	journal         []journalRecord
	syncedTo        int
	cachemod, dbmod bool
	// page1Held is whether page 1 is referenced for the transaction
	// (BeginRead).
	page1Held bool
}

// journalRecord is a page in the journal: its content before the change.
type journalRecord struct {
	pgno uint32
	data []byte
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

// Page returns page pgno (1-based) without a reference: from the page cache
// when it is there, else from the file, without caching it. Page 1 includes
// the 100-byte file header. The caller must not modify it (see Writable).
func (p *Pager) Page(pgno uint32) ([]byte, error) {
	if pgno < 1 || pgno > p.nPages {
		return nil, fmt.Errorf("pager: page %d out of range (1..%d)", pgno, p.nPages)
	}
	if p.pc != nil {
		if e := p.pc.pages[pgno]; e != nil {
			return e.data, nil
		}
	}
	return p.FilePage(pgno)
}

// FilePage reads page pgno from the file as sqlite3 would have it now, with
// the pages written out early in this transaction, past the page cache.
func (p *Pager) FilePage(pgno uint32) ([]byte, error) {
	if d, ok := p.spilled[pgno]; ok {
		return bytes.Clone(d), nil
	}
	// A page past the end of the file, in part or whole, reads as zeros
	// there (readDbPage takes SQLITE_IOERR_SHORT_READ as success, the
	// unix VFS zeroing the rest).
	buf := make([]byte, p.pageSize)
	if _, err := p.f.ReadAt(buf, int64(pgno-1)*int64(p.pageSize)); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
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
		if p.nPages > 0 {
			if _, err := p.f.ReadAt(v[:], 24); err != nil && !errors.Is(err, io.EOF) {
				return err
			}
		}
		if v != p.dbFileVers {
			p.pc.truncate(0) // pager_reset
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
