package sqlite3utils

// CacheStats returns the page cache counters of the connection since the
// last call (hits, misses, writes, spills), for TestCacheStats.
func CacheStats(c *Conn) [4]int {
	s := c.pager.CacheStats()
	return [4]int{s.Hit, s.Miss, s.Write, s.Spill}
}
