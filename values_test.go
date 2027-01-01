package sqlite3utils_test

import (
	"flag"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

var (
	valuesFrom  = flag.Int("valuesfrom", 0, "first seed of TestMultiValuesRandom")
	valuesSeeds = flag.Int("valuesseeds", 8, "number of seeds of TestMultiValuesRandom")
)

// TestMultiValues compares VALUES with several rows, a co-routine that is
// coded ahead of the statement or a UNION ALL.
func TestMultiValues(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := flattenSetup + inSetup
	comparePlans(t, setup, []string{
		"VALUES (1), (2), (3)", "VALUES (1, 'a'), (NULL, 2.5)", "VALUES (1), (2)", "VALUES (1 + 1, 2 COLLATE nocase), (- 3, 'b' || 'c')", "VALUES (1 = 1, 2 IN (1, 2, 3)), (CASE 1 WHEN 1 THEN 2 END, true)",
		// Rows that are not constant are arms of a UNION ALL, and a
		// co-routine may begin after them.
		"VALUES (1), ((SELECT 2))", "VALUES ((SELECT 1)), (2)", "VALUES (1), ((SELECT 2)), (3), (4)", "VALUES (1), (2), ((SELECT 3)), (4), (5), ((SELECT 6)), (7)", "VALUES (1), (1 IS NULL), (3)", "VALUES (1), (2 IS 2)", "VALUES (CAST(1 AS TEXT)), (2)", "VALUES (1), (CAST(1 AS TEXT))",
		"VALUES (1), (2) UNION ALL SELECT a FROM t", "SELECT a FROM t UNION ALL VALUES (1), (2)", "VALUES (1), (2) UNION ALL VALUES (3), (4)", "VALUES (1), (2) UNION VALUES (2), (3)", "VALUES (1), (2), (3) EXCEPT VALUES (2)", "SELECT 1 INTERSECT VALUES (1), (1)", "VALUES (1), (2) UNION ALL SELECT 3 ORDER BY 1 DESC", "VALUES (1), (2) UNION ALL SELECT 3 LIMIT 2", "VALUES (1), ((SELECT 2)) UNION ALL SELECT 3 LIMIT 2", "SELECT 3 UNION ALL VALUES ((SELECT 2)) UNION ALL VALUES (1), (5)",
		// In expressions.
		"SELECT a FROM t WHERE a IN (VALUES (1), (3))", "SELECT a, c IN (VALUES (1), ('B')) FROM t", "SELECT a NOT IN (VALUES (1), (c), (NULL)) FROM t", "SELECT (VALUES (1), (2)), (VALUES ((SELECT 3)), (2)), EXISTS (VALUES (1), (2)), EXISTS (VALUES ((SELECT 3)), (2))", "SELECT (VALUES (a), (c)) FROM t", "SELECT a FROM t WHERE EXISTS (VALUES (1), (c)) IS 1", "SELECT (1, 2) = (VALUES (1, 2), (3, 4))", "SELECT 0 AND 1 IN (VALUES (1), (2))", "SELECT max(a) FROM t WHERE b IN (VALUES ('b'), ('X'))", "SELECT a FROM t ORDER BY a LIMIT (VALUES (2), (3))",
		"SELECT a FROM t WHERE (c, b) IN (VALUES (1, 'b'), (3, 'B'))", "SELECT a FROM t WHERE (c, b) IN (VALUES (1, 'b'), ((SELECT 3), 'B'))", "SELECT a FROM t WHERE (a, c) IN (VALUES (1, a + 2), (3, 4))",
		"SELECT a IN (VALUES (1), (2)), a IN (VALUES (2), (3)) FROM t", "VALUES ('a' LIKE 'A'), ('a' LIKE 'b')", "VALUES (9 IN (1, 2, 3), 1), (1, 2 IN (1, 2, 3))", "SELECT a FROM t WHERE a IN (VALUES (9 IN (1, 2, 3)), (3))",
		// Row values.
		"SELECT (1, 2) IN ((1, 2), (3, 4)), (1, 2) NOT IN ((1, NULL), (3, 4)), (1, 2) IN ((1, 2))", "SELECT a FROM t WHERE (a, b) IN ((1, 'b'), (3, 'X'), (2, c))", "SELECT a FROM t WHERE (c, b) IN ((1, 'b'), (3, 'B'))", "SELECT a FROM t WHERE (b, c) IN ((c, 'b'), (3, a)) OR a = 2", "SELECT i FROM k WHERE (n, i) IN ((5, 1), (1, 5), (2, 2)) ORDER BY i DESC", "SELECT i FROM k WHERE (d, n) IN (('b', 5), ('B', 1))", "SELECT i FROM k WHERE (z, n, i) IN (('x', 5, 1), ('x', 3, 2))", "SELECT i FROM k WHERE (z COLLATE nocase, n) IN (('X', 5), ('X', 3))", "SELECT a FROM t WHERE (a, b) IN ((1, 'b'), (3, 'x')) OR (c, b) IN ((1, 'B'), (2, 'b'))",
		// A co-routine in FROM is no compound SELECT.
		"SELECT * FROM (VALUES (1, 2), (3, 4))", "SELECT column2 FROM (VALUES (1, 2), (3, 4)) WHERE column1 > 1", "SELECT max(column1), count(*) FROM (VALUES (1), (3))", "SELECT a, (SELECT column2 FROM (VALUES (1, 'x'), (3, 'y')) WHERE column1 = a) FROM t", "SELECT * FROM (SELECT column1 + 1 AS x FROM (VALUES (1), (3))) ORDER BY x DESC",
	})

	compareWrites(t, setup, []string{
		"INSERT INTO e VALUES (1, 2), (3, 4)", "INSERT INTO e(y) VALUES (1), ('a')", "INSERT INTO e VALUES ((SELECT 1), 2), (3, 4)", "INSERT INTO e VALUES (1, 2), ((SELECT max(a) FROM t), 4), (5, 6), (7, 8)", "INSERT INTO e VALUES (1, 2), (3, 4) UNION ALL SELECT 5, 6", "INSERT INTO e VALUES (1, 2), (3, 4) UNION SELECT 1, 2", "INSERT INTO e SELECT 5, 6 UNION ALL VALUES (1, 2), (3, 4)", "INSERT INTO e SELECT * FROM (VALUES (1, 2), (3, 4))",
		"INSERT INTO t VALUES (20, 'p', 1), (21, 'q', 2)", "INSERT INTO t(c, a) VALUES (1, 22), (2, 23)", "INSERT INTO t VALUES (30, 'p', 1), (30, 'q', 2)", "INSERT INTO t VALUES (30, 'p', 1), ((SELECT 30), 'q', 2)", "INSERT INTO t(rowid, b) VALUES (40, 1), (41, 1 IS 1)", "INSERT INTO k VALUES (20, 30, 'z', 1), (21, 31, 'y', 1)", "INSERT INTO k(n) VALUES (40), (NULL)", "INSERT INTO k(n) VALUES (41), ((SELECT NULL))",
		"UPDATE t SET b = 'n' WHERE (a, c) IN ((1, 3), (2, 1))", "UPDATE t SET (b, c) = (VALUES (a, 2), (3, 4)) WHERE a < 3", "UPDATE t SET b = (VALUES (7), (8)) WHERE a IN (VALUES (1), (3))", "DELETE FROM t WHERE a IN (VALUES (1), (20))", "DELETE FROM t WHERE (c, b) IN ((1, 'x'), (2, 'q'))", "DELETE FROM u WHERE b IN (VALUES (1), (a + 0))", "UPDATE t SET b = 'w' WHERE a IN (VALUES (9 IN (1, 2, 3)), (8 IN (4, 5, 6)), (7 IN (7, 8, 9)), (3))", "DELETE FROM t WHERE a IN (VALUES (9 IN (1, 2, 3)), (8 IN (4, 5, 6)), (7 IN (7, 8, 9)), (5))",
		"CREATE VIEW m1 AS VALUES (1, 2), (3, 4)", "CREATE VIEW m2(p, q) AS VALUES (1, 2), (3, 4)", "CREATE VIEW m3 AS SELECT a FROM t WHERE (a, c) IN ((1, 3), (2, 1))", "SELECT * FROM m3", "CREATE VIEW m4 AS SELECT (VALUES (1), (2)) AS x", "SELECT x FROM m4", "DELETE FROM m1", "UPDATE m1 SET column1 = 2", "INSERT INTO m1 VALUES (1, 2), (3, 4)", "INSERT INTO m1 VALUES (1), (3)", "CREATE VIEW m6 AS VALUES (1), (zz)", "CREATE VIEW m7 AS VALUES (1), (2, 3)",
		// Errors, those of rows that are coded while parsing first.
		"VALUES (1), (2, 3)", "VALUES (1, 2), (3)", "VALUES (1), (2, 3), (4)", "VALUES (1), (2, 3) foo", "VALUES (1), ((SELECT 2), 3)", "VALUES (1), (2),", "VALUES (1), (", "VALUES (1), ()", "VALUES (1), 2", "VALUES (1), (2) foo", "VALUES (1), (2) LIMIT 1", "VALUES (1), (2) ORDER BY 1", "VALUES (1), (2) UNION ALL SELECT 1, 2", "VALUES (1, 2), (3, 4) UNION SELECT 1", "SELECT 1 UNION VALUES (1, 2), (3, 4)", "SELECT (VALUES (1, 2), (3, 4))", "SELECT 1 IN (VALUES (1, 2), (3, 4))", "SELECT (1, 2) IN (VALUES (1), (2))",
		"VALUES (1), (zz)", "VALUES (zz), (1, 2)", "VALUES (like()), (1, 2)", "VALUES (count(*)), (1, 2)", "VALUES (-(1, 2)), (3, 4)", "VALUES (-(1 = 1 COLLATE n1)), (3, 4)", "VALUES (1), ((1 = 1 COLLATE n1) COLLATE nocase), (3, 4)", "VALUES (1), (1" + strings.Repeat("+1", 1001) + "), (1 = 1 COLLATE n1)", "VALUES (1), (1" + strings.Repeat("+1", 1001) + " = 1 COLLATE n1)", "VALUES (zz), (1)", "VALUES (zz), (yy)", "VALUES (1), (zz), (2, 3)", "VALUES (zz), (1), (2, 3)", "VALUES (1), (max(1))", "VALUES (max(1)), (2)", "VALUES (1), (count(*)), (2), (3)", "VALUES ((1, 2)), (3)", "VALUES (3), ((1, 2))", "VALUES (3), ((1, 2)), (1, 2)",
		"VALUES (1 = 1 COLLATE n1), (2)", "VALUES (1), (1 = 1 COLLATE n1)", "VALUES (1 = 1 COLLATE n1), (1 = 1 COLLATE n2)", "VALUES (1), (1 = 1 COLLATE n1), (2, 3)", "VALUES (1), (1 = 1 COLLATE n1) foo", "VALUES (1, 2), (1 = 1 COLLATE n1, (1, 2) = (1, 2, 3))", "VALUES (1, 2), ((1, 2) = (1, 2, 3), 1 = 1 COLLATE n1)", "VALUES (1 = 1 COLLATE n1, (1, 2) = (1, 2, 3)), (1, 2)", "VALUES (1, 2), (1 = 1 COLLATE n1, (1, 2) BETWEEN 1 AND 2)",
		"SELECT zz, (VALUES (1), (1 = 1 COLLATE n1))", "SELECT 1 FROM nosuch WHERE 1 IN (VALUES (1), (1 = 1 COLLATE n1))", "UPDATE nosuch SET a = 1 WHERE 1 IN (VALUES (1), (2))", "UPDATE nosuch SET a = 1 WHERE 1 IN (VALUES (1), (1 = 1 COLLATE n1))", "DELETE FROM nosuch WHERE 1 IN (VALUES (1), (2))", "INSERT INTO nosuch VALUES (1), (2)", "INSERT INTO nosuch VALUES (1), (2, 3)", "INSERT INTO e VALUES (1), (2)", "INSERT INTO e(x) VALUES (1, 2), (3, 4)", "INSERT INTO e VALUES (1), ((SELECT 2))", "INSERT INTO e(zz) VALUES (1), ((SELECT 2))", "INSERT INTO e VALUES (1, 2), (3)", "INSERT INTO e VALUES (1, 2), (3, 4) foo",
		"SELECT (a, b) IN ((1, 2), (3)) FROM t", "SELECT (a, b) IN ((1, 2), 3) FROM t", "SELECT (a, b) IN ((1, 2), (3, zz)) FROM t", "SELECT (a, b) IN ((1, 2), (3, (1, 2))) FROM t", "SELECT (a, b) IN ((1, 2), (1, 2, 3)) FROM t", "SELECT (a, b) IN (((1, 2), 2), (1 COLLATE n1, 2)) FROM t", "SELECT (a, b) IN ((1 COLLATE n1, 2), ((1, 2), 2)) FROM t", "SELECT (a, b) IN ((1, 2), (1, max(1))) FROM t", "SELECT a FROM t WHERE (a, b) IN ((max(1), 2), (1 COLLATE n1, 2))",
	}, func(s, err, want string) { t.Errorf("%.200s: %s, want %s", s, err, want) })

	// As deep as the parser's stack and the height of expressions go.
	deep := sqlitecli.NewDB(t, setup)
	check := func(s string) {
		_, want := sqlitecli.RunErr(t, deep, "EXPLAIN "+s+";")
		if _, err := goExplain(deep, s); errString(err) != want {
			t.Errorf("%.40s... (%d bytes): %v, want %q", s, len(s), err, want)
		}
	}
	for _, f := range []string{
		"VALUES (1), (%s)", "VALUES (1, 2), (1, %s)", "VALUES (1), (2), (%s)", "VALUES ((SELECT 1)), (%s)", "SELECT 1 UNION ALL VALUES (1), (%s)", "INSERT INTO e VALUES (1, 2), (%s, 1)", "INSERT INTO e VALUES (1, 2), (1, %s)", "SELECT (1, 2) IN ((1, 2), (%s, 3))", "SELECT (1, 2) IN ((1, 2), (3, %s))",
	} {
		for n := 2484; n < 2500; n++ {
			check(fmt.Sprintf(f, strings.Repeat("(", n)+"1"+strings.Repeat(")", n)))
		}
		for n := 996; n < 1001; n++ {
			check(fmt.Sprintf(f, "1"+strings.Repeat("+1", n)))
		}
	}
	// The limit on the arms of a compound SELECT does not hold for rows.
	check("VALUES (1)" + strings.Repeat(", (2)", 600))
	check("VALUES (1)" + strings.Repeat(", ((SELECT 2))", 600))
	check("SELECT (1, 2) IN ((1, 2)" + strings.Repeat(", (3, 4)", 600) + ")")
	check("VALUES (1)" + strings.Repeat(", ((SELECT 2))", 600) + " UNION ALL SELECT 1")
	check("VALUES (1)" + strings.Repeat(", ((SELECT 2))", 600) + " foo")

	for _, s := range []string{"SELECT * FROM (VALUES (1), ((SELECT 2)))", "SELECT 3 UNION ALL VALUES (1), ((SELECT 2))", "INSERT INTO e SELECT * FROM (VALUES (1, 2), ((SELECT 2), 3))"} {
		expectRefused(t, deep, s, "a compound SELECT in FROM")
	}
	expectRefused(t, deep, "CREATE VIEW x AS VALUES (1), (abs(1))", "function abs")
}

// TestMultiValuesRandom compares random statements with VALUES and lists of
// row values.
func TestMultiValuesRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *valuesFrom; seed < *valuesFrom+*valuesSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			g := valuesGen{rand.New(rand.NewSource(int64(seed)))}
			var reads, writes []string
			for range 80 {
				reads = append(reads, g.read())
				writes = append(writes, g.write())
			}
			comparePlans(t, flattenSetup+inSetup, reads)
			compareWrites(t, flattenSetup+inSetup, writes, func(s, err, want string) { t.Errorf("%s: %s, want %s", s, err, want) })
		})
	}
}

