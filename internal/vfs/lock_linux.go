package vfs

import "syscall"

// F_OFD_GETLK and F_OFD_SETLK (Linux 3.15), which package syscall has for
// some architectures only.
const (
	ofdGetLock = 36
	ofdSetLock = 37
)

func dataSync(fd int) error { return syscall.Fdatasync(fd) }
