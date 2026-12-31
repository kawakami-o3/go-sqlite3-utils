package sqlite3utils_test

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// TestIndexSearch compares searches of the indexes of one table with
// sqlite3's: the opcodes, the rows, and the files after the writes.
func TestIndexSearch(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	fill := func(page, n int, def, exprs string) string {
		return fmt.Sprintf("PRAGMA page_size=%d; %s; WITH RECURSIVE s(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM s WHERE i < %d) INSERT INTO t SELECT %s FROM s;",
			page, def, n, exprs)
	}
	const abcd = "CREATE TABLE t(a, b, c, d)"
	// Keys on interior pages, and some with overflow pages.
	const wide = "i * 7919 % 1000, printf('%04d%0*d', i % 500, 20 + i % 11 * 25, i), i % 7, i"
	for _, c := range []struct {
		name, setup string
		stmts       []string
	}{
		{"LIKE over strings and BLOBs", fill(512, 300, "CREATE TABLE t(a TEXT, b TEXT COLLATE nocase, c BLOB, d); CREATE INDEX ta ON t(a); CREATE INDEX tb ON t(b DESC); CREATE INDEX tc ON t(c)",
			"CASE i % 3 WHEN 0 THEN CAST('ab' || i AS BLOB) ELSE 'ab' || i END, CASE i % 3 WHEN 0 THEN CAST('aB' || i AS BLOB) ELSE 'Ab' || i END, CASE i % 3 WHEN 0 THEN CAST('ab' || i AS BLOB) ELSE 'ab' || i END, i"), []string{
			"SELECT d FROM t WHERE a GLOB 'ab1*'", "SELECT d FROM t WHERE b LIKE 'ab1%'", "SELECT d FROM t WHERE b LIKE 'AB1%'", "SELECT * FROM t WHERE c GLOB 'ab29*'",
			"SELECT a FROM t WHERE a GLOB 'ab1*' LIMIT 3", "SELECT a FROM t WHERE a GLOB 'ab12*' LIMIT 100", "SELECT a FROM t WHERE a GLOB 'ab' ", "SELECT a FROM t WHERE a GLOB 'zz*'",
			"SELECT d FROM t WHERE a GLOB 'ab1*' AND a > 'ab15'", "SELECT count(*), min(d) FROM t WHERE a GLOB 'ab2*'", "SELECT DISTINCT a FROM t WHERE a GLOB 'ab2*' ORDER BY a DESC",
			"UPDATE t SET d = -d WHERE a GLOB 'ab1*'", "UPDATE t SET a = 'ab1' || a WHERE a GLOB 'ab1*'", "DELETE FROM t WHERE b LIKE 'ab2%'", "DELETE FROM t WHERE c GLOB 'ab*'"}},
		{"DESC", fill(512, 400, abcd+"; CREATE INDEX tad ON t(a DESC); CREATE INDEX tcb ON t(c, b DESC)", "CASE WHEN i % 50 THEN i % 90 END, CASE WHEN i % 9 THEN i END, i % 7, i"), []string{
			"SELECT d FROM t WHERE a > 80", "SELECT d FROM t WHERE a < 3", "SELECT d FROM t WHERE a >= 80 AND a < 83", "SELECT d FROM t WHERE a IS NULL", "SELECT d FROM t WHERE c = 3 AND b < 40",
			"SELECT d FROM t WHERE c = 3 AND b >= 380", "SELECT d FROM t WHERE c = 3 AND b IS NULL", "SELECT d FROM t WHERE c IN (1, 2) AND b IN (1, 9, 16, 22)",
			"SELECT DISTINCT a FROM t WHERE a > 80 ORDER BY a", "SELECT DISTINCT a FROM t WHERE a < 9 ORDER BY a DESC", "SELECT DISTINCT b FROM t WHERE c = 3 AND b < 90 ORDER BY b DESC",
			"SELECT DISTINCT b FROM t WHERE c = 3 AND b > 300 ORDER BY b", "UPDATE t SET a = a + 1 WHERE a > 85", "DELETE FROM t WHERE a < 40", "DELETE FROM t WHERE c = 2 AND b > 7"}},
		{"IN", fill(512, 900, "CREATE TABLE t(a INT, b TEXT, c, d); CREATE INDEX tabc ON t(a, b, c); CREATE UNIQUE INDEX td ON t(d)", "i % 10, i % 9, i % 8, i"), []string{
			"SELECT d FROM t WHERE a IN (1, 3, 11, NULL, 5)", "SELECT d FROM t WHERE a = 1 AND b IN (1, '3', 88, 5)", "SELECT d FROM t WHERE a IN (3, 1) AND b IN (4, 2, 7, 2)",
			"SELECT d FROM t WHERE a IN (3, 1) AND b IN (4, 2, 7) AND c IN (1, 5)", "SELECT d FROM t WHERE a IN (3, 1, 77) AND b = 4 AND c > 3", "SELECT d FROM t WHERE a IN (3, 1) AND b IN ('4', NULL) AND c < 3",
			"SELECT * FROM t WHERE d IN (5, 900, 901, 1, 1)", "SELECT d FROM t WHERE rowid IN (5, 900, 901, 1)", "SELECT max(d) FROM t WHERE a IN (1, 2)", "SELECT d FROM t WHERE a IN (1, 3) LIMIT 5",
			"SELECT DISTINCT c FROM t WHERE a = 1 AND b IN (3, 5, 7) ORDER BY c DESC", "SELECT d FROM t WHERE a = b AND b IN (2, 3)", "SELECT d FROM t WHERE a IN (1, 3) AND b IS NULL",
			"SELECT d FROM t WHERE a = '1' AND b IN (NULL, 3)", "SELECT d FROM t WHERE a = '1' AND b IN (99, 0, 3)", "SELECT d FROM t WHERE a IN ('1', NULL) AND b IN (NULL, 3) AND c IN (NULL, 0)",
			"SELECT d FROM t WHERE a IN (1, 3) ORDER BY b NULLS LAST LIMIT 3", "SELECT d FROM t WHERE a IN (1, 3) ORDER BY b DESC NULLS FIRST LIMIT 3", "SELECT d FROM t WHERE a IN (1, 3) ORDER BY b LIMIT 3",
			"SELECT d FROM t WHERE a IN (1, 3) ORDER BY b NULLS LAST, d LIMIT 3", "SELECT d FROM t WHERE a IN (1, 3) ORDER BY b NULLS LAST, d", "SELECT a, b FROM t WHERE a IN (1, 3) AND d > 5 ORDER BY b DESC NULLS FIRST, d LIMIT 3",
			"UPDATE t SET c = c + 1 WHERE a IN (1, 3) AND b IN (4, 5)", "UPDATE t SET b = b + 1 WHERE a IN (1, 3) AND b IN (4, 5)", "UPDATE t SET d = -d WHERE d IN (5, 6)",
			"DELETE FROM t WHERE a IN (2, 4) AND b IN (1, 2, 3, 4)", "DELETE FROM t WHERE d IN (7, 800)", "DELETE FROM t WHERE a IN (1, 2, 3, 4, 5, 6, 7)"}},
		{"keys of all sizes", fill(512, 1000, abcd+"; CREATE INDEX tb ON t(b); CREATE INDEX tab ON t(a, b)", wide), []string{
			"SELECT a, d FROM t WHERE b > '0480'", "SELECT * FROM t WHERE a = 17", "SELECT b FROM t WHERE a > 990", "SELECT d FROM t WHERE a = 17 AND b > '02'", "SELECT count(*), max(d) FROM t WHERE a < 500",
			"UPDATE t SET d = 0 WHERE b > '0450'", "UPDATE t SET b = 'x' || b WHERE b < '0100'", "UPDATE t SET a = -a WHERE a > 700", "DELETE FROM t WHERE b > '0300' AND b < '0400'",
			"DELETE FROM t WHERE a > 100 AND a < 600", "DELETE FROM t WHERE b > '0200'", "DELETE FROM t WHERE a < 0", "DELETE FROM t WHERE a >= 0"}},
		{"entries on interior pages", fill(512, 600, "CREATE TABLE t(a, b, c, d); CREATE INDEX ta ON t(a)", "printf('%05d%0100d', i, 0), i % 3, i % 5, i"), []string{
			"DELETE FROM t WHERE a > '001' AND a < '002' AND b = 1", "DELETE FROM t WHERE a > '002' AND a < '004' AND c <> 2", "UPDATE t SET d = 1 WHERE a > '004' AND b = 2",
			"DELETE FROM t WHERE a > '0005' AND c = 1", "DELETE FROM t WHERE a < '00500'", "DELETE FROM t WHERE a > '0'"}},
		{"DISTINCT in the direction of ORDER BY", fill(1024, 50, "CREATE TABLE t(a TEXT, b TEXT NOT NULL COLLATE nocase, pad); CREATE INDEX i0 ON t(a, b COLLATE nocase DESC)", "i % 3, i % 4, i"), []string{
			"SELECT DISTINCT a, b FROM t WHERE a LIKE 'abc' ORDER BY a COLLATE nocase, rowid DESC", "SELECT DISTINCT a, b FROM t WHERE a LIKE 'abc' ORDER BY a COLLATE nocase, rowid",
			"SELECT DISTINCT a, b FROM t WHERE a LIKE 'abc' ORDER BY rowid DESC", "SELECT DISTINCT pad FROM t WHERE a = '1' ORDER BY rowid DESC"}},
		{"an empty index", abcd + "; CREATE INDEX ta ON t(a); CREATE INDEX tbc ON t(b, c DESC)", []string{
			"SELECT * FROM t WHERE a = 1", "SELECT * FROM t WHERE a < 1", "SELECT a FROM t WHERE a > 1", "SELECT a FROM t", "SELECT c FROM t WHERE b IN (1, 2) AND c IN (3, 4)",
			"SELECT DISTINCT a FROM t WHERE a < 5 ORDER BY a DESC", "UPDATE t SET a = 1 WHERE a = 2", "DELETE FROM t WHERE b = 1 AND c > 2"}},
		{"unique", fill(1024, 300, "CREATE TABLE t(a UNIQUE, b NOT NULL UNIQUE, c, d, UNIQUE(c, d))", "CASE WHEN i % 4 THEN i END, i, i % 20, CASE WHEN i % 6 THEN i END"), []string{
			"SELECT * FROM t WHERE a = 5", "SELECT * FROM t WHERE a IS NULL", "SELECT * FROM t WHERE a IS 5", "SELECT * FROM t WHERE b = 7 AND a = 7", "SELECT * FROM t WHERE c = 4 AND d = 44", "SELECT * FROM t WHERE c = 0 AND d IS NULL",
			"SELECT * FROM t WHERE d IS NULL AND c IN (0, 6, 12)", "SELECT * FROM t WHERE d IS 44 AND c IN (4, 6)",
			"SELECT * FROM t WHERE b = '7'", "SELECT * FROM t WHERE b = 7.0", "SELECT * FROM t WHERE b = NULL", "UPDATE t SET a = 5 WHERE b = 9", "UPDATE t SET b = b + 1000 WHERE b > 200", "UPDATE t SET b = b + 1 WHERE b > 10 AND b < 20",
			"UPDATE t SET b = 1 WHERE a = 7", "DELETE FROM t WHERE a = 5", "DELETE FROM t WHERE b = 1007", "DELETE FROM t WHERE c = 4 AND d = 64"}},
		{"affinities and collations", fill(512, 200, "CREATE TABLE t(a INT, b TEXT COLLATE rtrim, c REAL, d NUMERIC); CREATE INDEX ta ON t(a); CREATE INDEX tb ON t(b); CREATE INDEX tb2 ON t(b COLLATE nocase, a); CREATE INDEX tc ON t(c, d)",
			"i % 40, substr('Ab  ', 1, i % 5) || i % 9, i % 13 / 2.0, i"), []string{
			"SELECT * FROM t WHERE a = '7'", "SELECT * FROM t WHERE a = 7.5", "SELECT * FROM t WHERE a > '7x'", "SELECT * FROM t WHERE a < x'00' AND a > 38", "SELECT * FROM t WHERE b = 'Ab  '", "SELECT * FROM t WHERE b = 3",
			"SELECT * FROM t WHERE b COLLATE nocase = 'AB  4'", "SELECT * FROM t WHERE b COLLATE nocase = 'AB  4' AND a > '20'", "SELECT * FROM t WHERE c = '1.5' AND d > '100'", "SELECT * FROM t WHERE c = 1 AND d IN ('28', 2, 'x')",
			"SELECT c FROM t WHERE c > 5", "SELECT * FROM t WHERE c BETWEEN 1 AND '1.5'", "UPDATE t SET c = 1 WHERE a = '7'", "DELETE FROM t WHERE b = 7", "DELETE FROM t WHERE c >= '3'"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			n := comparePlans(t, c.setup, c.stmts)
			if n.indexed == 0 {
				t.Errorf("%+v", n)
			}
			t.Logf("%+v", n)
		})
	}
}

