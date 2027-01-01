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

// TestRowValues compares lists of values in each place of a statement that takes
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
		{"SELECT (a, b) IN ((1, 2), (3, 4)) FROM t", "a list of row values in IN"}, {"SELECT a FROM t WHERE (a, b) IN ((1, 2), (3, 4))", "a list of row values in IN"}, {"DELETE FROM t WHERE a = 1 AND (a, b) NOT IN ((1, 2), (3, 4))", "a list of row values in IN"},
	} {
		expectRefused(t, db, c.sql, c.want)
	}
}

// rowValueIndexed is a copy of the table t of rowValueSetup with indexes.
const rowValueIndexed = "CREATE TABLE ti(k INTEGER PRIMARY KEY, a INT, b, c TEXT COLLATE nocase, d REAL); INSERT INTO ti SELECT rowid, a, b, c, d FROM t;" +
	"CREATE INDEX i1 ON ti(a, b, c); CREATE INDEX i2 ON ti(b DESC, a DESC); CREATE INDEX i3 ON ti(c, d); INSERT INTO u VALUES(3, 1); CREATE TABLE r(x, y);"

// TestRowValueSubqueries compares subqueries in the place of row values.
func TestRowValueSubqueries(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	// The values, and the operators with each.
	subs := []string{"(SELECT x, y FROM u)", "(SELECT * FROM u ORDER BY x DESC)", "(SELECT y, x FROM u WHERE x > ti.a)", "(SELECT 3, NULL)", "(SELECT 1, 2 WHERE 0)", "(SELECT x COLLATE nocase, y || '' FROM u)"}
	var stmts []string
	for i, left := range []string{"(a, b)", "(b, a)", "(k, a)", "(c, d)", "(a, 1)"} {
		for j, op := range []string{"=", "IS", "<", "<=", ">", ">=", "<>", "IS NOT"} {
			s := subs[(i+j)%len(subs)]
			stmts = append(stmts, fmt.Sprintf("SELECT %s %s %s FROM ti", left, op, s), fmt.Sprintf("SELECT * FROM ti WHERE %s %s %s", left, op, s), fmt.Sprintf("SELECT * FROM ti WHERE %s %s %s", subs[(i+j+3)%len(subs)], op, left))
		}
	}
	comparePlans(t, rowValueSetup+rowValueIndexed, append(stmts,
		// The collation of a column of the subquery counts in BETWEEN and CASE only.
		"SELECT ('x', 1) = (SELECT c, 1 FROM t LIMIT 1 OFFSET 4), (SELECT c, 1 FROM t LIMIT 1 OFFSET 4) BETWEEN ('x', 1) AND ('x', 1), CASE (SELECT c, 1 FROM t LIMIT 1 OFFSET 4) WHEN ('x', 1) THEN 'y' END",
		"SELECT (SELECT 1, 2) = (SELECT 1, 2), (SELECT 1, 2) < (SELECT 1, 3), (SELECT * FROM u) = (SELECT * FROM u)", "SELECT a FROM ti WHERE (SELECT 1, 2) = (SELECT 1, 2)", "SELECT (1, 2, 3) > (SELECT *, 2 FROM u), (1, 2) = ((SELECT 1, 2))",
		"SELECT a, b FROM ti WHERE (a, b) BETWEEN (SELECT 1, 2) AND (SELECT 3, 4)", "SELECT a, b FROM ti WHERE a = 3 AND (b, c) > (SELECT 0, 'a')", "SELECT a, b FROM ti WHERE a = 3 AND (b, c) > (SELECT 1, 'a') ORDER BY b DESC", "SELECT k FROM ti WHERE (k, a) > (SELECT 2, 2) AND (k, a) < (SELECT 5, 9) ORDER BY k DESC",
		"SELECT k FROM ti WHERE (a, b) = (SELECT 3, 1) OR (b, c) < (SELECT 2, 'y')", "SELECT k FROM ti WHERE (a, b) = (SELECT x, y FROM u WHERE x = ti.k + 1)", "SELECT k FROM ti WHERE (a = 3 OR b = 2) AND (a, b) = (SELECT a, b)", "SELECT count(*), max(a) FROM ti WHERE (a, b) >= (SELECT 2, 0)",
		"SELECT b, (max(a), b) = (SELECT 3, 1) FROM t GROUP BY b", "SELECT a FROM t GROUP BY a HAVING (a, count(*)) = (SELECT 3, 2)", "SELECT p FROM (SELECT a AS p, b AS q FROM ti) WHERE (p, q) = (SELECT 3, 1)", "SELECT (SELECT x FROM u WHERE (x, y) = (SELECT t.a, t.b)) FROM t",
		"INSERT INTO u SELECT (a, b) = (SELECT 1, 2), a FROM t", "DELETE FROM ti WHERE (a, b) = (SELECT 3, 1)", "UPDATE ti SET c = 'q' WHERE (b, a) > (SELECT 1, 1)",
	))

	compareWrites(t, rowValueSetup+rowValueIndexed, []string{
		"UPDATE t SET (a, b) = (SELECT x, y FROM u)", "UPDATE t SET (b, a) = (SELECT a, b)", "UPDATE t SET (a, b) = (SELECT x, y FROM u WHERE x = t.a)", "UPDATE t SET (a) = (SELECT 7)", "UPDATE t SET (a, b) = (SELECT 1, 2), (c, d) = (SELECT a, b), b = (SELECT max(a) FROM t)", "UPDATE t SET (a, b, a) = (SELECT 1, 2, 3)", "UPDATE t SET (a, b) = ((SELECT 5, 6)) WHERE rowid = 2",
		"UPDATE ti SET (k, a) = (SELECT k + 10, b)", "UPDATE ti SET (a, k) = (SELECT 1, 99) WHERE k = 11", "UPDATE ti SET (a, b) = (SELECT a + 1, a FROM t WHERE t.a = ti.a) WHERE (a, b) > (SELECT 1, 1)", "UPDATE ti SET (k, a) = (SELECT 'x', 1)", "UPDATE t SET (a, b) = (SELECT * FROM u)",
		// The number of columns is known after the names.
		"UPDATE t SET (a, b) = (SELECT 1)", "UPDATE t SET (a) = (SELECT 1, 2)", "UPDATE t SET (a) = (SELECT * FROM u)", "UPDATE t SET (a, b) = (SELECT 1), c = zz", "UPDATE t SET (a, zz) = (SELECT 1)", "UPDATE t SET (zz, a) = (SELECT yy, 1)", "UPDATE t SET (a, b) = (SELECT 1 FROM nosuch), c = zz", "UPDATE t SET (a, b) = (SELECT 1, 2), (c) = (1, 2)", "UPDATE t SET (a, b) = (SELECT 1, 2) + 1",
		// A subquery with an error counts as one value.
		"UPDATE t SET (a, b) = (SELECT x COLLATE nosuch = 1, 2 FROM u)", "UPDATE t SET (a) = (SELECT x COLLATE nosuch = 1 FROM u)", "UPDATE t SET c = (SELECT x COLLATE nosuch = 1 FROM u), (a, b) = (SELECT 1, 2)", "UPDATE t SET (a, b) = (SELECT (1, 2), 2)", "DELETE FROM ti WHERE (a, b) = (SELECT (1, 2), 2)", "DELETE FROM ti WHERE (a, b) > (SELECT (1, 2), 2)",
		"DELETE FROM t WHERE (a, b) = (SELECT 1)", "DELETE FROM t WHERE (a, b, c) = (SELECT *, 1, 2 FROM u)", "DELETE FROM ti WHERE a > (SELECT * FROM u)", "DELETE FROM ti WHERE k > (SELECT * FROM u)", "DELETE FROM ti WHERE k < (SELECT * FROM u)", "DELETE FROM ti WHERE a = (SELECT * FROM u)", "DELETE FROM ti WHERE (a, b) = (SELECT x, y COLLATE nosuch FROM u)", "DELETE FROM t WHERE CASE (a, b) WHEN (SELECT 1) THEN 1 END", "DELETE FROM t WHERE (SELECT * FROM u) = (SELECT * FROM t)",
	}, func(s, err, want string) { t.Errorf("%s: %s, want %s", s, err, want) })
}

