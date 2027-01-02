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

// flattenSetup has views on tables whose columns differ in affinity and
// collation, on a view, and those that cannot be read (bad) or not
// flattened (agg).
const flattenSetup = `CREATE TABLE t(a INTEGER PRIMARY KEY, b TEXT COLLATE nocase, c);
	CREATE INDEX tb ON t(b);
	CREATE INDEX tc ON t(c, b);
	CREATE TABLE u(a INT, b REAL, UNIQUE(b));
	CREATE TABLE w(a TEXT UNIQUE, c);
	CREATE TABLE e(x, y);
	INSERT INTO t VALUES (1, 'b', 3), (2, 'B', 1), (3, 'x', NULL), (5, 'a', 'B'), (8, NULL, 2.5);
	INSERT INTO u VALUES (1, 2.5), (2, 1), (NULL, 3), (3, 'x');
	INSERT INTO w VALUES ('B', 1), ('b', 2), ('x ', NULL);
	CREATE VIEW v1 AS SELECT a, b || '' AS b FROM t WHERE c > 0;
	CREATE VIEW v2(p, q) AS SELECT c, a + 1 FROM w ORDER BY c;
	CREATE VIEW v3 AS SELECT q AS a, p COLLATE nocase AS m FROM v2 WHERE p IS NOT NULL;
	CREATE VIEW agg AS SELECT c, count(*) AS n FROM t GROUP BY c;
	CREATE VIEW one AS SELECT 1 AS x;
	CREATE VIEW few(p) AS SELECT a, b FROM t;
	CREATE VIEW bad AS SELECT zz FROM t;
	CREATE VIEW viabad AS SELECT * FROM (SELECT * FROM bad);
	CREATE VIEW gone AS SELECT * FROM (SELECT * FROM nothere);
	CREATE VIEW nested AS SELECT x + 1 AS y FROM (SELECT a AS x FROM t WHERE b > 'a') WHERE x < 5;
	CREATE VIEW c1 AS SELECT * FROM (SELECT * FROM c2);
	CREATE VIEW c2 AS SELECT * FROM c1;`

