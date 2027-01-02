package sqlite3utils_test

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// TestWith compares SELECTs with a WITH clause.
func TestWith(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	stmts := []string{
		// Read once: merged, or a co-routine.
		"WITH q AS (SELECT a FROM t) SELECT * FROM q", "WITH q(x) AS (SELECT b FROM t) SELECT x FROM q WHERE x > 'a' ORDER BY x", "WITH q AS (SELECT c, count(*) AS n FROM t GROUP BY c) SELECT * FROM q WHERE c > 1", "WITH q AS (SELECT a, b, c FROM t ORDER BY b LIMIT 2) SELECT b FROM q",
		"WITH q AS (VALUES (1), (2), (3)) SELECT * FROM q", "WITH q AS NOT MATERIALIZED (SELECT DISTINCT b FROM t) SELECT * FROM q", "WITH RECURSIVE q AS (SELECT a FROM t UNION SELECT a FROM u) SELECT * FROM q WHERE a > 1", `WITH "q r" AS (SELECT a AS "x y" FROM t) SELECT "x y" FROM "q r"`,
		// The results not read are not dropped, as they are in a subquery.
		"WITH q AS (SELECT a, b || c AS k FROM t LIMIT 3) SELECT a FROM q", "SELECT a FROM (SELECT a, b || c AS k FROM t LIMIT 3)",
		// Nor are they all in an automatic index.
		"WITH q AS (SELECT DISTINCT a, b, c FROM t) SELECT x.a FROM w AS x LEFT JOIN q ON q.c = x.c", "SELECT x.a FROM w AS x LEFT JOIN (SELECT DISTINCT a, b, c FROM t) AS q ON q.c = x.c",
		// count(*) is not a sum of counts.
		"WITH q AS (SELECT a FROM t UNION ALL SELECT a FROM u) SELECT count(*) FROM q", "WITH q AS (SELECT a FROM t UNION ALL SELECT a FROM u) SELECT count(*) FROM (SELECT * FROM q)", "WITH q AS (SELECT a FROM t UNION ALL SELECT a FROM u) SELECT a FROM q WHERE a > 1 ORDER BY a",
		// Read twice, but merged, or not kept.
		"WITH q AS (SELECT a FROM t) SELECT x.a, y.a FROM q AS x, q AS y WHERE x.a = y.a", "WITH q AS NOT MATERIALIZED (SELECT DISTINCT b FROM t) SELECT * FROM q UNION ALL SELECT * FROM q", "WITH q AS NOT MATERIALIZED (SELECT c, count(*) AS n FROM t GROUP BY c) SELECT * FROM q WHERE c > 1 UNION ALL SELECT * FROM q WHERE c < 3", "WITH q AS (SELECT a FROM t) SELECT (SELECT max(a) FROM q), (SELECT min(a) FROM q)",
		"WITH p AS (WITH q AS (SELECT DISTINCT b FROM t) SELECT * FROM q) SELECT * FROM p, p AS p2",
		// Made once, for all that read it.
		"WITH q AS MATERIALIZED (SELECT a FROM t) SELECT * FROM q", "WITH q AS MATERIALIZED (SELECT a, b FROM t ORDER BY b) SELECT a FROM q WHERE a > 1", "WITH q AS MATERIALIZED (SELECT a, b FROM t ORDER BY b) SELECT * FROM q ORDER BY b", "WITH q AS MATERIALIZED (SELECT a, b FROM t ORDER BY b) SELECT * FROM q ORDER BY b DESC",
		"WITH q AS (SELECT DISTINCT b FROM t) SELECT * FROM q, q AS p", "WITH q AS NOT MATERIALIZED (SELECT DISTINCT b FROM t) SELECT * FROM q, q AS p", "WITH q AS (SELECT DISTINCT a, c FROM t) SELECT * FROM q JOIN q AS p ON q.a = p.c LEFT JOIN q AS r ON r.c = p.a", "WITH q AS (SELECT c, count(*) AS n FROM t GROUP BY c) SELECT * FROM q WHERE c > 1 UNION ALL SELECT * FROM q WHERE c < 3", "WITH q AS (SELECT c, count(*) AS n FROM t GROUP BY c) SELECT c FROM q EXCEPT SELECT n FROM q ORDER BY 1",
		"WITH q AS (SELECT DISTINCT a FROM t) SELECT a, (SELECT count(*) FROM q AS p WHERE p.a < q.a) FROM q", "WITH q AS (SELECT DISTINCT a FROM t) SELECT (SELECT max(a) FROM q), (SELECT min(a) FROM q) FROM u WHERE EXISTS (SELECT 1 FROM q WHERE q.a = u.a)", "WITH q AS (SELECT 1) SELECT * FROM t WHERE a IN q", "WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM t WHERE a IN q OR c IN (SELECT a FROM q)", "WITH q AS (SELECT 1 AS a) SELECT * FROM q, (SELECT * FROM q) AS p, t WHERE t.a = p.a",
		"WITH q AS (SELECT DISTINCT a FROM t), p AS (SELECT q.a FROM q, q AS r LIMIT 7) SELECT * FROM p, q, p AS s WHERE s.a = q.a", "WITH q AS MATERIALIZED (SELECT a FROM t), p AS MATERIALIZED (SELECT * FROM q) SELECT * FROM p, q", "WITH q AS (SELECT DISTINCT a FROM t) SELECT * FROM q RIGHT JOIN q AS p ON p.a = q.a + 1 FULL JOIN q AS r ON r.a = p.a",
		// But each time if it reads the query around it.
		"SELECT (WITH q AS MATERIALIZED (SELECT t.a + u.a AS z FROM u) SELECT sum(q.z + p.z) FROM q, q AS p) FROM t", "SELECT (WITH q AS MATERIALIZED (SELECT t.a AS z) SELECT (SELECT z FROM q) + (SELECT z FROM q)) FROM t",
		// A subquery that is copied reads it twice.
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT EXISTS (SELECT 1 FROM t LIMIT (SELECT max(a) FROM q) - 2)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT (SELECT b FROM t LIMIT (SELECT max(a) FROM q))",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT (SELECT b FROM t LIMIT 1 OFFSET (SELECT max(a) FROM q))",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT (SELECT b FROM t UNION ALL SELECT a FROM u LIMIT (SELECT max(a) FROM q))",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT b FROM t UNION ALL SELECT a FROM u LIMIT (SELECT max(a) FROM q)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT b FROM t UNION SELECT a FROM u ORDER BY 1 LIMIT (SELECT max(a) FROM q)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT count((SELECT max(a) FROM q)) FROM t",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT sum((SELECT max(a) FROM q) + b) FROM t",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT min((SELECT max(a) FROM q) + b) FROM t",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT max((SELECT max(a) FROM q) + b) FROM t",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT min((SELECT max(a) FROM q) + b), 1 FROM t GROUP BY c",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT count(DISTINCT (SELECT max(a) FROM q) + b) FROM t",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT count(DISTINCT (SELECT max(a) FROM q) + b) FROM t GROUP BY c",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT count(DISTINCT b) FROM t GROUP BY c + (SELECT max(a) FROM q)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT sum(DISTINCT b), count(*) FROM t GROUP BY c + (SELECT max(a) FROM q)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT count(b) FROM t GROUP BY c + (SELECT max(a) FROM q)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT c + (SELECT max(a) FROM q) AS z FROM t GROUP BY z",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT c + (SELECT max(a) FROM q) AS z FROM t ORDER BY z",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT c + (SELECT max(a) FROM q) AS z FROM t ORDER BY 1",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT DISTINCT c + (SELECT max(a) FROM q) AS z FROM t",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT DISTINCT c + (SELECT max(a) FROM q) AS z FROM t ORDER BY z",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM t WHERE b BETWEEN (SELECT min(a) FROM q) AND 5",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM t WHERE (SELECT min(a) FROM q) BETWEEN b AND c",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT (SELECT min(a) FROM q) BETWEEN b AND c FROM t",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT CASE (SELECT min(a) FROM q) WHEN b THEN 1 WHEN c THEN 2 END FROM t",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM t WHERE b = (SELECT min(a) FROM q)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM t WHERE b = (SELECT min(a) FROM q) OR b = 3",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM t WHERE b = (SELECT min(a) FROM q) OR c = 3",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM t WHERE (b, c) = (SELECT min(a), 2 FROM q)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM t WHERE (b, c) > (SELECT min(a), 2 FROM q)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM t WHERE (b, c) IN (SELECT a, 2 FROM q)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM t WHERE b IN (1, (SELECT max(a) FROM q))",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM t WHERE b LIKE (SELECT max(a) FROM q)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM (SELECT b, c FROM t GROUP BY c) s WHERE s.b > (SELECT max(a) FROM q)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM (SELECT b, c FROM t UNION ALL SELECT a, b FROM u) s WHERE s.b > (SELECT max(a) FROM q)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM t RIGHT JOIN w ON t.c = w.c WHERE w.a > (SELECT max(a) FROM q)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM t RIGHT JOIN w ON t.c = w.c AND w.a > (SELECT max(a) FROM q)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT c, count(*) FROM t GROUP BY c HAVING c > (SELECT max(a) FROM q)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT c, count(*) FROM t GROUP BY c HAVING count(*) > (SELECT max(a) FROM q)",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM t WHERE EXISTS (SELECT 1 FROM u WHERE u.b = t.b LIMIT (SELECT max(a) FROM q))",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT * FROM t WHERE b IN (SELECT a FROM u LIMIT (SELECT max(a) FROM q))",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT count(*) FROM (SELECT b FROM t UNION ALL SELECT a FROM u WHERE a > (SELECT min(a) FROM q))",
		"SELECT * FROM (SELECT (WITH q AS (SELECT 7 AS a) SELECT a FROM q) AS z, a FROM t)", "SELECT z, z + 1 FROM (SELECT (WITH q AS (SELECT DISTINCT a FROM u) SELECT a FROM q) AS z FROM t)", "WITH q AS (SELECT DISTINCT a FROM u) SELECT (SELECT max(a) FROM q) AS z FROM t ORDER BY z + a",
		"INSERT INTO e WITH q AS (SELECT DISTINCT a FROM t) SELECT q.a, p.a FROM q, q AS p", "INSERT INTO e WITH q AS (SELECT DISTINCT x FROM e) SELECT q.x, p.x FROM q, q AS p",
		// Not read, whatever is in it.
		"WITH q AS (SELECT * FROM nosuch) SELECT 1", "WITH q AS (SELECT zz COLLATE nosuch FROM t) SELECT 1", "WITH q AS MATERIALIZED (SELECT 1) SELECT 2", "WITH q AS (SELECT a FROM q UNION ALL SELECT 2) SELECT 3",
		// Which names are visible.
		"WITH a AS (SELECT * FROM b), b AS (SELECT a FROM t) SELECT * FROM a", "WITH q AS (WITH r AS (SELECT 1 AS a) SELECT * FROM r) SELECT * FROM q", "WITH r AS (SELECT 5 AS a), q AS (SELECT * FROM r) SELECT * FROM (WITH r AS (SELECT 6 AS a) SELECT * FROM q, r)", "WITH t AS (SELECT * FROM main.t) SELECT * FROM t", "WITH t AS (SELECT 1 AS a UNION ALL SELECT a FROM main.t) SELECT * FROM t", "WITH t AS (SELECT 1 AS a, 'z' AS b, 1 AS c) SELECT * FROM v1", "WITH v1 AS (SELECT 1 AS a) SELECT * FROM v1", "WITH sqlite_master AS (SELECT 1 AS a) SELECT * FROM sqlite_master", "WITH sqlite_temp_master AS (SELECT 1 AS a) SELECT * FROM sqlite_temp_master",
		"WITH q AS (SELECT 1 AS x) SELECT 'a' AS c UNION SELECT 'b' ORDER BY c LIMIT (SELECT x FROM q)", "WITH q AS (SELECT 1 AS x) SELECT x AS c FROM q UNION SELECT 'b' ORDER BY c COLLATE nocase",
		// In its SELECT, a merge with COLLATE in the ORDER BY stays one.
		"WITH q AS (SELECT 'a' AS c UNION SELECT 'B' ORDER BY c COLLATE nocase) SELECT * FROM q", "WITH q AS (SELECT 1 AS x) SELECT (SELECT 'a' AS c UNION SELECT 'B' ORDER BY c COLLATE nocase) FROM q", "WITH q AS (SELECT * FROM (SELECT 'a' AS c UNION SELECT 'B' ORDER BY c COLLATE nocase)) SELECT * FROM q", "WITH q AS (SELECT (SELECT 'a' AS c UNION SELECT 'B' ORDER BY c COLLATE nocase) AS z) SELECT * FROM q",
		// In an expression.
		"SELECT (WITH q AS (SELECT t.a + 1 AS z) SELECT z FROM q) FROM t", "SELECT (WITH q AS (SELECT DISTINCT t.a + u.a AS z FROM u) SELECT z FROM q) FROM t", "SELECT * FROM t WHERE EXISTS (WITH q AS (SELECT a FROM u) SELECT 1 FROM q WHERE q.a = t.a)",
		// The rows of VALUES after a WITH are no co-routine.
		"WITH q AS (SELECT 1) VALUES (1), (2)", "VALUES (1), ((WITH q AS (SELECT 1) SELECT * FROM q)), (3)", "SELECT * FROM (VALUES (1), (2)), (WITH q AS (SELECT 1) SELECT * FROM q)", "INSERT INTO e WITH q AS (SELECT 1) VALUES (1, 2), (3, 4)", "INSERT INTO e WITH q AS (SELECT 1 AS x) VALUES ((SELECT x FROM q), 2), (3, 4)",
		"INSERT INTO e WITH q AS (SELECT a, b FROM t) SELECT * FROM q", "INSERT INTO e WITH e AS (SELECT a, b FROM t) SELECT * FROM e", "INSERT INTO e WITH q AS (SELECT * FROM e) SELECT * FROM q", "INSERT INTO e WITH u AS (SELECT a, c FROM w) SELECT * FROM u",
		"DELETE FROM e WHERE x IN (SELECT a FROM (WITH q AS (SELECT a FROM u) SELECT * FROM q))", "UPDATE e SET x = (WITH q AS (SELECT max(a) AS m FROM t) SELECT m FROM q)",
	}
	comparePlans(t, flattenSetup, stmts)
	db := sqlitecli.NewDB(t, flattenSetup)
	// The names of the columns.
	diffQueries(t, db, []string{
		"WITH q(a, a) AS (SELECT 1, 2) SELECT * FROM q", "WITH q AS (SELECT a + 1, a FROM t) SELECT * FROM q AS z", "WITH q(x, y) AS (SELECT a, B FROM t) SELECT X, q.y, * FROM q", "WITH q AS (VALUES (1, 2)) SELECT * FROM q",
	})
	for want, stmts := range map[string][]string{
		"recursive": {"WITH q AS (SELECT 1 AS a UNION ALL SELECT a + 1 FROM q WHERE a < 5) SELECT * FROM q", "INSERT INTO e WITH q AS (SELECT 1 AS a UNION SELECT a FROM q) SELECT a, a FROM q"},
	} {
		for _, s := range stmts {
			expectRefused(t, db, s, want)
		}
	}
}

