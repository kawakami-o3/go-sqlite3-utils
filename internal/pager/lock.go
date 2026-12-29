package pager

import (
	"errors"
	"syscall"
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
	lockExclusive
)

const sharedSize = 510 // SHARED_SIZE

func reservedByte() int64 { return int64(pendingByte) + 1 }
func sharedFirst() int64  { return int64(pendingByte) + 2 }

// ErrBusy is returned when another connection holds a lock that keeps this
// one out (SQLITE_BUSY). The message matches sqlite3.
var ErrBusy = errors.New("database is locked")

var (
	errPerm     = errors.New("access permission denied")
	errCantOpen = errors.New("unable to open database file")
	errNoLocks  = errors.New("unsupported: a file or system without open file description locks")
)

// ioError is SQLITE_IOERR: sqlite3's message, around the cause.
type ioError struct{ err error }

func (e ioError) Error() string { return "disk I/O error" }
func (e ioError) Unwrap() error { return e.err }

// lockError maps the error of a lock call (sqliteErrorFromPosixError).
func lockError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errNoLocks), errors.Is(err, syscall.EINVAL), errors.Is(err, syscall.ENOTSUP):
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
// from SHARED to RESERVED; only the rollback of a hot journal goes from
// SHARED to EXCLUSIVE. When it fails, the lock is as it was.
func (p *Pager) lockTo(level lockLevel) error {
	if p.lock >= level {
		return nil
	}
	var err error
	switch level {
	case lockShared:
		// A writer waiting for the readers to finish holds PENDING, which
		// keeps new ones out.
		if err = setLock(p.f, readLock, int64(pendingByte), 1); err != nil {
			break
		}
		err = setLock(p.f, readLock, sharedFirst(), sharedSize)
		if uerr := setLock(p.f, unlock, int64(pendingByte), 1); err == nil && uerr != nil {
			err = ioError{uerr}
		}
		if err != nil {
			_ = setLock(p.f, unlock, 0, 0)
		}
	case lockReserved:
		err = setLock(p.f, writeLock, reservedByte(), 1)
	case lockExclusive:
		err = setLock(p.f, writeLock, sharedFirst(), sharedSize)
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
		if err := setLock(p.f, unlock, 0, 0); err != nil {
			return ioError{err}
		}
		return nil
	}
	if err := setLock(p.f, readLock, sharedFirst(), sharedSize); err != nil {
		return ioError{err}
	}
	if err := setLock(p.f, unlock, int64(pendingByte), 2); err != nil {
		return ioError{err}
	}
	p.lock = level
	return nil
}

// reservedElsewhere reports whether another connection holds RESERVED
// (unixCheckReservedLock).
func (p *Pager) reservedElsewhere() (bool, error) {
	held, err := testLock(p.f, reservedByte(), 1)
	if err != nil {
		if errors.Is(lockError(err), errNoLocks) {
			return false, errNoLocks
		}
		return false, ioError{err}
	}
	return held, nil
}