// TestFlatten compares SELECTs of views and subqueries that sqlite3 merges
// with the query around them.
func TestFlatten(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	stmts := []string{
		"SELECT * FROM v1", "SELECT * FROM v2", "SELECT * FROM v3", "SELECT * FROM nested", "SELECT * FROM main.v1 AS z WHERE z.a = 1",
		"SELECT main.v1.a FROM v1", "SELECT v1.*, b FROM v1", "SELECT count(*) FROM v1", "SELECT count(*), sum(a) FROM v1 GROUP BY b",
		"SELECT max(a) FROM v1", "SELECT b, count(*) FROM v1 GROUP BY b HAVING b > 'a' ORDER BY b DESC", "SELECT DISTINCT b FROM v1 ORDER BY b",
		// A join that is left out: no table is read.
		"SELECT x.column1 FROM (VALUES (1), (2)) AS x LEFT JOIN t ON t.a = x.column1", "SELECT x.column1 FROM (VALUES (1), (2)) AS x LEFT JOIN v1 ON v1.a = x.column1", "SELECT count(*) FROM one",
		// Parentheses and aliases.
		"SELECT * FROM (t)", "SELECT q.a FROM (t AS p) q", "SELECT p.a FROM ((t AS p))", "SELECT * FROM ((SELECT a FROM t))", "SELECT y.a FROM ((SELECT a FROM t) x) y", "SELECT x.a FROM ((SELECT a FROM t) x)",
		// The collation of an expression is not an explicit one.
		"SELECT x FROM (SELECT a COLLATE nocase AS x FROM w) WHERE x = 'b'", "SELECT x FROM (SELECT a COLLATE nocase AS x FROM w) WHERE 'b' = x COLLATE binary",
		"SELECT x FROM (SELECT a COLLATE nocase AS x FROM w) WHERE x || '' = 'b'", "SELECT x FROM (SELECT a || '' COLLATE nocase AS x FROM w) WHERE x IN ('B', 'z')",
		"SELECT x FROM (SELECT b || '' AS x FROM t) ORDER BY x", "SELECT x FROM (SELECT b AS x FROM t) ORDER BY x", "SELECT x FROM (SELECT +b AS x FROM t) WHERE x = 'B'", "SELECT count(DISTINCT x) FROM (SELECT a COLLATE nocase AS x FROM w)",
		"SELECT y FROM (SELECT x || '' AS y FROM (SELECT a COLLATE nocase AS x FROM w)) WHERE y = 'b'",
		"SELECT 1 FROM (SELECT a COLLATE nocase AS x, c FROM w) WHERE c > 0 AND x = 'b'", "SELECT 1 FROM (SELECT a AS x, a COLLATE nocase AS y FROM w) WHERE x = y",
		// Constants.
		"SELECT k FROM (SELECT true AS k FROM t) WHERE k", "SELECT k FROM (SELECT false AS k FROM t) WHERE k", "SELECT k FROM (SELECT true AS k, c FROM t) WHERE k AND c", "SELECT k FROM (SELECT false AS k, c FROM t) WHERE k OR c",
		"SELECT k FROM (SELECT 1 AS k, a FROM t) WHERE k = a", "SELECT k FROM (SELECT 'x' AS k, a FROM t) GROUP BY k", "SELECT k FROM (SELECT 5 AS k, a FROM t) ORDER BY k", "SELECT k IS TRUE FROM (SELECT true AS k FROM t)", "SELECT k FROM (SELECT NULL AS k FROM t) WHERE k IS NULL",
		// WHERE, ORDER BY and LIMIT.
		"SELECT * FROM (SELECT * FROM t WHERE a = 1 OR b = 'x') WHERE c = 3", "SELECT * FROM (SELECT * FROM t) WHERE a = 1 OR b = 'x'", "SELECT a FROM (SELECT a FROM t WHERE a > 1) WHERE a < 5",
		"SELECT a FROM (SELECT a, b FROM t ORDER BY b DESC)", "SELECT a FROM (SELECT a, b FROM t ORDER BY b DESC) LIMIT 2 OFFSET 1", "SELECT a FROM (SELECT a, b FROM t ORDER BY b DESC LIMIT 2)", "SELECT count(*) FROM (SELECT a FROM t ORDER BY b) ORDER BY 1",
		"SELECT max(a) FROM (SELECT a FROM t ORDER BY b) ORDER BY 1", "SELECT a+0 FROM (SELECT a FROM t ORDER BY b)", "SELECT a FROM (SELECT a FROM (SELECT * FROM t ORDER BY b) ORDER BY c)", "SELECT a FROM (SELECT a FROM t LIMIT 2) ORDER BY a DESC", "SELECT a FROM (SELECT a FROM (SELECT a FROM t LIMIT 2))",
		"SELECT DISTINCT a FROM (SELECT b AS a FROM t ORDER BY c)",
		// Row values made of columns.
		"SELECT (a, b) = (1, 'B') FROM (SELECT a, b || '' AS b FROM t)", "SELECT a FROM v1 WHERE (a, b) > (1, 'a')",
		// Those of a co-routine.
		"SELECT * FROM agg", "SELECT a FROM (SELECT DISTINCT a FROM t)", "SELECT a FROM (SELECT 1 AS a)", "SELECT m FROM (SELECT max(a) AS m FROM t)", "SELECT a FROM (SELECT a FROM t LIMIT 2) WHERE a > 1", "SELECT a FROM (SELECT a FROM t LIMIT 2) LIMIT 1", "SELECT a FROM (SELECT a, b FROM t ORDER BY b) GROUP BY a", "SELECT a FROM (SELECT a, b FROM t ORDER BY b LIMIT 2) ORDER BY a", "SELECT a FROM (SELECT a FROM t LIMIT 2 OFFSET 1)",
		"SELECT count(*) FROM (SELECT a FROM t LIMIT 2)", "SELECT DISTINCT a FROM (SELECT a FROM t LIMIT 2)", "SELECT count(*) FROM (SELECT a FROM t ORDER BY b)", "SELECT group_concat(a) FROM (SELECT a FROM t ORDER BY b)", "SELECT group_concat(a) FROM (SELECT a FROM t ORDER BY b) ORDER BY 1", "SELECT a LIKE 'x' FROM (SELECT a FROM t ORDER BY b)",
		"SELECT * FROM (SELECT * FROM (SELECT DISTINCT a FROM t))",
		"INSERT INTO e SELECT * FROM v1", "INSERT INTO e SELECT y, y FROM nested", "INSERT INTO e(y) SELECT a FROM (SELECT a FROM t ORDER BY b)", "INSERT INTO e(x) SELECT count(*) FROM v3",
		"INSERT INTO t SELECT a + 20, b, 1 FROM v1", "INSERT INTO t SELECT * FROM (SELECT a + 40, b, c FROM (SELECT * FROM t))",
	}
	comparePlans(t, flattenSetup, stmts)
	db := sqlitecli.NewDB(t, flattenSetup)
	// The names of the columns.
	diffQueries(t, db, []string{
		"SELECT * FROM v1", "SELECT * FROM v3", "SELECT A + 1, B FROM v1", `SELECT "B", b, x.b FROM (SELECT t."b" FROM t) x`, "SELECT * FROM (SELECT t.b, T.B, 'x', \"c\" FROM t)", "SELECT x.* FROM (SELECT (a), a COLLATE nocase FROM t) x",
		"SELECT * FROM (SELECT a, a, a FROM t)", "SELECT A FROM (SELECT a FROM t)", "SELECT * FROM (SELECT A, a+1, rowid, t.b, c COLLATE nocase FROM t)",
		`SELECT * FROM (SELECT a AS "true" FROM t)`, `SELECT true FROM (SELECT a AS "true" FROM t)`, "SELECT rowid FROM (SELECT rowid FROM t)", "SELECT \"a:1\" FROM (SELECT a, a FROM t)",
	})
}

