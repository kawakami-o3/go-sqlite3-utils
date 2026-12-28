package pager

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"sort"
)

// ErrReadOnly is returned when writing to a database opened read-only.
// The message matches sqlite3.
var ErrReadOnly = errors.New("attempt to write a readonly database")

// versionNumber is SQLITE_VERSION_NUMBER of the release whose files we
// write, stored at offset 96 of the header.
const versionNumber = 3054001

// pendingByte is the offset of the byte sqlite3 uses for locking
// (PENDING_BYTE); the page holding it is never used.
var pendingByte = 0x40000000

// SetPendingByteForTest changes PENDING_BYTE, as
// sqlite3_test_control(SQLITE_TESTCTRL_PENDING_BYTE) does, and returns a
// function that restores it. Only tests may call it.
func SetPendingByteForTest(v int) (restore func()) {
	old := pendingByte
	pendingByte = v
	return func() { pendingByte = old }
}

// defaultPageSize is the page size of a new database (SQLITE_DEFAULT_PAGE_SIZE).
const defaultPageSize = 4096

// InWrite reports whether a write transaction is open.
func (p *Pager) InWrite() bool { return p.writing }

// BeginWrite starts a write transaction. It refuses files that need what
// this package cannot do yet (a journal, WAL, autovacuum), and gives an
// empty database its first page, as sqlite3's newDatabase does.
func (p *Pager) BeginWrite() error {
	if p.writing {
		return nil
	}
	if p.readOnly {
		return ErrReadOnly
	}
	for _, suffix := range []string{"-journal", "-wal"} {
		if _, err := os.Stat(p.path + suffix); err == nil {
			return fmt.Errorf("unsupported: writing while %s%s exists", p.path, suffix)
		}
	}
	// A file whose size is not a multiple of the page size is read as
	// sqlite3 reads it (newPager rounds the page count up, Page reads the
	// missing part as zeros), but not written: sqlite3 grows and truncates
	// such a file at commit and rollback in ways that need the journal.
	// The refusal also keeps every page read while writing whole: the page
	// count is at most the file's pages, and pages past them are only
	// added through Allocate, as zeros without reading.
	st, err := p.f.Stat()
	if err != nil {
		return err
	}
	if st.Size() > 0 && p.pageSize > 0 && st.Size()%int64(p.pageSize) != 0 {
		return fmt.Errorf("unsupported: writing a file whose size, %d bytes, is not a multiple of the page size %d", st.Size(), p.pageSize)
	}
	if err := p.BeginRead(); err != nil {
		return err
	}
	p.origPages = 0
	if p.pageSize > 0 {
		p.origPages = uint32(st.Size() / int64(p.pageSize))
	}
	p.unjournaled = false
	p.inJournal, p.journal, p.dbmod = map[uint32]bool{}, nil, false
	p.saved = p.nPages
	p.dirty = map[uint32][]byte{}
	p.cache = map[uint32][]byte{}
	p.dontWrite = map[uint32]bool{}
	p.marked = false
	p.hasContent = map[uint32]bool{}
	p.writing = true
	if p.nPages == 0 {
		p.pageSize, p.usableSize = defaultPageSize, defaultPageSize
		p.nPages = 1
		d := make([]byte, p.pageSize)
		copy(d, magic)
		binary.BigEndian.PutUint16(d[16:], uint16(p.pageSize))
		d[18], d[19] = 1, 1
		d[21], d[22], d[23] = 64, 32, 32
		// zeroPage: an empty table leaf.
		d[100] = 0x0d
		binary.BigEndian.PutUint16(d[105:], uint16(p.usableSize))
		d[31] = 1
		p.dirty[1] = d
		// newDatabase writes page 1, held since BeginRead.
		return p.pagerWrite(1)
	}
	h, err := p.Page(1)
	if err != nil {
		p.Rollback()
		return err
	}
	switch {
	case h[18] == 2 || h[19] == 2:
		err = errors.New("unsupported: writing to a WAL database")
	case binary.BigEndian.Uint32(h[52:]) != 0:
		err = errors.New("unsupported: writing to an autovacuum database")
	case binary.BigEndian.Uint32(h[56:]) > 1:
		// Text is written as UTF-8 only.
		err = errors.New("unsupported: writing to a UTF-16 database")
	case h[18] > 2 || h[19] > 2:
		err = ErrReadOnly
	}
	if f := binary.BigEndian.Uint32(h[44:]); err == nil && f != 0 && f != 4 {
		err = fmt.Errorf("unsupported: writing to schema format %d", f)
	}
	// btreeBeginTrans: a page count in the header that is not the B-tree's
	// (an old writer, or one not kept current) is corrected now, so page 1
	// is written even if nothing else changes.
	if err == nil && binary.BigEndian.Uint32(h[28:]) != p.nPages {
		var d []byte
		if d, err = p.Writable(1); err == nil {
			binary.BigEndian.PutUint32(d[28:], p.nPages)
		}
	}
	if err != nil {
		p.Rollback()
	}
	return err
}

