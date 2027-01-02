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
	scalarFrom  = flag.Int("scalarfrom", 0, "first seed of TestScalarFunctionsRandom")
	scalarSeeds = flag.Int("scalarseeds", 8, "number of seeds of TestScalarFunctionsRandom")
)

// scalarSetup has the tables of the scalar function tests. n has values of
// every type: limits, text with a NUL, text that is not UTF-8, ...
const scalarSetup = `CREATE TABLE t(a INTEGER, b TEXT, c REAL, d, e TEXT COLLATE nocase, id INTEGER PRIMARY KEY);
	CREATE INDEX ta ON t(a);
	CREATE INDEX tbc ON t(b, c);
	CREATE INDEX te ON t(e);
	CREATE TABLE u(x, y TEXT, z INT);
	CREATE UNIQUE INDEX ux ON u(x);
	CREATE INDEX uyz ON u(y, z);
	CREATE TABLE n(v);
	CREATE TABLE nn(p INT NOT NULL UNIQUE, q);
	CREATE TABLE f(k, a DEFAULT (abs(-3)), b DEFAULT (coalesce(NULL, lower('Q'))), c DEFAULT (iif(0, 1)), d DEFAULT (min(3, 2) + likely(1)));
	CREATE VIEW w AS SELECT likely(a), lower(b) AS low, unlikely(a = 1) AS hint FROM t;
	INSERT INTO t VALUES (1, 'abc', 1.5, x'4100c3a9', 'ABC', 1), (2, 'ABC', -0.0, NULL, 'abc', 2), (NULL, 'héllo', 2.0, '12', ' x ', 3), (-9223372036854775807, '', 1e300, -3, 'b', 4), (3, NULL, NULL, '-1.5e2x', 'B', 5), (4, 'zz ', -7.25, '  7 ', 'zz', 6);
	INSERT INTO u VALUES (1, 'abc', 3), ('abc', 'zz', 4), (NULL, NULL, NULL), (2.5, 'ABC', 1), (x'61', 'b', 2);
	INSERT INTO nn VALUES (3, 1), (1, 1), (2, NULL);
	INSERT INTO n VALUES (0), (1), (-1), (9223372036854775807), (-9223372036854775807), (0.0), (-0.0), (1.5), (-2.5), (1e300), (9e18), (1e-9), (''), ('a'), ('A'), ('a '), ('Zz'), ('12'), ('-3'), (' 4 '), ('5x'), ('1e3'), ('-0.0'), ('0x10'), ('9223372036854775808'), (x''), (x'61'), (x'4100'), (x'3132'), (NULL), ('あいう'), ('ÀéÎ'),
		(CAST(x'61006263' AS TEXT)), (CAST(x'ff' AS TEXT)), (CAST(x'418042' AS TEXT)), (CAST(x'c3' AS TEXT)), (CAST(x'80808041' AS TEXT)), (CAST(x'e38182e3' AS TEXT)), (CAST(x'c0808041' AS TEXT)), (CAST(x'f0909080ff8061' AS TEXT));`

