package sqlite3utils_test

import (
	"flag"
	"fmt"
	"math/rand"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

const createViewSetup = "CREATE TABLE t(a, b, c); CREATE INDEX ti ON t(a); INSERT INTO t VALUES (1, 2, 3), (4, 5, 6); CREATE VIEW v AS SELECT a FROM t;"

// TestCreateView makes views and reads them.
func TestCreateView(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	stmts := []string{
		"CREATE VIEW n1 AS SELECT * FROM t", "SELECT * FROM n1", "CREATE VIEW n2 AS SELECT a, b FROM n1 WHERE a > 1 ORDER BY b  ", "SELECT b FROM n2",
		"create view if not exists main . \"n 3\" /* x */ (x, [y z], 'q') as select distinct a, b, 'it''s' FROM main.t /* the end */ ", "SELECT q, \"y z\" FROM \"n 3\"", "CREATE VIEW 'n''4' AS SELECT 1",
		"CREATE VIEW IF NOT EXISTS t AS SELECT 1", "CREATE VIEW IF NOT EXISTS V AS SELECT 1 FROM foo.t", "CREATE VIEW IF NOT EXISTS main.n1 AS SELECT 1", "CREATE TABLE IF NOT EXISTS n1(a)",
		// The SELECT is not looked at until the view is read.
		"CREATE VIEW b1 AS SELECT * FROM nosuch", "SELECT * FROM b1", "CREATE VIEW b2 AS SELECT nosuch, nosuch(1), count(max(a)) FROM t", "SELECT * FROM b2", "CREATE VIEW b3(a, b) AS SELECT 1", "SELECT * FROM b3",
		"CREATE VIEW b4 AS SELECT * FROM b4", "SELECT * FROM b4", "CREATE VIEW b5(a, a) AS SELECT 1, 2", "SELECT * FROM b5", "CREATE VIEW b6 AS SELECT * FROM later", "CREATE TABLE later(x)", "SELECT * FROM b6", "CREATE VIEW b7 AS SELECT a FROM (SELECT * FROM MAIN.t) LIMIT (nosuch)",
		"INSERT INTO n1 VALUES (1, 2, 3)", "CREATE INDEX i ON n1(a)", "UPDATE t SET a = 9 WHERE b = 2", "SELECT * FROM n1 WHERE a = 9",
	}
	mistakes := []string{
		"CREATE VIEW t AS SELECT 1", "CREATE VIEW \"T\" AS SELECT 1 FROM foo.t", "CREATE VIEW n1 AS SELECT 1", "CREATE TABLE n1(a)", "CREATE VIEW ti AS SELECT 1", "CREATE VIEW IF NOT EXISTS TI AS SELECT 1", "CREATE VIEW sqlite_x AS SELECT 1", "CREATE VIEW IF NOT EXISTS sqlite_schema AS SELECT 1",
		"CREATE VIEW foo.x AS SELECT 1", "CREATE VIEW \"f o\".x AS SELECT 1", "CREATE TEMP VIEW main.x AS SELECT 1", "CREATE TEMPORARY VIEW sqlite_x AS SELECT 1", "CREATE TEMP TABLE sqlite_x(a)", "CREATE VIEW temp.sqlite_x AS SELECT 1",
		"CREATE VIEW x AS SELECT a FROM foo.t", "CREATE VIEW \"x\" AS SELECT a FROM temp.t", "CREATE VIEW [x] AS SELECT * FROM (SELECT a FROM (SELECT * FROM \"Foo\".t))",
		"CREATE VIEW x AS SELECT ?", "CREATE VIEW foo.x AS SELECT :a", "CREATE VIEW IF NOT EXISTS t AS SELECT a FROM t WHERE @b", "CREATE VIEW x AS SELECT a FROM t LIMIT $c", "CREATE VIEW x AS SELECT a FROM (SELECT ?1 + ?2 AS a)", "CREATE TEMP VIEW x AS SELECT ?",
		"CREATE VIEW x AS SELECT ?0", "CREATE VIEW x AS SELECT ?32766", "CREATE VIEW x AS SELECT ?32767", "CREATE VIEW x AS SELECT ?99999999999999999999", "CREATE VIEW x AS SELECT ?32766, ?32766, :a", "CREATE VIEW x AS SELECT ?32765, :a, :a, ?1", "CREATE VIEW x AS SELECT ?32766, ?", "CREATE VIEW x AS SELECT ?32766, ? FROM t", "CREATE VIEW sqlite_x AS SELECT ?0", "CREATE VIEW x AS SELECT ?0 FROM foo.t", "CREATE VIEW x AS SELECT a FROM foo.t WHERE ?0", "CREATE VIEW foo.x AS SELECT ?32766, ?", "CREATE VIEW IF NOT EXISTS t AS SELECT ?0",
		"CREATE VIEW x AS SELECT ?0 FROM", "CREATE VIEW x AS SELECT ?0 1", "CREATE VIEW x AS SELECT ?0, ?0 1", "CREATE VIEW x AS SELECT ? FROM", "CREATE VIEW x AS SELECT ? )", "CREATE VIEW sqlite_x AS SELECT 1 )",
		"CREATE VIEW x(a COLLATE nocase) AS SELECT 1", "CREATE VIEW x(b, \"a\" ASC) AS SELECT ? FROM", "CREATE VIEW x(a DESC, b COLLATE x) AS SELECT 1", "CREATE VIEW x(a DESC b) AS SELECT 1", "CREATE VIEW x(a DESC DESC) AS SELECT 1", "CREATE VIEW IF NOT EXISTS t(a DESC) AS SELECT 1",
		"CREATE VIEW x() AS SELECT 1", "CREATE VIEW x(a,) AS SELECT 1", "CREATE VIEW x SELECT 1", "CREATE VIEW x AS INSERT INTO t VALUES (1)", "CREATE VIEW x", "CREATE VIEW x AS", "CREATE VIEW AS SELECT 1", "CREATE UNIQUE VIEW x AS SELECT 1", "CREATE TEMP", "CREATE VIEW", "CREATE VIEW IF NOT x AS SELECT 1", "CREATE VIEW main.main.x AS SELECT 1", "CREATE VIEW x AS SELECT 1 1",
		// A foreign key has the same list of columns.
		"CREATE TABLE x(a REFERENCES t(a ASC))", "CREATE TABLE x(a, FOREIGN KEY(\"a\" COLLATE nocase) REFERENCES t(b DESC))", "CREATE TABLE IF NOT EXISTS t(a REFERENCES t(a, b DESC), zz", "CREATE TABLE x(a REFERENCES t(a, b))",
	}
	// Where the parser's stack ends, and the depth of an expression.
	for n := 2483; n < 2493; n++ {
		mistakes = append(mistakes, "CREATE VIEW x(p) AS SELECT "+strings.Repeat("(", n)+"?"+strings.Repeat(")", n),
			"CREATE VIEW x AS SELECT 1 WHERE "+strings.Repeat("(", n)+"?"+strings.Repeat(")", n))
	}
	deep := strings.Repeat("~", 1000) + "1"
	mistakes = append(mistakes, "CREATE VIEW d1 AS SELECT "+deep[1:], "CREATE VIEW d2 AS SELECT "+deep, "CREATE VIEW t AS SELECT "+deep, "CREATE VIEW t AS SELECT "+deep+" FROM t", "CREATE VIEW d2 AS SELECT "+deep+" FROM foo.t",
		"CREATE VIEW d2 AS SELECT 1 FROM foo.t WHERE "+deep, "CREATE VIEW d2 AS SELECT ?, "+deep, "CREATE VIEW foo.x AS SELECT ?, "+deep)
	noRefusal := func(s, err, want string) { t.Errorf("%.200s: %s", s, err) }
	runs := []struct {
		setup string
		stmts []string
	}{
		{createViewSetup, stmts}, {"PRAGMA page_size = 512; " + createViewSetup, stmts},
		// The first object of a file.
		{"", []string{"CREATE VIEW x AS SELECT 1", "SELECT * FROM x"}},
	}
	for part := range slices.Chunk(mistakes, 30) {
		runs = append(runs, struct {
			setup string
			stmts []string
		}{createViewSetup + "CREATE VIEW n1 AS SELECT 1;", part})
	}
	for i, r := range runs {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			compareWrites(t, r.setup, r.stmts, noRefusal)
		})
	}
}

