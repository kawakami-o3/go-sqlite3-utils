package sqlite3utils_test

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// expressionRows has the tables of the searches of indexes on expressions.
const expressionRows = partialTables + partialTable + partialFill + `;
CREATE TABLE u(a INT, b TEXT, c REAL, id INTEGER PRIMARY KEY, d, e TEXT COLLATE nocase);
INSERT INTO u(a, b, c, d, e) SELECT d, e, a, b, c FROM src;`

// TestExpressionIndexSearch compares queries, UPDATEs and DELETEs on a table with
// indexes on expressions.
func TestExpressionIndexSearch(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for name, x := range map[string]struct {
		indexes string
		stmts   []string
	}{
		"terms": {"CREATE INDEX i ON t(a + 1); CREATE INDEX j ON t(lower(b)); CREATE INDEX k ON t(abs(c), a); CREATE INDEX l ON t(b || 'x' COLLATE nocase, a + d);", []string{
			"SELECT * FROM t WHERE a + 1 = 2", "SELECT * FROM t WHERE 2 = a + 1", "SELECT * FROM t WHERE 1 + a = 2", "SELECT id FROM t WHERE a + 1 > 2", "SELECT * FROM t WHERE 2 < a + 1 AND a + 1 <= 5",
			"SELECT * FROM t WHERE a + 1 BETWEEN 1 AND 3", "SELECT * FROM t WHERE a + 1 IN (1, 2, 3)", "SELECT * FROM t WHERE a + 1 IN (SELECT a FROM u)", "SELECT * FROM t WHERE a + 1 IS NULL", "SELECT * FROM t WHERE a + 1 IS NOT NULL", "SELECT * FROM t WHERE a + 1 IS 2", "SELECT * FROM t WHERE a + 1 = '2'", "SELECT * FROM t WHERE a + 1 = b",
			"SELECT * FROM t WHERE a + 1 = 2 OR a + 1 = 3", "SELECT * FROM t WHERE a + 1 = 2 OR 3 = a + 1", "SELECT * FROM t WHERE a + 1 = 2 OR lower(b) = 'b'", "SELECT * FROM t WHERE a + 1 = 2 OR a + 1 > 2", "SELECT * FROM t WHERE (a + 1) COLLATE nocase = 2 OR a + 1 = 3", "SELECT * FROM t WHERE a + 1 = 2 OR a + 1 = b", "SELECT * FROM t WHERE a + 1 = 2 OR (a + 1 = 3 AND b = 'b')",
			"SELECT * FROM t WHERE lower(b) = 'abc'", "SELECT * FROM t WHERE lower(b) = 'ABC' COLLATE nocase", "SELECT * FROM t WHERE lower(b) COLLATE binary = 'abc'", "SELECT * FROM t WHERE LOWER(b) LIKE 'a%'", "SELECT * FROM t WHERE lower(b) GLOB 'a*'", "SELECT * FROM t WHERE b || 'x' LIKE 'a%'", "SELECT * FROM t WHERE b || 'x' = 'ABCX'", "SELECT * FROM t WHERE b || 'x' = 'ABCX' COLLATE nocase", "SELECT * FROM t WHERE b || 'x' COLLATE nocase = 'ABCX'", "SELECT * FROM t WHERE b || 'x' = 'ABCX' COLLATE nocase AND a + d > 3",
			"SELECT a FROM t WHERE abs(c) = 2.5 AND a = 1", "SELECT a FROM t WHERE abs(c) = 2.5 AND a > 1", "SELECT a FROM t WHERE abs(c) IN (1, 2.5) AND a IN (1, 2)", "SELECT * FROM t WHERE (abs(c), a) = (2.5, 1)", "SELECT * FROM t WHERE (abs(c), a) > (2.5, 1)", "SELECT * FROM t WHERE (abs(c), a) IN (SELECT c, a FROM u)", "SELECT * FROM t WHERE (abs(c), a) IN ((1, 2), (2.5, 1))", "SELECT * FROM t WHERE (a, abs(c)) > (2, 1)", "SELECT * FROM t WHERE (abs(c) COLLATE nocase, a) IN (SELECT 2.5, 1)", "SELECT * FROM t WHERE (abs(c) COLLATE nocase, a) > (2.5, 1)",
			"SELECT * FROM t WHERE abs(c) < 3", "SELECT * FROM t WHERE abs(c) < 3 ORDER BY abs(c) DESC", "SELECT abs(c) FROM t WHERE abs(c) < 3 ORDER BY a", "SELECT * FROM t WHERE a = 1 AND a + 1 = 2", "SELECT a + 1 FROM t WHERE a = 1", "SELECT a + 1, abs(c) FROM t WHERE a = 1 AND abs(c) > 0", "SELECT * FROM t WHERE likely(a + 1 = 2)", "SELECT * FROM t WHERE unlikely(a + 1 > 2) AND abs(c) > 1",
			"SELECT 1 IN (SELECT b FROM t)", "SELECT 5 IN (SELECT a FROM t)", "SELECT count(*) FROM t", "SELECT max(a + 1) FROM t", "SELECT min(a + 1) FROM t", "SELECT min(a + 1), b FROM t WHERE a > 1", "SELECT sum(a + 1) FROM t WHERE a + 1 > 2", "SELECT sum(a + 1), count(DISTINCT lower(b)) FROM t", "SELECT count(DISTINCT lower(b)) FROM t", "SELECT group_concat(lower(b), a) FROM t WHERE lower(b) > 'a'",
		}},
		"order": {"CREATE INDEX i ON t(a + 1 DESC, b); CREATE UNIQUE INDEX j ON t(id * 2); CREATE INDEX k ON t(b, a + d, c); CREATE INDEX l ON t(lower(b), upper(e) COLLATE nocase DESC);", []string{
			"SELECT a + 1 FROM t ORDER BY a + 1", "SELECT a + 1 FROM t ORDER BY a + 1 DESC", "SELECT a + 1, b FROM t ORDER BY a + 1, b", "SELECT a + 1, b FROM t ORDER BY a + 1 DESC, b", "SELECT a + 1, b FROM t ORDER BY a + 1 DESC, b DESC", "SELECT a + 1, b FROM t ORDER BY a + 1 NULLS LAST", "SELECT a + 1, b FROM t ORDER BY a + 1 DESC NULLS FIRST", "SELECT * FROM t ORDER BY a + 1", "SELECT * FROM t ORDER BY a + 1 LIMIT 3", "SELECT * FROM t ORDER BY (a + 1) COLLATE nocase LIMIT 3", "SELECT * FROM t ORDER BY likely(a + 1) LIMIT 3", "SELECT a + 1 AS x FROM t ORDER BY x", "SELECT b, a + d FROM t ORDER BY b, a + d", "SELECT b, a + d, c FROM t WHERE b = 'b' ORDER BY a + d, c", "SELECT b, a + d, c FROM t WHERE b IS NULL ORDER BY a + d", "SELECT * FROM t WHERE b = 'b' AND a + d > 1 ORDER BY a + d DESC",
			"SELECT * FROM t WHERE id * 2 = 4", "SELECT id FROM t WHERE id * 2 = 4", "SELECT id * 2 FROM t WHERE id * 2 IS 4", "SELECT id * 2 FROM t WHERE id * 2 IN (2, 4) ORDER BY id", "SELECT id * 2 FROM t WHERE id * 2 > 4", "SELECT id * 2 FROM t ORDER BY id * 2, a", "SELECT id FROM t ORDER BY id * 2",
			"SELECT DISTINCT a + 1 FROM t", "SELECT DISTINCT a + 1, b FROM t", "SELECT DISTINCT b, a + 1 FROM t", "SELECT DISTINCT id * 2 FROM t", "SELECT DISTINCT b FROM t WHERE id * 2 = 4", "SELECT DISTINCT lower(b) FROM t WHERE lower(b) > 'a'",
			"SELECT lower(b), upper(e) FROM t ORDER BY lower(b), upper(e) COLLATE nocase DESC", "SELECT lower(b), upper(e) FROM t ORDER BY lower(b), upper(e) DESC", "SELECT lower(b), upper(e) FROM t WHERE lower(b) = 'abc' AND upper(e) = 'abc'", "SELECT lower(b), upper(e) FROM t WHERE lower(b) = 'abc' AND upper(e) COLLATE nocase < 'd'",
			"SELECT a + 1 FROM t UNION SELECT a FROM u", "SELECT a + 1 FROM t UNION ALL SELECT a FROM u ORDER BY 1", "SELECT a + 1 FROM t WHERE a + 1 > 2 EXCEPT SELECT a + 1 FROM t WHERE a + 1 = 3", "SELECT a + 1, 1 FROM t ORDER BY 1, 2",
		}},
		"covering": {"CREATE INDEX i ON t(a + 1, b); CREATE INDEX j ON t(c, lower(b), 5); CREATE INDEX k ON t(a, d, a * d); CREATE INDEX m ON t(iif(a > 1, b, c)) WHERE d = 1;", []string{
			"SELECT a + 1 FROM t", "SELECT a + 1, b FROM t", "SELECT a + 1, b, a FROM t", "SELECT a + 1, rowid FROM t", "SELECT a + 1, id FROM t WHERE a + 1 > 1", "SELECT a + 1, a + 2 FROM t WHERE a + 1 > 1", "SELECT (a + 1) * 2 FROM t WHERE a + 1 > 1", "SELECT lower(b) FROM t", "SELECT lower(b) FROM t WHERE c > 1", "SELECT 5, lower(b) FROM t WHERE c > 1", "SELECT lower(b), b FROM t WHERE c > 1", "SELECT lower(b) || c FROM t WHERE c = 2.5", "SELECT a * d FROM t WHERE a = 1", "SELECT a * d, d FROM t", "SELECT a * d, e FROM t WHERE a = 1", "SELECT d * a FROM t WHERE a = 1",
			"SELECT a + 1 FROM t WHERE b = 'b'", "SELECT a + 1 FROM t WHERE b = 'b' AND a + 1 > 1", "SELECT a + 1 FROM t WHERE c = 1 AND a + 1 > 1", "SELECT a + 1, (SELECT max(u.a) FROM u WHERE u.a = t.a + 1) FROM t", "SELECT a + 1, (SELECT max(u.a) FROM u WHERE u.a < t.a) FROM t WHERE a + 1 > 1", "SELECT (SELECT a + 1 FROM u LIMIT 1) FROM t WHERE a + 1 > 1", "SELECT (SELECT t.a + 1 + u.a FROM u LIMIT 1) FROM t WHERE a + 1 > 1", "SELECT a + 1 FROM t WHERE a + 1 > 1 AND EXISTS (SELECT 1 FROM u WHERE u.a = t.a + 1)", "SELECT a + 1 FROM t WHERE a + 1 > 1 AND t.a + 1 IN (SELECT a FROM u WHERE u.b = t.b)",
			"SELECT iif(a > 1, b, c) FROM t WHERE d = 1", "SELECT iif(a > 1, b, c), d FROM t WHERE d = 1 ORDER BY 1", "SELECT iif(1 < a, b, c) FROM t WHERE d = 1", "SELECT * FROM t WHERE iif(a > 1, b, c) = 'b' AND d = 1", "SELECT CASE WHEN a + 1 THEN a + 1 ELSE -(a + 1) END FROM t WHERE a + 1 < 3", "SELECT a + 1 IS NULL, NOT a + 1, a + 1 > 1 AND a + 1 < 5 FROM t WHERE a + 1 < 3", "SELECT a + 1 BETWEEN 1 AND 2, a + 1 IN (1, 2), +(a + 1), (a + 1) COLLATE nocase, CAST(a + 1 AS TEXT) FROM t WHERE a + 1 < 3",
			"SELECT x FROM (SELECT a + 1 AS x FROM t) WHERE x > 1", "SELECT x, count(*) FROM (SELECT a + 1 AS x FROM t WHERE a + 1 > 1 LIMIT 5)", "WITH w AS (SELECT a + 1 AS x, b FROM t) SELECT x FROM w WHERE x = 2", "WITH w AS MATERIALIZED (SELECT a + 1 AS x, b FROM t) SELECT x FROM w WHERE x = 2",
		}},
		"affinity": {"CREATE INDEX i ON t(CAST(b AS INT)); CREATE INDEX j ON t(CAST(a AS TEXT)); CREATE INDEX k ON t(CAST(a AS REAL)); CREATE INDEX l ON t(+d); CREATE INDEX m ON t(a > 1); CREATE INDEX n ON t(b COLLATE nocase || e); CREATE INDEX o ON t(coalesce(b, e)); CREATE INDEX p ON t(-c);", []string{
			"SELECT * FROM t WHERE CAST(b AS INT) = '12'", "SELECT * FROM t WHERE CAST(b AS INT) = 12", "SELECT * FROM t WHERE CAST(b AS INT) = a", "SELECT * FROM t WHERE CAST(b AS INT) = a AND a = 1", "SELECT * FROM t WHERE a = CAST(b AS INT) AND CAST(b AS INT) = 0", "SELECT * FROM t WHERE CAST(b AS INT) IN ('12', 0)", "SELECT * FROM t WHERE CAST(a AS TEXT) = 1", "SELECT * FROM t WHERE CAST(a AS TEXT) = '1'", "SELECT * FROM t WHERE CAST(a AS TEXT) = a", "SELECT * FROM t WHERE CAST(a AS TEXT) LIKE '1%'", "SELECT * FROM t WHERE CAST(a AS TEXT) IN (SELECT a FROM u)", "SELECT * FROM t WHERE CAST(a AS REAL) = 1", "SELECT CAST(a AS REAL) FROM t WHERE CAST(a AS REAL) > 0", "SELECT * FROM t WHERE CAST(a AS REAL) = '1'", "SELECT * FROM t WHERE CAST(a AS REAL) >= c",
			"SELECT * FROM t WHERE +d = 1", "SELECT * FROM t WHERE d = 1", "SELECT * FROM t WHERE +d = '1'", "SELECT +d FROM t", "SELECT * FROM t WHERE a > 1", "SELECT * FROM t WHERE (a > 1) = 1", "SELECT * FROM t WHERE (1 < a) = 1", "SELECT a > 1 FROM t", "SELECT (a > 1) + 1 FROM t WHERE (a > 1) IS NULL", "SELECT * FROM t WHERE b || e = 'bb'", "SELECT * FROM t WHERE b COLLATE nocase || e = 'bb'", "SELECT * FROM t WHERE coalesce(b, e) = 'b'", "SELECT ifnull(b, e) FROM t WHERE ifnull(b, e) = 'b'", "SELECT coalesce(b, e) FROM t ORDER BY coalesce(b, e)", "SELECT -c FROM t WHERE -c < 0", "SELECT -c FROM t ORDER BY -c",
			"SELECT * FROM t JOIN u ON CAST(t.b AS INT) = u.a", "SELECT * FROM t JOIN u ON CAST(t.b AS INT) = u.a AND u.a = 1", "SELECT * FROM t JOIN u ON CAST(t.b AS INT) = u.id", "SELECT * FROM t JOIN u ON CAST(t.b AS INT) IS u.a WHERE u.a = 2",
		}},
		"joins": {"CREATE INDEX i ON t(a + 1); CREATE INDEX j ON u(lower(b), a); CREATE INDEX k ON u(c * 2);", []string{
			"SELECT * FROM u JOIN t ON t.a + 1 = u.a", "SELECT * FROM t JOIN u ON t.a + 1 = u.a", "SELECT * FROM t JOIN u ON t.a + 1 = u.c * 2", "SELECT t.a + 1, u.c * 2 FROM t JOIN u ON t.a + 1 = u.c * 2 AND u.c * 2 > 1", "SELECT t.a + 1 FROM u LEFT JOIN t ON t.a + 1 = u.a", "SELECT t.a + 1, t.b FROM u LEFT JOIN t ON t.a + 1 = u.a WHERE u.id < 5", "SELECT t.a + 1 FROM u LEFT JOIN t ON t.a + 1 = u.a AND t.a + 1 > 2 ORDER BY t.a + 1, u.id", "SELECT t.a + 1, lower(u.b) FROM t LEFT JOIN u ON lower(u.b) = t.b AND u.a = 1", "SELECT lower(u.b) FROM t LEFT JOIN u ON lower(u.b) = t.b WHERE lower(u.b) IS NULL", "SELECT coalesce(t.a + 1, 'n') FROM u LEFT JOIN t ON t.a + 1 = u.a",
			"SELECT t.a + 1, u.a FROM t RIGHT JOIN u ON t.a + 1 = u.a", "SELECT t.a + 1, lower(u.b) FROM t RIGHT JOIN u ON lower(u.b) = t.b", "SELECT t.a + 1, lower(u.b) FROM t FULL JOIN u ON lower(u.b) = t.b AND u.a > 1", "SELECT lower(u.b), t.a + 1 FROM t FULL JOIN u ON lower(u.b) = t.b ORDER BY lower(u.b), t.id, u.id", "SELECT lower(u.b) FROM t RIGHT JOIN u ON t.a = 1 ORDER BY lower(u.b)", "SELECT lower(u.b), t.a FROM t RIGHT JOIN u ON lower(u.b) = t.b WHERE lower(u.b) > 'a'", "SELECT x.a + 1, y.a + 1 FROM t x JOIN t y ON x.a + 1 = y.a + 1", "SELECT x.a + 1, y.a + 1 FROM t x LEFT JOIN t y ON x.a + 1 = y.a + 1 AND y.b = 'b'", "SELECT * FROM t CROSS JOIN u ON lower(u.b) = t.b AND t.a + 1 = 2", "SELECT count(*), sum(t.a + 1), max(lower(u.b)) FROM t JOIN u ON lower(u.b) = t.b", "SELECT sum(t.a + 1) FROM u LEFT JOIN t ON t.a + 1 = u.a", "SELECT * FROM u JOIN t ON t.a + 1 = u.a JOIN u v ON lower(v.b) = t.b", "SELECT v.id FROM u JOIN t ON t.a + 1 = u.a JOIN u v ON lower(v.b) = t.b AND v.a = u.a WHERE u.a = 1", "SELECT DISTINCT t.a + 1 FROM t JOIN u ON t.a + 1 = u.a", "SELECT 1 FROM src JOIN t ON t.a + 1 = src.a",
			"SELECT * FROM t WHERE EXISTS (SELECT 1 FROM u WHERE lower(u.b) = t.b)", "SELECT * FROM t WHERE (t.a + 1 = 2 OR t.a = 5) AND EXISTS (SELECT 1 FROM u WHERE lower(u.b) = t.b OR u.c * 2 = 2)", "SELECT t.a + 1 FROM t JOIN u ON t.a + 1 = 2 OR lower(u.b) = 'b'", "SELECT lower(u.b), t.a + 1 FROM u LEFT JOIN t ON t.a + 1 = 2 OR t.a + 1 = u.a",
		}},
		"writes": {"CREATE INDEX i ON t(a + 1); CREATE INDEX j ON t(a, lower(b)); CREATE INDEX k ON t(a, c, a + 1) WHERE d + 1 > 1; CREATE INDEX m ON t(c, -c, +c); CREATE INDEX n ON t(e);", []string{
			"UPDATE t SET a = a", "UPDATE t SET a = 5 WHERE a + 1 = 2", "UPDATE t SET b = upper(b)", "UPDATE t SET b = 'q' WHERE lower(b) = 'b'", "UPDATE t SET b = lower(b) WHERE a = 5", "UPDATE t SET c = c", "UPDATE t SET c = c + 1 WHERE a + 1 > 2", "UPDATE t SET d = 7 WHERE d + 1 > 1", "UPDATE t SET e = 'z' WHERE a + 1 = 3", "UPDATE t SET e = e || 1 WHERE id = 3", "UPDATE t SET id = id + 100 WHERE a + 1 = 6", "UPDATE t SET id = 300, a = 9 WHERE id = 3", "UPDATE t SET a = a + 1 WHERE a + 1 IN (1, 2, 3)", "UPDATE t SET a = a + 1 WHERE a + 1 = 2 OR lower(b) = 'q'", "UPDATE t SET a = (SELECT max(a + 1) FROM t) WHERE a + 1 = 3", "UPDATE t SET a = -a WHERE a + 1 > (SELECT min(a + 1) FROM t)",
			"INSERT INTO t(a, b) SELECT a + 1, b FROM t WHERE a + 1 > 1", "DELETE FROM t WHERE a + 1 = 3", "DELETE FROM t WHERE id = 5", "DELETE FROM t WHERE lower(b) = 'q' AND a > 1", "DELETE FROM t WHERE a = 1 AND lower(b) = 'b'", "DELETE FROM t WHERE a + 1 = 1 OR c * 1 = 2", "DELETE FROM t WHERE a + 1 IN (SELECT a FROM t)", "DELETE FROM t WHERE -c < 0", "DELETE FROM t WHERE e > 'a'", "DELETE FROM t",
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			comparePlans(t, expressionRows+x.indexes, x.stmts)
		})
	}
	// A term on the index that is a constant (b is) is tested before the loop on
	// it, where the index is on no row or on that of the last time.
	comparePlans(t, `CREATE TABLE u(x); INSERT INTO u VALUES (9), (1), (0), (1), (2), (5), (1), (NULL), (1); CREATE TABLE t(a, b TEXT); INSERT INTO t VALUES (1, 'b'), (2, 'b'), (NULL, 'ccccc'), (4, ''); CREATE INDEX i ON t(length(b), a);
		CREATE TABLE v(a, b TEXT); INSERT INTO v VALUES (1, 'b'), (2, 'b'); CREATE INDEX vi ON v(length(b));`, []string{
		"SELECT * FROM u JOIN t ON length(t.b) = (u.x IN (1, 2)) WHERE t.b = 'b'", "SELECT * FROM u JOIN t ON length(t.b) > (u.x IN (1, 2)) WHERE t.b = 'b'", "SELECT * FROM u JOIN t ON length(t.b) >= (u.x IN (1, 2)) AND length(t.b) < 5 WHERE t.b = 'b' ORDER BY length(t.b) DESC", "SELECT u.rowid, t.a FROM u CROSS JOIN t ON length(t.b) = (u.x IN (1, 2)) WHERE t.b = 'b' ORDER BY u.rowid, t.a DESC", "SELECT * FROM u JOIN v ON length(v.b) = (u.x IN (1, 2)) WHERE v.b = 'b'", "SELECT * FROM u JOIN v ON length(v.b) > (u.x + 0) WHERE v.b = 'b'", "SELECT *, length(v.b) FROM u LEFT JOIN v ON length(v.b) > (u.x + 0) AND v.b = 'b'", "SELECT *, length(v.b) FROM u CROSS JOIN v ON length(v.b) < (u.x + 0) AND v.b = 'b'",
	})
	// Of a row value, a column under a COLLATE is not searched for, an expression is.
	comparePlans(t, "CREATE TABLE r(a TEXT, b INT); INSERT INTO r VALUES ('x', 1), ('X', 1), ('y', 2), ('x', 2); CREATE INDEX ri ON r(a, b); CREATE INDEX rj ON r(b + 1, a);", []string{
		"SELECT * FROM r WHERE (a COLLATE binary, b) IN (SELECT 'X', 1)", "SELECT * FROM r WHERE (a COLLATE nocase, b) IN (SELECT 'X', 1)", "SELECT * FROM r WHERE a COLLATE binary IN ('X', 'y')", "SELECT * FROM r WHERE a COLLATE binary IN (SELECT 'X')", "SELECT * FROM r WHERE (b + 1) COLLATE binary IN (SELECT 2)", "SELECT * FROM r WHERE (a, b COLLATE binary) IN (SELECT 'X', 1)", "SELECT * FROM r WHERE (a COLLATE binary, b) > ('X', 1)", "SELECT * FROM r WHERE (a COLLATE nocase, b) <= ('X', 1)", "SELECT * FROM r WHERE (a COLLATE binary, b) = ('X', 1)", "SELECT * FROM r WHERE ((b + 1) COLLATE binary, a) IN (SELECT 2, 'X')",
	})
	// The same after a search that went past the end of the index.
	var past []string
	for _, tab := range []string{"v", "w"} {
		for _, op := range []string{"> u.x", "< u.x - 1", ">= u.x + 3", "<= u.x - 3"} {
			for _, order := range []string{"", " ORDER BY u.rowid, c DESC"} {
				past = append(past, fmt.Sprintf("SELECT u.rowid, c FROM u CROSS JOIN %[1]s ON d = 0 AND c %[2]s AND length(b) = (u.x IN (1, 2, 5, 899, 0)) WHERE b = 'b'%[3]s", tab, op, order))
			}
		}
	}
	comparePlans(t, `CREATE TABLE u(x); INSERT INTO u VALUES (1), (9), (1), (0), (1), (2), (5), (1), (899), (901), (898), (1000), (899);
		CREATE TABLE v(a, b TEXT, c INT, d); INSERT INTO v VALUES (1, 'b', 1, 0), (2, 'b', 3, 0), (3, 'b', 4, 0), (3, 'bb', 4, 0); CREATE INDEX vi ON v(d, c, length(b));
		CREATE TABLE w(b TEXT, c INT, d); WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i + 1 FROM n WHERE i < 900) INSERT INTO w SELECT 'b', i, 0 FROM n; CREATE INDEX wi ON w(d, c, length(b), b);`, past)
	// Constants in an index, UNIQUE ones, and what follows from two equalities.
	comparePlans(t, expressionRows+"CREATE INDEX i ON t(5, a + d); CREATE INDEX j ON t(abs(1)); CREATE UNIQUE INDEX k ON t(id * 2); CREATE UNIQUE INDEX l ON t(id, a + 1); CREATE INDEX m ON t(a + 1); CREATE INDEX n ON u(a + 1);", []string{
		"SELECT * FROM t WHERE 5 = a + 0", "SELECT * FROM t WHERE 5 = a + d", "SELECT * FROM t WHERE abs(1) = a", "SELECT * FROM t WHERE abs(1) = a + 0", "SELECT 5, abs(1) FROM t WHERE a + 1 = 2", "SELECT * FROM t WHERE a = 5 AND a + 1 = 6", "SELECT * FROM t WHERE a = 5 AND a + 1 > id",
		"SELECT * FROM t WHERE id * 2 = 4 ORDER BY a", "SELECT * FROM t JOIN u ON u.a = t.a WHERE t.id * 2 = 4 ORDER BY t.b, u.id", "SELECT DISTINCT b FROM t WHERE id * 2 = 4", "SELECT id, a + 1 FROM t WHERE id = 4 AND a + 1 = 2 ORDER BY a",
		"SELECT * FROM t JOIN u ON t.a + 1 = u.a WHERE t.a + 1 = 2", "SELECT * FROM t JOIN u ON t.a + 1 = u.a WHERE u.a = 2", "SELECT * FROM t JOIN u ON t.a + 1 = u.a + 1 WHERE t.a + 1 = 2", "SELECT * FROM t JOIN u ON t.a + 1 = u.a + 1 WHERE u.a + 1 = 2", "SELECT * FROM t CROSS JOIN u ON t.a + 1 = u.a + 1 WHERE u.a + 1 = 2 AND t.a + t.d > 0", "SELECT * FROM t CROSS JOIN u ON t.a + 1 = u.a WHERE u.a = 2",
	})
	// An index that is written while another with the same expression is searched.
	comparePlans(t, expressionRows+"CREATE INDEX i ON t(a + 1); CREATE INDEX j ON t(e, a + 1);", []string{"UPDATE t SET e = 'z' WHERE a + 1 = 3", "UPDATE t SET e = 'y' WHERE a + 1 > 3", "UPDATE t SET d = a + 1 WHERE a + 1 > 2", "UPDATE t SET a = a + 1 WHERE a + 1 > 3", "UPDATE t SET d = a + 1 WHERE a + 1 > 3 AND id IN (SELECT 1)", "DELETE FROM t WHERE a + 1 > 3 AND (a + 1) * 2 IN (SELECT 8)", "DELETE FROM t WHERE a + 1 > 2 AND (a + 1) * 2 > 1"})
	// An old format file, whose indexes ignore DESC.
	comparePlans(t, ".dbconfig legacy_file_format on\nVACUUM;\nCREATE TABLE t(a, b); INSERT INTO t VALUES (1, 2), (3, 1), (2, 5), (NULL, 1); CREATE INDEX i ON t(a + 1 DESC);", []string{
		"SELECT a + 1 FROM t ORDER BY a + 1", "SELECT * FROM t WHERE a + 1 > 2 ORDER BY a + 1 DESC", "SELECT * FROM t WHERE a + 1 < 4",
	})
}