// TestIndexOrder compares statements that take the order of an index, or a
// part of it, in place of a sort.
func TestIndexOrder(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	const fill = "WITH RECURSIVE s(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM s WHERE i < %d) INSERT INTO t SELECT %s FROM s;"
	for _, c := range []struct {
		name, setup string
		stmts       []string
	}{
		{"a part of the terms", "PRAGMA page_size=512; CREATE TABLE t(id INTEGER PRIMARY KEY, a, b TEXT COLLATE nocase, c, d); CREATE INDEX tab ON t(a, b DESC); CREATE TABLE u(x, y, z);" +
			fmt.Sprintf(fill, 300, "i, nullif(i % 12, 3), substr('AbaB', i % 4, 2), i * 37 % 101, i % 3"), []string{
			"SELECT id, c FROM t ORDER BY a, c", "SELECT a, c FROM t ORDER BY a, c", "SELECT c, id FROM t ORDER BY a, c DESC, id", "SELECT * FROM t ORDER BY a DESC, c", "SELECT * FROM t ORDER BY a, b DESC, c, id DESC",
			"SELECT c, a, a FROM t ORDER BY a, c, d", "SELECT b, c FROM t WHERE a = 5 ORDER BY b, c", "SELECT b, c FROM t WHERE a = 5 ORDER BY a, c, b", "SELECT a + 1, c FROM t ORDER BY a, a + 1, c",
			"SELECT id, c FROM t WHERE a > 4 AND a < 9 ORDER BY a, c NULLS LAST, id", "SELECT id FROM t WHERE a IS NULL ORDER BY a, c", "SELECT id FROM t WHERE d = 1 ORDER BY d, c, id", "SELECT id FROM t WHERE id > 200 AND d = 1 ORDER BY d, c",
			"SELECT id, c FROM t WHERE a > 90 ORDER BY a, c",
			"SELECT b, c FROM t WHERE a IS NOT 5 ORDER BY b COLLATE nocase, c", "SELECT b, c, id FROM t WHERE d = 1 AND a = 4 ORDER BY b, c",
			// The queue of a LIMIT.
			"SELECT id, c FROM t ORDER BY a, c LIMIT 5", "SELECT id, c FROM t ORDER BY a, c LIMIT 40", "SELECT a, c FROM t ORDER BY a, c LIMIT 25 OFFSET 24", "SELECT a, c FROM t ORDER BY a, c LIMIT 24 OFFSET 26", "SELECT a, c FROM t ORDER BY a, c LIMIT 25",
			"SELECT a, c FROM t ORDER BY a, c LIMIT 0", "SELECT a, c FROM t ORDER BY a, c LIMIT -1", "SELECT a, c FROM t ORDER BY a, c LIMIT -1 OFFSET 280", "SELECT a, c FROM t ORDER BY a, c LIMIT 9 OFFSET 295", "SELECT a, c FROM t ORDER BY a, c LIMIT 3 OFFSET 999",
			"SELECT b, id FROM t WHERE a = 5 ORDER BY b, c LIMIT 7", "SELECT id FROM t ORDER BY a DESC, b, c DESC LIMIT 60", "SELECT c, b FROM t ORDER BY a NULLS LAST, c LIMIT 7",
			// With a DISTINCT, whose columns are all loaded.
			"SELECT DISTINCT a, c FROM t ORDER BY a, c, id", "SELECT DISTINCT a, d FROM t ORDER BY a, d DESC, a", "SELECT DISTINCT a, d, b FROM t ORDER BY a, d LIMIT 9", "SELECT DISTINCT d, a FROM t WHERE a = 7 ORDER BY a, d",
			// Into another table.
			"INSERT INTO u SELECT a, c, id FROM t ORDER BY a, c", "INSERT INTO u SELECT c, a, id FROM t ORDER BY a, c LIMIT 30 OFFSET 7", "INSERT INTO u SELECT a, b, b FROM t WHERE a = 5 ORDER BY b, c",
		}},
		{"NULLs at the other end", "PRAGMA page_size=512; CREATE TABLE t(id INTEGER PRIMARY KEY, a, b, c, d UNIQUE, e NOT NULL, f TEXT); CREATE INDEX ta ON t(a); CREATE INDEX tb ON t(b DESC); CREATE INDEX tcb ON t(c, b); CREATE INDEX tca ON t(c, a DESC); CREATE INDEX te ON t(e, f); CREATE TABLE u(x, y);" +
			fmt.Sprintf(fill, 300, "i, CASE WHEN i % 5 THEN i * 7 % 83 END, CASE WHEN i % 4 THEN i * 11 % 97 END, i % 6, nullif(i, 7), i % 4, CASE WHEN i % 7 THEN i % 5 END"), []string{
			"SELECT id FROM t ORDER BY a NULLS LAST", "SELECT id FROM t ORDER BY a DESC NULLS FIRST", "SELECT id FROM t ORDER BY b NULLS LAST", "SELECT id FROM t ORDER BY b DESC NULLS FIRST", "SELECT a FROM t ORDER BY a NULLS LAST, id",
			"SELECT a FROM t ORDER BY a DESC NULLS FIRST, id DESC", "SELECT a FROM t ORDER BY a NULLS LAST LIMIT 5 OFFSET 230", "SELECT a FROM t ORDER BY a DESC NULLS FIRST LIMIT 5 OFFSET 58", "SELECT a, c FROM t ORDER BY a NULLS LAST, c",
			"SELECT a, c FROM t ORDER BY a DESC NULLS FIRST, c LIMIT 70", "SELECT b FROM t WHERE c = 3 ORDER BY b NULLS LAST", "SELECT b FROM t WHERE c = 3 ORDER BY b DESC NULLS FIRST", "SELECT a FROM t WHERE c = 3 ORDER BY a NULLS LAST",
			"SELECT a FROM t WHERE c = 3 ORDER BY a DESC NULLS FIRST LIMIT 12", "SELECT b FROM t WHERE c = 99 ORDER BY b NULLS LAST", "SELECT b FROM t WHERE c = '3' ORDER BY b NULLS LAST", "SELECT f, id FROM t WHERE e = 2 ORDER BY f DESC NULLS FIRST",
			"SELECT f, id FROM t WHERE e = 2 ORDER BY f NULLS LAST", "SELECT b FROM t WHERE c IN (1, 4) ORDER BY c, b NULLS LAST", "SELECT b FROM t WHERE c IN (4, 1, 99) ORDER BY c DESC, b DESC NULLS FIRST", "SELECT b, id FROM t WHERE c IN (1, 4) ORDER BY b NULLS LAST LIMIT 6",
			"SELECT d FROM t WHERE d IN (8, 3, 500) ORDER BY d, id NULLS LAST", "SELECT d FROM t WHERE d IN (8, 3, 500) ORDER BY d DESC, id DESC NULLS FIRST", "SELECT id FROM t WHERE e = 1 AND f = '2' ORDER BY id NULLS LAST", "SELECT id FROM t WHERE e = 1 AND f IS NULL ORDER BY id DESC NULLS FIRST",
			"SELECT a FROM t WHERE a > 50 ORDER BY a NULLS LAST", "SELECT a FROM t WHERE a < 9 ORDER BY a DESC NULLS FIRST", "SELECT id FROM t ORDER BY e NULLS LAST, f", "SELECT id FROM t ORDER BY id NULLS LAST LIMIT 5", "SELECT f FROM t WHERE e = 2 ORDER BY e NULLS LAST, f NULLS LAST",
			"INSERT INTO u SELECT a, b FROM t ORDER BY a NULLS LAST",
		}},
		{"min and max", "PRAGMA page_size=512; CREATE TABLE t(a, b, c, d NOT NULL, e, f UNIQUE); CREATE INDEX ta ON t(a); CREATE INDEX tb ON t(b DESC); CREATE INDEX tca ON t(c, a); CREATE INDEX tcb ON t(c, b DESC); CREATE INDEX td ON t(d); CREATE INDEX te ON t(e);" +
			fmt.Sprintf(fill, 300, "CASE WHEN i % 5 THEN i * 7 % 83 + 3 END, CASE WHEN i % 4 AND i % 6 <> 2 THEN i * 11 % 97 END, i % 6, i * 3 % 100, NULL, CASE WHEN i > 9 THEN i END"), []string{
			"SELECT min(a) FROM t", "SELECT max(a) FROM t", "SELECT min(b) FROM t", "SELECT max(b) FROM t", "SELECT min(d) FROM t", "SELECT max(d) FROM t", "SELECT min(e) FROM t", "SELECT max(e) FROM t", "SELECT min(f) FROM t",
			"SELECT min(a), c, rowid FROM t", "SELECT max(b), * FROM t", "SELECT min(e), rowid FROM t", "SELECT min(a) FROM t WHERE c = 3", "SELECT max(a) FROM t WHERE c = 3", "SELECT min(b), d FROM t WHERE c = 3", "SELECT max(b), d FROM t WHERE c = 3",
			"SELECT min(b) FROM t WHERE c = 2", "SELECT min(b), rowid FROM t WHERE c = 2", "SELECT min(a) FROM t WHERE c = 77", "SELECT min(a) FROM t WHERE c IN (1, 3)", "SELECT max(a) FROM t WHERE c IN (1, 3, 77)", "SELECT min(b) FROM t WHERE c IN (2, 1)", "SELECT max(b), rowid FROM t WHERE c IN (2, 1)",
			"SELECT min(a) FROM t WHERE a > 20", "SELECT max(a) FROM t WHERE a < 20", "SELECT min(b) FROM t WHERE b < 20", "SELECT min(a) FROM t WHERE d > 95", "SELECT max(a) FROM t WHERE a > 900", "SELECT min(f) FROM t WHERE f IN (40, 20, 7)", "SELECT max(f) FROM t WHERE f IN (40, 20, 7)",
			"SELECT min(DISTINCT a) FROM t", "SELECT min(a) + 1 FROM t WHERE c = 1 LIMIT 1", "SELECT min(a) FROM t HAVING min(a) > 1",
		}},
		{"groups and DISTINCT", "PRAGMA page_size=512; CREATE TABLE t(a, b, c, d TEXT); CREATE INDEX tab ON t(a, b DESC); CREATE INDEX td ON t(d COLLATE nocase); CREATE INDEX tcd ON t(c DESC, d);" +
			fmt.Sprintf(fill, 300, "nullif(i % 12, 3), nullif(i % 7, 2), i % 9, substr('AbaBab', i % 5, 2)"), []string{
			"SELECT a, count(*) FROM t GROUP BY a", "SELECT a, b, sum(c) FROM t GROUP BY a, b", "SELECT a, b, sum(c) FROM t GROUP BY b, a", "SELECT a, max(b) FROM t GROUP BY a ORDER BY a DESC", "SELECT a, b, count(*) FROM t GROUP BY a, b ORDER BY a, b", "SELECT a, b, count(*) FROM t GROUP BY a, b ORDER BY a, b DESC",
			"SELECT a, count(*) FROM t WHERE a > 5 GROUP BY a HAVING count(*) > 2 LIMIT 3", "SELECT b, count(*) FROM t WHERE a = 5 GROUP BY b", "SELECT a, count(DISTINCT b) FROM t GROUP BY a", "SELECT a, count(DISTINCT c) FROM t GROUP BY a", "SELECT d, count(*) FROM t GROUP BY d COLLATE nocase",
			"SELECT DISTINCT a FROM t", "SELECT DISTINCT a, b FROM t", "SELECT DISTINCT b, a FROM t", "SELECT DISTINCT c FROM t", "SELECT DISTINCT c, d FROM t WHERE c > 3", "SELECT DISTINCT a FROM t ORDER BY a DESC", "SELECT DISTINCT a FROM t ORDER BY b", "SELECT DISTINCT b FROM t WHERE a = 5", "SELECT DISTINCT a FROM t LIMIT 3 OFFSET 2",
			"SELECT DISTINCT a, b FROM t WHERE a IN (4, 5) ORDER BY a, b", "SELECT count(DISTINCT a) FROM t", "SELECT count(DISTINCT a), min(c) FROM t", "SELECT count(DISTINCT b) FROM t WHERE a = 5", "SELECT DISTINCT d COLLATE nocase FROM t",
		}},
		{"groups by a collation", "CREATE TABLE t(a TEXT COLLATE nocase, b, c); CREATE INDEX ta ON t(a);" + fmt.Sprintf(fill, 90, "CASE i % 5 WHEN 0 THEN 'x' WHEN 1 THEN 'X' WHEN 2 THEN 'y' WHEN 3 THEN 'Y' END, i * 7 % 10, i"), []string{
			"SELECT a, b, c FROM t ORDER BY a, b, c", "SELECT a, b, c FROM t ORDER BY a DESC, b LIMIT 50", "SELECT a, c FROM t WHERE a > 'w' ORDER BY a, b COLLATE rtrim, c",
		}},
		// The first pass of the planner leaves WHERE_BIGNULL_SORT on its loop.
		{"NULLs last in the first pass", "CREATE TABLE t(a, b, c, d); CREATE UNIQUE INDEX tac ON t(a, c DESC);" + fmt.Sprintf(fill, 60, "i % 4, i % 3, nullif(i, 9), i"), []string{
			"SELECT d FROM t WHERE a IN (2, 1) ORDER BY a, a, c DESC NULLS FIRST", "SELECT d, c FROM t WHERE a IN (2, 1) AND b = 1 ORDER BY a, a, c DESC NULLS FIRST LIMIT 7", "SELECT d FROM t WHERE a IN (2, 1) ORDER BY a DESC, a, c NULLS LAST",
		}},
		// The argument of an aggregate is not a column to the planner.
		{"DISTINCT in an aggregate", "CREATE TABLE t(a UNIQUE, b, c, d UNIQUE NOT NULL);" + fmt.Sprintf(fill, 60, "nullif(i, 4), i % 3, i % 5, i"), []string{
			"SELECT count(DISTINCT c) FROM t WHERE a IN (3, 4, 5, 8) GROUP BY a", "SELECT count(DISTINCT a) FROM t WHERE a IN (3, 5) GROUP BY a, b", "SELECT count(DISTINCT c) FROM t WHERE d > 7 GROUP BY d", "SELECT count(DISTINCT 1) FROM t WHERE d > 7 GROUP BY d",
			"SELECT count(DISTINCT b + 1), sum(b) FROM t WHERE d IN (3, 5) GROUP BY d", "SELECT count(DISTINCT c) FROM t WHERE d IN (3, 5)", "SELECT DISTINCT a, b, a FROM t WHERE a IN (3, 5)",
		}},
		// Entries on interior pages, some with overflow pages.
		{"backwards", "PRAGMA page_size=512; CREATE TABLE t(a, b, c, d); CREATE INDEX tb ON t(b); CREATE INDEX tab ON t(a, b DESC); CREATE INDEX tc ON t(c);" +
			fmt.Sprintf(fill, 700, "i * 7919 % 100, printf('%04d%0*d', i * 7 % 500, 20 + i % 11 * 25, i), CASE WHEN i % 3 THEN i % 50 END, i"), []string{
			"SELECT d FROM t ORDER BY b DESC", "SELECT d FROM t WHERE b < '0100' ORDER BY b DESC", "SELECT d FROM t WHERE b <= '0100' AND b > '0050' ORDER BY b DESC", "SELECT d FROM t WHERE b > '0450' ORDER BY b DESC", "SELECT d FROM t WHERE a = 17 ORDER BY b", "SELECT d FROM t WHERE a = 17 AND b < '02' ORDER BY b",
			"SELECT d FROM t WHERE a = 17 AND b >= '02' ORDER BY b", "SELECT d FROM t WHERE a IN (17, 3, 60) ORDER BY a DESC, b", "SELECT d FROM t WHERE a IN (17, 3) AND b > '02' ORDER BY a DESC, b", "SELECT c, d FROM t WHERE c < 5 ORDER BY c DESC", "SELECT c, d FROM t WHERE c >= 45 ORDER BY c DESC, d DESC",
			"SELECT c, d FROM t WHERE c = 7 ORDER BY rowid DESC", "SELECT c FROM t WHERE c IS NULL ORDER BY rowid DESC LIMIT 9", "SELECT max(b) FROM t WHERE b < '0300'", "SELECT max(b), d FROM t WHERE a = 17", "SELECT d FROM t WHERE b GLOB '01*' ORDER BY b DESC", "SELECT d FROM t WHERE a > 90 ORDER BY a DESC, b LIMIT 20",
		}},
		{"an empty table", "CREATE TABLE t(a, b, c); CREATE INDEX tab ON t(a, b DESC); CREATE INDEX tb ON t(b);", []string{
			"SELECT * FROM t ORDER BY a", "SELECT * FROM t ORDER BY a DESC NULLS FIRST", "SELECT * FROM t ORDER BY a, c", "SELECT * FROM t ORDER BY a, c LIMIT 5", "SELECT b FROM t WHERE a = 1 ORDER BY b NULLS LAST", "SELECT b FROM t WHERE a IN (1, 2) ORDER BY b NULLS LAST LIMIT 2",
			"SELECT min(a) FROM t", "SELECT max(a) FROM t", "SELECT min(b), c FROM t WHERE a = 1", "SELECT DISTINCT a FROM t", "SELECT a, count(*) FROM t GROUP BY a",
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			n := comparePlans(t, c.setup, c.stmts)
			if n.indexed == 0 {
				t.Errorf("%+v", n)
			}
			t.Logf("%+v", n)
		})
	}
}