// TestWithErrors compares the errors, in the order sqlite3 finds them, and the
// views made and read.
func TestWithErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	stmts := []string{
		"WITH q AS (SELECT 1), Q AS (SELECT 2) SELECT * FROM nosuch", "WITH q AS (SELECT 1), q AS (SELECT 2) SELEC", "WITH q(a COLLATE nocase) AS (SELECT 1) SELECT 1", "WITH q(a DESC) AS (SELECT 1) SELECT 1", "WITH q() AS (SELECT 1) SELECT 1", "WITH SELECT 1", "WITH q AS MATERIALIZED SELECT 1", "WITH q AS NOT (SELECT 1) SELECT 1", "WITH q AS (DELETE FROM t) SELECT 1", "WITH q AS (SELECT 1),", "WITH q AS", "WITH q", "WITH", "WITH recursive AS (SELECT 1) SELECT 1", "WITH q AS (SELECT 1) EXPLAIN SELECT 1", "WITH q AS (SELECT 1) CREATE TABLE z(a)", "WITH q AS (SELECT 1)", "WITH q AS (SELECT 1 LIMIT 1 UNION SELECT 2) SELECT 1", "WITH q AS (SELECT 1) SELECT 1 LIMIT 1 UNION SELECT 2",
		"WITH q(a) AS (SELECT 1, 2) SELECT * FROM q", "WITH q(a, b) AS (SELECT x.* FROM t) SELECT * FROM q", "WITH q AS (SELECT zz FROM t) SELECT * FROM q", "WITH q AS (SELECT * FROM nosuch) SELECT zz FROM q", "WITH q AS (SELECT a FROM t) SELECT rowid FROM q", "WITH q AS (SELECT 1 AS a) SELECT main.q.a FROM q", "WITH q AS (SELECT 1 AS a) SELECT q.a FROM q AS x", "WITH q AS (SELECT 1) SELECT * FROM main.q", "WITH q AS (WITH r AS (SELECT 1) SELECT * FROM r) SELECT * FROM r",
		// Circular ones.
		"WITH t AS (SELECT * FROM t) SELECT * FROM t", "WITH a AS (SELECT * FROM b), b AS (SELECT * FROM a) SELECT * FROM a", "WITH q AS (SELECT count(*) FROM q) SELECT * FROM q", "WITH q AS (SELECT a FROM q UNION ALL SELECT 2) SELECT * FROM q", "WITH q AS (SELECT 1 AS a INTERSECT SELECT a FROM q) SELECT * FROM q", "WITH q AS (SELECT 1 AS a UNION ALL SELECT (SELECT a FROM q)) SELECT * FROM q", "WITH q AS (SELECT 1 AS a UNION ALL SELECT q.a FROM q, q AS p) SELECT * FROM q", "WITH q AS (SELECT 1 AS a UNION ALL SELECT q.a FROM q, q AS p UNION ALL SELECT a FROM q) SELECT * FROM q",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT c + (SELECT max(a) FROM q) AS z FROM t UNION SELECT 1 ORDER BY z + 0",
		"WITH q AS (SELECT DISTINCT a FROM u) SELECT c + (SELECT max(a) FROM q) AS z FROM t UNION SELECT 1 ORDER BY c + (SELECT max(a) FROM q)",
		// Some errors do not end the search for the other tables.
		"WITH q(a, b) AS (SELECT x.*, 1 FROM t) SELECT * FROM q", "WITH q AS (SELECT x.* FROM t) SELECT * FROM q, nosuch", "WITH q AS (SELECT x.* FROM t), r AS (SELECT 1) SELECT * FROM q, r", "WITH q AS (SELECT x.* FROM t) SELECT * FROM (SELECT * FROM q), nosuch", "WITH q AS (SELECT x.* FROM t) SELECT 1 FROM nosuch UNION SELECT * FROM q", "SELECT 1 FROM v1, nosuch UNION ALL SELECT x.* FROM v1", "SELECT 1 FROM v3, nosuch UNION ALL SELECT x.* FROM t", "SELECT x.*, (SELECT 1 FROM v1, nosuch) FROM v1", "WITH q AS (SELECT 1 FROM (t JOIN u) RIGHT JOIN u AS s USING (a)) SELECT * FROM q, nosuch",
		// After an error, the names are not looked for.
		"WITH q AS (SELECT 1 AS a) SELECT x.*, (SELECT a FROM q) FROM t", "SELECT x.*, (WITH q AS (SELECT 1 AS a) SELECT a FROM q) FROM t",
		// Where the WITH is not seen.
		"WITH q AS (SELECT 1 AS x) SELECT 'a' AS c UNION SELECT 'b' ORDER BY c COLLATE nocase LIMIT (SELECT x FROM q)", "INSERT INTO e WITH q AS (SELECT 1 AS x) VALUES ((SELECT x FROM q), 2)",
		"WITH q AS MATERIALIZED (SELECT 1) SELECT zz FROM q", "WITH q AS MATERIALIZED (SELECT 1 AS a) SELECT * FROM q WHERE a COLLATE nosuch > 1", "WITH q AS (SELECT b COLLATE nosuch AS z FROM t) SELECT * FROM q",
		// Views.
		"CREATE VIEW w1 AS WITH t AS (SELECT 7 AS a) SELECT * FROM t", "SELECT * FROM w1", "CREATE VIEW w2 AS WITH v1 AS (SELECT 8 AS z) SELECT * FROM v1", "SELECT * FROM w2", "SELECT z FROM w2", "DELETE FROM w2", "CREATE VIEW w3(x, y) AS WITH q AS (SELECT 7) SELECT * FROM q", "SELECT * FROM w3", "CREATE VIEW w4 AS WITH q AS (SELECT 7) SELECT * FROM main.q", "SELECT * FROM w4", "CREATE VIEW w5 AS WITH q AS (SELECT a FROM nosuch) SELECT * FROM q", "SELECT * FROM w5",
		"CREATE VIEW w6 AS WITH q AS (SELECT a FROM t UNION SELECT a FROM u ORDER BY 1 COLLATE nocase) SELECT * FROM q WHERE a > 1", "SELECT * FROM w6", "INSERT INTO e SELECT a, a FROM w6 WHERE a < 6", "CREATE VIEW w7 AS SELECT * FROM q", "WITH q AS (SELECT 1) SELECT * FROM w7", "CREATE VIEW w8 AS WITH q AS (SELECT * FROM w8) SELECT * FROM q", "SELECT * FROM w8", "CREATE VIEW w9 AS WITH q AS (SELECT * FROM q) SELECT * FROM q", "SELECT * FROM w9",
		"CREATE VIEW x1 AS WITH q AS (SELECT * FROM aux.x) SELECT 1 FROM aux2.y", "CREATE VIEW x1 AS WITH q AS (SELECT * FROM aux.x) SELECT 1", "CREATE VIEW x1 AS WITH q AS (SELECT * FROM aux.x) SELECT 1 FROM t JOIN u ON (SELECT 1 FROM aux2.y)", "CREATE VIEW x1 AS WITH q AS (SELECT * FROM aux.x) SELECT 1 FROM t WHERE (SELECT 1 FROM aux2.y)", "CREATE VIEW x1 AS WITH q AS (SELECT ?) SELECT 1", "CREATE VIEW x1 AS WITH q AS (SELECT 1), q AS (SELECT 2) SELECT 1", "CREATE VIEW x1 AS SELECT (WITH q AS (SELECT 7 AS a) SELECT a FROM q) AS z FROM (WITH q AS (SELECT 8) SELECT * FROM q)",
	}
	// Ones that read those before them twice: the cursors run out.
	nested := "WITH q0 AS (SELECT 1 AS x)"
	for i := range 10 {
		nested += fmt.Sprintf(", q%d AS (SELECT 1 AS x FROM q%d, q%d AS p)", i+1, i, i)
		if i >= 6 {
			stmts = append(stmts, fmt.Sprintf("%s SELECT zz FROM q%d", nested, i+1))
		}
	}
	// The limit, with the cursors of subqueries that are expanded before and after.
	for n := 80; n <= 90; n++ {
		sub := func(n int) string { return "(SELECT 1 FROM (SELECT 1 FROM t" + strings.Repeat(", t", n-1) + "))" }
		subs := strings.Repeat(sub(180)+", ", 5)
		stmts = append(stmts, fmt.Sprintf("WITH q AS (SELECT 1) SELECT zz FROM %s q", subs+sub(n)+","), fmt.Sprintf("WITH q AS (SELECT 1) SELECT zz FROM q, %s", subs+sub(n)))
	}
	compareWrites(t, flattenSetup, stmts, func(s, err, want string) { t.Errorf("%.300s: %s, want %s", s, err, want) })

	// As deep as the parser's stack goes, and more.
	db := sqlitecli.NewDB(t, flattenSetup)
	for _, c := range []struct {
		open, end string
		limit     int
	}{
		{"WITH q AS (", ") SELECT 1", 497}, {"WITH RECURSIVE q AS (", ") SELECT 1", 414}, {"WITH a AS (SELECT 1), q AS (", ") SELECT 1", 355}, {"WITH q AS (SELECT 1) SELECT * FROM (", ")", 311}, {"WITH RECURSIVE q AS (SELECT 1) SELECT (", ")", 311},
	} {
		for n := c.limit - 2; n < c.limit+2; n++ {
			for _, core := range []string{"SELECT 1", "SELECT (((1)))"} {
				s := strings.Repeat(c.open, n) + core + strings.Repeat(c.end, n)
				_, want := sqlitecli.RunErr(t, db, s+";")
				if _, _, err := query(t, db, s); errString(err) != want {
					t.Errorf("%s, %d times: err = %v, want %q", c.open, n, err, want)
				}
			}
		}
	}
}

