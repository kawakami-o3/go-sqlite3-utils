package sqlite3utils_test

import (
	"flag"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

var (
	recursiveFrom  = flag.Int("recursivefrom", 0, "first seed of TestRecursiveRandom")
	recursiveSeeds = flag.Int("recursiveseeds", 8, "number of seeds of TestRecursiveRandom")
)

// TestRecursive compares statements that read recursive common table expressions.
func TestRecursive(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	comparePlans(t, flattenSetup, []string{
		"WITH q AS (SELECT 1 AS a UNION ALL SELECT a + 1 FROM q WHERE a < 5) SELECT * FROM q", "WITH q(x) AS (VALUES (1), (7) UNION ALL SELECT x + 1 FROM q AS r WHERE r.x < 9) SELECT x FROM q WHERE x > 2",
		"WITH q(x, y) AS (SELECT a, b FROM t UNION ALL SELECT x + 5, y || x FROM q WHERE x < 9) SELECT * FROM q ORDER BY y, x",
		// LIMIT and OFFSET. The last recursive query is planned with the LIMIT.
		"WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q LIMIT 5) SELECT * FROM q", "WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q LIMIT 5 OFFSET 3) SELECT * FROM q", "WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q LIMIT 0) SELECT * FROM q", "WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q LIMIT 1 + 2 OFFSET 1 + 1) SELECT * FROM q", "WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 4 LIMIT -1 OFFSET 1) SELECT * FROM q", "WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q) SELECT * FROM q LIMIT 4",
		"WITH q(x) AS (SELECT 1 UNION ALL SELECT t.c FROM q, t, u WHERE t.b = u.b AND u.a = q.x LIMIT 2) SELECT * FROM q", "WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 3 UNION ALL SELECT x + t.a FROM q, t WHERE x < 3 LIMIT 9) SELECT * FROM q",
		// UNION keeps what was there, by the collation of the first query.
		"WITH q(x) AS (SELECT 1 UNION SELECT (x + 1) % 4 FROM q) SELECT * FROM q", "WITH q(x) AS (SELECT 1 UNION SELECT (x + 1) % 4 FROM q UNION SELECT x * 2 % 7 FROM q) SELECT * FROM q", "WITH q(x) AS (SELECT b FROM t UNION SELECT 'B' FROM q) SELECT * FROM q", "WITH q(x) AS (SELECT 'b' UNION SELECT b FROM t, q) SELECT * FROM q", "WITH q(x) AS (SELECT 1 UNION ALL SELECT 1 UNION SELECT x + 1 FROM q WHERE x < 4) SELECT * FROM q", "WITH q(x) AS (SELECT 1 UNION SELECT x + 1.0 FROM q WHERE x < 4 UNION SELECT x + 1 FROM q WHERE x < 4) SELECT * FROM q",
		// The first part may be any query.
		"WITH q(x) AS (SELECT 1 INTERSECT SELECT 1 UNION SELECT x + 1 FROM q WHERE x < 4) SELECT * FROM q", "WITH q(x) AS (SELECT a FROM t EXCEPT SELECT 2 UNION ALL SELECT x + 1 FROM q WHERE x < 4) SELECT * FROM q", "WITH q(x) AS (SELECT a FROM t UNION SELECT a FROM u UNION SELECT x + 1 FROM q WHERE x < 4) SELECT * FROM q", "WITH q(x) AS (SELECT c FROM t GROUP BY c UNION ALL SELECT x + 1 FROM q WHERE x < 4) SELECT * FROM q", "WITH q(x) AS (SELECT DISTINCT b FROM t UNION SELECT x || 1 FROM q WHERE x NOT LIKE '%11') SELECT * FROM q", "WITH q(x) AS (SELECT a FROM (SELECT a FROM t ORDER BY b LIMIT 2) UNION ALL SELECT x + 1 FROM q WHERE x < 4) SELECT * FROM q", "WITH q(x) AS (SELECT a FROM (SELECT a FROM t ORDER BY b) UNION ALL SELECT x + 1 FROM q WHERE x < 4) SELECT * FROM q", "WITH q(x) AS (SELECT a FROM (SELECT a FROM t UNION ALL SELECT a FROM u) UNION ALL SELECT x + 1 FROM q WHERE x < 4) SELECT * FROM q",
		// Joins: the recursive table is opened by none, and is never NULL.
		"WITH q(x) AS (SELECT 1 UNION ALL SELECT t.a FROM t JOIN q ON t.a = q.x + 1) SELECT * FROM q", "WITH q(x, z) AS (SELECT 1, 0 UNION ALL SELECT q.x + 1, t.a * 10 + q.x FROM t LEFT JOIN q ON q.x = t.a WHERE q.x < 4) SELECT * FROM q", "WITH q(x, z) AS (SELECT 1, 0 UNION ALL SELECT q.x + 1, u.b FROM q LEFT JOIN u ON q.x = u.a WHERE q.x < 4) SELECT * FROM q", "WITH q(x, z) AS (SELECT 1, 0 UNION ALL SELECT q.x + 1, u.b FROM q RIGHT JOIN u ON q.x = u.a WHERE q.x < 4) SELECT * FROM q", "WITH q(x, z) AS (SELECT 1, 0 UNION ALL SELECT q.x + 1, u.b FROM u RIGHT JOIN q ON q.x = u.a WHERE q.x < 4) SELECT * FROM q", "WITH q(a, z) AS (SELECT 1, 0 UNION ALL SELECT a + 1, c FROM q JOIN t USING (a)) SELECT * FROM q",
		"WITH q(x) AS (SELECT 1 UNION ALL SELECT q.x + s.a FROM q, (SELECT a FROM t UNION ALL SELECT a FROM u) AS s WHERE q.x < 3) SELECT * FROM q", "WITH q(x) AS (SELECT 1 UNION ALL SELECT q.x + s.a FROM q, (SELECT a FROM t WHERE a > 1) AS s WHERE q.x < 3) SELECT * FROM q", "WITH q(x) AS (SELECT 1 UNION ALL SELECT q.x + 1 FROM w, q WHERE q.x < 3 AND w.c = q.x) SELECT * FROM q", "WITH q(x) AS (SELECT 1 UNION ALL SELECT q.x + 1 FROM w, e, q WHERE q.x < 3 AND w.c = q.x AND e.x = q.x) SELECT * FROM q",
		"WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 4 AND EXISTS (SELECT 1 FROM t WHERE t.a = q.x)) SELECT * FROM q", "WITH q(x) AS (SELECT 1 UNION ALL SELECT (SELECT min(a) FROM t WHERE a > q.x) FROM q WHERE x IS NOT NULL) SELECT * FROM q", "WITH q(x) AS (SELECT 1 UNION ALL SELECT DISTINCT q.x + 1 FROM q, t WHERE q.x < 3) SELECT * FROM q", "WITH q(x) AS (SELECT 1 UNION SELECT DISTINCT q.x + 1 FROM q, t WHERE q.x < 3) SELECT * FROM q",
		// How it is read: it is not merged, and no term of the WHERE moves into it.
		"WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 4) SELECT * FROM q JOIN q AS p ON p.x = q.x + 1", "WITH q(x) AS MATERIALIZED (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 4) SELECT * FROM q ORDER BY x DESC", "WITH q(x) AS NOT MATERIALIZED (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 4) SELECT * FROM q, q AS p", "WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 4) SELECT count(*), max(x) FROM q", "WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 4) SELECT x FROM q UNION ALL SELECT x + 1 FROM q", "WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 4) SELECT * FROM t WHERE a IN q AND c IN (SELECT x FROM q)", "WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 4) SELECT * FROM t LEFT JOIN q ON q.x = t.a", "WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 4) SELECT (SELECT max(x) FROM q WHERE x < t.a) FROM t", "WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 4) SELECT count(*) FROM q",
		"SELECT (WITH q(x) AS (SELECT t.a UNION ALL SELECT x + 1 FROM q WHERE x < 6) SELECT sum(x) FROM q) FROM t", "SELECT * FROM t WHERE c BETWEEN (WITH q(x) AS (SELECT t.a UNION SELECT x + 1 FROM q WHERE x < 3) SELECT sum(x) FROM q) AND 9",
		// UNION is estimated to leave fewer rows.
		"WITH q(x) AS (SELECT 1 UNION SELECT x + 1 FROM q WHERE x < 4) SELECT * FROM t AS s, q WHERE q.x = s.c AND s.b > 1", "WITH q(x) AS (SELECT 1 UNION SELECT t.a FROM q, t WHERE t.a = x AND x < 3) SELECT * FROM q, (SELECT DISTINCT a, b, c FROM t) AS s WHERE q.x = s.a",
		// The type of a column, which a recursive query reads while it is decided.
		"WITH q(x) AS (SELECT b FROM u UNION ALL SELECT x FROM q LIMIT 9) SELECT x FROM q", "WITH q(x) AS (SELECT 1 UNION ALL SELECT b FROM q, u UNION ALL SELECT x FROM q LIMIT 9) SELECT x FROM q", "WITH q(x) AS (SELECT 'a' UNION ALL SELECT b FROM q, t UNION ALL SELECT x FROM q LIMIT 9) SELECT x FROM q WHERE x > 1",
		// A subquery that is copied for each query of a UNION ALL.
		"WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 3 UNION ALL SELECT x + 2 FROM q WHERE x < 2) SELECT * FROM (SELECT a FROM t UNION ALL SELECT a FROM u) AS s JOIN q ON q.x = s.a", "WITH q(x) AS (SELECT 1 UNION SELECT x + 1 FROM q WHERE x < 3 UNION SELECT x + 2 FROM q WHERE x < 2) SELECT * FROM q JOIN (SELECT a FROM t UNION ALL SELECT a FROM u) AS s ON q.x = s.a",
		// One that reads another, or has its own WITH.
		"WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 4), p(y) AS (SELECT x FROM q UNION ALL SELECT y * 2 FROM p WHERE y < 9) SELECT * FROM p, q WHERE p.y = q.x", "WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 4), p(y) AS (SELECT 1 UNION ALL SELECT y + 1 FROM p, q WHERE y < 3 AND x = y) SELECT * FROM p", "WITH q(x) AS (WITH r(z) AS (SELECT DISTINCT 4) SELECT z - 3 FROM r UNION ALL SELECT x + 1 FROM q, r WHERE x < z) SELECT * FROM q", "WITH t(a) AS (SELECT 1 UNION ALL SELECT a + 1 FROM t WHERE a < 3) SELECT * FROM t", "WITH t(a) AS (SELECT a FROM main.t UNION ALL SELECT a + 1 FROM t WHERE a < 3) SELECT * FROM t",
		// ORDER BY says which row comes next: the deepest, the first one, ...
		"WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 2) SELECT * FROM q", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 2 DESC) SELECT * FROM q", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY y DESC, x) SELECT * FROM q", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY x) SELECT * FROM q", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 2 DESC, 1 DESC) SELECT * FROM q", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 1 DESC, 2 LIMIT 6) SELECT * FROM q", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY y LIMIT 4 OFFSET 2) SELECT * FROM q", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 2 DESC LIMIT 0) SELECT * FROM q",
		"WITH q(x, y) AS (SELECT a AS x, b AS y FROM t UNION ALL SELECT x + 1, CASE WHEN x > 1 THEN 'B' ELSE y END FROM q WHERE x < 4 ORDER BY y) SELECT * FROM q", "WITH q(x, y) AS (SELECT a AS x, b AS y FROM t UNION ALL SELECT x + 1, CASE WHEN x > 1 THEN 'B' ELSE y END FROM q WHERE x < 4 ORDER BY y COLLATE nocase) SELECT * FROM q", "WITH q(x, y) AS (SELECT a AS x, b AS y FROM t UNION ALL SELECT x + 1, CASE WHEN x > 1 THEN 'B' ELSE y END FROM q WHERE x < 4 ORDER BY 2 COLLATE nocase DESC, 1) SELECT * FROM q", "WITH q(x, y) AS (SELECT a AS x, b AS y FROM t UNION ALL SELECT x + 1, CASE WHEN x > 1 THEN 'B' ELSE y END FROM q WHERE x < 4 ORDER BY y COLLATE binary, x DESC) SELECT * FROM q", "WITH q(x, y) AS (SELECT a AS x, b AS y FROM t UNION ALL SELECT x + 1, CASE WHEN x > 1 THEN 'B' ELSE y END FROM q WHERE x < 4 ORDER BY b) SELECT * FROM q", "WITH q(x, y) AS (SELECT a AS x, b AS y FROM t UNION ALL SELECT x + 1, CASE WHEN x > 1 THEN 'B' ELSE y END FROM q WHERE x < 4 ORDER BY y NULLS LAST) SELECT * FROM q", "WITH q(x, y) AS (SELECT a AS x, b AS y FROM t UNION ALL SELECT x + 1, CASE WHEN x > 1 THEN 'B' ELSE y END FROM q WHERE x < 4 ORDER BY y DESC NULLS FIRST, x) SELECT * FROM q", "WITH q(x, y) AS (SELECT a AS x, b AS y FROM t UNION ALL SELECT x + 1, CASE WHEN x > 1 THEN 'B' ELSE y END FROM q WHERE x < 4 ORDER BY 2, 2, 1) SELECT * FROM q",
		"WITH q(x, y) AS (SELECT NULL AS x, 1 AS y UNION ALL SELECT y, y + 1 FROM q WHERE y < 5 UNION ALL SELECT NULL, y + 1 FROM q WHERE y < 5 ORDER BY x NULLS LAST, y DESC) SELECT * FROM q", "WITH q(x, y) AS (SELECT NULL AS x, 1 AS y UNION ALL SELECT y, y + 1 FROM q WHERE y < 5 UNION ALL SELECT NULL, y + 1 FROM q WHERE y < 5 ORDER BY x DESC NULLS FIRST) SELECT * FROM q",
		// The same with UNION, and with a first part that is merged or sorted.
		"WITH q(x, y) AS (SELECT b AS x, a AS y FROM t UNION SELECT 'B', y + 1 FROM q WHERE y < 4 ORDER BY 1) SELECT * FROM q", "WITH q(x, y) AS (SELECT b AS x, a AS y FROM t UNION SELECT 'B', y + 1 FROM q WHERE y < 4 ORDER BY 1 DESC, 2) SELECT * FROM q", "WITH q(x, y) AS (SELECT b AS x, a AS y FROM t UNION SELECT 'B', y + 1 FROM q WHERE y < 4 ORDER BY 2 DESC) SELECT * FROM q", "WITH q(x, y) AS (SELECT b AS x, a AS y FROM t UNION SELECT 'B', y + 1 FROM q WHERE y < 4 ORDER BY x COLLATE binary, y) SELECT * FROM q", "WITH q(x, y) AS (SELECT b AS x, a AS y FROM t UNION SELECT 'B', y + 1 FROM q WHERE y < 4 ORDER BY 2 LIMIT 3) SELECT * FROM q",
		"WITH q(x, y) AS (SELECT a, b FROM t UNION SELECT a, b FROM u UNION SELECT x + 1, y FROM q WHERE x < 4 ORDER BY 2, 1 DESC) SELECT * FROM q", "WITH q(x, y) AS (SELECT a, b FROM t EXCEPT SELECT a, b FROM u UNION ALL SELECT x + 1, y FROM q WHERE x < 4 ORDER BY 1 DESC) SELECT * FROM q", "WITH q(x, y) AS (SELECT c, count(*) FROM t GROUP BY c UNION ALL SELECT x + 1, y FROM q WHERE x < 4 ORDER BY y DESC, 1) SELECT * FROM q", "WITH q(x, y) AS (SELECT DISTINCT a, b FROM t UNION SELECT DISTINCT x + 1, t.b FROM q, t WHERE x < 3 ORDER BY 2 DESC, 1) SELECT * FROM q", "WITH q(x, y) AS (VALUES (1, 2), (3, 4), (2, 9) UNION ALL SELECT x + 1, y FROM q WHERE x < 4 ORDER BY 2 DESC) SELECT * FROM q",
		"WITH q(x, y) AS (SELECT 1, 1 UNION SELECT t.a, t.c FROM q, t WHERE t.a = x AND x < 3 ORDER BY 1) SELECT * FROM q, (SELECT DISTINCT a, b, c FROM t) AS s WHERE q.x = s.a", "WITH q(x, y) AS (SELECT 1, 1 UNION ALL SELECT x + 1, t.a FROM q, t WHERE t.a > x ORDER BY 2 DESC LIMIT 9) SELECT * FROM q",
		// It is not the order of the rows, which the query around it may need.
		"WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 1) SELECT * FROM q ORDER BY x", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 1) SELECT * FROM q ORDER BY x DESC", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 1) SELECT x, count(*) FROM q GROUP BY x", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 1) SELECT DISTINCT x FROM q", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 1) SELECT max(x), count(*) FROM q", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 1) SELECT count(*) FROM q", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 1) SELECT * FROM t JOIN q ON q.x = t.a ORDER BY t.a, q.x", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 1) SELECT * FROM q AS p, q WHERE p.x = q.x + 1", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 1) SELECT x FROM q UNION SELECT a FROM t", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 1) SELECT * FROM t WHERE a IN (SELECT x FROM q)", "WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 1) SELECT * FROM (SELECT x FROM q LIMIT 4) ORDER BY x",
		"INSERT INTO e WITH q(x, y) AS (SELECT 1 AS x, 0 AS y UNION ALL SELECT x * 2, y + 1 FROM q WHERE y < 3 UNION ALL SELECT x * 2 + 1, y + 1 FROM q WHERE y < 3 ORDER BY 2 DESC) SELECT x, y FROM q", "WITH q(x) AS (SELECT 2 UNION ALL SELECT x + 2 FROM q WHERE x < 8 ORDER BY 1 DESC) UPDATE t SET c = (SELECT count(*) FROM q) WHERE a IN q", "WITH q(x) AS (SELECT 2 UNION SELECT x + 2 FROM q WHERE x < 8 ORDER BY 1) DELETE FROM t WHERE a IN q",
		// In statements that write.
		"INSERT INTO e WITH q(x) AS (SELECT 1 UNION SELECT x + 1 FROM q WHERE x < 4) SELECT x, x * x FROM q", "WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 4) INSERT INTO e SELECT x, 'n' || x FROM q", "WITH q(x) AS (SELECT 9 UNION ALL SELECT q.x + 1 FROM e, q WHERE q.x < 11) INSERT INTO e SELECT x, 'n' || x FROM q", "WITH q(x) AS (SELECT 2 UNION ALL SELECT x + 2 FROM q WHERE x < 8) UPDATE t SET c = (SELECT count(*) FROM q) WHERE a IN q", "WITH q(x) AS (SELECT 2 UNION ALL SELECT x + 2 FROM q WHERE x < 8) DELETE FROM t WHERE a IN q",
	})
}

