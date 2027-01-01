package sqlite3utils_test

import (
	"flag"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// compoundOf is arm n times with UNION ALL.
func compoundOf(n int, arm string) string {
	return strings.Join(slices.Repeat([]string{arm}, n), " UNION ALL ")
}

// TestUnionAll compares UNION ALL and a VALUES of one row.
func TestUnionAll(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := flattenSetup + inSetup
	stmts := []string{
		"VALUES (1)", "VALUES (1, 'a', NULL, 2.5)", "VALUES (1) UNION ALL VALUES (2)", "VALUES ((SELECT max(a) FROM t))",
		"SELECT * FROM (VALUES (1, 2))", "SELECT column2 FROM (VALUES (1, 2)) WHERE column1 = 1", "SELECT a + 1 FROM t UNION ALL SELECT * FROM (VALUES (1))",
		"SELECT (VALUES (5)), EXISTS (VALUES (1)), 1 NOT IN (VALUES (1))", "SELECT (1, 2) IN (VALUES (1, 2)), (1, 2) = (VALUES (1, 2))", "SELECT a FROM t WHERE a IN (VALUES (3))",
		"SELECT * FROM t UNION ALL SELECT a, b, 1 FROM u",
		"SELECT b AS q, c FROM t UNION ALL SELECT a AS z, b FROM u", "SELECT max(a) FROM t UNION ALL SELECT DISTINCT a FROM u GROUP BY b LIMIT 5",
		"SELECT DISTINCT b FROM t UNION ALL SELECT b FROM t GROUP BY b HAVING count(*) > 0", "SELECT b FROM t WHERE b = 'b' UNION ALL SELECT a FROM w WHERE a = 'B'",
		"SELECT p FROM (SELECT a AS p FROM t WHERE c) UNION ALL SELECT a FROM v1 UNION ALL SELECT y FROM nested",
		"SELECT p FROM (SELECT a AS p FROM t ORDER BY b LIMIT 2) UNION ALL SELECT a FROM u", "SELECT p FROM (SELECT a AS p FROM t LIMIT 2) UNION ALL SELECT p FROM (SELECT a AS p FROM t LIMIT 1)",
		"SELECT a FROM t WHERE a IN (SELECT a FROM u UNION ALL SELECT 5)", "SELECT a FROM t WHERE a NOT IN (SELECT a FROM u WHERE a UNION ALL SELECT 5)", "SELECT a FROM t WHERE (a, b) IN (SELECT a, 'b' FROM u UNION ALL SELECT 5, 'A')", "SELECT a FROM t WHERE (a, b) NOT IN (SELECT a, 'b' FROM u WHERE a UNION ALL SELECT 5, 'A')",
		"SELECT a FROM t WHERE c IN (SELECT i FROM k UNION ALL SELECT n FROM k)", "SELECT b IN (SELECT a FROM w UNION ALL SELECT 1), a IN (SELECT 'x' UNION ALL SELECT b FROM u) FROM t",
		"SELECT a, (SELECT b WHERE a > 2 UNION ALL SELECT c), (SELECT count(a) UNION ALL SELECT b) FROM t", "SELECT (SELECT max(a) UNION ALL SELECT min(b)) FROM t", "SELECT (SELECT 1 WHERE 0 UNION ALL SELECT min(b)) FROM t GROUP BY c",
		"SELECT (a, b) = (SELECT 1, 2 WHERE 0 UNION ALL SELECT 2, 'b') FROM t",
		"SELECT a FROM t WHERE EXISTS (SELECT 1 WHERE 0 UNION ALL SELECT 1 FROM u WHERE u.a = t.a)",
		// sqlite3 loses the value of the first one.
		"SELECT (SELECT p FROM v2 UNION ALL SELECT DISTINCT 'B' FROM w LIMIT 8 OFFSET 4)", "SELECT (SELECT p FROM v2 UNION ALL SELECT DISTINCT 2 FROM w UNION ALL SELECT DISTINCT 3 FROM w LIMIT 8 OFFSET 3)", "SELECT (SELECT p FROM v2 UNION ALL SELECT 1 LIMIT 8 OFFSET 3)",
		"SELECT a FROM t WHERE EXISTS (SELECT 1 FROM u WHERE u.a = t.a UNION ALL SELECT 2 WHERE c = 'B')", "SELECT EXISTS (SELECT 1 WHERE 0 UNION ALL SELECT 2 WHERE 0), EXISTS (SELECT 1 UNION ALL SELECT 2 LIMIT 0)",
		"SELECT p FROM (SELECT a AS p, c AS q FROM t) WHERE q IN (SELECT p UNION ALL SELECT 2)", "SELECT p FROM (SELECT DISTINCT a AS p, c AS q FROM t) WHERE q IN (SELECT 1 UNION ALL SELECT 2)",
		"SELECT a FROM t WHERE a = 1 AND c IN (SELECT a UNION ALL SELECT 3)", "SELECT a FROM t WHERE (a = 1 OR b = 'x') AND a IN (SELECT 3 UNION ALL SELECT 1)",
		"SELECT max(a) FROM t WHERE a IN (SELECT 3 UNION ALL SELECT 1)", "SELECT (SELECT (SELECT t.a UNION ALL SELECT 2) UNION ALL SELECT 3) FROM t",
		compoundOf(500, "SELECT 1"), compoundOf(501, "VALUES (1)"),
	}
	for _, limit := range []string{"2", "7", "0", "-1", "1 + 1", "(SELECT 6)", "6 OFFSET 2", "3 OFFSET 7", "-1 OFFSET 6", "0 OFFSET 1", "3 OFFSET -1"} {
		stmts = append(stmts, "SELECT a FROM t UNION ALL SELECT a FROM u LIMIT "+limit)
		stmts = append(stmts, "SELECT 1 UNION ALL SELECT a FROM t WHERE b > 'a' UNION ALL SELECT count(*) FROM u GROUP BY a UNION ALL SELECT 3 LIMIT "+limit)
		stmts = append(stmts, "SELECT a FROM t WHERE a IN (SELECT a FROM u UNION ALL SELECT a FROM t LIMIT "+limit+")")
	}
	comparePlans(t, setup, stmts)
	// The names of the columns are those of the first SELECT.
	diffQueries(t, sqlitecli.NewDB(t, setup), []string{
		"VALUES (1, 'a')", "SELECT A, c + 1, b AS z FROM t UNION ALL SELECT x, y, 1 FROM e", "SELECT * FROM u UNION ALL SELECT a, c FROM w", "SELECT a FROM w UNION ALL SELECT 1 UNION ALL SELECT rowid FROM t", "VALUES (1) UNION ALL SELECT a FROM t", "SELECT c FROM w UNION ALL VALUES (1)",
	})

	compareWrites(t, setup, []string{
		"SELECT 1 ORDER BY 1 UNION ALL SELECT 2", "SELECT 1 LIMIT 1 UNION SELECT 2", "SELECT 1 ORDER BY 1 LIMIT 1 EXCEPT SELECT 2", "SELECT 1 LIMIT 1 UNION ALL SELECT 2 INTERSECT SELECT 3", "SELECT 1 UNION ALL SELECT 2 LIMIT 1 UNION ALL SELECT 3",
		"SELECT 1 ORDER BY 1 UNION ALL SELECT 2 LIMIT 1 UNION SELECT 3", "SELECT 1 LIMIT 1 UNION ALL SELECT 2 ORDER", "SELECT 1 LIMIT 1 UNION ALL SELECT 2 )", "SELECT (SELECT 1 LIMIT 1 UNION ALL SELECT 2)", "SELECT (SELECT 1 LIMIT 1 UNION ALL SELECT 2 3",
		"SELECT 1, 2 UNION ALL SELECT 2", "SELECT 1, 2 UNION ALL VALUES (2)", "VALUES (1, 2) UNION ALL SELECT 2", "SELECT 1 UNION ALL SELECT 2, 3 UNION ALL SELECT 4", "SELECT 1, 2 UNION SELECT 2, 3 EXCEPT SELECT 4", "SELECT 1 INTERSECT SELECT 2, 3", "SELECT 1 UNION SELECT 2, 3 EXCEPT SELECT 4, 5",
		"SELECT zz UNION ALL SELECT yy", "SELECT zz UNION ALL SELECT 1, 2", "SELECT zz, 1 UNION ALL SELECT 1", "SELECT zz UNION ALL SELECT 2 FROM nosuch", "SELECT 1 FROM nosuch UNION ALL SELECT 2 FROM nosuch2", "SELECT 1 UNION SELECT yy",
		"SELECT 1 UNION ALL", "SELECT 1 UNION ALL SELECT", "SELECT 1 UNION ALL ALL SELECT 2", "SELECT 1 UNION", "SELECT 1 EXCEPT ALL SELECT 2", "SELECT 1 UNION ALL WITH x AS (SELECT 1) SELECT 2", "SELECT 1 UNION ALL SELECT 2 LIMIT zz", "SELECT 1 UNION ALL SELECT 2 LIMIT 'x'", "SELECT 1 UNION ALL SELECT 2 LIMIT NULL",
		"VALUES", "VALUES (", "VALUES ()", "VALUES (1", "VALUES (1,)", "VALUES (a)", "VALUES (max(1))", "VALUES (1) ORDER BY 1", "VALUES (1) LIMIT 1", "VALUES (1) WHERE 1", "SELECT (VALUES (1, 2))", "SELECT * FROM (VALUES (1, a))", "VALUES (count(*))",
		"SELECT a COLLATE nosuch FROM t UNION ALL SELECT 2", "SELECT p FROM (SELECT a AS p, c AS q FROM t) WHERE p = (SELECT max(q) UNION ALL SELECT 2)", "SELECT (SELECT 1 FROM (SELECT max(t.a)) WHERE 0 UNION ALL SELECT max(t.a)) FROM t", "SELECT (1, 2) UNION ALL SELECT 1", "SELECT a FROM t WHERE a IN (SELECT 1 UNION ALL SELECT 2, 3)", "SELECT a FROM t WHERE a IN (SELECT 1, 2 UNION ALL SELECT 2, 3)", "SELECT a FROM t WHERE (a, b) IN (SELECT 1 UNION ALL SELECT 2)",
		compoundOf(3, "SELECT 1") + " LIMIT 1 UNION ALL " + compoundOf(498, "SELECT 1"), compoundOf(3, "SELECT 1") + " LIMIT 1 UNION ALL " + compoundOf(500, "SELECT 1"),
		"INSERT INTO e VALUES (1, 2), (3) UNION ALL SELECT 1, 2", "CREATE VIEW x8 AS SELECT a FROM temp.u UNION ALL SELECT 1", "CREATE VIEW x8 AS SELECT a FROM zz.u UNION ALL SELECT 1 FROM temp.u",
		compoundOf(501, "SELECT 1"), compoundOf(501, "SELECT 1") + " foo bar", compoundOf(500, "VALUES (1)") + " UNION ALL SELECT 1",
		"INSERT INTO e VALUES (1, 2) UNION ALL SELECT 3, 4", "INSERT INTO e SELECT a, b FROM t UNION ALL SELECT a, b FROM u LIMIT 7", "INSERT INTO e VALUES (1, 2) UNION ALL SELECT 3", "INSERT INTO e VALUES (1) UNION ALL SELECT 3", "INSERT INTO e VALUES (1, 2) UNION ALL SELECT a, zz FROM t", "INSERT INTO e VALUES (1, 2) UNION ALL VALUES (3, 4) UNION ALL SELECT a, c FROM w",
		"INSERT INTO t(b, c) SELECT a, 1 FROM u UNION ALL SELECT a, c FROM w", "INSERT INTO k SELECT 20, 9, 9, 9 UNION ALL SELECT 21, 9, 9, 9", "INSERT INTO u SELECT a + 50, a + 50 FROM t UNION ALL SELECT 1, 2.5", "CREATE TABLE u2(a INT, b REAL, UNIQUE(b))", "INSERT INTO u2 SELECT 1, 97 UNION ALL SELECT * FROM u", "DELETE FROM u2", "INSERT INTO u2 SELECT * FROM u UNION ALL SELECT 1, 99", "INSERT INTO u2 SELECT 1, 98 UNION ALL SELECT * FROM u WHERE 0",
		"UPDATE t SET c = (SELECT b UNION ALL SELECT 1) WHERE a < 3", "UPDATE t SET (b, c) = (SELECT 1, 2 WHERE a = 2 UNION ALL SELECT a, b) WHERE a < 3", "DELETE FROM t WHERE a IN (SELECT a FROM u UNION ALL SELECT 5)",
		"CREATE VIEW x1 AS SELECT 1 UNION ALL SELECT 2, 3", "CREATE VIEW x2 AS SELECT 1 UNION SELECT 2 ORDER BY 1", "CREATE VIEW x3 AS SELECT 1 LIMIT 1 UNION SELECT 2", "CREATE VIEW x4 AS VALUES (1, 2)", "SELECT * FROM x4", "CREATE VIEW x5 AS SELECT 1 UNION ALL SELECT a FROM temp.u", "CREATE VIEW x6 AS SELECT 1 UNION ALL SELECT ?", "CREATE VIEW x7 AS SELECT 1 UNION ALL",
		// A view is looked at before it is refused as a target.
		"CREATE VIEW y1 AS SELECT a, b AS q FROM t UNION ALL SELECT b, a FROM u", "INSERT INTO y1 VALUES (1)", "INSERT INTO y1(a, q) VALUES (1, 2)", "INSERT INTO y1(b) VALUES (1)", "UPDATE y1 SET q = 1", "UPDATE y1 SET a = zz", "DELETE FROM y1 WHERE b",
		"CREATE VIEW y2 AS SELECT * FROM t UNION ALL SELECT 1, 2, 3", "UPDATE y2 SET c = 1", "DELETE FROM y2 WHERE zz", "CREATE VIEW y3 AS SELECT * FROM main.v1 UNION ALL SELECT 1, 2", "UPDATE y3 SET b = 1", "UPDATE y3 SET zz = 1", "CREATE VIEW y4 AS SELECT 1 UNION ALL SELECT 1, 2", "DELETE FROM y4", "UPDATE x4 SET column2 = 1", "UPDATE x4 SET zz = 1",
		"CREATE VIEW y5 AS SELECT 1 AS x UNION ALL SELECT x FROM y5", "DELETE FROM y5", "CREATE VIEW y7 AS SELECT 1 UNION ALL SELECT a COLLATE nope FROM t", "DELETE FROM y7",
	}, func(s, err, want string) { t.Errorf("%.200s: %s, want %s", s, err, want) })

	// As deep as expressions and the parser's stack go, and more.
	deep := sqlitecli.NewDB(t, setup)
	for n := 996; n < 1001; n++ {
		sum := "1" + strings.Repeat("+1", n)
		for _, s := range []string{"SELECT (SELECT " + sum + " UNION ALL SELECT 1)", "SELECT (SELECT 1 UNION ALL SELECT " + sum + ")", "VALUES (" + sum + ")", "SELECT EXISTS (VALUES (" + sum + "))"} {
			_, want := sqlitecli.RunErr(t, deep, "EXPLAIN "+s+";")
			if _, err := goExplain(deep, s); errString(err) != want {
				t.Errorf("%.40s with %d additions: %v, want %q", s, n, err, want)
			}
		}
	}
	for _, f := range []string{
		"VALUES (%s)", "VALUES (1, %s)", "SELECT 1 UNION ALL SELECT %s", "SELECT 1 UNION ALL VALUES (%s)", "SELECT 1 UNION ALL VALUES (1, %s)", "SELECT 1 UNION ALL SELECT 2 LIMIT %s",
		"SELECT (VALUES (%s))", "SELECT (SELECT 1 UNION ALL SELECT %s)", "SELECT * FROM (VALUES (1, %s))", "INSERT INTO e VALUES (1, 2) UNION ALL SELECT 1, %s", "INSERT INTO e VALUES (1, 2) UNION ALL VALUES (1, %s)",
	} {
		for n := 2484; n < 2500; n++ {
			s := fmt.Sprintf(f, strings.Repeat("(", n)+"1"+strings.Repeat(")", n))
			_, want := sqlitecli.RunErr(t, deep, "EXPLAIN "+s+";")
			if _, err := goExplain(deep, s); errString(err) != want {
				t.Errorf("%s with %d parentheses: %v, want %q", f, n, err, want)
			}
		}
	}
}

// TestCompoundMerge compares UNION, EXCEPT, INTERSECT and ORDER BY of a
// compound SELECT.
func TestCompoundMerge(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := flattenSetup + inSetup
	var stmts []string
	for _, op := range []string{"UNION", "EXCEPT", "INTERSECT", "UNION ALL"} {
		for _, s := range []string{
			"SELECT a, b FROM t # SELECT a, b FROM u", "SELECT b FROM t # SELECT a FROM w", "SELECT a FROM w # SELECT b FROM t", "SELECT NULL # SELECT NULL", "SELECT 1 # SELECT 1.0 # SELECT '1'",
			"SELECT a FROM t # SELECT a FROM u # SELECT 3", "SELECT a FROM t # SELECT a FROM u # SELECT 3 # SELECT c FROM t", "SELECT a FROM t # SELECT a FROM u # SELECT 3 # SELECT c FROM t # SELECT 4 # SELECT 5 # VALUES (6)",
			"SELECT a FROM t UNION ALL SELECT 1 # SELECT a FROM u UNION SELECT 9", "SELECT DISTINCT c FROM t # SELECT count(*) FROM u GROUP BY a", "SELECT p FROM v2 # SELECT a FROM v1",
			"SELECT a FROM t WHERE a IN (SELECT a FROM u # SELECT 1)", "SELECT a FROM t WHERE (a, b) NOT IN (SELECT a, b FROM u # SELECT 1, 'a')", "SELECT (SELECT a FROM u # SELECT 1)", "SELECT (1, 2) = (SELECT a, b FROM u # SELECT 1, 2)",
			"SELECT a FROM t WHERE EXISTS (SELECT a FROM u WHERE u.a = t.a # SELECT c)", "SELECT (SELECT t.a # SELECT max(a) FROM u) FROM t",
			"SELECT a FROM t # SELECT a FROM u ORDER BY 1 DESC", "SELECT a, b FROM t # SELECT b, a FROM u ORDER BY 2, 1 DESC", "SELECT a, b, c FROM t # SELECT b, a, 1 FROM u ORDER BY 3 NULLS LAST", "SELECT a, b, c FROM t # SELECT b, a, 1 FROM u ORDER BY 1, 3, 1 DESC",
			"SELECT a AS p, c AS q FROM t # SELECT a AS q, b AS p FROM u ORDER BY p", "SELECT a + 1, c FROM t # SELECT a, b FROM u ORDER BY a + 1", "SELECT a, c FROM t # SELECT b, a FROM u ORDER BY b", "SELECT 1, c FROM t # SELECT max(a), 2 FROM u ORDER BY max(a)", "SELECT a FROM t # SELECT b FROM u ORDER BY u.b",
			"SELECT EXISTS (SELECT a FROM t # SELECT 1 ORDER BY 1)", "SELECT a FROM t WHERE a IN (SELECT a FROM u # SELECT 1 ORDER BY 1 DESC)",
		} {
			stmts = append(stmts, strings.ReplaceAll(s, "#", op))
		}
		for _, limit := range []string{"1", "2", "0", "-1", "1 + 0", "1 OFFSET 0", "1 OFFSET 1", "3 OFFSET 2", "(SELECT 2)"} {
			for _, s := range []string{"SELECT a FROM t # SELECT a FROM u LIMIT ", "SELECT a FROM t # SELECT a FROM u ORDER BY 1 DESC LIMIT ", "SELECT a FROM t # SELECT 1 # SELECT a FROM u # SELECT 2 # SELECT c FROM t ORDER BY a LIMIT "} {
				stmts = append(stmts, strings.ReplaceAll(s, "#", op)+limit)
			}
		}
	}
	stmts = append(stmts,
		// A name that a query does not have marks its first column as read.
		"SELECT b, c FROM t UNION SELECT a AS zz, b FROM u ORDER BY zz", "SELECT b FROM t UNION ALL SELECT p FROM (SELECT a AS p, b AS q FROM u) UNION ALL SELECT 1 AS zz ORDER BY zz",
		"SELECT q FROM (SELECT b || 'x' AS p, a AS q FROM t LIMIT 3) UNION SELECT 1 AS zz ORDER BY zz", "SELECT q FROM (SELECT DISTINCT b || 'x' AS p, a AS q FROM t) UNION ALL SELECT 1 AS zz ORDER BY zz",
		// An AS name comes before a column of the table.
		"SELECT a AS b, b AS x FROM t UNION SELECT a, b FROM u ORDER BY b DESC",
		"SELECT b COLLATE nocase FROM t UNION ALL SELECT a FROM w ORDER BY b COLLATE binary", "SELECT b FROM t UNION ALL SELECT a FROM w ORDER BY 1 COLLATE nocase COLLATE binary DESC",
		strings.ReplaceAll(compoundOf(40, "SELECT a FROM t"), " ALL", ""), compoundOf(33, "SELECT a FROM t")+" ORDER BY 1 LIMIT 5",
	)
	comparePlans(t, setup, stmts)
	diffQueries(t, sqlitecli.NewDB(t, setup), []string{
		"SELECT A, b AS z FROM t UNION SELECT a, b FROM u", "SELECT a AS q FROM t EXCEPT SELECT a AS r FROM u ORDER BY r",
	})
	many := strings.Repeat("1, ", 2000)
	compareWrites(t, setup, []string{
		"SELECT 1 UNION SELECT 2 ORDER BY 2", "SELECT 1 UNION SELECT 2 ORDER BY 0", "SELECT 1 UNION SELECT 2 ORDER BY 1, -1", "SELECT 1, 2 UNION SELECT 2, 3 ORDER BY 1, 2, 3", "SELECT 1 UNION SELECT 2 ORDER BY zz", "SELECT 1 UNION SELECT 2 ORDER BY 1, zz, 3", "SELECT 1 UNION ALL SELECT 2 ORDER BY 3, zz",
		"SELECT a FROM t UNION SELECT b FROM u ORDER BY c", "SELECT a FROM t UNION SELECT b FROM u ORDER BY (SELECT 1)", "SELECT 1 UNION SELECT 2 ORDER BY 1.0", "SELECT a FROM t UNION SELECT 2 ORDER BY likely(a)", "SELECT 1 UNION SELECT 2 ORDER BY 'x'", "SELECT zz UNION SELECT 2 ORDER BY 9", "SELECT a FROM t UNION SELECT b FROM u ORDER BY nosuch(a)",
		"SELECT a FROM t WHERE EXISTS (SELECT 1 UNION SELECT 2 ORDER BY t.a)", "SELECT 1 UNION SELECT 2 ORDER BY " + many + "1", "SELECT 1 UNION SELECT 2 ORDER BY " + many[3:] + "1", "SELECT 1 UNION SELECT 2 LIMIT 'x'", "SELECT 1, 2 UNION SELECT 3 ORDER BY 7",
		"INSERT INTO e SELECT a, b FROM t UNION SELECT a, b FROM u ORDER BY 2 DESC LIMIT 4", "INSERT INTO e SELECT a, b FROM t EXCEPT SELECT a, b FROM u", "INSERT INTO e VALUES (1, 2) INTERSECT SELECT 1, 2",
		"UPDATE t SET c = (SELECT b UNION SELECT 1 ORDER BY 1 DESC) WHERE a < 3", "UPDATE t SET (b, c) = (SELECT 1, a EXCEPT SELECT 1, 2)", "DELETE FROM t WHERE a IN (SELECT a FROM u INTERSECT SELECT a FROM t)",
		"CREATE VIEW x1 AS SELECT a FROM t UNION SELECT b FROM u ORDER BY b", "CREATE VIEW x2 AS SELECT 1 UNION SELECT 2 ORDER BY zz", "DELETE FROM x1", "DELETE FROM x2",
		// A name that the table of a statement does not have.
		"UPDATE t SET a = zz", "DELETE FROM t WHERE zz",
	}, func(s, err, want string) { t.Errorf("%.200s: %s, want %s", s, err, want) })
}

// compoundSetup adds views that are compound SELECTs to flattenSetup.
const compoundSetup = `
	CREATE VIEW m1 AS SELECT a, b FROM t UNION SELECT a, b FROM u;
	CREATE VIEW m2(p, q) AS SELECT CAST(a AS INT), b FROM u UNION ALL SELECT a, c FROM t WHERE a > 1 UNION ALL VALUES (7, 2.5);
	CREATE VIEW m3 AS VALUES (1, 'a'), (2, 'B'), (NULL, 3);
	CREATE VIEW m4 AS SELECT a, c AS b FROM w EXCEPT SELECT 'B', 1 ORDER BY 1 COLLATE rtrim;
	CREATE VIEW m5 AS SELECT a, b AS q FROM t UNION ALL SELECT p, q FROM m2 ORDER BY 2 DESC LIMIT 6;`

// TestCompoundFrom compares compound SELECTs in FROM and in views.
func TestCompoundFrom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := flattenSetup + inSetup + compoundSetup
	var stmts []string
	for _, op := range []string{"UNION", "EXCEPT", "INTERSECT", "UNION ALL"} {
		for _, s := range []string{
			// WHERE goes into each query, with the collations of the first one.
			"SELECT * FROM (SELECT a, b FROM t # SELECT 1, 'x') WHERE b = 'X' AND a", "SELECT * FROM (SELECT a, b FROM u # SELECT 1, 'x') WHERE b > 1 AND a IN (1, 2)", "SELECT * FROM (SELECT 'X' AS b # SELECT b FROM t) WHERE b = 'x'",
			"SELECT * FROM (SELECT b FROM t # SELECT 'X' COLLATE binary) WHERE b = 'x'", "SELECT * FROM (SELECT b COLLATE binary AS b FROM t # SELECT 'X') WHERE b = 'x'", "SELECT * FROM (SELECT b COLLATE nocase AS b FROM u # SELECT 'X') WHERE b = 'x'",
			"SELECT * FROM (SELECT a FROM u # SELECT count(*) FROM t # SELECT max(a) FROM u GROUP BY b) WHERE a > 1", "SELECT * FROM (SELECT a FROM u # SELECT 5 LIMIT 3) WHERE a > 1", "SELECT * FROM (SELECT a FROM u # SELECT 5 ORDER BY 1 DESC) WHERE a IN (SELECT a FROM t)",
			"SELECT a FROM t WHERE EXISTS (SELECT 1 FROM (SELECT b AS p FROM u # SELECT 3) WHERE p = t.a)", "SELECT a, (SELECT max(p) FROM (SELECT b AS p FROM u WHERE a > t.a # SELECT 3)) FROM t", "SELECT a, (SELECT p FROM (SELECT b AS p, a AS q FROM u WHERE a > t.a # SELECT 3, 4)) FROM t",
			// The columns that are not read.
			"SELECT p FROM (SELECT a AS p, b || 'x' AS q FROM t # SELECT 1, a + 1 FROM u # SELECT 2, 3)", "SELECT p FROM (SELECT a AS p, b || 'x' AS q FROM t # SELECT 1, a + 1 FROM u ORDER BY 2)", "SELECT 1 FROM (SELECT DISTINCT a AS p, b || 'x' AS q FROM t # SELECT 1, 2)", "SELECT q FROM (SELECT a AS p, b AS q FROM t # SELECT max(a), 2 FROM u)",
			// The order of the subquery.
			"SELECT p FROM (SELECT a AS p, b AS q FROM t # SELECT 1, a FROM u ORDER BY 1) ORDER BY p", "SELECT p FROM (SELECT a AS p, b AS q FROM t # SELECT 1, a FROM u ORDER BY 1 LIMIT 4) ORDER BY p", "SELECT p FROM (SELECT a AS p, b AS q FROM t # SELECT 1, a FROM u ORDER BY 1, 2 LIMIT 4) ORDER BY p DESC",
			"SELECT p, count(*) FROM (SELECT a AS p FROM t # SELECT 1 FROM u ORDER BY 1 LIMIT 9) GROUP BY p", "SELECT DISTINCT p FROM (SELECT a AS p FROM t # SELECT 1 FROM u)", "SELECT p FROM (SELECT a AS p FROM t # SELECT 1 FROM u LIMIT 2) LIMIT 1",
			"SELECT sum(p), min(p), count(p) FROM (SELECT a AS p FROM t # SELECT 1 FROM u)", "SELECT p + 1 FROM (SELECT a AS p FROM t # SELECT 1) ORDER BY p + 1", "SELECT * FROM (SELECT a FROM t # SELECT 1) UNION SELECT 9",
			"SELECT count(*) FROM (SELECT a FROM t WHERE a # SELECT 1)", "SELECT count(*) FROM (SELECT DISTINCT a FROM t # SELECT 1)", "SELECT count(*) FROM (SELECT a FROM t # SELECT 1 LIMIT 3)", "SELECT count(*) FROM (SELECT a FROM t # SELECT 1) WHERE a", "SELECT count(a) FROM (SELECT a FROM t # SELECT 1)", "SELECT count(*), 1 FROM (SELECT a FROM t # SELECT 1)", "SELECT count(*) FROM (SELECT a FROM t # SELECT 1) GROUP BY a", "SELECT count(*) FROM (SELECT a FROM t # SELECT 1) HAVING 1",
			"SELECT t.a, (SELECT count(*) FROM (SELECT t.a # SELECT 1)) FROM t",
		} {
			stmts = append(stmts, strings.ReplaceAll(s, "#", op))
		}
		// The affinity of a column, from the types of all queries.
		for _, e := range []string{"a", "1", "'1'", "NULL", "x'31'", "CAST(a AS INT)", "CAST(a AS TEXT)", "+a", "+b", "+(a || '')", "a || ''", "a COLLATE nocase", "(SELECT a)", "max(a)", "a LIKE '1'", "CASE WHEN a THEN 'x' ELSE 2 END", "CASE a WHEN 1 THEN '2' END", "a = 1"} {
			for _, s := range []string{"SELECT % AS p FROM u # SELECT a FROM t", "SELECT a AS p FROM t # SELECT % FROM u", "SELECT b AS p FROM t # SELECT % FROM u", "SELECT CAST(a AS REAL) AS p FROM t # SELECT % FROM u", "SELECT NULL AS p # SELECT % FROM u # SELECT b FROM t"} {
				s = strings.ReplaceAll(strings.ReplaceAll(s, "#", op), "%", e)
				stmts = append(stmts, "SELECT p = '1', p < '2', p IN ('1', 2) FROM ("+s+" ORDER BY 1)")
			}
		}
	}
	for _, from := range []string{"m1", "m3", "m4", "m5", "(SELECT * FROM m3)", "(SELECT * FROM m1 UNION ALL SELECT * FROM m3)", "(VALUES (1, 2), (3, 'x'))", "(VALUES (1, (SELECT 2)), (3, (SELECT max(a) FROM t)))"} {
		stmts = append(stmts, "SELECT * FROM "+from, "SELECT 1 FROM "+from+" AS s ORDER BY 1", "SELECT count(*) FROM "+from+" WHERE 1", "SELECT a FROM t WHERE (a, b) IN (SELECT * FROM "+from+")")
	}
	stmts = append(stmts,
		"SELECT q FROM m2 WHERE p = 7 GROUP BY q", "SELECT DISTINCT p FROM m2", "SELECT column1 FROM m3 WHERE column2 = 'b' COLLATE nocase",
		// A UNION ALL that is merged with the query around it.
		"SELECT * FROM (SELECT a FROM t UNION ALL SELECT a FROM u)", "SELECT a + 1, b FROM (SELECT a, b FROM t UNION ALL SELECT a + 1, a FROM w WHERE c UNION ALL SELECT b, b FROM t) WHERE b = 'B' AND a", "SELECT a FROM (SELECT a, c FROM t UNION ALL SELECT a, c FROM t ORDER BY c) ORDER BY a DESC LIMIT 3 OFFSET 1", "SELECT a FROM (SELECT a FROM t UNION ALL SELECT a FROM t LIMIT 7)", "SELECT a FROM (SELECT a FROM t UNION ALL SELECT a FROM t) LIMIT 7 OFFSET 2",
		"SELECT b COLLATE binary, a FROM (SELECT b, a FROM t UNION ALL SELECT b COLLATE rtrim, a FROM t) ORDER BY 1, 2", "SELECT (b COLLATE binary) || 'x' FROM (SELECT b FROM t UNION ALL SELECT a FROM w) ORDER BY 1", "SELECT b FROM (SELECT b FROM t UNION ALL SELECT a FROM w) ORDER BY b COLLATE binary DESC", "SELECT b FROM (SELECT a AS b FROM w UNION ALL SELECT b FROM t) WHERE b = 'X' ORDER BY 1",
		"SELECT p FROM (SELECT p FROM (SELECT a AS p FROM t UNION ALL SELECT a FROM u) WHERE p > 1 UNION ALL SELECT n FROM k) WHERE p < 4", "SELECT x FROM (SELECT p AS x FROM (SELECT a AS p FROM t UNION ALL SELECT a FROM u)) ORDER BY x", "SELECT p FROM (SELECT p FROM (SELECT a AS p FROM t LIMIT 2) UNION ALL SELECT a FROM u) WHERE p", "SELECT p FROM (SELECT p FROM (SELECT a AS p FROM t LIMIT 2) UNION ALL SELECT a FROM u)", "SELECT p FROM (SELECT a AS p FROM u UNION ALL SELECT p FROM (SELECT a AS p FROM t LIMIT 2)) LIMIT 5",
		"SELECT a FROM (SELECT a FROM t UNION ALL SELECT a FROM u) UNION ALL SELECT 1", "SELECT 1 UNION SELECT a FROM (SELECT a FROM t UNION ALL SELECT a FROM u)", "SELECT 1 EXCEPT SELECT a FROM (SELECT a FROM t UNION ALL SELECT a FROM u) EXCEPT SELECT 2", "SELECT a FROM (SELECT a FROM t UNION ALL SELECT a FROM u) INTERSECT SELECT a FROM (SELECT a FROM t UNION ALL SELECT a FROM u) ORDER BY 1 LIMIT 2",
		"SELECT a, (SELECT b FROM u WHERE u.a = s.a), a IN (SELECT a FROM u), EXISTS (SELECT 1 FROM w WHERE c = s.a) FROM (SELECT a FROM t UNION ALL SELECT a FROM u) s ORDER BY a", "SELECT a FROM t WHERE a IN (SELECT * FROM (SELECT a FROM t UNION ALL SELECT a FROM u) WHERE a > 1)", "SELECT (SELECT p FROM (SELECT b AS p, a AS q FROM t UNION ALL SELECT b, a FROM t) WHERE q = t.a), EXISTS (SELECT 1 FROM (SELECT a FROM t UNION ALL SELECT a FROM u) WHERE a > t.c) FROM t",
		"SELECT max(p) FROM (SELECT p FROM (SELECT a AS p FROM t UNION ALL SELECT a FROM u) WHERE p < 4)", "SELECT (SELECT max(t.a) FROM (SELECT a FROM u UNION ALL SELECT a FROM u)) FROM t",
		"SELECT * FROM ("+compoundOf(500, "SELECT a FROM u")+") WHERE a = 1", "SELECT a FROM ("+compoundOf(300, "SELECT a FROM u")+") UNION ALL SELECT a FROM ("+compoundOf(300, "SELECT a FROM u")+")",
		// A count(*) of a UNION ALL is the sum of the counts.
		"SELECT count(*) FROM (SELECT 1 UNION ALL SELECT 2)", "SELECT count(*) FROM m3", "SELECT count(*) FROM (SELECT a FROM t UNION ALL SELECT b FROM u UNION ALL SELECT a FROM m1) LIMIT 1", "SELECT DISTINCT count(*) FROM (SELECT a, b FROM t UNION ALL SELECT a, c FROM w ORDER BY 2)", "SELECT a, (SELECT count(*) FROM (SELECT a FROM u UNION ALL SELECT 1)) FROM t", "SELECT a, (SELECT count(*) FROM (SELECT t.a FROM u UNION ALL SELECT 1)) FROM t", "SELECT count(*) + 0 FROM (SELECT 1 UNION ALL SELECT 2)",
		"SELECT count(*) FROM (SELECT * FROM (SELECT a FROM t UNION ALL SELECT a FROM u) UNION ALL SELECT 1)",
		// Each has one reason for which sqlite3 does not merge the UNION ALL.
		"SELECT max(a) FROM (SELECT a FROM t UNION ALL SELECT a FROM t)", "SELECT a FROM (SELECT a FROM t UNION ALL SELECT a FROM t) GROUP BY a", "SELECT DISTINCT a FROM (SELECT a FROM t UNION ALL SELECT a FROM t)", "SELECT a FROM (SELECT a FROM t UNION ALL SELECT a FROM t) ORDER BY a + 1", "SELECT a FROM (SELECT a FROM t UNION ALL SELECT a FROM t ORDER BY 1)",
		"SELECT a FROM (SELECT a FROM t UNION ALL SELECT DISTINCT a FROM t)", "SELECT a FROM (SELECT DISTINCT a FROM t UNION ALL SELECT a FROM t)", "SELECT a FROM (SELECT a FROM t UNION ALL SELECT a FROM t GROUP BY a)", "SELECT a FROM (SELECT a FROM t GROUP BY a UNION ALL SELECT a FROM t)", "SELECT c FROM (SELECT c FROM t UNION ALL SELECT x'31')", "SELECT c FROM (SELECT c + 1 AS c FROM t UNION ALL SELECT 1 UNION ALL SELECT c + 1 FROM t)",
		"SELECT a FROM (SELECT a FROM t UNION ALL SELECT b FROM t)", "SELECT a FROM (SELECT a FROM t UNION SELECT a FROM t UNION ALL SELECT a FROM t)", "SELECT a FROM (SELECT a FROM t UNION ALL SELECT a FROM t LIMIT 4) WHERE a > 1",
		// And for which it counts the rows one by one.
		"SELECT count(*) FROM (SELECT a FROM t UNION SELECT a FROM u)", "SELECT count(*) FROM (SELECT a FROM t UNION ALL SELECT a FROM u) ORDER BY 1", "SELECT count(*) FROM (SELECT a FROM t UNION ALL SELECT max(a) FROM u)", "SELECT count(*) FROM (SELECT max(a) FROM t UNION ALL SELECT a FROM u)",
		// The ORDER BY of a merge with COLLATE.
		"SELECT b FROM t UNION SELECT a FROM w ORDER BY 1 COLLATE binary", "SELECT b, a FROM t EXCEPT SELECT a, 1 FROM w ORDER BY b COLLATE binary DESC, 2 LIMIT 3 OFFSET 1", "SELECT a FROM w UNION ALL SELECT 1 INTERSECT SELECT a FROM w ORDER BY a COLLATE nocase",
		"SELECT a FROM t WHERE b IN (SELECT b FROM t UNION SELECT a FROM w ORDER BY 1 COLLATE binary LIMIT 2)", "SELECT (SELECT b FROM t UNION SELECT a FROM w ORDER BY b COLLATE binary) FROM t", "SELECT * FROM (SELECT b FROM t UNION SELECT a FROM w ORDER BY b COLLATE rtrim)",
	)
	comparePlans(t, setup, stmts)
	db := sqlitecli.NewDB(t, setup)
	diffQueries(t, db, []string{"SELECT * FROM m1", "SELECT * FROM m2 LIMIT 0", "SELECT * FROM m3", "SELECT A, B AS z FROM t UNION SELECT a, b FROM u ORDER BY 1 COLLATE nocase", "SELECT A + 1 FROM t UNION SELECT a FROM u ORDER BY 1 COLLATE nocase"})
	compareWrites(t, setup, []string{
		"SELECT * FROM (SELECT 1 UNION SELECT 2, 3)", "SELECT zz FROM (SELECT 1 AS a UNION SELECT 2 AS zz)", "SELECT * FROM (SELECT 1 AS a UNION SELECT 2) WHERE zz", "SELECT * FROM (SELECT 1 AS a UNION SELECT 2 ORDER BY 3)", "SELECT rowid FROM m1", "SELECT * FROM (SELECT (1, 2) AS a UNION SELECT 2) WHERE a",
		"SELECT * FROM (SELECT a COLLATE nosuch AS a FROM t UNION SELECT 2)", "SELECT * FROM (SELECT a FROM t UNION SELECT 2 COLLATE nosuch)", "SELECT * FROM (SELECT a FROM t UNION SELECT 2 COLLATE nosuch) WHERE a", "SELECT * FROM (SELECT a FROM t UNION ALL SELECT 2 COLLATE nosuch) WHERE a", "SELECT 1 FROM (SELECT a FROM t UNION ALL SELECT 2 COLLATE nosuch)",
		"SELECT b FROM t UNION SELECT a FROM w ORDER BY 1 COLLATE nosuch", "SELECT b FROM t UNION SELECT a FROM w ORDER BY zz COLLATE nocase", "SELECT 1 AS a UNION SELECT 2 ORDER BY a + 1 COLLATE nocase", "SELECT 1 UNION SELECT 2 ORDER BY 1, (SELECT 1) COLLATE nocase", "SELECT 1 UNION SELECT 2 ORDER BY 1 COLLATE nocase, 7", "SELECT a FROM t UNION SELECT 2 LIMIT zz", "SELECT a FROM t UNION SELECT 2 ORDER BY zz COLLATE nocase LIMIT yy", "SELECT zz FROM t UNION SELECT 2 ORDER BY 7 COLLATE nocase", "SELECT b FROM t UNION SELECT a FROM w ORDER BY 2 COLLATE nocase", "SELECT b FROM t UNION SELECT a, 1 FROM w ORDER BY 1 COLLATE nocase", "SELECT b AS q FROM t UNION SELECT a AS r FROM w ORDER BY r COLLATE nocase",
		// sqlite3 takes the GROUP BY of the last query out of the compound SELECT.
		"SELECT b FROM t GROUP BY b UNION SELECT max(a) FROM w GROUP BY c ORDER BY 1 COLLATE binary", "SELECT b FROM t GROUP BY b UNION SELECT max(a) AS c FROM w GROUP BY b ORDER BY 1 COLLATE binary",
		"SELECT count(*) FROM (VALUES (1)" + strings.Repeat(", ((SELECT 2))", 998) + ")", "SELECT count(*) FROM (VALUES (1)" + strings.Repeat(", ((SELECT 2))", 999) + ")", "SELECT a FROM t WHERE a IN (SELECT z FROM (SELECT 'b' AS z INTERSECT SELECT 'a' COLLATE nosuch UNION SELECT 2 LIMIT 3) WHERE z > 1 GROUP BY z)", "SELECT z FROM (SELECT 'b' AS z INTERSECT VALUES ('a' COLLATE nosuch) UNION SELECT a FROM t LIMIT 3) WHERE z > 1", "SELECT a FROM (SELECT (1, 2) AS a FROM t UNION ALL SELECT a FROM u)", "SELECT 1 FROM (SELECT a FROM t UNION ALL SELECT (1, 2) AS a FROM u) WHERE a", "SELECT a FROM (SELECT a COLLATE nosuch AS a FROM t UNION ALL SELECT a FROM t) ORDER BY 1", "SELECT a FROM (SELECT a FROM t UNION ALL SELECT a COLLATE nosuch FROM t) WHERE a = 1",
		"INSERT INTO e(x) SELECT a, a FROM (SELECT a FROM t UNION ALL SELECT a FROM t)", "INSERT INTO e SELECT a, 1 FROM (SELECT a FROM t UNION ALL SELECT a FROM u)", "UPDATE t SET c = (SELECT count(*) FROM (SELECT a FROM u UNION ALL SELECT b FROM u)) WHERE a = 1", "DELETE FROM t WHERE a IN (SELECT p FROM (SELECT a AS p FROM u UNION ALL SELECT a FROM u) WHERE p > 2)",
		"INSERT INTO e SELECT * FROM m1", "INSERT INTO e SELECT b, a FROM (SELECT a, b FROM t EXCEPT SELECT 1, 'b') WHERE a < 5", "INSERT INTO e SELECT a, b FROM t UNION SELECT a, c FROM w ORDER BY 2 COLLATE nocase, 1", "UPDATE t SET c = (SELECT max(q) FROM m2 WHERE p = a) WHERE a < 4", "DELETE FROM t WHERE a IN (SELECT a FROM m1 WHERE b > 1)",
		"CREATE VIEW x1 AS SELECT * FROM m1 UNION SELECT 1, 2 ORDER BY 1 COLLATE nocase", "SELECT * FROM x1", "CREATE VIEW x2(a) AS SELECT * FROM m1 UNION SELECT 1, 2", "SELECT * FROM x2", "CREATE VIEW x3 AS SELECT 1 UNION SELECT a FROM x3", "SELECT * FROM x3", "CREATE VIEW x4 AS SELECT 1 AS a UNION SELECT zz FROM t", "SELECT a FROM x4", "CREATE VIEW x5 AS SELECT 1 AS a UNION SELECT 2, 3", "SELECT a FROM x5",
	}, func(s, err, want string) { t.Errorf("%.200s: %s, want %s", s, err, want) })
}