// TestScalarFunctions compares the values of the scalar functions.
func TestScalarFunctions(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	// The values are stored: the files show those the shell does not print.
	var stmts []string
	for _, f := range []string{"lower", "upper", "length", "octet_length", "typeof", "abs", "sign", "likely", "unlikely"} {
		stmts = append(stmts, fmt.Sprintf("INSERT INTO n SELECT %s(v) FROM n WHERE rowid < 50", f))
	}
	for _, f := range []string{"nullif", "min", "max", "ifnull", "coalesce", "iif", "if"} {
		for _, coll := range []string{"", "COLLATE nocase", "COLLATE rtrim"} {
			stmts = append(stmts, fmt.Sprintf("INSERT INTO n SELECT %s(p.v %s, q.v) FROM n AS p, n AS q WHERE p.rowid < 41 AND q.rowid < 41", f, coll))
		}
	}
	stmts = append(stmts, "INSERT INTO f(k) VALUES (1)", "INSERT INTO f DEFAULT VALUES", "INSERT INTO f(a) SELECT upper(b) FROM t", "INSERT INTO f(k) VALUES (lower('A')), (min('b', 'a')), (nullif(1, 1))",
		"UPDATE t SET b = upper(b), d = length(b) WHERE abs(a) < 3", "UPDATE t SET a = abs(a) WHERE likely(a = 1)", "DELETE FROM t WHERE length(b) = 3", "DELETE FROM t WHERE unlikely(a = 4)")
	comparePlans(t, scalarSetup, append(stmts,
		"SELECT min(a, b, c, e), max(a, b, c, e) FROM t", "SELECT min(e, b), max(b, e), nullif(e, b), nullif(b, e) FROM t", "SELECT coalesce(a, b, c), coalesce(NULL, NULL, 3) FROM t",
		"SELECT iif(a > 1, 'x', a > 0, 'y'), iif(a, b, c, b, e), iif(0, 1) FROM t", "SELECT coalesce(a, abs(-9223372036854775808)) FROM t WHERE a = 1", "SELECT likelihood(a, 0.25), likelihood(a, 1e0), likelihood(a, 0.0) FROM t", "SELECT likelihood(a, 0.2_5) FROM t WHERE likelihood(a = 1, 0.2_5) AND b = 'abc'",
		"SELECT lower(DISTINCT b), lower(b) FROM t", "SELECT lower(DISTINCT 'A'), lower('A'), lower('A'), a FROM t", "SELECT a || (lower(DISTINCT 'A') COLLATE nocase || 'q'), a || (lower('A') COLLATE nocase || 'q') FROM t", "SELECT b LIKE 'a%', like(DISTINCT 'a%', b) FROM t",
		"SELECT lower(b), count(*), max(a) FROM t GROUP BY lower(b) HAVING length(lower(b)) > 1", "SELECT max(abs(a)), min(length(b)) FROM t WHERE a > -5", "SELECT lower(max(b)), max(lower(b), 1) FROM t", "SELECT max(max(a, 1)), total(abs(c)), count(nullif(a, 1)) FROM t",
		"SELECT * FROM (SELECT coalesce(b, e) AS p, a FROM t) WHERE p = 'ABC' ORDER BY p", "SELECT * FROM (SELECT lower(b) AS p, a FROM t UNION ALL SELECT upper(y), z FROM u) WHERE p > 'B'", "SELECT * FROM t LEFT JOIN u ON t.a = u.x WHERE coalesce(u.y, 1) AND t.id > 1", "SELECT id FROM t WHERE EXISTS (SELECT 1 FROM u WHERE lower(u.y) = lower(t.b))",
		"WITH q(x) AS (SELECT 'a' UNION ALL SELECT x || upper('b') FROM q WHERE length(x) < 5) SELECT x, length(x) FROM q",
		// The type and collation of a call are not those of its argument.
		"SELECT likely(a) = '1', coalesce(a, 2) = '1', iif(1, a) = '1' FROM t", "SELECT likely(e) = 'ABC', e = 'ABC', likely(e COLLATE nocase) = 'ABC' FROM t",
	))
}

