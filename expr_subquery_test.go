package sqlite3utils_test

import (
	"flag"
	"fmt"
	"math/rand"
	"regexp"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// TestExprSubquery compares SELECTs with subqueries in their expressions that
// read no table of the query around them.
func TestExprSubquery(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	stmts := []string{
		// The value, NULL without a row, and LIMIT, OFFSET, DISTINCT and ORDER BY.
		"SELECT (SELECT 1)", "SELECT (SELECT a FROM t WHERE a > 90)", "SELECT (SELECT max(a) FROM u), (SELECT c FROM t GROUP BY c HAVING count(*) > 0)",
		"SELECT (SELECT a FROM t LIMIT 0), (SELECT a FROM t LIMIT 1), (SELECT a FROM t LIMIT 2+1), (SELECT a FROM t LIMIT -1), (SELECT a FROM t LIMIT 5)", "SELECT (SELECT a FROM t LIMIT 1 OFFSET 2), (SELECT a FROM t LIMIT 0 OFFSET 2)",
		"SELECT (SELECT DISTINCT c FROM t LIMIT 1 OFFSET 1), (SELECT DISTINCT c FROM t LIMIT 1 OFFSET 9), (SELECT DISTINCT c FROM t LIMIT 3)", "SELECT (SELECT b FROM t ORDER BY c DESC), (SELECT b FROM t ORDER BY c || 'x' LIMIT 1 OFFSET 1), (SELECT b FROM t ORDER BY c || 'x' LIMIT 1 OFFSET 9)",
		"SELECT (SELECT DISTINCT b FROM t ORDER BY c || 'x' LIMIT 1 OFFSET 9), (SELECT DISTINCT b FROM t ORDER BY c || 'x' LIMIT 4 OFFSET 1)", "SELECT (SELECT a FROM t LIMIT (SELECT 1) OFFSET (SELECT 2)), a FROM u LIMIT (SELECT 2)", "SELECT (SELECT (SELECT (SELECT max(a) FROM t)))",
		// EXISTS.
		"SELECT EXISTS (SELECT 1), EXISTS (SELECT * FROM t WHERE a > 90), NOT EXISTS (SELECT a, b FROM t ORDER BY b), EXISTS (SELECT DISTINCT b FROM t ORDER BY c LIMIT 3)", "SELECT EXISTS (SELECT count(*) FROM t WHERE a > 90), EXISTS (SELECT 1 FROM t GROUP BY b LIMIT 0), EXISTS (SELECT a FROM t LIMIT 1 OFFSET 9)",
		"SELECT EXISTS (SELECT * FROM v2), EXISTS (SELECT * FROM agg), EXISTS (SELECT p FROM v2 ORDER BY q)", "SELECT a FROM t WHERE NOT EXISTS (SELECT 1 FROM t WHERE a = 99)", "SELECT a FROM t WHERE EXISTS (SELECT 1) AND a > 1", "SELECT a FROM t WHERE EXISTS (SELECT count(*) FROM t) AND b", "SELECT a FROM t WHERE EXISTS (SELECT 1 FROM v1 LIMIT 1)",
		"SELECT a FROM t WHERE EXISTS (SELECT 1 FROM u) OR a = 1", "SELECT a FROM t WHERE EXISTS (SELECT 1 FROM u) = 1", "SELECT a FROM t WHERE EXISTS (SELECT 1 FROM v1)", "SELECT a FROM t WHERE EXISTS (SELECT 1 FROM u) LIMIT 2 OFFSET 1",
		// Operators: the operand without a subquery comes first.
		"SELECT c = (SELECT 1), (SELECT 1) = c, c + (SELECT 1), (SELECT 1) + c, a + (SELECT 1), (SELECT 1) - a, (SELECT NULL) || (SELECT 1) FROM t", "SELECT c IS (SELECT 1), (SELECT NULL) IS NOT c, (SELECT 1) IS NULL, (SELECT NULL) NOTNULL, -(SELECT 1), ~(SELECT 1), NOT (SELECT 1) FROM t",
		"SELECT c AND (SELECT 1), (SELECT 1) AND c, c OR (SELECT 1), (SELECT 0) OR c, (SELECT 0) AND (SELECT 1), (c AND (SELECT 1)) OR (SELECT NULL) FROM t", "SELECT c AND ((SELECT 1), a) = (c, 2), c AND (a, (SELECT 1)) = (2, c) FROM t", "SELECT a FROM t WHERE (SELECT 1) AND c > 1 OR (SELECT 0)", "SELECT a FROM t WHERE NOT ((SELECT 1) AND c > 1)", "SELECT a FROM t WHERE NOT ((SELECT 0) OR c > 1)", "SELECT a FROM t WHERE NOT (c < (SELECT 2))", "SELECT a FROM t WHERE (c < (SELECT 2)) IS NOT TRUE",
		"SELECT CASE WHEN c > (SELECT 1) THEN (SELECT 'x') ELSE (SELECT 'y') END, CASE (SELECT 1) WHEN c THEN 1 WHEN (SELECT 1) THEN 2 END, CASE c WHEN (SELECT 1) THEN 5 END FROM t", "SELECT c BETWEEN (SELECT 1) AND 3, (SELECT 2) BETWEEN c AND (SELECT 5) FROM t", "SELECT a FROM t WHERE a BETWEEN (SELECT 2) AND (SELECT 3)",
		"SELECT CAST((SELECT b FROM t) AS INT), (SELECT b FROM t) COLLATE nocase = 'B', b LIKE (SELECT 'B%'), b LIKE (SELECT b FROM t) FROM t", "SELECT (SELECT b FROM t) = 'B', 'B' = (SELECT b FROM t), (SELECT a FROM w) = 1, (SELECT a FROM u) = '1', (SELECT (SELECT a FROM u)) = '1'",
		"SELECT (SELECT a FROM t LIMIT '0'), (SELECT a FROM t LIMIT (SELECT '0')), (SELECT a FROM t LIMIT '2')",
		// IN lists that are not constant.
		"SELECT a IN (EXISTS (SELECT 1)), a IN (1 + (SELECT 1)) FROM t",
		"SELECT 1 IN ((SELECT 1), 2), a IN (1, (SELECT 2), 3), (SELECT 1) IN (1, 2, 3), (SELECT c FROM t) IN (3, 'x', NULL) FROM t", "SELECT a FROM t WHERE a IN ((SELECT 1), 2, 3)", "SELECT a FROM t WHERE b IN ('a', (SELECT 'b'), 'x') ORDER BY b", "SELECT a FROM t WHERE c IN (1, 3, (SELECT 2.5)) AND b IN ((SELECT 'b'), 'q')",
		// Terms of WHERE, indexes and the OR optimization.
		"SELECT a FROM t WHERE (SELECT 1)", "SELECT 1 WHERE (SELECT 1)", "SELECT a FROM t WHERE (SELECT 0) AND 1 = 2", "SELECT a FROM t WHERE a = (SELECT 2)", "SELECT a FROM t WHERE b = (SELECT 'B') AND c > (SELECT 0)", "SELECT a FROM t WHERE rowid > (SELECT 1) AND rowid < (SELECT 4)", "SELECT a FROM t WHERE a = (SELECT 1) OR b = (SELECT 'x')", "SELECT a FROM t WHERE (a = 1 OR b = 'x') AND c > (SELECT 0)",
		"SELECT a FROM t WHERE a = (SELECT 1) AND b = a", "SELECT a FROM t WHERE c = (SELECT 1) ORDER BY b", "SELECT a FROM t WHERE (a, c) = ((SELECT 1), 3)", "SELECT a FROM t WHERE (a, c) > ((SELECT 1), (SELECT 1))", "SELECT a FROM t WHERE ((SELECT 1), a) = (1, 2)", "SELECT ((SELECT 1), a) = (c, 2), (c, 2) < ((SELECT 1), a), (a, (SELECT 1)) >= (c, c) FROM t", "SELECT a FROM t WHERE ((SELECT 1), a) > (c, 2) AND (c, a) <> ((SELECT 1), 1)",
		// GROUP BY, HAVING, ORDER BY and aggregates.
		"SELECT count(*), (SELECT 1) FROM t GROUP BY (SELECT 1)", "SELECT c, max(a) + (SELECT 1) FROM t GROUP BY c HAVING max(a) > (SELECT 1)", "SELECT c FROM t GROUP BY c HAVING (SELECT 1)", "SELECT sum((SELECT 2)), sum(a + (SELECT 2)), count((SELECT NULL)) FROM t", "SELECT a FROM t ORDER BY (SELECT 1), c", "SELECT a FROM t ORDER BY c + (SELECT 1) DESC LIMIT (SELECT 3)",
		"SELECT max(a), (SELECT max(a) FROM u) FROM t WHERE a < (SELECT max(a) FROM u) + 1", "SELECT DISTINCT (SELECT 1), c IS NULL FROM t", "SELECT DISTINCT c FROM t ORDER BY c, (SELECT 1)", "SELECT sum(a IN (1, 2, 3, 4)), sum(b IN (1, a)) FROM t", "SELECT a IN (1, 2, 3, 4), a > (SELECT 1) FROM t GROUP BY a HAVING a + (SELECT 1)", "SELECT count(*) FROM t WHERE (SELECT 1)", "SELECT min(c) FROM t WHERE c > (SELECT 0)",
		// Aliases: the copies share the subroutine.
		"SELECT (SELECT max(a) FROM t) AS x, c FROM t WHERE x = 8 ORDER BY x", "SELECT (SELECT 1) AS x FROM t GROUP BY x HAVING x", "SELECT c, (SELECT 1) AS x FROM t WHERE c = x OR x = c", "SELECT (SELECT 1) AS x FROM t WHERE c + x AND x + c",
		// With FROM subqueries and views, in and around.
		"SELECT x FROM (SELECT (SELECT 1) AS x, a FROM t) WHERE a > x", "SELECT x + x FROM (SELECT (SELECT max(a) FROM t) AS x FROM t)", "SELECT x FROM (SELECT DISTINCT (SELECT 1) AS x, a FROM t) WHERE a > (SELECT 1)", "SELECT * FROM (SELECT a, b FROM t WHERE a > (SELECT 1) LIMIT 3) WHERE a = (SELECT 2)", "SELECT x FROM (SELECT (SELECT a FROM v1 LIMIT 1) AS x FROM v3)",
		"SELECT (SELECT y FROM nested), (SELECT max(q) FROM (SELECT * FROM v2 LIMIT 2)), (SELECT n FROM agg WHERE c = 3)", "SELECT (SELECT a FROM (SELECT a, b FROM t ORDER BY b)), (SELECT a FROM v1 WHERE a > (SELECT p FROM v2))", "SELECT x FROM (SELECT (SELECT a FROM u) AS x FROM t ORDER BY a) WHERE x = '1'", "SELECT x COLLATE nocase FROM (SELECT (SELECT b FROM t) AS x FROM u) WHERE x = 'B'",
		"SELECT * FROM (SELECT (SELECT 1) AS x FROM t) ORDER BY x", "SELECT 1 FROM (SELECT EXISTS (SELECT 1 FROM t) AS x FROM u) WHERE x", "SELECT c FROM (SELECT * FROM t) WHERE c = (SELECT 1) AND c = 1",
		"SELECT a FROM (SELECT DISTINCT * FROM u) WHERE a = (SELECT 1) AND a = 2.5",
		// ISNULL of a column that has no NULL is constant only in a WHERE in a WHERE.
		"SELECT (SELECT 1 FROM t WHERE a IS NULL) FROM t", "SELECT 1 FROM t WHERE (SELECT 1 FROM t WHERE a IS NULL)", "SELECT (SELECT 1 FROM t WHERE (SELECT 1 FROM t WHERE a IS NULL)) FROM t", "SELECT 1 LIMIT (SELECT 1 FROM t WHERE a NOTNULL)",
		// How often a subquery is expected to run has a part in its plan.
		"SELECT (SELECT c FROM t WHERE c > 0 GROUP BY a) FROM t", "SELECT (SELECT c FROM t WHERE b = 'x' GROUP BY a) FROM (SELECT * FROM u LIMIT 2)", "SELECT (SELECT p FROM (SELECT p FROM v2 LIMIT 3) WHERE p = 1) FROM t", "SELECT (SELECT n FROM agg WHERE n = 1) FROM t WHERE a = 1", "SELECT (SELECT n FROM agg WHERE n = 1) FROM (SELECT DISTINCT c FROM t LIMIT 1)", "SELECT a FROM t WHERE a IN (1, (SELECT n FROM agg WHERE n = 1))",
		"SELECT 1 FROM (SELECT DISTINCT 1 AS k, x FROM (SELECT c AS x FROM t LIMIT 1) WHERE NOT x) WHERE k = (SELECT count(*) FROM (SELECT 1 AS a, (SELECT max(a) FROM v1) AS b) WHERE a IN (b, 2))",
		// The same name inside is that of the table inside.
		"SELECT a, (SELECT a FROM u), (SELECT u.a FROM u) FROM t", "SELECT (SELECT t.a FROM t WHERE t.b = 'x') FROM t",
	}
	comparePlans(t, flattenSetup, stmts)
	// Without WHERE EXISTS, the names of the columns.
	diffQueries(t, sqlitecli.NewDB(t, flattenSetup), []string{"SELECT (SELECT  1), EXISTS (SELECT 1 ), (SELECT a AS z FROM t), * FROM (SELECT (SELECT 1), a FROM t)"})
	comparePlans(t, "CREATE TABLE t(a, b, c); CREATE INDEX tc ON t(c); INSERT INTO t VALUES (1, 1, 1), (2, 1, 2); ANALYZE;",
		[]string{"SELECT * FROM t WHERE b = (SELECT 1)"})
}

// TestCorrelated compares SELECTs with subqueries that read the queries around
// them.
func TestCorrelated(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	stmts := []string{
		// Columns, the rowid and aliases of the queries around, the nearest first.
		"SELECT (SELECT a) FROM t", "SELECT (SELECT t.a FROM u) FROM t", "SELECT (SELECT (SELECT c)) FROM t", "SELECT a, (SELECT rowid), (SELECT t.oid FROM v1) FROM t", "SELECT (SELECT rowid FROM v1) FROM t", "SELECT 1 AS k, (SELECT 1) FROM t WHERE (SELECT k)",
		"SELECT a + 1 AS k FROM t WHERE (SELECT k * 2) AND (SELECT max(u.a + k) FROM u) > 4 ORDER BY (SELECT -k)", "SELECT a AS c, (SELECT c), (SELECT 7 AS a FROM u WHERE a = 7) FROM t", "SELECT (SELECT (SELECT count(*) FROM w WHERE w.c < t.a AND w.c < u.a) FROM u WHERE u.a <= t.a ORDER BY b DESC) FROM t", "SELECT (SELECT b FROM u WHERE u.a = t.a), (SELECT main.t.b) FROM t",
		"SELECT (SELECT 1) AS k FROM t WHERE (SELECT k)", "SELECT a + (SELECT c) AS k FROM t WHERE (SELECT k FROM u) ORDER BY k",
		// Searches with values from outside, and values that are fixed or cannot be NULL.
		"SELECT a, (SELECT x.b FROM t x WHERE x.a = t.a), (SELECT max(x.a) FROM t x WHERE x.a < t.a), (SELECT min(x.c) FROM t x WHERE x.c > t.c) FROM t", "SELECT a, (SELECT x.b FROM t x WHERE x.b = t.b AND x.a > t.a ORDER BY x.a DESC), (SELECT count(*) FROM t x WHERE x.c = t.c AND x.b = t.b) FROM t", "SELECT a, (SELECT b FROM u WHERE b = t.a), (SELECT c FROM w WHERE a = t.b) FROM t",
		"SELECT a, (SELECT count(*) FROM t x WHERE x.b = t.b OR x.a = t.a), (SELECT count(*) FROM t x WHERE x.a = t.a OR t.a = x.a + 1), (SELECT count(*) FROM t x WHERE t.a = x.a OR x.a = 3) FROM t", "SELECT a, (SELECT count(*) FROM t x WHERE t.b = x.b AND t.b = 'B'), (SELECT count(*) FROM t x WHERE t.b = 'B' AND t.b = x.b AND x.a > 0), (SELECT count(*) FROM t x WHERE x.a = t.c AND t.c = 1) FROM t",
		"SELECT (SELECT count(*) FROM u WHERE a < t.a AND b > t.a), (SELECT count(*) FROM u WHERE a BETWEEN t.a AND t.a + 1), (SELECT count(*) FROM t x WHERE x.c BETWEEN t.c AND t.a), (SELECT count(*) FROM t x WHERE x.b LIKE t.b), (SELECT count(*) FROM t x WHERE t.b LIKE 'b%') FROM t", "SELECT (SELECT count(*) FROM t x WHERE (x.c, x.b) = (t.c, t.b)), (SELECT count(*) FROM t x WHERE (x.c, x.b) > (t.c, t.b)), (SELECT count(*) FROM t x WHERE (t.a, x.b) < (x.a, t.b)) FROM t",
		"SELECT (SELECT 1 FROM t x WHERE t.a IS NULL), (SELECT 1 FROM t x WHERE t.a NOTNULL AND x.a > t.a), (SELECT 1 FROM t x WHERE t.c NOTNULL AND t.c IS NOT x.c) FROM t", "SELECT 1 FROM t WHERE (SELECT 1 FROM u WHERE t.a IS NULL)", "SELECT 1 FROM t WHERE (SELECT 1 FROM u WHERE t.a NOTNULL)", "SELECT 1 FROM t WHERE (SELECT 1 FROM u WHERE t.c NOTNULL)", "SELECT a IN (1, (SELECT t.c), 3), t.a IN ((SELECT a), 9) FROM t", "SELECT (SELECT count(*) FROM t x WHERE x.a IN (t.a, 2)), (SELECT count(*) FROM t x WHERE t.a IN (x.a, 2)) FROM t",
		// Terms of WHERE: those with a correlated subquery come last.
		"SELECT a FROM t WHERE c > (SELECT min(x.c) FROM t x WHERE x.b = t.b) AND a > 0", "SELECT a FROM t WHERE (SELECT x.a FROM t x WHERE x.a = t.a) AND (SELECT 1) AND c > 0", "SELECT b FROM t WHERE (SELECT x.a FROM t x WHERE x.b = t.b) AND c > 1 AND b > 'a' AND a + 1", "SELECT c, b FROM t WHERE (SELECT x.a FROM t x WHERE x.b = t.b) AND c > 1 AND b", "SELECT a FROM t WHERE (SELECT (SELECT u.a) FROM u) AND a > 1 AND c", "SELECT a FROM t WHERE NOT EXISTS (SELECT 1 FROM t x WHERE x.a = t.a + 1) AND b", "SELECT a FROM t WHERE a = (SELECT max(x.a) FROM t x WHERE x.b = t.b)",
		"SELECT a FROM t WHERE a = 2 AND (SELECT x.a FROM t x WHERE x.a = t.a)", "SELECT a FROM t WHERE c = 1 AND (SELECT count(*) FROM t x WHERE x.c = t.c AND t.c IS NOT NULL)", "SELECT a FROM t WHERE c = 1 AND EXISTS (SELECT 1 FROM u WHERE u.a = t.a LIMIT 1)", "SELECT a FROM t WHERE c = 1 OR (SELECT u.a FROM u WHERE u.a = t.a) = 3",
		// Columns of an index alone, read in the subquery too.
		"SELECT b FROM t WHERE (SELECT count(*) FROM u WHERE u.a = t.c)", "SELECT (SELECT t.b FROM u) FROM t WHERE b > 'a'", "SELECT (SELECT t.c FROM u) FROM t WHERE b > 'a'", "SELECT b, (SELECT count(*) FROM u WHERE u.a < t.a) FROM t ORDER BY b",
		// ORDER BY, DISTINCT, LIMIT and aggregates.
		"SELECT a FROM t ORDER BY (SELECT count(*) FROM t x WHERE x.b < t.b), a DESC", "SELECT a FROM t ORDER BY (SELECT t.c), a LIMIT 2", "SELECT DISTINCT (SELECT t.c IS NULL) FROM t", "SELECT (SELECT x.a FROM t x ORDER BY t.c, x.b LIMIT 1 OFFSET 1), (SELECT x.a FROM t x ORDER BY x.c = t.c DESC, x.a) FROM t", "SELECT (SELECT DISTINCT t.c FROM u ORDER BY 1) FROM t",
		"SELECT a, (SELECT sum(x.a + t.a) FROM t x), (SELECT max(x.a) + t.a FROM t x), (SELECT count(*) + t.a), (SELECT max(x.a + t.a) FROM t x), (SELECT count(DISTINCT x.c + t.a) FROM t x) FROM t", "SELECT a, (SELECT x.c + t.a FROM t x GROUP BY x.c, t.a HAVING count(*) > t.a - 3) FROM t", "SELECT (SELECT t.a FROM u GROUP BY t.a), (SELECT t.a FROM u GROUP BY 1), (SELECT t.a FROM u GROUP BY u.a), (SELECT t.a + 1 FROM u GROUP BY t.a) FROM t", "SELECT count(*), max(a) FROM t WHERE (SELECT u.a FROM u WHERE u.a = t.a)",
		// FROM subqueries and views, in and around.
		"SELECT a FROM v1 WHERE (SELECT count(*) FROM u WHERE u.a < v1.a)", "SELECT p, (SELECT count(*) FROM w WHERE w.c = p) FROM v2", "SELECT c, (SELECT count(*) FROM t WHERE t.c < agg.n) FROM agg", "SELECT x, (SELECT x), (SELECT max(a + x) FROM u) FROM (SELECT a + c AS x FROM t)", "SELECT x, (SELECT x), (SELECT max(a + x) FROM u) FROM (SELECT DISTINCT a + c AS x FROM t)", "SELECT (SELECT y FROM (SELECT x AS y FROM u)) FROM (SELECT b AS x FROM t)",
		"SELECT * FROM (SELECT a, (SELECT b FROM u WHERE u.a = t.a) AS z FROM t LIMIT 3) WHERE z IS NULL", "SELECT * FROM (SELECT a, (SELECT b FROM u WHERE u.a = t.a) AS z FROM t) WHERE z > 1 AND a", "SELECT a FROM (SELECT a, c FROM t LIMIT 4) AS s WHERE c = (SELECT x.c FROM t x WHERE x.a = s.a) AND a > 1", "SELECT a FROM (SELECT DISTINCT a, c FROM t) AS s WHERE (SELECT u.a FROM u WHERE u.a = s.a) AND (SELECT 1) AND c",
		"SELECT (SELECT max(q) FROM (SELECT x.a + t.a AS q FROM t x LIMIT 2)), (SELECT q FROM (SELECT DISTINCT x.a + t.a AS q, t.b FROM t x) WHERE q > t.a) FROM t", "SELECT (SELECT q FROM (SELECT x.a AS q, x.b, t.c FROM t x LIMIT 2)), (SELECT q FROM (SELECT x.a AS q, x.b FROM t x LIMIT 2)) FROM t", "SELECT (SELECT q FROM (SELECT DISTINCT x.a AS q, t.c AS r FROM t x) WHERE q = 1) FROM t", "SELECT (SELECT q FROM (SELECT DISTINCT q, p FROM v2) WHERE q = t.a AND p = 1) FROM t WHERE a = 1",
		// The columns of a FROM subquery have no affinity yet for one in an expression.
		"SELECT (SELECT x FROM (SELECT y AS x)) FROM (SELECT DISTINCT b AS y FROM u)", "SELECT (SELECT x = '1' FROM (SELECT y AS x)) FROM (SELECT DISTINCT a AS y FROM u)", "SELECT (SELECT x = '1' FROM (SELECT p AS x)) FROM v2", "SELECT (SELECT x = 'B' FROM (SELECT y AS x)) FROM (SELECT DISTINCT b AS y FROM t)",
		// Aggregates and columns of an aggregate query around.
		"SELECT (SELECT max(t.a)) FROM t", "SELECT (SELECT max(c) FROM u) FROM t", "SELECT (SELECT (SELECT count(c) FROM u) FROM u) FROM t", "SELECT count(*), (SELECT t.a) FROM t", "SELECT count(*) AS n FROM t ORDER BY (SELECT n)", "SELECT count(*) AS n FROM t GROUP BY c HAVING (SELECT n) > 1", "SELECT c FROM t GROUP BY c HAVING (SELECT t.c)", "SELECT max((SELECT t.c)) FROM t", "SELECT max(a), (SELECT max(u.a + t.a) FROM u) FROM t", "SELECT b, (SELECT max(t.a) + u.a FROM u) FROM t GROUP BY b", "SELECT b, (SELECT u.a FROM u WHERE u.a = t.a) FROM t GROUP BY b", "SELECT b, (SELECT u.a FROM u WHERE u.a = t.c OR u.b = t.c) FROM t GROUP BY b", "SELECT (SELECT x FROM (SELECT max(t.a) AS x LIMIT 1)) FROM t", "SELECT (SELECT x FROM (SELECT DISTINCT max(t.a) AS x FROM u)) FROM t", "SELECT (SELECT x FROM (SELECT max(t.a) AS x FROM u)) FROM t", "SELECT (SELECT max(t.a) FROM u GROUP BY 1) FROM t", "SELECT count(*), (SELECT t.a FROM u GROUP BY 1) FROM t", "SELECT count(*), (SELECT count(*) FROM u GROUP BY a HAVING t.a) FROM t", "SELECT count(*), (SELECT count(*) FROM u GROUP BY a HAVING max(t.a) > 1 AND a) FROM t", "SELECT DISTINCT (SELECT max(t.a)) FROM t GROUP BY b", "SELECT x, (SELECT max(x)) FROM (SELECT a + c AS x FROM t)", "SELECT (SELECT max(x) FROM u) FROM (SELECT DISTINCT a + c AS x FROM t)", "SELECT count(DISTINCT (SELECT t.a FROM u)) FROM t", "SELECT (SELECT count(DISTINCT t.a) FROM u) FROM t", "SELECT count(*) FROM t GROUP BY (SELECT u.b FROM u WHERE u.a = t.a)", "SELECT (SELECT y FROM (SELECT t.a AS y FROM u)), max(a) FROM t", "SELECT (SELECT sum(t.a) FROM v1), count(*) FROM t", "SELECT (SELECT sum(t.a + u.a) FROM u), (SELECT sum(t.a) FROM u) FROM t", "SELECT a FROM t GROUP BY a HAVING EXISTS (SELECT 1 FROM u WHERE u.a = t.a)", "SELECT total((SELECT b FROM u WHERE a = t.a)), min(c) FROM t GROUP BY b", "SELECT (SELECT (SELECT max(t.a + u.a)) FROM u) FROM t", "SELECT (SELECT (SELECT max(t.a + u.a) FROM w) FROM u GROUP BY b) FROM t GROUP BY c", "SELECT max(b), (SELECT count(*) FROM t x WHERE x.b = t.b), (SELECT count(*) FROM t x WHERE x.a = t.a) FROM t", "SELECT c, (SELECT count(*) FROM t x WHERE t.c = 1 AND x.c = t.c) FROM t GROUP BY c", "SELECT c, (SELECT x.b FROM t x WHERE x.a > t.a ORDER BY t.c, x.b) FROM t GROUP BY c", "SELECT b, (SELECT q FROM (SELECT t.a AS q, u.a FROM u) WHERE q = 2 OR q) FROM t GROUP BY b", "SELECT b, (SELECT q FROM (SELECT DISTINCT x.b AS q FROM t x) WHERE q = t.b) FROM t GROUP BY b", "SELECT (SELECT sum(q) FROM u) FROM (SELECT a AS q FROM t ORDER BY b)", "SELECT (SELECT max(q) FROM u) FROM (SELECT a AS q FROM t ORDER BY b)", "SELECT b, sum(a), (SELECT sum(t.a) + max(u.a + t.a) FROM u) FROM t GROUP BY b ORDER BY (SELECT sum(t.a)), b", "SELECT c, (SELECT count(*) FROM u GROUP BY t.c, u.a HAVING t.c) FROM t GROUP BY c, b", "SELECT count(*), (SELECT count(*) FROM u) FROM t", "SELECT count(*), (SELECT count(t.a) FROM u ORDER BY 1) FROM t", "SELECT b, (SELECT max(b) FROM u WHERE u.a IS NOT t.a) FROM u AS t GROUP BY b", "SELECT b, (SELECT t.b FROM t x), sum(b) FROM u AS t GROUP BY a",
		"SELECT c, (SELECT count(*) FROM u GROUP BY u.a HAVING t.c + 1 > 0 AND count(*)) FROM t GROUP BY c", "SELECT a, (SELECT u.a + (SELECT sum(v1.a + t.b) + sum(v1.a + u.b) FROM v1) FROM u GROUP BY u.a, u.b) FROM t GROUP BY a, b", "SELECT a, (SELECT u.a + (SELECT sum(t.b) + sum(u.b) FROM v1) FROM u GROUP BY u.a, u.b) FROM t GROUP BY a, b", "SELECT b, (SELECT count(*) FROM u GROUP BY t.a, u.a, t.a + 1 ORDER BY t.a + 1) FROM t GROUP BY b", "SELECT count(DISTINCT rowid) FROM t", "SELECT count(DISTINCT a) FROM u", "SELECT b, (SELECT q FROM (SELECT max(t.a) + a AS q FROM v1 LIMIT 3) WHERE q > 1) FROM t",
		// IS resolves the name on its right twice.
		"SELECT max(a) AS k FROM t GROUP BY b HAVING (SELECT 1 FROM u WHERE 'B' IS NOT k)", "SELECT (SELECT max(a) FROM u) AS k FROM t WHERE 3 IS k", "SELECT (SELECT max(t.a) FROM u) AS k, c FROM t GROUP BY c HAVING 3 IS k", "SELECT (SELECT u.a FROM u WHERE u.a = t.a ORDER BY 1) AS k FROM t WHERE 3 IS NOT k",
		// Flattening makes a misused aggregate one of the query it is in.
		"SELECT b FROM t WHERE EXISTS (SELECT max(a), max(t.b) FROM v1) + 1", "SELECT b FROM t WHERE (SELECT max(a) + sum(t.a) FROM v1) > 9",
		// x IS NULL, once constant, reads nothing outside.
		"SELECT 1 FROM t WHERE 1 IN ((SELECT u.a FROM u WHERE t.a IS NULL), 1)", "SELECT 1 FROM t WHERE (SELECT u.a FROM u WHERE t.a IS NULL OR u.a) AND c",
		// Columns of the same number in the table and in one around it.
		"SELECT b, (SELECT s.c FROM u) FROM (SELECT * FROM t) AS s ORDER BY b", "SELECT (SELECT count(*) FROM t x WHERE t.a = 2 AND x.a > 0 AND x.a = 3 AND x.a + t.a > 1) FROM t", "SELECT (SELECT x.a + count(*) FROM t x GROUP BY t.a) FROM t", "SELECT (SELECT x.b FROM t x WHERE x.c = 1 ORDER BY t.c, x.b) FROM t", "SELECT (SELECT x.c FROM t x ORDER BY t.b) FROM t", "SELECT (SELECT x.a FROM t x ORDER BY t.b LIMIT 1 OFFSET 1) FROM t",
		"SELECT (SELECT sum(x.a + t.a) + sum(x.a + x.a) FROM t x) FROM t", "SELECT (SELECT DISTINCT t.a FROM u) FROM t", "SELECT (SELECT s.q FROM (SELECT x.a AS q FROM t x ORDER BY x.a LIMIT 3) AS s ORDER BY o.y) FROM (SELECT DISTINCT a AS y FROM t) AS o",
		// Terms of row values.
		"SELECT 1 FROM t WHERE ((SELECT 2.5), 2) = ((SELECT 2.5), 2)", "SELECT 1 FROM t WHERE ((SELECT t.c), 2) = ((SELECT c), a)",
	}
	comparePlans(t, flattenSetup, stmts)
	comparePlans(t, "CREATE TABLE t(a TEXT NOT NULL UNIQUE, b); CREATE TABLE u(a, b); INSERT INTO t VALUES ('x', 1), ('y', 1); INSERT INTO u VALUES (1, 2), (1, 3);",
		[]string{"SELECT count(DISTINCT a) FROM t", "SELECT b, count(DISTINCT a) FROM t GROUP BY b", "SELECT (SELECT count(DISTINCT t.a) FROM u) FROM t", "SELECT b, (SELECT count(DISTINCT t.a) + count(DISTINCT u.a) FROM u) FROM t GROUP BY b"})
}

// TestExprSubqueryErrors compares the errors, in the order sqlite3 finds them,
// and statements that create something with a subquery in it.
func TestExprSubqueryErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	stmts := []string{
		// The tables of all SELECTs come before any name.
		"SELECT zz, (SELECT 1 FROM nosuch) FROM t", "SELECT (SELECT yy FROM t), (SELECT 1 FROM nosuch)", "SELECT (SELECT yy FROM t) FROM t ORDER BY zz", "SELECT (SELECT (SELECT 1 FROM n1) FROM n2)", "SELECT (SELECT 1 FROM n1) FROM n2", "SELECT 1 FROM t WHERE (SELECT 1 FROM n1) GROUP BY (SELECT 1 FROM n2)", "SELECT 1 FROM t LIMIT (SELECT 1 FROM n1)", "SELECT 1 FROM t ORDER BY (SELECT 1 FROM n1) LIMIT (SELECT 1 FROM n2)", "SELECT (SELECT 1 FROM bad)", "SELECT (SELECT *)", "SELECT (SELECT nosuch.* FROM t)",
		"SELECT (SELECT 1 FROM (SELECT yy FROM t)), zz", "SELECT * FROM (SELECT (SELECT 1 FROM n1) FROM n2)", "SELECT * FROM (SELECT (SELECT yy FROM t) FROM t)",
		// Names, functions and collations.
		"SELECT (SELECT zz)", "SELECT (SELECT zz FROM t) FROM u", "SELECT (SELECT 1 LIMIT a) FROM t", "SELECT (SELECT a FROM t LIMIT a)", "SELECT like((SELECT zz))", "SELECT like((SELECT zz), yy)", "SELECT like((SELECT zz)), yy", "SELECT ((SELECT zz) IS NULL) + yy", "SELECT ((SELECT 1) IS NULL) + yy", "SELECT (zz IS NULL) + (SELECT yy FROM nosuch)", "SELECT (SELECT zz) + yy", "SELECT max((SELECT zz))", "SELECT count(*) FROM t WHERE max((SELECT 1))", "SELECT (SELECT a FROM t WHERE max(a)) FROM u", "SELECT (SELECT a AS k FROM t GROUP BY max(k))",
		"SELECT (SELECT b COLLATE n1 FROM t) COLLATE n2 = 1", "SELECT (SELECT 1 FROM t WHERE b COLLATE n1 = 1), b COLLATE n2 = 1 FROM t", "SELECT (SELECT x FROM (SELECT b COLLATE n1 AS x FROM t LIMIT 1)) FROM (SELECT b COLLATE n2 AS y FROM t LIMIT 1)", "SELECT (SELECT DISTINCT b COLLATE n1 FROM t)", "SELECT b COLLATE n1 = 1, (SELECT 1 FROM t WHERE b COLLATE n2 = 1) FROM t", "SELECT (SELECT 1 FROM (SELECT b COLLATE n1 AS x FROM t LIMIT 1))", "SELECT (SELECT 1 FROM (SELECT b COLLATE n1 AS x FROM t LIMIT 1)) FROM (SELECT b COLLATE n2 AS y FROM t LIMIT 1)", "SELECT 1 FROM t ORDER BY (SELECT 1) COLLATE n1",
		// The number of columns.
		"SELECT (SELECT a, b FROM t)", "SELECT (SELECT * FROM t) + 1", "SELECT (SELECT 1, 2) = 1", "SELECT 1 = (SELECT 1, 2)", "SELECT (1, 2) = (SELECT 1)", "SELECT (1, 2, 3) = (SELECT 1, 2)", "SELECT (SELECT 1, 2) BETWEEN 1 AND 2", "SELECT (SELECT 1, 2) IN (1, 2)", "SELECT (SELECT 1, 2) IN ()", "SELECT (SELECT 1, 2) IS NULL", "SELECT (SELECT 1, 2) IS TRUE", "SELECT NOT (SELECT 1, 2)", "SELECT (SELECT 1, 2) AND 0", "SELECT 0 AND (SELECT 1, 2)", "SELECT CASE (SELECT 1, 2) WHEN 1 THEN 1 END", "SELECT CASE 1 WHEN 1 THEN (SELECT 1, 2) END",
		"SELECT (SELECT 1, 2) AS x FROM t WHERE x", "SELECT (SELECT 1, 2) AS x FROM t ORDER BY x", "SELECT (SELECT 1, 2) AS x FROM t ORDER BY 1", "SELECT * FROM (SELECT (SELECT 1, 2) AS x FROM t)", "SELECT x + 1 FROM (SELECT (SELECT 1, 2) AS x FROM t)", "SELECT 1 FROM (SELECT (SELECT 1, 2) AS x FROM t)", "SELECT * FROM (SELECT DISTINCT (SELECT 1, 2) AS x FROM t)", "SELECT (SELECT 1, 2), (1, 2)", "SELECT (1, 2), (SELECT 1, 2)", "SELECT max((SELECT 1, 2)) FROM t", "SELECT 1 FROM t WHERE (SELECT 1, 2)", "SELECT 1 FROM t GROUP BY (SELECT 1, 2)", "SELECT 1 LIMIT (SELECT 1, 2)", "SELECT EXISTS (SELECT 1, 2) = (SELECT 1, 2)", "SELECT (SELECT (SELECT 1, 2))", "SELECT EXISTS (SELECT (SELECT 1, 2))", "SELECT EXISTS (SELECT 1 WHERE (SELECT 1, 2))",
		// Names of the queries around.
		"SELECT (SELECT zz.a FROM u) FROM t", "SELECT (SELECT t.zz FROM u) FROM t", "SELECT (SELECT aux.t.a FROM u) FROM t", "SELECT (SELECT 1 LIMIT t.a) FROM t", "SELECT 1 FROM t LIMIT (SELECT a)", "SELECT (SELECT \"zz\") FROM t", "SELECT (SELECT t.a FROM (SELECT u.a FROM t)) FROM u", "SELECT a + 1 AS k, (SELECT k) FROM t", "SELECT (SELECT v1.rowid) FROM v1", "SELECT * FROM (SELECT t.a FROM u) WHERE (SELECT a FROM t)", "SELECT (SELECT k), (1, 2) AS k FROM t", "SELECT (1, 2) AS k FROM t WHERE (SELECT k)", "SELECT (SELECT a COLLATE n1 = 1) FROM t",
		// Aggregates of the queries around.
		"SELECT b, (SELECT u.a FROM u WHERE u.a = max(t.a)) FROM t GROUP BY b", "SELECT max((SELECT max(t.a) FROM u)) FROM t", "SELECT a FROM t WHERE (SELECT max(t.a))", "SELECT max(a) AS k FROM t WHERE (SELECT k)", "SELECT max(a) AS m FROM t GROUP BY (SELECT m)", "SELECT max(a) AS m FROM t GROUP BY 1", "SELECT max(a) AS m FROM t GROUP BY 1 COLLATE nocase", "SELECT max(a) AS m FROM t GROUP BY b HAVING (SELECT x FROM (SELECT m AS x LIMIT 1))", "SELECT (SELECT max(t.a)) AS k FROM t GROUP BY b HAVING (SELECT k)", "SELECT a FROM t ORDER BY (SELECT max(t.a))", "SELECT (SELECT max(t.a) FROM t x WHERE x.b = max(t.b)) FROM t", "SELECT a AS k, (SELECT max(t.a) FROM u GROUP BY max(t.a)) FROM t", "SELECT count(*) AS n FROM t HAVING (SELECT 1 FROM u GROUP BY n)", "SELECT a FROM t HAVING (SELECT max(t.a))", "SELECT (SELECT max(t.a)) AS k FROM t WHERE k", "SELECT (SELECT max(t.a)) AS k FROM t WHERE (SELECT k)", "SELECT (SELECT max(t.a)) AS k, a FROM t GROUP BY k", "SELECT (SELECT count(DISTINCT t.a, t.b) FROM u) FROM t", "SELECT (SELECT count(u.a) FROM u ORDER BY count(t.a)) FROM t", "SELECT sum(max(a)) FROM t", "SELECT (SELECT u.b FROM u WHERE EXISTS (SELECT 1 FROM w WHERE w.c = max(t.a)) IS NULL) FROM t",
		"SELECT sum(a) AS n, (SELECT n + 1 FROM u GROUP BY n + 1 ORDER BY 1) FROM t", "SELECT sum(a) AS n, (SELECT n FROM u GROUP BY 1 ORDER BY u.a) FROM t", "SELECT b FROM t WHERE (SELECT q FROM (SELECT max(t.a) + a AS q FROM v1 LIMIT 3) WHERE q > 1) > 9",
		// Syntax.
		"SELECT EXISTS 1", "SELECT EXISTS (1)", "SELECT EXISTS", "SELECT EXISTS (", "SELECT exists FROM t", "SELECT (SELECT 1", "SELECT (SELECT)", "SELECT (SELECT 1;)", "SELECT (SELECT 1,)", "SELECT ((SELECT 1), (SELECT 2))", "SELECT ((SELECT 1)) x", "SELECT (SELECT 1) (SELECT 2)", "SELECT NOT EXISTS", "SELECT (SELECT 1) 'x' FROM", "SELECT length(SELECT 1)", "SELECT (SELECT 1 ORDER BY 2)", "SELECT (SELECT 1 GROUP BY 2)",
		// Where sqlite3 takes no subquery, and views, which take them.
		"CREATE TABLE q(a, CHECK ((SELECT 1)))", "CREATE TABLE q(a, CHECK (a > EXISTS (SELECT 1) + zz))", "CREATE TABLE q(a DEFAULT (SELECT 1))", "CREATE TABLE q(a DEFAULT ((SELECT 1)))", "CREATE TABLE q(a DEFAULT (EXISTS (SELECT 1)))", "CREATE TABLE q(a DEFAULT (1 + (SELECT 1)))", "CREATE TABLE q(a, b AS ((SELECT 1)))",
		"CREATE INDEX q ON t((SELECT 1))", "CREATE INDEX q ON t(EXISTS (SELECT 1) + zz)", "CREATE INDEX q ON t(b) WHERE (SELECT 1)", "CREATE VIEW q AS SELECT (SELECT 1 FROM aux.t)", "CREATE VIEW q AS SELECT * FROM aux.t WHERE EXISTS (SELECT 1 FROM aux2.t)", "CREATE VIEW q AS SELECT (SELECT (SELECT 1 FROM aux.t) FROM (SELECT 1 FROM aux2.t))",
		"CREATE VIEW q AS SELECT (SELECT max(a) FROM main.t) AS m, EXISTS (SELECT 1 FROM nothere) AS e", "SELECT * FROM q", "CREATE VIEW r AS SELECT a, (SELECT max(a) FROM u) AS m FROM t WHERE a > (SELECT min(a) FROM u)", "SELECT * FROM r", "SELECT m FROM r WHERE a = (SELECT 3)", "SELECT (SELECT count(*) FROM r)", "CREATE VIEW q1 AS SELECT (SELECT load_extension(1))", "SELECT * FROM q1", "CREATE VIEW q2 AS SELECT 1 FROM t WHERE EXISTS (SELECT load_extension(1) FROM t LIMIT 1)", "SELECT * FROM q2", "CREATE VIEW r1 AS SELECT (SELECT 1 FROM r2)", "CREATE VIEW r2 AS SELECT (SELECT 1 FROM r1)", "SELECT * FROM r1",
		"INSERT INTO e VALUES ((SELECT 1 FROM nosuch), zz)", "INSERT INTO e VALUES (zz, (SELECT 1 FROM nosuch))", "INSERT INTO e VALUES ((SELECT 1), (SELECT zz))", "INSERT INTO e VALUES ((SELECT 1))", "UPDATE e SET x = (SELECT zz)", "UPDATE e SET x = (SELECT 1), zz = 1", "UPDATE e SET x = 1 WHERE (SELECT 1 FROM nosuch)", "DELETE FROM e WHERE x = (SELECT zz FROM t)", "DELETE FROM e WHERE x = (SELECT b COLLATE n1 = 1 FROM t)", "DELETE FROM e WHERE (SELECT 1, 2)", "DELETE FROM e WHERE (x, y) = (SELECT 1, zz)", "DELETE FROM e WHERE x = (SELECT * FROM t)", "DELETE FROM e WHERE (x, y) = (SELECT * FROM t)", "UPDATE e SET x = (zz IS NULL) + (SELECT yy FROM nosuch)", "UPDATE e SET x = (zz IS NULL) + (SELECT 1)", "UPDATE e SET x = (zz IS NULL) + (SELECT yy)", "UPDATE e SET x = (zz IS NULL) + (SELECT *)", "UPDATE e SET x = (zz IS NULL) + (SELECT yy FROM t)", "UPDATE e SET x = (SELECT 1 FROM (SELECT b COLLATE n1 AS k FROM t LIMIT 1)), y = zz", "UPDATE e SET x = (SELECT 1 FROM (SELECT b COLLATE n1 AS k FROM t LIMIT 1))", "INSERT INTO e VALUES ((SELECT 1), 2), (zz, 1)", "INSERT INTO e VALUES (1, 2), ((SELECT zz), 1)", "INSERT INTO e VALUES (1, 2), ((SELECT 1), 1), (1)", "INSERT INTO e SELECT zz, (SELECT 1 FROM nosuch)",
	}
	compareWrites(t, flattenSetup, stmts, func(s, err, want string) { t.Errorf("%.300s: %s, want %s", s, err, want) })

	db := sqlitecli.NewDB(t, flattenSetup)
	for want, stmts := range map[string][]string{
		"EXISTS as a term of WHERE":                           {"SELECT 1 FROM t WHERE EXISTS (SELECT 1 FROM u WHERE b = c)", "SELECT a FROM t WHERE EXISTS (SELECT 1 FROM u)", "SELECT a FROM t WHERE a AND (EXISTS (SELECT 1 FROM u) AND b)", "SELECT (SELECT 1 WHERE EXISTS (SELECT 1 FROM t))"},
		"a subquery as a row value":                           {"SELECT (1, 2) = (SELECT 1, 2)", "SELECT (SELECT 1, 2) < (SELECT 1, 2)", "SELECT (SELECT 1, 2) BETWEEN (1, 2) AND (3, 4)", "SELECT a FROM t WHERE (a, b) = (SELECT 1, 'b')"},
		"row values in IN":                                    {"SELECT (1, 2) IN (SELECT 1, 2)", "SELECT (SELECT 1, 2) IN (SELECT 1, 2)", "SELECT a FROM t WHERE (a, b) IN u"},
		"a subquery with an automatic index":                  {"SELECT (SELECT n FROM agg WHERE n = 1) FROM t", "SELECT (SELECT n FROM agg WHERE n = 1) FROM (SELECT * FROM t LIMIT 1)", "SELECT 1 FROM t WHERE c > (SELECT p FROM (SELECT DISTINCT p FROM v2) WHERE p = 1)"},
		"table-valued functions":                              {"SELECT 1 IN t(1)"},
		"VALUES in an expression":                             {"SELECT (VALUES (1))", "SELECT EXISTS (VALUES (1))", "SELECT 1 NOT IN (VALUES (1))"},
		"WITH in an expression":                               {"SELECT (WITH x AS (SELECT 1) SELECT 1)"},
		"INSERT ... SELECT reading the table it inserts into": {"INSERT INTO e SELECT (SELECT max(x) FROM e), 1"},
		"multi-row VALUES coded as a UNION ALL":               {"INSERT INTO e VALUES ((SELECT 1), 2), (3, 4)", "INSERT INTO e VALUES (3, 4), ((SELECT max(x) FROM e), 2)"},
		"SET of a list of columns":                            {"UPDATE e SET (x, y) = (SELECT 1, 2)"},
	} {
		for _, s := range stmts {
			expectRefused(t, db, s, want)
		}
	}

	// As deep as the parser's stack and the height of expressions go, and more.
	check := func(s string) {
		_, want := sqlitecli.RunErr(t, db, s+";")
		if _, _, err := query(t, db, s); errString(err) != want {
			t.Errorf("%.60s... of %d bytes: err = %v, want %q", s, len(s), err, want)
		}
	}
	for _, s := range []string{"SELECT (SELECT nofunc(1)), zz FROM t", "SELECT nofunc((SELECT zz))", "SELECT nofunc((SELECT zz), yy)", "SELECT nofunc((SELECT 1)), (SELECT zz)"} {
		check(s)
	}
	for n := 1; n < 1400; n = n*5/4 + 1 {
		check(strings.Repeat("SELECT (", n) + "SELECT 1" + strings.Repeat(")", n))
	}
	for _, f := range []struct {
		open   string
		around int
	}{{"SELECT (", 623}, {"SELECT EXISTS (", 498}, {"SELECT 1+(", 415}} {
		for n := f.around - 4; n < f.around+5; n++ {
			for k := range 5 {
				check(strings.Repeat(f.open, n) + "SELECT " + strings.Repeat("(", k) + "1" + strings.Repeat(")", k+n))
			}
		}
	}
	for n := 994; n < 1003; n++ {
		sum := "1" + strings.Repeat("+1", n)
		check("SELECT (SELECT " + sum + ")")
		check("SELECT (SELECT 1 FROM t WHERE " + sum + ")")
		check("SELECT (SELECT 1 FROM t ORDER BY " + sum + ")")
		check("SELECT (SELECT 1 LIMIT " + sum + ")")
		check("SELECT (SELECT 1 FROM (SELECT " + sum + "))")
		check("SELECT EXISTS (SELECT t.* FROM t)" + strings.Repeat("+1", n))
		check("SELECT EXISTS (SELECT * FROM t)" + strings.Repeat("+1", n))
		half := "1" + strings.Repeat("+1", n/2)
		check("SELECT (SELECT " + half + ")" + strings.Repeat("+1", n-n/2))
		check("SELECT (SELECT *, " + half + " FROM t) IN (1, " + half + strings.Repeat("+1", n-n/2) + ")")
	}
}