// Writable returns page pgno for writing. Changes are kept in memory until
// Commit.
func (p *Pager) Writable(pgno uint32) ([]byte, error) {
	if !p.writing {
		return nil, errors.New("pager: no write transaction")
	}
	if err := p.pagerWrite(pgno); err != nil {
		return nil, err
	}
	if d, ok := p.dirty[pgno]; ok {
		delete(p.dontWrite, pgno)
		return d, nil
	}
	// Page returns the cached buffer, so that a page read before it is
	// made writable is changed in place, as in sqlite3's page cache.
	d, err := p.Page(pgno)
	if err != nil {
		return nil, err
	}
	delete(p.cache, pgno)
	p.dirty[pgno] = d
	if err := p.checkSpill(); err != nil {
		return nil, err
	}
	return d, nil
}

// Allocate appends a page to the database, skipping the PENDING_BYTE
// page, and returns its number and its zeroed, writable buffer
// (allocateBtreePage when the freelist is empty: nPage++, and
// btreeGetUnusedPage with PAGER_GET_NOCONTENT). The caller holds a
// reference to the page, and writes the new page count to the header
// (offset 28).
func (p *Pager) Allocate() (uint32, []byte, error) {
	if !p.writing {
		return 0, nil, errors.New("pager: no write transaction")
	}
	pgno := p.nPages + 1
	if pgno == p.PendingPage() {
		pgno++
	}
	p.nPages = pgno
	d, err := p.WritableNoContent(pgno)
	return pgno, d, err
}

// PendingPage returns the number of the page holding the PENDING_BYTE,
// which is never used (PENDING_BYTE_PAGE).
func (p *Pager) PendingPage() uint32 { return uint32(pendingByte/p.pageSize) + 1 }

// WritableNoContent returns page pgno for writing with every byte zero,
// without reading it (sqlite3PagerGet with PAGER_GET_NOCONTENT, which
// zeroes the page even when it is cached, then sqlite3PagerWrite). The
// caller holds the reference the Get takes.
func (p *Pager) WritableNoContent(pgno uint32) ([]byte, error) {
	if !p.writing {
		return nil, errors.New("pager: no write transaction")
	}
	if pgno < 1 || pgno > p.nPages {
		return nil, fmt.Errorf("pager: page %d out of range (1..%d)", pgno, p.nPages)
	}
	if err := p.GetNoContent(pgno); err != nil {
		return nil, err
	}
	if err := p.pagerWrite(pgno); err != nil {
		return nil, err
	}
	d, ok := p.dirty[pgno]
	if !ok {
		if d, ok = p.cache[pgno]; ok {
			delete(p.cache, pgno)
		} else {
			d = make([]byte, p.pageSize)
		}
		if pgno <= p.origPages {
			p.unjournaled = true
		}
		p.dirty[pgno] = d
		if err := p.checkSpill(); err != nil {
			return nil, err
		}
	}
	delete(p.dontWrite, pgno)
	clear(d)
	return d, nil
}