// TestWithWrites compares INSERT, UPDATE and DELETE after a WITH clause.
func TestWithWrites(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	stmts := []string{
		"WITH q AS (SELECT a, b FROM t) INSERT INTO e SELECT * FROM q", "WITH q AS (SELECT a, b FROM t) INSERT INTO e(y) SELECT b FROM q WHERE a > 1", "WITH q AS (SELECT DISTINCT x FROM e) INSERT INTO e SELECT q.x, p.x FROM q, q AS p", "WITH q AS (SELECT 1 AS a) INSERT INTO e VALUES ((SELECT a FROM q), 2)", "WITH q AS (SELECT 1 AS a) INSERT INTO e VALUES ((SELECT a FROM q), 2), (3, (SELECT a + 1 FROM q))", "WITH q AS (SELECT 1) INSERT INTO e DEFAULT VALUES", "WITH q AS (SELECT 1) INSERT INTO e VALUES (1, 2), (3, 4)", "WITH q AS (SELECT 1 AS a) INSERT INTO e VALUES (5 IN q, EXISTS (SELECT 1 FROM q))",
		"WITH q AS (SELECT a, b FROM t) UPDATE u SET b = (SELECT max(a) FROM q) WHERE a IN (SELECT a FROM q)", "WITH q AS (SELECT DISTINCT a FROM u) UPDATE t SET c = (SELECT count(*) FROM q), b = (SELECT min(a) FROM q) WHERE a IN q", "WITH q AS MATERIALIZED (SELECT a, b FROM u) UPDATE t SET (b, c) = (SELECT b, a FROM q WHERE q.a = t.a)", "WITH q AS (SELECT max(a) AS m FROM t) UPDATE t SET c = 0 WHERE a = (SELECT m FROM q)", "WITH q AS (SELECT 1) UPDATE e SET x = 1", "WITH q AS (SELECT a FROM t) UPDATE t AS q SET c = (SELECT max(a) FROM q)",
		"WITH q AS (SELECT min(a) AS m FROM t) DELETE FROM t WHERE a = (SELECT m FROM q)", "WITH q AS (SELECT DISTINCT a FROM u) DELETE FROM t WHERE a IN q AND EXISTS (SELECT 1 FROM q WHERE q.a = t.a + 1)", "WITH q AS (SELECT 1) DELETE FROM w", "WITH RECURSIVE q AS (SELECT 1) DELETE FROM e WHERE x = 1 AND y > (SELECT * FROM q)",
		// The table that is written is never one of the WITH.
		"WITH e AS (SELECT 7, 8) INSERT INTO e SELECT * FROM e", "WITH e(x) AS (SELECT 7) UPDATE e SET y = (SELECT x FROM e) WHERE x IN e", "WITH e(x) AS (SELECT 7) DELETE FROM e WHERE x IN (SELECT x FROM e)", "WITH q AS (SELECT 1) INSERT INTO q VALUES (1)", "WITH q AS (SELECT 1) UPDATE q SET x = 1", "WITH q AS (SELECT 1) DELETE FROM q",
		// A WITH in the SELECT hides the one around it; one row of VALUES does not see it.
		"WITH q AS (SELECT 1 AS a), p AS (SELECT 2 AS a) INSERT INTO e WITH q AS (SELECT 3 AS a) SELECT q.a, p.a FROM q, p", "WITH q AS (SELECT 1 AS a) INSERT INTO e WITH q AS (SELECT 3 AS a) VALUES ((SELECT a FROM q), 1)", "INSERT INTO e WITH q AS (SELECT 3 AS a) VALUES ((SELECT a FROM q), 1)", "WITH q AS (SELECT 1 AS a) INSERT INTO e WITH q AS (SELECT 3 AS a) VALUES ((SELECT a FROM q), 1), (2, 3)",
		// Nor is it seen in a view.
		"WITH t AS (SELECT 9 AS a, 9 AS b, 9 AS c) INSERT INTO e SELECT a, b FROM v1", "WITH nothere AS (SELECT 1) INSERT INTO e SELECT * FROM gone",
		// It keeps SELECT * from being a transfer.
		"WITH q AS (SELECT 1) INSERT INTO e SELECT * FROM u", "WITH u AS (SELECT 1, 2) INSERT INTO e SELECT * FROM u",
		// Errors.
		"WITH q AS (SELECT zz) INSERT INTO e VALUES (1, 2)", "WITH q AS (SELECT zz) INSERT INTO e SELECT 1, a FROM q", "WITH q AS (SELECT 1), q AS (SELECT 2) DELETE FROM e", "WITH q AS (SELECT 1) INSERT INTO e SELECT * FROM q", "WITH q AS (SELECT * FROM q) DELETE FROM e WHERE x IN q", "WITH q AS (SELECT 1) DELETE FROM nosuch WHERE a IN q", "WITH q AS (SELECT 1) UPDATE e SET zz = (SELECT * FROM q)", "WITH q(a, b) AS (SELECT 1) UPDATE e SET x = (SELECT a FROM q)",
		"WITH q AS (SELECT 1) DELETE FROM v1 WHERE a IN q", "WITH q AS (SELECT 1) CREATE TABLE z(a)", "WITH q AS (SELECT 1) BEGIN", "WITH q AS (SELECT 1)", "WITH q AS (SELECT 1) DELETE e", "WITH q AS (SELECT 1) WITH p AS (SELECT 1) DELETE FROM e", "WITH q AS (DELETE FROM e) SELECT 1",
	}
	compareWrites(t, flattenSetup, stmts, func(s, err, want string) { t.Errorf("%s: %s, want %s", s, err, want) })

	// Those refused for the triggers of a view come after the errors.
	triggers := flattenSetup + `CREATE TRIGGER d1 INSTEAD OF DELETE ON v1 BEGIN SELECT 1; END; CREATE TRIGGER u1 INSTEAD OF UPDATE ON v1 BEGIN SELECT 1; END;`
	var refused []string
	compareWrites(t, triggers, []string{
		"WITH q AS (SELECT 1) DELETE FROM v1 WHERE a IN q", "WITH q AS (SELECT 1) UPDATE v1 SET a = 1 WHERE a IN q",
		"WITH q AS (SELECT zz) DELETE FROM v1 WHERE a IN q", "WITH q AS (SELECT 1) DELETE FROM v1 WHERE a IN p", "WITH q AS (SELECT 1) UPDATE v1 SET a = zz WHERE a IN q",
	}, func(s, err, want string) {
		if want != "" {
			t.Errorf("%s: %s, want %s", s, err, want)
		}
		refused = append(refused, s)
	})
	if len(refused) != 2 {
		t.Errorf("refused: %q", refused)
	}
}

