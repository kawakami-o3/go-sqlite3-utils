package pager

import (
	"encoding/binary"
	"errors"
	"io"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/vfs"
)

// The savepoints of a write transaction (PagerSavepoint), of SAVEPOINT and
// of statements that may fail partway. To roll back to one, the pages
// changed since are put back from the journal, for those that went into it
// since, and from the sub-journal, for those that were in it already.

type savepoint struct {
	// offset is where the journal's records after the savepoint begin,
	// and hdrOffset where they end at the next header, 0 if there is none.
	offset, hdrOffset int64
	orig              uint32          // Pager.dbSize when it was opened
	in                map[uint32]bool // the pages kept since (pInSavepoint)
	subRec            int             // the records of the sub-journal before it
	// truncate is bTruncateOnRelease: no older savepoint needs the records
	// after subRec.
	truncate bool
}

// subJournal is the sub-journal: the pages as they were, each after its
// number. It is in memory until it grows past stmtSpill, and in a temporary
// file from then on (memjournal.c). It is not needed after a crash.
type subJournal struct {
	mem  []byte
	f    vfs.File
	nRec int // Pager.nSubRec
}

// stmtSpill is SQLITE_STMTJRNL_SPILL.
const stmtSpill = 64 * 1024

func (s *subJournal) writeAt(fs vfs.VFS, b []byte, off int64) error {
	if s.f == nil && off+int64(len(b)) <= stmtSpill {
		s.mem = append(s.mem[:off], b...)
		return nil
	}
	if s.f == nil {
		f, err := fs.CreateTemp()
		if err != nil {
			if errors.Is(err, vfs.ErrNoTempDir) {
				return ioError{err}
			}
			return errCantOpen
		}
		if _, err := f.WriteAt(s.mem[:off], 0); err != nil {
			f.Close()
			return writeError(err)
		}
		s.f, s.mem = f, nil
	}
	if _, err := s.f.WriteAt(b, off); err != nil {
		return writeError(err)
	}
	return nil
}

func (s *subJournal) readAt(b []byte, off int64) error {
	if s.f == nil {
		copy(b, s.mem[off:])
		return nil
	}
	short, err := readFull(s.f, b, off)
	if err == nil && short {
		err = ioError{io.ErrUnexpectedEOF}
	}
	return err
}

func (s *subJournal) close() {
	if s.f != nil {
		s.f.Close()
	}
	*s = subJournal{}
}

// OpenSavepoint opens savepoints until there are n
// (sqlite3PagerOpenSavepoint).
func (p *Pager) OpenSavepoint(n int) {
	for len(p.savepoints) < n && p.writing {
		off := p.jrnl.off
		if off == 0 {
			off = sectorSize
		}
		p.savepoints = append(p.savepoints, &savepoint{
			offset: off, orig: p.dbSize, in: map[uint32]bool{}, subRec: p.sub.nRec, truncate: true,
		})
	}
}

// ReleaseSavepoint forgets savepoint i and those after it, keeping the
// changes (sqlite3BtreeSavepoint with SAVEPOINT_RELEASE). The first is 0.
func (p *Pager) ReleaseSavepoint(i int) error {
	if !p.writing {
		return nil
	}
	if p.failed != nil {
		return p.failed
	}
	if i < len(p.savepoints) {
		if s := p.savepoints[i]; s.truncate {
			p.sub.nRec = s.subRec
		}
		p.savepoints = p.savepoints[:i]
	}
	return p.resetPageCount()
}

// RollbackSavepoint undoes the changes since savepoint i, which stays open
// (sqlite3BtreeSavepoint with SAVEPOINT_ROLLBACK). With i -1 it undoes all
// the transaction did, and the transaction goes on. The cursors have saved
// their positions.
func (p *Pager) RollbackSavepoint(i int) error {
	if !p.writing {
		return nil
	}
	if p.failed != nil {
		return p.failed
	}
	if i < len(p.savepoints) {
		p.savepoints = p.savepoints[:i+1]
		if p.jrnl.f != nil {
			var s *savepoint
			if i >= 0 {
				s = p.savepoints[i]
			}
			if err := p.playbackSavepoint(s); err != nil {
				return err
			}
		}
	}
	if i < 0 && p.saved == 0 { // BTS_INITIALLY_EMPTY
		p.nPages = 0
	}
	return p.resetPageCount()
}

// resetPageCount is newDatabase and btreeSetNPage after a savepoint.
func (p *Pager) resetPageCount() error {
	if err := p.newDatabase(); err != nil {
		return err
	}
	h, err := p.Page(1)
	if err != nil {
		return err
	}
	if p.nPages = binary.BigEndian.Uint32(h[28:]); p.nPages == 0 {
		p.nPages = p.dbSize
	}
	return nil
}