// rowValueIN has tables whose indexes an IN of row values can use as they are.
const rowValueIN = "CREATE TABLE un(x INT, y INT NOT NULL, z TEXT, UNIQUE(y, x)); INSERT INTO un VALUES(3, 1, 'y'), (1, 2, 'X'), (5, 5, 'q'), (NULL, 7, 'n'), (NULL, 4, 'X');" +
	"CREATE TABLE ud(x INT NOT NULL, y INT NOT NULL); CREATE UNIQUE INDEX udi ON ud(x DESC, y); INSERT INTO ud VALUES(3, 1), (5, 5);" +
	"CREATE TABLE tn(k INTEGER PRIMARY KEY, a INT, b INT, c TEXT COLLATE nocase); CREATE INDEX n1 ON tn(b DESC, a, c); CREATE INDEX n2 ON tn(c, a, a);" +
	"INSERT INTO tn VALUES(1, 1, 2, 'x'), (2, 3, 1, 'Y'), (3, 3, NULL, '3'), (4, NULL, 2, NULL), (5, 5, 5, 'X'), (6, 2, 7, '2'), (7, 3, 1, 'z');" +
	"CREATE TABLE tk(k INTEGER PRIMARY KEY, b INT); CREATE INDEX tkb ON tk(b, k); INSERT INTO tk VALUES(1, 1), (2, 1), (3, 1), (5, 5);"

