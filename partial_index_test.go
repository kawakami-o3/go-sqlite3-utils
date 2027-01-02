package sqlite3utils_test

import (
	"flag"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

const (
	partialTables = `CREATE TABLE src(a INT, b TEXT, c REAL, d, e TEXT COLLATE nocase);
	INSERT INTO src VALUES (1, 'abc', 1, 'x', 'ABC'), (2, 'ABC', 2.5, NULL, 'abc'), (3, NULL, -3, 5, 'b'), (NULL, '12', NULL, '7', ''), (5, '', 1e20, x'61', NULL), (6, 'a%', 0, -1.5, 'zz '), (7, 'b', 7, 'X', 'Zz'), (-8, '8', 8.0, 0, '1');`
	// The table that is filled, whose INTEGER PRIMARY KEY is not its first column.
	partialTable = `CREATE TABLE t(a INT, b TEXT, c REAL, id INTEGER PRIMARY KEY, d, e TEXT COLLATE nocase);`
	partialFill  = "INSERT INTO t(a, b, c, d, e) SELECT a, b, c, d, e FROM src"
)

// partialConditions are for the WHERE of an index on t.
var partialConditions = []string{
	"a", "a > 2", "a = 1 OR b = 'b'", "a > 1 AND c < 5", "NOT a", "a IS NULL", "b IS NOT NULL", "a IS 1", "b IS NOT d", "a IS TRUE", "a IS NOT FALSE", "TRUE", "FALSE", "1", "0", "NULL", "'x'",
	"a AND 1", "a AND 0", "a OR 1", "a > 2 OR 0", "(a > 2) IS NOT NULL", "a BETWEEN 2 AND 6", "a NOT BETWEEN b AND c", "c = 1", "c > a", "c IS NOT NULL AND c < 1e10", "c || '' = '1.0'", "typeof(c) = 'real'", "c IN (1, 2.5, 7, 9)", "-c > 0", "c",
	"id > 3", "rowid = 2", "_rowid_ + a > 5", "oid IN (1, 4)", "id IS NULL", "t.a > 2", "main.t.a > 2", "\"a\" > 2", "[b] = `b`",
	"a IN (1)", "a IN (1, 2)", "a IN (1, 2, 3)", "a NOT IN (1, 2, 3, 5)", "a IN (1, 2, NULL)", "a IN (1, c, id)", "b IN ('abc', d, 'b')", "b IN ('a', 'b', 'abc') OR e IN ('a', 'b', 'abc')", "a IN ()", "a IN (abs(-1), 2, 3)", "(a IN (1, 2, 3)) = (d IN (5, 6, 7))",
	"b = e", "e = 'abc'", "b = 'abc' COLLATE nocase", "e = b COLLATE binary", "e > 'b'", "b LIKE 'a%'", "b GLOB 'a*'", "b NOT LIKE 'a%'", "a = '1'", "d = 5", "d = '7'", "b = 12", "d > a", "CAST(b AS INT) > 5",
	"CASE WHEN a > 2 THEN b END", "CASE a WHEN 1 THEN 0 ELSE 1 END", "(a, b) = (1, 'abc')", "(a, c) > (2, 1)", "(a, b) IS (d, e)", "a & 1", "~a", "a + c", "a % 2 = 1", "b || e = 'bb'",
	"length(b) > 1", "lower(b) = 'abc'", "lower('A') = 'a'", "abs(a) > 5 AND lower('A') = b", "coalesce(a, b)", "ifnull(a, 0)", "iif(a > 2, b, c)", "max(a, c) > 5", "min(b, e) = 'abc'", "nullif(b, 'b')", "typeof(d) = 'text'", "substr(b, 1, 1) = 'a'", "instr(b, 'b')",
	"likely(a > 2)", "unlikely(a) OR b", "likelihood(a > 2, 0.25)", "likely(a = 1) IS TRUE", "lower(DISTINCT b) = 'b'", "x'61' = d", "1.5 < c", "a > 2 COLLATE nocase",
}

// TestPartialIndex compares CREATE INDEX with a WHERE, on a table with rows and
// before they come.
func TestPartialIndex(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	refused := func(s, err, want string) { t.Errorf("%s: %s", s, err) }
	for i := 0; i < len(partialConditions); i += 10 {
		conds := partialConditions[i:min(i+10, len(partialConditions))]
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			var stmts []string
			for k, w := range conds {
				stmts = append(stmts, fmt.Sprintf("CREATE INDEX i%d ON t(%s) WHERE %s", k, []string{"a", "b, a", "c DESC", "id", "e, d"}[k%5], w))
			}
			// The same statement makes the index in an empty table.
			compareWrites(t, partialTables+partialTable+partialFill+";", append(stmts, partialFill, "INSERT INTO t VALUES (2, 'q', 3, 50, 4, 5), (NULL, 'b', 3, NULL, NULL, 5)", "INSERT INTO t DEFAULT VALUES", "INSERT INTO t(c, rowid) VALUES (7, 77)"), refused)
			compareWrites(t, partialTables+partialTable, append(stmts, partialFill), refused)
		})
	}
	for name, setup := range map[string]string{
		// The rows that are not in the index may be equal.
		"unique": partialTables + partialTable + "CREATE UNIQUE INDEX ta ON t(a) WHERE b = 'b';CREATE INDEX tb ON t(b);CREATE UNIQUE INDEX tc ON t(c, d) WHERE c > 100 OR e = 'u';",
		"not null": partialTables + `CREATE TABLE t(a INT NOT NULL DEFAULT 1, b TEXT, c REAL UNIQUE, id INTEGER PRIMARY KEY, d, e TEXT COLLATE nocase);
			CREATE UNIQUE INDEX ta ON t(a) WHERE b = 'b';CREATE UNIQUE INDEX te ON t(e) WHERE d IS NULL;`,
		"no primary key": partialTables + "CREATE TABLE t(a INT, b TEXT PRIMARY KEY, c REAL, id INT, d, e TEXT COLLATE nocase); CREATE UNIQUE INDEX ta ON t(a) WHERE rowid > 2;CREATE INDEX tc ON t(c) WHERE c = 3;",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			compareWrites(t, setup, []string{
				"INSERT INTO t(a, b) VALUES (1, 'x')", "INSERT INTO t(a, b) VALUES (1, 'y')", "INSERT INTO t(a, b) VALUES (1, 'b')", "INSERT INTO t(a, b, c) VALUES (2, 'b', 4), (1, 'b', 5)", "INSERT INTO t(a, b) VALUES (3, 'q'), (3, 'r'), (3, 'b')",
				"INSERT INTO t(c, d, e) VALUES (200, 1, 'w')", "INSERT INTO t(c, d, e) VALUES (200, 1, 'x')", "INSERT INTO t(c, d, e) VALUES (3, 1, 'U')", "INSERT INTO t(c, d, e) VALUES (3.0, 1, 'u')", "INSERT INTO t(c, d, e) VALUES (3, NULL, 'U'), (4, NULL, 'u')",
				partialFill, partialFill, "CREATE UNIQUE INDEX n1 ON t(a) WHERE a > 2", "CREATE UNIQUE INDEX n2 ON t(a) WHERE a = 1", "CREATE UNIQUE INDEX n3 ON t(b, a) WHERE id > 5", "INSERT INTO t(a, id) SELECT a, a + 100 FROM src WHERE a IS NOT NULL",
			}, refused)
		})
	}
}