// TestRecursiveErrors compares the errors in recursive common table expressions.
func TestRecursiveErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	with := func(arms string) string { return "WITH q(x) AS (SELECT 1 UNION ALL " + arms + ") SELECT * FROM q" }
	stmts := []string{
		with("SELECT max(x) FROM q"), with("SELECT x FROM q GROUP BY x"), with("SELECT max(x) FROM q UNION ALL SELECT 2 FROM q"), with("SELECT 2 FROM q UNION ALL SELECT max(x) FROM q"), with("SELECT (SELECT max(q.x) FROM t) FROM q"), with("SELECT max(x) COLLATE nosuch FROM q"), with("SELECT max(x) FROM q LIMIT nosuch"), with("SELECT max(x) FROM q LIMIT (1, 2)"), with("SELECT max(x) FROM q ORDER BY 1"),
		with("SELECT x FROM q WHERE x IN (SELECT x FROM q)"), with("SELECT (SELECT x FROM q) FROM q"), with("SELECT 1 FROM q, (SELECT * FROM q)"), with("SELECT 1 FROM (SELECT * FROM q)"), with("SELECT 1 FROM q, q AS r"), with("SELECT 1 FROM q, r, q"), with("SELECT 1 FROM q UNION ALL SELECT 1 FROM q, q"), with("SELECT 1 FROM q, q UNION ALL SELECT 1 FROM q"), with("SELECT 1 FROM q UNION SELECT 1 FROM q"), with("SELECT 2 FROM q UNION ALL SELECT 1"), with("SELECT x FROM q INTERSECT SELECT x FROM q"),
		with("SELECT x, 1 FROM q"), with("SELECT zz FROM q"), with("SELECT rowid FROM q"), with("SELECT q.rowid FROM q"), with("SELECT q.x FROM q AS r"), with("SELECT main.q.x FROM q"), with("SELECT x FROM main.q"), with("SELECT x FROM q ORDER BY zz"), with("SELECT x FROM q ORDER BY 2"), with("SELECT zz FROM q ORDER BY 1"),
		with("SELECT x + 1 FROM q ORDER BY 1 COLLATE nosuch"), with("SELECT max(x) FROM q ORDER BY 1 COLLATE nosuch"), with("SELECT x FROM q ORDER BY 1, 0"), with("SELECT x FROM q ORDER BY x + 1"), with("SELECT x + 1 FROM q LIMIT 3 ORDER BY 1"), with("SELECT x + 1 FROM q ORDER BY 1 UNION ALL SELECT 3 FROM q"),
		"WITH q(x) AS (SELECT 1, 2 UNION ALL SELECT x, 1 FROM q) SELECT * FROM q", "WITH q(x, y) AS (SELECT 1 UNION ALL SELECT x, 1 FROM q) SELECT * FROM q", "WITH q AS (SELECT zz UNION ALL SELECT 1 FROM q) SELECT * FROM q", "WITH q AS (SELECT 1 UNION ALL SELECT 2 FROM q, nosuch) SELECT * FROM q", "WITH q AS (SELECT 1 FROM none UNION ALL SELECT 2 FROM q, nosuch) SELECT * FROM q", "WITH q AS (SELECT 1 FROM q UNION ALL SELECT 2 FROM q) SELECT * FROM q",
		// sqlite3 goes on to the other tables after an error in a recursive query, and
		// after one in a * of the first query.
		"WITH q AS (SELECT 1 UNION ALL SELECT 2 FROM q, nosuch) SELECT * FROM q, other", "WITH q AS (SELECT 1 FROM none UNION ALL SELECT 2 FROM q) SELECT * FROM q, other", "WITH q AS (SELECT 1 UNION ALL SELECT 2 FROM q, nosuch UNION ALL SELECT 3 FROM q, third) SELECT * FROM q", "WITH q AS (SELECT 1 UNION ALL SELECT r.* FROM q) SELECT * FROM q, other", "WITH q AS (SELECT r.* FROM t UNION ALL SELECT 1 FROM q) SELECT * FROM q", "WITH q AS (SELECT r.* FROM t UNION ALL SELECT 1 FROM q, nosuch) SELECT * FROM q", "WITH q AS (SELECT r.* FROM t UNION ALL SELECT 1 FROM q, nosuch) SELECT * FROM q, other", "WITH q AS (SELECT r.* FROM t UNION ALL SELECT s.* FROM q) SELECT * FROM q",
		// The order of the queries: first the last one.
		"WITH q(x) AS (SELECT zz UNION ALL SELECT yy FROM q UNION ALL SELECT xx FROM q) SELECT * FROM q",
		// Not the table of the WITH that is not read.
		"WITH q(x) AS (SELECT max(1) UNION ALL SELECT max(x) FROM q) SELECT 1",
		"CREATE VIEW r1 AS WITH q(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM q WHERE x < 4) SELECT x, x * 2 AS y FROM q", "SELECT * FROM r1", "SELECT * FROM r1, t WHERE x = a", "CREATE VIEW r2 AS WITH q(x) AS (SELECT a FROM t UNION SELECT x + 1 FROM q WHERE x < 4) SELECT x FROM q LIMIT 5", "SELECT sum(x) FROM r2", "SELECT * FROM r2 AS a, r2 AS b", "CREATE VIEW r3 AS WITH q(x) AS (SELECT 1 UNION ALL SELECT max(x) FROM q) SELECT x FROM q", "SELECT * FROM r3",
	}
	compareWrites(t, flattenSetup, stmts, func(s, err, want string) { t.Errorf("%s: %s, want %s", s, err, want) })

	// The limit of the cursors, one of which is that of the recursive table.
	stmts = nil
	for n := 80; n <= 90; n++ {
		sub := func(n int) string { return "(SELECT 1 FROM (SELECT 1 FROM t" + strings.Repeat(", t", n-1) + "))" }
		stmts = append(stmts, fmt.Sprintf("WITH q(x) AS (SELECT 1 UNION ALL SELECT 2 FROM q) SELECT zz FROM %s, q", strings.Repeat(sub(180)+", ", 5)+sub(n)))
	}
	compareWrites(t, flattenSetup, stmts, func(s, err, want string) { t.Errorf("%.100s: %s, want %s", s, err, want) })
}

