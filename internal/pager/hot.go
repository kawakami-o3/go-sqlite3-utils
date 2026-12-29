package pager

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/vfs"
)

// The rollback of a hot journal: one left by a writer that stopped partway
// through its transaction, with the file perhaps half written. Whoever
// takes the shared lock next puts the file back as it was
// (sqlite3PagerSharedLock).

// journalMagic starts every journal header (aJournalMagic).
var journalMagic = []byte{0xd9, 0xd5, 0x05, 0xf9, 0x20, 0xa1, 0x63, 0xd7}

const (
	maxPageSize   = 65536
	maxSectorSize = 0x10000 // MAX_SECTOR_SIZE
	maxPathname   = 512     // MAX_PATHNAME
)

// errJournalEnd is SQLITE_DONE from the functions that read the journal:
// nothing more in it is to be rolled back.
var errJournalEnd = errors.New("end of journal")

// recoverHot rolls back the hot journal if there is one. The lock is
// SHARED before and after.
func (p *Pager) recoverHot() error {
	hot, err := p.hasHotJournal()
	if err != nil || !hot {
		return err
	}
	if p.readOnly {
		return ErrReadOnly // SQLITE_READONLY_ROLLBACK
	}
	// Not by way of RESERVED: another connection that saw it would take
	// the journal for that of a live writer and read the file as it is.
	if err := p.lockTo(lockExclusive); err != nil {
		return err
	}
	name := p.path + "-journal"
	if p.fs.Exists(name) {
		j, err := p.fs.Open(name, os.O_RDWR|vfs.NoFollow)
		if err != nil {
			return errCantOpen
		}
		err = p.playback(j, name)
		j.Close()
		if err != nil {
			return err
		}
	}
	// Otherwise another connection rolled it back before the lock.
	return p.unlockTo(lockShared)
}

// hasHotJournal is hasHotJournal: there is a journal, no writer is alive to
// own it, and it does not start with a zero byte. The journal of an empty
// file is a leftover, and deleted.
func (p *Pager) hasHotJournal() (bool, error) {
	name := p.path + "-journal"
	if !p.fs.Exists(name) {
		return false, nil
	}
	if live, err := p.reservedElsewhere(); err != nil || live {
		return false, err
	}
	size, err := fileSize(p.f)
	if err != nil {
		return false, err
	}
	if size == 0 {
		if p.lockTo(lockReserved) == nil {
			_ = p.fs.Remove(name)
			return false, p.unlockTo(lockShared)
		}
		return false, nil
	}
	j, err := p.fs.Open(name, os.O_RDONLY|vfs.NoFollow)
	if err != nil {
		// Its writer may just have deleted it: looked at again under the
		// exclusive lock.
		return true, nil
	}
	defer j.Close()
	var first [1]byte
	if _, err := readFull(j, first[:], 0); err != nil {
		return false, err
	}
	return first[0] != 0, nil
}

// readFull reads b from offset off, and reports whether the file ended
// first (SQLITE_IOERR_SHORT_READ), leaving zeros.
func readFull(f vfs.File, b []byte, off int64) (short bool, err error) {
	n, err := f.ReadAt(b, off)
	if n == len(b) {
		return false, nil
	}
	if errors.Is(err, io.EOF) {
		clear(b[n:])
		return true, nil
	}
	return false, ioError{err}
}

// playbackJournal is a journal being played back: a hot one, or (live) that of
// the write transaction under way.
type playbackJournal struct {
	f      vfs.File
	size   int64
	off    int64 // Pager.journalOff
	sector int64
	// pageSize is the journal's, which wins over the file's until the
	// playback ends.
	pageSize int64
	cksum    uint32 // Pager.cksumInit
	dbSize   uint32

	live bool
	// Of a live journal: where its records stop being synced
	// (Pager.journalHdr), and whether the cached pages go back too.
	hdr    int64
	cached bool
	// Of a rollback to a savepoint: the pages done, which are not put back
	// again. The size of the database is then Pager.dbSize.
	savepoint bool
	done      map[uint32]bool
}

