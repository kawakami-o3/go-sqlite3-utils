package pager

import (
	"errors"
	"fmt"
)

// The page references of sqlite3's pager. A page is read through Get and
// given back through Unref, at the places sqlite3 calls sqlite3PagerGet
// and sqlite3PagerUnref, so that the book of the page cache (pcache) is
// sqlite3's: which pages are cached, which are referenced, and in which
// order the changed ones were last released.

// errCorrupt is SQLITE_CORRUPT from the pager.
var errCorrupt = errors.New("database disk image is malformed")

// cache returns the book of the page cache, made for the page size.
func (p *Pager) cachebook() *pcache {
	if p.pc == nil {
		size := p.pageSize
		if size == 0 {
			size = defaultPageSize
		}
		p.pc = newPcache(size, p.cacheSize)
	}
	return p.pc
}

// Get returns page pgno with one more reference (sqlite3PagerGet). A page
// past the end of the database reads as zeros and is not a cache miss
// (getPageNormal with dbSize < pgno).
func (p *Pager) Get(pgno uint32) ([]byte, error) {
	return p.get(pgno, false)
}

// GetNoContent is Get with PAGER_GET_NOCONTENT: the page is not read, and
// a page up to the original page count counts as journaled. It is zeroed
// even when it is cached.
func (p *Pager) GetNoContent(pgno uint32) error {
	_, err := p.get(pgno, true)
	return err
}

func (p *Pager) get(pgno uint32, noContent bool) ([]byte, error) {
	if pgno == 0 {
		return nil, errCorrupt
	}
	if p.failed != nil {
		return nil, p.failed
	}
	pc := p.cachebook()
	e, isNew, err := pc.fetch(pgno, p.stress)
	if err != nil {
		return nil, err
	}
	if !isNew && !noContent {
		pc.stat.Hit++
		return e.data, nil
	}
	if isNew && p.pageSize > 0 && pgno == p.PendingPage() {
		// sqlite3PcacheDrop of the new page.
		delete(pc.pages, pgno)
		return nil, errCorrupt
	}
	size := p.nPages
	if p.writing {
		size = p.dbSize
	}
	if noContent || pgno > size {
		if noContent && p.writing && pgno <= p.origPages && !p.inJournal[pgno] {
			p.inJournal[pgno] = true
			p.noRecord[pgno] = true
		}
		if noContent && p.writing {
			p.inSavepoints(pgno)
		}
		if isNew {
			n := p.pageSize
			if n == 0 {
				n = defaultPageSize
			}
			e.data = make([]byte, n)
		} else {
			clear(e.data)
		}
		return e.data, nil
	}
	pc.stat.Miss++
	d, err := p.FilePage(pgno)
	if err != nil {
		delete(pc.pages, pgno) // sqlite3PcacheDrop
		return nil, err
	}
	e.data = d
	if pgno == 1 {
		copy(p.dbFileVers[:], d[24:40])
	}
	return d, nil
}

// Lookup returns page pgno with one more reference if it is in the page
// cache (sqlite3PagerLookup).
func (p *Pager) Lookup(pgno uint32) ([]byte, bool) {
	e := p.cachebook().lookup(pgno)
	if e == nil {
		return nil, false
	}
	return e.data, true
}

// Ref adds a reference to a referenced page (sqlite3PagerRef).
func (p *Pager) Ref(pgno uint32) {
	if e := p.cachebook().pages[pgno]; e != nil && e.nRef > 0 {
		e.nRef++
		return
	}
	panic(fmt.Sprintf("pager: Ref of page %d with no reference", pgno))
}

// Unref gives back a reference (sqlite3PagerUnref).
func (p *Pager) Unref(pgno uint32) {
	pc := p.cachebook()
	e := pc.pages[pgno]
	if e == nil || e.nRef == 0 {
		panic(fmt.Sprintf("pager: Unref of page %d with no reference", pgno))
	}
	pc.release(e)
}

// Refcount is the number of references to page pgno
// (sqlite3PagerPageRefcount).
func (p *Pager) Refcount(pgno uint32) int {
	if e := p.cachebook().pages[pgno]; e != nil {
		return e.nRef
	}
	return 0
}

// Extra returns what SetExtra attached to a referenced page
// (sqlite3PagerGetExtra), nil if the page has come into the cache since.
func (p *Pager) Extra(pgno uint32) Extra {
	if e := p.cachebook().pages[pgno]; e != nil {
		return e.extra
	}
	return nil
}