var (
	compoundFrom  = flag.Int("compoundfrom", 0, "first seed of TestCompoundRandom")
	compoundSeeds = flag.Int("compoundseeds", 8, "number of seeds of TestCompoundRandom")
)

// TestCompoundRandom is TestInSubqueryRandom with compound SELECTs, as the
// statement, in FROM and as subqueries.
func TestCompoundRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *compoundFrom; seed < *compoundFrom+*compoundSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			compareExprSubqueries(t, flattenGen{Rand: rand.New(rand.NewSource(int64(seed))), in: seed%2 == 1, compound: true}, flattenSetup+inSetup+compoundSetup)
		})
	}
}

// subquery makes a query: with g.compound, sometimes a compound one.
func (g flattenGen) subquery(depth int, top bool) (sql string, names []string) {
	if !g.compound || g.Intn(2) == 0 {
		return g.query(depth, top)
	}
	arm := g
	arm.arm = true
	arm.compound = g.Intn(3) == 0 // or the statements get too long
	sql, names = arm.query(depth, false)
	if g.Intn(3) == 0 { // one that is merged into the query around it
		sql = strings.Join(slices.Repeat([]string{sql}, 2+g.Intn(2)), " UNION ALL ")
		return sql + g.pick("", "", "", " ORDER BY 1", " LIMIT 3"), names
	}
	op := ""
	for range 1 + g.Intn(4) {
		if op == "" || g.Intn(2) == 0 {
			op = g.pick(" UNION ALL ", " UNION ALL ", " UNION ", " EXCEPT ", " INTERSECT ")
		}
		for {
			if s, n := arm.query(g.Intn(depth+1), false); len(n) == len(names) {
				sql += op + s
				break
			}
		}
	}
	for i := range g.Intn(3) {
		sql += []string{" ORDER BY ", ", "}[i] + fmt.Sprint(1+g.Intn(len(names)))
		sql += g.pick("", "", "", " COLLATE nocase", " COLLATE binary") + g.pick("", "", " DESC", " NULLS LAST", " DESC NULLS FIRST")
	}
	return sql + g.pick("", "", fmt.Sprintf(" LIMIT %d", g.Intn(9)), fmt.Sprintf(" LIMIT %d OFFSET %d", g.Intn(9), g.Intn(5))), names
}
