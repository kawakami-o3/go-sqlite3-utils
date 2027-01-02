package sqlite3utils_test

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// indexTerms are for the terms of an index on t, with those conditions of
// partialConditions that name no rowid and no table.
func indexTerms() []string {
	terms := []string{
		"+a", "-c", "+c", "c + 0", "c || ''", "a + id", "id", "+id", "-id", "a || b COLLATE nocase", "a || b COLLATE nosuch", "(a || b) COLLATE nocase", "lower(b) COLLATE rtrim", "b COLLATE nocase COLLATE binary", "'b'", "'b' COLLATE nocase", "\"c\"", "1", "NULL", "'x' || 1", "1 + 2", "abs(1)", "lower('A')",
		"CAST(a AS TEXT)", "CAST(b AS REAL)", "CAST(c AS INT)", "likely(c)", "likely(b)", "unlikely(a) COLLATE nocase", "coalesce(c, a)", "ifnull(b, e)", "iif(a > 2, c, b)", "CASE WHEN a THEN c ELSE id END", "length(b), b", "b, length(b)", "lower(b), upper(b), lower(b)", "c, c + 0, c", "a, b, c, d, e, id, a + 1",
		"substr(b, 1, 2), a", "max(a, c), min(a, c)", "hex(b)", "quote(c)", "quote(d)", "zeroblob(a)", "unhex(d)", "a IN (1, 2, 3, 4), b IN ('b', 'abc', 'q')", "a + b + c + d + e", "abs(a) + abs(a)",
	}
	for _, w := range partialConditions {
		if !strings.Contains(w, "rowid") && !strings.Contains(w, "oid") && !strings.Contains(w, "t.") {
			terms = append(terms, w)
		}
	}
	return terms
}

// TestExpressionIndex compares CREATE INDEX on expressions, on a table with rows
// and before they come.
func TestExpressionIndex(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	refused := func(s, err, want string) { t.Errorf("%s: %s, want %q", s, err, want) }
	terms := indexTerms()
	for i := 0; i < len(terms); i += 10 {
		some := terms[i:min(i+10, len(terms))]
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			var stmts []string
			for k, x := range some {
				stmts = append(stmts, fmt.Sprintf([]string{"CREATE INDEX i%d ON t(%s)", "CREATE INDEX i%d ON t(a, %s DESC)", "CREATE INDEX i%d ON t(%s, c) WHERE a > 1", "CREATE UNIQUE INDEX i%d ON t(%s, id)"}[k%4], k, x))
			}
			compareWrites(t, partialTables+partialTable+partialFill+";", append(stmts, partialFill, "INSERT INTO t VALUES (2, 'q', 3, 50, 4, 5), (NULL, 'b', 3, NULL, NULL, 5)", "INSERT INTO t DEFAULT VALUES", "INSERT INTO t(c, rowid) VALUES (7, 77)", "DELETE FROM t", partialFill), refused)
			compareWrites(t, partialTables+partialTable, append(stmts, partialFill), refused)
		})
	}
	for name, setup := range map[string]string{
		"unique": partialTables + partialTable + "CREATE UNIQUE INDEX \"t'a\" ON t(a + 1, b); CREATE INDEX tb ON t(b); CREATE UNIQUE INDEX te ON t(lower(e)) WHERE c > 100; CREATE UNIQUE INDEX tc ON t(c);",
		// Every column is NOT NULL or an expression.
		"not null": partialTables + "CREATE TABLE t(a INT NOT NULL DEFAULT 1, b TEXT, c REAL UNIQUE, id INTEGER PRIMARY KEY, d, e TEXT COLLATE nocase); CREATE UNIQUE INDEX ta ON t(a, a + id); CREATE UNIQUE INDEX ti ON t(id, abs(c) DESC);",
		"no key":   partialTables + "CREATE TABLE t(a INT, b TEXT PRIMARY KEY, c REAL, id INT, d, e TEXT COLLATE nocase); CREATE UNIQUE INDEX ta ON t(a + 0, \"b\" || 'x');",
		// A REAL is stored as an integer where it can be.
		"real": partialTables + partialTable + "CREATE INDEX tc ON t(c, +c, c * 2, likely(c), coalesce(c, a));",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			compareWrites(t, setup, []string{
				"INSERT INTO t(a, b) VALUES (1, 'x')", "INSERT INTO t(a, b) VALUES (1, 'x')", "INSERT INTO t(a, b) VALUES (1, 'y'), (1, 'y')", "INSERT INTO t(a, b, c) VALUES (2, 'b', 4), (1, 'b', 5)", "INSERT INTO t(a, b) VALUES (3, NULL), (3, NULL), (NULL, 'b')",
				"INSERT INTO t(c, d, e) VALUES (200, 1, 'w')", "INSERT INTO t(c, d, e) VALUES (201, 1, 'W')", "INSERT INTO t(c, d, e) VALUES (3, 1, 'W')", "INSERT INTO t(c, d, e) VALUES (3.0, 1, 'u')",
				partialFill, partialFill, "CREATE UNIQUE INDEX \"n''1\" ON t(typeof(a))", "CREATE UNIQUE INDEX n2 ON t(a, typeof(b))", "CREATE UNIQUE INDEX n3 ON t(-id, a)", "CREATE INDEX IF NOT EXISTS n3 ON t(a + 1)", "CREATE INDEX n3 ON t(a + 1)", "INSERT INTO t(a, id) SELECT a, a + 100 FROM src WHERE a IS NOT NULL",
				"CREATE INDEX n4 ON t(abs(a - 9223372036854775807 - 2))", "CREATE INDEX n5 ON t(abs(id - 9223372036854775807 - 1 - 300))", "INSERT INTO t(a, id) VALUES (70, 299), (71, 300)", "INSERT INTO t(a, id) VALUES (72, 400)",
			}, refused)
		})
	}
	// The name of a column may be empty.
	compareWrites(t, `CREATE TABLE t("", b); INSERT INTO t VALUES (1, 2);`, []string{`CREATE UNIQUE INDEX i ON t("")`, `CREATE UNIQUE INDEX j ON t("" + 1)`, "INSERT INTO t VALUES (1, 3)", "INSERT INTO t VALUES ('1', 3)", "INSERT INTO t VALUES (4, 4)"}, refused)
}

