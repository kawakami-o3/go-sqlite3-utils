package pager

// pcache keeps the book of sqlite3's page cache (pcache.c and pcache1.c of
// 3.54.1) for one connection: which pages are cached, how many references
// each has, the changed pages in the order sqlite3 keeps them, and the
// unchanged pages it may evict. The content of a cached page lives in its
// entry, and goes when the entry does. From the book follow the pages
// sqlite3 writes out early when the cache fills (pagerStress) and the
// counters sqlite3_db_status reports (SQLITE_DBSTATUS_CACHE_HIT,
// _MISS, _WRITE and _SPILL).
type pcache struct {
	pages map[uint32]*pgEntry
	// The changed pages (PCache.pDirty, the newest, to pDirtyTail), and
	// pSynced, the oldest of them not needing a journal sync as last seen.
	dirtyHead, dirtyTail, synced *pgEntry
	// The unchanged pages with no reference, which may be evicted
	// (PGroup.lru): lruHead was released last, lruTail is evicted first.
	lruHead, lruTail *pgEntry
	nRecyclable      int
	// nMax is the cache size in pages (numberOfCachePages), n90pct
	// nMax*9/10 (PCache1.n90pct).
	nMax, n90pct int
	stat         CacheStats
}

// Extra is the B-tree layer's object for a cached page (MemPage).
type Extra interface {
	// Reinit is xReiniter (pageReinit), called when a rollback has put
	// back the page's content: shared tells whether the page is in use.
	Reinit(shared bool)
}

// CacheStats are the counters of sqlite3PagerCacheStat.
type CacheStats struct {
	Hit, Miss, Write, Spill int
}

// pgEntry is a cached page (PgHdr with its PgHdr1).
type pgEntry struct {
	pgno uint32
	nRef int
	// data is the page's content (PgHdr.pData). A clean page's can differ
	// from the file's: DontWrite pages are made clean without being
	// written, and a rollback leaves the pages it did not journal as they
	// are. The buffer is not used again for another page.
	data []byte
	// extra is what the B-tree layer keeps with the page (PgHdr.pExtra),
	// nil in a new entry. It moves and goes with the entry.
	extra Extra
	// PGHDR_DIRTY (clean otherwise), PGHDR_NEED_SYNC, PGHDR_DONT_WRITE and
	// PGHDR_WRITEABLE.
	dirty, needSync, dontWrite, writeable bool
	// In the list of changed pages, dirtyPrev is the newer neighbour
	// (pDirtyPrev), dirtyNext the older (pDirtyNext).
	dirtyPrev, dirtyNext *pgEntry
	// In the LRU list, lruPrev is the more recent neighbour.
	lruPrev, lruNext *pgEntry
	inLRU            bool
}

// pcacheExtra is the extra space sqlite3's page cache counts per page:
// the pager's nExtra, ROUND8(sizeof(MemPage)) (sqlite3BtreeOpen passes
// sizeof(MemPage) to sqlite3PagerOpen), 136 bytes in a 64-bit build.
const pcacheExtra = 136

// newPcache is a cache for pages of pageSize bytes with the default cache
// size, SQLITE_DEFAULT_CACHE_SIZE -2000: nMax is 2000 KiB divided by the
// page size plus pcacheExtra (numberOfCachePages). Another nMax than 0
// is the size in pages.
func newPcache(pageSize, nMax int) *pcache {
	if nMax == 0 {
		nMax = 2000 * 1024 / (pageSize + pcacheExtra)
	}
	return &pcache{pages: map[uint32]*pgEntry{}, nMax: nMax, n90pct: nMax * 9 / 10}
}

