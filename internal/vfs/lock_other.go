//go:build !linux && !darwin

package vfs

import "os"

// NoFollow does nothing here.
const NoFollow = 0

func (osFile) Lock(LockType, int64, int64) error { return ErrNoLocks }

func (osFile) TestLock(int64, int64) (bool, error) { return false, ErrNoLocks }

func syncFile(f *os.File) error { return f.Sync() }

func chownLike(*os.File, os.FileInfo) {}

func tempDir() (string, error) { return os.TempDir(), nil }