// TestExprSubqueryLoops compares the plans of subqueries by how often they are
// expected to run. Those that sqlite3 runs with an automatic index, and no
// others, are refused.
func TestExprSubqueryLoops(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	inner := []string{
		"SELECT n FROM agg WHERE n = 1", "SELECT 1 FROM (SELECT count(*) AS n FROM t) WHERE n = 1", "SELECT 1 FROM (SELECT DISTINCT c FROM t WHERE b = 'x') WHERE c = 1", "SELECT c FROM t WHERE b = 'x' GROUP BY a", "SELECT c FROM t WHERE c > 0 GROUP BY a", "SELECT max(a) FROM t WHERE c > 0", "SELECT 1 FROM w WHERE c = 1",
		"SELECT min(n) FROM agg WHERE n = 1", "SELECT count(*) FROM agg WHERE n = 1 GROUP BY n", "SELECT n FROM agg WHERE n = 1 ORDER BY c", "SELECT -a FROM v3 WHERE m = 2",
		"SELECT (SELECT n FROM agg WHERE n = 1) WHERE (SELECT max(a) FROM t WHERE c > 0)", "SELECT DISTINCT (SELECT n FROM agg WHERE n = 1)",
	}
	for _, n := range []int{1, 2, 3, 5, 8, 12, 20, 30, 50, 100, 1000} {
		inner = append(inner, fmt.Sprintf("SELECT 1 FROM (SELECT c FROM w LIMIT %d) WHERE c = 1", n))
	}
	outer := []string{
		"SELECT (#)", "SELECT (#) FROM t", "SELECT (#) FROM t WHERE a = 1", "SELECT (#) FROM u WHERE b = 1", "SELECT (#) FROM t WHERE b = 'x'", "SELECT (#) FROM t WHERE b = 'x' AND c = 1", "SELECT (#) FROM (SELECT count(*) FROM t)", "SELECT (#) FROM agg", "SELECT (#) FROM agg WHERE n > 1 AND c > 2 AND n", "SELECT DISTINCT (#), c FROM t WHERE b = 'x'",
		"SELECT DISTINCT (#), p FROM v2 LIMIT 3", "SELECT max((#)) FROM t", "SELECT c, (#) FROM t GROUP BY c", "SELECT (#) FROM t ORDER BY c + 1", "SELECT a FROM t WHERE c > (#)", "SELECT (#) FROM (SELECT DISTINCT c FROM t WHERE b = 'x' LIMIT 1000)",
	}
	for _, n := range []int{1, 2, 3, 4, 6, 10, 20, 28, 40, 200} {
		outer = append(outer, fmt.Sprintf("SELECT (#) FROM (SELECT DISTINCT c FROM t LIMIT %d)", n), fmt.Sprintf("SELECT (#) FROM (SELECT c FROM w LIMIT %d) WHERE c > 0", n), fmt.Sprintf("SELECT (#) FROM (SELECT count(*) AS n FROM w GROUP BY a LIMIT %d) WHERE n <> 5", n))
	}
	db := sqlitecli.NewDB(t, flattenSetup)
	var stmts, refused []string
	for _, o := range outer {
		for _, i := range inner {
			s := strings.Replace(o, "#", i, 1)
			if _, err := goExplain(db, s); err != nil && strings.HasSuffix(err.Error(), "a subquery with an automatic index") {
				refused = append(refused, s)
			} else {
				stmts = append(stmts, s)
			}
		}
	}
	comparePlans(t, flattenSetup, stmts)
	expectAutoIndex(t, db, refused)
	// The rows of a table with statistics are not known here.
	const setup = "CREATE TABLE t(a, b); INSERT INTO t WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 60) SELECT i, i FROM n; ANALYZE;"
	db = sqlitecli.NewDB(t, setup)
	refused = []string{"SELECT (SELECT 1 FROM t WHERE a = 1) FROM t"}
	expectAutoIndex(t, db, refused)
	expectRefused(t, db, refused[0], "automatic index")
	comparePlans(t, setup, []string{"SELECT (SELECT 1 FROM t WHERE a > 1) FROM t", "SELECT (SELECT 1 FROM t WHERE a = 1)"})
}

