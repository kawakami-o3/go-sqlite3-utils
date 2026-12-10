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
const pendingByte = 0x40000000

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
	p.saved = p.nPages
	p.dirty = map[uint32][]byte{}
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
	if d, ok := p.dirty[pgno]; ok {
		return d, nil
	}
	d, err := p.Page(pgno)
	if err != nil {
		return nil, err
	}
	p.dirty[pgno] = d
	return d, nil
}

// Allocate appends a zeroed page to the database and returns its number.
func (p *Pager) Allocate() (uint32, error) {
	if !p.writing {
		return 0, errors.New("pager: no write transaction")
	}
	// sqlite3 takes a page off the freelist before growing the file.
	h, err := p.Writable(1)
	if err != nil {
		return 0, err
	}
	if binary.BigEndian.Uint32(h[36:]) != 0 {
		return 0, errors.New("unsupported: allocating with pages on the freelist")
	}
	pgno := p.nPages + 1
	if pgno == uint32(pendingByte/p.pageSize)+1 {
		return 0, errors.New("unsupported: allocating past the PENDING_BYTE page")
	}
	p.nPages = pgno
	p.dirty[pgno] = make([]byte, p.pageSize)
	return pgno, nil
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
	h, err := p.Writable(1)
	if err != nil {
		return err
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
		if _, err := p.f.WriteAt(p.dirty[n], int64(n-1)*int64(p.pageSize)); err != nil {
			return err
		}
	}
	p.saved = p.nPages
	return nil
}

// Rollback discards the changes of the write transaction.
func (p *Pager) Rollback() {
	if !p.writing {
		return
	}
	p.nPages = p.saved
	if p.nPages == 0 {
		p.pageSize, p.usableSize = 0, 0
	}
	p.end()
}

func (p *Pager) end() {
	p.dirty = nil
	p.writing = false
}