// TestIndexOr compares ORs whose sides search indexes of their own, and
// count(*) by an index.
func TestIndexOr(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	const setup = "PRAGMA page_size=512; CREATE TABLE t(id INTEGER PRIMARY KEY, a, b, c TEXT, d, e, f REAL); CREATE INDEX tab ON t(a, b); CREATE UNIQUE INDEX tc ON t(c); CREATE INDEX td ON t(d DESC); CREATE INDEX te ON t(e COLLATE nocase); CREATE INDEX tf ON t(f);" +
		"WITH RECURSIVE s(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM s WHERE i < 400) INSERT INTO t SELECT i, nullif(i % 10, 4), i % 7, 'k' || i, i % 50, 'x' || i % 20, i % 30 FROM s; CREATE TABLE u(x, y);"
	for _, c := range []struct {
		name, setup string
		stmts       []string
	}{
		{"two indexes", setup, []string{
			"SELECT * FROM t WHERE a = 1 OR c = 'k5'", "SELECT * FROM t WHERE a = 1 OR a > 8 OR c = 'k3' OR id = 4", "SELECT a FROM t WHERE id = 7 OR a = 1", "SELECT c, a, f FROM t WHERE (a = 1 OR c = 'k5') AND d > 3", "SELECT f, a FROM t WHERE f = 3 OR a = 4",
			"SELECT b, id FROM t WHERE a IN (1, 2) OR d BETWEEN 3 AND 5", "SELECT * FROM t WHERE (a = 1 AND b IN (1, 2)) OR c = 'k7'", "SELECT * FROM t WHERE e LIKE 'x1%' OR c = 'k5'", "SELECT * FROM t WHERE c GLOB 'k1*' OR a = 3", "SELECT * FROM t WHERE a IS NULL OR c IS NULL",
			"SELECT * FROM t WHERE (a = 1 OR c = 'k5') AND (d = 1 OR id < 9)", "SELECT * FROM t WHERE a = 1 OR c = 'k41' ORDER BY a, id DESC LIMIT 3", "SELECT DISTINCT b FROM t WHERE a = 1 OR c = 'k5'", "SELECT b, count(*) FROM t WHERE a = 1 OR d = 5 GROUP BY b", "SELECT max(a), c FROM t WHERE a = 1 OR c = 'k5'",
			"INSERT INTO u SELECT a, c FROM t WHERE a = 1 OR c = 'k5'", "UPDATE t SET b = b + 1 WHERE a = 1 OR c = 'k5'", "UPDATE t SET id = id + 1000 WHERE a = 1 OR c = 'k5'", "DELETE FROM t WHERE (a = 1 OR c = 'k5') AND f > 2", "DELETE FROM t WHERE a = 1 OR c = 'k6'", "DELETE FROM t WHERE id = 7 OR d = 9",
		}},
		{"one index", setup, []string{
			"SELECT a, b, id FROM t WHERE (a = 1 AND b = 2) OR (a = 3 AND b > 4)", "SELECT * FROM t WHERE (a = 1 AND b = 2) OR (a = 3 AND b > 4)", "SELECT id FROM t WHERE (a = 1 AND b = 2) OR (a = 3 AND b > 4) ORDER BY b", "SELECT f FROM t WHERE f = 3 OR f > 27", "SELECT a FROM t WHERE (a = 1 AND b = 2) OR a = 5",
			"SELECT a, b FROM t WHERE ((a = 1 AND b = 2) OR (a = 3 AND b > 4)) AND f <> 7 AND a + b > 4", "SELECT count(*) FROM t WHERE (a = 1 AND b = 2) OR (a = 3 AND b > 4)", "SELECT a FROM t WHERE (a = 1 AND b = 2) OR (a = 1 AND b = 2)",
			"INSERT INTO u SELECT a, b FROM t WHERE (a = 1 AND b = 2) OR (a = 3 AND b > 4)", "UPDATE t SET a = a + 1 WHERE (a = 1 AND b = 2) OR a = 2", "UPDATE t SET f = 9 WHERE (a = 1 AND b = 2) OR (a = 3 AND b > 4)", "DELETE FROM t WHERE (a = 1 AND b = 2) OR (a = 3 AND b > 4)",
		}},
		{"an OR in a branch", setup, []string{
			"SELECT * FROM t WHERE a = 1 OR (c = 'k5' AND (d = 1 OR id = 5))", "SELECT a, b FROM t WHERE a = 1 OR (b = 3 AND (a = 2 OR a = 6))", "SELECT a, b FROM t WHERE (b = 3 AND ((a = 2 AND b > 1) OR (a = 6 AND b < 9))) OR a = 1", "SELECT a FROM t WHERE (f > 3 AND ((a = 2 AND b = 1) OR (a = 6 AND b = 2))) OR (a = 1 AND b = 1)",
			"DELETE FROM t WHERE a = 1 OR (f > 3 AND ((a = 2 AND b = 1) OR (d = 6 AND b = 2)))",
		}},
		// An OR in the second branch copies a term whose IN list the first has coded: the copy keeps its subroutine.
		{"an IN list coded before", "CREATE TABLE t(a BLOB, b REAL UNIQUE COLLATE nocase); CREATE INDEX i0 ON t(a COLLATE binary DESC, b COLLATE binary); CREATE INDEX i1 ON t(a COLLATE nocase); CREATE UNIQUE INDEX i2 ON t(b DESC, a); INSERT INTO t VALUES(1, 2), (-1, 5), (3, 4);", []string{
			"SELECT a, b FROM t WHERE ((+b = 'abc' AND b IS NOT NULL) OR (a BETWEEN x'01' AND '5' AND a > b) OR (a = -1 AND b IN (5, '5', '7', 6))) AND ((+rowid = 5 AND a = 1) OR b = 5 OR (a IN (x'01', 5, 2.5, 7) AND b = 2)) AND (a <= 5 OR b <= '7' OR b IN (1, x'01', '7', 1, 5))",
			"SELECT a, b FROM t WHERE (a > b OR (a = -1 AND b IN (5, 6, 7))) AND (a = 1 OR b = 5) AND (a <= 5 OR b <= 7)", "SELECT a, b FROM t WHERE (a = 7 OR (a = -1 AND b IN (5, 6, 7))) AND (a = 1 OR b = 5) AND (a = 4 OR b = 7)",
		}},
		{"count", setup + "CREATE TABLE v(a, b, c); CREATE INDEX vb ON v(b, a); CREATE INDEX vc ON v(c); CREATE TABLE w(a); CREATE INDEX wa ON w(a);", []string{
			"SELECT count(*) FROM t", "SELECT count(*) FROM v", "SELECT count(*) + 1 FROM t", "SELECT count(*) FROM w", "SELECT count(*) FROM t HAVING count(*) > 1", "INSERT INTO u SELECT count(*), 1 FROM t",
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if n := comparePlans(t, c.setup, c.stmts); n.indexed < len(c.stmts)-3 {
				t.Errorf("%+v", n)
			}
		})
	}
}

