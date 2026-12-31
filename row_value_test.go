package sqlite3utils_test

import (
	"flag"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

const rowValueSetup = "CREATE TABLE t(a INT, b, c TEXT COLLATE nocase, d REAL); " +
	"INSERT INTO t VALUES(1, 2, 'x', 1.5), (3, 1, 'Y', 3), (3, NULL, '3', 3), (NULL, 2, NULL, 2), (5, '5', 'X', NULL), (2, x'32', '2', 2);" +
	"CREATE TABLE u(x, y); INSERT INTO u VALUES(1, 2);"

// TestRowValues compares row values in each place of a statement that takes
// one, but for SET.
func TestRowValues(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	comparePlans(t, rowValueSetup, []string{
		"SELECT (a, b) < (3, 2), (a, b) <= (3, 1), (a, b) > (3, 1), (a, b) >= (3, 1) FROM t", "SELECT (a, b, c) >= (1, 2, 'x'), (a, b, c) < (3, 1, 'y') FROM t",
		"SELECT (a, b) = (3, 2), (a, b) <> (3, 2), (a, b) IS (3, NULL), (a, b) IS NOT (3, NULL) FROM t", "SELECT (NULL, 1) = (NULL, 2), (NULL, 2) IS (NULL, 2), (NULL, 1) < (NULL, 2), (1, NULL) < (1, 2), (1, NULL) < (2, 2)",
		// Affinities and collations are of each pair of elements.
		"SELECT (a, c) = ('1', 'X'), (c, a) = ('X', '1'), ('1', 2) = (1, 2), (c, d) > (a, b) FROM t", "SELECT (c COLLATE binary, b) = ('X', '5'), ('X', c) < (c, 'X' COLLATE binary) FROM t", "SELECT ((1, 2) = (1, 2)) COLLATE nosuch, ((1, 2)) = (((1, 2)))",
		"SELECT (a, b) BETWEEN (1, 2) AND (3, 4), (a, b) NOT BETWEEN (b, a) AND (3, 4) FROM t", "SELECT (c, a) BETWEEN ('x', 1) AND ('Y', a), (1, 2) BETWEEN (1, 1) AND (1, 3) FROM t",
		"SELECT CASE (a, b) WHEN (1, 2) THEN 'x' WHEN (3, b) THEN 'y' ELSE 'z' END FROM t", "SELECT CASE (1, a) WHEN (1, 1) THEN 1 WHEN (1, b) THEN 2 END, CASE (1, 2) WHEN (1, 2) THEN 3 END FROM t",
		"SELECT CASE WHEN (a, b) < (1, 3) THEN 'x' WHEN NOT (a, b) < (3, 2) THEN 'y' WHEN (a, b) IS (NULL, 2) THEN 'z' END FROM t", "SELECT CASE WHEN (1, 2) < (3, 4) AND ((a, b) > (2, 2) OR b) THEN 1 END FROM t", "SELECT CASE WHEN (a, b) BETWEEN (1, 1) AND (3, 1) THEN 1 END FROM t",
		"SELECT ((a, b) < (3, 2)) IS TRUE, ((a, b) < (3, 2)) IS NOT FALSE, (a, b) < (3, 2) IS NULL FROM t", "SELECT (a, b) < (3, 2) AND a, a OR (a, b) < (3, 2), -((a, b) < (3, 2)) FROM t", "SELECT ((a, b) < (3, 2), 1) = (1, 1) FROM t",
		"SELECT DISTINCT (a, b) < (3, 2) FROM t", "SELECT a FROM t ORDER BY (a, b) < (2, 3), a", "SELECT a FROM t ORDER BY (1, 2) = (1, 2)", "SELECT a FROM t LIMIT (1, 2) < (3, 4) OFFSET (1, 2) <> (1, 2)",
		"SELECT (count(*), sum(a)) = (6, 14), (max(a), 1) > (3, 1) FROM t", "SELECT (a, b) < (3, 2), count(*) FROM t GROUP BY (a, b) < (3, 2)", "SELECT (a, 1) = (3, 1), count(*) FROM t GROUP BY 1 ORDER BY 1 DESC", "SELECT a FROM t GROUP BY a HAVING (count(*), 1) > (1, 1)", "SELECT sum((a, b) < (3, 2)) FROM t",
		"SELECT (1, 2) IN (), (a, b) NOT IN () FROM t",
		"INSERT INTO u VALUES((1, 2) < (3, 4), (1, 2) IS NOT (3, 4))", "INSERT INTO u VALUES(1, 2), ((1, 2) >= (1, 2), 3)", "INSERT INTO u SELECT (a, b) = (1, 2), a FROM t", "UPDATE t SET a = (b, 1) < (2, 3), b = CASE (a, b) WHEN (1, 2) THEN 7 ELSE 8 END",
		"SELECT a FROM t WHERE (a, b) < (3, 2)", "SELECT a FROM t WHERE a = 1 OR (b = 2 AND NOT (a, b) < (3, 2))", "SELECT (a, b) < (3, 2) AS x FROM t WHERE x", "SELECT a FROM t WHERE CASE WHEN (a, b) < (3, 2) THEN 1 END", "SELECT a FROM t WHERE (1, 2) = (1, 2)", "SELECT a FROM t WHERE (1, 2) > (1, 2)",
		"SELECT a FROM t GROUP BY a HAVING (a, 1) < (2, 3)", "SELECT a FROM t GROUP BY a HAVING (a, count(*)) = (3, 2)", "SELECT a FROM t WHERE a = 3 AND (a, b) = (3, 1)", "SELECT a FROM t WHERE a = 3 AND (3, 0) < (a, b)",
		"UPDATE t SET a = 1 WHERE (a, b) = (3, 1)", "DELETE FROM t WHERE (a, b) > (3, 2)",
		"CREATE TABLE v(a DEFAULT ((1, 2) < (3, 4)), b)",
	})
}

// TestRowValueErrors compares the errors of row values, and which is
// reported first.
func TestRowValueErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, rowValueSetup)
	conn := openConn(t, db)
	stmts := []string{
		// In name resolution, before the names inside.
		"SELECT (a, b) = 1 FROM t", "SELECT 1 = (1, 2)", "SELECT (nosuch, b) = (1, 2, 3) FROM t", "SELECT (nosuch, b) = (1, 2) FROM t", "SELECT (nosuch, b) IS 1 FROM t", "SELECT (nosuch, 1) IS TRUE", "SELECT (1, 2) IS TRUE", "SELECT 1 = (1, 2), nosuch",
		"SELECT (nosuch, b) BETWEEN 1 AND (1, 2) FROM t", "SELECT (nosuch, b) BETWEEN (1, 2) AND 1 FROM t", "SELECT 1 BETWEEN 1 AND (1, 2)", "SELECT (a, b) AS x FROM t WHERE x = 1", "SELECT (a, b) AS x FROM t WHERE nosuch AND x", "SELECT (a, b) COLLATE nocase = (1, 2) FROM t", "SELECT ((1, 2), 3) = ((1, 2), 3)", "SELECT (a, b) AS x FROM t WHERE x AND nosuch",
		// While coding.
		"SELECT (a, b) FROM t", "SELECT (1, 2)", "SELECT +(a, b), -(a, b), NOT (a, b) FROM t", "SELECT (a, b) IS NULL FROM t", "SELECT abs((1, 2))", "SELECT count((1, 2)) FROM t", "SELECT CAST((a, b) AS int) FROM t", "SELECT (a, b) AND 1 FROM t", "SELECT (a, b) LIKE 'x' FROM t",
		"SELECT CASE (nosuch, b) WHEN 1 THEN 2 END FROM t", "SELECT CASE (a, b) WHEN 1 THEN 2 END FROM t", "SELECT CASE a WHEN (1, 2) THEN 2 END FROM t", "SELECT CASE WHEN (1, 2) THEN 2 END", "SELECT CASE WHEN a THEN (1, 2) END FROM t", "SELECT a FROM t GROUP BY (a, b)", "SELECT a FROM t ORDER BY (a, b)", "SELECT (a, b) AS x FROM t ORDER BY x", "SELECT a FROM t LIMIT (1, 2)",
		"INSERT INTO u VALUES((1, 2), 3)", "INSERT INTO u VALUES(1, 2), ((1, 2) = (1, 2, 3), 2)", "UPDATE t SET a = (1, 2)", "UPDATE t SET a = (1, 2) = (1, 2, 3)", "SELECT (a, c COLLATE nosuch) = (1, 'x') FROM t", "SELECT (a, c COLLATE nosuch) = (1, 'x'), CASE (a, b) WHEN 1 THEN 2 END FROM t", "SELECT max((a, b COLLATE nosuch)) FROM t",
		// The errors of what is refused come before the refusal.
		"SELECT a FROM t WHERE (a, b) = 1", "SELECT a FROM t WHERE (a, b)", "SELECT a FROM t WHERE (a, b) < (3, 2) AND nosuch", "SELECT a FROM t WHERE (a, b COLLATE nosuch) < (3, 2)", "DELETE FROM t WHERE (a, b) < (3, 2) AND (a, b)", "SELECT a FROM t WHERE ((1, 2), b) = (3, 4)", "SELECT a FROM t WHERE (a, 3) IS (b COLLATE nosuch, (1, 2))", "SELECT a FROM t WHERE ((a, 2), b) < (3, 4)",
		"SELECT (1, 2) IN (1)", "SELECT (1, 2) NOT IN ((1, 2, 3))", "SELECT (1, 2) IN ((1, 2), 3)", "SELECT 1 IN ((1, 2))", "SELECT 1 IN ((1, 2), 3)", "SELECT (a, b) IN ((1, 2)), nosuch FROM t", "SELECT (a, b) IN ((1, (2, 3))) FROM t", "SELECT (a, b COLLATE nosuch) IN ((1, 2), (3, 4)) FROM t", "SELECT (1, (2, 3)) IN ((1, 2))",
		"SELECT (1, 2", "SELECT (1,)", "SELECT (1,, 2)", "SELECT (1, 2 3)",
		// The elements do not add to the height of the expression.
		"SELECT (1, " + strings.Repeat("-~", 501) + "1)", "SELECT " + strings.Repeat("(", 1100) + "1" + strings.Repeat(", 1)", 1100),
	}
	// The depth of the parser's stack, around its limit.
	for n := range 9 {
		open := strings.Repeat("(", n%3) + strings.Repeat("(1, ", 831+n/3)
		stmts = append(stmts, "SELECT "+open+"2"+strings.Repeat(")", 831+n/3+n%3), "SELECT "+open+")", "SELECT "+open+"2, )")
	}
	for _, s := range stmts {
		_, msgs := sqlitecli.RunBoth(t, db, cliPrelude+s+";\n")
		want := strings.Join(msgs, "\n")
		_, _, err := queryConn(conn, s+";")
		if got := errString(err); got != want || want == "" {
			t.Errorf("%.80s: err = %q, want %q", s, got, want)
		}
	}
	for _, c := range []struct{ sql, want string }{
		{"SELECT (a, b) IN ((1, 2), (3, 4)) FROM t", "row values in IN"}, {"SELECT CASE WHEN (a, b) IN ((1, 2)) THEN 1 END FROM t", "row values in IN"}, {"SELECT a FROM t WHERE (a, b) IN ((1, 2), (3, 4))", "row values in IN"}, {"DELETE FROM t WHERE a = 1 AND (a, b) IN ((1, 2))", "row values in IN"},
	} {
		expectRefused(t, db, c.sql, c.want)
	}
}