// expectAutoIndex checks that sqlite3 runs stmts with an automatic index.
func expectAutoIndex(t *testing.T, db string, stmts []string) {
	t.Helper()
	const marker = "-- next"
	script := ""
	for _, s := range stmts {
		script += ".print " + marker + "\nEXPLAIN " + s + ";\n"
	}
	for i, out := range strings.Split(sqlitecli.Run(t, db, script), marker)[1:] {
		if !strings.Contains(out, "OpenAutoindex") {
			t.Errorf("%s is refused, but has no automatic index", stmts[i])
		}
	}
}

var (
	exprSubFrom  = flag.Int("exprfrom", 0, "first seed of TestExprSubqueryRandom")
	exprSubSeeds = flag.Int("exprseeds", 8, "number of seeds of TestExprSubqueryRandom")

	// literals finds the literals of flattenGen, those of LIMIT included.
	columnNames = regexp.MustCompile(`\b(?:[a-z]\w*\.)?[abcgkmnpqxy]\d?\b`)
	literals    = regexp.MustCompile(`(?:LIMIT|OFFSET) \d+| 2\.5\b|\b(?:NULL|true|false)\b|'(?:x|B)'| [0-3]\b`)
)

// TestExprSubqueryRandom compares the queries of TestFlattenRandom with
// subqueries in place of literals, some of them correlated.
func TestExprSubqueryRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *exprSubFrom; seed < *exprSubFrom+*exprSubSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			compareExprSubqueries(t, flattenGen{Rand: rand.New(rand.NewSource(int64(seed)))}, flattenSetup)
		})
	}
}

