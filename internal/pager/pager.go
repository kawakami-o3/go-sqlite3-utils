// Package pager reads and writes a database file page by page.
//
// Pages are read through a page cache that follows sqlite3's (pcache.go,
// refs.go). A write transaction changes them there; the pages sqlite3 would
// write out early, when its cache fills, are kept in memory (Pager.spilled)
// and reach the file at commit or rollback.
//
// Reading takes sqlite3's shared lock (lock.go), and first rolls back the
// journal of a writer that stopped partway (hot.go). Writing takes no lock
// beyond that one and makes no journal yet.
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
	"path/filepath"
)

const headerSize = 100

var magic = []byte("SQLite format 3\x00")

// ErrNotADatabase is returned for a file that is not an SQLite database.
// The message matches the one sqlite3 prints.
var ErrNotADatabase = errors.New("file is not a database")

// Pager gives access to the pages of one database file.
type Pager struct {
	f *os.File
	// path is absolute, without symbolic links: the journal is beside the
	// file itself (unixFullPathname).
	path       string
	lock       lockLevel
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

// Open opens the database file at path. The file is opened for reading and
// writing, and created if missing (as sqlite3 does); if it cannot be
// written it is opened read-only, and writes fail with ErrReadOnly. Nothing
// is read until a transaction begins (BeginRead).
func Open(path string) (*Pager, error) {
	readOnly := false
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		if f, err = os.Open(path); err != nil {
			return nil, err
		}
		readOnly = true
	}
	if path, err = filepath.EvalSymlinks(path); err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return &Pager{f: f, path: path, readOnly: readOnly}, nil
}

// header is what the file header says of the pages. It is zero for an empty
// file, a valid database with no pages.
type header struct {
	pageSize, usableSize int
	nPages               uint32
}

// fileSize is unixFileSize: a file of one byte counts as empty, as sqlite3
// once made an empty database so on some file systems.
func fileSize(f *os.File) (int64, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, ioError{err}
	}
	if st.Size() == 1 {
		return 0, nil
	}
	return st.Size(), nil
}

// readHeader reads and checks the file header.
func readHeader(f *os.File) (header, error) {
	size, err := fileSize(f)
	if err != nil {
		return header{}, err
	}
	if size == 0 {
		return header{}, nil
	}
	// A file shorter than the header reads as zeros after its end
	// (readDbPage), and is checked as such.
	var h [headerSize]byte
	if _, err := f.ReadAt(h[:], 0); err != nil && !errors.Is(err, io.EOF) {
		return header{}, err
	}
	if string(h[:16]) != string(magic) {
		return header{}, ErrNotADatabase
	}
	pageSize := int(binary.BigEndian.Uint16(h[16:18]))
	if pageSize == 1 {
		pageSize = 65536
	}
	if pageSize < 512 || pageSize&(pageSize-1) != 0 {
		return header{}, fmt.Errorf("%w: bad page size %d", ErrNotADatabase, pageSize)
	}
	reserved := int(h[20])
	usable := pageSize - reserved
	if usable < 480 {
		return header{}, fmt.Errorf("%w: usable size %d too small", ErrNotADatabase, usable)
	}
	// The read version says WAL: sqlite3 would read the file through its WAL
	// file, making one if there is none. A writer in that mode does not wait
	// for the shared lock before it changes the file, so reading without
	// taking part in the WAL's own locks could mix old pages with new.
	if h[19] == 2 {
		return header{}, errors.New("unsupported: reading a WAL database")
	}
	// Text encoding: 1 = UTF-8, 2 = UTF-16le, 3 = UTF-16be. 0 means not yet
	// set, which a database without any content may have.
	if enc := binary.BigEndian.Uint32(h[56:60]); enc != 0 && enc != 1 {
		return header{}, fmt.Errorf("unsupported: text encoding %d (only UTF-8 is supported)", enc)
	}
	// lockBtree: the header's page count, when the version-valid-for
	// number says it is current; otherwise the file size, a last partial
	// page counting as a page (pagerPagecount rounds up).
	nPages := uint32((size + int64(pageSize) - 1) / int64(pageSize))
	if n := binary.BigEndian.Uint32(h[28:32]); n != 0 && string(h[24:28]) == string(h[92:96]) {
		if n > nPages {
			return header{}, errors.New("database disk image is malformed")
		}
		nPages = n
	}
	return header{pageSize, usable, nPages}, nil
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

// Close closes the file, which drops its lock.
func (p *Pager) Close() error { return p.f.Close() }

// begin takes the shared lock and reads the header (sqlite3PagerSharedLock
// and lockBtree, but for the reference to page 1). When it fails, there is
// no lock.
func (p *Pager) begin() error {
	err := p.lockTo(lockShared)
	if err == nil {
		err = p.recoverHot()
	}
	if err == nil {
		err = p.refresh()
	}
	if err == nil && p.nPages > 0 && exists(p.path+"-wal") {
		// Its pages are newer than the file's.
		err = errors.New("unsupported: reading a database with a WAL file")
	}
	if err != nil {
		_ = p.unlockTo(lockNone)
	}
	return err
}

// refresh reads the header again: another connection may have changed the
// file since the last transaction.
func (p *Pager) refresh() error {
	h, err := readHeader(p.f)
	if err != nil {
		return err
	}
	if h.pageSize != p.pageSize {
		p.pc = nil
	}
	p.pageSize, p.usableSize, p.nPages = h.pageSize, h.usableSize, h.nPages
	if p.pc != nil {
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
// empty file. Outside a transaction, it takes the shared lock to read it.
func (p *Pager) SchemaCookie() (uint32, error) {
	if !p.page1Held {
		if err := p.begin(); err != nil {
			return 0, err
		}
		defer func() { _ = p.unlockTo(lockNone) }()
	}
	if p.nPages == 0 {
		return 0, nil
	}
	h, err := p.Page(1)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint32(h[40:]), nil
}
