package pager

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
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
	p.dbSize = p.origPages
	p.inJournal, p.spilled = map[uint32]bool{}, map[uint32][]byte{}
	p.saved = p.nPages
	p.hasContent = map[uint32]bool{}
	p.writing = true
	if p.nPages == 0 {
		p.pageSize, p.usableSize = defaultPageSize, defaultPageSize
		p.nPages = 1
		// newDatabase writes page 1, held since BeginRead.
		d, err := p.pagerWrite(1)
		if err != nil {
			p.Rollback()
			return err
		}
		copy(d, magic)
		binary.BigEndian.PutUint16(d[16:], uint16(p.pageSize))
		d[18], d[19] = 1, 1
		d[21], d[22], d[23] = 64, 32, 32
		// zeroPage: an empty table leaf.
		d[100] = 0x0d
		binary.BigEndian.PutUint16(d[105:], uint16(p.usableSize))
		d[31] = 1
		return nil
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

// OpenSavepoint opens the savepoint of a statement's journal
// (sqlite3PagerOpenSavepoint), until the write transaction ends. There is
// no journal to go with it: sqlite3 rolls back to the savepoint only when
// the statement's failure leaves the transaction open, which takes a BEGIN
// or another statement that writes. The savepoint shows in the file all
// the same, as DontWrite does nothing under it.
func (p *Pager) OpenSavepoint() { p.savepoint = p.writing }

// Writable returns page pgno, which the caller holds, for writing: its
// buffer in the page cache, changed in place. Changes reach the file at
// Commit.
func (p *Pager) Writable(pgno uint32) ([]byte, error) {
	if !p.writing {
		return nil, errors.New("pager: no write transaction")
	}
	return p.pagerWrite(pgno)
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
	return p.pagerWrite(pgno)
}

// DontWrite keeps a changed page from being written, early or at commit
// (sqlite3PagerDontWrite, for a page put on the freelist as a leaf): the
// file keeps what it had, which is the page as it was when the cache
// spilled it if it did (stress). It does nothing to a page that is not
// changed, and nothing at all under a savepoint. Making the page writable
// again clears the mark.
func (p *Pager) DontWrite(pgno uint32) {
	if p.savepoint {
		return
	}
	if e := p.cachebook().pages[pgno]; e != nil && e.dirty {
		e.dontWrite, e.writeable = true, false
	}
}

// SetHasContent records that page pgno was freed in this transaction, so
// its content must be read if it is reused (btreeSetHasContent).
func (p *Pager) SetHasContent(pgno uint32) { p.hasContent[pgno] = true }

// HasContent reports whether page pgno was freed in this transaction
// (btreeGetHasContent).
func (p *Pager) HasContent(pgno uint32) bool { return p.hasContent[pgno] }

// Swap exchanges the numbers of two changed pages, keeping the marks with
// the numbers: the three sqlite3PagerRekey calls of balance_nonroot.
// Their temporary number is the PENDING_BYTE page, which is never cached,
// so nothing else moves.
func (p *Pager) Swap(a, b uint32) error {
	// sqlite3PagerRekey(A, temp, fgB), (B, a, fgA), (A, b, fgB). The
	// content goes with the entries; the flags stay with the numbers.
	pc := p.cachebook()
	ea, eb := pc.pages[a], pc.pages[b]
	if ea == nil || eb == nil || !ea.dirty || !eb.dirty {
		return fmt.Errorf("pager: swapping pages %d and %d that are not being written", a, b)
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

// Commit writes the pages written out early and the changed pages, after
// updating the header as pager_write_changecounter does. When no page was
// made writable it writes nothing.
func (p *Pager) Commit() error {
	if !p.writing {
		return nil
	}
	defer p.end()
	if !p.cachemod {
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
	counter := binary.BigEndian.Uint32(h[24:]) + 1
	binary.BigEndian.PutUint32(h[24:], counter)
	binary.BigEndian.PutUint32(h[28:], p.nPages)
	binary.BigEndian.PutUint32(h[92:], counter)
	binary.BigEndian.PutUint32(h[96:], versionNumber)
	// pager_write_pagelist, over what was written early.
	pc := p.pc
	for e := pc.dirtyHead; e != nil; e = e.dirtyNext {
		if !e.dontWrite && e.pgno <= p.dbSize {
			pc.stat.Write++
			p.spilled[e.pgno] = e.data
		}
	}
	for _, n := range p.spilledPages() {
		if err := p.writeFile(n, p.spilled[n]); err != nil {
			return err
		}
	}
	// pager_truncate: when the last page was not written (it went on the
	// freelist), write a zeroed page in its place so that the file has
	// nPage pages. The PENDING_BYTE page is never written.
	nNew := p.dbSize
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
	pc.truncate(p.dbSize)
	return nil
}

// spilledPages lists the pages of spilled in order.
func (p *Pager) spilledPages() []uint32 {
	pgnos := make([]uint32, 0, len(p.spilled))
	for n := range p.spilled {
		pgnos = append(pgnos, n)
	}
	slices.Sort(pgnos)
	return pgnos
}

// writeFile writes page pgno of the file.
func (p *Pager) writeFile(pgno uint32, d []byte) error {
	_, err := p.f.WriteAt(d, int64(pgno-1)*int64(p.pageSize))
	return err
}

// Rollback undoes the write transaction as sqlite3 does, playing back the
// journal (pager_playback). A page taken without its content
// (GetNoContent) is not in the journal: one written out early stays changed
// in the file, and one still cached stays changed in the cache.
func (p *Pager) Rollback() error {
	if !p.writing {
		return nil
	}
	var err error
	if p.cachemod {
		pc := p.cachebook()
		for i, r := range p.journal {
			// pager_playback_one_page: a record synced before the file
			// was written goes back to the file, and any to the cache.
			if p.dbmod && i < p.syncedTo {
				p.spilled[r.pgno] = r.data
			}
			if e := pc.lookup(r.pgno); e != nil {
				copy(e.data, r.data)
				if e.extra != nil {
					e.extra.Reinit(e.nRef > 1)
				}
				if r.pgno == 1 {
					copy(p.dbFileVers[:], r.data[24:40])
				}
				pc.release(e)
			}
		}
		// The file is cut back to its size before, which it still has.
		for _, n := range p.spilledPages() {
			if n > p.origPages {
				break
			}
			if err = p.restoreFile(n, p.spilled[n]); err != nil {
				break
			}
		}
		// pager_end_transaction.
		pc.cleanAll()
		pc.truncate(p.origPages)
	}
	p.endRollback()
	return err
}

// restoreFile writes page pgno where the file differs from d: after the
// playback, only pages the journal did not hold do.
func (p *Pager) restoreFile(pgno uint32, d []byte) error {
	old := make([]byte, p.pageSize)
	if _, err := p.f.ReadAt(old, int64(pgno-1)*int64(p.pageSize)); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if bytes.Equal(old, d) {
		return nil
	}
	return p.writeFile(pgno, d)
}

// Abandon ends the write transaction leaving the file as it was before it,
// for a statement this package stops where sqlite3 goes on: there is no
// rollback of sqlite3's to follow. The page cache is emptied but for the
// pages still referenced (page 1, which the read transaction holds), read
// again.
func (p *Pager) Abandon() error {
	if !p.writing {
		return nil
	}
	p.spilled = nil
	pc := p.cachebook()
	pc.cleanAll()
	var err error
	for pgno, e := range pc.pages {
		switch {
		case e.nRef == 0:
			pc.lruRemove(e)
			delete(pc.pages, pgno)
		case pgno > p.origPages:
			clear(e.data)
		default:
			d, rerr := p.FilePage(pgno)
			if rerr != nil {
				err = rerr
				continue
			}
			copy(e.data, d)
			if e.extra != nil {
				e.extra.Reinit(true)
			}
			if pgno == 1 {
				copy(p.dbFileVers[:], d[24:40])
			}
		}
	}
	p.endRollback()
	return err
}

// endRollback goes back to the page count before the transaction and ends
// it.
func (p *Pager) endRollback() {
	p.nPages = p.saved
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
	p.inJournal, p.journal, p.syncedTo = nil, nil, 0
	p.cachemod, p.dbmod = false, false
	p.spilled = nil
	p.hasContent = nil
	p.writing, p.savepoint = false, false
}