// TestExpressionIndexShifted has an index whose expression was another when its
// entries were made.
func TestExpressionIndexShifted(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	refused := func(s, err, want string) { t.Errorf("%s: %s, want %q", s, err, want) }
	for _, n := range []int{3, 15, 400} {
		for _, x := range []string{"a, abs(b)", "abs(b)", "-b, a", "b * 0", "b, a + 0", "b"} {
			setup := fmt.Sprintf("CREATE TABLE t(a, b, c); WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i + 1 FROM n WHERE i < %d) INSERT INTO t SELECT i %% 7, i - %d / 2, hex(zeroblob(i %% 50)) FROM n;", n, n) +
				"CREATE INDEX i ON t(" + strings.NewReplacer("abs(b)", "b + 0", "-b", "b + 1", "b * 0", "b + 2").Replace(x) + ");\n.dbconfig defensive off\nPRAGMA writable_schema = 1; UPDATE sqlite_schema SET sql = 'CREATE INDEX i ON t(" + x + ")' WHERE name = 'i'; PRAGMA writable_schema = 0;"
			if x == "b" {
				setup = strings.Replace(setup, "ON t(b);\n", "ON t(a);\n", 1) // no expression: corrupt
			}
			compareWrites(t, setup, []string{"DELETE FROM t WHERE rowid = 2", "UPDATE t SET b = b + 1 WHERE rowid = 3", "UPDATE t SET b = b WHERE rowid = 1", "UPDATE t SET b = -b", "UPDATE t SET a = a + 1", "DELETE FROM t WHERE c > '0'", "DELETE FROM t WHERE 1"}, refused)
		}
	}
}