// DontWrite keeps a changed page from being written at commit
// (sqlite3PagerDontWrite, for a page put on the freelist as a leaf). It
// does nothing to a page that has not been changed. Making the page
// writable again clears the mark.
//
// sqlite3 writes changed pages out early when its page cache fills
// (pagerStress). A marked page it spills is made clean without being
// written, and may then be evicted and read back from the file; a page
// spilled before it is marked is written. Either way the bytes can differ
// from a transaction without a spill, and this package does not model the
// page cache: a transaction that marks a page and changes as many pages as
// sqlite3 may spill at is refused (checkSpill).
func (p *Pager) DontWrite(pgno uint32) error {
	if e := p.cachebook().pages[pgno]; e != nil && e.dirty {
		e.dontWrite, e.writeable = true, false
	}
	if _, ok := p.dirty[pgno]; !ok {
		return nil
	}
	p.dontWrite[pgno] = true
	p.marked = true
	return p.checkSpill()
}

// RollbackMayDiffer reports whether rolling back the transaction may leave
// sqlite3's file different from before, so that the statement's own
// error should not be reported as if sqlite3 failed the same way. sqlite3
// does not journal a page up to the original page count taken without its
// content (PAGER_GET_NOCONTENT sets its pInJournal bit), so one written
// out early by a cache spill stays changed after rollback.
func (p *Pager) RollbackMayDiffer() bool {
	return p.writing && p.unjournaled && len(p.dirty) >= p.spillSafePages()
}

// checkSpill refuses a transaction that has marked a page with DontWrite
// once it changes spillSafePages pages. It is checked when a page is marked
// and each time a page is first changed.
func (p *Pager) checkSpill() error {
	if p.marked && len(p.dirty) >= p.spillSafePages() {
		return errors.New("unsupported: freeing a changed page in a transaction that changes more pages than sqlite3's page cache may hold")
	}
	return nil
}

// spillSafePages is a number of changed pages below which sqlite3 cannot
// have spilled any. sqlite3 spills only when pcache1 refuses a new page
// (sqlite3PcacheFetchStress after pcache1FetchStage2), which it does when
// the pages not on its LRU list, the changed pages and the unchanged pages
// referenced, reach n90pct, nMax*9/10. Its other two conditions do not
// come first: mxPinned is nMax for a connection's own cache group
// (THREADSAFE=1 gives each its own), and there is no memory pressure
// without a page-cache buffer or a soft heap limit. nMax is 2000 KiB
// divided by the page size plus pcacheExtra (numberOfCachePages with
// SQLITE_DEFAULT_CACHE_SIZE -2000); a 32-bit build has a smaller MemPage
// and a larger nMax, so the bound is still safe there.
//
// The unchanged pages referenced are bounded as the paths of at most two
// cursors of the writing statement (it reads one table and writes
// another), page 1 and one sibling, taken here as 12 pages, which covers
// trees five levels deep; and the pages the cursors of other statements
// running on the connection hold (SetPinned). The bound also assumes that
// this package changes at least the pages sqlite3 makes writable: both
// make pages writable at the same places of the B-tree code, except in
// features this package refuses (TestSpillBound checks it at the edge).
func (p *Pager) spillSafePages() int {
	nMax := 2000 * 1024 / (p.pageSize + pcacheExtra)
	return nMax*9/10 - 12 - p.pinned
}

// SetPinned records, for the write transaction about to begin or going
// on, that the cursors of other statements hold n pages, which stay in
// sqlite3's page cache (spillSafePages).
func (p *Pager) SetPinned(n int) { p.pinned = n }

// SetHasContent records that page pgno was freed in this transaction, so
// its content must be read if it is reused (btreeSetHasContent).
func (p *Pager) SetHasContent(pgno uint32) { p.hasContent[pgno] = true }

// HasContent reports whether page pgno was freed in this transaction
// (btreeGetHasContent).
func (p *Pager) HasContent(pgno uint32) bool { return p.hasContent[pgno] }

// Swap exchanges the buffers of two changed pages, keeping the marks with
// the page numbers: the three sqlite3PagerRekey calls of balance_nonroot.
// Their temporary number is the PENDING_BYTE page, which is never cached,
// so nothing else moves.
func (p *Pager) Swap(a, b uint32) error {
	da, okA := p.dirty[a]
	db, okB := p.dirty[b]
	if !okA || !okB {
		return fmt.Errorf("pager: swapping pages %d and %d that are not being written", a, b)
	}
	p.dirty[a], p.dirty[b] = db, da
	// The book: sqlite3PagerRekey(A, temp, fgB), (B, a, fgA), (A, b, fgB).
	// The entries go with the buffers; the flags stay with the numbers.
	pc := p.cachebook()
	ea, eb := pc.pages[a], pc.pages[b]
	if ea == nil || eb == nil {
		return fmt.Errorf("pager: swapping pages %d and %d that are not cached", a, b)
	}
	fa, fb := ea.flags(), eb.flags()
	ea.setFlags(fb)
	pc.move(ea, p.PendingPage())
	eb.setFlags(fa)
	pc.move(eb, a)
	ea.setFlags(fb)
	pc.move(ea, b)
	return nil
}

