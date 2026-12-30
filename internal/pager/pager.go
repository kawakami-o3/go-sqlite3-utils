// Package pager reads and writes a database file page by page.
//
// Pages are read through a page cache that follows sqlite3's (pcache.go,
// refs.go). A write transaction changes them there; they reach the file at
// commit, or early when the cache fills.
//
// Reading and writing take sqlite3's locks (lock.go). A write keeps a
// rollback journal (journal.go), and whoever finds the journal of a writer
// that stopped partway rolls it back first (hot.go).
//
// See https://www.sqlite.org/fileformat2.html#the_database_header.
package pager

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/vfs"
)

const headerSize = 100

var magic = []byte("SQLite format 3\x00")

// ErrNotADatabase is returned for a file that is not an SQLite database.
// The message matches the one sqlite3 prints.
var ErrNotADatabase = errors.New("file is not a database")

// Pager gives access to the pages of one database file.
type Pager struct {
	fs vfs.VFS
	f  vfs.File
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
	saved   uint32
	// The savepoints open, the oldest first, and what they need to go back
	// (savepoint.go). noSpill is SPILLFLAG_ROLLBACK.
	savepoints []*savepoint
	sub        subJournal
	noSpill    bool
	// hasContent is the pages freed in the transaction
	// (btreeSetHasContent).
	hasContent map[uint32]bool
	// origPages is the file's page count when the transaction began
	// (Pager.dbOrigSize), dbSize the count as sqlite3's pager has it now
	// (Pager.dbSize): the file's, which can be more than the B-tree's
	// count nPages, or the last page written.
	// dbFileSize is how many the file has now (Pager.dbFileSize), and
	// origBytes the file's size at the start.
	origPages, dbSize, dbFileSize uint32
	origBytes                     int64
	// noRecord is the pages counted as journaled whose content is not in
	// the journal (GetNoContent), and lost what the file had in those that
	// were written out early, for Abandon.
	noRecord map[uint32]bool
	lost     map[uint32][]byte
	// failed is Pager.errCode (fail).
	failed error

	// pc is the book of sqlite3's page cache, kept for the life of the
	// connection (refs.go). dbFileVers is bytes 24 to 39 of page 1 as last
	// read or written; a transaction that finds them changed empties the
	// cache (pager_reset).
	pc         *pcache
	cacheSize  int // in pages, 0 for the default
	dbFileVers [16]byte
	// The journal of the write transaction, and the pages in it
	// (pInJournal, including those taken without content). cachemod is
	// whether a page was made writable (PAGER_WRITER_CACHEMOD or later),
	// dbmod whether the file may be written since (PAGER_WRITER_DBMOD).
	jrnl            writeJournal
	inJournal       map[uint32]bool
	cachemod, dbmod bool
	// page1Held is whether page 1 is referenced for the transaction
	// (BeginRead).
	page1Held bool
}

// Open opens the database file at path. The file is opened for reading and
// writing, and created if missing (as sqlite3 does); if it cannot be
// written it is opened read-only, and writes fail with ErrReadOnly. Nothing
// is read until a transaction begins (BeginRead).
func Open(path string) (*Pager, error) {
	// A file that is missing is created, so the path of a link to it is
	// known only after.
	p, err := OpenVFS(vfs.OS, path)
	if err != nil {
		return nil, err
	}
	if path, err = filepath.EvalSymlinks(path); err == nil {
		p.path, err = filepath.Abs(path)
	}
	if err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

// OpenVFS is Open through fs, with path as fs has it.
func OpenVFS(fs vfs.VFS, path string) (*Pager, error) {
	readOnly := false
	f, err := fs.Open(path, os.O_RDWR|os.O_CREATE)
	if err != nil {
		if f, err = fs.Open(path, os.O_RDONLY); err != nil {
			return nil, err
		}
		readOnly = true
	}
	return &Pager{fs: fs, f: f, path: path, readOnly: readOnly}, nil
}

// SetCacheSizeForTest makes the page cache hold n pages, as PRAGMA
// cache_size does. It is called before anything is read.
func (p *Pager) SetCacheSizeForTest(n int) { p.cacheSize = n }

// header is what the file header says of the pages. It is zero for an empty
// file, a valid database with no pages.
type header struct {
	pageSize, usableSize int
	nPages               uint32
}

// fileSize is unixFileSize: a file of one byte counts as empty, as sqlite3
// once made an empty database so on some file systems.
func fileSize(f vfs.File) (int64, error) {
	n, err := f.Size()
	if err != nil {
		return 0, ioError{err}
	}
	if n == 1 {
		return 0, nil
	}
	return n, nil
}

// readHeader reads and checks the file header.
func readHeader(f vfs.File) (header, error) {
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
	if _, err := readFull(f, h[:], 0); err != nil {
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
	if p.failed != nil {
		return nil, p.failed
	}
	if p.pc != nil {
		if e := p.pc.pages[pgno]; e != nil {
			return e.data, nil
		}
	}
	return p.FilePage(pgno)
}

// FilePage reads page pgno from the file, past the page cache.
func (p *Pager) FilePage(pgno uint32) ([]byte, error) {
	// A page past the end of the file, in part or whole, reads as zeros
	// there (readDbPage takes SQLITE_IOERR_SHORT_READ as success, the
	// unix VFS zeroing the rest).
	buf := make([]byte, p.pageSize)
	if _, err := readFull(p.f, buf, int64(pgno-1)*int64(p.pageSize)); err != nil {
		return nil, err
	}
	return buf, nil
}

// Close closes the file, which drops its lock. A write transaction still
// open is rolled back.
func (p *Pager) Close() error {
	_ = p.Rollback()
	return p.f.Close()
}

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
	if wal := p.path + "-wal"; err == nil && p.fs.Exists(wal) {
		if p.nPages > 0 {
			// Its pages are newer than the file's.
			err = errors.New("unsupported: reading a database with a WAL file")
		} else if rerr := p.fs.Remove(wal); rerr != nil {
			// A leftover (pagerOpenWalIfPresent).
			err = ioError{rerr}
		}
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
			if _, err := readFull(p.f, v[:], 24); err != nil {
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