// compareExprSubqueries compares queries of g with subqueries in place of
// literals.
func compareExprSubqueries(t *testing.T, g flattenGen, setup string) {
	db := sqlitecli.NewDB(t, setup)
	var stmts, auto, wrong []string
	for len(stmts) < 80 {
		s, _ := g.query(g.Intn(3), true)
		s = g.putSubqueries(s, 2)
		// A column that is an EXISTS can end up as a term of WHERE.
		ops, err := goExplain(db, s)
		correlated := strings.Count(fmt.Sprint(ops), "BeginSubrtn") > strings.Count(fmt.Sprint(ops), "Once")
		switch got := errString(err); {
		case err == nil && !correlated && g.Intn(4) > 0: // enough of these
		case got != "" && !strings.HasPrefix(got, "unsupported:"):
			if len(wrong) < 8 {
				wrong = append(wrong, s)
			}
		case strings.HasSuffix(got, "with an automatic index"):
			auto = append(auto, s)
		case !strings.HasSuffix(got, "EXISTS as a term of WHERE"):
			stmts = append(stmts, s)
		}
	}
	expectAutoIndex(t, db, auto)
	comparePlans(t, setup, stmts)
	compareWrites(t, setup, wrong, func(s, err, want string) { t.Errorf("%s: %s, want %s", s, err, want) })
}