type valuesGen struct{ *rand.Rand }

func (g valuesGen) pick(s ...string) string { return s[g.Intn(len(s))] }

// The values of rows.
const (
	constant = iota // that a co-routine takes
	anyValue
	columns // columns of t too
)

func (g valuesGen) value(kind int) string {
	switch n := g.Intn(10); {
	case n < 6 || kind == constant:
		return g.pick("1", "2", "3", "-1", "NULL", "'b'", "'B'", "2.5", "1 + 1", "'x' COLLATE nocase", "1 IN (1, 2)", "9 IN (1, 2, 3)", "(1, 2) = (1, 2)", "1 BETWEEN 0 AND 2", "CASE 1 WHEN 1 THEN 2 END", "true")
	case n < 8 && kind == columns:
		return g.pick("a", "b", "c", "a + 1")
	case n < 8:
		return g.pick("1", "3")
	}
	return g.pick("CAST(1 AS TEXT)", "1 IS 1", "1 IS NULL", "(SELECT 1)", "(SELECT max(a) FROM u)", "1 IN (SELECT a FROM u)")
}

func (g valuesGen) kind() int { return anyValue + g.Intn(2) }

// rows makes a list of up to six rows of n values.
func (g valuesGen) rows(n, kind int) string {
	var rows []string
	for range 1 + g.Intn(6) {
		var row []string
		for range n {
			row = append(row, g.value(kind))
		}
		rows = append(rows, "("+strings.Join(row, ", ")+")")
	}
	return strings.Join(rows, ", ")
}

