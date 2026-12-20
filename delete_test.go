package sqlite3utils_test

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// tableSetup makes t(a INTEGER PRIMARY KEY, b) with n rows (rowid key,
// payload of size bytes), through src as srcSetup does.
func tableSetup(pageSize, n int, key, size string) string {
	return srcSetup(pageSize, n, key, size) + insertAll + ";\n"
}

// equivSetup adds e, whose i equals the rowid on every third row.
const equivSetup = "CREATE TABLE e(id INTEGER PRIMARY KEY, i INT, b);\n" +
	"INSERT INTO e SELECT a, CASE WHEN a % 3 = 0 THEN a ELSE a + 1 END, b FROM t;\n"

// TestDelete deletes rows from tables of one page and of several levels,
// with and without overflow pages, by rowid, rowid range, other columns
// and without WHERE (OP_Clear), on several page sizes. Each statement's
// opcodes and error and the files must be the same as sqlite3's.
func TestDelete(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	sizes := "CASE i % 5 WHEN 0 THEN 10 WHEN 1 THEN 200 WHEN 2 THEN 1500 WHEN 3 THEN 4000 ELSE 40 + i % 300 END"
	reuse := "INSERT INTO t SELECT k + 100000, v FROM src WHERE rowid <= 300"
	cases := []writeCase{
		{name: "one page, no WHERE", setup: tableSetup(4096, 5, "i", "10"),
			stmts: []string{"DELETE FROM t", "INSERT INTO t VALUES(1, 'x')"}},
		{name: "empty table, no WHERE", setup: tableSetup(4096, 1, "i", "10") + "DELETE FROM t;",
			stmts: []string{"DELETE FROM t"}},
		{name: "clear levels and overflow", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"DELETE FROM t", reuse}},
		{name: "clear 512 reserve", setup: strings.Replace(tableSetup(512, 3000, "i", "40 + i % 90"), "\n", "\n.filectrl reserve_bytes 12\n", 1),
			stmts: []string{"DELETE FROM t", reuse}},
		{name: "rowid equal", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"DELETE FROM t WHERE a = 5", "DELETE FROM t WHERE a = 100000", "DELETE FROM t WHERE rowid = 1999", "DELETE FROM t WHERE a = 3"}},
		{name: "rowid ranges", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"DELETE FROM t WHERE a > 100 AND a <= 300", "DELETE FROM t WHERE a < 50",
				"DELETE FROM t WHERE a >= 1990", "DELETE FROM t WHERE a > 5000", reuse}},
		{name: "other column", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"DELETE FROM t WHERE a % 3 = 0", "DELETE FROM t WHERE b LIKE '%7'", reuse}},
		{name: "IN list", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"DELETE FROM t WHERE a % 7 IN (1, 2, 3)", "DELETE FROM t WHERE a % 5 NOT IN (0, 1)", "DELETE FROM t WHERE a IN (a + 1, 2)", "DELETE FROM t WHERE a IN (5)", reuse}},
		// A rowid IN loop, also for ORed equalities; DELETE does not
		// propagate constants, so the rowid equality comes first.
		{name: "rowid IN", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"DELETE FROM t WHERE a IN (1, 2, 7, 1999, 5000)", "DELETE FROM t WHERE rowid IN (10, 20, 30) AND b > 0",
				"DELETE FROM t WHERE a = 40 AND a IN (40, 41)", "DELETE FROM t WHERE a = 100 OR a = 200 OR a = 300", reuse}},
		// One search per OR alternative, one pass with no RowSet
		// (WHERE_DUPLICATES_OK): a row the alternatives share is deleted
		// once.
		{name: "rowid OR", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"DELETE FROM t WHERE a < 30 OR a > 1950", "DELETE FROM t WHERE a < 100 OR a < 200",
				"DELETE FROM t WHERE a = 301 OR a = 303 OR a = 305 OR a = 307 OR a = 309 OR a = 311 OR a = 313 OR a = 315 OR a = 317 OR a = 319 OR a = 321",
				"DELETE FROM t WHERE (a < 500 OR a > 1800) AND b % 3 = 0", reuse}},
		// A rowid constraint through a column equivalence: one pass, the
		// equivalence itself left as a filter.
		{name: "rowid equivalence", setup: tableSetup(1024, 2000, "i", sizes) + equivSetup,
			stmts: []string{"DELETE FROM e WHERE i IS 300 AND i = id", "DELETE FROM e WHERE i > 1500 AND i = id",
				"DELETE FROM e WHERE i IN (3, 6, 7, 9) AND id = i", "DELETE FROM e WHERE i <= 300 AND id = i",
				"DELETE FROM e WHERE ((i = id AND b > '1') OR id = 5) AND i > 3",
				"DELETE FROM e WHERE i IS 3 AND i = id", "DELETE FROM e WHERE i > 3 AND i = id"}},
		{name: "all by WHERE", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"DELETE FROM t WHERE 1", reuse}},
		{name: "shrink", setup: tableSetup(1024, 3000, "i", "100 + i % 50"),
			stmts: []string{"DELETE FROM t WHERE a % 10 <> 0", "DELETE FROM t WHERE a % 100 <> 0", "DELETE FROM t WHERE a > 200", reuse}},
		{name: "scattered", setup: tableSetup(4096, 2003, shuffled(2003), sizes),
			stmts: []string{"DELETE FROM t WHERE (a / 7) % 2 = 0", "DELETE FROM t WHERE a % 5 < 3"}},
		{name: "overflow free", setup: tableSetup(1024, 400, "i", "3000 + i % 5000"),
			stmts: []string{"DELETE FROM t WHERE a % 2 = 0", reuse, "DELETE FROM t WHERE a < 300"}},
		{name: "512", setup: tableSetup(512, 2000, "i", sizes),
			stmts: []string{"DELETE FROM t WHERE a % 4 <> 1", "DELETE FROM t WHERE a > 1000"}},
		{name: "65536", setup: tableSetup(65536, 300, "i", "CASE i % 3 WHEN 0 THEN 9000 WHEN 1 THEN 30000 ELSE 70000 END"),
			stmts: []string{"DELETE FROM t WHERE a % 3 = 1", "DELETE FROM t WHERE a > 290", reuse}},
		{name: "reserve", setup: strings.Replace(tableSetup(1024, 2000, "i", sizes), "\n", "\n.filectrl reserve_bytes 33\n", 1),
			stmts: []string{"DELETE FROM t WHERE a % 3 <> 0"}},
		{name: "alias and schema", setup: tableSetup(1024, 50, "i", "20"),
			stmts: []string{"DELETE FROM main.t AS z WHERE z.a > 40", "DELETE FROM t AS u WHERE u.b IS NOT NULL AND u.a = 2"}},
		{name: "zero rows", setup: tableSetup(1024, 50, "i", "20"),
			stmts: []string{"DELETE FROM t WHERE a > 100", "DELETE FROM t WHERE a = 1000", "DELETE FROM t WHERE 0"}},
		{name: "errors", setup: tableSetup(1024, 5, "i", "20") + "CREATE VIEW v AS SELECT * FROM t;",
			stmts: []string{"DELETE FROM sqlite_schema", "DELETE FROM sqlite_master WHERE 1", "DELETE FROM sqlite_temp_master",
				"DELETE FROM temp.sqlite_master", "DELETE FROM temp.t", "DELETE FROM nosuch", "DELETE FROM main.nosuch",
				"DELETE FROM aux.t", "DELETE FROM v", "DELETE FROM t WHERE nosuch = 1", "DELETE FROM t x",
				"DELETE FROM t LIMIT 1", "DELETE FROM t ORDER BY a", "DELETE t", "DELETE FROM t WHERE z.a = 1",
				"DELETE FROM t NOT WHERE 1", "DELETE FROM t AS x NOT INDEXE", "DELETE FROM t NOT NULL", "DELETE FROM t NOT 5"}},
	}
	// The parser's stack below a DELETE's WHERE (Recursion limit).
	nest := func(k int) string {
		return "DELETE FROM t WHERE " + strings.Repeat("(", k) + "1" + strings.Repeat(")", k)
	}
	cases = append(cases, writeCase{name: "recursion limit", setup: tableSetup(1024, 5, "i", "20"),
		stmts: []string{nest(2490), nest(2491)}})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runWriteCase(t, c)
		})
	}
}