// TestLikely compares how likely(), unlikely() and likelihood() change a plan,
// and where a call of them is as its argument.
func TestLikely(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	comparePlans(t, scalarSetup, []string{
		"SELECT id FROM t WHERE likely(a = 1)", "SELECT id FROM t WHERE unlikely(a = 1) AND likely(b = 'abc')", "SELECT id FROM t WHERE likely(a = 1) AND unlikely(b = 'abc')", "SELECT id FROM t WHERE likely(a = 1 AND b = 'abc')", "SELECT id FROM t WHERE likely(a = 1) COLLATE nocase AND b = 'abc'",
		"SELECT id FROM t WHERE likely(a) = 1", "SELECT id FROM t WHERE a = likely(1)", "SELECT id FROM t WHERE e LIKE likely('ab%')", "SELECT id FROM t WHERE likely(a) IN (1, 2)", "SELECT id FROM t WHERE likely(a = 1) OR 0", "SELECT id FROM t WHERE 0 OR unlikely(a = 1 AND b = 'abc')", "SELECT id FROM t WHERE likely(e LIKE 'ab%')", "SELECT id FROM t WHERE unlikely(a > 1) AND likely(b > 'a')", "SELECT id FROM t WHERE likelihood(a BETWEEN 1 AND 3, 0.001) AND b > 'a'",
		"SELECT id FROM t WHERE likely(a = 1) OR unlikely(b = 'zz ')", "SELECT id FROM t WHERE likely(a = 1 OR b = 'zz ')", "SELECT id FROM t WHERE likely(a IN (1, 2, 3)) AND unlikely(b IN ('abc', 'x'))", "SELECT id FROM t WHERE likely(a IS NULL) AND b = 'héllo'", "SELECT id FROM t WHERE likely(a IS NOT NULL)",
		"SELECT id FROM t WHERE likely((a, b) = (1, 'abc'))", "SELECT id FROM t WHERE likely((b, c) > ('a', 1))", "SELECT id FROM t WHERE likely((a, b) IN (SELECT z, y FROM u))",
		"SELECT id FROM t LEFT JOIN u ON likely(t.a = u.x)", "SELECT id FROM t LEFT JOIN u ON t.a = u.x WHERE likely(u.y IS NOT NULL)", "SELECT id FROM t, u WHERE likely(t.a = u.z) AND unlikely(t.b = u.y)", "SELECT id FROM t, u WHERE t.a = u.z AND likelihood(u.y > 'a', 0.9) AND likelihood(t.b > 'a', 0.0001)",
		"SELECT b, c FROM t WHERE likelihood(b > 'a', 0.0) ORDER BY c", "SELECT b, c FROM t WHERE likelihood(c = 1.5, 0.0001) ORDER BY c", "SELECT id FROM t WHERE c LIKE 'a%' AND likely(id LIKE 'a%') ORDER BY lower(b)", "SELECT c AS k, count(*), max(iif(c, e, 2, e)) FROM t WHERE likelihood(c = NULL, 0.25) GROUP BY 1",
		"SELECT * FROM (SELECT likely(a) AS p, lower(b) AS q FROM t) WHERE p = 1", "SELECT * FROM (SELECT likely(a = 1) AS p, b FROM t) WHERE p", "SELECT low FROM w WHERE hint", "SELECT a FROM w WHERE low = 'abc'",
		// Before its name is resolved, a call is not skipped.
		"SELECT a AS x, b FROM t ORDER BY likely(x)", "SELECT a AS x, b FROM t ORDER BY likely(2)", "SELECT a IS likely(TRUE), likely(a) IS TRUE, a IS NOT likely(FALSE) FROM t",
		"SELECT a AS x, b FROM t ORDER BY likely(b), c", "SELECT likely(a), count(*) FROM t GROUP BY 1", "SELECT likely(a), count(*) FROM t GROUP BY a", "SELECT a, count(*) FROM t GROUP BY likely(a)", "SELECT DISTINCT likely(a) FROM t", "SELECT DISTINCT likely(id), b FROM t", "SELECT DISTINCT likely(p), q FROM nn", "SELECT coalesce(likely((SELECT max(a) FROM t)), 1), b FROM t", "SELECT max(likely(a)) FROM t", "SELECT max(a) FROM t WHERE likely(b IS NOT NULL)",
		"SELECT CASE WHEN likely(a) THEN 1 END, NOT likely(a), likely(a) AND unlikely(b), 1 + likely(2), likely(3) FROM t",
	})
}