// TestRowValueIN compares IN with row values.
func TestRowValueIN(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	rights := []string{"(SELECT x, y FROM u)", "ud", "(SELECT x, y FROM un)", "(SELECT y, x FROM ud)", "(SELECT x, y FROM un WHERE y > tn.a)", "((3, 1))", "((tn.a, 2))", "(SELECT x, max(y) FROM u GROUP BY x)", "(SELECT x, count(*) FROM u GROUP BY x)", "(SELECT DISTINCT x, y FROM u ORDER BY 2 LIMIT 2)", "(SELECT rowid, x FROM un)", "(SELECT 1, 2 WHERE 0)"}
	tails := []string{"", " AND c = 'y'", " OR k = 1", " ORDER BY a", " ORDER BY b DESC, a", " ORDER BY k DESC", " AND (b, a) IN ud", " AND b IN (1, 2)"}
	var stmts []string
	for i, left := range []string{"(a, b)", "(b, a)", "(k, a)", "(a, a)", "(b, a + 0)", "(3, 1)", "(SELECT x, y FROM ud)"} {
		for j, right := range rights {
			if strings.HasPrefix(left, "(SELECT") && strings.HasPrefix(right, "((") {
				continue // an error
			}
			in := []string{" IN ", " NOT IN "}[(i+j)%2]
			stmts = append(stmts, "SELECT "+left+in+right+" FROM tn", "SELECT * FROM tn WHERE "+left+" IN "+right+tails[(i+j)%len(tails)], "SELECT * FROM tn WHERE "+left+in+right+tails[(i+3*j+1)%len(tails)])
		}
	}
	// The elements an index has, in its order, with the order of the SELECT.
	for i, left := range []string{"(a, b, c)", "(c, b, a)", "(c, a, b)", "(k + 0, a, c)", "(k, a, c)", "(b, c, a)"} {
		for j, right := range []string{"(SELECT x, y, z FROM un)", "(SELECT y, x, z FROM un GROUP BY 3, 1, 2)", "(SELECT x, y, z FROM un ORDER BY 3, 2 LIMIT 2)", "(SELECT a, b, c FROM tn)", "((3, 1, 'y'))"} {
			stmts = append(stmts, "SELECT * FROM tn WHERE "+left+" IN "+right+tails[(i+j)%len(tails)])
		}
	}
	comparePlans(t, rowValueSetup+rowValueIN, append(stmts,
		// Affinities and collations.
		"SELECT * FROM tn WHERE (c, a) IN (SELECT z, x FROM un)", "SELECT (c, a) IN (SELECT z, x FROM un), (c COLLATE binary, a) IN (SELECT z, x FROM un) FROM tn", "SELECT ('3', '1') IN ud, ('3', '1') IN ((3, 1)), (c, a) IN (SELECT 'X', '5') FROM tn",
		// The same IN for two columns of an index, the rowid and its alias.
		"SELECT k FROM tk WHERE k IN (1, 2, 5) AND b = 1", "SELECT k FROM tk WHERE k IN (SELECT x FROM ud) AND b = 1", "SELECT k FROM tk WHERE k IN (1, 2, 5) AND b IS 1 AND k IS NULL", "SELECT k FROM tk WHERE (k, b) IN (SELECT x, y FROM ud)", "SELECT k FROM tk WHERE (k, rowid) IN (SELECT x, y FROM ud) AND b = 1", "SELECT k, b FROM tk WHERE k IN (1, 2) AND b IN (1, 2) ORDER BY b, k",
		// min() and max() of a column that the IN fixes.
		"SELECT min(a) FROM tn WHERE (a, c) IN (SELECT x, z FROM un)", "SELECT max(a) FROM tn WHERE (c, a) IN (SELECT z, x FROM un)", "SELECT min(b) FROM tn WHERE (a, b) IN u", "SELECT max(a) FROM tn WHERE (a, b) IN u", "SELECT max(b) FROM tn WHERE (b, a) IN ud", "SELECT min(c) FROM tn WHERE (a, b) IN u",
		// NULL, for which each row is looked at.
		"SELECT k, (a, k) IN (SELECT x, y FROM un), (a + 1, c) IN (SELECT x, z FROM un), (k, a) IN (SELECT y, x FROM un) FROM tn",
		"SELECT (a, b) IN (SELECT NULL, 1), (a, b) IN (SELECT 1, NULL), (NULL, 9) IN u, (9, NULL) IN (SELECT x, y FROM un), (NULL, NULL) IN (SELECT 1, 1 WHERE 0) FROM tn", "SELECT k FROM tn WHERE ((a, b) IN u) IS NULL", "SELECT CASE WHEN (a, b) IN ud THEN 1 WHEN (a, b) NOT IN u THEN 2 END FROM tn",
		"SELECT max(a), (max(a), 5) IN ud FROM tn", "SELECT a FROM tn GROUP BY a HAVING (a, count(*)) IN ((3, 3))", "SELECT count(*), max(b) FROM tn WHERE (a, b) IN u", "SELECT max(k) FROM tn WHERE (k, a) IN (SELECT x, x FROM ud)", "SELECT p FROM (SELECT DISTINCT a AS p, b AS q FROM tn) WHERE (p, q) IN u",
		"SELECT k FROM tn WHERE ((a, b) IN u AND k < 4) OR c = 'z'", "SELECT k FROM tn WHERE (k = 1 OR b = 1) AND (a, b) IN u",
		"DELETE FROM tn WHERE (b, a) IN (SELECT b, a FROM tn WHERE k = 2)", "UPDATE tn SET a = a + 1 WHERE (a, b) IN u", "INSERT INTO ud SELECT ((a, b) IN u) IS NULL, k FROM tn",
	))

	compareWrites(t, rowValueSetup+rowValueIN, []string{
		"DELETE FROM tn WHERE (a, b) IN (SELECT x FROM u)", "DELETE FROM tn WHERE (a, b) IN un", "DELETE FROM tn WHERE (a, zz) IN ((yy, 1))", "DELETE FROM tn WHERE (a, zz) IN ((1, 1))", "DELETE FROM tn WHERE (a, b) IN ((1, (2, 3)))", "DELETE FROM tn WHERE (a, (b, c)) IN ((1, 2))", "DELETE FROM tn WHERE (a, b COLLATE nosuch) IN ((1, 2))", "DELETE FROM tn WHERE (SELECT 1, 2) IN (1, 2)",
		// sqlite3 makes a list of row values a subquery.
		"CREATE TABLE q(a, b, CHECK ((a, b) IN ((1, 2), (3, 4))))", "CREATE TABLE q(a, b, CHECK ((zz, b) IN ((1, 2))))", "CREATE INDEX q ON tn(((a, b) IN ((1, 2), (3, 4))))", "CREATE INDEX q ON tn(a) WHERE (a, b) IN ((1, 2))", "CREATE TABLE q(a DEFAULT ((1, 2) IN ((1, 2), (3, 4))))", "CREATE TABLE q(a DEFAULT ((1, 2) IN ((1, 2))))",
		"CREATE VIEW q AS SELECT (a, b) IN ((1, 2)) AS x FROM tn", "INSERT INTO u SELECT x, 1 FROM q",
	}, func(s, err, want string) { t.Errorf("%s: %s, want %s", s, err, want) })
}