// TestPartialIndexErrors compares the errors of CREATE INDEX with a WHERE.
func TestPartialIndexErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, partialTables+partialTable+partialFill+";")
	for _, w := range []string{
		"zz", "a = zz AND yy", "\"zz\" = a", "u.a", "random()", "a > random() OR zz", "nofunc(a)", "nofunc(a) AND abs(a, 1)", "abs(a, 1)", "count(*)", "row_number() > 1", "(SELECT 1)", "a IN (SELECT 1)", "a IN t", "EXISTS (SELECT 1)", "(a, b) IN ((1, 2))",
		"likelihood(a, 2)", "likelihood(a, 1.5) AND zz", "likelihood(zz, 1)", "likelihood(a)", "(a, b)", "(a, b) = 1", "(a, b) = (1, 2, 3)", "a = 'x' COLLATE nosuch", "b < 'x' COLLATE nosuch AND a", "a IN (1, (2, 3))", "abs((1, 2))", "a + (1, 2)", "abs(-9223372036854775807 - 1)", "abs(a - 9223372036854775807 - 2)", "0x12345678901234567", "(a, b) BETWEEN (1, 2) AND 3", "a = (1, 2) AND zz", "?1",
	} {
		for _, f := range []string{"CREATE INDEX i ON t(a) WHERE %s", "CREATE INDEX i ON t(yy) WHERE %s", "CREATE INDEX i ON t(a COLLATE nope) WHERE %s"} {
			s := fmt.Sprintf(f, w)
			if strings.Contains(w, "?") {
				expectRefused(t, db, s, "bound parameters")
				continue
			}
			_, want := sqlitecli.RunErr(t, db, cliPrelude+"BEGIN; "+s+"; ROLLBACK;\n")
			if got := errString(goExec(db, s)); got != want || want == "" {
				t.Errorf("%s: err = %q, want %q", s, got, want)
			}
		}
	}
	expectRefused(t, db, "CREATE INDEX i ON t(a) WHERE round(a)", "function round")
	expectRefused(t, db, "CREATE INDEX i ON t(a + 1) WHERE a", "expressions")
	// What reads the index or changes its entries comes later.
	db = sqlitecli.NewDB(t, partialTables+partialTable+"CREATE INDEX ta ON t(a) WHERE b; CREATE TABLE o(x); CREATE INDEX ox ON o(x) WHERE x;")
	for _, s := range []string{"SELECT a FROM t", "UPDATE t SET a = 1", "DELETE FROM t WHERE a = 1", "SELECT 1 IN o", "INSERT INTO src SELECT a, b, c, d, e FROM t"} {
		expectRefused(t, db, s, "partial index")
	}
}