// TestExpressionIndexRandomSearch compares random statements on tables with random
// indexes on expressions.
func TestExpressionIndexRandomSearch(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *partialFrom; seed < *partialFrom+*partialSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			rnd := rand.New(rand.NewSource(int64(seed)))
			pick := func(s ...string) string { return s[rnd.Intn(len(s))] }
			// The expressions of the indexes, with T. for the table.
			terms := map[string][]string{}
			expr := func() string {
				return pick("T.a + 1", "lower(T.b)", "T.a + T.d", "abs(T.c)", "-T.a", "+T.d", "T.b || T.e", "CAST(T.b AS INT)", "CAST(T.a AS TEXT)", "T.a > 1", "ifnull(T.a, T.c)", "T.id * 2", "T.e || 'x'", "length(T.b)", "T.b IS NULL", "CASE T.a WHEN 1 THEN T.b ELSE T.d END", "T.a IN (1, 2)", "likely(T.a)", "substr(T.b, 1, 1) COLLATE nocase", "T.c * 2", "typeof(T.d)")
			}
			setup := expressionRows
			for i := range 7 {
				tab := pick("t", "t", "u")
				var cols []string
				for range 1 + rnd.Intn(3) {
					x := pick("T.a", "T.b", "T.c", "T.d", "T.e")
					if len(cols) == 0 || rnd.Intn(2) == 0 {
						x = expr()
						terms[tab] = append(terms[tab], x)
					}
					cols = append(cols, strings.ReplaceAll(x, "T.", "")+pick("", "", " COLLATE nocase", " DESC"))
				}
				setup += fmt.Sprintf("CREATE INDEX i%d ON %s(%s)%s;", i, tab, strings.Join(cols, ", "), pick("", "", "", " WHERE a IS NOT NULL", " WHERE d = 1"))
			}
			use := func(tab string) string {
				x := expr()
				if xs := terms[tab]; len(xs) > 0 && rnd.Intn(5) > 0 {
					x = xs[rnd.Intn(len(xs))]
				}
				return "(" + strings.ReplaceAll(x, "T.", tab+".") + ")"
			}
			val := func() string { return pick("1", "2", "0", "3", "'b'", "'abc'", "'1'", "2.5", "NULL", "-1") }
			var cond func(tab string, depth int) string
			cond = func(tab string, depth int) string {
				if depth > 0 && rnd.Intn(2) == 0 {
					return "(" + cond(tab, depth-1) + pick(" AND ", " AND ", " OR ") + cond(tab, depth-1) + ")"
				}
				x := use(tab)
				switch rnd.Intn(9) {
				case 0:
					return x + " IN (" + val() + ", " + val() + ")"
				case 1:
					return x + " BETWEEN " + val() + " AND " + val()
				case 2:
					return x + pick(" IS NULL", " IS NOT NULL", " IS "+val())
				case 3:
					return val() + pick(" = ", " < ", " >= ") + x
				case 4:
					return tab + "." + pick("a", "b", "c", "d", "e", "id") + pick(" = ", " > ") + val()
				case 5:
					return x + pick(" LIKE 'a%'", " GLOB 'b*'", " = "+val()+" COLLATE nocase")
				case 6:
					return x + pick(" = ", " > ") + tab + "." + pick("a", "b", "c", "id")
				}
				return x + pick(" = ", " = ", " > ", " <= ") + val()
			}
			var stmts []string
			for range 60 {
				from, w, other := "t", cond("t", 2), "t"
				if rnd.Intn(5) < 2 {
					from = pick("t JOIN u", "u JOIN t", "t LEFT JOIN u", "u LEFT JOIN t", "t RIGHT JOIN u", "t FULL JOIN u")
					from += " ON " + use("t") + " = " + pick(use("u"), "u.a", "u.b", "u.id") + pick("", " AND "+cond("t", 0), " AND "+cond("u", 0))
					w = pick(w, cond("u", 1), "1")
					other = "u"
				}
				cols := pick("*", use("t"), use("t")+", "+use(other), "t.b, "+use("t"), "count(*), max("+use("t")+")", "sum("+use("t")+"), min("+use(other)+")", "DISTINCT "+use("t"), "min("+use("t")+")", "(SELECT max(s.a) FROM src s WHERE s.a < "+use("t")+")", "iif("+use("t")+" > 1, "+use("t")+", "+use(other)+")")
				order := pick("", "", " ORDER BY "+use("t"), " ORDER BY "+use("t")+" DESC, "+use(other), " ORDER BY t.b, "+use("t"), " ORDER BY "+use(other)+" LIMIT 4")
				if rnd.Intn(3) == 0 {
					// Aggregates of the expressions, by one of them or a column.
					agg := func() string {
						return pick("sum(", "max(", "min(", "count(", "count(DISTINCT ", "group_concat(", "total(") + pick(use("t"), use("t"), use(other), use("t")+" || "+use(other), "t.a", "coalesce("+use(other)+", "+use("t")+")", "(SELECT max(s.a) FROM src s WHERE s.a < "+use("t")+")") + ")"
					}
					key := pick(use("t"), use("t"), use(other), "t.b", "t.e, "+use("t"), "t.a")
					cols = pick(key, "t.b", use("t")) + ", " + agg() + pick("", ", "+agg(), ", "+agg()+", "+agg())
					w += " GROUP BY " + key + pick("", "", " HAVING "+agg()+" > 1", " HAVING "+use("t")+" > 1")
					order = pick("", "", " ORDER BY "+key, " ORDER BY "+key+" DESC", " ORDER BY "+agg()+", 1")
				}
				stmts = append(stmts, "SELECT "+cols+" FROM "+from+" WHERE "+w+order)
			}
			for range 12 {
				set := pick("a = a", "a = a + 1", "b = upper(b)", "b = 'b', c = 1", "d = 1", "c = -c", "e = b", "id = id + 1000", "a = CASE WHEN a > 1 THEN a ELSE 4 END")
				w := strings.ReplaceAll(cond("t", 1), "t.", "")
				if strings.HasPrefix(set, "id") {
					w = "id = " + pick("1", "2", "3", "4")
				}
				stmts = append(stmts, pick("UPDATE t SET "+set+" WHERE "+w, "UPDATE t SET "+set+" WHERE "+w, "DELETE FROM t WHERE "+w+" AND a = 1"))
			}
			comparePlans(t, setup, stmts)
		})
	}
}

