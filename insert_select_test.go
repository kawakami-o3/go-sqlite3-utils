package sqlite3utils_test

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// TestInsertSelectOwnTable compares INSERTs whose SELECT or VALUES reads the
// table they insert into: its rows are all read before the first is inserted.
func TestInsertSelectOwnTable(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	fail := func(s, err, want string) { t.Errorf("%.300s: %s, want %s", s, err, want) }
	compareWrites(t, starSetup()+joinViews+"CREATE TABLE n(a NOT NULL, b); INSERT INTO n VALUES (1, 2), (2, NULL);", []string{
		// Without the transfer of a whole table, which needs another one.
		"INSERT INTO t1 SELECT * FROM t1", "INSERT INTO t1 SELECT * FROM main.t1 LIMIT 5", "INSERT INTO t3 SELECT * FROM t3", "INSERT INTO t5 SELECT * FROM t5 x",
		// The rowid: none, given, NULL, not an integer.
		"INSERT INTO t3 SELECT NULL, a, b, c FROM t3", "INSERT INTO t3 SELECT k + 100, a, b, c FROM t3", "INSERT INTO t3(b, k) SELECT b, k + 1000 FROM t3 WHERE k < 5", "INSERT INTO t3(rowid, a) SELECT k + 2000, a FROM t3 WHERE k < 5", "INSERT INTO t3(a, c) SELECT c, a FROM t3 WHERE k < 5", "INSERT INTO t3 SELECT 'x', a, b, c FROM t3", "INSERT INTO t3 SELECT 5000.0, a, b, c FROM t3 LIMIT 1", "INSERT INTO t1(rowid, a) SELECT rowid + 100, a FROM t1 LIMIT 3",
		// The columns, in and out of order, and their defaults.
		"INSERT INTO t2(c, a) SELECT b, c FROM t2 LIMIT 4", "INSERT INTO t2(b) SELECT max(b) FROM t2", "INSERT INTO t2 SELECT 1.0, 2.5, x'00' FROM t2 LIMIT 2", "INSERT INTO t5 SELECT 1.0, 2.0, 3.0 FROM t5 LIMIT 2",
		// Rows read through an index, in an order, or as they come.
		"INSERT INTO t2 SELECT b, 1, 2 FROM t2 ORDER BY b LIMIT 6", "INSERT INTO t2(b) SELECT b FROM t2 WHERE b > 1", "INSERT INTO t2 SELECT DISTINCT c, b, a FROM t2", "INSERT INTO t5(a, b) SELECT a, count(*) FROM t5 GROUP BY a", "INSERT INTO t7 SELECT a, b, c FROM t7 UNION SELECT 1, 2, 3", "INSERT INTO t7 SELECT * FROM t7 UNION ALL SELECT 1, 2, 3",
		// The table in a join, a view or a subquery.
		"INSERT INTO t7 SELECT x.a, y.b, x.c FROM t1 x JOIN t7 y ON x.a = y.b", "INSERT INTO t7 SELECT x.a, y.b, 1 FROM t6 x LEFT JOIN t7 y ON x.a = y.b", "INSERT INTO t2 SELECT * FROM v3 LIMIT 5", "INSERT INTO t2 SELECT * FROM v2", "INSERT INTO t1 SELECT * FROM v1 LIMIT 5", "INSERT INTO e SELECT a, (SELECT count(*) FROM e) FROM t6", "INSERT INTO e SELECT a, b FROM t6 WHERE EXISTS (SELECT 1 FROM e WHERE e.a = t6.a)", "INSERT INTO e SELECT a, b FROM t6 WHERE a IN (SELECT a FROM e)",
		"INSERT INTO e VALUES (1, 2), ((SELECT max(a) FROM e), (SELECT count(*) FROM e))", "INSERT INTO e(b, a) VALUES (1, 2), ((SELECT max(a) FROM e), 3)",
		// One that the plan leaves out is not read.
		"INSERT INTO t3(a) SELECT x.a FROM t6 x LEFT JOIN t3 ON t3.k = x.a", "INSERT INTO e SELECT 1, 2 WHERE EXISTS (SELECT 1 FROM e) AND 0", "INSERT INTO e SELECT x, 1 FROM (SELECT 1 AS x, (SELECT max(a) FROM e) AS y)",
		// No rows, and rows that fail after others were inserted.
		"INSERT INTO e SELECT a, b FROM e WHERE 0", "INSERT INTO e SELECT a, b FROM e WHERE a = 'none'", "INSERT INTO t4 SELECT k + 100, NULL, b, c FROM t4", "INSERT INTO t4 SELECT k + 200, a + 100 - (k = 3) * 98, b, c FROM t4", "INSERT INTO t4(a) SELECT max(a) + 1 FROM t4", "INSERT INTO t4(a) SELECT a + 1000 FROM t4 UNION ALL SELECT 1", "INSERT INTO t4(k, a) SELECT k - 1, NULL FROM t4", "INSERT INTO n SELECT b, a FROM n", "INSERT INTO n(a) SELECT a FROM n",
		// Errors.
		"INSERT INTO t1 SELECT a FROM t1", "INSERT INTO t1(a) SELECT a, b FROM t1", "INSERT INTO t1(a, zz) SELECT a, b FROM t1", "INSERT INTO t1 SELECT zz, 1, 2 FROM t1", "INSERT INTO e VALUES (1, 2), ((SELECT max(a) FROM e))",
	}, fail)
	// Enough rows to split the pages while a cursor still stands on one.
	compareWrites(t, `CREATE TABLE t(a INTEGER PRIMARY KEY, b, c); CREATE INDEX tb ON t(b);
		INSERT INTO t WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 600) SELECT i, i * 7 % 600, i FROM n;`, []string{
		"INSERT INTO t(b, c) SELECT c, b || ' and more' FROM t", "INSERT INTO t SELECT -a, b, c FROM t WHERE b < 300 LIMIT 200", "INSERT INTO t(b) SELECT b FROM t ORDER BY b LIMIT 400", "INSERT INTO t(b) SELECT x.b FROM t x JOIN t y ON y.a = x.b LIMIT 500", "INSERT INTO t SELECT a + 1, b, c FROM t",
	}, fail)
}