// fetch is sqlite3PcacheFetch with sqlite3PcacheFetchStress and
// sqlite3PcacheFetchFinish: it returns the page with one more reference,
// and whether it is new to the cache. A new page that cannot be had
// without going over n90pct pinned pages first has a changed page written
// out (stress, pagerStress). When the file is locked it is not, and the
// cache grows past its size.
//
// pcache1FetchStage2 refuses a new page while there are changed pages
// (eCreate 1) and the pages not on the LRU list number mxPinned or
// n90pct; mxPinned is nMaxPage + 10 - nMinPage, nMax for the connection's
// own cache group (nMin is 10), so n90pct comes first. There is no memory
// pressure without a page-cache buffer or a soft heap limit.
func (pc *pcache) fetch(pgno uint32, stress func(*pgEntry) error) (*pgEntry, bool, error) {
	if e := pc.pages[pgno]; e != nil {
		if e.inLRU {
			pc.lruRemove(e) // pcache1PinPage
		}
		e.nRef++
		return e, false, nil
	}
	if pc.dirtyHead != nil && len(pc.pages)-pc.nRecyclable >= pc.n90pct {
		// sqlite3PcacheFetchStress: the cache holds more pages than
		// szSpill, 1 by default.
		if len(pc.pages) > 1 {
			e := pc.synced
			for e != nil && (e.nRef > 0 || e.needSync) {
				e = e.dirtyPrev
			}
			pc.synced = e
			if e == nil {
				for e = pc.dirtyTail; e != nil && e.nRef > 0; e = e.dirtyPrev {
				}
			}
			if e != nil {
				if err := stress(e); err != nil && err != ErrBusy {
					return nil, false, err
				}
			}
		}
	}
	// pcache1FetchStage2, step 4: recycle the least recently used
	// unchanged page when the cache is full.
	if pc.lruTail != nil && len(pc.pages)+1 >= pc.nMax {
		old := pc.lruTail
		pc.lruRemove(old)
		delete(pc.pages, old.pgno)
	}
	e := &pgEntry{pgno: pgno, nRef: 1}
	pc.pages[pgno] = e
	return e, true, nil
}

// lookup is sqlite3PcacheFetch with createFlag 0, then FetchFinish: the
// page with one more reference if it is cached.
func (pc *pcache) lookup(pgno uint32) *pgEntry {
	e := pc.pages[pgno]
	if e == nil {
		return nil
	}
	if e.inLRU {
		pc.lruRemove(e)
	}
	e.nRef++
	return e
}

// release is sqlite3PcacheRelease: a changed page goes to the front of the
// changed list when its last reference goes, an unchanged one to the LRU
// list (pcacheUnpin).
func (pc *pcache) release(e *pgEntry) {
	e.nRef--
	if e.nRef > 0 {
		return
	}
	if e.dirty {
		pc.dirtyRemove(e)
		pc.dirtyAdd(e)
	} else {
		pc.unpin(e)
	}
}

// unpin is pcache1Unpin: the page joins the LRU list, unless the cache
// holds more pages than nMax (nPurgeable > nMaxPage), which a new page
// taken after a spill with nothing to recycle makes it do; then the page
// is dropped.
func (pc *pcache) unpin(e *pgEntry) {
	if len(pc.pages) > pc.nMax {
		delete(pc.pages, e.pgno)
		return
	}
	e.inLRU = true
	e.lruPrev, e.lruNext = nil, pc.lruHead
	if pc.lruHead != nil {
		pc.lruHead.lruPrev = e
	} else {
		pc.lruTail = e
	}
	pc.lruHead = e
	pc.nRecyclable++
}

func (pc *pcache) lruRemove(e *pgEntry) {
	if e.lruPrev != nil {
		e.lruPrev.lruNext = e.lruNext
	} else {
		pc.lruHead = e.lruNext
	}
	if e.lruNext != nil {
		e.lruNext.lruPrev = e.lruPrev
	} else {
		pc.lruTail = e.lruPrev
	}
	e.lruPrev, e.lruNext, e.inLRU = nil, nil, false
	pc.nRecyclable--
}

// dirtyRemove and dirtyAdd are pcacheManageDirtyList with
// PCACHE_DIRTYLIST_REMOVE and _ADD; FRONT is both.
func (pc *pcache) dirtyRemove(e *pgEntry) {
	if pc.synced == e {
		pc.synced = e.dirtyPrev
	}
	if e.dirtyNext != nil {
		e.dirtyNext.dirtyPrev = e.dirtyPrev
	} else {
		pc.dirtyTail = e.dirtyPrev
	}
	if e.dirtyPrev != nil {
		e.dirtyPrev.dirtyNext = e.dirtyNext
	} else {
		pc.dirtyHead = e.dirtyNext
	}
	e.dirtyPrev, e.dirtyNext = nil, nil
}