// TestDeleteSpill: a DELETE that merges pages runs while it changes fewer
// pages than sqlite3's page cache holds before it spills (408 of 434 here;
// sqlite3 spills none), and is refused when sqlite3 spills (295 pages
// here), though for this one sqlite3 writes the same bytes with or without
// a spill (issue #9).
func TestDeleteSpill(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := tableSetup(4096, 4800, "i", "1000")
	runWriteCase(t, writeCase{setup: setup, stmts: []string{"DELETE FROM t WHERE a % 3 <> 0"}})
	expectRefused(t, sqlitecli.NewDB(t, setup), "DELETE FROM t WHERE a % 5 < 3", "page cache")
}

// TestDeleteRefused: what is not built yet is refused, leaving the file.
func TestDeleteRefused(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, tableSetup(1024, 50, "i", "20")+
		"CREATE TABLE ix(a, b); CREATE INDEX ixa ON ix(a); INSERT INTO ix VALUES(1, 2);"+
		"CREATE TABLE tr(a); CREATE TRIGGER trg AFTER INSERT ON tr BEGIN SELECT 1; END;")
	for _, c := range []struct{ sql, want string }{
		{"DELETE FROM t WHERE a = (SELECT 1)", ""},
		{"DELETE FROM t RETURNING a", "RETURNING"},
		{"DELETE FROM t INDEXED BY x", "INDEXED BY"},
		{"DELETE FROM t NOT INDEXED", "INDEXED BY"},
		{"WITH c AS (SELECT 1) DELETE FROM t", ""},
		{"DELETE FROM ix", "indexes"},
		{"DELETE FROM tr WHERE a = 1", "triggers"},
	} {
		expectRefused(t, db, c.sql, c.want)
	}
}

// TestDeleteHeaderPageCount: a write transaction that changes nothing
// still writes page 1 when the header's page count is not the file's
// (btreeBeginTrans).
func TestDeleteHeaderPageCount(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	// A count of 0, and a stale count whose version-valid-for number no
	// longer matches the change counter (an old writer): both are ignored
	// for the file size, and corrected.
	for _, count := range []uint32{0, 3} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			a, b := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
			sqlitecli.Run(t, b, tableSetup(1024, 50, "i", "20"))
			data, _ := os.ReadFile(b)
			binary.BigEndian.PutUint32(data[28:], count)
			if count != 0 {
				binary.BigEndian.PutUint32(data[92:], binary.BigEndian.Uint32(data[24:])-1)
			}
			for _, p := range []string{a, b} {
				if err := os.WriteFile(p, data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			s := "DELETE FROM t WHERE a > 100"
			if err := goExec(a, s); err != nil {
				t.Fatal(err)
			}
			sqlitecli.Run(t, b, s+";")
			compareFiles(t, "header count", a, b)
		})
	}
}
