package sqlite3utils

import (
	"github.com/kawakami-o3/go-sqlite3-utils/internal/pager"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vfs"
)

// OpenVFS opens the database at path in fs, with a page cache of cachePages
// pages (0 for the default).
func OpenVFS(fs vfs.VFS, path string, cachePages int) (*Conn, error) {
	p, err := pager.OpenVFS(fs, path)
	if err != nil {
		return nil, err
	}
	p.SetCacheSizeForTest(cachePages)
	return open(p)
}

// CacheStats returns the page cache counters of the connection since the
// last call (hits, misses, writes, spills), for TestCacheStats.
func CacheStats(c *Conn) [4]int {
	s := c.pager.CacheStats()
	return [4]int{s.Hit, s.Miss, s.Write, s.Spill}
}