// TestRecursiveData compares the files after statements that make many rows, as
// the other tests have sqlite3 make them.
func TestRecursiveData(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	compareWrites(t, "CREATE TABLE t(a, b); CREATE TABLE k(a INTEGER PRIMARY KEY, b TEXT); CREATE INDEX kb ON k(b);", []string{
		"WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 20000) INSERT INTO t SELECT x, 'row ' || x FROM c",
		"WITH RECURSIVE c(x) AS (SELECT 1 UNION SELECT (x * 7 + 3) % 4001 FROM c) INSERT INTO k SELECT x, x || 'k' FROM c",
		// A long queue: each row adds two.
		"WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x * 2 FROM c WHERE x < 20000 UNION ALL SELECT x * 2 + 1 FROM c WHERE x < 20000) INSERT INTO t SELECT x, NULL FROM c",
		"WITH RECURSIVE c(x, y) AS (SELECT 1, 1 UNION ALL SELECT x * 2, x % 7 FROM c WHERE x < 20000 UNION ALL SELECT x * 2 + 1, x % 5 FROM c WHERE x < 20000 ORDER BY y, x DESC) INSERT INTO t SELECT x, y FROM c",
		"WITH RECURSIVE c(x) AS (SELECT max(a) FROM k UNION ALL SELECT (SELECT max(a) FROM k WHERE a < x) FROM c WHERE x IS NOT NULL LIMIT 300) DELETE FROM k WHERE a IN c",
	}, func(s, err, want string) { t.Errorf("%s: %s, want %s", s, err, want) })
}