// TestWithWritesRandom compares random statements that write, whose subqueries
// read common table expressions with the names of the tables.
func TestWithWritesRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *writeSubFrom; seed < *writeSubFrom+*writeSubSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			g := flattenGen{Rand: rand.New(rand.NewSource(int64(seed))), in: seed%2 == 1}
			var stmts []string
			for i := range 30 {
				s := g.putSubqueries(g.write(), 2)
				if i%5 == 4 { // rows for those deleted
					s = g.pick("INSERT INTO t(b, c) SELECT a, b FROM u", "INSERT INTO u SELECT a, a + 0.5 FROM t", "INSERT INTO w SELECT b || a, c FROM t")
				}
				as := func() string { return g.pick(" AS ", " AS ", " AS MATERIALIZED ", " AS NOT MATERIALIZED ") }
				u := "u(a, b)" + as() + g.pick("(SELECT a, b FROM main.u)", "(SELECT DISTINCT a, c FROM main.t)", "(SELECT c, count(*) FROM main.t GROUP BY c)", "(SELECT a, b FROM main.u ORDER BY b LIMIT 3)", "(VALUES (1, 2), (3, 'x'))", "(SELECT a, b FROM main.u UNION ALL SELECT c, a FROM main.t)", "(SELECT x, y FROM e WHERE x > 1)")
				v := "t(a, b, c)" + as() + g.pick("(SELECT * FROM main.t)", "(SELECT a, b, a + 1 FROM u)", "(SELECT p.a, q.b, 1 FROM u AS p, u AS q LIMIT 9)", "(SELECT a, b, c FROM main.t ORDER BY b)", "(SELECT 2, 'b', NULL UNION SELECT a, b, c FROM main.t)")
				stmts = append(stmts, "WITH "+g.pick(u, v+", "+u, u+", "+v)+" "+s)
			}
			compareWrites(t, flattenSetup+inSetup, stmts, func(s, err, want string) {
				t.Errorf("%s: %s, want %s", s, err, want)
			})
		})
	}
}