// TestIndexReaders steps searches of an index while other statements of
// the connection write the table, and compares the rows with sqlite3's.
func TestIndexReaders(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *ixFrom; seed < *ixFrom+*ixSeeds; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			rnd := rand.New(rand.NewSource(int64(seed)))
			pick := func(s ...string) string { return s[rnd.Intn(len(s))] }
			num := func() int { return rnd.Intn(600) }
			key := func() string { return fmt.Sprintf("'%04d'", num()) }
			setup := fmt.Sprintf("PRAGMA page_size=%d; CREATE TABLE t(a INTEGER PRIMARY KEY, b, c, d); "+
				"WITH RECURSIVE s(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM s WHERE i < 300) "+
				"INSERT INTO t SELECT i, printf('%%04d%%0*d', i * 7 %% 600, %s, 0), i %% 9, i * 7 %% 600 FROM s; CREATE INDEX tb ON t(b%s); CREATE INDEX tcd ON t(c, d%s);",
				[]int{512, 1024, 4096}[rnd.Intn(3)], pick("1", "60", "i % 7 * 40"), pick("", " DESC"), pick("", " DESC"))
			where := func() string {
				return pick("b > "+key(), "b < "+key(), "b > "+key()+" AND b < "+key(), fmt.Sprintf("c = %d", rnd.Intn(9)), fmt.Sprintf("c = %d AND d > %d", rnd.Intn(9), num()),
					fmt.Sprintf("c IN (%d, %d)", rnd.Intn(9), rnd.Intn(9)), fmt.Sprintf("c IN (%d, %d) AND d < %d", rnd.Intn(9), rnd.Intn(9), num()), fmt.Sprintf("a > %d", num()/2), fmt.Sprintf("d %% 5 = %d", rnd.Intn(5)),
					fmt.Sprintf("b > %s OR c = %d", key(), rnd.Intn(9)), fmt.Sprintf("(c = %d AND d > %d) OR (c = %d AND d < %d)", rnd.Intn(9), num(), rnd.Intn(9), num()), fmt.Sprintf("a < %d OR b < %s", num()/2, key()))
			}
			var script []string
			for i := range 3 {
				script = append(script, fmt.Sprintf("prepare r%d SELECT %s%s FROM t WHERE %s%s", i, pick("", "", "", "DISTINCT "), pick("a, b", "b", "d, c", "*", "rowid, d"), where(),
					pick("", "", " ORDER BY b", " ORDER BY b DESC", " ORDER BY c, d", " ORDER BY c DESC, d DESC", " ORDER BY c, b", " ORDER BY c, b LIMIT 20", " ORDER BY b NULLS LAST", " ORDER BY c, d DESC NULLS FIRST", " ORDER BY d LIMIT 9")))
			}
			for range 40 {
				switch rnd.Intn(5) {
				case 0:
					script = append(script, "exec "+pick("DELETE FROM t WHERE "+where(), fmt.Sprintf("DELETE FROM t WHERE a = %d", num()/2), "UPDATE t SET d = d + 1 WHERE "+where(), "UPDATE t SET b = 'x' WHERE "+where(),
						fmt.Sprintf("UPDATE t SET b = %s, c = %d WHERE a = %d", key(), rnd.Intn(9), num()/2), fmt.Sprintf("INSERT INTO t VALUES(NULL, %s, %d, %d), (NULL, %s, %d, %d)", key(), rnd.Intn(9), num(), key(), rnd.Intn(9), num())))
				default:
					for range 1 + rnd.Intn(12) {
						script = append(script, fmt.Sprintf("step r%d", rnd.Intn(3)))
					}
				}
			}
			runInterleave(t, interleaveCase{fmt.Sprintf("seed %d", seed), setup, script})
			if t.Failed() {
				t.Log(setup)
			}
		})
	}
}