// TestRecursiveRandom compares random recursive common table expressions.
func TestRecursiveRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *recursiveFrom; seed < *recursiveFrom+*recursiveSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			g := recursiveGen{rand.New(rand.NewSource(int64(seed)))}
			var stmts []string
			for range 60 {
				stmts = append(stmts, g.statement())
			}
			compareCompiled(t, flattenSetup+"INSERT INTO e VALUES (1, 2), (2, 'b'), (NULL, 3);", stmts)
		})
	}
}

// recursiveGen makes statements that read a recursive common table expression q(n, a, b),
// where n counts up to a limit.
type recursiveGen struct{ *rand.Rand }

func (g recursiveGen) pick(s ...string) string { return s[g.Intn(len(s))] }

// maybe is one of s half of the time, else "".
func (g recursiveGen) maybe(s ...string) string {
	if g.Intn(2) == 0 {
		return ""
	}
	return g.pick(s...)
}

func (g recursiveGen) table() string {
	return g.pick("t", "u", "v1", "(SELECT a, b FROM u)", "(SELECT DISTINCT a, c AS b FROM t)", "(SELECT a, b FROM t UNION ALL SELECT a, b FROM u)", "(SELECT a, b FROM u UNION SELECT c, a FROM t)", "(SELECT c AS a, count(*) AS b FROM t GROUP BY c)", "(SELECT x AS a, y AS b FROM e LIMIT 2)", "(SELECT a, b FROM t ORDER BY b)", "w JOIN e ON w.c = e.x JOIN t")
}

