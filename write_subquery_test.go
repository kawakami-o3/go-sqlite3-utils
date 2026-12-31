package sqlite3utils_test

import (
	"flag"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// TestWriteSubqueries compares INSERT, UPDATE and DELETE statements with
// subqueries in their expressions.
func TestWriteSubqueries(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	stmts := []string{
		// The value of an INSERT, from the table it inserts into too.
		"INSERT INTO t VALUES ((SELECT max(a) + 1 FROM t), (SELECT 'z'), 3)", "INSERT INTO u VALUES ((SELECT max(a) FROM t), (SELECT 77.5))", "INSERT INTO e(y) VALUES ((SELECT count(*) FROM e) + 1)", "INSERT INTO e VALUES (EXISTS (SELECT 1 FROM e), -(SELECT 1))", "INSERT INTO t VALUES ((SELECT NULL), (SELECT 1), (SELECT 1))", "INSERT INTO t(rowid, b) VALUES ((SELECT 50), 1)",
		"INSERT INTO e SELECT a, (SELECT max(b) FROM u) FROM t", "INSERT INTO e SELECT a, (SELECT b FROM u WHERE u.a = t.a) FROM t WHERE a > (SELECT min(a) FROM t)", "INSERT INTO t VALUES ((SELECT 1), 1, 1)", "INSERT INTO t VALUES ((SELECT 'x'), 1, 1)",
		// UPDATE: the values may read the table as it changes, the WHERE not.
		"UPDATE t SET c = (SELECT max(a) FROM u)", "UPDATE t SET c = (SELECT count(*) FROM t x WHERE x.a < t.a)", "UPDATE t SET c = (SELECT x.c FROM t x WHERE x.a = t.a + 1)", "UPDATE t SET c = (SELECT sum(x.c) FROM t x)", "UPDATE t SET c = (SELECT sum(x.c) FROM t x WHERE x.a <> t.a)", "UPDATE t SET a = (SELECT 100 + t.a)", "UPDATE t SET b = 'q' WHERE a > (SELECT min(a) FROM t)",
		"UPDATE t SET b = (SELECT b FROM u WHERE u.a = t.a) WHERE EXISTS (SELECT 1 FROM u WHERE u.a = t.a)", "UPDATE t SET b = (SELECT max(b) FROM t), c = (SELECT min(b) FROM t) WHERE a = (SELECT max(a) FROM t)", "UPDATE t SET c = 5 WHERE c = (SELECT 5)", "UPDATE t SET b = b || (SELECT 'k') WHERE b >= (SELECT 'a')", "UPDATE t AS o SET c = (SELECT o.b FROM u WHERE u.a <= o.a ORDER BY u.a DESC)", "UPDATE u SET b = b + (SELECT 1000) WHERE a = 1", "UPDATE u SET b = (SELECT 1)", "UPDATE t SET rowid = (SELECT max(a) + 1 FROM t) WHERE a = 1",
		"UPDATE e SET x = (SELECT y)", "UPDATE t SET c = (SELECT q FROM (SELECT a AS q FROM u ORDER BY b LIMIT 3) WHERE q > t.a)", "UPDATE t SET c = 1 WHERE b = 'q' OR a = (SELECT 2)",
		// EP_Subquery does not pass a COLLATE.
		"UPDATE t SET c = 1 WHERE b >= ((SELECT 'a') COLLATE nocase)", "UPDATE t SET c = (SELECT 3) COLLATE nocase WHERE (SELECT max(a) FROM t) COLLATE nocase > a", "INSERT INTO e VALUES ((SELECT 1) COLLATE nocase, ((SELECT 1) COLLATE nocase) + 1)", "DELETE FROM e WHERE x = (SELECT 'q') COLLATE nocase",
		// DELETE: one row, or the rowids first.
		"DELETE FROM t WHERE a = (SELECT max(a) FROM t)", "DELETE FROM t WHERE b > (SELECT min(b) FROM t WHERE a > 3)", "DELETE FROM e WHERE x = (SELECT 1)", "INSERT INTO t(b, c) SELECT a, b FROM u", "DELETE FROM t WHERE c = (SELECT 1)", "DELETE FROM u WHERE a < (SELECT 3)", "DELETE FROM t WHERE a IN (1, (SELECT 2))", "DELETE FROM t WHERE b = 'b' OR a = (SELECT 1)", "INSERT INTO t(b, c) SELECT a, b FROM u",
		"DELETE FROM t WHERE EXISTS (SELECT 1 FROM u WHERE u.a = t.a)", "INSERT INTO t(b, c) SELECT a, b FROM u", "DELETE FROM t WHERE a > 0 AND a < (SELECT count(*) FROM t x WHERE x.a <> t.a)", "DELETE FROM w WHERE a > (SELECT 'a') OR c = (SELECT 1)", "DELETE FROM w WHERE (SELECT 0)", "DELETE FROM w WHERE NOT (SELECT 0)", "DELETE FROM e WHERE (SELECT count(*) FROM e) > 2",
		// Errors.
		"DELETE FROM t WHERE (SELECT zz)", "DELETE FROM t WHERE (SELECT 1 FROM nosuch)", "UPDATE t SET b = (SELECT max(t.a)), c = 1", "UPDATE t SET c = 1 WHERE (SELECT max(t.a))", "INSERT INTO u VALUES ((SELECT u.a), 2)", "INSERT INTO u VALUES (sum(1), (SELECT 1))", "UPDATE t SET zz = (SELECT yy)", "UPDATE t SET zz = (SELECT 1)", "DELETE FROM nosuch WHERE (SELECT zz)", "UPDATE t SET c = (SELECT 1, 2)", "INSERT INTO t VALUES ((SELECT 1, 2), 1, 1)", "INSERT INTO e VALUES ((SELECT zz), 1), (2, 3)", "DELETE FROM t WHERE x.a = (SELECT x.a FROM t x)", "INSERT INTO e VALUES ((SELECT 1))",
	}
	fail := func(s, err, want string) { t.Errorf("%s: %s, want %s", s, err, want) }
	compareWrites(t, flattenSetup, stmts, fail)

	// Enough rows for the pages to split and merge under the cursors.
	compareWrites(t, `CREATE TABLE t(a INTEGER PRIMARY KEY, b, c); CREATE INDEX tb ON t(b);
		INSERT INTO t WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 600) SELECT i, i * 7 % 600, i FROM n;`, []string{
		"UPDATE t SET c = (SELECT max(x.b) FROM t x) || ' and more so that the rows no longer fit their pages'",
		"UPDATE t SET c = 'a longer value than before, to split the pages ' || (SELECT x.c FROM t x WHERE x.a = t.a - 1 AND x.a % 5)",
		"UPDATE t SET b = (SELECT x.b + 1000 FROM t x WHERE x.a = t.a + 1)",
		"DELETE FROM t WHERE b % 3 = (SELECT 1)",
		"DELETE FROM t WHERE b > (SELECT x.b FROM t x WHERE x.a = t.a + 1)",
		"UPDATE t SET a = (SELECT 1000 + t.a) WHERE b < (SELECT 1300)",
		"DELETE FROM t WHERE a <> (SELECT max(a) FROM t)",
	}, fail)
	// A table with statistics, which only the subqueries read.
	compareWrites(t, "CREATE TABLE t(a, b); CREATE TABLE u(a, b); INSERT INTO t VALUES (1, 2), (3, 4); INSERT INTO u SELECT * FROM t; ANALYZE;", []string{
		"UPDATE u SET b = (SELECT max(b) FROM t)", "DELETE FROM u WHERE b > (SELECT min(b) FROM t WHERE a > 1) - 1", "INSERT INTO u VALUES ((SELECT a FROM t), 5)",
	}, fail)
}

var (
	writeSubFrom  = flag.Int("writesubfrom", 0, "first seed of TestWriteSubqueriesRandom")
	writeSubSeeds = flag.Int("writesubseeds", 8, "number of seeds of TestWriteSubqueriesRandom")
)

// TestWriteSubqueriesRandom compares random statements that write, with
// subqueries in place of literals.
func TestWriteSubqueriesRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *writeSubFrom; seed < *writeSubFrom+*writeSubSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			g := flattenGen{Rand: rand.New(rand.NewSource(int64(seed))), in: seed%2 == 1}
			var stmts []string
			for i := range 30 {
				if i%5 == 4 { // rows for those deleted
					stmts = append(stmts, g.pick("INSERT INTO t(b, c) SELECT a, b FROM u", "INSERT INTO u SELECT a, a + 0.5 FROM t", "INSERT INTO w SELECT b || a, c FROM t"))
				}
				stmts = append(stmts, g.putSubqueries(g.write(), 2))
			}
			compareWrites(t, flattenSetup+inSetup, stmts, func(s, err, want string) {
				for _, known := range []string{"an automatic index", "EXISTS as a term of WHERE", "the table it inserts into", "a UNION ALL"} {
					if strings.HasSuffix(err, known) {
						return
					}
				}
				t.Errorf("%s: %s, want %s", s, err, want)
			})
		})
	}
}

// write makes a statement that writes a table of flattenSetup.
func (g flattenGen) write() string {
	src := [][]string{{"t", "a", "b", "c"}, {"u", "a", "b"}, {"w", "a", "c"}, {"e", "x", "y"}}[g.Intn(4)]
	table, cols := src[0], src[1:]
	where := ""
	if g.Intn(5) > 0 {
		where = " WHERE " + g.cond(cols)
	}
	switch g.Intn(5) {
	case 0:
		if where == "" {
			where = " WHERE " + g.pick(cols...) + " = 1"
		}
		return "DELETE FROM " + table + where
	case 1, 2:
		var vals []string
		for range cols {
			vals = append(vals, g.pick("1", "'x'", " 2", " NULL", " 2.5", "1 + 2 + 3"))
		}
		return "INSERT INTO " + table + " VALUES (" + strings.Join(vals, ", ") + ")"
	}
	var set []string
	for _, c := range cols {
		if g.Intn(2) == 0 {
			set = append(set, c+" = "+g.expr(cols, g.Intn(3)))
		}
	}
	if set == nil {
		set = []string{cols[1] + " = 2"}
	}
	return "UPDATE " + table + " SET " + strings.Join(set, ", ") + where
}