// SetExtra attaches x to a referenced page.
func (p *Pager) SetExtra(pgno uint32, x Extra) {
	e := p.cachebook().pages[pgno]
	if e == nil || e.nRef == 0 {
		panic(fmt.Sprintf("pager: SetExtra of page %d with no reference", pgno))
	}
	e.extra = x
}

// CacheStats returns the counters of the page cache since the last call,
// and sets them to zero (sqlite3_db_status with resetFlag).
func (p *Pager) CacheStats() CacheStats {
	pc := p.cachebook()
	s := pc.stat
	pc.stat = CacheStats{}
	return s
}

// stress is pagerStress: the page is written out early and made clean.
// The journal is synced first when the page needs it or nothing has been
// written to the file yet (PAGER_WRITER_CACHEMOD), which clears every
// page's PGHDR_NEED_SYNC. A page marked DontWrite, or past the end of the
// database, is made clean without being written (pager_write_pagelist): the
// file keeps what it had. Page 1 is never written here: the transaction
// holds it (BeginRead). It fails with ErrBusy, and the page stays changed,
// while another connection reads the file.
func (p *Pager) stress(e *pgEntry) error {
	if p.noSpill {
		return nil
	}
	pc := p.pc
	pc.stat.Spill++
	if e.needSync || !p.dbmod {
		if err := p.syncJournal(true); err != nil {
			return p.fail(err)
		}
	}
	if !e.dontWrite && e.pgno <= p.dbSize {
		if err := p.keepLost(e.pgno); err != nil {
			return p.fail(err)
		}
		if err := p.writePage(e.pgno, e.data); err != nil {
			return p.fail(err)
		}
	}
	pc.makeClean(e)
	return nil
}

// referenced returns the entry of a page the caller holds.
func (p *Pager) referenced(pgno uint32) (*pgEntry, error) {
	e := p.cachebook().pages[pgno]
	if e == nil || e.nRef == 0 {
		return nil, fmt.Errorf("pager: page %d written without a reference", pgno)
	}
	return e, nil
}

// pagerWrite is sqlite3PagerWrite: nothing for a page already writable,
// otherwise pager_write. It returns the page's buffer, to change in place.
func (p *Pager) pagerWrite(pgno uint32) ([]byte, error) {
	e, err := p.referenced(pgno)
	if err != nil {
		return nil, err
	}
	if e.writeable && pgno <= p.dbSize {
		return e.data, p.subjournal(e)
	}
	if p.failed != nil {
		return nil, p.failed
	}
	if !p.cachemod {
		if err := p.openJournal(); err != nil {
			return nil, err
		}
	}
	p.pc.makeDirty(e)
	if !p.inJournal[pgno] {
		if pgno <= p.origPages {
			e.needSync = true
			if err := p.journalPage(pgno, e.data); err != nil {
				return nil, err
			}
			p.inJournal[pgno] = true
			p.inSavepoints(pgno)
		} else if !p.dbmod {
			e.needSync = true
		}
	}
	e.writeable = true
	if err := p.subjournal(e); err != nil {
		return nil, err
	}
	p.dbSize = max(p.dbSize, pgno)
	return e.data, nil
}

// BeginRead begins a read transaction unless one is open: it takes the
// shared lock, and page 1 with it, as lockBtree does (BtShared.pPage1). It
// fails with ErrBusy while another connection writes the file. An empty
// file's page 1 is past the end of the database and reads as zeros.
func (p *Pager) BeginRead() error {
	if p.page1Held {
		return nil
	}
	if err := p.begin(); err != nil {
		return err
	}
	if _, err := p.Get(1); err != nil {
		_ = p.unlockTo(lockNone)
		return err
	}
	p.page1Held = true
	return nil
}

// DirectReadOk is sqlite3PagerDirectReadOk on a file of the unix VFS
// (SQLITE_IOCAP_SUBPAGE_READ) without WAL: no page is changed.
func (p *Pager) DirectReadOk() bool { return p.pc == nil || p.pc.dirtyHead == nil }

// InRead reports whether a read or write transaction holds page 1.
func (p *Pager) InRead() bool { return p.page1Held }

// EndRead gives back page 1 and the lock when the transaction has ended and
// no cursor is open (unlockBtreeIfUnused).
func (p *Pager) EndRead() {
	if p.page1Held && !p.writing {
		p.page1Held = false
		if p.failed != nil {
			// pager_unlock: what is cached is not known to be good.
			p.pc, p.failed = nil, nil
		} else {
			p.Unref(1)
		}
		_ = p.unlockTo(lockNone)
	}
}
