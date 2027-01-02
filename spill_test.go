package sqlite3utils_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// spillCase is a database and statements that make sqlite3's page cache
// spill: it writes changed pages out before the statement ends.
type spillCase struct {
	name  string
	setup string
	// tail is appended to the file: pages past the header's page count.
	tail  []byte
	stmts []string
	// differs is set when the spills change the bytes of the file: sqlite3
	// with a cache that never spills writes another file.
	differs bool
}

// balanceSpillSetup is a table whose leaves a few inserted rows of src
// merge, so that a page is freed after src changed most of the table.
func balanceSpillSetup(src string) string {
	return "PRAGMA page_size=4096; CREATE TABLE t(a INTEGER PRIMARY KEY, b); " +
		"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 6000) " +
		"INSERT INTO t SELECT i * 10, printf('%0700d', i) FROM c; " +
		"DELETE FROM t WHERE ((rowid / 10 - 1) / 5) % 3 <> 1 AND ((rowid / 10 - 1) % 5) >= 2; " +
		"CREATE TABLE src(k INTEGER, v TEXT); " + src + "CREATE TABLE z(x); DROP TABLE z;"
}

// reserve sets the reserved bytes of a tableSetup database.
func reserve(setup string, n int) string {
	return strings.Replace(setup, "\n", fmt.Sprintf("\n.filectrl reserve_bytes %d\n", n), 1)
}

