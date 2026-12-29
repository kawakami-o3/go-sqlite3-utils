package pager

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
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

// ReadOnly reports whether the file could only be opened for reading.
func (p *Pager) ReadOnly() bool { return p.readOnly }

// InWrite reports whether a write transaction is open.
func (p *Pager) InWrite() bool { return p.writing }

// BeginWrite starts a write transaction, inside a read transaction
// (BeginRead): it takes the lock that keeps other writers out, and fails
// with ErrBusy if one is there. It refuses files that need what this
// package cannot do yet (WAL, autovacuum), and gives an empty database its
// first page. With exclusive, it also keeps readers out. The lock it got
// before it fails with ErrBusy stays until EndRead.
func (p *Pager) BeginWrite(exclusive bool) error {
	if p.writing {
		return nil
	}
	if p.readOnly {
		return ErrReadOnly
	}
	if !p.page1Held {
		return errors.New("pager: a write transaction outside a read transaction")
	}
	var h []byte
	if p.nPages > 0 {
		var err error
		if h, err = p.Page(1); err != nil {
			return err
		}
		if h[18] > 2 || h[19] > 2 {
			return ErrReadOnly
		}
	}
	if err := p.lockTo(lockReserved); err != nil {
		return err
	}
	if exclusive {
		if err := p.lockTo(lockExclusive); err != nil {
			return err
		}
	}
	size, err := fileSize(p.f)
	if err != nil {
		_ = p.unlockTo(lockShared)
		return err
	}
	p.origBytes = size
	p.origPages = 0
	if p.pageSize > 0 {
		// pagerPagecount: a last partial page is a page.
		p.origPages = uint32((size + int64(p.pageSize) - 1) / int64(p.pageSize))
	}
	p.dbSize, p.dbFileSize = p.origPages, p.origPages
	p.inJournal, p.noRecord, p.lost = map[uint32]bool{}, map[uint32]bool{}, map[uint32][]byte{}
	p.saved = p.nPages
	p.hasContent = map[uint32]bool{}
	p.writing = true
	if p.nPages == 0 {
		p.pageSize, p.usableSize = defaultPageSize, defaultPageSize
		if err := p.newDatabase(); err != nil {
			_ = p.Rollback()
			return err
		}
		return nil
	}
	switch {
	case h[18] == 2 || h[19] == 2:
		err = errors.New("unsupported: writing to a WAL database")
	case binary.BigEndian.Uint32(h[52:]) != 0:
		err = errors.New("unsupported: writing to an autovacuum database")
	case binary.BigEndian.Uint32(h[56:]) > 1:
		// Text is written as UTF-8 only.
		err = errors.New("unsupported: writing to a UTF-16 database")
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
		_ = p.Rollback()
	}
	return err
}

// newDatabase makes page 1 of a database without pages, an empty table
// (newDatabase). The transaction holds the page. After a rollback to a
// savepoint it has the content it had.
func (p *Pager) newDatabase() error {
	if p.nPages > 0 {
		return nil
	}
	d, err := p.pagerWrite(1)
	if err != nil {
		return err
	}
	copy(d, magic)
	binary.BigEndian.PutUint16(d[16:], uint16(p.pageSize))
	d[18], d[19], d[20] = 1, 1, 0
	d[21], d[22], d[23] = 64, 32, 32
	clear(d[24:100])
	d[31] = 1
	// zeroPage: a table leaf.
	d[100] = 0x0d
	clear(d[101:108])
	binary.BigEndian.PutUint16(d[105:], uint16(p.usableSize))
	if x := p.pc.pages[1].extra; x != nil {
		x.Reinit(true)
	}
	p.nPages = 1
	return nil
}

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
	if len(p.savepoints) > 0 {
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

// Commit writes the changed pages to the file, after updating the header as
// pager_write_changecounter does, and deletes the journal. When no page was
// made writable it writes nothing, but still fails with ErrBusy while
// another connection reads the file, as vdbeCommit does. When it fails, the
// transaction is still open: after ErrBusy it can be committed again, and
// after another error the caller rolls back.
func (p *Pager) Commit() error {
	if !p.writing {
		return nil
	}
	if p.failed != nil {
		return p.failed
	}
	if err := p.lockTo(lockExclusive); err != nil {
		return err
	}
	if p.cachemod {
		if err := p.commitPages(); err != nil {
			return err
		}
	}
	// sqlite3PagerCommitPhaseTwo.
	if err := p.endTransaction(true); err != nil {
		return p.fail(err)
	}
	p.saved = p.nPages
	p.end()
	return nil
}

// commitPages is sqlite3PagerCommitPhaseOne: after it the file is as the
// transaction leaves it, and durable, but the journal can still undo it.
func (p *Pager) commitPages() error {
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
	if err := p.syncJournal(false); err != nil {
		return err
	}
	// pager_write_pagelist, in the order of the pages.
	pc := p.pc
	var list []*pgEntry
	for e := pc.dirtyHead; e != nil; e = e.dirtyNext {
		if !e.dontWrite && e.pgno <= p.dbSize {
			list = append(list, e)
		}
	}
	slices.SortFunc(list, func(a, b *pgEntry) int { return cmp.Compare(a.pgno, b.pgno) })
	for _, e := range list {
		if err := p.writePage(e.pgno, e.data); err != nil {
			return err
		}
	}
	copy(p.dbFileVers[:], h[24:40])
	pc.cleanAll()
	// When the last page was not written (it went on the freelist), a
	// zeroed page is written in its place so that the file has dbSize
	// pages. The PENDING_BYTE page is never written.
	if p.dbSize > p.dbFileSize {
		n := p.dbSize
		if n == p.PendingPage() {
			// Allocate skips the PENDING_BYTE page, so the count is that
			// page only for a file written with another PENDING_BYTE.
			n--
		}
		if err := p.truncateFile(int64(n), int64(p.pageSize)); err != nil {
			return err
		}
	}
	if err := p.f.Sync(); err != nil {
		return ioError{err}
	}
	return nil
}

// Rollback undoes the write transaction as sqlite3 does, playing back the
// journal (pager_playback). A page taken without its content
// (GetNoContent) is not in the journal: one written out early stays changed
// in the file, and one still cached stays changed in the cache.
func (p *Pager) Rollback() error {
	if !p.writing {
		return nil
	}
	err := p.failed
	switch {
	case err != nil:
		// The journal stays, for the next transaction to roll back.
		if p.jrnl.f != nil {
			p.jrnl.f.Close()
		}
	case p.cachemod:
		err = p.fail(p.playbackLive(false))
	default:
		err = p.fail(p.endTransaction(false))
	}
	p.endRollback()
	return err
}

// Abandon ends the write transaction leaving the file as it was before it,
// for a statement this package stops where sqlite3 goes on: there is no
// rollback of sqlite3's to follow. The page cache is emptied but for the
// pages still referenced (page 1, which the read transaction holds), read
// again.
func (p *Pager) Abandon() error {
	if !p.writing || !p.cachemod || p.failed != nil {
		return p.Rollback()
	}
	pc := p.pc
	err := p.fail(p.playbackLive(true))
	if err != nil {
		p.endRollback()
		return err
	}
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
	p.jrnl = writeJournal{}
	p.inJournal, p.noRecord, p.lost = nil, nil, nil
	p.cachemod, p.dbmod = false, false
	p.hasContent = nil
	p.savepoints = nil
	p.sub.close()
	p.writing = false
}
