package sqlite3utils_test

import (
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// text is a string literal of n characters.
func text(n int, c byte) string { return "'" + strings.Repeat(string(c), n) + "'" }

// TestUpdate updates rows of tables of one page and of several levels to
// values of the same size, larger and smaller, with and without overflow
// pages, by rowid, rowid range and other columns, and changes rowids in one
// and two passes, on several page sizes. Each statement's opcodes and error
// and the files must be the same as sqlite3's.
func TestUpdate(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	sizes := "CASE i % 5 WHEN 0 THEN 10 WHEN 1 THEN 200 WHEN 2 THEN 1500 WHEN 3 THEN 4000 ELSE 40 + i % 300 END"
	reuse := "INSERT INTO t SELECT k + 100000, v FROM src WHERE rowid <= 300"
	cols := "CREATE TABLE n(a INTEGER PRIMARY KEY, b NOT NULL, c NOT NULL DEFAULT 3, r REAL, s TEXT, i INT, d);\n" +
		"CREATE TABLE oa(a NOT NULL ON CONFLICT ABORT); INSERT INTO oa VALUES(1);\n" +
		"CREATE TABLE nu(a NULL ON CONFLICT IGNORE, b); INSERT INTO nu VALUES(NULL, 1);\n" +
		"INSERT INTO n VALUES(1, 'x', 1, 1.5, 's', 1, NULL), (2, 'y', 2, 2, 't', 2, 4), (3, 'z', 3, NULL, NULL, NULL, 'w');\n"
	cases := []writeCase{
		{name: "one page", setup: tableSetup(4096, 20, "i", "10"),
			stmts: []string{"UPDATE t SET b = b", "UPDATE t SET b = 'abcdefghij' WHERE a < 5", "UPDATE t SET b = b || b WHERE a % 2 = 0",
				"UPDATE t SET b = 'x' WHERE a > 15", "UPDATE t SET b = NULL WHERE a = 3", "UPDATE t SET b = 1"}},
		{name: "root split while scanning", setup: tableSetup(1024, 30, "i", "10"),
			stmts: []string{"UPDATE t SET b = b || b || b || b || b || b || b || b"}},
		{name: "unchanged", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"UPDATE t SET b = b", "UPDATE t SET b = b WHERE a > 1000", "UPDATE t SET a = a WHERE a = 7"}},
		{name: "grow", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"UPDATE t SET b = b || b WHERE a % 3 = 0", "UPDATE t SET b = b || 'x' WHERE a > 1500", reuse}},
		{name: "IN list", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"UPDATE t SET b = a % 4 IN (1, 2, 3) WHERE a % 5 IN (1, 2, 4)", "UPDATE t SET b = b || 'x' WHERE b NOT IN (0, 1)"}},
		{name: "rowid IN", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"UPDATE t SET b = 'y' WHERE a IN (3, 1, 1500, 9999)", "UPDATE t SET b = b || 'z' WHERE a = 10 OR a = 20",
				"UPDATE t SET a = a + 5000 WHERE a IN (4, 5, 6)", reuse}},
		// One search per OR alternative: two passes, the RowSet skipping a
		// row the alternatives share.
		{name: "rowid OR", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"UPDATE t SET b = b || 'o' WHERE a < 30 OR a > 1950", "UPDATE t SET b = b || 'p' WHERE a < 100 OR a < 200",
				"UPDATE t SET b = 'q' WHERE (a < 500 OR a > 1800) AND a IN (3, 7, 1900, 1999)",
				"UPDATE t SET a = a + 5000 WHERE a < 5 OR a > 1990", reuse}},
		// A rowid constraint through a column equivalence.
		{name: "rowid equivalence", setup: tableSetup(1024, 2000, "i", sizes) + equivSetup,
			stmts: []string{"UPDATE e SET b = b || 'q' WHERE i IS 3 AND i = id", "UPDATE e SET b = 'r' WHERE i <= 300 AND id = i",
				"UPDATE e SET id = id + 5000 WHERE i >= 1990 AND i = id", "UPDATE e SET i = i + 1 WHERE i IN (6, 9, 12) AND i = id",
				"UPDATE e SET b = 's' WHERE (i = 30 OR id = 31) AND i = id"}},
		{name: "shrink", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"UPDATE t SET b = 'y' WHERE a % 2 = 0", "UPDATE t SET b = NULL WHERE a < 1000", reuse}},
		{name: "overflow", setup: tableSetup(1024, 300, "i", "3000"),
			stmts: []string{"UPDATE t SET b = " + text(3000, 'q') + " WHERE a % 7 = 0", "UPDATE t SET b = " + text(2500, 'r') + " WHERE a % 5 = 0",
				"UPDATE t SET b = " + text(6000, 's') + " WHERE a % 11 = 0", "UPDATE t SET b = 'small' WHERE a % 13 = 0", reuse}},
		// A 153-character text has no overflow; a 1169-character one has, and
		// its cell (103 + 50 bytes on the page and the overflow pointer) is the
		// same size, which sqlite3 copies over the old cell.
		{name: "same cell size", setup: tableSetup(1024, 50, "i", "153"),
			stmts: []string{"UPDATE t SET b = " + text(1169, 'o') + " WHERE a = 7", "UPDATE t SET b = " + text(1169, 'p') + " WHERE a % 5 = 0"}},
		{name: "rowid equal and range", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"UPDATE t SET b = 'e' WHERE a = 5", "UPDATE t SET b = 'e' WHERE a = 100000", "UPDATE t SET b = 'f' WHERE rowid = 1999",
				"UPDATE t SET b = b || 'g' WHERE a > 100 AND a <= 300", "UPDATE t SET b = 'h' WHERE a >= 1990", "UPDATE t SET b = 'i' WHERE a > 5000",
				"UPDATE t SET b = 'j' WHERE 0",
				"UPDATE t SET b = 'k' WHERE a = 5 AND b = 'nomatch'", "UPDATE t SET b = 'l' WHERE a = 5 AND 0", "UPDATE t SET b = 'm' WHERE a = 6 AND b IS NOT NULL"}},
		{name: "rowid change one pass", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"UPDATE t SET a = a + 100000 WHERE a = 5", "UPDATE t SET a = 7 WHERE a = 6", "UPDATE t SET a = -1, b = 'k' WHERE a = 8",
				"UPDATE t SET a = 'x' WHERE a = 9", "UPDATE t SET a = NULL WHERE a = 10", "UPDATE t SET a = '11' WHERE a = 11", "UPDATE t SET rowid = 3000 WHERE a = 12",
				// The last of the INTEGER PRIMARY KEY and rowid sets the rowid.
				"UPDATE t SET rowid = 3001, a = 3002 WHERE a = 13", "UPDATE t SET a = 3003, rowid = 3004 WHERE a = 14"}},
		{name: "rowid change two pass", setup: tableSetup(1024, 2000, "i", sizes),
			stmts: []string{"UPDATE t SET a = a + 100000 WHERE a < 300", "UPDATE t SET a = a + 1", "UPDATE t SET a = -a WHERE a > 1900",
				"UPDATE t SET a = a WHERE a % 10 = 0", "UPDATE t SET a = a * 2 + 200000 WHERE a % 7 = 0", reuse}},
		{name: "rowid table", setup: "CREATE TABLE r(x, y);\nINSERT INTO r VALUES(1, 2), (3, 4), (5, 6);\n",
			stmts: []string{"UPDATE r SET rowid = rowid + 10", "UPDATE r SET oid = 11, x = 9 WHERE _rowid_ = 12", "UPDATE r SET rowid = 13 WHERE x = 9"}},
		{name: "columns", setup: cols,
			stmts: []string{"UPDATE n SET r = 1, s = 2, i = '3', d = 4.0", "UPDATE n SET b = NULL WHERE a = 1", "UPDATE n SET c = d",
				"UPDATE n SET c = 7 WHERE a = 3", "UPDATE n SET b = 1, b = 2", "UPDATE n SET d = b, b = d WHERE d IS NOT NULL", "UPDATE n SET i = 2.5, r = '7'", "UPDATE n SET r = r", "UPDATE n SET d = d, r = r + 0"}},
		{name: "autoincrement", setup: "CREATE TABLE ai(a INTEGER PRIMARY KEY AUTOINCREMENT, b);\nINSERT INTO ai(b) VALUES(1), (2), (3);\n",
			stmts: []string{"UPDATE ai SET a = a + 10", "UPDATE ai SET b = 'x' WHERE a = 11"}},
		{name: "512", setup: tableSetup(512, 2000, "i", sizes),
			stmts: []string{"UPDATE t SET b = b || b WHERE a % 4 = 1", "UPDATE t SET b = 'z' WHERE a > 1000", "UPDATE t SET a = a + 5000 WHERE a < 50"}},
		{name: "65536", setup: tableSetup(65536, 200, "i", "CASE i % 3 WHEN 0 THEN 9000 WHEN 1 THEN 30000 ELSE 70000 END"),
			stmts: []string{"UPDATE t SET b = 'm' WHERE a % 3 = 1", "UPDATE t SET b = " + text(9000, 'n') + " WHERE a % 3 = 0"}},
		{name: "reserve", setup: strings.Replace(tableSetup(1024, 2000, "i", sizes), "\n", "\n.filectrl reserve_bytes 33\n", 1),
			stmts: []string{"UPDATE t SET b = b || b WHERE a % 10 = 0", "UPDATE t SET b = 's' WHERE a % 10 = 5", "UPDATE t SET a = a + 9000 WHERE a % 50 = 0"}},
		// These change more pages than sqlite3's page cache holds, which
		// spills without changing the bytes written.
		{name: "large grow", setup: tableSetup(4096, 4800, "i", "1000"),
			stmts: []string{"UPDATE t SET b = b || b"}},
		{name: "large shrink", setup: tableSetup(4096, 4800, "i", "1000"),
			stmts: []string{"UPDATE t SET b = 'x' WHERE a % 3 <> 0"}},
		{name: "large overflow", setup: tableSetup(1024, 3000, "i", "3000"),
			stmts: []string{"UPDATE t SET b = CASE WHEN a % 2 = 0 THEN 'x' ELSE b || 'y' END"}},
		{name: "alias and schema", setup: tableSetup(1024, 50, "i", "20"),
			stmts: []string{"UPDATE main.t AS z SET b = z.a WHERE z.a > 40", "UPDATE t AS u SET b = u.b || 'v' WHERE u.b IS NOT NULL AND u.a = 2", "UPDATE t SET b == 5 WHERE a == 3"}},
		{name: "errors", setup: tableSetup(1024, 5, "i", "20") + "CREATE VIEW v AS SELECT * FROM t;\n" + cols,
			stmts: []string{"UPDATE sqlite_schema SET name = 1", "UPDATE sqlite_master SET name = 1 WHERE 1", "UPDATE sqlite_temp_master SET name = 1",
				"UPDATE temp.sqlite_master SET name = 1", "UPDATE temp.t SET b = 1", "UPDATE nosuch SET b = 1", "UPDATE aux.t SET b = 1",
				"UPDATE v SET b = 1", "UPDATE t SET zz = yy", "UPDATE t SET zz = 1 WHERE yy", "UPDATE t SET b = 1 WHERE yy", "UPDATE t SET b = z.a",
				"UPDATE t x SET b = 1", "UPDATE t AS x SET x.b = 1", "UPDATE t SET b = 1 ORDER BY a", "UPDATE t SET b = 1 LIMIT 1",
				"UPDATE t SET WHERE 1", "UPDATE t b = 1", "UPDATE t SET b WHERE 1", "UPDATE t SET b = 1, WHERE 1", "UPDATE OR t SET b = 1", "UPDATE t NOT WHERE 1",
				"UPDATE t SET b = 1 WHERE WHERE", "UPDATE n SET c = NULL WHERE a = 2", "UPDATE n SET a = 3 WHERE a = 1", "UPDATE oa SET a = NULL", "UPDATE oa SET a = 2", "UPDATE nu SET a = NULL, b = 2", "INSERT INTO nu VALUES(3, 4)"}},
	}
	nest := func(prefix string, k int) string {
		return prefix + strings.Repeat("(", k) + "1" + strings.Repeat(")", k)
	}
	cases = append(cases, writeCase{name: "recursion limit", setup: tableSetup(1024, 5, "i", "20"),
		stmts: []string{nest("UPDATE t SET b = ", 2487), nest("UPDATE t SET b = ", 2488),
			nest("UPDATE t SET b = 1, b = ", 2485), nest("UPDATE t SET b = 1, b = ", 2486),
			nest("UPDATE t SET b = 1 WHERE ", 2486), nest("UPDATE t SET b = 1 WHERE ", 2487)}})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runWriteCase(t, c)
		})
	}
}

