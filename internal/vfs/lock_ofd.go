//go:build linux || darwin

package vfs

import (
	"errors"
	"io"
	"os"
	"syscall"
)

// NoFollow is the flag of Open for a file that must not be a symbolic link.
const NoFollow = syscall.O_NOFOLLOW

// tempDir is unixTempFileDir: the first directory there is that can be
// written.
func tempDir() (string, error) {
	for _, dir := range []string{os.Getenv("SQLITE_TMPDIR"), os.Getenv("TMPDIR"), "/var/tmp", "/usr/tmp", "/tmp", "."} {
		if dir == "" {
			continue
		}
		const writeAndSearch = 3
		if st, err := os.Stat(dir); err == nil && st.IsDir() && syscall.Access(dir, writeAndSearch) == nil {
			return dir, nil
		}
	}
	return "", ErrNoTempDir
}

func (f osFile) Lock(typ LockType, start, n int64) error {
	t := [...]int16{syscall.F_UNLCK, syscall.F_RDLCK, syscall.F_WRLCK}[typ]
	return f.fcntl(ofdSetLock, &syscall.Flock_t{Type: t, Whence: io.SeekStart, Start: start, Len: n})
}

func (f osFile) TestLock(start, n int64) (bool, error) {
	l := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: io.SeekStart, Start: start, Len: n}
	err := f.fcntl(ofdGetLock, &l)
	return l.Type != syscall.F_UNLCK, err
}

func (f osFile) fcntl(cmd int, l *syscall.Flock_t) error {
	return control(f.File, func(fd uintptr) error { return syscall.FcntlFlock(fd, cmd, l) })
}

func control(f *os.File, op func(fd uintptr) error) error {
	c, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var operr error
	if err := c.Control(func(fd uintptr) { operr = op(fd) }); err != nil {
		return err
	}
	return operr
}

// syncFile is full_fsync without fullSync. (*os.File).Sync would do more on
// macOS (F_FULLFSYNC), which sqlite3 does only with PRAGMA fullfsync.
func syncFile(f *os.File) error {
	return control(f, func(fd uintptr) error {
		for {
			if err := dataSync(int(fd)); !errors.Is(err, syscall.EINTR) {
				return err
			}
		}
	})
}

// chownLike gives f the owner of st when run by root (robustFchown).
func chownLike(f *os.File, st os.FileInfo) {
	if s, ok := st.Sys().(*syscall.Stat_t); ok && os.Geteuid() == 0 {
		_ = f.Chown(int(s.Uid), int(s.Gid))
	}
}