func (g valuesGen) query(n, kind int) string {
	s := "VALUES " + g.rows(n, kind)
	if g.Intn(3) > 0 {
		return s
	}
	op := g.pick(" UNION ALL ", " UNION ALL ", " UNION ", " EXCEPT ", " INTERSECT ")
	table := "SELECT " + []string{"", "a", "a, b", "a, b, a"}[n] + " FROM u"
	switch g.Intn(3) {
	case 0:
		return s + op + table
	case 1:
		s = table
	}
	// On the right, rows that are a UNION ALL are a compound SELECT in FROM.
	return s + op + "VALUES " + g.rows(n, constant)
}

func (g valuesGen) read() string {
	not := g.pick("", "NOT ")
	switch g.Intn(8) {
	case 0, 1:
		return g.query(1+g.Intn(3), anyValue)
	case 2:
		return "SELECT a FROM t WHERE " + g.pick("a", "b", "c") + " IN (" + g.query(1, g.kind()) + ")"
	case 3:
		return "SELECT " + g.pick("a", "b", "c") + " " + not + "IN (" + g.query(1, g.kind()) + "), EXISTS (" + g.query(1, columns) + ") FROM t"
	case 4:
		return "SELECT a, (" + g.query(1, g.kind()) + ") FROM t"
	case 5:
		return "SELECT (a, b) " + not + "IN (" + g.pick("VALUES ", "") + g.rows(2, g.kind()) + ") FROM t"
	}
	return "SELECT a FROM t WHERE (" + g.pick("a, b", "c, b", "b, c", "b, a") + ") IN (" + g.pick("VALUES ", "") + g.rows(2, g.kind()) + ")" + g.pick("", " AND c > 0", " OR a = 2", " ORDER BY b")
}

func (g valuesGen) write() string {
	switch g.Intn(6) {
	case 0, 1:
		return "INSERT INTO e VALUES " + g.rows(2, anyValue)
	case 2:
		return "INSERT INTO " + g.pick("e(y, x) ", "t(c, b) ", "k(n, z) ") + g.query(2, anyValue)
	case 3:
		return "UPDATE t SET " + g.pick("b", "c") + " = (" + g.query(1, columns) + ") WHERE a IN (" + g.query(1, anyValue) + ")"
	case 4:
		return "DELETE FROM e WHERE (x, y) IN (" + g.rows(2, anyValue) + ")"
	}
	return fmt.Sprintf("CREATE VIEW g%d AS ", g.Int31()) + g.query(1+g.Intn(3), anyValue)
}