// rowValueGen writes random expressions with row values.
type rowValueGen struct{ *rand.Rand }

func (g rowValueGen) pick(s ...string) string { return s[g.Intn(len(s))] }

func (g rowValueGen) vector(n, depth int) string {
	s := make([]string, n)
	for i := range s {
		s[i] = g.scalar(depth)
	}
	return "(" + strings.Join(s, ", ") + ")"
}

func (g rowValueGen) scalar(depth int) string {
	if depth <= 0 || g.Intn(3) == 0 {
		return g.pick("a", "b", "c", "d", "rowid", "1", "2", "3", "NULL", "'x'", "'3'", "2.0", "x'32'", "+a", "b + 1", "-1", "c COLLATE binary", "b COLLATE nocase", "CAST(b AS TEXT)", "'X' COLLATE rtrim", "TRUE")
	}
	depth--
	n := 2 + g.Intn(2)
	cmp := func() string {
		return fmt.Sprintf("%s %s %s", g.vector(n, depth), g.pick("=", "<>", "<", "<=", ">", ">=", "IS", "IS NOT"), g.vector(n, depth))
	}
	switch g.Intn(8) {
	case 0:
		return fmt.Sprintf("(%s %sBETWEEN %s AND %s)", g.vector(n, depth), g.pick("", "NOT "), g.vector(n, depth), g.vector(n, depth))
	case 1:
		return fmt.Sprintf("CASE %s WHEN %s THEN %s WHEN %s THEN %s %sEND", g.vector(n, depth), g.vector(n, depth), g.scalar(depth), g.vector(n, depth), g.scalar(depth), g.pick("", "ELSE 7 "))
	case 2:
		return fmt.Sprintf("CASE WHEN %s THEN %s WHEN %s %s %s THEN 8 END", cmp(), g.scalar(depth), cmp(), g.pick("AND", "OR"), g.scalar(depth))
	case 3:
		return fmt.Sprintf("(%s %s %s)", cmp(), g.pick("AND", "OR"), g.scalar(depth))
	case 4:
		return fmt.Sprintf("((%s) %s)", cmp(), g.pick("IS NULL", "IS TRUE", "IS NOT FALSE", "NOTNULL", "+ 1", "COLLATE nocase"))
	case 5:
		return fmt.Sprintf("(NOT %s)", cmp())
	}
	return "(" + cmp() + ")"
}

var (
	rowValueFrom  = flag.Int("rvfrom", 0, "first seed of TestRowValuesRandom")
	rowValueSeeds = flag.Int("rvseeds", 8, "number of seeds of TestRowValuesRandom")
)

// TestRowValuesRandom compares random expressions with row values.
func TestRowValuesRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *rowValueFrom; seed < *rowValueFrom+*rowValueSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			g := rowValueGen{rand.New(rand.NewSource(int64(seed)))}
			var stmts []string
			for range 60 {
				x := g.scalar(1 + g.Intn(3))
				for !strings.Contains(x, ",") { // no row value, or a number ORDER BY takes for a column
					x = g.scalar(1 + g.Intn(3))
				}
				stmts = append(stmts, g.pick("SELECT "+x+" FROM t", "SELECT "+x+", "+g.scalar(2)+" FROM t", "SELECT a FROM t ORDER BY "+x+", rowid", "SELECT "+x+", count(*) FROM t GROUP BY 1", "SELECT max(a), sum("+x+") FROM t", "INSERT INTO u SELECT "+x+", a FROM t", "UPDATE t SET b = "+x+" WHERE a = 2"))
			}
			comparePlans(t, rowValueSetup, stmts)
		})
	}
}