// TestUpdateRefused: what is not built yet is refused, leaving the file.
func TestUpdateRefused(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, tableSetup(1024, 50, "i", "20")+
		"CREATE TABLE ix(a, b); CREATE INDEX ixa ON ix(a); INSERT INTO ix VALUES(1, 2);"+
		"CREATE TABLE tr(a); CREATE TRIGGER trg AFTER INSERT ON tr BEGIN SELECT 1; END;"+
		"CREATE TABLE ck(a CHECK (a > 0)); CREATE TABLE st(a INT) STRICT;"+
		"CREATE TABLE oc(a INTEGER PRIMARY KEY ON CONFLICT REPLACE, b NOT NULL ON CONFLICT IGNORE); INSERT INTO oc VALUES(1, 2);"+
		"CREATE TABLE of(b NOT NULL ON CONFLICT FAIL);"+
		"ALTER TABLE t ADD COLUMN z DEFAULT 5;")
	for _, c := range []struct{ sql, want string }{
		{"UPDATE t SET b = 1 WHERE a IN (1, 2)", ""},
		{"UPDATE t SET b = 1 WHERE a = 1 OR a = 2", ""},
		{"UPDATE t SET b = (SELECT 1)", ""},
		{"UPDATE t SET b = length(b)", "function"},
		{"UPDATE t SET b = 1 RETURNING a", "RETURNING"},
		{"UPDATE t INDEXED BY x SET b = 1", "INDEXED BY"},
		{"UPDATE t NOT INDEXED SET b = 1", "INDEXED BY"},
		{"UPDATE OR REPLACE t SET b = 1", "UPDATE OR"},
		{"UPDATE OR IGNORE t SET b = 1", "UPDATE OR"},
		{"UPDATE t SET (b, z) = (1, 2)", "row values"},
		{"UPDATE t SET b = 1 FROM ix", "FROM"},
		{"WITH c AS (SELECT 1) UPDATE t SET b = 1", ""},
		{"UPDATE ix SET b = 1", "indexes"},
		{"UPDATE tr SET a = 1", "triggers"},
		{"UPDATE ck SET a = 1", "CHECK"},
		{"UPDATE st SET a = 1", "STRICT"},
		{"UPDATE oc SET b = NULL", "ON CONFLICT"},
		{"UPDATE of SET b = 1", "ON CONFLICT"},
		{"INSERT INTO oc VALUES(1, NULL)", "ON CONFLICT"},
		// Rows written before z was added read its DEFAULT.
		{"UPDATE t SET b = 1 WHERE a = 3", "DEFAULT"},
	} {
		expectRefused(t, db, c.sql, c.want)
	}
}

// updateSpillSizes are the row sizes of TestUpdateSpill, from a few bytes
// to several overflow pages.
const updateSpillSizes = "CASE i % 5 WHEN 0 THEN 10 WHEN 1 THEN 200 WHEN 2 THEN 1500 WHEN 3 THEN 4000 ELSE 40 + i % 300 END"

// TestUpdateSpill: an UPDATE that frees a changed page after changing more
// pages than sqlite3's page cache may hold is refused (issue #9).
func TestUpdateSpill(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, strings.Replace(tableSetup(1024, 2000, "i", updateSpillSizes), "\n", "\n.filectrl reserve_bytes 33\n", 1))
	expectRefused(t, db, "UPDATE t SET b = b || b WHERE a % 3 <> 0", "page cache")
}