// TestPartialIndexStored has conditions that only a file made with
// another program, or an older one, has.
func TestPartialIndexStored(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	stored := func(where string) string {
		return partialTables + partialTable + "CREATE INDEX ta ON t(a, b) WHERE 1;\n.dbconfig defensive off\n.dbconfig dqs_ddl on\nPRAGMA writable_schema = 1; UPDATE sqlite_schema SET sql = 'CREATE INDEX ta ON t(a, b) WHERE " +
			strings.ReplaceAll(where, "'", "''") + "' WHERE name = 'ta'; PRAGMA writable_schema = 0;"
	}
	for _, c := range []struct{ where, insert string }{
		{`b = "zz"`, ""}, {`"zz"`, ""}, {"nofunc(a) AND 0", ""}, {`b IN ("b", "abc", "q")`, ""}, {"b = 'x' COLLATE nosuch", ""},
		{"a > 2", "INSERT INTO t(a) VALUES (1 = 'x' COLLATE nosuch)"},
	} {
		setup := stored(c.where)
		s := c.insert
		if s == "" {
			s = partialFill
		}
		compareWrites(t, setup, []string{s, "INSERT INTO t(a, b) VALUES (7, 'zz')"}, func(s, err, want string) { t.Errorf("WHERE %s: %s: %s, want %s", c.where, s, err, want) })
	}
	// A function that the program which made the file has added.
	for _, w := range []string{"nofunc(a)", "a > 2 AND nofunc(a)", "lower(nofunc(a)) = 'x' COLLATE nosuch", "nofunc(a) = 1 AND 'x' COLLATE nosuch = b", "round(nofunc(a))", "nofunc(a) = f2(b)"} {
		db := sqlitecli.NewDB(t, stored(w))
		before := readFile(t, db)
		for _, s := range []string{partialFill, "INSERT INTO t(a) VALUES (1)", "INSERT INTO t(a) VALUES (1 = 'x' COLLATE nope)", "INSERT INTO t(a) VALUES (zz)", "INSERT INTO t(a) VALUES (1, 2)"} {
			_, want := sqlitecli.RunErr(t, db, cliPrelude+s+";\n")
			if got := errString(goExec(db, s)); got != want || want == "" {
				t.Errorf("WHERE %s: %s: err = %q, want %q", w, s, got, want)
			}
		}
		if string(before) != string(readFile(t, db)) {
			t.Errorf("WHERE %s: the file changed", w)
		}
	}
	db := sqlitecli.NewDB(t, partialTables+partialTable+"CREATE INDEX ta ON t(a) WHERE round(c) > 2;")
	expectRefused(t, db, partialFill, "function round")
	expectRefused(t, db, "INSERT INTO t(a) VALUES (1)", "function round")
	// A condition that is not read is not taken for none.
	for w, want := range map[string]string{"b REGEXP 'x'": "partial index", "b -> 'x'": "function ->"} {
		db := sqlitecli.NewDB(t, stored(w))
		expectRefused(t, db, partialFill, want)
		expectRefused(t, db, "INSERT INTO t(a) VALUES (1)", want)
	}
}

