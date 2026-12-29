//go:build linux || darwin

package pager

import (
	"io"
	"os"
	"syscall"
)

const (
	readLock  = syscall.F_RDLCK
	writeLock = syscall.F_WRLCK
	unlock    = syscall.F_UNLCK

	openNoFollow = syscall.O_NOFOLLOW
)

// setLock locks or unlocks n bytes of f from start, all of them when n is
// 0, without waiting.
func setLock(f *os.File, typ int16, start, n int64) error {
	return fcntlLock(f, ofdSetLock, &syscall.Flock_t{Type: typ, Whence: io.SeekStart, Start: start, Len: n})
}

// testLock reports whether a lock held elsewhere would keep f from locking
// n bytes from start for writing.
func testLock(f *os.File, start, n int64) (bool, error) {
	l := syscall.Flock_t{Type: writeLock, Whence: io.SeekStart, Start: start, Len: n}
	err := fcntlLock(f, ofdGetLock, &l)
	return l.Type != unlock, err
}

func fcntlLock(f *os.File, cmd int, l *syscall.Flock_t) error {
	c, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var lerr error
	if err := c.Control(func(fd uintptr) { lerr = syscall.FcntlFlock(fd, cmd, l) }); err != nil {
		return err
	}
	return lerr
}