// correlate replaces some of the literals of sql, a subquery to go into outer,
// by names in outer.
func (g flattenGen) correlate(sql, outer string) string {
	names := columnNames.FindAllString(outer, -1)
	if len(names) == 0 || g.Intn(4) == 0 {
		return sql
	}
	return literals.ReplaceAllStringFunc(sql, func(lit string) string {
		if g.Intn(2) == 0 || strings.ContainsAny(lit, "LO") {
			return lit
		}
		name := g.pick(names...)
		if g.Intn(6) == 0 { // maybe an aggregate of outer
			name = g.pick("max(", "sum(", "count(DISTINCT ") + name + ")"
		}
		return " " + name
	})
}

// putSubqueries replaces some of the literals in sql by subqueries, up to
// depth deep.
func (g flattenGen) putSubqueries(sql string, depth int) string {
	if depth == 0 {
		return sql
	}
	return literals.ReplaceAllStringFunc(sql, func(lit string) string {
		if g.Intn(2) == 0 {
			return lit
		}
		// A value that is no integer is an error.
		if clause, n, ok := strings.Cut(strings.TrimSpace(lit), " "); ok {
			return clause + g.pick(" (SELECT "+n+")", " "+n+" + EXISTS (SELECT * FROM t WHERE a > 5)", " (SELECT max(a) FROM u) - 2")
		}
		var sub string
		switch g.Intn(7) {
		case 6: // a comparison of row values
			row := func() string { return "(" + lit + ", (SELECT " + g.pick(lit, "1") + "))" }
			if g.Intn(2) == 0 {
				row = func() string { return "((SELECT " + lit + "), 2)" }
			}
			return " (" + g.pick(row(), "(1, 2)") + g.pick(" = ", " < ", " IS NOT ") + g.pick(row(), "(1,"+lit+")") + ")"
		case 0:
			return " (SELECT " + g.correlate(lit, sql) + ")"
		case 1:
			sub, _ = g.query(g.Intn(2), false)
			return g.pick(" ", " NOT ") + "EXISTS (" + g.putSubqueries(g.correlate(sub, sql), depth-1) + ")"
		case 2:
			sub = "SELECT max(a) FROM " + g.pick("t", "u", "v1")
		default:
			for {
				var names []string
				if sub, names = g.query(g.Intn(2), false); len(names) == 1 {
					break
				}
			}
			if g.Intn(3) == 0 && !strings.Contains(sub, "LIMIT") {
				sub += fmt.Sprintf(" LIMIT %d OFFSET %d", g.Intn(3), g.Intn(3))
			}
		}
		return " (" + g.putSubqueries(g.correlate(sub, sql), depth-1) + ")"
	})
}
