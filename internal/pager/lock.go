package pager

import (
	"errors"
	"syscall"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/vfs"
)

// The locks of sqlite3's unix VFS (os_unix.c, unixLock), so that this
// package and sqlite3 keep out of each other's way on the same file. They
// are byte ranges at PENDING_BYTE, in a page that is never used.
//
// They are taken as open file description locks, where sqlite3 takes POSIX
// ones. The two conflict with each other as two POSIX locks do, but an open
// file description lock belongs to the open file, not to the process: two
// connections of one process conflict too, and closing the file elsewhere
// in the process does not drop the lock. sqlite3 keeps a table of the
// inodes it has open (unixInodeInfo) to get the first, and cannot get the
// second for a file opened outside it.

// lockLevel is how much of the file is locked (NO_LOCK and up).
type lockLevel int

const (
	lockNone lockLevel = iota
	lockShared
	lockReserved
	// lockPending keeps new readers out while waiting for the ones there are
	// to finish. It is only reached when lockExclusive cannot be.
	lockPending
	lockExclusive
)

const sharedSize = 510 // SHARED_SIZE

func reservedByte() int64 { return int64(pendingByte) + 1 }
func sharedFirst() int64  { return int64(pendingByte) + 2 }

// ErrBusy is returned when another connection holds a lock that keeps this
// one out (SQLITE_BUSY). The message matches sqlite3.
var ErrBusy = errors.New("database is locked")

// ErrFull is SQLITE_FULL. The message matches sqlite3.
var ErrFull = errors.New("database or disk is full")

var (
	errPerm     = errors.New("access permission denied")
	errCantOpen = errors.New("unable to open database file")
	errNoLocks  = errors.New("unsupported: a file or system without open file description locks")
)

// ioError is SQLITE_IOERR: sqlite3's message, around the cause.
type ioError struct{ err error }

func (e ioError) Error() string { return "disk I/O error" }
func (e ioError) Unwrap() error { return e.err }

// IsIOError reports whether err is SQLITE_IOERR.
func IsIOError(err error) bool {
	_, ok := errors.AsType[ioError](err)
	return ok
}

// lockError maps the error of a lock call (sqliteErrorFromPosixError).
func lockError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, vfs.ErrNoLocks), errors.Is(err, syscall.EINVAL), errors.Is(err, syscall.ENOTSUP):
		return errNoLocks
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EAGAIN), errors.Is(err, syscall.ETIMEDOUT),
		errors.Is(err, syscall.EBUSY), errors.Is(err, syscall.EINTR), errors.Is(err, syscall.ENOLCK):
		return ErrBusy
	case errors.Is(err, syscall.EPERM):
		return errPerm
	}
	return ioError{err}
}

// lockTo raises the lock to level (unixLock). A write to the database goes
// from SHARED to RESERVED, then by way of PENDING to EXCLUSIVE; only the
// rollback of a hot journal goes from SHARED to EXCLUSIVE. When it fails,
// the lock is as it was, or PENDING.
func (p *Pager) lockTo(level lockLevel) error {
	if p.lock >= level {
		return nil
	}
	var err error
	switch level {
	case lockShared:
		// A writer waiting for the readers to finish holds PENDING, which
		// keeps new ones out.
		if err = p.f.Lock(vfs.ReadLock, int64(pendingByte), 1); err != nil {
			break
		}
		err = p.f.Lock(vfs.ReadLock, sharedFirst(), sharedSize)
		if uerr := p.f.Lock(vfs.Unlock, int64(pendingByte), 1); err == nil && uerr != nil {
			err = ioError{uerr}
		}
		if err != nil {
			_ = p.f.Lock(vfs.Unlock, 0, 0)
		}
	case lockReserved:
		err = p.f.Lock(vfs.WriteLock, reservedByte(), 1)
	case lockExclusive:
		if p.lock == lockReserved {
			if err = p.f.Lock(vfs.WriteLock, int64(pendingByte), 1); err != nil {
				break
			}
			p.lock = lockPending
		}
		err = p.f.Lock(vfs.WriteLock, sharedFirst(), sharedSize)
	}
	if err != nil {
		return lockError(err)
	}
	p.lock = level
	return nil
}

// unlockTo lowers the lock to SHARED or none (posixUnlock).
func (p *Pager) unlockTo(level lockLevel) error {
	if p.lock <= level {
		return nil
	}
	if level == lockNone {
		p.lock = lockNone
		if err := p.f.Lock(vfs.Unlock, 0, 0); err != nil {
			return ioError{err}
		}
		return nil
	}
	if err := p.f.Lock(vfs.ReadLock, sharedFirst(), sharedSize); err != nil {
		return ioError{err}
	}
	if err := p.f.Lock(vfs.Unlock, int64(pendingByte), 2); err != nil {
		return ioError{err}
	}
	p.lock = level
	return nil
}

// reservedElsewhere reports whether another connection holds RESERVED
// (unixCheckReservedLock).
func (p *Pager) reservedElsewhere() (bool, error) {
	held, err := p.f.TestLock(reservedByte(), 1)
	if err != nil {
		if errors.Is(lockError(err), errNoLocks) {
			return false, errNoLocks
		}
		return false, ioError{err}
	}
	return held, nil
}