// TestInsertSelectOwnTableRandom inserts the rows of random joins into one of
// the tables.
func TestInsertSelectOwnTableRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	tables := [][]string{{"t1", "a", "b", "c"}, {"t2", "a", "b", "c"}, {"t3", "k", "a", "b", "c"}, {"t4", "k", "a", "b", "c"}, {"t5", "a", "b", "c"}, {"t6", "k", "a", "b", "c"}, {"t7", "a", "b", "c"}}
	for seed := *joinFrom; seed < *joinFrom+*joinSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			g := joinGen{Rand: rand.New(rand.NewSource(int64(seed))), left: true, sub: true, nest: true, exists: seed%2 == 0, right: true}
			setup := starSetup() + joinViews
			db := sqlitecli.NewDB(t, setup)
			var stmts []string
			for len(stmts) < 100 {
				s := g.query()
				cols, _, err := query(t, db, s)
				if err != nil {
					t.Fatalf("%s: %v", s, err)
				}
				tab := tables[g.Intn(len(tables))]
				name, list := tab[0], ""
				if n := len(cols); n != len(tab)-1 || g.Intn(3) == 0 {
					if n >= len(tab) {
						continue
					}
					var to []string
					for _, i := range g.Perm(len(tab) - 1)[:n] {
						to = append(to, tab[1+i])
					}
					list = "(" + strings.Join(to, ", ") + ")"
				}
				// The tables stay small.
				stmts = append(stmts, "INSERT INTO "+name+list+" "+s, "DELETE FROM "+name+" WHERE rowid > 7 OR rowid < 1")
			}
			compareWrites(t, setup, stmts, func(s, err, want string) {
				if !strings.HasSuffix(err, "(the transfer optimization)") {
					t.Errorf("%s: %s, want %s", s, err, want)
				}
			})
		})
	}
}