func (g recursiveGen) setup() string {
	one := func() string {
		return g.pick("SELECT 1, a, b FROM t", "SELECT 1, a, b FROM u", "SELECT 1, 2, 'x'", "SELECT 1, 1, 2", "VALUES (1, 2, 'x'), (1, 3, 'B')", "SELECT 1, c, a FROM w", "SELECT count(*), c, max(b) FROM t GROUP BY c", "SELECT DISTINCT 1, a, b FROM "+g.table()+" AS z", "SELECT 1, a, b FROM "+g.table()+" AS z WHERE a > 1", "SELECT 1, CAST(a AS TEXT), b COLLATE nocase FROM u")
	}
	s := one()
	for g.Intn(3) == 0 {
		s += g.pick(" UNION ALL ", " UNION ", " INTERSECT ", " EXCEPT ") + one()
	}
	return s
}

func (g recursiveGen) arm() string {
	on := g.pick("q.a = z.a", "z.b = q.b", "z.a > q.a", "q.n = z.a", "z.a = q.n + 1 AND z.b IS NOT NULL", "1")
	var from string
	two := true
	switch g.Intn(8) {
	case 0, 1, 2:
		from, two = "q", false
	case 3:
		from = "q, " + g.table() + " AS z"
	case 4:
		from = g.table() + " AS z, q"
	case 5:
		from = "q" + g.pick(" JOIN ", " LEFT JOIN ", " RIGHT JOIN ", " FULL JOIN ", " CROSS JOIN ") + g.table() + " AS z ON " + on
	case 6:
		from = g.table() + " AS z" + g.pick(" JOIN ", " LEFT JOIN ", " RIGHT JOIN ", " FULL JOIN ", " CROSS JOIN ") + "q ON " + on
	case 7:
		from = "q JOIN u AS y ON y.a = q.a" + g.pick(" JOIN ", " LEFT JOIN ") + g.table() + " AS z ON " + on
	}
	col := func() string {
		if two && g.Intn(2) == 0 {
			return g.pick("z.a", "z.b", "z.a + q.a", "q.a || z.b", "CASE WHEN z.a IS NULL THEN q.n ELSE z.a END")
		}
		return g.pick("q.a", "q.b", "q.a + 1", "q.b || q.n", "q.n", "q.a % 3", "NULL", "CASE WHEN q.b = 'b' THEN 'B' ELSE q.b END", "(SELECT max(a) FROM t WHERE a < q.a)", "q.a IN (SELECT a FROM u)", "'c'")
	}
	where := fmt.Sprintf(" WHERE q.n < %d", 2+g.Intn(3))
	if two {
		where = fmt.Sprintf(" WHERE q.n < %d", 2+g.Intn(2))
	}
	for g.Intn(3) == 0 {
		where += " AND " + g.pick("q.a > 1", "q.b > 'a'", "q.a IS NOT NULL", on, "EXISTS (SELECT 1 FROM t WHERE t.a = q.a)", "q.a IN (SELECT a FROM u)", "q.b LIKE 'b%'", "(q.a = 2 OR q.b = 'x')", "q.a BETWEEN 1 AND 3")
		if !two && strings.Contains(where, "z.") {
			where = " WHERE q.n < 3"
		}
	}
	return "SELECT " + g.maybe("DISTINCT ", "") + g.pick("q.n + 1", "n + 1") + ", " + col() + ", " + col() + " FROM " + from + where
}