// TestScalarFunctionErrors compares the errors in calls, and those that they make.
func TestScalarFunctionErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, scalarSetup+"CREATE TABLE j(a, b DEFAULT (sqlite_compileoption_used(1)), c DEFAULT (nofunc(1)))")
	for _, s := range []string{
		"SELECT abs(-9223372036854775808)", "SELECT coalesce(NULL, abs(a - 1)) FROM t", "UPDATE t SET d = abs(a - 1)", "INSERT INTO n SELECT abs(a - 1) FROM t", "DELETE FROM t WHERE abs(a - 1) = 3",
		"SELECT likelihood(a, 1.5) FROM t", "SELECT likelihood(a, 1) FROM t", "SELECT likelihood(a, '0.5') FROM t", "SELECT coalesce(a) FROM t", "SELECT ifnull(a, 1, 2) FROM t", "SELECT iif(a) FROM t", "SELECT lower() FROM t", "SELECT lower(a, b) FROM t", "SELECT lower(*) FROM t", "SELECT nullif(a) FROM t", "SELECT min() FROM t",
		"SELECT coalesce((1, 2), 3)", "SELECT lower((1, 2))", "SELECT iif((1, 2), 3)", "SELECT likely((1, 2))", "SELECT likely((1, 2)) = (1, 2)", "SELECT coalesce((SELECT 1, 2), 3)", "SELECT min((1, 2), 3)",
		"SELECT min(b COLLATE nosuch, e) FROM t", "SELECT min(b, e COLLATE nosuch) FROM t", "SELECT nullif(b, e COLLATE nosuch) FROM t", "SELECT lower(b COLLATE nosuch) FROM t",
		"SELECT max(a, max(b), zz) FROM t", "SELECT coalesce(zz, yy) FROM t", "SELECT a, b FROM t UNION SELECT z, y FROM u ORDER BY likely(2)", "INSERT INTO f(k) VALUES (abs(1), 2)",
	} {
		_, want := sqlitecli.RunErr(t, db, cliPrelude+"BEGIN; "+s+"; ROLLBACK;\n")
		if got := errString(goExec(db, s)); got != want {
			t.Errorf("%s: err = %q, want %q", s, got, want)
		}
	}
	for _, s := range []string{"SELECT sqlite_compileoption_used(a) FROM t", "SELECT lower(sqlite_compileoption_get(a)) FROM t", "INSERT INTO n VALUES (lower(sqlite_compileoption_used(1)))", "UPDATE t SET b = coalesce(a, sqlite_compileoption_used(b))", "INSERT INTO j(a, c) VALUES (1, 2)", "EXPLAIN INSERT INTO j(a, c) VALUES (1, 2)", "EXPLAIN INSERT INTO j(a, b) VALUES (1, 2)"} {
		before := readFile(t, db)
		if got := errString(goExec(db, s)); !strings.HasPrefix(got, "unsupported: ") {
			t.Errorf("%s: err = %q", s, got)
		}
		if string(before) != string(readFile(t, db)) {
			t.Errorf("%s: the file changed", s)
		}
	}
}

// TestDefaultFunctions compares the expressions of a DEFAULT, whose names
// sqlite3 does not resolve: a wrong call is found as it is coded.
func TestDefaultFunctions(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	values := []string{
		"abs(-3)", "coalesce(NULL, lower('Q'))", "iif(0, 1)", "min(3, 2) + likely(1)", "max('a' COLLATE nocase, 'B')", "likelihood(1, 5) + 1", "lower(DISTINCT 'A') || lower('A')", "like('a%', 'ab', 'x')",
		"TRUE", "2 IS TRUE", "2 IS NOT TRUE", "2 IS likely(TRUE)", "1 AND (2 IS TRUE)", "iif(TRUE, FALSE, 1)", "TRUE AND 2", "FALSE OR TRUE", "NOT TRUE", "TRUE COLLATE nocase", "CASE WHEN TRUE THEN 3 END", "1 IN (TRUE, 2)", "likely(5) IS NOT NULL",
	}
	setup := ""
	var stmts []string
	for i, v := range values {
		setup += fmt.Sprintf("CREATE TABLE d%d(k, a DEFAULT (%s));\n", i, v)
		stmts = append(stmts, fmt.Sprintf("INSERT INTO d%d(k) VALUES (1)", i))
	}
	comparePlans(t, setup, stmts)

	for _, v := range []string{"coalesce(1)", "lower(1, 2)", "min(1)", "count(*)", "nofunc(1)", "lower(sqlite_compileoption_used(1)) + abs(1, 2)", "min('b' COLLATE nosuch, 'a')", "abs(-9223372036854775808)", "coalesce(1, (2, 3))", "lower((1, 2))"} {
		db := sqlitecli.NewDB(t, "CREATE TABLE d(k, a DEFAULT ("+v+"))")
		before := readFile(t, db)
		_, want := sqlitecli.RunErr(t, db, cliPrelude+"INSERT INTO d(k) VALUES (1);\n")
		if got := errString(goExec(db, "INSERT INTO d(k) VALUES (1)")); got != want || want == "" {
			t.Errorf("DEFAULT (%s): err = %q, want %q", v, got, want)
		}
		if string(before) != string(readFile(t, db)) {
			t.Errorf("DEFAULT (%s): the file changed", v)
		}
	}
}