// TestExpressionIndexGroupBy compares queries with a GROUP BY whose loop is on an
// index on expressions.
func TestExpressionIndexGroupBy(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := expressionRows + `CREATE INDEX i ON t(a + 1); CREATE INDEX j ON t(lower(b), a * 2, abs(c)); CREATE INDEX k ON t(d, CAST(b AS INT), e COLLATE nocase || 'x'); CREATE INDEX l ON t((b || e) COLLATE nocase, CAST(c AS REAL));
		CREATE INDEX m ON u(a + 1, lower(b)); CREATE INDEX n ON u(lower(b), c * 2); INSERT INTO t(a, b, c, d, e) SELECT a, b, c, d, e FROM src; INSERT INTO t(a, b, c, d, e) SELECT a, 'B', -c, d, 'x' FROM src;`
	var stmts []string
	for _, key := range []string{"a + 1", "lower(b)", "b", "lower(b), a * 2", "a * 2", "d", "d, CAST(b AS INT)", "b || e", "(b || e) COLLATE nocase", "a + 1, b", "a + 1 > 2"} {
		for _, agg := range []string{
			"count(*)", "sum(a + 1)", "sum(a + 1), max(a)", "max(lower(b)), min(a * 2)", "sum(a * 2), sum(a * 2 + 1), sum(a * 2)", "count(DISTINCT lower(b))", "count(DISTINCT a * 2), sum(a)", "count(DISTINCT (b || e) COLLATE nocase)", "count(DISTINCT b || e)", "max(b || e)", "max((b || e) COLLATE nocase)", "group_concat(lower(b), a * 2)", "group_concat(lower(b) || abs(c))", "sum(CAST(b AS INT) = '12')", "sum(CAST(b AS INT) > a)", "sum(CAST(c AS REAL)), total(c)", "max(CAST(c AS REAL) || 'x')",
			"sum((SELECT max(u.a) FROM u WHERE u.a < t.a * 2))", "sum((SELECT t.a * 2 FROM u LIMIT 1)), sum(a * 2)", "max((SELECT lower(t.b) || t.a * 2 || t.c FROM u LIMIT 1)), sum(c), sum(a * 2)", "sum(a * 2 IN (SELECT a FROM u))", "sum(a * 2 IN (2, 4))", "sum(CASE WHEN a * 2 > 2 THEN abs(c) ELSE a END)", "count(coalesce(lower(b), a * 2))", "sum(-(a + 1)), avg(+(a * 2))",
		} {
			for _, rest := range []string{"", " WHERE a + 1 > 1", " WHERE lower(b) > ''"} {
				stmts = append(stmts, fmt.Sprintf("SELECT %s, %s FROM t%s GROUP BY %[1]s", key, agg, rest))
			}
		}
		stmts = append(stmts, fmt.Sprintf("SELECT %s, a, lower(b) FROM t GROUP BY %[1]s", key), fmt.Sprintf("SELECT %s, max(a * 2), c FROM t GROUP BY %[1]s ORDER BY %[1]s", key), fmt.Sprintf("SELECT max(a * 2) FROM t GROUP BY %s HAVING sum(a + 1) > 2 ORDER BY sum(a * 2) DESC, 1", key),
			fmt.Sprintf("SELECT DISTINCT %s FROM t ORDER BY %[1]s", key), fmt.Sprintf("SELECT DISTINCT %s FROM t WHERE a + 1 > 1 ORDER BY %[1]s DESC", key), fmt.Sprintf("SELECT lower(b), a * 2 FROM t WHERE d IS NULL GROUP BY %s HAVING a + 1 > 2", key))
	}
	for _, j := range []string{"u JOIN t", "u LEFT JOIN t", "t LEFT JOIN u", "u RIGHT JOIN t", "t RIGHT JOIN u", "t FULL JOIN u"} {
		for _, on := range []string{"t.a + 1 = u.a", "lower(u.b) = t.b", "t.a + 1 = u.a + 1", "t.a * 2 = u.a AND lower(t.b) = 'b'", "u.c * 2 = t.a * 2"} {
			for _, key := range []string{"t.a + 1", "lower(u.b)", "u.a", "t.a + 1, lower(u.b)"} {
				for _, agg := range []string{"sum(t.a + 1), max(lower(u.b))", "count(DISTINCT lower(u.b)), sum(t.a + 1)", "count(t.a), sum(t.a + 1 + u.c * 2)", "sum((SELECT t.a + 1)), sum(t.a * 2)"} {
					stmts = append(stmts, fmt.Sprintf("SELECT %s, %s FROM %s ON %s GROUP BY %[1]s", key, agg, j, on))
				}
			}
		}
	}
	stmts = append(stmts,
		"SELECT a, (SELECT sum(u.c * 2) FROM u WHERE lower(u.b) = lower(t.b) GROUP BY u.a) FROM t WHERE a + 1 > 2", "SELECT a, (SELECT sum(t.a + 1) FROM u GROUP BY u.a LIMIT 1) FROM t WHERE a + 1 > 2", "SELECT a, (SELECT sum(t.a + 1 + u.a + 1) FROM u GROUP BY lower(u.b) LIMIT 1) FROM t WHERE a + 1 > 2", "SELECT (SELECT sum(t.a + 1)) FROM t WHERE a + 1 > 2 GROUP BY b", "SELECT (SELECT group_concat(t.a + 1 || u.a) FROM u) FROM t WHERE a + 1 > 2 GROUP BY b",
		"SELECT x, sum(y) FROM (SELECT a + 1 AS x, a * 2 AS y FROM t) GROUP BY x", "SELECT x, sum(y) FROM (SELECT a + 1 AS x, a * 2 AS y FROM t WHERE lower(b) = 'b') GROUP BY x", "SELECT x, count(y), max(y) FROM u LEFT JOIN (SELECT a + 1 AS x, a * 2 AS y FROM t) ON x = u.a GROUP BY u.b", "SELECT a + 1, sum(a + 1) FROM t GROUP BY 1 UNION ALL SELECT lower(b), count(lower(b)) FROM t GROUP BY 1", "SELECT lower(b) AS k, sum(a * 2) AS s FROM t GROUP BY k ORDER BY k DESC LIMIT 2",
		"SELECT b, sum(a + 1) FROM t WHERE a + 1 = 2 OR lower(b) = 'b' GROUP BY b", "INSERT INTO u(a, b) SELECT sum(a * 2), lower(b) FROM t GROUP BY lower(b)", "SELECT lower(b), count(*) FROM u GROUP BY lower(b)")
	// Expressions of several columns: those in them may be in the table of the
	// aggregates no more, or others in their place.
	setup += "CREATE INDEX o ON t(a + d, CAST(c + a AS REAL), a || b || e); CREATE INDEX p ON u(a + d + id, CAST(c + a AS REAL));"
	for _, from := range []string{"t", "t WHERE a + d > 0", "u LEFT JOIN t ON t.a + t.d = u.a", "t LEFT JOIN u ON u.a + u.d + u.id = t.a", "u RIGHT JOIN t ON u.a + u.d + u.id = t.a", "t FULL JOIN u ON t.a + t.d = u.a"} {
		for _, key := range []string{"t.a + t.d", "t.b", "t.c", "t.e, t.c"} {
			for _, agg := range []string{"sum(t.a + t.d)", "sum(t.a + t.d), max(CAST(t.c + t.a AS REAL)), max(t.c)", "max((SELECT t.a + t.d)), sum(t.a + t.d)", "max((SELECT CAST(t.c + t.a AS REAL) FROM src s LIMIT 1)), sum(t.a + t.d)", "group_concat((SELECT t.a || t.b || t.e)), sum(CAST(t.c + t.a AS REAL)), max(t.a || t.b || t.e)", "max((SELECT CAST(t.c + t.a AS REAL) || (t.a + t.d))), min(t.a || t.b || t.e)"} {
				stmts = append(stmts, fmt.Sprintf("SELECT %s, %s FROM %s GROUP BY %[1]s", key, agg, from))
				if strings.Contains(from, "u") {
					stmts = append(stmts, fmt.Sprintf("SELECT %s, %s FROM %s GROUP BY %[1]s", key, strings.NewReplacer("t.a + t.d", "u.a + u.d + u.id", "t.c + t.a", "u.c + u.a").Replace(agg), from))
				}
			}
		}
	}
	for _, key := range []string{"u.e", "u.d", "u.a + 1"} {
		stmts = append(stmts, "SELECT a, (SELECT sum(t.a + 1 || u.b) FROM u GROUP BY "+key+" LIMIT 1) FROM t WHERE a + 1 > 2", "SELECT a, (SELECT max(u.a + 1 || (t.a + 1)) FROM u GROUP BY "+key+" ORDER BY 1 LIMIT 1) FROM t WHERE a + 1 > 2")
	}
	comparePlans(t, setup, stmts)
}

// TestExpressionIndexRefused has what is not built yet with an index on
// expressions.
func TestExpressionIndexRefused(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, expressionRows+"CREATE INDEX ta ON t(a + 1); ANALYZE;")
	for _, s := range []string{"SELECT * FROM t WHERE a + 1 = 2", "UPDATE t SET a = 1 WHERE a = 2", "DELETE FROM t WHERE b = 2"} {
		expectRefused(t, db, s, "unsupported")
	}
}