// TestFlattenErrors compares the errors, in the order sqlite3 finds them.
func TestFlattenErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	stmts := []string{
		"SELECT x.* FROM (SELECT zz FROM t)", "SELECT zz FROM (SELECT yy FROM t)", "SELECT zz FROM (SELECT a FROM nosuch)", "SELECT x.* FROM (SELECT y.* FROM t)", "SELECT zz FROM (SELECT *)",
		"SELECT rowid FROM (SELECT a FROM t)", "SELECT rowid FROM v1", "SELECT t.a FROM (SELECT a FROM t)", "SELECT main.x.a FROM (SELECT a FROM t) x", "SELECT p.a FROM (t AS p) q", "SELECT x.a FROM ((SELECT a FROM t) x) y", `SELECT "zz" FROM (SELECT a FROM t)`,
		"SELECT k FROM (SELECT (1, 2) AS k FROM t)", "SELECT 1 FROM (SELECT (1, 2) AS k FROM t)", "SELECT 1 FROM (SELECT (1, 2) AS k, a FROM t) ORDER BY a COLLATE nosuch", "SELECT k FROM (SELECT (1, 2) AS k, a FROM t) ORDER BY a COLLATE nosuch",
		"SELECT 1 FROM (SELECT a FROM t LIMIT zz)", "SELECT zz FROM (SELECT a FROM t LIMIT yy) LIMIT xx", "SELECT zz FROM (SELECT a FROM t ORDER BY yy)", "SELECT zz FROM (SELECT a FROM t ORDER BY 2)", "SELECT zz FROM (SELECT a FROM t GROUP BY yy)", "SELECT zz FROM (SELECT a FROM t HAVING a)", "SELECT a FROM (SELECT a FROM t WHERE max(a) > 1)",
		"SELECT a FROM (SELECT a COLLATE nosuch AS a FROM t)", "SELECT 1 FROM (SELECT a COLLATE nosuch AS a FROM t)", "SELECT zz FROM (SELECT a COLLATE nosuch AS a FROM t)", "SELECT a FROM (SELECT a FROM t ORDER BY b COLLATE nosuch)", "SELECT a FROM (SELECT a FROM t WHERE b COLLATE nosuch = 'x')", "SELECT 1 FROM (SELECT k AS k FROM (SELECT a COLLATE nosuch AS k FROM t))",
		"SELECT * FROM bad", "SELECT * FROM viabad", "SELECT * FROM gone", "SELECT * FROM few", "SELECT zz FROM few", "SELECT 1 FROM (SELECT p FROM few)", "SELECT zz FROM (SELECT p FROM few)", "SELECT * FROM c1", "SELECT * FROM (SELECT * FROM c2)",
		"INSERT INTO e SELECT a FROM v1", "INSERT INTO e SELECT zz FROM v1", "INSERT INTO e SELECT * FROM few", "INSERT INTO nosuch SELECT zz FROM (SELECT yy FROM t)", "INSERT INTO v1 SELECT * FROM (SELECT a, b FROM t)",
		"SELECT * FROM (SELECT a FROM t", "SELECT * FROM (", "SELECT * FROM ()", "SELECT * FROM (5)", "SELECT * FROM (SELECT a FROM t) AS", "SELECT * FROM (SELECT a FROM t;)", "SELECT * FROM (SELECT a FROM t) 5", "SELECT * FROM (SELECT)", "SELECT * FROM (t", "SELECT * FROM (t x y)", "SELECT * FROM (SELECT a FROM t) x NOT INDEXED", "SELECT * FROM (t) INDEXED BY tb", "SELECT * FROM (t).a", "SELECT * FROM (SELECT a FROM t) WHERE", "SELECT * FROM (SELECT a FROM t))",
		"SELECT " + strings.Repeat("1,", 2000) + "* FROM (SELECT a FROM t)",
		"SELECT -k FROM (SELECT " + strings.Repeat("- ", 990) + "a AS k FROM t)", "SELECT k FROM (SELECT " + strings.Repeat("- ", 998) + "a AS k FROM t)", "SELECT k FROM (SELECT " + strings.Repeat("- ", 999) + "a AS k FROM t)", "SELECT k FROM (SELECT a AS k, c FROM t WHERE " + strings.Repeat("- ", 998) + "c) WHERE k", "SELECT k FROM (SELECT a AS k, c FROM t WHERE " + strings.Repeat("- ", 999) + "c) WHERE k",
	}
	compareWrites(t, flattenSetup, stmts, func(s, err, want string) { t.Errorf("%.300s: %s, want %s", s, err, want) })

	// As deep as the parser's stack goes, and more. EXPLAIN takes an entry.
	db := sqlitecli.NewDB(t, flattenSetup)
	deep := func(s string) {
		for _, s := range []string{s, "EXPLAIN " + s} {
			_, want := sqlitecli.RunErr(t, db, s+";")
			if _, _, err := query(t, db, s); errString(err) != want {
				t.Errorf("%.40s... of %d bytes: err = %v, want %q", s, len(s), err, want)
			}
		}
	}
	for _, inner := range []string{"SELECT * FROM t", "SELECT a FROM t", "SELECT *", "t"} {
		for n := 414; n < 418; n++ {
			deep(strings.Repeat("SELECT * FROM (", n) + inner + strings.Repeat(")", n))
		}
		for n := 1243; n < 1247; n++ {
			deep("SELECT * FROM " + strings.Repeat("(", n) + inner + strings.Repeat(")", n))
		}
	}
}