var (
	partialFrom  = flag.Int("partialfrom", 0, "first seed of TestPartialIndexRandom")
	partialSeeds = flag.Int("partialseeds", 8, "number of seeds of TestPartialIndexRandom")
)

// partialStatements makes random indexes on t, and INSERTs into it.
func partialStatements(rnd *rand.Rand, n int) []string {
	pick := func(s ...string) string { return s[rnd.Intn(len(s))] }
	col := func() string { return pick("a", "b", "c", "d", "e", "id") }
	val := func() string {
		return pick("1", "2", "-3", "0", "NULL", "'b'", "'ABC'", "'12'", "2.5", "7.0", "x'61'", "''")
	}
	var cond func(depth int) string
	cond = func(depth int) string {
		if depth > 0 {
			switch rnd.Intn(7) {
			case 0, 1:
				return "(" + cond(depth-1) + pick(" AND ", " OR ") + cond(depth-1) + ")"
			case 2:
				return "NOT " + cond(depth-1)
			case 3:
				return pick("likely", "unlikely", "abs", "coalesce") + "(" + cond(depth-1) + ")"
			case 4:
				return "CASE WHEN " + cond(depth-1) + " THEN " + cond(depth-1) + " ELSE " + val() + " END"
			}
		}
		return pick(col()+pick(" = ", " <> ", " < ", " >= ", " IS ", " IS NOT ")+pick(val(), col()), col()+pick(" IS NULL", " IS NOT NULL", " IS TRUE"), col()+pick(" IN (", " NOT IN (")+val()+", "+pick(val(), col())+", "+val()+", "+val()+")",
			col()+" BETWEEN "+val()+" AND "+val(), pick("lower", "length", "typeof", "-", "trim")+"("+col()+")"+pick(" > ", " = ")+val(), col()+" LIKE 'a%'", col(), val(), "("+col()+", "+col()+") "+pick("=", "<")+" ("+val()+", "+val()+")")
	}
	var stmts []string
	for i := range n {
		switch rnd.Intn(3) {
		case 0:
			cols := []string{col()}
			if c := col(); c != cols[0] && rnd.Intn(2) == 0 {
				cols = append(cols, c)
			}
			stmts = append(stmts, fmt.Sprintf("CREATE %sINDEX x%d ON t(%s%s) WHERE %s", pick("", "", "UNIQUE "), i, strings.Join(cols, ", "), pick("", "", " DESC", " COLLATE nocase"), strings.ReplaceAll(cond(2), "coalesce(", "coalesce(NULL, ")))
		case 1:
			row := func() string {
				return "(" + val() + ", " + val() + ", " + val() + ", " + val() + ", " + val() + ")"
			}
			s := "INSERT INTO t(a, b, c, d, e) VALUES " + row()
			for range rnd.Intn(3) {
				s += ", " + row()
			}
			stmts = append(stmts, s)
		default:
			stmts = append(stmts, partialFill+" WHERE "+pick("a", "b", "c", "d", "e")+" > "+val())
		}
	}
	return stmts
}

func TestPartialIndexRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *partialFrom; seed < *partialFrom+*partialSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			compareWrites(t, partialTables+partialTable+partialFill+";", partialStatements(rand.New(rand.NewSource(int64(seed))), 40), func(s, err, want string) { t.Errorf("%s: %s", s, err) })
		})
	}
}