// TestCreateViewText compares the text kept of a view, which goes on to the
// end without a ";".
func TestCreateViewText(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := readFile(t, sqlitecli.NewDB(t, createViewSetup))
	for _, tail := range []string{"", " ", " -- x  ", " -- x;", " -- x; ", " -- x;;", " /* ; */", " /* ; */ ;", " -- x;\n;", " -- x;\n \f\v\r\t; SELECT 1", ";", "\n;-- y", " /* x"} {
		s := "CREATE VIEW x AS SELECT 1" + tail
		a, b := filepath.Join(t.TempDir(), "a.db"), filepath.Join(t.TempDir(), "b.db")
		writeFile(t, a, setup)
		writeFile(t, b, setup)
		if err := goExec(a, s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
		sqlitecli.Run(t, b, s)
		if string(readFile(t, a)) != string(readFile(t, b)) {
			t.Errorf("%q: the files differ", s)
		}
	}
}

func TestCreateViewRefused(t *testing.T) {
	t.Parallel()
	db := sqlitecli.NewDB(t, createViewSetup)
	for _, c := range []struct{ sql, want string }{
		{"CREATE TEMP VIEW x AS SELECT 1", "TEMP"}, {"CREATE VIEW temp.t AS SELECT 1", "TEMP"}, {"CREATE VIEW x AS VALUES (1)", "simple SELECT"}, {"CREATE VIEW x AS WITH q AS (SELECT 1) SELECT * FROM q", "simple SELECT"},
		{"CREATE VIEW x AS SELECT 1 UNION SELECT 2", ""}, {"CREATE VIEW x AS SELECT * FROM t, t AS u", ""}, {"CREATE VIEW x AS SELECT (SELECT 1)", "subqueries"}, {"SELECT ?0", "bound parameters"},
	} {
		expectRefused(t, db, c.sql, c.want)
	}
}

var (
	viewFrom  = flag.Int("viewfrom", 0, "first seed of TestCreateViewRandom")
	viewSeeds = flag.Int("viewseeds", 8, "number of seeds of TestCreateViewRandom")
)

// TestCreateViewRandom makes random views, many of them with mistakes, and
// compares the errors and the files.
func TestCreateViewRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *viewFrom; seed < *viewFrom+*viewSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			g := &createGen{rand.New(rand.NewSource(int64(seed)))}
			rare := func(n int, s string) string {
				if g.Intn(n) > 0 {
					return ""
				}
				return s
			}
			nRefused, made := 0, 0
			var stmts []string
			for i := range 80 {
				name := g.pick("t", "v", "ti", "sqlite_x", "\"T\"", "[V]")
				if g.Intn(4) > 0 {
					name = fmt.Sprintf("n%d", i)
				}
				toks := []string{"CREATE", rare(9, "TEMP"), "VIEW", g.pick("", "", "IF NOT EXISTS"), rare(4, g.pick("main .", "MAIN .", "foo .")), name, rare(2, g.pick("( p )", "( p , q )", "( [p-q] )")), rare(12, "( p , \"q\" COLLATE nocase )"), "AS", "SELECT"}
				toks = append(append(toks, g.expr(g.Intn(3))...), rare(6, g.pick(", ?", ", ?0", ", :a + 1")))
				toks = append(toks, g.opt(2, g.pick("AS q", "q", "'q'"))...)
				toks = append(toks, g.opt(2, "FROM", g.pick("t", "main . t", "t AS k", "nosuch", "( SELECT * FROM t )", rare(2, g.pick("foo . t", "temp . t", "( SELECT ? FROM foo . t ) AS k"))+" t"))...)
				toks = append(toks, g.opt(4, "LIMIT", g.pick("1", "1", "2 , 3", "?", "?0"))...)
				if g.Intn(4) == 0 {
					toks = g.damage(toks)
				}
				s := strings.Join(toks, " ")
				if strings.Count(s, `"`)%2 == 1 || strings.Count(s, "'")%2 == 1 {
					continue // It would take in the rest of the script of sqlite3.
				}
				stmts = append(stmts, s)
			}
			compareWrites(t, createViewSetup, stmts, func(s, err, want string) {
				nRefused++
				if want != "" {
					t.Logf("known: %s\n %s, want %q", s, err, want)
				}
			})
			db := sqlitecli.NewDB(t, createViewSetup)
			for _, s := range stmts {
				if goExec(db, s) == nil {
					made++
				}
			}
			t.Logf("%d of %d refused, %d made or there", nRefused, len(stmts), made)
		})
	}
}
