package pager

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRollbackEmpty: rolling back the first write of an empty file keeps
// the page 1 the read transaction holds, zeroed (sqlite3PcacheTruncate),
// and leaves the file empty and writable again.
func TestRollbackEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.db")
	p, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	for _, undo := range []func() error{p.Rollback, p.Abandon} {
		if err := p.BeginRead(); err != nil {
			t.Fatal(err)
		}
		if err := p.BeginWrite(false); err != nil {
			t.Fatal(err)
		}
		if err := undo(); err != nil {
			t.Fatal(err)
		}
		if n := p.Refcount(1); n != 1 {
			t.Errorf("page 1 has %d references, want the read transaction's", n)
		}
		if d, ok := p.Lookup(1); !ok || d[0] != 0 {
			t.Errorf("page 1 is not zeroed")
		} else {
			p.Unref(1)
		}
		p.EndRead()
		if st, err := os.Stat(path); err != nil || st.Size() != 0 || p.PageCount() != 0 {
			t.Errorf("after the rollback: %v, %v, %d pages", st, err, p.PageCount())
		}
	}
}
