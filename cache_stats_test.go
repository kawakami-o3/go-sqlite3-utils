package sqlite3utils_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// cacheStatsCase is a database and statements run on it one after another
// on one connection.
type cacheStatsCase struct {
	name  string
	setup string
	stmts []string
}

// rowsSetup is a table t(a, b) of n rows whose b is a blob of size bytes,
// on pages of pageSize bytes.
func rowsSetup(pageSize, n, size int) string {
	return fmt.Sprintf(`PRAGMA page_size=%d;
CREATE TABLE t(a, b);
WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x<%d)
INSERT INTO t SELECT x, randomblob(%d) FROM c;`, pageSize, n, size)
}

// TestCacheStats: the page cache counters of each statement (hits,
// misses, writes and spills, as sqlite3's .stats prints them) are
// sqlite3's, so that the book of the page cache (pager.pcache) follows
// sqlite3's, from which its spills follow (issue #9).
func TestCacheStats(t *testing.T) {
	sqlitecli.Bin(t)
	sizes := "CASE i % 5 WHEN 0 THEN 10 WHEN 1 THEN 200 WHEN 2 THEN 1500 WHEN 3 THEN 4000 ELSE 40 + i % 300 END"
	writes := []string{
		"INSERT INTO t SELECT k, v FROM src WHERE k <= 250",
		"INSERT INTO t SELECT k, v FROM src WHERE k > 250",
		"INSERT INTO t VALUES(NULL, 'x')",
		"INSERT INTO t VALUES(100000, 'y')",
		"INSERT INTO t VALUES(5, 'dup')",
		"INSERT INTO t(b) SELECT v FROM src WHERE k <= 100",
		"UPDATE t SET b = b WHERE a = 10",
		"UPDATE t SET b = b WHERE a = 13",
		"UPDATE t SET b = b || 'z' WHERE a % 7 = 0",
		"DELETE FROM t WHERE a % 3 = 0",
		"SELECT b FROM t WHERE a = 4",
		"SELECT a FROM t",
		"SELECT count(*) FROM t",
		"DELETE FROM t",
		"SELECT count(*) FROM t",
		"INSERT INTO t VALUES(NULL, 'again')",
	}
	cases := []cacheStatsCase{
		{"schema and scan", rowsSetup(4096, 200, 100), []string{
			"SELECT 1",
			"SELECT a FROM t",
			"SELECT a FROM t",
			"SELECT a FROM t WHERE rowid = 50",
			"SELECT a FROM t WHERE rowid > 150",
			"SELECT a FROM t WHERE rowid >= 150 AND rowid < 160",
			"SELECT a FROM t WHERE rowid IN (3, 4, 5, 190)",
			"SELECT a FROM t ORDER BY rowid DESC",
			"SELECT count(*) FROM t",
			"SELECT count(*), max(a) FROM t",
			"SELECT max(rowid) FROM t",
		}},
		// Rows with overflow pages: a column before the overflow part, one
		// in it, the same row read twice (aOverflow), and fields longer
		// than 4000 bytes (read once per row). Without a changed page,
		// overflow pages after the first are read past the page cache.
		{"overflow reads", tableSetup(1024, 60, "i", "CASE i % 3 WHEN 0 THEN 100 WHEN 1 THEN 3000 ELSE 9000 END"), []string{
			"SELECT a FROM t",
			"SELECT b FROM t",
			"SELECT a, b FROM t WHERE a < 10",
			"SELECT b, b FROM t WHERE a = 2",
			"SELECT b FROM t WHERE a = 2",
			"SELECT count(*) FROM t",
			"SELECT min(b) FROM t",
			// Read while pages are changed: through the page cache.
			"CREATE TABLE u(x, y)",
			"INSERT INTO u SELECT b, b FROM t WHERE a < 20",
		}},
		// A column after an overflow page: the pages before it are
		// fetched for their next page number, then known (aOverflow).
		{"column past overflow", `PRAGMA page_size=1024;
CREATE TABLE w(a, b, c, d, e);
WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 40)
INSERT INTO w SELECT i, printf('%0*d', 2000 + i, i), i, printf('%0*d', 2000, i), i FROM n;`, []string{
			"SELECT c, c FROM w",
			"SELECT c, e FROM w",
			"SELECT c FROM w WHERE rowid = 3",
			"CREATE TABLE v(x)",
			"INSERT INTO v SELECT c + c FROM w",
		}},
		// Freeing overflow pages not in the page cache: the last page of
		// each chain is only looked up.
		{"overflow deletes", tableSetup(1024, 300, "i", "3000"), []string{
			"DELETE FROM t WHERE a % 2 = 0",
			"DELETE FROM t WHERE a > 200",
		}},
		{"empty file", "", []string{
			"CREATE TABLE x(a)",
			"INSERT INTO x VALUES(1)",
			"SELECT a FROM x",
		}},
	}
	for _, size := range []int{1024, 4096, 65536} {
		cases = append(cases, cacheStatsCase{fmt.Sprintf("writes, %d", size), srcSetup(size, 500, "i", sizes), writes})
	}
	// Spills: inserts that change more pages than the cache holds, and
	// free none; TestSpill has the ones that free pages.
	cases = append(cases,
		cacheStatsCase{"spill, INSERT", srcSetup(1024, 3000, "i", "1500"), []string{
			"INSERT INTO t SELECT k, v FROM src",
			"SELECT a FROM t WHERE a > 2990",
		}},
		cacheStatsCase{"spill, scattered INSERT", srcSetup(1024, 3000, "(i * 7919) % 3001", "100 + i % 900"), []string{
			"INSERT INTO t SELECT k, v FROM src",
		}},
	)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "test.db")
			if c.setup == "" {
				if err := os.WriteFile(db, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			} else {
				db = sqlitecli.NewDB(t, c.setup)
			}
			want := sqlitecli.CacheStats(t, db, c.stmts)
			got := goCacheStats(t, db, c.stmts)
			for i, s := range c.stmts {
				if got[i] != want[i] {
					t.Errorf("%s: hits, misses, writes, spills %v, sqlite3 %v", s, got[i], want[i])
				}
			}
		})
	}
}

// goCacheStats runs the statements on a copy of the database at path on
// one connection and returns each one's page cache counters.
func goCacheStats(t *testing.T, path string, stmts []string) [][4]int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cp := filepath.Join(t.TempDir(), "stats.db")
	if err := os.WriteFile(cp, data, 0o644); err != nil {
		t.Fatal(err)
	}
	res, _ := goCacheStatsIn(t, cp, stmts)
	return res
}

// goCacheStatsIn is goCacheStats on the database at path itself. It also
// returns each statement's error, "" for none.
func goCacheStatsIn(t *testing.T, path string, stmts []string) (res [][4]int, errs []string) {
	t.Helper()
	conn, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, s := range stmts {
		st, err := conn.Prepare(s)
		if err == nil {
			for ok := true; ok && err == nil; {
				ok, err = st.Step()
			}
			st.Close()
		}
		if strings.HasPrefix(errString(err), "unsupported:") {
			t.Fatalf("%s: %v", s, err)
		}
		res, errs = append(res, sqlite.CacheStats(conn)), append(errs, errString(err))
	}
	return res, errs
}