// dirtyAdd puts the page at the front. pSynced is set to it when unset and
// the page needs no sync at that moment: pager_write calls MakeDirty
// before it sets PGHDR_NEED_SYNC.
func (pc *pcache) dirtyAdd(e *pgEntry) {
	e.dirtyPrev, e.dirtyNext = nil, pc.dirtyHead
	if pc.dirtyHead != nil {
		pc.dirtyHead.dirtyPrev = e
	} else {
		pc.dirtyTail = e
	}
	pc.dirtyHead = e
	if pc.synced == nil && !e.needSync {
		pc.synced = e
	}
}

// makeDirty is sqlite3PcacheMakeDirty.
func (pc *pcache) makeDirty(e *pgEntry) {
	e.dontWrite = false
	if !e.dirty {
		e.dirty = true
		pc.dirtyAdd(e)
	}
}

// makeClean is sqlite3PcacheMakeClean.
func (pc *pcache) makeClean(e *pgEntry) {
	pc.dirtyRemove(e)
	e.dirty, e.needSync, e.writeable = false, false, false
	if e.nRef == 0 {
		pc.unpin(e)
	}
}

// cleanAll is sqlite3PcacheCleanAll: the changed pages are made clean from
// the newest.
func (pc *pcache) cleanAll() {
	for pc.dirtyHead != nil {
		pc.makeClean(pc.dirtyHead)
	}
}

// clearSyncFlags is sqlite3PcacheClearSyncFlags.
func (pc *pcache) clearSyncFlags() {
	for e := pc.dirtyHead; e != nil; e = e.dirtyNext {
		e.needSync = false
	}
	pc.synced = pc.dirtyTail
}

// truncate is sqlite3PcacheTruncate: the pages after pgno are dropped,
// the changed ones made clean first (pcache1TruncateUnsafe drops them
// all). With pgno 0 a referenced page 1 stays, zeroed.
func (pc *pcache) truncate(pgno uint32) {
	for e := pc.dirtyHead; e != nil; {
		next := e.dirtyNext
		if e.pgno > pgno {
			pc.makeClean(e)
		}
		e = next
	}
	if e := pc.pages[1]; pgno == 0 && e != nil && e.nRef > 0 {
		clear(e.data)
		pgno = 1
	}
	for n, e := range pc.pages {
		if n > pgno {
			if e.inLRU {
				pc.lruRemove(e)
			}
			delete(pc.pages, n)
		}
	}
}

// move is sqlite3PcacheMove: the entry takes the page number newPgno,
// dropping any page cached there, and a changed page that needs a sync
// goes to the front of the changed list.
func (pc *pcache) move(e *pgEntry, newPgno uint32) {
	if o := pc.pages[newPgno]; o != nil && o != e {
		// sqlite3PcacheDrop of a page with no reference.
		if o.dirty {
			pc.dirtyRemove(o)
		}
		if o.inLRU {
			pc.lruRemove(o)
		}
		delete(pc.pages, newPgno)
	}
	if pc.pages[e.pgno] == e {
		delete(pc.pages, e.pgno)
	}
	e.pgno = newPgno
	pc.pages[newPgno] = e
	if e.dirty && e.needSync {
		pc.dirtyRemove(e)
		pc.dirtyAdd(e)
	}
}

// refs is sqlite3PcacheRefCount: the references to all pages.
func (pc *pcache) refs() int {
	n := 0
	for _, e := range pc.pages {
		n += e.nRef
	}
	return n
}

// pgFlags are the flags of a page that sqlite3PagerRekey sets.
type pgFlags struct{ dirty, needSync, dontWrite, writeable bool }

func (e *pgEntry) flags() pgFlags {
	return pgFlags{e.dirty, e.needSync, e.dontWrite, e.writeable}
}

// setFlags sets the flags of a page. Both pages of a Swap are changed, so
// the page stays in the changed list.
func (e *pgEntry) setFlags(f pgFlags) {
	e.needSync, e.dontWrite, e.writeable = f.needSync, f.dontWrite, f.writeable
}
