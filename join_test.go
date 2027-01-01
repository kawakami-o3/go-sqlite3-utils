package sqlite3utils_test

import (
	"flag"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

const joinSetup = `CREATE TABLE a(k INTEGER PRIMARY KEY, x, y);
CREATE TABLE b(k INTEGER PRIMARY KEY, x, z);
CREATE INDEX bi ON b(z);
CREATE TABLE c(x, w);
CREATE TABLE d(p, q);
CREATE VIEW v AS SELECT x, count(*) n FROM c GROUP BY x;
CREATE VIEW j1 AS SELECT * FROM a NATURAL JOIN b;
CREATE VIEW j2 AS SELECT * FROM a, nosuch;
CREATE VIEW j3 AS SELECT x FROM a, b;
CREATE VIEW j4 AS SELECT 1 FROM a JOIN b USING (w);
CREATE VIEW j5(p) AS SELECT * FROM a, b;
CREATE VIEW j6 AS SELECT 1 FROM a LEFT JOIN b ON c.x JOIN c;
CREATE VIEW j7 AS SELECT * FROM a JOIN b USING (k) JOIN c ON a.x = c.x;`

// TestJoinNames compares the errors of statements with joins, in the order
// sqlite3 finds them. A join that has none may not be run yet.
func TestJoinNames(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	tables := func(n int) string {
		s := "SELECT zz FROM a t0"
		for i := 1; i < n; i++ {
			s += fmt.Sprintf(", a t%d", i)
		}
		return s
	}
	stmts := []string{
		tables(200), tables(201),
		"SELECT z.*, y.* FROM a", "SELECT z.*, nosuch FROM a", "SELECT *, y.*, nosuch", "SELECT * FROM a,a", `SELECT "(subquery-2)".x FROM (SELECT 1 x),(SELECT 2 x)`,
		`SELECT "(subquery-3)".x FROM (SELECT 1 x),(SELECT 2 x)`, "SELECT rowid FROM a,v", "SELECT rowid FROM v,a", "SELECT rowid FROM a,b", "SELECT rowid FROM v",
		"SELECT 1 FROM (SELECT 1 FROM a LEFT INNER JOIN )", "SELECT 1 FROM a OUTER JOIN b", "SELECT 1 FROM a LEFT foo bar JOIN b", "SELECT 1 FROM a LEFT foo JOIN b garbage garbage",
		`SELECT 1 FROM a LEFT "outer" JOIN b`, "SELECT 1 FROM a ON 1", "SELECT 1 FROM a ON 1 garbage", "SELECT 1 FROM a ON 1 WHERE WHERE", "SELECT 1 FROM a USING (k)", "SELECT 1 FROM a, b USING ()",
		"SELECT 1 FROM a, b USING (k,)", "SELECT 1 FROM a, b USING (k COLLATE nocase)", "SELECT 1 FROM a JOIN b ON nosuch1 JOIN c ON nosuch2 WHERE nosuch3", "SELECT 1 FROM a JOIN b ON a.k=c.x JOIN c",
		"SELECT 1 FROM a LEFT JOIN b ON a.k=c.x JOIN c", "SELECT 1 FROM a RIGHT JOIN b ON a.k=c.x JOIN c", "SELECT 1 FROM a JOIN b ON a.k=c.x RIGHT JOIN c", "SELECT 1 FROM (a,b)",
		"SELECT 1 FROM (a,b),c", "SELECT 1 FROM (a,b) USING(k)", "SELECT 1 FROM (a,b) q, c", "SELECT 1 FROM a RIGHT JOIN b USING(k) JOIN c USING(x)",
		"SELECT k FROM a FULL JOIN b USING(k) FULL JOIN a t USING(k)", "SELECT k FROM a FULL JOIN b USING(k) JOIN a t", "SELECT k FROM a JOIN b USING(k) JOIN a t",
		"SELECT 1 FROM a LEFT INNER JOIN nosuch", "SELECT 1 FROM a NATURAL JOIN b USING(k)", "SELECT 1 FROM a NATURAL JOIN b ON 1", "SELECT 1 FROM a JOIN c USING(w)", "SELECT x FROM a,b ORDER BY x",
		"SELECT a.x FROM a,b ORDER BY x", "SELECT a.x FROM a,b GROUP BY x", "SELECT 1 FROM a, b ON CONFLICT", "SELECT 1 FROM a, JOIN b", "SELECT 1 FROM a, b USING(k) USING(x)",
		"SELECT 1 FROM a, b ON 1 ON 2", "SELECT q.x FROM c,(a AS q)", "SELECT a.x FROM c,(a AS q)", "SELECT q.x FROM (a AS q),c", "SELECT r.x FROM (a AS q) AS r,c",
		"SELECT s.x FROM c,((SELECT 1 x) AS s)", "SELECT * FROM a NATURAL b", "SELECT * FROM a LEFT b c d JOIN e", "SELECT 1 FROM a WHERE EXISTS(SELECT z.* FROM a UNION SELECT * FROM nosuch)",
		"SELECT z.* FROM a UNION SELECT * FROM nosuch", "SELECT z.* FROM a WHERE EXISTS (SELECT 1 FROM nosuch)", "SELECT z.* FROM a WHERE EXISTS (SELECT y.* FROM a)",
		"SELECT z.* FROM a WHERE EXISTS (SELECT 1 FROM a NATURAL JOIN b ON 1)", `SELECT "*".s.x FROM (SELECT 1 x) s`, `SELECT "*".a.x FROM a`, "SELECT 1 FROM a LEFT JOIN b ON (SELECT c.x) JOIN c",
		"SELECT 1 FROM a LEFT JOIN b ON (SELECT 1 FROM d WHERE p=c.x) JOIN c", "SELECT 1 FROM a LEFT JOIN b ON 1 JOIN c ON d.p JOIN d",
		"SELECT 1 FROM a WHERE (SELECT 1 FROM b LEFT JOIN c ON a.x JOIN d)", "SELECT b.x AS q FROM a LEFT JOIN c ON q JOIN b", "SELECT b.x AS q FROM a LEFT JOIN c ON q=1 JOIN b",
		"SELECT s.* FROM (SELECT x,x FROM a) s,b", "SELECT * FROM (SELECT x,x FROM a) s,b", "SELECT 1 FROM a WHERE k IN (SELECT x FROM b,c)", "SELECT 1 FROM a WHERE k IN (SELECT w FROM b,c WHERE a.y=z)",
		"INSERT INTO a(x) SELECT x FROM a,b", "INSERT INTO a(x) SELECT z FROM a,b", "UPDATE a SET x=(SELECT x FROM b,c)", "DELETE FROM a WHERE EXISTS(SELECT * FROM b,b)",
		"CREATE VIEW x75 AS SELECT * FROM a,b", "CREATE VIEW x76 AS SELECT * FROM a,b USING(nosuch)", "CREATE VIEW x77 AS SELECT * FROM a LEFT INNER JOIN b", "CREATE VIEW x78 AS SELECT * FROM a, temp.b",
		"CREATE VIEW x79 AS SELECT 1 FROM a JOIN b ON (SELECT 1 FROM temp.b)", "SELECT zz.* FROM a t1, a t2 NATURAL FULL JOIN c t3 NATURAL JOIN d",
		"SELECT zz.*, yy.* FROM a t1, a t2 NATURAL FULL JOIN a t3", "SELECT zz.* FROM a t1, a t2 FULL JOIN a t3 USING (x) JOIN c USING (x)", "SELECT 1 FROM a t1, a t2 FULL JOIN a t3 USING (x, zz)",
		"SELECT 1 FROM a t1, a t2 JOIN a t3 USING (x) WHERE zz", "SELECT 1 FROM a t1, a t2 JOIN a t3 USING (x) RIGHT JOIN d WHERE zz", "SELECT main.a.k, zz FROM a, b",
		"SELECT main.b.z, temp.a.x FROM a, b", "SELECT * FROM (SELECT x FROM a), (SELECT x FROM b) WHERE zz", "SELECT s.* FROM (SELECT x FROM a) s, (SELECT x FROM b) s",
		"SELECT * FROM (SELECT x FROM a) s, (SELECT x FROM b) s", "SELECT x FROM a, b, c", "SELECT x FROM a JOIN b USING (x), c", "SELECT x, zz FROM a JOIN b USING (x) JOIN c USING (x)",
		"SELECT x, zz FROM a RIGHT JOIN b USING (x)", "SELECT x, zz FROM a FULL JOIN b USING (x) FULL JOIN c USING (x)", "SELECT x FROM a FULL JOIN b USING (x), c",
		"SELECT x AS y FROM a JOIN b USING (x) ORDER BY zz", "SELECT 1 AS x FROM a, b WHERE x", "SELECT (SELECT x) FROM a, b", "SELECT (SELECT x FROM d) FROM a, b",
		"SELECT (SELECT y FROM d, c WHERE zz) FROM a, b", "SELECT (SELECT rowid FROM v) FROM a, b", "SELECT rowid FROM a JOIN b USING (k)", "SELECT a.rowid, zz FROM a, b",
		"SELECT * FROM a NATURAL JOIN b WHERE zz", "SELECT * FROM a NATURAL RIGHT JOIN b NATURAL JOIN c WHERE zz", "SELECT a.* FROM a JOIN b USING (k) WHERE zz",
		"SELECT b.* FROM a RIGHT JOIN b USING (k) JOIN a t WHERE zz", "SELECT * FROM a RIGHT JOIN b USING (k) JOIN a WHERE zz", "SELECT * FROM a RIGHT JOIN b USING (k) JOIN a t WHERE zz",
		"SELECT * FROM a RIGHT JOIN b ON 1 JOIN a t USING (k)", "SELECT a.* FROM a RIGHT JOIN b USING (k) JOIN a t USING (k) WHERE zz", "SELECT 1 FROM a INNER CROSS JOIN b WHERE zz",
		"SELECT 1 FROM a NATURAL LEFT OUTER JOIN b WHERE zz", "SELECT 1 FROM a LEFT RIGHT JOIN b WHERE zz", "SELECT 1 FROM a CROSS LEFT JOIN b", "SELECT 1 FROM a NATURAL OUTER JOIN b",
		"SELECT 1 FROM a NATURAL LEFT OUTER FULL JOIN b", "SELECT 1 FROM a 'LEFT' JOIN b", "SELECT 1 FROM a LEFT 'outer' JOIN b", "SELECT 1 FROM a LEFT /* c */ zz JOIN b",
		"SELECT 1 FROM a t LEFT JOIN b", "SELECT 1 FROM a left JOIN zz", "SELECT 1 FROM a LEFT", "SELECT 1 FROM a LEFT b", "SELECT 1 FROM a,", "SELECT 1 FROM a JOIN", "SELECT 1 FROM a JOIN b ON",
		"SELECT 1 FROM a JOIN b USING", "SELECT 1 FROM a JOIN b USING k", "SELECT 1 FROM a JOIN b USING (k", "SELECT 1 FROM a JOIN b USING (1)", "SELECT 1 FROM a JOIN b USING (k x)",
		"SELECT 1 FROM a JOIN (b", "SELECT 1 FROM (a JOIN b", "SELECT 1 FROM (a, b) ON 1", "SELECT 1 FROM ((a, b), c) WHERE zz", "SELECT 1 FROM a ON zz, b ON 2", "SELECT 1 FROM (a ON 1), b",
		"SELECT 1 FROM a, (b) USING (zz)", "SELECT 1 FROM a LEFT JOIN b ON x", "SELECT 1 FROM a LEFT JOIN b ON 1 JOIN c ON d.p JOIN d ON zz", "SELECT 1 FROM a LEFT JOIN b ON (c.x, 1) = (1, 1) JOIN c",
		"SELECT 1 FROM a LEFT JOIN b ON 1 IN (1, c.x) JOIN c", "SELECT 1 FROM a LEFT JOIN b ON c.rowid JOIN c", "SELECT 1 FROM a LEFT JOIN b ON (SELECT 1 FROM (SELECT c.x)) JOIN c",
		"SELECT 1 FROM a LEFT JOIN b ON EXISTS (SELECT 1 FROM d LEFT JOIN v ON a.x) JOIN c WHERE zz", "SELECT (SELECT 1 FROM b LEFT JOIN c ON q JOIN d) FROM a",
		"SELECT 1 FROM a LEFT JOIN b ON 1 JOIN c ON (SELECT 1 FROM d LEFT JOIN v ON t.x) JOIN a t", "SELECT 1 FROM a LEFT JOIN b ON 1 JOIN c ON (SELECT 1 FROM d JOIN v ON t.x RIGHT JOIN d e) JOIN a t",
		"SELECT 1 FROM a LEFT JOIN b ON c.x JOIN c UNION SELECT 2", "SELECT 1 UNION SELECT 1 FROM a LEFT JOIN b ON c.x JOIN c", "SELECT zz FROM a LEFT JOIN b ON c.x JOIN c",
		"SELECT 1 FROM a LEFT JOIN b ON c.x JOIN c ORDER BY zz", "SELECT 1 FROM a LEFT JOIN b ON c.x JOIN c GROUP BY zz", "CREATE VIEW w1 AS SELECT * FROM a NATURAL JOIN b, c LEFT JOIN d ON p = c.x",
		"CREATE VIEW w2(p) AS SELECT * FROM (a, b) x JOIN (c, d) USING (zz)", "CREATE VIEW w3 AS SELECT * FROM main.a, v ON zz", "CREATE VIEW w4 AS SELECT ? FROM a JOIN b ON ?",
		"CREATE VIEW w5 AS SELECT 1 FROM a NATURAL JOIN b USING (k)", "INSERT INTO j1 VALUES(1)", "DELETE FROM j1", "UPDATE j1 SET zz = 1", "UPDATE j1 SET z = 1", "INSERT INTO j2 VALUES(1)",
		"DELETE FROM j3", "DELETE FROM j4", "INSERT INTO j5 VALUES(1)", "DELETE FROM j6", "SELECT * FROM j2", "SELECT zz FROM j1", "SELECT x FROM j1, a", "SELECT 1 FROM j5", "SELECT zz FROM j7",
		"SELECT 1 FROM a JOIN b USING (y)", "SELECT 1 FROM a t1, a t2 FULL JOIN a t3 USING (x, k)", "SELECT b.x AS q FROM a LEFT JOIN c ON a.x = q JOIN b", "SELECT 1 FROM a LEFT JOIN b ON a.x = b.x",
		"SELECT * FROM a, b ORDER BY 99", "SELECT * FROM a JOIN b USING (k) ORDER BY 99", "SELECT * FROM a NATURAL JOIN b NATURAL JOIN c ORDER BY 99", "SELECT b.* FROM a JOIN b USING (k) ORDER BY 99",
		"SELECT *, a.* FROM a RIGHT JOIN b USING (k) ORDER BY 99", "SELECT b.*, a.* FROM a NATURAL FULL JOIN b ORDER BY 99", "SELECT * FROM v, (SELECT 1, 2) ORDER BY 99",
		"SELECT * FROM a JOIN c USING (x), b", "SELECT a.* FROM a RIGHT JOIN c USING (x), b", "SELECT * FROM a RIGHT JOIN c USING (x), b", "SELECT * FROM c RIGHT JOIN c USING (x, w)",
		"SELECT * FROM c LEFT JOIN c USING (x, w)", "SELECT * FROM c JOIN c USING (x)", "SELECT k FROM a FULL JOIN b USING (k) RIGHT JOIN a t USING (k) FULL JOIN b s USING (k)",
		"SELECT x, zz FROM a RIGHT JOIN b USING (x) FULL JOIN c USING (x)", "INSERT INTO c VALUES ((SELECT z.* FROM a), zz)", "UPDATE c SET x = (SELECT z.* FROM a), w = zz",
		"SELECT zz FROM a JOIN b ON (SELECT 1 FROM nosuch)", "SELECT zz FROM a JOIN b ON (SELECT z.* FROM a)", `SELECT "0-ROW VALUES CLAUSE".column1, zz FROM (VALUES (1), ((SELECT 2)))`,
		`SELECT "(subquery-2)".column1, zz FROM (VALUES (1), ((SELECT 2)))`, `SELECT "(subquery-2)".column1, zz FROM (VALUES (1), (2))`, `SELECT "(subquery-3)".column1, zz FROM (VALUES (1), (2))`,
		"SELECT * FROM (SELECT y FROM a, b)", "SELECT zz FROM (SELECT y FROM a, b)", "SELECT y FROM (SELECT y FROM a UNION ALL SELECT z FROM a, b)",
	}
	refused := map[string]bool{}
	compareWrites(t, joinSetup, stmts, func(s, err, want string) {
		if want != "" || !strings.HasPrefix(err, "unsupported: joins") && !strings.Contains(err, "reading the table it inserts into") {
			t.Errorf("%.300s: %s, want %s", s, err, want)
		}
		refused[strings.TrimSuffix(s, ";")] = true
	})
	// The rest have an error, read no join, or only an inner or left one of tables.
	for _, s := range []string{
		"SELECT a.* FROM a RIGHT JOIN c USING (x), b", "SELECT k FROM a FULL JOIN b USING (k) RIGHT JOIN a t USING (k) FULL JOIN b s USING (k)",
		"SELECT y FROM (SELECT y FROM a UNION ALL SELECT z FROM a, b)", "SELECT * FROM c RIGHT JOIN c USING (x, w)",
		"SELECT * FROM (SELECT y FROM a, b)", "SELECT rowid FROM v,a", "SELECT s.* FROM (SELECT x,x FROM a) s,b",
		"SELECT 1 FROM (a,b) q, c", "SELECT k FROM a FULL JOIN b USING(k) FULL JOIN a t USING(k)",
		"INSERT INTO a(x) SELECT z FROM a,b", "SELECT 1 FROM a LEFT JOIN b ON 1 JOIN c ON (SELECT 1 FROM d LEFT JOIN v ON t.x) JOIN a t",
		"CREATE VIEW w2(p) AS SELECT * FROM (a, b) x JOIN (c, d) USING (zz)", "SELECT rowid FROM a,v",
		"SELECT * FROM (SELECT x,x FROM a) s,b",
		"SELECT 1 FROM a LEFT JOIN b ON 1 JOIN c ON (SELECT 1 FROM d JOIN v ON t.x RIGHT JOIN d e) JOIN a t",
		`SELECT "(subquery-2)".x FROM (SELECT 1 x),(SELECT 2 x)`,
	} {
		if !refused[s] {
			t.Errorf("%s: not refused", s)
		}
		delete(refused, s)
	}
	for s := range refused {
		t.Errorf("%s: refused", s)
	}

	// As deep as the parser's stack goes, and more.
	db := sqlitecli.NewDB(t, joinSetup)
	rep := strings.Repeat
	for _, f := range []func(n int) string{
		func(n int) string { return "SELECT zz FROM a JOIN b ON " + rep("(", n) + "1" + rep(")", n) },
		func(n int) string { return "SELECT zz FROM a, (b) x ON " + rep("(", n) + "1" + rep(")", n) },
		func(n int) string { return "SELECT zz FROM a, " + rep("(", n) + "b" + rep(")", n) },
		func(n int) string { return "SELECT zz FROM " + rep("(", n) + "a, b USING (k, x)" + rep(")", n) },
		func(n int) string { return "SELECT zz FROM " + rep("(", n) + "a, b USING (k)" + rep(")", n) },
		func(n int) string { return "EXPLAIN SELECT zz FROM " + rep("(", n) + "a, b USING (k, x)" + rep(")", n) },
	} {
		for _, near := range []int{1246, 2492} {
			for n := near - 10; n < near+10; n++ {
				s := f(n)
				_, want := sqlitecli.RunErr(t, db, s+";")
				if _, _, err := query(t, db, s); errString(err) != want {
					t.Errorf("%.40s... with %d parentheses: err = %v, want %q", s, n, err, want)
				}
			}
		}
	}
}

// starSetup has tables of a few rows with equal values of several types, so that
// the order of the loops shows in that of the rows.
func starSetup() string {
	s := `CREATE TABLE t1(a, b, c);
CREATE TABLE t2(a, b, c);
CREATE INDEX t2b ON t2(b);
CREATE TABLE t3(k INTEGER PRIMARY KEY, a INT, b, c);
CREATE INDEX t3ab ON t3(a, b);
CREATE TABLE t4(k INTEGER PRIMARY KEY, a INT UNIQUE, b, c TEXT);
CREATE TABLE t5(a INT, b TEXT, c TEXT COLLATE NOCASE);
CREATE INDEX t5c ON t5(c);
CREATE INDEX t5abc ON t5(a, b, c);
CREATE TABLE t6(k INTEGER PRIMARY KEY, a, b TEXT, c);
CREATE TABLE t7(a, b, c);
CREATE TABLE e(a, b);
`
	r := rand.New(rand.NewSource(3))
	vals := []string{"1", "2", "3", "1", "2", "4", "'a'", "'B'", "'1'", "NULL", "2.0", "'b'"}
	v := func() string { return vals[r.Intn(len(vals))] }
	for i := range 7 {
		for _, t := range []string{"t1", "t2", "t5", "t7"} {
			s += fmt.Sprintf("INSERT INTO %s VALUES(%s, %s, %s);\n", t, v(), v(), v())
		}
		for _, t := range []string{"t3", "t4", "t6"} {
			s += fmt.Sprintf("INSERT OR IGNORE INTO %s VALUES(%d, %s, %s, %s);\n", t, i+1, v(), v(), v())
		}
	}
	return s
}

// TestInnerJoins compares the plans and rows of inner joins of tables.
func TestInnerJoins(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	many := func(n int) string {
		s := "SELECT 1 FROM e x0"
		for i := 1; i < n; i++ {
			s += fmt.Sprintf(", e x%d", i)
		}
		return s
	}
	comparePlans(t, starSetup(), []string{
		"SELECT * FROM t1, t2", "SELECT * FROM t1, e", "SELECT * FROM t1, t2, e", "SELECT * FROM t1, t2, t3, t6", many(64),
		"SELECT * FROM t1 JOIN t2 ON t1.a = t2.b", "SELECT * FROM t2 JOIN t1 ON t1.a = t2.b", "SELECT * FROM t1 CROSS JOIN t2 WHERE t2.a = t1.b", "SELECT * FROM t2 CROSS JOIN t1 WHERE t1.a = t2.b",
		"SELECT * FROM t1 CROSS JOIN t3 JOIN t4 WHERE t3.k = t4.a AND t1.a = t4.k", "SELECT * FROM t1, t3 CROSS JOIN t4, t6 WHERE t6.k = t3.a AND t1.b = t6.a AND t4.k = t1.a",
		"SELECT * FROM t1 JOIN t3 USING (a, b)", "SELECT * FROM t1 NATURAL JOIN t5", "SELECT b, t1.a, t3.a FROM t3 JOIN t1 USING (b) JOIN t2 USING (b)",
		// The index, or the one made for the query.
		"SELECT * FROM t1 JOIN t7 ON t1.a = t7.b", "SELECT t1.a FROM t1 JOIN t7 ON t1.a = t7.b AND t7.a = 1", "SELECT * FROM t1 JOIN t7 ON t1.a = t7.b COLLATE nocase", "SELECT * FROM t1 JOIN t5 ON t1.a = t5.c", "SELECT t5.a, t1.c FROM t1, t5 WHERE t5.a = t1.a AND t5.b > t1.b",
		"SELECT * FROM t1, t3 WHERE t3.k > t1.a", "SELECT * FROM t1, t3 WHERE t3.k BETWEEN t1.a AND t1.b", "SELECT * FROM t1, t3 WHERE t3.k IN (t1.a, t1.b, 3)", "SELECT * FROM t1, t2 WHERE t2.b > t1.a AND t2.b < 'b'", "SELECT * FROM t1, t2 WHERE t2.b LIKE 'b%' AND t1.a = t2.a",
		"SELECT * FROM t1, t3 WHERE (t3.a, t3.b) = (t1.a, t1.b)", "SELECT * FROM t1, t3 WHERE (t3.a, t3.b) > (t1.a, t1.b)", "SELECT * FROM t1, t2, t6 WHERE (t1.a, t1.b) = (t6.k, 1) AND t2.a = t1.a",
		// What follows from several equalities.
		"SELECT * FROM t3, t4 WHERE t3.a = t4.a AND t4.a = 1", "SELECT * FROM t1, t7, t2 WHERE t1.a = t7.a AND t7.a = t2.a AND t2.a = 1", "SELECT * FROM t1 x CROSS JOIN t1 y CROSS JOIN t1 z WHERE x.a = y.a AND y.a = z.a AND z.a IN (1, 2)",
		"SELECT * FROM t3 CROSS JOIN t4 WHERE t3.a = t4.a AND t4.a IN (SELECT a FROM t2)", "SELECT * FROM t3 CROSS JOIN t4 WHERE t3.a IS t4.a AND t4.a IS 2", "SELECT * FROM t3 x CROSS JOIN t3 y WHERE x.a = y.a AND y.a = 2 AND y.b = x.b",
		"SELECT * FROM t1, t2 WHERE t1.a = t2.c OR t2.c = t1.a", "SELECT * FROM t1, t2 WHERE t1.a = t2.c OR t1.b = t2.c", "SELECT * FROM t1, t2 WHERE t1.a = t2.c OR t1.a = t2.a", "SELECT * FROM t1, t2 WHERE t1.a = 1 OR t1.a = 2",
		"SELECT * FROM t1 CROSS JOIN t7 WHERE (t7.b, t7.b) IN (SELECT a, b FROM t2) AND t1.a = t7.b",
		"SELECT * FROM t1, t2 WHERE 0", "SELECT * FROM t1, t2 WHERE (1, 1) = (1, 1) AND t1.a = 1", "SELECT * FROM t1, t2 WHERE t1.a = 1 AND t2.b = 2 LIMIT 3 OFFSET 1",
		// A table that others are joined to.
		"SELECT * FROM t1, t6, t3, t4, t2 WHERE t1.a = t6.k AND t1.b = t3.k AND t1.c = t4.k AND t2.b = t1.a", "SELECT * FROM t3, t4, t6, t1 WHERE t1.a = t3.k AND t1.b = t4.k AND t1.c = t6.k",
		"SELECT * FROM t7, t2, t5, t6 CROSS JOIN t1, t3 WHERE t7.a = t2.a AND t7.b = t5.a AND t7.c = t6.a AND t3.b = t7.a AND t1.a = t7.a", "SELECT * FROM t1, t1 x, t1 y, t1 z, t7 WHERE t1.a = x.a AND t1.b = y.a AND t1.c = z.a AND t7.a = t1.a",
		// Elsewhere than at the top.
		"SELECT (SELECT t1.b FROM t1, t2 WHERE t1.a = t2.b AND t2.a = t6.a) FROM t6", "SELECT * FROM t6 WHERE a IN (SELECT t1.a FROM t1, t2 WHERE t1.b = t2.b)", "SELECT * FROM t6 WHERE EXISTS (SELECT 1 FROM t1, t2 WHERE t1.a = t6.k AND t2.b = t6.a)",
		"SELECT t1.a FROM t1, t2 UNION ALL SELECT t3.k FROM t3, t4 WHERE t3.k = t4.a", "INSERT INTO e SELECT t1.a, t3.b FROM t1, t3 WHERE t1.a = t3.k", "UPDATE t7 SET c = (SELECT t1.a FROM t1, t3 WHERE t3.k = t7.a AND t1.a = t3.b)", "DELETE FROM t7 WHERE a IN (SELECT t1.a FROM t1, t2 WHERE t1.a = t2.b)",
	})
	compareWrites(t, starSetup(), []string{
		many(65), many(65) + " ORDER BY 1", many(65) + " WHERE (SELECT zz)", "SELECT count(*)" + many(65)[8:], "SELECT 1 FROM t1 WHERE a IN (" + many(65) + ")",
		"SELECT 1 FROM t1, t2 WHERE t1.a = t2.b COLLATE zz AND t1.b = 1 COLLATE yy", "SELECT 1 FROM t1, t2 WHERE (t1.a, 1) = t2.b", "SELECT 1 FROM t1, t2 LIMIT 1.5",
		// Which query an aggregate belongs to.
		"SELECT 1 FROM t1, t2 WHERE (SELECT sum(t2.b) FROM t3)", "SELECT 1 FROM t1, t2 WHERE (SELECT (SELECT sum(t2.b) FROM t6) FROM t3)", "SELECT 1 FROM t1, t2 WHERE (SELECT sum(t2.b + t3.b) FROM t3 ORDER BY zz)",
		"SELECT t1.a COLLATE zz FROM t1, t2 WHERE t1.a = t2.a COLLATE yy",
	}, func(s, err, want string) { t.Errorf("%.100s: %s, want %s", s, err, want) })
	db := sqlitecli.NewDB(t, starSetup())
	for _, s := range []string{
		"SELECT * FROM t1 RIGHT JOIN t2 ON t1.a = t2.a", "SELECT * FROM t1 FULL JOIN t2 ON t1.a = t2.a", "SELECT * FROM t1, (SELECT a FROM t2) x ORDER BY x.a", "SELECT * FROM (SELECT t1.a FROM t1, t2 ORDER BY t1.a)",
	} {
		expectRefused(t, db, s, "joins")
	}
}

// TestJoinOrder compares inner joins with an ORDER BY, GROUP BY, DISTINCT or
// aggregates, and those with an OR that indexes find.
func TestJoinOrder(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	comparePlans(t, starSetup(), []string{
		// In the order of the loops: all of it, a part, or none.
		"SELECT * FROM t3, t4 ORDER BY t3.k, t4.k", "SELECT * FROM t3, t4 ORDER BY t4.k DESC, t3.k", "SELECT * FROM t3, t4 ORDER BY t3.k DESC, t4.k DESC", "SELECT * FROM t3, t4 ORDER BY t3.k, t4.b", "SELECT * FROM t3, t4 ORDER BY t3.b, t4.k",
		"SELECT * FROM t1, t3 ORDER BY t1.a, t3.k", "SELECT * FROM t1, t3 ORDER BY t1.a, t3.k LIMIT 3", "SELECT * FROM t1, t3 ORDER BY t3.k LIMIT 3", "SELECT * FROM t1 CROSS JOIN t3 ORDER BY t3.k LIMIT 3", "SELECT * FROM t1 CROSS JOIN t3 ORDER BY t3.k DESC LIMIT 3 OFFSET 2",
		"SELECT * FROM t1 CROSS JOIN t2 ORDER BY t2.b LIMIT 2", "SELECT * FROM t1 CROSS JOIN t2 ORDER BY t2.b NULLS LAST LIMIT 2", "SELECT * FROM t1 CROSS JOIN t2 WHERE t2.b IN (1, 2) ORDER BY t2.b, t2.rowid LIMIT 2",
		"SELECT * FROM t3 JOIN t4 ON t4.k = t3.k ORDER BY t3.k, t4.b", "SELECT * FROM t3 JOIN t4 ON t4.k = t3.k ORDER BY t4.k, t3.b", "SELECT * FROM t3 JOIN t4 ON t4.k = t3.a ORDER BY t3.a, t3.b, t3.k, t4.c", "SELECT * FROM t3, t4 WHERE t4.a = t3.a ORDER BY t3.a, t3.b, t4.a, t4.b",
		"SELECT * FROM t2, t3 WHERE t3.a = t2.b ORDER BY t2.b, t3.a, t3.b", "SELECT * FROM t2, t3 WHERE t3.a = t2.b AND t2.b = 1 ORDER BY t3.a, t3.b", "SELECT * FROM t2, t3 WHERE t3.a = t2.b ORDER BY t3.a COLLATE nocase, t2.b", "SELECT * FROM t3, t4 ORDER BY t3.k, t3.k + t4.k", "SELECT * FROM t3 JOIN t4 USING (k) ORDER BY k, t3.a + t4.a",
		"SELECT t1.a FROM t1, t3 ORDER BY 'x', t3.k", "SELECT t2.b FROM t2, t2 x WHERE x.b = t2.b ORDER BY t2.b, x.rowid", "SELECT * FROM t3, t4, t6 WHERE t3.k = t4.k AND t4.a = t6.k ORDER BY t3.k DESC, t6.k DESC, t4.b",
		"SELECT * FROM t1 CROSS JOIN t3 ON t3.k = t1.a ORDER BY t3.b LIMIT 2", "SELECT * FROM t1 CROSS JOIN t3 WHERE t3.k IN (1, 2, 3) ORDER BY t3.k DESC LIMIT 2", "SELECT * FROM t1 CROSS JOIN t3 WHERE t3.a IN (1, 2) ORDER BY t3.a, t3.b LIMIT 2", "SELECT t2.b FROM t1 CROSS JOIN t2 WHERE t2.b > 1 ORDER BY t2.b NULLS LAST, t1.a",
		"SELECT t3.k, count(*) FROM t3 CROSS JOIN t4 WHERE t4.k = 1 OR t4.a = 2 GROUP BY t3.k ORDER BY t3.k DESC", "SELECT t3.k, count(*) FROM t3 CROSS JOIN t1 WHERE t1.a = t3.a GROUP BY t3.k ORDER BY t3.k DESC",
		// An automatic index is made for a table after one with an index in the order asked for.
		"SELECT t1.c FROM t2, t2 x ON x.b = t2.b NATURAL JOIN t2 y, t1 WHERE t1.rowid = t1.c AND (y.b < 2 OR y.b = 1 + 1) AND y.b = t2.b ORDER BY x.b", "SELECT x.c FROM t2, t2 x ON x.b = t2.b NATURAL JOIN t2 y ORDER BY x.b",
		"SELECT DISTINCT t1.a FROM t1, t2", "SELECT DISTINCT t3.k, t4.k FROM t3, t4", "SELECT DISTINCT t3.a FROM t3, t4 WHERE t4.k = t3.a", "SELECT DISTINCT t4.k, t3.a FROM t3, t4 WHERE t4.k = t3.a", "SELECT DISTINCT t2.b FROM t2, t3 ORDER BY t2.b", "SELECT DISTINCT t3.k FROM t3, t1 ORDER BY t1.a LIMIT 2", "SELECT DISTINCT t2.b, t3.k FROM t2, t3 ORDER BY t3.k",
		"SELECT t3.k, count(*) FROM t3, t1 GROUP BY t3.k", "SELECT t1.a, t3.a, sum(t3.k), count(t1.c) FROM t1, t3 WHERE t1.b = t3.b GROUP BY t1.a, t3.a", "SELECT t3.a, t3.b, max(t1.a) FROM t3, t1 GROUP BY t3.b, t3.a ORDER BY t3.b, t3.a", "SELECT t3.a, t3.b FROM t3, t1 GROUP BY t3.a, t3.b ORDER BY t3.a DESC, t3.b DESC",
		"SELECT t3.k, t4.k, count(*) FROM t3, t4 GROUP BY 2, 1 HAVING t3.k > 2 AND count(*) < 9 ORDER BY 1, 2", "SELECT t4.a, count(DISTINCT t3.a) FROM t3, t4 GROUP BY t4.a", "SELECT t1.a, t1.a + t2.a FROM t1, t2 GROUP BY t1.a + t2.a", "SELECT t2.a, t3.a, t4.a FROM t2, t3, t4 WHERE t2.b = t3.k AND t3.k = t4.k GROUP BY t3.k",
		"SELECT count(*) FROM t1, t2", "SELECT sum(t1.a), sum(t2.a), t1.a, t2.a FROM t1, t2", "SELECT min(t2.b) FROM t1, t2", "SELECT max(t2.b), t1.a FROM t1, t2 WHERE t1.a = t2.a", "SELECT min(t3.k) FROM t3, t4 WHERE t3.a = t4.k", "SELECT max(t3.k), t4.b FROM t3, t4 WHERE t3.a = t4.a", "SELECT max(t3.a) FROM t3, t1 WHERE t3.a IN (1, 2)",
		"SELECT max(t2.b) FROM t1 CROSS JOIN t2 WHERE t2.b IN (1, 2)", "SELECT count(DISTINCT t3.k) FROM t3, t1", "SELECT count(DISTINCT t2.b) FROM t2, t1", "SELECT max(t1.a + t2.a) FROM t1, t2", "SELECT (SELECT sum(t2.b) FROM t1, t2) FROM t6", "SELECT 1 FROM t6 WHERE (SELECT sum(t2.b + t6.b) FROM t1, t2)",
		// The branches of the OR search with the tables read before. What they cannot test is tested later.
		"SELECT * FROM t1 JOIN t3 ON t1.a = t3.k OR t1.b = t3.k", "SELECT * FROM t1, t3 WHERE t3.k = t1.a OR t3.a = t1.b", "SELECT * FROM t1, t3 WHERE t3.k = 1 OR t3.a = t1.b", "SELECT * FROM t1, t2 WHERE (t2.b = 1 OR t2.rowid = 2) AND t2.a = t1.a", "SELECT t2.b FROM t1, t2 WHERE t2.b = t1.a OR t2.b = t1.b OR t2.b IS NULL",
		"SELECT * FROM t3 CROSS JOIN t1 WHERE (t3.k = 1 AND t1.a = 2) OR (t3.a = 1 AND t1.a = 1)", "SELECT * FROM t3 CROSS JOIN t1 WHERE (t3.k = 1 OR t3.a = 1) AND t3.b = t1.b", "SELECT * FROM t3 CROSS JOIN t4 WHERE (t3.k = 1 OR t3.a = 2) AND (t4.k = t3.a OR t4.a = t3.k)",
		"SELECT * FROM t1 CROSS JOIN t3 CROSS JOIN t4 WHERE (t3.k = t1.a OR t3.a = t1.b AND (t3.b = 1 OR t3.k = t4.k)) AND t4.a = t3.a", "SELECT * FROM t3 CROSS JOIN t4 WHERE (t3.k = 1 OR (t3.k = 2 OR t3.a = 1) AND t4.b = 1)", "SELECT * FROM t1, t3, t4 WHERE (t4.k = t1.a OR t4.a = t3.a) AND t3.k = t1.b",
		"SELECT * FROM t1, t3 WHERE t3.k = t1.a OR t3.a = t1.b ORDER BY t1.a LIMIT 4", "SELECT count(*), max(t3.k) FROM t1, t3 WHERE t3.k = t1.a OR t3.a = t1.b", "SELECT t3.k FROM t3, t2 WHERE t3.k = 1 OR t3.a = t2.b GROUP BY t3.k",
		// Elsewhere than at the top.
		"SELECT t6.k, (SELECT t1.a FROM t1, t2 WHERE t2.b = t6.a ORDER BY t2.b, t1.a LIMIT 1) FROM t6", "SELECT * FROM t6 WHERE a IN (SELECT max(t1.a) FROM t1, t2 GROUP BY t2.b)", "SELECT t1.a FROM t1, t2 UNION SELECT t3.k FROM t3, t4 ORDER BY 1", "INSERT INTO e SELECT DISTINCT t1.a, t3.b FROM t1, t3 ORDER BY t3.k",
		"SELECT * FROM (SELECT t1.a x, count(*) FROM t1, t2 GROUP BY t1.a) WHERE x > 1",
	})
	var cols, y strings.Builder
	for i := range 1001 {
		fmt.Fprintf(&cols, ", c%d", i)
		if i < 999 {
			fmt.Fprintf(&y, ", y.c%d", i)
		}
	}
	wide := "SELECT x.*" + y.String() + " FROM w x, w y GROUP BY 1 ORDER BY y.c999"
	compareWrites(t, "CREATE TABLE w("+cols.String()[2:]+");", []string{wide, wide + ", y.c1000"},
		func(s, err, want string) { t.Errorf("%.100s: %s, want %s", s, err, want) })
}

// TestLeftJoins compares the plans and rows of LEFT JOINs of tables.
func TestLeftJoins(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := starSetup() + `CREATE TABLE n(a NOT NULL, b INT NOT NULL, c);
CREATE INDEX nab ON n(a, b);
INSERT INTO n VALUES(1, 2, 3), ('a', 1, 2), (2, 2, NULL);
`
	comparePlans(t, setup, []string{
		"SELECT * FROM t1 LEFT JOIN t2 ON t1.a = t2.a", "SELECT * FROM t1 LEFT JOIN t2 ON t1.a = t2.b", "SELECT * FROM t1 LEFT JOIN t3 ON t3.k = t1.a", "SELECT * FROM t1 LEFT JOIN e", "SELECT * FROM e LEFT JOIN t1", "SELECT * FROM t1 LEFT JOIN t3 USING (a, b)",
		"SELECT * FROM t1 NATURAL LEFT JOIN t5", "SELECT b, t1.a FROM t3 LEFT JOIN t1 USING (b) LEFT JOIN t2 USING (b)", "SELECT t2.b FROM t1 LEFT JOIN t2 ON t2.b = t1.a", "SELECT * FROM t1 LEFT JOIN t7 ON t7.a = t1.a AND t7.b = 1", "SELECT * FROM t1 LEFT JOIN e ON e.a = t1.a",
		// The ON clause chooses rows of the right table only.
		"SELECT * FROM t3 LEFT JOIN t2 ON t3.k = 1", "SELECT * FROM t3 LEFT JOIN t2 ON t3.k = 1 AND t2.b = t3.a", "SELECT * FROM t3 LEFT JOIN t2 ON t3.k = t2.b", "SELECT * FROM t3 LEFT JOIN t2 ON t2.b = t3.a AND t3.b BETWEEN 1 AND 2", "SELECT * FROM t3 LEFT JOIN t2 ON 0", "SELECT * FROM t3 LEFT JOIN t2 ON NULL",
		"SELECT * FROM t3 LEFT JOIN t2 ON 1 WHERE t3.k = 2", "SELECT * FROM t3 LEFT JOIN t2 ON t2.b = t3.a WHERE 0", "SELECT * FROM t3 LEFT JOIN t2 ON (t2.b, t2.a) = (t3.a, 1)", "SELECT * FROM t3 LEFT JOIN t2 ON t2.b LIKE 'b%'", "SELECT * FROM t3 LEFT JOIN t2 ON t2.b > t3.a AND t2.b < 3",
		"SELECT * FROM t3 LEFT JOIN t2 ON t2.b = t3.a AND (t2.a = 1 OR t3.b = 2)", "SELECT * FROM t3 LEFT JOIN t2 ON (SELECT 1)", "SELECT * FROM t3 LEFT JOIN t2 ON EXISTS (SELECT 1 FROM e)", "SELECT * FROM t3 JOIN t2 ON EXISTS (SELECT 1 FROM t1 WHERE a = t2.b)",
		// The WHERE clause is for the row of NULLs too, or makes the join inner.
		"SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE t2.b IS NULL", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE t2.b IS NOT NULL", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE t2.a = 1", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE t2.a IS 1",
		"SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE t2.a = 1 OR t1.b = 1", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE t2.a = 1 OR t2.c > 1", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE t2.a IN (1, 2)", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE t2.a IN (SELECT 1)",
		"SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE t2.a BETWEEN 1 AND 3", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE 2 BETWEEN t2.a AND t2.c", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE NOT t2.a", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE (t2.a = 1) IS NOT NULL", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE CASE WHEN t2.a THEN 0 ELSE 1 END",
		"SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE t1.b = 1 AND t2.a + t1.a = 2", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a LEFT JOIN t3 ON t3.k = t2.a WHERE t3.a = 1", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a LEFT JOIN t3 ON t3.k = t2.a WHERE t2.a = 1",
		"SELECT * FROM t1 LEFT JOIN n ON n.a = t1.a WHERE n.b IS NULL", "SELECT *, n.b IS NULL FROM t1 LEFT JOIN n ON n.a = t1.a", "SELECT * FROM t1 LEFT JOIN n ON n.a = t1.a WHERE n.b IS NULL AND n.a = 1", "SELECT * FROM t1 LEFT JOIN n ON n.a = t1.a AND n.b IS NULL", "SELECT * FROM t1 LEFT JOIN n ON n.a = t1.a JOIN t3 ON t3.k = n.b", "SELECT * FROM t1 LEFT JOIN n USING (a) WHERE a IS NULL",
		// Equalities, and what does not follow from an ON clause.
		"SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE t1.a = 1", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a AND t1.a = 1 WHERE t1.b = t1.a", "SELECT * FROM t3 CROSS JOIN t7 LEFT JOIN t4 ON t4.k = t3.a AND t4.k = t7.a", "SELECT * FROM t3 LEFT JOIN t4 ON t4.a = t3.a CROSS JOIN t2 WHERE t2.b = t4.a",
		// What only a term of an ON clause, or only one of the WHERE clause, does.
		"SELECT * FROM t1, t2 LEFT JOIN t3 ON t1.a = t2.b AND t3.k = 1", "SELECT * FROM t1 CROSS JOIN t3 LEFT JOIN t2 ON t1.a = t3.k", "SELECT * FROM n LEFT JOIN t1 ON n.a IS NULL", "SELECT * FROM n LEFT JOIN t1 ON n.a IS NULL OR n.b = t1.a", "SELECT * FROM n JOIN t1 ON n.a IS NULL",
		"SELECT (SELECT count(t1.b) FROM n LEFT JOIN t1 ON n.a IS NULL) FROM t6", "SELECT t1.a, count(*) FROM t1 JOIN t2 ON 0 GROUP BY t1.a HAVING t1.a = 1", "SELECT t1.a, count(*) FROM t1 LEFT JOIN t2 ON 0 GROUP BY t1.a HAVING t1.a = 1", "SELECT t1.a, count(*) FROM t1 JOIN t2 ON t2.b = 1 GROUP BY t1.a HAVING t1.a = 1 AND 0",
		"SELECT * FROM t1 JOIN t7 ON t7.a = t1.a AND 0 AND t7.b = 1", "SELECT * FROM t1 LEFT JOIN t7 ON t7.a = t1.a AND 0 AND t7.b = 1", "SELECT * FROM t1 JOIN t7 ON t7.a = t1.a WHERE 0 AND t7.b = 1",
		"SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE (t2.a IS NOT NULL) COLLATE nocase", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE (t2.a = 1 AND t1.a = 2) COLLATE nocase", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE CASE t2.a WHEN 1 THEN 0 ELSE 1 END",
		"SELECT * FROM t1 LEFT JOIN t3 ON (t3.a, t3.b) IN (SELECT a, b FROM t2)", "SELECT * FROM t1 LEFT JOIN t3 ON (t3.a, t3.b) IN (SELECT a, b FROM t2) AND t3.k > t1.a LEFT JOIN t4 ON t4.k = t3.k",
		// More tables, before and after.
		"SELECT * FROM t1, t3 LEFT JOIN t2 ON t2.b = t1.a", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a, t3 WHERE t3.k = t1.b", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a, t3 WHERE t3.k = t2.a", "SELECT * FROM t7 CROSS JOIN t1 LEFT JOIN t2 ON t2.b = t1.a JOIN t3 ON t3.k = t7.a", "SELECT * FROM t1 LEFT JOIN t2 ON t2.b = t1.a LEFT JOIN t3 ON t3.k = t2.a LEFT JOIN t4 ON t4.a = t3.a OR t4.k = t2.a",
		"SELECT * FROM t1 LEFT JOIN e ON e.a = t1.a, t7, t2", "SELECT * FROM t1, t7, t2 LEFT JOIN e ON e.a = t1.a, e x", "SELECT * FROM t3, t7 LEFT JOIN t2, e", "SELECT * FROM t1, t2 LEFT JOIN t3 ON t3.a = t1.a AND t3.b = t2.b LEFT JOIN t4 ON t4.a = 1 AND t4.k = 1",
		// The loops of an index with IN, of an OR, of a LIKE, and of NULLS LAST.
		"SELECT * FROM t1 LEFT JOIN t3 ON t3.a = t1.a AND t3.b IN (1, 2, 'a')", "SELECT * FROM t1 LEFT JOIN t3 ON t3.a = t1.a AND t3.b IN (1, 2, 'a') LEFT JOIN t2 ON t2.b = t3.b", "SELECT * FROM t1 LEFT JOIN t5 ON t5.a IN (1, 2) AND t5.b IN (SELECT b FROM t6) AND t5.c = t1.c", "SELECT * FROM t1 LEFT JOIN t3 ON t3.k IN (1, t1.a)",
		"SELECT * FROM t1 LEFT JOIN t3 ON t3.k = t1.a OR t3.a = t1.b", "SELECT t2.b FROM t1 LEFT JOIN t2 ON t2.b = t1.a OR t2.b = t1.b", "SELECT * FROM t1 LEFT JOIN t3 ON t3.k = t1.a OR t3.a = t1.b WHERE t3.b IS NULL", "SELECT * FROM t1 LEFT JOIN t3 ON (t3.k = t1.a OR t3.a = t1.b) AND t3.b = 1", "SELECT * FROM t3 CROSS JOIN t4 LEFT JOIN t6 ON t6.k = 1 WHERE t4.k = t3.a OR t4.a = t6.a",
		"SELECT * FROM t1 LEFT JOIN t3 ON t3.k = t1.a WHERE t1.a = 1 OR t3.k = 2", "SELECT * FROM t3 LEFT JOIN t4 ON t4.k = t3.a WHERE (t3.k = 1 OR t3.a = 2) AND (t4.k = 1 OR t4.a IS NULL)", "SELECT t2.b FROM t3 LEFT JOIN t2 WHERE t3.k = 1 ORDER BY t2.b NULLS LAST", "SELECT t2.b FROM t3 LEFT JOIN t2 ON t2.b > 1 WHERE t3.k = 1 ORDER BY t2.b DESC NULLS FIRST",
		// Joins that change nothing are left out.
		"SELECT t1.a FROM t1 LEFT JOIN t3 ON t3.k = t1.a", "SELECT t1.a FROM t1 LEFT JOIN t4 ON t4.a = t1.a", "SELECT t1.a FROM t1 LEFT JOIN t2 ON t2.b = t1.a", "SELECT DISTINCT t1.a FROM t1 LEFT JOIN t2 ON t2.b = t1.a", "SELECT DISTINCT t1.a FROM t1 LEFT JOIN t2 ON t2.b = t1.a WHERE t2.a IS NULL", "SELECT t1.a FROM t1 LEFT JOIN t3 ON t3.k = t1.a ORDER BY t3.b", "SELECT t1.a FROM t1 LEFT JOIN t3 ON t3.k = t1.a ORDER BY t1.b",
		"SELECT t1.a FROM t1 LEFT JOIN t3 ON t3.k = t1.a LEFT JOIN t4 ON t4.k = t3.a", "SELECT t1.a, t4.b FROM t1 LEFT JOIN t3 ON t3.k = t1.a LEFT JOIN t4 ON t4.k = t1.b", "SELECT t1.a, t4.b FROM t1 LEFT JOIN t3 ON t3.k = t1.a LEFT JOIN t4 ON t4.k = t3.b", "SELECT t1.a FROM t1 LEFT JOIN t3 ON t3.k = t1.a, t2 WHERE t2.b = t1.a", "SELECT t1.a FROM t1 LEFT JOIN t3 ON t3.k = t1.a AND 0", "SELECT t1.a FROM t1 LEFT JOIN t3 ON t3.k = t1.a WHERE 0",
		"SELECT count(*) FROM t1 LEFT JOIN t3 ON t3.k = t1.a", "SELECT t1.a FROM t1 LEFT JOIN t3 ON t3.k = t1.a GROUP BY t1.a", "SELECT t1.a FROM t1 LEFT JOIN t3 ON t3.k = t1.a WHERE EXISTS (SELECT t3.a) OR 1",
		// Aggregates, orders, and elsewhere than at the top.
		"SELECT t1.a, count(t2.b) FROM t1 LEFT JOIN t2 ON t2.b = t1.a GROUP BY t1.a", "SELECT max(t2.b), min(t2.a), t1.a FROM t1 LEFT JOIN t2 ON t2.b = t1.a", "SELECT max(t2.b) FROM t3 LEFT JOIN t2 ON t2.b = t3.k", "SELECT t2.b, count(*) FROM t3 LEFT JOIN t2 ON t2.b = t3.a GROUP BY t2.b", "SELECT * FROM t3 LEFT JOIN t4 ON t4.k = t3.a ORDER BY t3.k, t4.b", "SELECT * FROM t3 LEFT JOIN t4 ON t4.k = t3.a ORDER BY t3.k DESC, t4.k",
		"SELECT * FROM t3 LEFT JOIN t4 ON t4.k = t3.k ORDER BY t4.k, t3.b", "SELECT * FROM t3 LEFT JOIN t2 ON t2.b = t3.k ORDER BY t3.k, t2.b LIMIT 4", "SELECT DISTINCT t2.b, t3.k FROM t3 LEFT JOIN t2 ON t2.b = t3.a ORDER BY t3.k", "SELECT (SELECT t2.a FROM t1 LEFT JOIN t2 ON t2.b = t6.a) FROM t6", "SELECT * FROM t6 WHERE a IN (SELECT t2.b FROM t1 LEFT JOIN t2 ON t2.b = t1.b)",
		"SELECT t6.a, (SELECT count(*) FROM t3 WHERE t3.k = t2.a), t2.b IS NULL FROM t6 LEFT JOIN t2 ON t2.b = t6.a", "SELECT t2.b FROM t1 LEFT JOIN t2 ON t2.b = t1.b UNION SELECT a FROM t3 ORDER BY 1", "INSERT INTO e SELECT t1.a, t3.b FROM t1 LEFT JOIN t3 ON t1.a = t3.k", "DELETE FROM t7 WHERE a IN (SELECT t2.a FROM t1 LEFT JOIN t2 ON t1.a = t2.b)", "INSERT INTO e SELECT n.a, 1 FROM t1 LEFT JOIN n USING (a)",
		"SELECT t1.a AS q FROM t1 LEFT JOIN t2 ON q = 1 JOIN t3", "SELECT * FROM t1 LEFT JOIN t2 ON (t2.b = t1.a) = 1", "SELECT * FROM t1 LEFT JOIN t2 ON true JOIN t3 ON false",
	})
	// The ORDER BY of 64 terms and more keeps all loops.
	for _, n := range []int{63, 64} {
		comparePlans(t, setup, []string{"SELECT t1.a FROM t1 LEFT JOIN t3 ON t3.k = t1.a ORDER BY t1.b" + strings.Repeat(", t1.b", n-1)})
	}
}

var (
	joinFrom  = flag.Int("joinfrom", 0, "first seed of TestInnerJoinsRandom and TestLeftJoinsRandom")
	joinSeeds = flag.Int("joinseeds", 8, "number of seeds of TestInnerJoinsRandom and TestLeftJoinsRandom")
)

// TestInnerJoinsRandom compares random inner joins of two to eight tables.
func TestInnerJoinsRandom(t *testing.T) { randomJoins(t, false) }

// TestLeftJoinsRandom does so with LEFT JOINs among them.
func TestLeftJoinsRandom(t *testing.T) { randomJoins(t, true) }

func randomJoins(t *testing.T, left bool) {
	t.Parallel()
	requirePinned(t)
	for seed := *joinFrom; seed < *joinFrom+*joinSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			g := joinGen{rand.New(rand.NewSource(int64(seed))), left}
			var stmts []string
			for range 80 {
				stmts = append(stmts, g.query())
			}
			comparePlans(t, starSetup(), stmts)
		})
	}
}

