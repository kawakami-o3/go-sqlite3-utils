// Package vfs is the file operations the pager needs, so that tests can put
// something else in place of the operating system: sqlite3's VFS, as far as
// it is used here.
package vfs

import (
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"syscall"
)

// VFS opens and deletes files.
type VFS interface {
	// Open opens a file with the flags of os.OpenFile.
	Open(name string, flag int) (File, error)
	// CreateJournal opens the journal of the database db for reading and
	// writing, creating it with the permissions of db.
	CreateJournal(name, db string) (File, error)
	// CreateTemp opens a new file that goes away when it is closed or the
	// program ends.
	CreateTemp() (File, error)
	Remove(name string) error
	// Exists is unixAccess with SQLITE_ACCESS_EXISTS: an empty file does
	// not count.
	Exists(name string) bool
	// SyncDir makes the creation of a file in the directory of name
	// durable. It is best effort, as not every system can.
	SyncDir(name string)
}

// LockType is a kind of lock on a range of bytes.
type LockType int

const (
	Unlock LockType = iota
	ReadLock
	WriteLock
)

// File is an open file.
type File interface {
	io.ReaderAt
	io.WriterAt
	io.Closer
	Truncate(size int64) error
	Size() (int64, error)
	// Sync makes what was written durable, as far as sqlite3 does by
	// default: on macOS, fsync leaves it in the cache of the disk.
	Sync() error
	// Moved reports whether the file is no longer the one at path name
	// (fileHasMoved).
	Moved(name string) bool
	// Lock locks or unlocks n bytes from start, all of them when n is 0,
	// without waiting. Each open file has its own locks.
	Lock(typ LockType, start, n int64) error
	// TestLock reports whether a lock of another open file would keep this
	// one from locking the bytes for writing.
	TestLock(start, n int64) (bool, error)
}

// ErrNoLocks is returned by Lock where the system lacks open file
// description locks.
var ErrNoLocks = errors.New("no open file description locks")

// ErrNoTempDir is returned by CreateTemp when no directory for temporary
// files can be written.
var ErrNoTempDir = errors.New("no directory for temporary files")

// OS is the operating system's files.
var OS VFS = osVFS{}

type osVFS struct{}

type osFile struct{ *os.File }

func (osVFS) Open(name string, flag int) (File, error) {
	f, err := os.OpenFile(name, flag, 0o644)
	if err != nil {
		return nil, err
	}
	return osFile{f}, nil
}

// CreateJournal is unixOpen for SQLITE_OPEN_MAIN_JOURNAL, with
// findCreateFileMode.
func (osVFS) CreateJournal(name, db string) (File, error) {
	st, err := os.Stat(db)
	if err != nil {
		return nil, err
	}
	mode := st.Mode().Perm()
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|NoFollow, mode)
	if err != nil {
		if _, serr := os.Lstat(name); errors.Is(err, syscall.EACCES) && serr != nil {
			return nil, err
		}
		// One that cannot be written fails when it is.
		ro, rerr := os.OpenFile(name, os.O_RDONLY|NoFollow, 0)
		if rerr != nil {
			return nil, &os.PathError{Op: "open", Path: name, Err: errCannotOpen}
		}
		return osFile{ro}, nil
	}
	if jst, err := f.Stat(); err == nil && jst.Size() == 0 && jst.Mode().Perm() != mode {
		_ = f.Chmod(mode) // the umask took some away
	}
	chownLike(f, st)
	return osFile{f}, nil
}

// errCannotOpen is the error of CreateJournal for a file that is there but
// cannot be opened.
var errCannotOpen = errors.New("cannot open")

// CreateTemp is unixOpen without a name (unixGetTempname): the file is
// deleted as soon as it is open.
func (osVFS) CreateTemp() (File, error) {
	dir, err := tempDir()
	if err != nil {
		return nil, err
	}
	name := filepath.Join(dir, fmt.Sprintf("etilqs_%x", rand.Uint64()))
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL|NoFollow, 0o600)
	if err != nil {
		return nil, err
	}
	_ = os.Remove(name)
	return osFile{f}, nil
}

func (osVFS) Remove(name string) error { return os.Remove(name) }

func (osVFS) Exists(name string) bool {
	st, err := os.Stat(name)
	return err == nil && (!st.Mode().IsRegular() || st.Size() > 0)
}

func (osVFS) SyncDir(name string) {
	if skipSync {
		return
	}
	if d, err := os.Open(filepath.Dir(name)); err == nil {
		_ = syncFile(d)
		d.Close()
	}
}

func (f osFile) Size() (int64, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

func (f osFile) Sync() error {
	if skipSync {
		return nil
	}
	return syncFile(f.File)
}

var skipSync bool

// SkipSyncForTest makes the syncs of OS do nothing. Tests that only look at
// what is in the files call it, before opening any, to save the waits.
func SkipSyncForTest() { skipSync = true }

func (f osFile) Moved(name string) bool {
	at, err := os.Stat(name)
	if err != nil {
		return true
	}
	st, err := f.Stat()
	return err == nil && !os.SameFile(at, st)
}