// scalarStatements makes n random SELECTs that call scalar functions.
func scalarStatements(rnd *rand.Rand, n int) []string {
	pick := func(s ...string) string { return s[rnd.Intn(len(s))] }
	col := func() string { return pick("a", "b", "c", "e", "id") }
	lit := func() string { return pick("1", "2", "0", "-1", "NULL", "'abc'", "'ABC'", "'1'", "1.5", "x'61'", "''") }
	var expr func(depth int) string
	expr = func(depth int) string {
		x := func() string { return expr(depth - 1) }
		if depth <= 0 || rnd.Intn(5) == 0 {
			return pick(col(), col(), lit())
		}
		switch rnd.Intn(11) {
		case 9:
			return pick("trim", "ltrim", "rtrim", "hex", "unhex", "unicode", "quote", "unistr_quote", "concat") + "(" + x() + ")"
		case 10:
			return pick("hex(char("+x()+", "+x()+"))", "substr("+x()+", "+x()+")", "substr("+x()+", "+x()+", "+x()+")", "instr("+x()+", "+x()+")", "replace("+x()+", "+x()+", "+x()+")", "trim("+x()+", "+x()+")", "concat_ws("+x()+", "+x()+", "+x()+")")
		case 0, 1:
			return pick("lower", "upper", "length", "octet_length", "typeof", "abs", "sign", "likely", "unlikely") + "(" + x() + ")"
		case 2:
			return "likelihood(" + x() + ", " + pick("0.0", "0.01", "1.0") + ")"
		case 3, 4:
			s := pick("nullif", "ifnull", "min", "max", "coalesce", "iif", "if") + "(" + x() + ", " + x()
			if !strings.HasPrefix(s, "nullif") && !strings.HasPrefix(s, "ifnull") {
				for range rnd.Intn(3) {
					s += ", " + x()
				}
			}
			return s + ")"
		case 5:
			return x() + " COLLATE " + pick("nocase", "binary", "rtrim")
		case 6:
			return "(" + x() + " " + pick("=", "<", ">", "IS", "||", "+", "AND", "OR") + " " + x() + ")"
		case 7:
			return "CASE WHEN " + x() + " THEN " + x() + " ELSE " + x() + " END"
		}
		return "(" + x() + pick(" IS NULL", " IS NOT NULL", " IS TRUE") + ")"
	}
	hint := func(s string) string {
		switch rnd.Intn(6) {
		case 0:
			return "likely(" + s + ")"
		case 1:
			return "unlikely(" + s + ")"
		case 2:
			return "likelihood(" + s + ", " + pick("0.0", "0.0001", "0.03", "0.25", "0.7", "1.0") + ")"
		}
		return s
	}
	term := func(q string) string {
		c := q + col()
		return hint(pick(c+" = "+lit(), c+pick(" < ", " > ")+lit(), c+" BETWEEN "+lit()+" AND "+lit(), c+" IN ("+lit()+", "+lit()+")", c+" LIKE 'a%'", c+pick(" IS NULL", " IS NOT NULL"),
			c+" > "+lit()+" AND "+hint(c+" < "+lit()), "("+hint(c+" = "+lit())+" OR "+hint(q+col()+" = "+lit())+")"))
	}
	var stmts []string
	for range n {
		stmts = append(stmts, pick(
			"SELECT "+expr(3)+", "+expr(2)+" FROM t",
			"SELECT id FROM t WHERE "+expr(3),
			"SELECT "+pick("id", "a", "b, c")+" FROM t WHERE "+term("")+" AND "+term(""),
			"SELECT id FROM t WHERE "+term("")+" AND "+term("")+" ORDER BY "+pick("a", "b", "likely(a)", "likely(b), c", "e", "lower(b)", "likely(id)"),
			"SELECT t.id, u.x FROM t, u WHERE "+term("t.")+" AND "+hint("t."+pick("a", "b", "e")+" = u."+pick("x", "y", "z")),
			"SELECT t.id, p.id FROM t LEFT JOIN t AS p ON "+hint("p."+pick("a", "b", "e")+" = t."+pick("a", "b", "e"))+" WHERE "+term("t.")+" AND "+hint("p."+pick("a", "b", "e")+pick(" > 1", " IS NOT NULL", " IS NULL")),
			"SELECT "+expr(1)+" AS k, count(*), max("+expr(1)+") FROM t WHERE "+term("")+" GROUP BY "+pick("k", "1", "likely(a)", "lower(b)", "b"),
			"SELECT DISTINCT "+expr(1)+", "+pick("a", "likely(b)", "likely(id)")+" FROM t ORDER BY "+pick("1", "2", "abs("+expr(1)+")"),
		))
	}
	return stmts
}

func TestScalarFunctionsRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *scalarFrom; seed < *scalarFrom+*scalarSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			comparePlans(t, scalarSetup, scalarStatements(rand.New(rand.NewSource(int64(seed))), 150))
		})
	}
}