// joinGen makes random joins of the tables of starSetup, LEFT JOINs too if left.
type joinGen struct {
	*rand.Rand
	left bool
}

func (g joinGen) pick(s ...string) string { return s[g.Intn(len(s))] }

func (g joinGen) query() string {
	n := 2 + g.Intn(3)
	if g.Intn(3) == 0 {
		n = 4 + g.Intn(5)
	}
	var from string
	var tabs, where []string
	col := func(t string) string { return t + "." + g.pick("a", "b", "c", "a", "b", "c", "rowid") }
	value := func() string { return g.pick("1", "2", "3", "'a'", "'b'", "2.0", "'1'", "NULL") }
	// cond is a condition on x, and on y too when it is not empty.
	cond := func(x, y string) string {
		c := col(x)
		if y == "" {
			switch g.Intn(6) {
			case 0:
				return c + g.pick(" < ", " > ", " <= ", " >= ") + value()
			case 1:
				return c + " IN (" + value() + ", " + value() + ")"
			case 2:
				return c + g.pick(" IS NULL", " IS NOT NULL", " LIKE 'b%'", " GLOB 'a*'")
			}
			return c + " = " + value()
		}
		switch g.Intn(12) {
		case 0:
			return c + g.pick(" < ", " > ", " <= ", " >= ", " <> ", " IS ") + col(y)
		case 1:
			return c + " BETWEEN " + col(y) + " AND " + g.pick(col(y), value())
		case 2:
			return c + " IN (" + col(y) + ", " + value() + ")"
		case 3:
			return "(" + c + ", " + col(x) + ") = (" + col(y) + ", " + g.pick(col(y), value()) + ")"
		case 4:
			return c + " = " + col(y) + " + 0"
		}
		return c + " = " + col(y)
	}
	for i := range n {
		tab, name := g.pick("t1", "t2", "t3", "t4", "t5", "t6", "t7"), fmt.Sprintf("x%d", i)
		left := i > 0 && g.left && g.Intn(5) < 3
		if left {
			from += " LEFT JOIN "
		} else if i > 0 {
			from += g.pick(", ", " JOIN ", " JOIN ", " INNER JOIN ", ", ", " JOIN ", " CROSS JOIN ")
		}
		from += tab + " " + name
		if left {
			from += " ON " + cond(name, g.pick(tabs...))
			for g.Intn(3) == 0 {
				from += " AND " + cond(g.pick(name, g.pick(tabs...)), g.pick("", g.pick(tabs...)))
			}
		} else if i > 0 && g.Intn(3) == 0 {
			from += " ON " + cond(name, g.pick(tabs...))
		}
		tabs = append(tabs, name)
	}
	if n > 3 && g.Intn(3) > 0 {
		fact := g.pick(tabs...)
		for _, x := range tabs {
			if x != fact {
				where = append(where, col(fact)+" = "+col(x))
			}
		}
	}
	for range g.Intn(4) {
		where = append(where, cond(g.pick(tabs...), g.pick("", g.pick(tabs...))))
	}
	for i := 0; n > 4 && i < n; i++ { // not too many rows
		where = append(where, tabs[i]+".rowid < 4")
	}
	if g.Intn(4) == 0 {
		x := g.pick(tabs...)
		or := cond(x, g.pick("", g.pick(tabs...))) + " OR " + cond(x, g.pick("", g.pick(tabs...)))
		if g.Intn(3) == 0 {
			or += " AND " + cond(g.pick(tabs...), "")
		}
		where = append(where, "("+or+")")
	}
	list := func() string {
		s := col(g.pick(tabs...))
		for range g.Intn(3) {
			s += g.pick("", " DESC", "", "") + ", " + col(g.pick(tabs...))
		}
		return s
	}
	plain := func() string { return strings.ReplaceAll(list(), " DESC", "") }
	cols, end := g.pick("*", col(g.pick(tabs...)), plain(), "x1.*"), ""
	switch g.Intn(8) {
	case 0, 1:
		end = " ORDER BY " + list()
	case 2:
		cols = "DISTINCT " + plain()
		end = g.pick("", " ORDER BY "+list())
	case 3, 4:
		group := plain()
		cols = group + ", " + g.pick("count(*)", "max("+col(g.pick(tabs...))+")", "count(DISTINCT "+col(g.pick(tabs...))+")")
		end = " GROUP BY " + group + g.pick("", " ORDER BY "+group, " ORDER BY "+list())
	case 5:
		cols = g.pick("count(*)", "min", "max", "sum")
		if cols != "count(*)" {
			cols += "(" + col(g.pick(tabs...)) + ")"
		}
	}
	s := "SELECT " + cols + " FROM " + from
	if where != nil {
		s += " WHERE " + strings.Join(where, " AND ")
	}
	s += end
	if g.Intn(8) == 0 {
		s += " LIMIT 5"
	}
	return s
}