// TestExpressionIndexErrors compares the errors of CREATE INDEX on expressions.
func TestExpressionIndexErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, partialTables+partialTable+partialFill+";")
	for _, x := range []string{
		"zz", "a + zz AND yy", "\"zz\"", "\"zz\" || a", "'zz'", "'zz' COLLATE nocase", "t.a", "t.a + 1", "main.t.a", "u.a", "rowid", "rowid + 1", "oid", "random()", "a + random() OR zz", "nofunc(a)", "nofunc(a) + abs(a, 1)", "abs(a, 1)", "count(*)", "max(a)", "row_number()", "(SELECT 1)", "a IN (SELECT 1)", "a IN t", "EXISTS (SELECT 1)", "(a, b) IN ((1, 2))",
		"likelihood(a, 2)", "likelihood(zz, 1)", "likelihood(a)", "(a, b)", "(a, b) = 1", "(a, b) = (1, 2, 3)", "a = 'x' COLLATE nosuch", "(a + 1) COLLATE nosuch", "(a + zz) COLLATE nosuch", "a IN (1, (2, 3))", "abs((1, 2))", "a + (1, 2)", "abs(-9223372036854775807 - 1)", "0x12345678901234567", "a + 1 NULLS FIRST", "a + 1 DESC NULLS LAST", "a +", "a b",
	} {
		for _, f := range []string{"CREATE INDEX i ON t(%s)", "CREATE UNIQUE INDEX i ON t(a, %s, yy)", "CREATE INDEX i ON t(%s, a COLLATE nope)", "CREATE INDEX i ON t(%s) WHERE ww"} {
			s := fmt.Sprintf(f, x)
			_, want := sqlitecli.RunErr(t, db, cliPrelude+"BEGIN; "+s+"; ROLLBACK;\n")
			if got := errString(goExec(db, s)); got != want || want == "" {
				t.Errorf("%s: err = %q, want %q", s, got, want)
			}
		}
	}
	expectRefused(t, db, "CREATE INDEX i ON t(a, round(c))", "function round")
	expectRefused(t, db, "CREATE INDEX i ON t(a + ?1)", "bound parameters")
	// What is not built yet.
	db = sqlitecli.NewDB(t, partialTables+partialTable+partialFill+"; CREATE INDEX ta ON t(a, a + 1);")
	for _, s := range []string{"SELECT * FROM t", "SELECT 1 FROM src JOIN t", "SELECT 1 IN (SELECT b FROM t)", "SELECT 5 IN (SELECT a FROM t)", "UPDATE t SET b = 1", "UPDATE t SET a = 1 WHERE id = 3", "DELETE FROM t WHERE a = 1", "INSERT INTO t(a) SELECT a FROM t"} {
		expectRefused(t, db, s, "on expressions")
	}
	// The errors sqlite3 reports come first.
	for _, s := range []string{"SELECT zz FROM t", "UPDATE t SET zz = 1", "DELETE FROM t WHERE a = 'x' COLLATE nosuch", "INSERT INTO t(a) VALUES (1, 2)"} {
		_, want := sqlitecli.RunErr(t, db, cliPrelude+s+";\n")
		if got := errString(goExec(db, s)); got != want || want == "" {
			t.Errorf("%s: err = %q, want %q", s, got, want)
		}
	}
}

