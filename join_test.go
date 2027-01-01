package sqlite3utils_test

import (
	"fmt"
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
// sqlite3 finds them. A join that has none is not run yet.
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
		if want != "" || !strings.HasPrefix(err, "unsupported: joins") {
			t.Errorf("%.300s: %s, want %s", s, err, want)
		}
		refused[strings.TrimSuffix(s, ";")] = true
	})
	// The rest have an error, or read no join.
	for _, s := range []string{
		"SELECT a.* FROM a RIGHT JOIN c USING (x), b", "SELECT k FROM a FULL JOIN b USING (k) RIGHT JOIN a t USING (k) FULL JOIN b s USING (k)", "SELECT * FROM c LEFT JOIN c USING (x, w)",
		"SELECT y FROM (SELECT y FROM a UNION ALL SELECT z FROM a, b)", "SELECT 1 FROM a LEFT JOIN b ON a.x = b.x", "SELECT * FROM a JOIN c USING (x), b", "SELECT * FROM c RIGHT JOIN c USING (x, w)",
		"SELECT * FROM (SELECT y FROM a, b)", "SELECT rowid FROM v,a", "SELECT s.* FROM (SELECT x,x FROM a) s,b", "SELECT 1 FROM a WHERE k IN (SELECT w FROM b,c WHERE a.y=z)",
		"SELECT 1 FROM a t LEFT JOIN b", "SELECT 1 FROM (a,b)", "SELECT 1 FROM (a,b),c", "SELECT 1 FROM (a,b) q, c", "SELECT k FROM a FULL JOIN b USING(k) FULL JOIN a t USING(k)",
		"SELECT r.x FROM (a AS q) AS r,c", "INSERT INTO a(x) SELECT z FROM a,b", "SELECT 1 FROM a LEFT JOIN b ON 1 JOIN c ON (SELECT 1 FROM d LEFT JOIN v ON t.x) JOIN a t",
		"CREATE VIEW w2(p) AS SELECT * FROM (a, b) x JOIN (c, d) USING (zz)", "SELECT rowid FROM a,v", "SELECT a.x FROM c,(a AS q)", "SELECT q.x FROM (a AS q),c",
		"SELECT b.x AS q FROM a LEFT JOIN c ON q JOIN b", "SELECT * FROM (SELECT x,x FROM a) s,b", "SELECT 1 FROM a 'LEFT' JOIN b",
		"SELECT 1 FROM a LEFT JOIN b ON 1 JOIN c ON (SELECT 1 FROM d JOIN v ON t.x RIGHT JOIN d e) JOIN a t", "SELECT 1 FROM a WHERE (SELECT 1 FROM b LEFT JOIN c ON a.x JOIN d)",
		`SELECT "(subquery-2)".x FROM (SELECT 1 x),(SELECT 2 x)`, "SELECT 1 FROM a JOIN b ON a.k=c.x JOIN c", "SELECT 1 FROM a LEFT JOIN b ON 1 JOIN c ON d.p JOIN d",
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
