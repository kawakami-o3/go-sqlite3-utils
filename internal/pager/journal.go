package pager

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io/fs"
	"math/rand/v2"
	"syscall"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/vfs"
)

// The rollback journal of a write transaction, as sqlite3 writes it with
// journal_mode DELETE and synchronous FULL. A page goes into the journal as
// it was before it is changed, and the journal is synced before the file is
// written, so that whoever finds the journal after a crash can put the file
// back (hot.go). Deleting the journal commits.

// sectorSize is Pager.sectorSize on a file of the unix VFS, which has
// SQLITE_IOCAP_POWERSAFE_OVERWRITE: the size of a journal header.
const sectorSize = 512

// writeJournal is the journal of the write transaction under way. In the
// file, headers start at multiples of sectorSize, each followed by its
// records.
type writeJournal struct {
	f   vfs.File // nil until a page is made writable
	off int64    // Pager.journalOff: the end of what is written
	// hdr is Pager.journalHdr: the last header, or off once the journal is
	// synced with no header after. The records before it are synced.
	hdr       int64
	nRec      uint32 // records since the last header
	cksum     uint32 // Pager.cksumInit
	dirSynced bool
}

// openJournal is pager_open_journal: it makes the journal, for the first
// page made writable.
func (p *Pager) openJournal() error {
	// A journal beside a file that has been moved away would be taken for
	// that of another file, or never found.
	if p.dbSize > 0 && p.f.Moved(p.path) {
		return ErrReadOnly // SQLITE_READONLY_DBMOVED
	}
	f, err := p.fs.CreateJournal(p.path+"-journal", p.path)
	switch {
	case errors.Is(err, fs.ErrPermission):
		return ErrReadOnly // SQLITE_READONLY_DIRECTORY
	case err != nil:
		return errCantOpen
	}
	p.jrnl = writeJournal{f: f}
	if err := p.writeJournalHeader(); err != nil {
		return err
	}
	p.cachemod = true
	return nil
}

func nextSector(off int64) int64 { return (off + sectorSize - 1) / sectorSize * sectorSize }

// writeJournalHeader is writeJournalHdr. The magic and the number of
// records are left zero until the records are synced (syncJournal).
func (p *Pager) writeJournalHeader() error {
	j := &p.jrnl
	for _, s := range p.savepoints {
		if s.hdrOffset == 0 {
			s.hdrOffset = j.off
		}
	}
	j.off = nextSector(j.off)
	j.hdr, j.nRec, j.cksum = j.off, 0, rand.Uint32()
	h := make([]byte, sectorSize)
	binary.BigEndian.PutUint32(h[12:], j.cksum)
	binary.BigEndian.PutUint32(h[16:], p.origPages)
	binary.BigEndian.PutUint32(h[20:], sectorSize)
	binary.BigEndian.PutUint32(h[24:], uint32(p.pageSize))
	if _, err := j.f.WriteAt(h, j.off); err != nil {
		return writeError(err)
	}
	j.off += sectorSize
	return nil
}

// journalPage adds page pgno to the journal, with its content before the
// change (pagerAddPageToRollbackJournal).
func (p *Pager) journalPage(pgno uint32, data []byte) error {
	j := &p.jrnl
	rec := make([]byte, 0, len(data)+8)
	rec = binary.BigEndian.AppendUint32(rec, pgno)
	rec = append(rec, data...)
	rec = binary.BigEndian.AppendUint32(rec, pageChecksum(j.cksum, data))
	if _, err := j.f.WriteAt(rec, j.off); err != nil {
		return writeError(err)
	}
	j.off += int64(len(rec))
	j.nRec++
	return nil
}

// pageChecksum is pager_cksum: init plus every 200th byte from the end.
func pageChecksum(init uint32, data []byte) uint32 {
	for i := len(data) - 200; i > 0; i -= 200 {
		init += uint32(data[i])
	}
	return init
}