// playback is pager_playback of a hot journal, under the exclusive lock,
// with pagerSyncHotJournal before it and pager_end_transaction after: the
// file is put back, and the journal deleted.
func (p *Pager) playback(f vfs.File, name string) error {
	// The writer may not have synced it.
	if err := f.Sync(); err != nil {
		return ioError{err}
	}
	size, err := fileSize(f)
	if err != nil {
		return err
	}
	j := &playbackJournal{f: f, size: size, sector: 512}
	super, err := readSuperJournal(f, j.size)
	if err != nil {
		return err
	}
	// A transaction over several files is committed when its super-journal
	// is deleted: there is nothing to roll back then.
	if super == "" || p.fs.Exists(super) {
		if j.pageSize, err = p.headerPageSize(); err != nil {
			return err
		}
		if err := p.playbackRecords(j); err != nil {
			return err
		}
	} else {
		super = ""
	}
	if err := p.f.Sync(); err != nil {
		return ioError{err}
	}
	if err := p.fs.Remove(name); err != nil {
		return ioError{err}
	}
	if super != "" {
		return p.deleteSuper(super)
	}
	return nil
}

// headerPageSize is the page size of the file as sqlite3BtreeOpen finds it,
// for a journal that does not give its own (before sqlite3 3.5.8).
func (p *Pager) headerPageSize() (int64, error) {
	var h [headerSize]byte
	if _, err := readFull(p.f, h[:], 0); err != nil {
		return 0, err
	}
	n := int64(h[16])<<8 | int64(h[17])<<16
	if n < 512 || n > maxPageSize || n&(n-1) != 0 {
		n = defaultPageSize
	}
	return n, nil
}

// playbackRecords writes the pages of the journal back to the file, up to
// the first that is not whole: the writer syncs the journal before it
// changes the file, so what comes after was not needed.
func (p *Pager) playbackRecords(j *playbackJournal) error {
	for {
		if err := p.playbackSegment(j); err == errJournalEnd {
			return nil
		} else if err != nil {
			return err
		}
	}
}

// playbackSegment plays back a header and the records after it. It returns
// errJournalEnd at the end of the journal.
func (p *Pager) playbackSegment(j *playbackJournal) error {
	nRec, err := j.header()
	if err != nil {
		return err
	}
	if nRec == 0xffffffff {
		// Written without syncs: the rest of the journal is records.
		nRec = uint32((j.size - j.sector) / (j.pageSize + 8))
	}
	if nRec == 0 && j.live && j.hdr+j.sector == j.off {
		// The last header, not synced yet, does not say how many.
		nRec = uint32((j.size - j.off) / (j.pageSize + 8))
	}
	if j.off == j.sector && !j.savepoint && (!j.live || p.dbmod) {
		// The first header: the file goes back to its size.
		if err := p.truncateFile(int64(j.dbSize), j.pageSize); err != nil {
			return err
		}
	}
	for ; nRec > 0; nRec-- {
		if err := p.playbackPage(j); err != nil {
			return err
		}
	}
	return nil
}

// header is readJournalHdr: it reads the header at the next sector boundary
// and returns the number of records after it.
func (j *playbackJournal) header() (nRec uint32, err error) {
	first := j.off == 0
	j.off = (j.off + j.sector - 1) / j.sector * j.sector
	if j.off+j.sector > j.size {
		return 0, errJournalEnd
	}
	var h [28]byte
	if _, err := readFull(j.f, h[:], j.off); err != nil {
		return 0, err
	}
	if !(j.live && j.off == j.hdr) && !bytes.Equal(h[:8], journalMagic) {
		return 0, errJournalEnd
	}
	nRec = binary.BigEndian.Uint32(h[8:])
	j.cksum = binary.BigEndian.Uint32(h[12:])
	dbSize := binary.BigEndian.Uint32(h[16:])
	if first {
		sector := int64(binary.BigEndian.Uint32(h[20:]))
		pageSize := int64(binary.BigEndian.Uint32(h[24:]))
		if pageSize == 0 {
			pageSize = j.pageSize
		}
		if pageSize < 512 || sector < 32 || pageSize > maxPageSize || sector > maxSectorSize ||
			pageSize&(pageSize-1) != 0 || sector&(sector-1) != 0 {
			// The writer stopped before the header was synced.
			return 0, errJournalEnd
		}
		j.pageSize, j.sector, j.dbSize = pageSize, sector, dbSize
	}
	j.off += j.sector
	return nRec, nil
}

