package btree

// sqlite3 counts the references to each page (sqlite3PagerPageRefcount):
// page 1 while a write transaction is open (BtShared.pPage1), the pages on
// each cursor's path (apPage), and the pages an operation has fetched and
// not yet released. Where a page about to be allocated, reused or freed has
// a reference it should not have, the database is corrupt: a freelist or
// an overflow chain points at a page in use.
//
// This package counts the same references at the moment of each check,
// from what holds a page then: page 1, the other cursors of the statement
// (Peers), and the pages the operation holds (bt.held, which hold and
// release keep as sqlite3's fetches and releasePage do).

// Peers lists the open cursors whose pages count as in use: those of every
// statement running on the connection. Each is called once per check.
type Peers interface {
	EachCursor(func(*Cursor))
}

// heldPages calls f with each page the cursor holds in sqlite3: its path,
// or its root when it ran off the end of the table (btreeNext and
// btreePrevious stop with the root, moveToRoot on an empty table keeps it).
// A cursor only opened, or saved to seek again, holds none.
func (c *Cursor) heldPages(f func(uint32)) {
	if len(c.stack) > 0 {
		for i := range c.stack {
			f(c.stack[i].pgno)
		}
		return
	}
	if c.eof && c.positioned && !c.requireSeek {
		f(c.root)
	}
}

// HeldPages calls f with each page the cursor holds (heldPages), for the
// pages another statement's cursors keep in sqlite3's page cache.
func (c *Cursor) HeldPages(f func(uint32)) { c.heldPages(f) }

// hold and release count a page the operation fetches and releases.
func (b *bt) hold(pgno uint32) { b.held[pgno]++ }

func (b *bt) release(pgno uint32) {
	if b.held[pgno]--; b.held[pgno] == 0 {
		delete(b.held, pgno)
	}
}

// refs is sqlite3PagerPageRefcount before the page is fetched again: page
// 1's reference, the operation's, and those of the other cursors. The
// cursor that writes is not one of them (its path is in b.held); the other
// cursors on the same table hold no pages, saved by SaveAll before the
// write.
func (b *bt) refs(pgno uint32) int {
	n := b.held[pgno]
	if pgno == 1 {
		n++
	}
	if b.peers != nil {
		b.peers.EachCursor(func(c *Cursor) {
			if c == b.writer {
				return
			}
			c.heldPages(func(p uint32) {
				if p == pgno {
					n++
				}
			})
		})
	}
	return n
}

// unused is the check of btreeGetUnusedPage: a page to allocate must have
// no references.
func (b *bt) unused(pgno uint32) error {
	if b.refs(pgno) > 0 {
		return corruptf("page %d to allocate is in use", pgno)
	}
	return nil
}