// TestIndexWithoutRow: an entry whose row is missing from the table is an
// error once a column of the row is read.
func TestIndexWithoutRow(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	b := sqlitecli.NewDB(t, ".dbconfig defensive off\nCREATE TABLE u(x); CREATE TABLE t(a, b, c); CREATE INDEX ta ON t(a); INSERT INTO t VALUES(1, 1, 1), (2, 2, 2), (3, 3, 3);"+
		"PRAGMA writable_schema=1; CREATE TABLE keep AS SELECT * FROM sqlite_schema WHERE name = 'ta'; DELETE FROM sqlite_schema WHERE name = 'ta';"+
		"PRAGMA writable_schema=RESET; DELETE FROM t WHERE a = 2; PRAGMA writable_schema=1; INSERT INTO sqlite_schema SELECT * FROM keep;")
	data := readFile(t, b)
	for i, s := range []string{"SELECT b FROM t WHERE a > 0", "SELECT b FROM t WHERE a = 2", "SELECT a FROM t WHERE a > 0", "SELECT rowid, a FROM t WHERE a = 2", "SELECT rowid FROM t WHERE a = 2 AND b = 1",
		// Not all sides are on the index: its columns are read from there all the same, but not in a statement that writes.
		"SELECT a FROM t WHERE a = 2 OR rowid = 3", "SELECT rowid FROM t WHERE a = 2 OR rowid = 3", "SELECT b FROM t WHERE a = 2 OR rowid = 3", "SELECT a FROM t WHERE rowid = 3 OR a = 2", "INSERT INTO u SELECT a FROM t WHERE a = 2 OR rowid = 3",
		"SELECT a FROM t WHERE a = 2 OR a > 2", "INSERT INTO u SELECT a FROM t WHERE a = 2 OR a > 2", "SELECT count(*) FROM t", "DELETE FROM t WHERE a = 2 OR rowid = 3", "UPDATE t SET b = 1 WHERE a = 2 OR rowid = 3",
		"UPDATE t SET b = 1 WHERE a = 2", "UPDATE t SET a = 1 WHERE a > 0", "UPDATE t SET a = 9 WHERE a = 2", "DELETE FROM t WHERE a = 2", "DELETE FROM t WHERE a > 0", "DELETE FROM t WHERE a > 0 AND b > 0"} {
		dir := t.TempDir()
		x, y := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
		writeFile(t, x, data)
		writeFile(t, y, data)
		var got, want string
		if strings.HasPrefix(s, "SELECT") {
			got, want = goSteps(t, x, "prepare r "+s+"\n"+strings.Repeat("step r\n", 4), 0), sqlitecli.Steps(t, y, "prepare r "+s+"\n"+strings.Repeat("step r\n", 4))
		} else {
			got = errString(goExec(x, s))
			_, want = sqlitecli.RunErr(t, y, cliPrelude+s+";\n")
		}
		if got != want {
			t.Errorf("%d %s:\n got  %s\n want %s", i, s, got, want)
		}
		if string(readFile(t, x)) != string(readFile(t, y)) {
			t.Errorf("%s: the files differ", s)
		}
	}
}