// TestSpill: statements that spill write the same file as sqlite3, with the
// same page cache counters and errors: pages freed after they were written
// out, pages freed first and dropped from the cache, freed pages used
// again, and the pages a rollback does not restore (issue #9).
func TestSpill(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	touch := func(lo, hi int) string {
		return fmt.Sprintf("WITH RECURSIVE g(n) AS (SELECT %d UNION ALL SELECT n + 1 FROM g WHERE n < %d) "+
			"INSERT INTO src SELECT (5 * n + 1) * 10 + 5, 'small' FROM g WHERE n %% 3 <> 1; ", lo, hi)
	}
	small := touch(9, 1199)
	big := "INSERT INTO src VALUES(225, printf('%01000d', 225)); "
	cases := []spillCase{
		{name: "balance frees a spilled page", differs: true,
			setup: balanceSpillSetup("INSERT INTO src VALUES(265, 'small'); " + small + big),
			stmts: []string{"INSERT INTO t SELECT k, v FROM src"}},
		// The page is spilled shortly before the end, changed again (266)
		// while still cached, then freed: the file keeps it as spilled.
		{name: "balance frees a page changed since its spill", differs: true,
			setup: balanceSpillSetup(touch(9, 525) + "INSERT INTO src VALUES(265, 'small'); " + touch(526, 1199) +
				"INSERT INTO src VALUES(266, 'later'); " + big),
			stmts: []string{"INSERT INTO t SELECT k, v FROM src"}},
		{name: "balance frees a page early",
			setup: balanceSpillSetup("INSERT INTO src VALUES(265, 'small'); " + big + small +
				"WITH RECURSIVE g(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM g WHERE n < 4) " +
				"INSERT INTO src SELECT 60000 + n * 10, printf('%0700d', n) FROM g; "),
			stmts: []string{"INSERT INTO t SELECT k, v FROM src"}},
		{name: "merges, 4096", setup: tableSetup(4096, 4800, "i", "1000"),
			stmts: []string{"DELETE FROM t WHERE a % 5 < 3", "INSERT INTO t SELECT k, v FROM src WHERE k % 5 = 1", "DELETE FROM t WHERE a > 100"}},
		{name: "merges, 1024", setup: tableSetup(1024, 18300, "i", "200"),
			stmts: []string{"DELETE FROM t WHERE a % 5 < 3"}},
		{name: "overflow, 1024", setup: tableSetup(1024, 9200, "i", "1500"),
			stmts: []string{"DELETE FROM t WHERE a % 3 <> 0"}},
		{name: "growing UPDATE, 1024", setup: reserve(tableSetup(1024, 2000, "i", updateSpillSizes), 33),
			stmts: []string{"UPDATE t SET b = b || b WHERE a % 3 <> 0", "UPDATE t SET b = 'x' WHERE a % 3 = 1", "UPDATE t SET b = b || b || b"}},
		{name: "rowids moved, 1024", setup: tableSetup(1024, 3000, "(i * 7919) % 3001", updateSpillSizes),
			stmts: []string{"UPDATE t SET a = a + 100000 WHERE a % 2 = 0", "UPDATE t SET a = -a, b = b || 'z'", "DELETE FROM t WHERE a % 7 < 4", "SELECT a FROM t"}},
		// The pages written out were in the table before: the rollback puts
		// them back.
		{name: "failed INSERT into old pages", setup: balanceSpillSetup(small + "INSERT INTO src VALUES(10, 'dup'); "),
			stmts: []string{"INSERT INTO t SELECT k, v FROM src", "INSERT INTO t SELECT k, v FROM src WHERE k <> 10"}},
		{name: "failed INSERT", setup: spillRollbackSetup, differs: true,
			stmts: []string{"INSERT INTO t SELECT k, v FROM src"}},
		// Pages past the header's page count but within the file are not
		// journaled either, and the rollback does not cut them off.
		{name: "failed INSERT over a tail", differs: true, tail: bytes.Repeat([]byte("A"), 700*4096),
			setup: "PRAGMA page_size=4096; CREATE TABLE t(a INTEGER PRIMARY KEY, b); " +
				"INSERT INTO t VALUES(1, 'x'); CREATE TABLE src(k INTEGER, v TEXT); " +
				"WITH RECURSIVE c(i) AS (SELECT 2 UNION ALL SELECT i + 1 FROM c WHERE i < 2000) " +
				"INSERT INTO src SELECT i, printf('%01000d', i) FROM c; INSERT INTO src VALUES(1, 'dup');",
			stmts: []string{"INSERT INTO t SELECT k, v FROM src"}},
		{name: "after a failed INSERT over a tail", tail: bytes.Repeat([]byte("A"), 700*4096),
			setup: "PRAGMA page_size=4096; CREATE TABLE t(a INTEGER PRIMARY KEY, b); " +
				"INSERT INTO t VALUES(1, 'x'); CREATE TABLE src(k INTEGER, v TEXT); " +
				"WITH RECURSIVE c(i) AS (SELECT 2 UNION ALL SELECT i + 1 FROM c WHERE i < 2000) " +
				"INSERT INTO src SELECT i, printf('%01000d', i) FROM c; INSERT INTO src VALUES(1, 'dup');",
			stmts: []string{"INSERT INTO t SELECT k, v FROM src", "INSERT INTO t SELECT k, v FROM src WHERE k > 1", "DELETE FROM t WHERE a % 4 < 3"}},
		// The connection goes on after the failure with what the rollback
		// left in its cache and the file.
		{name: "after a failed INSERT", setup: spillRollbackSetup,
			stmts: []string{"INSERT INTO t SELECT k, v FROM src", "INSERT INTO t SELECT k, v FROM src WHERE k < 1500 AND k > 1",
				"DELETE FROM t WHERE a % 3 <> 0", "INSERT INTO t SELECT k + 5000, v FROM src WHERE k > 1", "SELECT a FROM t"}},
		{name: "INSERT of the table's own rows", setup: tableSetup(4096, 3000, "i", "1000"),
			stmts: []string{"INSERT INTO t SELECT a + 10000, b FROM t", "INSERT INTO t SELECT -a, b FROM t LIMIT 3000", "INSERT INTO t SELECT a + 1, b FROM t WHERE a < 0"}},
	}
	// The cache holds few pages of 64 KiB, and many of 512 bytes.
	for _, c := range []struct{ size, n int }{{512, 6000}, {2048, 5000}, {8192, 5000}, {65536, 5000}} {
		cases = append(cases, spillCase{name: fmt.Sprintf("mixed, %d", c.size),
			setup: tableSetup(c.size, c.n, "i", updateSpillSizes),
			stmts: []string{"DELETE FROM t WHERE a % 5 < 3", "UPDATE t SET b = b || b || b", "INSERT INTO t SELECT k + 100000, v FROM src",
				"UPDATE t SET b = 1 WHERE a > 100000", "INSERT INTO t SELECT k + 99999, v FROM src WHERE k > 200000 / 100", "DELETE FROM t", "INSERT INTO t SELECT k, v FROM src"}})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			db := sqlitecli.NewDB(t, c.setup)
			data, err := os.ReadFile(db)
			if err != nil {
				t.Fatal(err)
			}
			data = append(data, c.tail...)
			dir := t.TempDir()
			copyTo := func(name string) string {
				p := filepath.Join(dir, name)
				if err := os.WriteFile(p, data, 0o644); err != nil {
					t.Fatal(err)
				}
				return p
			}
			a, b := copyTo("go.db"), copyTo("sqlite.db")
			got, errs := goCacheStatsIn(t, a, c.stmts)
			want, out := sqlitecli.CacheStatsIn(t, b, c.stmts)
			spills, failed := 0, 0
			for i, s := range c.stmts {
				if got[i] != want[i] {
					t.Errorf("%s: hits, misses, writes, spills %v, sqlite3 %v", s, got[i], want[i])
				}
				if errs[i] != "" {
					failed++
					if !strings.Contains(out, errs[i]) {
						t.Errorf("%s: %s: not sqlite3's error", s, errs[i])
					}
				}
				spills += want[i][3]
			}
			if n := strings.Count(out, "rror near line"); n != failed {
				t.Errorf("%d statements failed, %d in sqlite3", failed, n)
			}
			if spills == 0 {
				t.Errorf("sqlite3 spills nothing: %v", want)
			}
			da, db2 := readFile(t, a), readFile(t, b)
			if n := diffPages(da, db2); n != nil {
				t.Errorf("%d and %d bytes, pages that differ: %v", len(da), len(db2), n)
			}
			if c.differs {
				e := copyTo("nospill.db")
				sqlitecli.CacheStatsIn(t, e, append([]string{"PRAGMA cache_size=-1000000"}, c.stmts...))
				if diffPages(readFile(t, e), db2) == nil {
					t.Errorf("sqlite3 writes the same file without spills")
				}
			}
		})
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	d, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// diffPages lists the first pages that differ between two files.
func diffPages(a, b []byte) []int {
	if bytes.Equal(a, b) {
		return nil
	}
	size := int(b[16])<<8 | int(b[17])
	if size == 1 {
		size = 65536
	}
	res := []int{}
	for i := 0; i < max(len(a), len(b)) && len(res) < 10; i += size {
		if i+size > len(a) || i+size > len(b) || !bytes.Equal(a[i:i+size], b[i:i+size]) {
			res = append(res, i/size+1)
		}
	}
	return res
}