// rowValueGen writes random expressions with row values.
type rowValueGen struct{ *rand.Rand }

func (g rowValueGen) pick(s ...string) string { return s[g.Intn(len(s))] }

func (g rowValueGen) vector(n, depth int) string {
	s := make([]string, n)
	for i := range s {
		s[i] = g.scalar(depth)
	}
	list := strings.Join(s, ", ")
	if g.Intn(4) == 0 {
		return "(SELECT " + list + g.pick("", " FROM u", " FROM u WHERE x = a", " FROM t ORDER BY a DESC", " FROM (SELECT 1 AS a, x AS b, y AS c, 2 AS d, 3 AS rowid FROM u)", " WHERE 0") + ")"
	}
	return "(" + list + ")"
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
	switch g.Intn(9) {
	case 8:
		left, in := g.vector(2, depth), g.pick("IN", "NOT IN")
		if !strings.HasPrefix(left, "(SELECT") && g.Intn(4) == 0 {
			return fmt.Sprintf("(%s %s (%s))", left, in, g.vector(2, depth))
		}
		return fmt.Sprintf("(%s %s %s)", left, in, g.pick("u", "un2", "(SELECT x, y FROM un)", "(SELECT a, b FROM ti)", "(SELECT b, a FROM ti)", "(SELECT c, max(a) FROM t GROUP BY b)"))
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

// TestRowValueSet assigns row values to lists of columns.
func TestRowValueSet(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	const setup = "CREATE TABLE t(a, b, c TEXT); CREATE INDEX ti ON t(a, b); INSERT INTO t VALUES(1, 2, 3), (4, 5, 6), (7, 8, 9);" +
		"CREATE TABLE r(i INTEGER PRIMARY KEY, x UNIQUE, y); INSERT INTO r VALUES(1, 2, 3), (2, 13, 4); CREATE TABLE u(a, b);"
	names := func(n int, s string) string { return strings.TrimSuffix(strings.Repeat(s+", ", n), ", ") }
	deep := func(n int) string { return "(" + strings.Repeat("(", n) + "1" + strings.Repeat(")", n) + ", 2)" }
	compareWrites(t, setup, []string{
		// The parser's stack below the values (Recursion limit). One less is
		// an error with EXPLAIN only.
		"UPDATE t SET (a, b) = " + deep(2485), "UPDATE t SET (a, b) = " + deep(2487), "UPDATE t SET c = 1, (a, b) = " + deep(2483), "UPDATE t SET c = 1, (a, b) = " + deep(2485),
		"UPDATE t SET (a, b) = (9, 8) WHERE a = 1", "UPDATE t SET (a, b) = (b, a), c = a", "UPDATE t SET c = 1, (b, a) = (a, b) WHERE a > 5", "UPDATE t SET (a) = 5 WHERE b = 9", "UPDATE t SET (a) = (6), (c, b) == (a, c || 'x')",
		"UPDATE t SET (a, a) = (1, 2)", "UPDATE t SET (a, b) = (1, 2), a = 3", "UPDATE t SET a = 3, (a, b) = (1, 2)", "UPDATE t SET ('a', \"b\", [c]) = (1, 2, 3)", "UPDATE t SET (rowid, a) = (rowid + 10, b)", "UPDATE t AS q SET (a, b) = (q.b, q.rowid) WHERE (a, b) > (1, 2)",
		"UPDATE r SET (i, x) = (i + 5, y)", "UPDATE r SET (x, y) = (7, 8)", "UPDATE r SET (y, i) = (1, 'x')", "UPDATE t SET (a, b) = ((1, 2) < (3, 4), 5)",
		// Mistakes.
		"UPDATE t SET (a) = (1, 2)", "UPDATE t SET (a, b) = 1", "UPDATE t SET (a, b) = (1, 2, 3)", "UPDATE t SET (a, b) = NULL", "UPDATE t SET (a, b) = +(1, 2)", "UPDATE t SET (a, b) = (1, 2) = (1, 2)", "UPDATE t SET (a, b) = ((1, 2), 3)", "UPDATE t SET a = (1, 2)", "UPDATE t SET (a, b) = CASE WHEN 1 THEN (1, 2) END",
		"UPDATE t SET (a, zz) = (1, 2)", "UPDATE t SET (zz, a) = (yy, 2)", "UPDATE t SET (a, zz) = (1, yy)", "UPDATE t SET (a, b) = (1, max(a))", "UPDATE t SET (a, b) = (1, c COLLATE nosuch)", "UPDATE nosuch SET (a, b) = (1, 2)", "UPDATE nosuch SET (a, b) = 1", "UPDATE t SET (a, b) = 1 WHERE zz",
		"UPDATE t SET () = (1, 2)", "UPDATE t SET (a, ) = (1, 2)", "UPDATE t SET (a b) = (1, 2)", "UPDATE t SET (a.b) = 1", "UPDATE t SET (a, b)", "UPDATE t SET (a, b) = 1 5", "UPDATE t SET (a, b) = 1, c 5", "UPDATE t SET (a, b) = 1, (a) = (1, 2)", "UPDATE t SET (a, b) = 1, !", "UPDATE t SET (select, b) = (1, 2)",
		"UPDATE t SET (" + names(2000, "a") + ") = (" + names(2000, "1") + ")", "UPDATE t SET (" + names(2000, "a") + ") = (" + names(2000, "1") + "), b = 1",
	}, func(s, err, want string) { t.Errorf("%s: %s", s, err) })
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
				stmts = append(stmts, g.pick("SELECT "+x+" FROM t", "SELECT "+x+", "+g.scalar(2)+" FROM t", "SELECT a FROM t ORDER BY "+x+", rowid", "SELECT "+x+", count(*) FROM t GROUP BY 1", "SELECT max(a), sum("+x+") FROM t", "INSERT INTO r SELECT "+x+", a FROM t", "UPDATE t SET b = "+x+" WHERE a = 2",
					"UPDATE t SET (b, a) = ("+x+", "+g.scalar(2)+") WHERE a = 2", "UPDATE t SET (a, b) = "+g.vector(2, 2),
					"SELECT a, b FROM ti WHERE "+x, "SELECT a, b FROM ti WHERE "+g.pick("(a, b)", "(b, a)", "(c, d)", "(rowid, b)")+g.pick(" = ", " IS ", " < ", " >= ")+g.pick("(SELECT x, y FROM u)", "(SELECT x, y FROM u WHERE x = a)", "(SELECT 3, 1)", g.vector(2, 1))+g.pick("", " AND a = 3", " OR b = 2", " ORDER BY a", " ORDER BY b DESC"),
					"SELECT a, b FROM ti WHERE "+g.pick("(a, b)", "(b, a)", "(c, a)", "(rowid, b)", "(a + 0, b)")+" IN "+g.pick("u", "un2", "(SELECT x, y FROM un)", "(SELECT c, d FROM t)", "(SELECT x, y FROM u WHERE x = a)", "("+g.vector(2, 1)+")")+g.pick("", " AND a = 3", " AND (b, a) IN un2", " OR b = 2", " ORDER BY a", " ORDER BY b DESC"),
					"SELECT a, b FROM ti WHERE "+g.pick("(a, b, c)", "(c, b, a)", "(d, c, a)", "(c, 1, a)", "(rowid, a, b)")+" IN "+g.pick("(SELECT x, y, z FROM un)", "(SELECT a, b, c FROM t)", "(SELECT c, d, b FROM ti ORDER BY 2, 1 LIMIT 4)", "(SELECT c, b, a FROM ti)")+g.pick("", " AND a = 3", " ORDER BY a", " ORDER BY c, a DESC")))
			}
			comparePlans(t, rowValueSetup+rowValueIndexed+rowValueIN+"CREATE VIEW un2 AS SELECT y, x FROM un;", stmts)
		})
	}
}