// TestIndexDamaged compares searches of indexes with a page that has some
// bytes changed. Only the start of the error is compared: this package goes
// on to say what is wrong.
func TestIndexDamaged(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	base := readFile(t, sqlitecli.NewDB(t, "PRAGMA page_size=512; CREATE TABLE t(a, b, c, d); CREATE INDEX tb ON t(b); CREATE INDEX tcd ON t(c, d DESC); "+
		"WITH RECURSIVE s(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM s WHERE i < 200) INSERT INTO t SELECT i, printf('%04d%0*d', i * 7 % 200, 1 + i % 5 * 150, 0), i % 9, i FROM s;"))
	var pages []int
	for at := 512; at < len(base); at += 512 {
		if base[at] == 2 || base[at] == 10 {
			pages = append(pages, at)
		}
	}
	detail := regexp.MustCompile(`(database disk image is malformed): .*`)
	for seed := range 24 {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			rnd := rand.New(rand.NewSource(int64(seed)))
			data := slices.Clone(base)
			at := pages[rnd.Intn(len(pages))]
			for range 1 + rnd.Intn(3) {
				o := rnd.Intn(512)
				if rnd.Intn(2) == 0 {
					o = rnd.Intn(40)
				}
				data[at+o] = byte(rnd.Intn(256))
			}
			for _, q := range []string{"SELECT a FROM t WHERE b > '0050'", "SELECT rowid FROM t WHERE b = '01000'", "SELECT * FROM t WHERE c IN (1, 5) AND d > 50", "SELECT d FROM t WHERE c = 3",
				"SELECT a FROM t WHERE b < '0100' ORDER BY b DESC", "SELECT a, c FROM t ORDER BY c DESC, b", "SELECT d FROM t WHERE c = 3 ORDER BY d NULLS LAST", "SELECT min(b) FROM t",
				"SELECT a FROM t WHERE c IN (1, 5, 7) ORDER BY d DESC LIMIT 2",
				"SELECT count(*) FROM t", "SELECT a, b FROM t WHERE b < '0020' OR c = 5", "SELECT c FROM t WHERE (c = 1 AND d > 50) OR (c = 5 AND d < 90)", "DELETE FROM t WHERE b = '0070' OR c = 5",
				"UPDATE t SET a = 0 WHERE b < '0100'", "DELETE FROM t WHERE c = 4", "UPDATE t SET c = c + 1 WHERE c = 2"} {
				dir := t.TempDir()
				x, y := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
				writeFile(t, x, data)
				writeFile(t, y, data)
				script := "prepare r " + q + "\n" + strings.Repeat("step r\n", 210)
				got, want := detail.ReplaceAllString(goSteps(t, x, script, 0), "$1"), sqlitecli.Steps(t, y, script)
				if got != want {
					t.Errorf("%s:\n got  %s\n want %s", q, got, want)
				}
				if string(readFile(t, x)) != string(readFile(t, y)) {
					t.Errorf("%s: the files differ", q)
				}
			}
		})
	}
}
