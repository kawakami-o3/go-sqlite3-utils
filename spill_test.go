package sqlite3utils_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// spillBoundCase is a statement on a database of n rows that this package
// refuses for the page cache (issue #9) once n is large enough.
type spillBoundCase struct {
	name  string
	setup func(n int) string
	sql   string
	// lo is accepted and hi refused.
	lo, hi int
	// ok reports whether this package ran the statement, failing the test
	// on an error that is neither the expected one nor the refusal.
	ok func(t *testing.T, err error) bool
	// same compares the files with sqlite3's as well.
	same bool
}

// ranOK: the statement ran.
func ranOK(t *testing.T, err error) bool {
	t.Helper()
	if err != nil && !strings.Contains(err.Error(), "page cache") {
		t.Fatalf("statement: %v", err)
	}
	return err == nil
}

// failedOK: the INSERT failed with its own error, not refused.
func failedOK(t *testing.T, err error) bool {
	t.Helper()
	switch msg := errString(err); {
	case msg == "UNIQUE constraint failed: t.a":
		return true
	case strings.HasPrefix(msg, "unsupported:") && strings.Contains(msg, "page cache"):
		return false
	default:
		t.Fatalf("INSERT: %v", err)
		return false
	}
}

// spillRollbackRows is spillRollbackSetup with n rows in src.
func spillRollbackRows(n int) string {
	return strings.Replace(spillRollbackSetup, "SELECT 2 UNION ALL SELECT i + 1 FROM c WHERE i < 2000",
		fmt.Sprintf("SELECT 2 UNION ALL SELECT i + 1 FROM c WHERE i < %d", n), 1)
}

// TestSpillBound: the largest statement of each shape that this package
// runs rather than refusing for the page cache makes sqlite3 spill no page,
// so the bound (pager.spillSafePages) is below sqlite3's. The sizes are
// found on this package alone, by bisection between lo and hi, which are
// a few hundred rows either side of where the bound is now: a change of
// the bound that moves it further fails here, and lo and hi are moved.
func TestSpillBound(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	if !strings.Contains(spillRollbackSetup, "SELECT 2 UNION ALL SELECT i + 1 FROM c WHERE i < 2000") {
		t.Fatal("spillRollbackSetup changed")
	}
	for _, c := range []spillBoundCase{
		{name: "merges, 4096", setup: func(n int) string { return tableSetup(4096, n, "i", "1000") },
			sql: "DELETE FROM t WHERE a % 3 <> 0", lo: 4700, hi: 5300, ok: ranOK, same: true},
		{name: "merges, 1024", setup: func(n int) string { return tableSetup(1024, n, "i", "200") },
			sql: "DELETE FROM t WHERE a % 3 <> 0", lo: 17700, hi: 18300, ok: ranOK, same: true},
		{name: "overflow, 1024", setup: func(n int) string { return tableSetup(1024, n, "i", "1500") },
			sql: "DELETE FROM t WHERE a % 3 <> 0", lo: 8600, hi: 9200, ok: ranOK, same: true},
		// TestUpdateSpill's shape: rows that grow free and allocate
		// overflow pages.
		{name: "growing UPDATE, 1024", setup: func(n int) string {
			return strings.Replace(tableSetup(1024, n, "i", updateSpillSizes), "\n", "\n.filectrl reserve_bytes 33\n", 1)
		}, sql: "UPDATE t SET b = b || b WHERE a % 3 <> 0", lo: 600, hi: 1200, ok: ranOK, same: true},
		{name: "failed INSERT", setup: spillRollbackRows,
			sql: "INSERT INTO t SELECT k, v FROM src", lo: 1400, hi: 2000, ok: failedOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runs := func(n int) bool {
				return c.ok(t, goExec(sqlitecli.NewDB(t, c.setup(n)), c.sql))
			}
			lo, hi := c.lo, c.hi
			if !runs(lo) || runs(hi) {
				t.Fatalf("want %d rows run and %d refused", lo, hi)
			}
			for hi-lo > 1 {
				if m := (lo + hi) / 2; runs(m) {
					lo = m
				} else {
					hi = m
				}
			}
			if n := sqlitecli.Spills(t, sqlitecli.NewDB(t, c.setup(lo)), c.sql); n != 0 {
				t.Errorf("%d rows: run here, but sqlite3 spills %d pages", lo, n)
			}
			// How close the bound is: sqlite3 may or may not spill at the
			// first size refused.
			t.Logf("%d rows run; %d refused, where sqlite3 spills %d pages", lo, hi,
				sqlitecli.Spills(t, sqlitecli.NewDB(t, c.setup(hi)), c.sql))
			if c.same {
				runWriteCase(t, writeCase{setup: c.setup(lo), stmts: []string{c.sql}})
			}
		})
	}
}