// TestExpressionIndexStored has terms that only a file made with another
// program, or an older one, has.
func TestExpressionIndexStored(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	stored := func(term string) string {
		return partialTables + partialTable + "CREATE UNIQUE INDEX ta ON t(a, a + 0);\n.dbconfig defensive off\n.dbconfig dqs_ddl on\nPRAGMA writable_schema = 1; UPDATE sqlite_schema SET sql = 'CREATE UNIQUE INDEX ta ON t(a, " +
			strings.ReplaceAll(term, "'", "''") + ")' WHERE name = 'ta'; PRAGMA writable_schema = 0;"
	}
	for _, x := range []string{`"zz"`, `"zz" COLLATE nocase`, `"zz" || b`, `"b"`, "b = 'x' COLLATE nosuch"} {
		compareWrites(t, stored(x), []string{partialFill, "INSERT INTO t(a, b) VALUES (17, 'zz')", "INSERT INTO t(a, b) VALUES (17, 'zz')", "INSERT INTO t(a, b) VALUES (18, 1 = 'x' COLLATE nope)", "DELETE FROM t"}, func(s, err, want string) { t.Errorf("%s: %s: %s, want %s", x, s, err, want) })
	}
	// A function that the program which made the file has added, and terms that
	// are not read.
	for x, want := range map[string]string{"nofunc(a)": "", "iif(0, nofunc(a), 1) + abs(nofunc(a))": "", "a + nofunc(a)": "", "nofunc(b) = 'x' COLLATE nosuch": "", "round(nofunc(a))": "", "round(a)": "function round", "b REGEXP 'x'": "on expressions", "b -> 'x'": "function ->"} {
		db := sqlitecli.NewDB(t, stored(x))
		before := readFile(t, db)
		for _, s := range []string{partialFill, "INSERT INTO t(a) VALUES (1)"} {
			if want != "" {
				expectRefused(t, db, s, want)
				continue
			}
			_, want := sqlitecli.RunErr(t, db, cliPrelude+s+";\n")
			if got := errString(goExec(db, s)); got != want || want == "" {
				t.Errorf("%s: %s: err = %q, want %q", x, s, got, want)
			}
		}
		if string(before) != string(readFile(t, db)) {
			t.Errorf("%s: the file changed", x)
		}
	}
}

// TestExpressionIndexRandom makes random indexes on expressions and inserts rows.
func TestExpressionIndexRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *partialFrom; seed < *partialFrom+*partialSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			rnd := rand.New(rand.NewSource(int64(seed)))
			pick := func(s ...string) string { return s[rnd.Intn(len(s))] }
			val := func() string {
				return pick("1", "2", "-3", "0", "NULL", "'b'", "'ABC'", "'12'", "2.5", "7.0", "x'61'", "''")
			}
			var stmts []string
			for i := range 40 {
				switch rnd.Intn(4) {
				case 0, 1:
					var terms []string
					for range 1 + rnd.Intn(3) {
						x := pick("a", "b", "c", "id", "e")
						if rnd.Intn(3) > 0 {
							x = "(" + partialCondition(rnd, "", rnd.Intn(3)) + ")"
						}
						terms = append(terms, x+pick("", "", " COLLATE nocase", " COLLATE binary")+pick("", "", " DESC"))
					}
					s := fmt.Sprintf("CREATE %sINDEX x%d ON t(%s)", pick("", "", "UNIQUE "), i, strings.Join(terms, ", "))
					if rnd.Intn(3) == 0 {
						s += " WHERE " + partialCondition(rnd, "", 1)
					}
					stmts = append(stmts, s)
				case 2:
					stmts = append(stmts, fmt.Sprintf("INSERT INTO t(a, b, c, d, e) VALUES (%s, %s, %s, %s, %s), (%s, 'x', 3, 4, %s)", val(), val(), val(), val(), val(), val(), val()))
				default:
					stmts = append(stmts, partialFill+" WHERE "+pick("a", "b", "c", "d", "e")+" > "+val())
				}
			}
			compareWrites(t, partialTables+partialTable+partialFill+";", stmts, func(s, err, want string) { t.Errorf("%s: %s", s, err) })
		})
	}
}