// playbackSavepoint is pagerPlaybackSavepoint. Without a savepoint, the
// whole journal is played back.
func (p *Pager) playbackSavepoint(s *savepoint) error {
	j := &playbackJournal{
		f: p.jrnl.f, size: p.jrnl.off, sector: sectorSize, pageSize: int64(p.pageSize),
		live: true, hdr: p.jrnl.hdr, cached: true, savepoint: true, done: map[uint32]bool{},
	}
	p.dbSize = p.origPages
	if s != nil {
		p.dbSize = s.orig
		end := s.hdrOffset
		if end == 0 {
			end = j.size
		}
		for j.off = s.offset; j.off < end; {
			if err := p.playbackPage(j); err != nil {
				return err
			}
		}
	}
	for j.off < j.size {
		if err := p.playbackSegment(j); err == errJournalEnd {
			break
		} else if err != nil {
			return err
		}
	}
	if s == nil {
		return nil
	}
	rec := make([]byte, 4+p.pageSize)
	for i := s.subRec; i < p.sub.nRec; i++ {
		if err := p.sub.readAt(rec, int64(i)*int64(len(rec))); err != nil {
			return err
		}
		if err := p.playbackSub(binary.BigEndian.Uint32(rec), rec[4:], j.done); err != nil {
			return err
		}
	}
	return nil
}

// playbackSub is pager_playback_one_page for the sub-journal.
func (p *Pager) playbackSub(pgno uint32, data []byte, done map[uint32]bool) error {
	if pgno > p.dbSize || done[pgno] {
		return nil
	}
	done[pgno] = true
	e := p.pc.lookup(pgno)
	if p.dbmod && (e == nil || !e.needSync) {
		if err := p.restorePage(pgno, data); err != nil {
			if e != nil {
				p.pc.release(e)
			}
			return err
		}
	} else if e == nil {
		// The page left the cache without being written, as a free page
		// (DontWrite). It is needed again, so it goes back to the cache;
		// writing another out to make room would need the journal synced.
		p.noSpill = true
		err := p.GetNoContent(pgno)
		p.noSpill = false
		if err != nil {
			return err
		}
		e = p.pc.pages[pgno]
		p.pc.makeDirty(e)
	}
	if e != nil {
		p.restoreCached(e, data)
	}
	return nil
}

// restorePage writes a page back to the file.
func (p *Pager) restorePage(pgno uint32, data []byte) error {
	if err := p.keepLost(pgno); err != nil {
		return err
	}
	if _, err := p.f.WriteAt(data, int64(pgno-1)*int64(p.pageSize)); err != nil {
		return writeError(err)
	}
	p.dbFileSize = max(p.dbFileSize, pgno)
	return nil
}

// restoreCached puts the content of a cached page back, and gives back the
// caller's reference.
func (p *Pager) restoreCached(e *pgEntry, data []byte) {
	copy(e.data, data)
	if e.extra != nil {
		e.extra.Reinit(e.nRef > 1)
	}
	if e.pgno == 1 {
		copy(p.dbFileVers[:], data[24:40])
	}
	p.pc.release(e)
}

// keepLost keeps what the file has in a page that counts as journaled but
// is not in the journal, before the page is written (Abandon).
func (p *Pager) keepLost(pgno uint32) error {
	if !p.noRecord[pgno] || p.lost[pgno] != nil {
		return nil
	}
	d, err := p.FilePage(pgno)
	if err == nil {
		p.lost[pgno] = d
	}
	return err
}

// subjournal writes the page to the sub-journal as it is, before it is
// changed, if a savepoint needs it (subjournalPageIfRequired).
func (p *Pager) subjournal(e *pgEntry) error {
	need := false
	for _, s := range p.savepoints {
		if need {
			s.truncate = false
		} else {
			need = s.orig >= e.pgno && !s.in[e.pgno]
		}
	}
	if !need {
		return nil
	}
	rec := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(e.data)), e.pgno)
	rec = append(rec, e.data...)
	if err := p.sub.writeAt(p.fs, rec, int64(p.sub.nRec)*int64(len(rec))); err != nil {
		return err
	}
	p.sub.nRec++
	p.inSavepoints(e.pgno)
	return nil
}

// inSavepoints is addToSavepointBitvecs.
func (p *Pager) inSavepoints(pgno uint32) {
	for _, s := range p.savepoints {
		if pgno <= s.orig {
			s.in[pgno] = true
		}
	}
}