// Commit writes the changed pages, after updating the header as
// pager_write_changecounter does. With no changes it writes nothing.
func (p *Pager) Commit() error {
	if !p.writing {
		return nil
	}
	defer p.end()
	if len(p.dirty) == 0 {
		return nil
	}
	// pager_incr_changecounter takes page 1 and writes it.
	if _, err := p.Get(1); err != nil {
		return err
	}
	h, err := p.Writable(1)
	p.Unref(1)
	if err != nil {
		return err
	}
	pc := p.pc
	for _, e := range pc.pages {
		if e.dirty && !e.dontWrite && e.pgno <= p.nPages {
			pc.stat.Write++
		}
	}
	counter := binary.BigEndian.Uint32(h[24:]) + 1
	binary.BigEndian.PutUint32(h[24:], counter)
	binary.BigEndian.PutUint32(h[28:], p.nPages)
	binary.BigEndian.PutUint32(h[92:], counter)
	binary.BigEndian.PutUint32(h[96:], versionNumber)
	pgnos := make([]uint32, 0, len(p.dirty))
	for n := range p.dirty {
		pgnos = append(pgnos, n)
	}
	sort.Slice(pgnos, func(i, j int) bool { return pgnos[i] < pgnos[j] })
	for _, n := range pgnos {
		if p.dontWrite[n] {
			continue
		}
		if _, err := p.f.WriteAt(p.dirty[n], int64(n-1)*int64(p.pageSize)); err != nil {
			return err
		}
	}
	// pager_truncate: when the last page was not written (it went on the
	// freelist), write a zeroed page in its place so that the file has
	// nPage pages. The PENDING_BYTE page is never written.
	nNew := p.nPages
	if nNew == p.PendingPage() {
		// Allocate skips the PENDING_BYTE page, so the count is that page
		// only for a file written with another PENDING_BYTE, which already
		// has that many pages: nothing is written below. sqlite3 does the
		// same (sqlite3PagerCommitPhaseOne).
		nNew--
	}
	st, err := p.f.Stat()
	if err != nil {
		return err
	}
	if newSize := int64(nNew) * int64(p.pageSize); st.Size()+int64(p.pageSize) <= newSize {
		if _, err := p.f.WriteAt(make([]byte, p.pageSize), newSize-int64(p.pageSize)); err != nil {
			return err
		}
	}
	p.saved = p.nPages
	copy(p.dbFileVers[:], h[24:40])
	// pager_end_transaction.
	pc.cleanAll()
	pc.truncate(p.nPages)
	return nil
}

// Rollback discards the changes of the write transaction.
func (p *Pager) Rollback() {
	if !p.writing {
		return
	}
	p.nPages = p.saved
	if len(p.dirty) > 0 {
		// pager_playback: each journaled page that is cached gets its
		// content back (pager_playback_one_page), then
		// pager_end_transaction.
		pc := p.cachebook()
		for _, pgno := range p.journal {
			if e := pc.lookup(pgno); e != nil {
				pc.release(e)
			}
		}
		pc.cleanAll()
		pc.truncate(p.nPages)
	}
	if p.nPages == 0 {
		p.pageSize, p.usableSize = 0, 0
	}
	p.end()
	// sqlite3BtreeRollback takes page 1 again to see the page count.
	if p.nPages > 0 {
		if _, err := p.Get(1); err == nil {
			p.Unref(1)
		}
	}
}

func (p *Pager) end() {
	p.pinned = 0
	p.inJournal, p.journal, p.dbmod = nil, nil, false
	p.dirty = nil
	p.cache = nil
	p.dontWrite = nil
	p.hasContent = nil
	p.writing = false
}