var (
	flattenFrom  = flag.Int("flfrom", 0, "first seed of TestFlattenRandom")
	flattenSeeds = flag.Int("flseeds", 8, "number of seeds of TestFlattenRandom")
)

// TestFlattenRandom compares random queries of nested subqueries and views.
func TestFlattenRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *flattenFrom; seed < *flattenFrom+*flattenSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			g := flattenGen{Rand: rand.New(rand.NewSource(int64(seed)))}
			var stmts []string
			for range 80 {
				s, _ := g.query(g.Intn(4), true)
				stmts = append(stmts, s)
			}
			comparePlans(t, flattenSetup, stmts)
		})
	}
}

// flattenGen makes random queries of flattenSetup. With in, they have IN with
// a SELECT or a table on the right (inSetup).
type flattenGen struct {
	*rand.Rand
	in       bool // IN with a subquery
	compound bool // compound SELECTs, see subquery, and the views of compoundSetup
	with     bool // some subqueries in FROM are common table expressions
	arm      bool // no ORDER BY or LIMIT, for a part of a compound SELECT
}

func (g flattenGen) pick(s ...string) string { return s[g.Intn(len(s))] }

// expr makes an expression on the columns cols.
func (g flattenGen) expr(cols []string, depth int) string {
	x := func() string { return g.expr(cols, depth-1) }
	k := g.Intn(11)
	if depth == 0 {
		k = g.Intn(4)
	}
	switch k {
	case 0, 1, 2:
		return g.pick(cols...)
	case 3:
		return g.pick("1", "0", "'x'", "2.5", "NULL", "true", "false", "'B'")
	case 4:
		return x() + " + " + x()
	case 5:
		return "(" + x() + " || " + x() + ")"
	case 6, 7:
		return "(" + x() + " COLLATE " + g.pick("nocase", "binary", "rtrim") + ")"
	case 8:
		return "-" + g.pick(cols...)
	case 9:
		return "CASE WHEN " + x() + " THEN " + x() + " ELSE " + x() + " END"
	}
	return "CAST(" + x() + " AS " + g.pick("TEXT", "INT", "REAL", "NUMERIC") + ")"
}