// playbackPage is pager_playback_one_page for the main journal. A live
// journal's page goes back to the file only if it may have been written
// there, and to the cache.
func (p *Pager) playbackPage(j *playbackJournal) error {
	rec := make([]byte, 4+j.pageSize+4)
	short, err := readFull(j.f, rec, j.off)
	if err != nil {
		return err
	}
	pgno := binary.BigEndian.Uint32(rec)
	data, sum := rec[4:4+j.pageSize], binary.BigEndian.Uint32(rec[4+j.pageSize:])
	if j.off+4+j.pageSize > j.size {
		return errJournalEnd
	}
	j.off += int64(len(rec))
	if pgno == 0 || int64(pgno) == int64(pendingByte)/j.pageSize+1 {
		return errJournalEnd
	}
	dbSize := j.dbSize
	if j.savepoint {
		dbSize = p.dbSize
	}
	if pgno > dbSize || j.done[pgno] {
		return nil
	}
	if j.savepoint {
		// Written in this transaction: not checked.
		j.done[pgno] = true
	} else if short || sum != pageChecksum(j.cksum, data) {
		return errJournalEnd
	}
	if !j.live || p.dbmod && j.off <= j.hdr {
		p.dbFileSize = max(p.dbFileSize, pgno)
		if _, err := p.f.WriteAt(data, int64(pgno-1)*j.pageSize); err != nil {
			return writeError(err)
		}
	}
	if !j.cached {
		return nil
	}
	if e := p.pc.lookup(pgno); e != nil {
		p.restoreCached(e, data)
	}
	return nil
}

// truncateFile makes the file n pages long (pager_truncate). A file that is
// short by less than a page is left so.
func (p *Pager) truncateFile(n, pageSize int64) error {
	have, err := fileSize(p.f)
	if err != nil {
		return err
	}
	switch want := n * pageSize; {
	case have > want:
		err = p.f.Truncate(want)
	case have+pageSize <= want:
		if _, err = p.f.WriteAt(make([]byte, pageSize), want-pageSize); err != nil {
			return writeError(err)
		}
	}
	if err != nil {
		return ioError{err}
	}
	return nil
}

// readSuperJournal returns the name of the super-journal at the end of a
// journal, or "" (readSuperJournal): the name, its length, its checksum and
// the magic.
func readSuperJournal(f vfs.File, size int64) (string, error) {
	if size < 16 {
		return "", nil
	}
	var end [16]byte
	if _, err := readFull(f, end[:], size-16); err != nil {
		return "", err
	}
	n := int64(binary.BigEndian.Uint32(end[:]))
	if n == 0 || n > maxPathname || n > size-16 || !bytes.Equal(end[8:], journalMagic) {
		return "", nil
	}
	name := make([]byte, n)
	if _, err := readFull(f, name, size-16-n); err != nil {
		return "", err
	}
	sum := binary.BigEndian.Uint32(end[4:])
	for _, c := range name {
		sum -= uint32(int8(c))
	}
	s, _, _ := strings.Cut(string(name), "\x00")
	if sum != 0 || !isSuperName(s) {
		return "", nil
	}
	return s, nil
}

// isSuperName is pagerIsSuperJrnlName: the name ends in -mj, six hex
// digits, 9 and two more. It keeps a crafted journal from having any other
// file deleted.
func isSuperName(s string) bool {
	if len(s) < 12 {
		return false
	}
	s = s[len(s)-12:]
	return s[:3] == "-mj" && s[9] == '9' && strings.Trim(s[3:], "0123456789abcdefABCDEF") == ""
}

// deleteSuper deletes a super-journal unless another of its journals, which
// it lists, is still there to be rolled back (pager_delsuper).
func (p *Pager) deleteSuper(super string) error {
	f, err := p.fs.Open(super, os.O_RDONLY|vfs.NoFollow)
	if err != nil {
		return errCantOpen
	}
	defer f.Close()
	n, err := fileSize(f)
	if err != nil {
		return err
	}
	list := make([]byte, n)
	if _, err := readFull(f, list, 0); err != nil {
		return err
	}
	seen := false
	for name := range strings.SplitSeq(strings.TrimSuffix(string(list), "\x00"), "\x00") {
		if name == p.path+"-journal" {
			seen = true
			continue
		}
		if !p.fs.Exists(name) {
			continue
		}
		child, err := p.fs.Open(name, os.O_RDONLY|vfs.NoFollow)
		if err != nil {
			return errCantOpen
		}
		size, err := fileSize(child)
		var its string
		if err == nil {
			its, err = readSuperJournal(child, size)
		}
		child.Close()
		if err != nil {
			return err
		}
		if its == super {
			return nil
		}
	}
	if !seen {
		return nil
	}
	if err := p.fs.Remove(super); err != nil {
		return ioError{err}
	}
	return nil
}
