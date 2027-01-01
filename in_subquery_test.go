package sqlite3utils_test

import (
	"flag"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// inSetup adds to flattenSetup a table with indexes of each kind that the
// values on the right of an IN may be read from.
const inSetup = `
	CREATE TABLE k(i INTEGER PRIMARY KEY, n INT NOT NULL UNIQUE, d TEXT, z COLLATE rtrim);
	CREATE UNIQUE INDEX kd ON k(d DESC);
	CREATE INDEX kz ON k(z DESC, n);
	INSERT INTO k VALUES (1, 5, 'b', 'x'), (2, 3, NULL, 'x '), (5, 1, 'B', NULL), (7, 2, '1', 2.5);`

// TestInSubquery compares IN with a SELECT or a table on the right.
func TestInSubquery(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	fail := func(s, err, want string) { t.Errorf("%s: %s, want %s", s, err, want) }
	comparePlans(t, flattenSetup+inSetup, []string{
		"SELECT a FROM t WHERE a IN (SELECT a FROM u)",
		"SELECT a FROM t WHERE c IN (SELECT a FROM u)",
		"SELECT a FROM t WHERE c NOT IN (SELECT a FROM u)",
		"SELECT a FROM t WHERE b IN (SELECT a FROM w)",
		"SELECT a FROM t WHERE b NOT IN (SELECT a FROM w)",
		"SELECT a, b IN (SELECT b FROM t) FROM t",
		"SELECT a IN (SELECT rowid FROM u) FROM t",
		"SELECT a FROM t WHERE a IN (SELECT rowid FROM u)",
		"SELECT a FROM t WHERE a NOT IN (SELECT rowid FROM u)",
		"SELECT a, c IN (SELECT rowid FROM u) FROM t",
		"SELECT x, x IN (SELECT a FROM t) FROM e",
		"SELECT x FROM e WHERE x IN (SELECT a FROM t)",
		"SELECT x FROM e WHERE x IN (SELECT b FROM u)",
		"SELECT x FROM e WHERE x IN (SELECT a FROM w)",
		"SELECT x FROM e WHERE x NOT IN (SELECT a FROM w)",
		"SELECT a FROM t WHERE c IN (SELECT a FROM u WHERE u.a = t.a)",
		"SELECT a FROM t WHERE c IN (SELECT a FROM u ORDER BY b LIMIT 2)",
		"SELECT a FROM t WHERE c IN (SELECT a FROM u ORDER BY b)",
		"SELECT a FROM t WHERE c IN (SELECT DISTINCT a FROM u)",
		"SELECT a FROM t WHERE c IN (SELECT count(*) FROM u)",
		"SELECT a FROM t WHERE c IN (SELECT a FROM u GROUP BY a)",
		"SELECT a FROM t WHERE c IN one",
		"SELECT a FROM t WHERE c IN main.one",
		"SELECT a FROM t WHERE c IN one()",
		"SELECT a FROM t WHERE c IN ((SELECT 1))",
		"SELECT a FROM t WHERE c IN ((SELECT 1), 2)",
		"SELECT 1 IN (SELECT 1)",
		"SELECT 1 IN (SELECT 2), NULL IN (SELECT 1), NULL IN (SELECT 1 WHERE 0), 1 NOT IN (SELECT NULL)",
		"SELECT a FROM t WHERE c = 1 AND b IN (SELECT a FROM w)",
		"SELECT a FROM t WHERE c IN (SELECT a FROM u) AND b IN (SELECT a FROM w)",
		"SELECT a FROM t WHERE a IN (SELECT a FROM u) OR b IN (SELECT a FROM w)",
		"SELECT a FROM t WHERE c IN (SELECT a FROM u) OR b = 'x'",
		"SELECT * FROM (SELECT DISTINCT a, c FROM t) WHERE a IN (SELECT a FROM u)",
		"SELECT * FROM (SELECT a, count(*) AS n FROM t GROUP BY a) WHERE a IN (SELECT a FROM u)",
		"SELECT * FROM v1 WHERE a IN (SELECT a FROM u)",
		"SELECT 1 IN 'one'",
		"SELECT max(a) FROM t WHERE a IN (SELECT a FROM u)",
		"SELECT count(*) FROM t WHERE b IN (SELECT a FROM w) GROUP BY c IN (SELECT a FROM u)",
		"SELECT c IN (SELECT a FROM u), count(*) FROM t GROUP BY c IN (SELECT a FROM u)",
		"SELECT a FROM t ORDER BY c IN (SELECT a FROM u), a",
		"SELECT a FROM t WHERE a IN (SELECT ALL a FROM u) ORDER BY a DESC LIMIT 2",
		"SELECT a FROM t WHERE CASE WHEN c IN (SELECT a FROM u) THEN 1 END",
		"SELECT sum(c IN (SELECT a FROM u)) FROM t",
		"SELECT a FROM t WHERE c COLLATE nocase IN (SELECT a FROM w)",
		"SELECT a FROM t WHERE c + 0 IN (SELECT a FROM w)",
		"SELECT a FROM t WHERE a = 1 AND a IN (SELECT a FROM u)",
		"SELECT 't' IN (SELECT name FROM sqlite_schema)",
		// Rowids and indexes, unique or not, ascending or not, that may hold NULL
		// or not, compared with other affinities and collations.
		"SELECT a, a IN (SELECT i FROM k), c IN (SELECT n FROM k), b IN (SELECT d FROM k), b COLLATE binary NOT IN (SELECT d FROM k), c IN (SELECT z FROM k), b IN (SELECT z FROM k) FROM t",
		"SELECT a FROM t WHERE a IN (SELECT n FROM k)", "SELECT a FROM t WHERE c IN (SELECT n FROM k) ORDER BY c DESC", "SELECT a FROM t WHERE b COLLATE binary IN (SELECT d FROM k)", "SELECT a FROM w WHERE a IN (SELECT d FROM k)", "SELECT a FROM w WHERE a IN (SELECT d FROM k) ORDER BY a DESC", "SELECT a FROM t WHERE c IN (SELECT i FROM k) AND b IN (SELECT d FROM k)",
		"SELECT z FROM k WHERE z IN (SELECT z FROM k) AND n IN (SELECT i FROM k)", "SELECT z FROM k WHERE z IN (SELECT d FROM k) AND n IN (SELECT n FROM k) ORDER BY z", "SELECT i FROM k WHERE n NOT IN (SELECT n FROM k)", "SELECT n IN (SELECT i FROM k), n NOT IN (SELECT i FROM k) FROM k WHERE NOT n IN (SELECT i FROM k)",
		// Copies of an IN share its index, of a view used twice not.
		"SELECT a FROM t WHERE (a = 1 OR b = 'x') AND c + 0 IN (SELECT a FROM u)", "SELECT * FROM (SELECT DISTINCT a, c FROM t) WHERE c IN (SELECT a FROM u)", "SELECT * FROM (SELECT DISTINCT a, c FROM t) WHERE c IN (SELECT ALL a FROM u)", "SELECT * FROM (SELECT DISTINCT a, c FROM t) WHERE c IN (SELECT a FROM u) AND a IN (SELECT x FROM e)",
		// The Bloom filter has the values as compared.
		"SELECT a FROM t WHERE a IN (SELECT d FROM k) OR a > c", "SELECT c FROM w WHERE CAST(c AS TEXT) COLLATE binary IN one",
		// When a correlated IN is tested among the terms.
		"SELECT b FROM u WHERE b IN (SELECT b) AND b", "SELECT b FROM u WHERE (b IN (SELECT b)) + 1 AND b", "SELECT b FROM u WHERE b IN (SELECT (SELECT u.b)) AND b", "SELECT b FROM u WHERE (SELECT b) IN (SELECT 1) AND b",
		// Columns of two queries without affinity, equal on both sides of an OR.
		"SELECT (SELECT min(n) FROM agg WHERE n = g0 AND 1 > c OR n = g0 AND c = 5) FROM (SELECT min(a) AS g0 FROM u)", "SELECT (SELECT 1 FROM (SELECT 1 AS a) WHERE (SELECT 1 FROM agg WHERE n = a AND c OR n = a AND 'B'))",
		// NULL on either side, and nothing on the right.
		"SELECT NULL IN (SELECT 1), NULL IN (SELECT 1 WHERE 0), 1 IN (SELECT NULL), 1 IN (SELECT x FROM e), NULL NOT IN one, 2 NOT IN one, 1.0 IN one, '1' IN one", "SELECT y IN (SELECT a FROM u WHERE a IS NOT NULL) FROM nested", "SELECT 1 WHERE NULL NOT IN (SELECT x FROM e)",
	})
	compareWrites(t, flattenSetup+inSetup, []string{
		"SELECT a, c IN u FROM t",
		"SELECT a FROM t WHERE c IN nosuch",
		"SELECT a FROM t WHERE c IN temp.one",
		"SELECT a FROM t WHERE c IN (SELECT 1, 2)",
		"SELECT c IN (SELECT 1, 2) FROM t",
		"SELECT (a, c) IN (SELECT 1) FROM t",
		"SELECT a FROM t WHERE c IN (SELECT zz FROM u)",
		"SELECT a FROM t WHERE yy IN (SELECT zz FROM u)",
		"SELECT a FROM t WHERE yy IN (SELECT a FROM u)",
		"SELECT a FROM t WHERE c IN INDEXED",
		"SELECT 1 IN INDEXED foo bar",
		"SELECT 1 IN +",
		"SELECT 1 IN",
		"SELECT 1 IN t.",
		"DELETE FROM t WHERE a IN (SELECT a FROM u)",
		"DELETE FROM t WHERE c IN (SELECT c FROM t WHERE a > 2)",
		"UPDATE t SET c = 5 WHERE b IN (SELECT a FROM w)",
		"UPDATE t SET c = a IN (SELECT a FROM u)",
		"UPDATE t SET a = a + 100 WHERE a IN (SELECT a FROM t)",
		"INSERT INTO e VALUES (1 IN (SELECT a FROM u), 2 IN e)",
		"INSERT INTO e SELECT a, c FROM t WHERE c IN (SELECT a FROM u)",
		"CREATE TABLE z(a CHECK (a IN (SELECT 1)))",
		"CREATE TABLE z(a CHECK (a IN t))",
		"CREATE INDEX z ON t(a IN (SELECT 1))",
		"CREATE VIEW z AS SELECT a FROM t WHERE a IN (SELECT a FROM u) AND b IN w",
		"SELECT a FROM t WHERE c IN v1",
		"SELECT 1 IN sqlite_schema",
		"SELECT count() AS g0 FROM t AS s WHERE (SELECT 1 FROM (SELECT g0) WHERE s.a IN e)",
		"SELECT zz IN nosuch", "SELECT a FROM t WHERE zz AND a IN (SELECT 1, 2)", "SELECT a FROM t WHERE a IN (SELECT 1, 2) AND b IN (SELECT 1, 2, 3)", "SELECT 1 IN main.", "SELECT 1 IN INDEXED.x", "SELECT 1 IN (SELECT 1", "SELECT sum(a IN (SELECT max(a))) FROM t",
	}, fail)
}

var (
	inFrom  = flag.Int("infrom", 0, "first seed of TestInSubqueryRandom")
	inSeeds = flag.Int("inseeds", 8, "number of seeds of TestInSubqueryRandom")
)

// TestInSubqueryRandom is TestExprSubqueryRandom with IN.
func TestInSubqueryRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *inFrom; seed < *inFrom+*inSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			compareExprSubqueries(t, flattenGen{Rand: rand.New(rand.NewSource(int64(seed))), in: true}, flattenSetup+inSetup)
		})
	}
}

// inRight makes the right side of an IN whose left side is on the columns
// cols.
func (g flattenGen) inRight(cols []string) string {
	switch g.Intn(6) {
	case 0:
		return g.pick("one", "nested", "e", "main.one") // e has two columns
	case 1, 2, 3:
		src := g.pick("a FROM t", "b FROM t", "c FROM t", "rowid FROM u", "a FROM u", "b FROM u", "a FROM w", "c FROM w", "i FROM k", "n FROM k", "d FROM k", "z FROM k", "x FROM e", "a FROM v1")
		return "(SELECT " + g.pick("", "", "", "DISTINCT ", "ALL ") + src + g.pick("", "", "", " ORDER BY 1", " LIMIT 2") + ")"
	}
	g.in = g.Intn(3) == 0
	for {
		if sub, names := g.subquery(g.Intn(2), false); len(names) == 1 {
			return "(" + g.correlate(sub, strings.Join(cols, " ")) + ")"
		}
	}
}