func (g flattenGen) cond(cols []string) string {
	x := func() string { return g.expr(cols, g.Intn(3)) }
	if g.in && g.Intn(3) == 0 {
		return g.pick(cols[0], cols[len(cols)-1], x()) + g.pick(" IN ", " IN ", " NOT IN ") + g.inRight(cols)
	}
	switch g.Intn(12) {
	case 10, 11:
		// A constant that may take the place of the column elsewhere.
		return g.pick(cols...) + g.pick(" = 1", " = 'B'", " = 2.5", " = 2") + " AND " + g.cond(cols)
	case 0:
		return g.cond(cols) + " AND " + g.cond(cols)
	case 1:
		return g.cond(cols) + " OR " + g.cond(cols)
	case 2:
		return x() + " IN (" + x() + ", " + x() + ")"
	case 3:
		return x() + " BETWEEN " + x() + " AND " + x()
	case 4:
		return g.pick(x()+" IS NULL", "NOT "+g.pick(cols...), x()+" IS TRUE", g.pick(cols...), g.pick(cols...)+" LIKE 'B%'")
	}
	return x() + g.pick(" = ", " < ", " > ", " <= ", " >= ", " <> ", " IS ") + x()
}

// query makes a SELECT with depth subqueries inside, and the names of its
// columns.
func (g flattenGen) query(depth int, top bool) (sql string, names []string) {
	arm := g.arm
	g.arm = false
	var with, from string
	var cols []string
	if depth == 0 && !top && g.Intn(8) == 0 {
		from, cols = "(SELECT 1 AS a, 'B' AS b)", []string{"a", "b"}
	} else if depth == 0 {
		tables := [][]string{{"t", "a", "b", "c"}, {"u", "a", "b"}, {"w", "a", "c"}, {"v1", "a", "b"}, {"v2", "p", "q"}, {"v3", "a", "m"}, {"nested", "y"}, {"agg", "c", "n"}}
		if g.compound && g.Intn(4) == 0 {
			tables = [][]string{{"m1", "a", "b"}, {"m2", "p", "q"}, {"m3", "column1", "column2"}, {"m4", "a", "b"}, {"m5", "a", "q"}}
		}
		src := tables[g.Intn(len(tables))]
		from, cols = src[0], src[1:]
	} else {
		from, cols = g.subquery(depth-1, false)
		from = "(" + from + ")"
		if g.with && !arm && g.Intn(4) > 0 {
			with = fmt.Sprintf("WITH q%d AS %s ", depth, from)
			from = fmt.Sprint("q", depth)
		}
		if g.Intn(2) == 0 {
			from += g.pick(" s", " AS s")
			cols = append(slices.Clone(cols), "s."+cols[0])
		}
	}
	oneIn := func(n int) bool { return g.Intn(n) == 0 }
	agg := oneIn(5)
	group := agg && oneIn(2)
	var out []string
	switch {
	case agg:
		out = append(out, strings.ReplaceAll(g.pick("count(*)", "max(%)", "min(%)", "sum(%)", "count(DISTINCT %)"), "%", g.pick(cols...)))
		if oneIn(2) {
			out = append(out, g.pick(cols...))
		}
		for i := range out {
			names = append(names, fmt.Sprint("g", i))
			out[i] += " AS " + names[i]
		}
	case oneIn(7):
		out = []string{"*"}
		names = slices.DeleteFunc(slices.Clone(cols), func(c string) bool { return strings.Contains(c, ".") })
	default:
		for i := range 1 + g.Intn(3) {
			names = append(names, fmt.Sprint(g.pick("a", "b", "k", "m"), i))
			out = append(out, g.expr(cols, g.Intn(3))+" AS "+names[i])
		}
	}
	sql = with + "SELECT "
	if !agg && oneIn(6) {
		sql += "DISTINCT "
	}
	sql += strings.Join(out, ", ") + " FROM " + from
	if oneIn(2) {
		sql += " WHERE " + g.cond(cols)
	}
	if group {
		sql += " GROUP BY " + g.pick(cols...)
		if oneIn(3) {
			sql += " HAVING " + g.cond(cols)
		}
	}
	if arm {
		return sql, names
	}
	if (top && (!agg || group) || oneIn(4)) && oneIn(3) {
		sql += " ORDER BY " + g.pick(cols...) + g.pick("", " DESC", " NULLS LAST", " COLLATE nocase", " + 1")
	}
	if oneIn(5) {
		sql += fmt.Sprintf(" LIMIT %d", g.Intn(4))
	}
	return sql, names
}
