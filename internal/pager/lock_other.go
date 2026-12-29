//go:build !linux && !darwin

package pager

import "os"

const (
	readLock     = 0
	writeLock    = 0
	unlock       = 0
	openNoFollow = 0
)

func setLock(*os.File, int16, int64, int64) error { return errNoLocks }

func testLock(*os.File, int64, int64) (bool, error) { return false, errNoLocks }