// TestSpillRefused: a statement this package stops with "unsupported:"
// after pages were spilled leaves the file as it was, and the connection
// goes on as if the statement had not run.
func TestSpillRefused(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, spillRollbackSetup+
		" DELETE FROM src WHERE k = 1; INSERT INTO src VALUES(9223372036854775807, 'max'), (NULL, 'next');")
	before := readFile(t, db)
	conn, err := sqlite.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	err = conn.Exec("INSERT INTO t SELECT k, v FROM src")
	if !strings.HasPrefix(errString(err), "unsupported: a new rowid") {
		t.Fatalf("err = %v", err)
	}
	if s := sqlite.CacheStats(conn); s[3] == 0 {
		t.Errorf("nothing spilled: %v", s)
	}
	if n := diffPages(readFile(t, db), before); n != nil {
		t.Errorf("the file changed: pages %v", n)
	}
	want := filepath.Join(t.TempDir(), "sqlite.db")
	if err := os.WriteFile(want, before, 0o644); err != nil {
		t.Fatal(err)
	}
	next := "INSERT INTO t SELECT k, v FROM src WHERE k < 1500"
	if err := conn.Exec(next); err != nil {
		t.Fatal(err)
	}
	sqlitecli.Run(t, want, next+";")
	if n := diffPages(readFile(t, db), readFile(t, want)); n != nil {
		t.Errorf("after the next statement, pages that differ: %v", n)
	}
}

// TestRowKeepsValues: the row a statement returned keeps its values while
// another statement changes the page they came from.
func TestRowKeepsValues(t *testing.T) {
	t.Parallel()
	db := sqlitecli.NewDB(t, "CREATE TABLE t(a INTEGER PRIMARY KEY, b); INSERT INTO t VALUES(1, 'before'), (2, 'second');")
	conn, err := sqlite.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	s, err := conn.Prepare("SELECT b FROM t")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if ok, err := s.Step(); !ok || err != nil {
		t.Fatal(ok, err)
	}
	b := s.Column(0)
	if err := conn.Exec("UPDATE t SET b = 'AFTER!' WHERE a = 1"); err != nil {
		t.Fatal(err)
	}
	if got := b.TextString(); got != "before" {
		t.Errorf("b = %q after the update", got)
	}
}
