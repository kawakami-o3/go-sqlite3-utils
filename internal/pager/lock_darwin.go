package pager

// F_OFD_SETLK and F_OFD_GETLK of <sys/fcntl.h>, which package syscall does
// not have.
const (
	ofdSetLock = 90
	ofdGetLock = 92
)