// TestWithRandom compares random queries whose subqueries in FROM are common
// table expressions.
func TestWithRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *joinFrom; seed < *joinFrom+*joinSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewSource(int64(seed)))
			var joins, nested []string
			for range 80 {
				with := []string{}
				s := joinGen{Rand: r, left: true, sub: true, with: &with}.query()
				if len(with) > 0 {
					s = "WITH " + strings.Join(with, ", ") + " " + s
				}
				joins = append(joins, s)
				s, _ = flattenGen{Rand: r, with: true, compound: true}.query(r.Intn(4), true)
				nested = append(nested, s)
			}
			compareCompiled(t, starSetup()+joinViews, joins)
			compareCompiled(t, flattenSetup+compoundSetup, nested)
		})
	}
}

// compareCompiled is comparePlans for the stmts that sqlite3 compiles. It
// compares the errors of the others.
func compareCompiled(t *testing.T, setup string, stmts []string) {
	t.Helper()
	db := sqlitecli.NewDB(t, setup)
	var good []string
	for _, s := range stmts {
		if _, err := goExplain(db, s); err == nil {
			good = append(good, s)
		} else if _, want := sqlitecli.RunErr(t, db, s+";"); err.Error() != want {
			t.Errorf("%s: %v, want %q", s, err, want)
		}
	}
	comparePlans(t, setup, good)
}