func (g recursiveGen) statement() string {
	op := g.pick(" UNION ALL ", " UNION ")
	q := g.setup() + op + g.arm()
	for g.Intn(4) == 0 {
		q += op + g.arm()
	}
	q += g.maybe(" ORDER BY " + g.pick("1", "1 DESC", "2", "3", "2 DESC", "b", "1 DESC, 3", "3 COLLATE nocase", "3 COLLATE binary DESC, 2", "2 NULLS LAST", "3 DESC NULLS FIRST, 1", "2, 3, 1 DESC"))
	q += g.maybe(" LIMIT 7", " LIMIT 20", " LIMIT 5 OFFSET 2", " LIMIT 3 * 4", " LIMIT 1", " LIMIT -1 OFFSET 3")
	with := "WITH q(n, a, b) AS " + g.maybe("", "MATERIALIZED ", "NOT MATERIALIZED ") + "(" + q + ") "
	if g.Intn(6) == 0 {
		with = strings.TrimSuffix(with, " ") + ", r(n, a, b) AS (SELECT 1, a, b FROM q UNION SELECT r.n + 1, r.a, " + g.pick("q.b", "r.n") + " FROM r" + g.pick(", q WHERE r.a = q.n AND", " WHERE") + " r.n < 3 LIMIT 30) "
		if g.Intn(2) == 0 {
			return with + "SELECT * FROM r" + g.maybe(" JOIN q ON q.a = r.a") + " LIMIT 40"
		}
	}
	return with + g.pick("SELECT * FROM q", "SELECT a FROM q WHERE b > 'a' OR a = 2", "SELECT n, b FROM q WHERE a > 1", "SELECT q.n, t.b FROM q JOIN t ON t.a = q.a", "SELECT * FROM t LEFT JOIN q ON q.a = t.a", "SELECT * FROM q JOIN q AS p ON p.a = q.a AND p.n = q.n + 1 LIMIT 50", "SELECT * FROM q, q AS p LIMIT 50", "SELECT count(*), sum(n), max(b) FROM q", "SELECT DISTINCT a, b FROM q", "SELECT * FROM q ORDER BY b, a, n", "SELECT a, count(*) FROM q GROUP BY a", "SELECT * FROM t WHERE a IN (SELECT a FROM q)", "SELECT a, (SELECT max(b) FROM q WHERE q.a = u.a) FROM u", "SELECT * FROM q UNION SELECT 1, a, b FROM u", "SELECT a FROM q EXCEPT SELECT a FROM t", "SELECT s.a, q.b FROM (SELECT a FROM t UNION ALL SELECT a FROM u) AS s, q WHERE q.a = s.a", "SELECT * FROM (SELECT a, b FROM q LIMIT 9) WHERE a < 4", "SELECT * FROM q RIGHT JOIN u ON u.a = q.a", "INSERT INTO e SELECT a, b FROM q LIMIT 20", "DELETE FROM u WHERE a IN (SELECT n FROM q)", "UPDATE e SET y = (SELECT max(a) FROM q) WHERE x IN (SELECT a FROM q)")
}