// syncJournal is syncJournal: after it, the file may be written. It takes
// the exclusive lock, makes the records durable, then the header that says
// how many there are. With newHeader, more records will follow.
func (p *Pager) syncJournal(newHeader bool) error {
	if err := p.lockTo(lockExclusive); err != nil {
		return err
	}
	j := &p.jrnl
	// A journal left by a program with journal_mode PERSIST can be longer
	// than this one, and have a header where the next one here would be:
	// it is spoiled, or its old records would be rolled back after ours.
	next := nextSector(j.off)
	var m [8]byte
	if _, err := readFull(j.f, m[:], next); err != nil {
		return err
	}
	if bytes.Equal(m[:], journalMagic) {
		if _, err := j.f.WriteAt([]byte{0}, next); err != nil {
			return writeError(err)
		}
	}
	if err := j.f.Sync(); err != nil {
		return ioError{err}
	}
	if !j.dirSynced {
		p.fs.SyncDir(p.path)
		j.dirSynced = true
	}
	h := binary.BigEndian.AppendUint32(bytes.Clone(journalMagic), j.nRec)
	if _, err := j.f.WriteAt(h, j.hdr); err != nil {
		return writeError(err)
	}
	if err := j.f.Sync(); err != nil {
		return ioError{err}
	}
	j.hdr = j.off
	if newHeader {
		if err := p.writeJournalHeader(); err != nil {
			return err
		}
	}
	p.pc.clearSyncFlags()
	p.dbmod = true
	return nil
}

// writePage writes a page to the file (pager_write_pagelist).
func (p *Pager) writePage(pgno uint32, d []byte) error {
	if _, err := p.f.WriteAt(d, int64(pgno-1)*int64(p.pageSize)); err != nil {
		return writeError(err)
	}
	p.pc.stat.Write++
	p.dbFileSize = max(p.dbFileSize, pgno)
	return nil
}

// endTransaction is pager_end_transaction: the journal is deleted, which
// commits if the file was written, and the lock lowered to SHARED. A commit
// also cuts off the pages written early and then rolled back to a savepoint.
func (p *Pager) endTransaction(commit bool) error {
	var err error
	p.savepoints = nil
	p.sub.close()
	if p.jrnl.f != nil {
		p.jrnl.f.Close()
		p.jrnl.f = nil
		if rerr := p.fs.Remove(p.path + "-journal"); rerr != nil {
			err = ioError{rerr}
		}
	}
	if err == nil && p.pc != nil {
		p.pc.cleanAll()
		p.pc.truncate(p.dbSize)
	}
	if err == nil && commit && p.dbFileSize > p.dbSize {
		err = p.truncateFile(int64(p.dbSize), int64(p.pageSize))
	}
	if uerr := p.unlockTo(lockShared); err == nil {
		err = uerr
	}
	return err
}

// playbackLive undoes the write transaction from its journal
// (pager_playback, not hot). With exact, the file ends with the content and
// the size it had before; the cache is not touched.
func (p *Pager) playbackLive(exact bool) error {
	size, err := fileSize(p.jrnl.f)
	if err != nil {
		return err
	}
	j := &playbackJournal{
		f: p.jrnl.f, size: size, sector: sectorSize, pageSize: int64(p.pageSize),
		live: true, hdr: p.jrnl.hdr, cached: !exact,
	}
	if err := p.playbackRecords(j); err != nil {
		return err
	}
	if exact && p.dbmod {
		for pgno, d := range p.lost {
			if _, err := p.f.WriteAt(d, int64(pgno-1)*int64(p.pageSize)); err != nil {
				return writeError(err)
			}
		}
		if err := p.f.Truncate(p.origBytes); err != nil {
			return ioError{err}
		}
	}
	p.dbSize = p.origPages
	if p.dbmod {
		if err := p.f.Sync(); err != nil {
			return ioError{err}
		}
	}
	return p.endTransaction(false)
}

// writeError maps the error of a write (unixWrite).
func writeError(err error) error {
	if errors.Is(err, syscall.ENOSPC) {
		return ErrFull
	}
	return ioError{err}
}

// fail is pager_error: after an error of the disk, what the cache and the
// file hold is not known, so every use of the pager fails with it until the
// transaction is over (PAGER_ERROR). The journal then stays, for the next
// transaction to roll back.
func (p *Pager) fail(err error) error {
	if IsIOError(err) || err == ErrFull {
		p.failed = err
	}
	return err
}
