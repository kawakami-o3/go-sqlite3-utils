package btree

// sqlite3 counts the references to each page (sqlite3PagerPageRefcount):
// page 1 while a transaction is open (BtShared.pPage1), the pages on each
// cursor's path (apPage), and the pages an operation has fetched and not
// yet released. Where a page about to be allocated, reused or freed has a
// reference it should not have, the database is corrupt: a freelist or an
// overflow chain points at a page in use.
//
// This package takes and gives back the same references through the pager
// (pager.Get and pager.Unref), at the places btree.c does, so the counts
// are sqlite3's (bt.refs), and so is the book of the page cache.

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
	for i := range c.stack {
		f(c.stack[i].pgno)
	}
	if c.rootHeld {
		f(c.root)
	}
}

// HeldPages calls f with each page the cursor holds (heldPages), for the
// pages another statement's cursors keep in sqlite3's page cache.
func (c *Cursor) HeldPages(f func(uint32)) { c.heldPages(f) }
