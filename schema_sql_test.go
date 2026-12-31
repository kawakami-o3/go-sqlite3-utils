package sqlite3utils_test

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// schemaErrors makes one database of each edit (setup, then edit with
// writable_schema) and returns the error of sqlite3 and of this package on
// reading its schema, "" for none.
func schemaErrors(t *testing.T, setup string, edits []string) (got, want []string) {
	t.Helper()
	dir := t.TempDir()
	base := filepath.Join(dir, "base.db")
	sqlitecli.Run(t, base, setup)
	data, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	file := func(i int) string { return filepath.Join(dir, strconv.Itoa(i)+".db") }
	var edit, read strings.Builder
	for i, e := range edits {
		if err := os.WriteFile(file(i), data, 0o644); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&edit, ".open %s\n.dbconfig defensive off\nPRAGMA writable_schema=ON; PRAGMA synchronous=OFF; PRAGMA journal_mode=MEMORY;\n%s;\n", file(i), e)
		fmt.Fprintf(&read, ".open %s\nSELECT 'ok %d';\n", file(i), i)
	}
	sqlitecli.Run(t, base, edit.String())
	ok := map[string]bool{}
	out, msgs := sqlitecli.RunBoth(t, base, read.String())
	for _, l := range splitLines(out) {
		ok[l] = true
	}
	for i := range edits {
		w := ""
		if !ok[fmt.Sprintf("ok %d", i)] {
			if len(msgs) == 0 {
				t.Fatalf("no error for %s", edits[i])
			}
			w, msgs = strings.TrimSuffix(msgs[0], " (11)"), msgs[1:]
		}
		_, err := goList(file(i), "SELECT 1")
		got, want = append(got, errString(err)), append(want, w)
	}
	if len(msgs) != 0 {
		t.Fatalf("errors left: %q", msgs)
	}
	return got, want
}

// diffSchemas compares the errors of schemaErrors for edits, in parallel
// parts, and calls differ for each that is not the same.
func diffSchemas(t *testing.T, setup string, edits []string, differ func(t *testing.T, i int, got, want string)) {
	const part = 60
	for from := 0; from < len(edits); from += part {
		t.Run(strconv.Itoa(from), func(t *testing.T) {
			t.Parallel()
			got, want := schemaErrors(t, setup, edits[from:min(from+part, len(edits))])
			for i := range got {
				if got[i] != want[i] {
					differ(t, from+i, got[i], want[i])
				}
			}
		})
	}
}

func sqlQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// TestCorruptSchemaSQL checks the errors of parsing the SQL of the rows of
// sqlite_schema (issue #41).
func TestCorruptSchemaSQL(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	const setup = "PRAGMA page_size=1024; CREATE TABLE t(a UNIQUE, b); CREATE TABLE u(a, b); CREATE INDEX i ON t(b); " +
		"CREATE VIEW v AS SELECT a FROM t; CREATE TRIGGER g AFTER INSERT ON t BEGIN SELECT 1; END;"
	var edits []string
	set := func(name string, sqls ...string) {
		for _, s := range sqls {
			edits = append(edits, "UPDATE sqlite_master SET sql="+sqlQuote(s)+" WHERE name="+sqlQuote(name))
		}
	}
	insert := func(kind, name, tbl string, root int, sqls ...string) {
		for _, s := range sqls {
			edits = append(edits, fmt.Sprintf("INSERT INTO sqlite_master VALUES(%s,%s,%s,%d,%s)",
				sqlQuote(kind), sqlQuote(name), sqlQuote(tbl), root, sqlQuote(s)))
		}
	}
	add := func(e ...string) { edits = append(edits, e...) }

	// Text after the statement.
	for _, tail := range []string{"", ";", "; ", ";;", "; -- x", "; SELECT 1", " -- x", "  ", " /* x */ ;", ";\n", " junk", " ! ", "; !"} {
		set("t", "CREATE TABLE t(a UNIQUE, b)"+tail)
		set("i", "CREATE INDEX i ON t(b)"+tail, "CREATE INDEX i ON t(b) WHERE a"+tail)
		set("v", "CREATE VIEW v AS SELECT 1"+tail)
		set("g", "CREATE TRIGGER g AFTER INSERT ON t BEGIN SELECT 1; END"+tail, "CREATE TRIGGER g AFTER INSERT ON t BEGIN SELECT 1; SELECT 2 end; END"+tail)
	}
	// Names that are taken.
	add("INSERT INTO sqlite_master SELECT * FROM sqlite_master WHERE name='t'",
		"INSERT INTO sqlite_master SELECT * FROM sqlite_master WHERE name='i'",
		"INSERT INTO sqlite_master SELECT * FROM sqlite_master WHERE name='v'",
		"INSERT INTO sqlite_master SELECT * FROM sqlite_master WHERE name='g'")
	insert("table", "i", "i", 4, "CREATE TABLE i(a)", "CREATE TABLE \"I\"(a)", "CREATE TABLE IF NOT EXISTS i(a)")
	insert("table", "v", "v", 4, "CREATE TABLE [v](a)", "CREATE TABLE IF NOT EXISTS v(a)")
	insert("table", "g", "g", 4, "CREATE TABLE g(a)")
	insert("table", "t", "t", 4, "CREATE TABLE IF NOT EXISTS t(a)", "CREATE TABLE IF NOT EXISTS t(a, a)",
		"CREATE TABLE IF NOT EXISTS t(a, ", "CREATE TABLE IF NOT EXISTS t(a); ", "CREATE TABLE \"t\"(a)", "CREATE TABLE IF NOT EXISTS t AS SELECT 1")
	insert("table", "sqlite_autoindex_t_1", "sqlite_autoindex_t_1", 4, "CREATE TABLE sqlite_autoindex_t_1(a)")
	insert("view", "t", "t", 0, "CREATE VIEW t AS SELECT 1", "CREATE VIEW IF NOT EXISTS t AS SELECT 1")
	insert("view", "i", "i", 0, "CREATE VIEW i AS SELECT 1")
	insert("index", "i", "u", 4, "CREATE INDEX i ON u(a)", "CREATE INDEX \"I\" ON u(a)", "CREATE INDEX IF NOT EXISTS i ON u(a)")
	insert("index", "u", "t", 4, "CREATE INDEX u ON t(a)")
	insert("index", "sqlite_autoindex_t_1", "t", 9, "CREATE INDEX sqlite_autoindex_t_1 ON t(b)")
	insert("trigger", "g", "u", 0, "CREATE TRIGGER g AFTER INSERT ON u BEGIN SELECT 1; END", "CREATE TRIGGER \"G\" AFTER INSERT ON u BEGIN SELECT 1; END",
		"CREATE TRIGGER IF NOT EXISTS g AFTER INSERT ON u BEGIN SELECT 1; END")
	insert("trigger", "t", "t", 0, "CREATE TRIGGER t AFTER INSERT ON t BEGIN SELECT 1; END")
	// Qualified names.
	set("t", "CREATE TABLE main.t(a UNIQUE, b)", "CREATE TEMP TABLE t(a UNIQUE, b)", "CREATE TEMP TABLE temp.t(a UNIQUE)")
	set("i", "CREATE INDEX main.i ON t(b)", "CREATE INDEX i ON main.t(b)")
	set("v", "CREATE VIEW main.v AS SELECT 1", "CREATE TEMP VIEW v AS SELECT 1")
	set("g", "CREATE TRIGGER main.g AFTER INSERT ON t BEGIN SELECT 1; END", "CREATE TRIGGER g AFTER INSERT ON zz.t BEGIN SELECT 1; END",
		"CREATE TEMP TRIGGER g AFTER INSERT ON t BEGIN SELECT 1; END")
	// The start of the statement.
	set("t", "CRxx", "CREATE", "CREATE zzz t(a)", "CREATE UNIQUE TABLE t(a)", "CREATE TEMP INDEX t ON t(a)", "CREATE TABLE", "CREATE TABLE t",
		"CREATE TABLE t zzz", "CREATE TABLE q", "CREATE TABLE IF EXISTS t(a)", "CREATE TABLE t AS SELECT 1", "CREATE TABLE t AS SELECT 1 1 1", "CREATE TABLE t AS SELECT 1; ")
	// Triggers.
	set("g", "CREATE TRIGGER g INSTEAD OF INSERT ON t BEGIN SELECT 1; END", "CREATE TRIGGER g INSTEAD OF INSERT ON \"T\" BEGIN SELECT 1; END",
		"CREATE TRIGGER g BEFORE DELETE ON t FOR EACH ROW WHEN new.a BEGIN DELETE FROM u; END", "CREATE TRIGGER g BEFORE DELETE ON t FOR ROW BEGIN SELECT 1; END",
		"CREATE TRIGGER g UPDATE OF a, b ON t WHEN a AND BEGIN SELECT 1; END", "CREATE TRIGGER g UPDATE ON t WHEN (SELECT 1) BEGIN SELECT 1; END",
		"CREATE TRIGGER g AFTER INSERT ON t BEGIN END", "CREATE TRIGGER g AFTER INSERT ON t BEGIN SELECT 1;", "CREATE TRIGGER g AFTER INSERT ON t BEGIN SELECT 1; END junk",
		"CREATE TRIGGER g INSTEAD OF INSERT ON t BEGIN END", "CREATE TRIGGER g AFTER INSERT ON t", "CREATE TRIGGER g AFTER INSERT ON t BEGIN SELECT zz FROM zz; END",
		"CREATE TRIGGER g INSTEAD OF INSERT ON t BEGIN SELECT 1; END; ", "CREATE TRIGGER g AFTER INSERT ON nosuch zz")
	insert("trigger", "h", "v", 0, "CREATE TRIGGER h AFTER INSERT ON v BEGIN SELECT 1; END", "CREATE TRIGGER h INSERT ON \"V\" BEGIN SELECT 1; END",
		"CREATE TRIGGER h INSTEAD OF INSERT ON v BEGIN SELECT 1; END")
	insert("trigger", "h", "sqlite_master", 0, "CREATE TRIGGER h AFTER INSERT ON sqlite_master BEGIN SELECT 1; END", "CREATE TRIGGER h AFTER INSERT ON sqlite_schema BEGIN SELECT 1; END")
	// Virtual tables.
	insert("table", "w", "w", 0, "CREATE VIRTUAL TABLE w USING nosuch(a)", "CREATE VIRTUAL TABLE zz USING nosuch(a)", "CREATE VIRTUAL VIEW w")
	add("INSERT INTO sqlite_master VALUES('table','w','w',0,'CREATE VIRTUAL TABLE w USING nosuch(a)'),('index','wi','w',4,'CREATE INDEX wi ON w(a)')",
		"INSERT INTO sqlite_master VALUES('table','w','w',0,'CREATE VIRTUAL TABLE w USING nosuch(a)'),('trigger','wi','w',0,'CREATE TRIGGER wi INSERT ON w BEGIN SELECT 1; END')")
	// Indexes.
	for _, s := range []string{"(zz)", "('b')", "('zz')", "(\"zz\")", "(zz+1)", "(b COLLATE nope)", "(b", "()", "(rowid)", "(t.a)", "(a+t.a)", "(true)", "(abs(zz))", "(abs(a, b))", "(sum(a))", "(row_number())", "(random())", "(sqlite_version())", "(date(a))", "(nofunc(a))", "(nofunc(random()))",
		"(t.zz)", "(main.t.a)", "(q.t.a)", "(t.a+zz)", "(a) WHERE t.zz", "(a) WHERE main.t.a", "(a) WHERE q.a", "(a) WHERE random()", "(a) WHERE abs(xx)+yy",
		"(b) WHERE zz", "(zz) WHERE yy", "(zz+1) WHERE yy", "(zz IS NULL) WHERE yy", "(a) WHERE rowid>1", "(a) WHERE t.a", "(xx IS yy)", "(xx IS t.yy)", "(xx+1 IS NOT yy)",
		"((xx IS NULL)+yy)", "(xx BETWEEN yy AND ww)", "(a IN (xx, yy))", "(CASE a WHEN xx THEN yy END)", "(a, zz)", "(a NULLS FIRST)", "(a, b DESC NULLS LAST)",
		"(a) WHERE", "(a) WHERE b b", "(a, 1 2)", "('a' COLLATE nocase, 'zz' COLLATE nocase)"} {
		set("i", "CREATE INDEX i ON t"+s)
	}
	set("i", "CREATE INDEX i ON nosuch(a NULLS LAST)", "CREATE INDEX i ON nosuch(a) junk", "CREATE INDEX i ON v(a)", "CREATE UNIQUE INDEX i ON t(b)")
	insert("index", "wi", "sqlite_master", 4, "CREATE INDEX wi ON sqlite_schema(name)", "CREATE INDEX wi ON sqlite_master(zz)")
	// Roots.
	add("UPDATE sqlite_master SET rootpage=2 WHERE name='v'", "UPDATE sqlite_master SET rootpage=1 WHERE name='t'",
		"UPDATE sqlite_master SET rootpage=1, name='sqlite_master', tbl_name='sqlite_master' WHERE name='u'",
		"UPDATE sqlite_master SET rootpage=0 WHERE name='i'", "UPDATE sqlite_master SET rootpage=3 WHERE name='i'",
		"UPDATE sqlite_master SET rootpage=0 WHERE name='i'; UPDATE sqlite_master SET rowid=99 WHERE name='sqlite_autoindex_t_1'",
		"UPDATE sqlite_master SET rootpage=0 WHERE name='u'")
	for _, key := range []string{"a PRIMARY KEY, b", "a INTEGER PRIMARY KEY, b", "a, b UNIQUE, PRIMARY KEY(b)"} {
		add("UPDATE sqlite_master SET sql='CREATE TABLE u(" + key + ") WITHOUT ROWID' WHERE name='u'; " +
			"INSERT INTO sqlite_master SELECT 'index', 'ui', 'u', rootpage, 'CREATE INDEX ui ON u(b)' FROM sqlite_master WHERE name='u'")
	}
	// A table and an index of the same name, and then the table again.
	add("INSERT INTO sqlite_master VALUES('index','t','u',5,'CREATE INDEX t ON u(a)'),('table','t','t',2,'CREATE TABLE IF NOT EXISTS t(a)')")
	// Views.
	set("v", "CREATE VIEW v AS SELECT", "CREATE VIEW v AS SELECT 1 1", "CREATE VIEW q AS SELECT 1 1", "CREATE VIEW v AS zz", "CREATE VIEW v(a, b COLLATE x DESC) AS SELECT 1",
		"CREATE VIEW v AS SELECT ?", "CREATE VIEW q AS SELECT a FROM (SELECT :a) FROM", "CREATE VIEW q AS SELECT a FROM zz.t WHERE $a", "CREATE VIEW v AS SELECT ?0", "CREATE VIEW v AS SELECT ?32767 FROM t", "CREATE TABLE v(a REFERENCES t(a ASC))", "CREATE VIEW v() AS SELECT 1", "CREATE VIEW v AS VALUES(1)", "CREATE VIEW v AS SELECT zz FROM nosuch", "CREATE VIEW v AS SELECT nofunc(1)",
		"CREATE VIEW v AS SELECT 1 UNION SELECT 2", "CREATE VIEW v AS SELECT * FROM (SELECT 1)", "CREATE VIEW v AS SELECT * FROM t, u", "CREATE VIEW \"v\" AS SELECT * FROM zz.t", "CREATE VIEW v AS SELECT * FROM temp.t", "CREATE VIEW v AS SELECT * FROM (SELECT * FROM zz.t)", "CREATE VIEW v AS SELECT * FROM (SELECT a FROM (temp.t))", "CREATE VIEW v AS SELECT * FROM (SELECT * FROM MAIN.t)", "CREATE VIEW v AS SELECT * FROM MAIN.t")
	// Tables.
	for _, s := range []string{"(a, a)", "(a, A)", "(a PRIMARY KEY, b PRIMARY KEY)", "(a, b, UNIQUE(zz))", "(a, b, PRIMARY KEY(zz))", "(a, b, UNIQUE(\"zz\"))", "(a, b, UNIQUE(a+1))",
		"(a, b, UNIQUE(t.a))", "(a, b, UNIQUE('a'))", "(a, b, UNIQUE(rowid))", "(a, b, UNIQUE(a NULLS FIRST))", "(a INTEGER, PRIMARY KEY(a NULLS LAST))",
		"(a TEXT PRIMARY KEY AUTOINCREMENT)", "(a INTEGER PRIMARY KEY AUTOINCREMENT)", "(a INTEGER PRIMARY KEY DESC AUTOINCREMENT)",
		"(a UNIQUE ON CONFLICT IGNORE, UNIQUE(a) ON CONFLICT REPLACE)", "(a UNIQUE ON CONFLICT IGNORE, UNIQUE(a) ON CONFLICT ABORT)", "(a UNIQUE ON CONFLICT IGNORE, UNIQUE(a))",
		"(a UNIQUE, UNIQUE(a) ON CONFLICT FAIL, UNIQUE(a) ON CONFLICT IGNORE)", "(a UNIQUE ON CONFLICT FAIL, UNIQUE(a COLLATE nocase) ON CONFLICT IGNORE)",
		"(a INTEGER PRIMARY KEY ON CONFLICT FAIL, UNIQUE(a) ON CONFLICT IGNORE)", "(a INTEGER PRIMARY KEY ON CONFLICT FAIL, UNIQUE(a) ON CONFLICT IGNORE) WITHOUT ROWID",
		"(a UNIQUE COLLATE nocase, UNIQUE(a COLLATE nocase) ON CONFLICT FAIL)", "(a UNIQUE ON CONFLICT FAIL COLLATE nocase, UNIQUE(a) ON CONFLICT IGNORE)",
		"(a UNIQUE) STRICT", "(a INT UNIQUE, b VARCHAR(3)) STRICT", "(a INT UNIQUE, b any) STRICT", "(a INT UNIQUE, b \"text\") STRICT",
		"(a UNIQUE) WITHOUT ROWID", "(a INTEGER PRIMARY KEY AUTOINCREMENT) WITHOUT ROWID", "(a UNIQUE) foo", "(a UNIQUE) WITHOUT foo", "(a UNIQUE) STRICT, ", "(a INT UNIQUE), STRICT", "(a UNIQUE), ", "(a PRIMARY KEY), WITHOUT ROWID", "(a \"in\" t UNIQUE) STRICT", "(a \"int\" t UNIQUE) STRICT", "(a [b] c UNIQUE) STRICT", "(a [int] UNIQUE) STRICT",
		"(a UNIQUE, FOREIGN KEY(a) REFERENCES u NOT NULL)",
		"(a UNIQUE, b DEFAULT (zz))", "(a UNIQUE, b DEFAULT (\"zz\"))", "(a UNIQUE, b DEFAULT (abs(1)))", "(a UNIQUE, b DEFAULT zz)", "(a UNIQUE, b DEFAULT -)", "(a UNIQUE, b DEFAULT (1 2))",
		"(a UNIQUE CHECK(zz))", "(a UNIQUE CHECK(\"zz\"))", "(a UNIQUE CHECK('zz'))", "(a UNIQUE CHECK(rowid))", "(a PRIMARY KEY CHECK(rowid)) WITHOUT ROWID", "(a UNIQUE CHECK(nofunc(zz)))",
		"(a UNIQUE CHECK(t.a))", "(a UNIQUE CHECK(random()))", "(a UNIQUE CHECK(sum(a)))", "(a UNIQUE, b AS (random()))", "(a UNIQUE, b DEFAULT (random()))", "(a UNIQUE CHECK(xx), CHECK(yy))", "(a UNIQUE CHECK(xx IS NULL), CHECK(yy))", "(a UNIQUE CHECK(xx IS NULL), CHECK(yy+1))", "(a UNIQUE CHECK(a a))", "(a UNIQUE CHECK())", "(a UNIQUE CHECK a)",
		"(a UNIQUE CHECK(xx), b AS (yy))", "(a UNIQUE CHECK(a), b AS (yy))", "(a UNIQUE, b AS (xx), c AS (yy))", "(a UNIQUE, b AS (xx) STORED, c AS (yy IS NULL))", "(a AS (1) UNIQUE)", "(a AS (zz) UNIQUE)",
		"(a UNIQUE, b AS (a) foo)", "(a UNIQUE, b AS (a) 'stored')", "(a UNIQUE, b GENERATED ALWAYS AS (rowid))", "(a UNIQUE, b AS (t.a))", "(a UNIQUE, b AS (a) DEFAULT 1)", "(a UNIQUE, b DEFAULT 1 AS (a))",
		"(a UNIQUE, b DEFAULT NULL AS (a))", "(a UNIQUE, b AS (a) AS (a))", "(a, b PRIMARY KEY AS (a))", "(a, b AS (a) PRIMARY KEY)", "(a, b AS (a), PRIMARY KEY(b))", "(a, b INTEGER AS (a) PRIMARY KEY)",
		"(a UNIQUE REFERENCES x(b, c))", "(a UNIQUE, FOREIGN KEY(zz) REFERENCES x)", "(a UNIQUE, FOREIGN KEY(a) REFERENCES x(b, c))", "(a UNIQUE REFERENCES x(b) ON DELETE zz)",
		"(a UNIQUE COLLATE nope)", "(a UNIQUE, a b c, ", "(a UNIQUE, ", "()", "(a UNIQUE NOT)", "(a UNIQUE, UNIQUE(a), b)", "(a UNIQUE CONSTRAINT x)", "(a UNIQUE,, b)", "(a UNIQUE b)", "(a UNIQUE ON)"} {
		set("t", "CREATE TABLE t"+s)
	}
	diffSchemas(t, setup, edits, func(t *testing.T, i int, got, want string) {
		t.Errorf("%s\n got %q\nwant %q", edits[i], got, want)
	})
}

// TestSchemaSQLRandom reads schemas with a random CREATE statement, as
// sqlite3 stored it and as text put into sqlite_schema, some with tokens
// dropped, repeated or replaced. SCHEMA_SEED picks another sequence and
// SCHEMA_N the number of statements.
func TestSchemaSQLRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	env := func(name string, def int) int {
		if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
			return n
		}
		return def
	}
	g := &createGen{rand.New(rand.NewSource(int64(env("SCHEMA_SEED", 1))))}
	const setup = "PRAGMA page_size=1024; CREATE TABLE t(a, b, c); CREATE TABLE u(a);"
	n := env("SCHEMA_N", 300)
	var edits, sqls []string
	for i := 0; i < n; i++ {
		kind, tbl, root, toks := g.create()
		if g.Intn(2) == 0 {
			toks = g.damage(toks)
		}
		sql := strings.Join(toks, " ")
		e := fmt.Sprintf("INSERT INTO sqlite_master VALUES(%s,'x',%s,%d,%s)", sqlQuote(kind), sqlQuote(tbl), root, sqlQuote(sql))
		if kind == "table" && g.Intn(2) == 0 {
			e += fmt.Sprintf("; INSERT INTO sqlite_master VALUES('index','sqlite_autoindex_x_%d','x',2,NULL)", 1+g.Intn(3))
		}
		edits, sqls = append(edits, e), append(sqls, sql)
	}
	diffSchemas(t, setup, edits, func(t *testing.T, i int, got, want string) {
		// What this package does not parse (subqueries, joins, row values,
		// the statements of a trigger) may hide an error or make a later
		// one another, no more.
		sql := sqls[i]
		_, body, _ := strings.Cut(sql, "BEGIN")
		if want != "" && (strings.Contains(sql, "( SELECT") || strings.Contains(sql, "FROM t ,") || strings.Contains(sql, "( (") || body != "") {
			t.Logf("known: %s\n got %q\nwant %q", edits[i], got, want)
			return
		}
		t.Errorf("%s\n got %q\nwant %q", edits[i], got, want)
	})
	// The same statements run by sqlite3: what it stores must open.
	db := filepath.Join(t.TempDir(), "s.db")
	var script strings.Builder
	for _, s := range sqls {
		fmt.Fprintf(&script, "%s;\nALTER TABLE x RENAME TO x%d;\nDROP INDEX IF EXISTS x; DROP VIEW IF EXISTS x; DROP TRIGGER IF EXISTS x;\n", s, script.Len())
	}
	sqlitecli.RunAll(t, db, setup+"\n"+script.String())
	if _, err := goList(db, "SELECT 1"); err != nil {
		t.Errorf("a schema sqlite3 wrote: %v", err)
	}
}

type createGen struct{ *rand.Rand }

func (g *createGen) pick(s ...string) string { return s[g.Intn(len(s))] }

// opt returns toks one time in n.
func (g *createGen) opt(n int, toks ...string) []string {
	if g.Intn(n) == 0 {
		return toks
	}
	return nil
}

func (g *createGen) col() string {
	return g.pick("a", "b", "c", "a", "b", "c", "\"a\"", "[b]", "A", "zz", "'c'", "\"zz\"", "rowid", "key", "true")
}

func (g *createGen) expr(d int) []string {
	if d <= 0 {
		return []string{g.pick(g.col(), g.col(), "1", "2.5", "'s'", "NULL", "x'00'", "x . a", "CURRENT_TIME", "1_0")}
	}
	e := func() []string { return g.expr(d - 1 - g.Intn(2)) }
	cat := func(parts ...any) (r []string) {
		for _, p := range parts {
			switch p := p.(type) {
			case string:
				r = append(r, p)
			case []string:
				r = append(r, p...)
			}
		}
		return r
	}
	switch g.Intn(14) {
	case 0, 1, 2:
		return cat(e(), g.pick("+", "-", "*", "=", "<", "<=", "<>", "||", "AND", "OR", "IS", "IS NOT", "&", "IS DISTINCT FROM"), e())
	case 3:
		return cat("(", e(), ")")
	case 4:
		return cat(e(), g.pick("IS NULL", "NOTNULL", "NOT NULL", "ISNULL"))
	case 5:
		return cat(g.pick("-", "+", "~", "NOT"), e())
	case 6:
		return cat(e(), g.pick("", "NOT"), "BETWEEN", e(), "AND", e())
	case 7:
		return cat(e(), "IN", "(", e(), ",", e(), ")")
	case 8:
		return cat("CASE", g.opt(2, g.expr(0)...), "WHEN", e(), "THEN", e(), g.opt(2, append([]string{"ELSE"}, e()...)...), "END")
	case 9:
		return cat("CAST", "(", e(), "AS", g.pick("INT", "TEXT", "VARCHAR ( 3 )", ""), ")")
	case 10:
		return cat(e(), "COLLATE", g.pick("nocase", "binary", "\"rtrim\""))
	case 11:
		return cat(g.pick("abs", "length", "coalesce", "nofunc"), "(", e(), ")")
	case 12:
		return cat(e(), g.pick("LIKE", "GLOB", "NOT LIKE"), e())
	}
	return cat("(", "SELECT", e(), ")")
}

func (g *createGen) conflict() []string {
	return g.opt(4, "ON", "CONFLICT", g.pick("ABORT", "IGNORE", "REPLACE", "FAIL", "ROLLBACK"))
}

func (g *createGen) terms(expr bool) []string {
	var r []string
	for i := g.Intn(2); i >= 0; i-- {
		x := []string{g.pick("a", "b", "c", "a", "b", "\"c\"", "'a'")}
		if g.Intn(30) == 0 {
			x[0] = g.col()
		}
		if expr && g.Intn(4) == 0 {
			x = g.expr(1)
		}
		r = append(append(r, x...), g.opt(4, "COLLATE", g.pick("nocase", "binary", "rtrim"))...)
		r = append(r, g.opt(4, g.pick("ASC", "DESC"))...)
		r = append(r, g.opt(60, "NULLS", g.pick("FIRST", "LAST"))...)
		if i > 0 {
			r = append(r, ",")
		}
	}
	return r
}

func (g *createGen) fk() []string {
	r := append([]string{"REFERENCES", "u"}, g.opt(3, "(", g.pick("a", "a , b"), ")")...)
	r = append(r, g.opt(3, "ON", g.pick("DELETE", "UPDATE"), g.pick("SET NULL", "CASCADE", "NO ACTION", "RESTRICT"))...)
	r = append(r, g.opt(5, "MATCH", "FULL")...)
	return append(r, g.opt(4, g.pick("NOT", ""), "DEFERRABLE", g.pick("", "INITIALLY DEFERRED", "INITIALLY IMMEDIATE"))...)
}

func (g *createGen) table() []string {
	r := []string{"CREATE", "TABLE", g.pick("x", "\"x\"", "X", "IF NOT EXISTS x"), "("}
	names := []string{"a", g.pick("b", "[b]", "\"b\""), g.pick("c", "'c'", "C")}
	for i, n := range names {
		if i > 0 {
			r = append(r, ",")
		}
		r = append(r, n, g.pick("", "", "INTEGER", "INT", "TEXT", "ANY", "REAL", "VARCHAR ( 10 )", "NUMERIC ( 3 , -2 )", "unsigned big int"))
		for k := g.Intn(4); k > 0; k-- {
			switch g.Intn(16) {
			case 0, 1:
				r = append(r, "UNIQUE")
				r = append(r, g.conflict()...)
			case 2:
				r = append(append(r, "PRIMARY", "KEY", g.pick("", "", "ASC", "DESC")), g.conflict()...)
				r = append(r, g.opt(6, "AUTOINCREMENT")...)
			case 3, 4:
				r = append(append(r, "NOT", "NULL"), g.conflict()...)
			case 5:
				r = append(append(append(r, "CHECK", "("), g.expr(g.Intn(3))...), ")")
			case 6, 7:
				r = append(r, "DEFAULT", g.pick("1", "-2", "+3.5", "'x'", "NULL", "zz", "true", "CURRENT_DATE", "x'01'", "\"q\""))
			case 8:
				r = append(append(append(r, "DEFAULT", "("), g.pick("1 + 2", "abs ( 3 )", "'a' || 'b'", "( 4 )", "CAST ( 1 AS TEXT )", "a", "nofunc ( )", "1 IS NULL")), ")")
			case 9, 10:
				r = append(r, "COLLATE", g.pick("nocase", "binary", "rtrim", "nope"))
			case 11:
				r = append(r, g.fk()...)
			case 12:
				r = append(r, "CONSTRAINT", g.pick("k1", "\"k 2\""))
			case 13:
				r = append(append(append(r, g.pick("AS", "GENERATED ALWAYS AS"), "("), g.expr(g.Intn(2))...), ")", g.pick("", "STORED", "VIRTUAL"))
			case 14:
				r = append(append(r, "NULL"), g.conflict()...)
			}
		}
	}
	for k := g.Intn(4); k > 0; k-- {
		r = append(r, ",")
		r = append(r, g.opt(5, "CONSTRAINT", "k3")...)
		switch g.Intn(7) {
		case 0, 1, 2:
			r = append(append(append(append(r, "UNIQUE", "("), g.terms(g.Intn(20) == 0)...), ")"), g.conflict()...)
		case 3:
			r = append(append(append(append(r, "PRIMARY", "KEY", "("), g.terms(false)...), ")"), g.conflict()...)
		case 4:
			r = append(append(append(r, "CHECK", "("), g.expr(g.Intn(3))...), ")")
		case 5:
			r = append(append(r, "FOREIGN", "KEY", "(", g.pick("a", "a , b", "zz"), ")"), g.fk()...)
		case 6:
			r = append(r, "CONSTRAINT", "k4")
		}
	}
	return append(append(r, ")"), g.opt(4, g.pick("WITHOUT ROWID", "STRICT", "WITHOUT ROWID , STRICT"))...)
}

// create returns the type, tbl_name, root page and SQL of an object x.
func (g *createGen) create() (kind, tbl string, root int, toks []string) {
	switch g.Intn(8) {
	case 0, 1:
		r := append([]string{"CREATE", g.pick("", "UNIQUE"), "INDEX", g.pick("x", "\"x\"", "IF NOT EXISTS x"), "ON", g.pick("t", "T", "[t]"), "("}, g.terms(true)...)
		r = append(r, ")")
		if g.Intn(3) == 0 {
			r = append(append(r, "WHERE"), g.expr(g.Intn(3))...)
		}
		return "index", "t", 3, r
	case 2:
		r := []string{"CREATE", g.pick("", "TEMP"), "TRIGGER", "x", g.pick("", "BEFORE", "AFTER"), g.pick("INSERT", "DELETE", "UPDATE", "UPDATE OF a , b"), "ON", "t"}
		r = append(r, g.opt(3, "FOR", "EACH", "ROW")...)
		if g.Intn(3) == 0 {
			r = append(append(r, "WHEN"), g.expr(1)...)
		}
		return "trigger", "t", 0, append(r, "BEGIN", g.pick("SELECT 1 ;", "DELETE FROM u ;", "INSERT INTO u VALUES ( 1 ) ; SELECT 2 AS k ;"), "END")
	case 3:
		r := append([]string{"CREATE", "VIEW", "x", g.pick("", "( p )", "( p , q )"), "AS", "SELECT"}, g.expr(g.Intn(3))...)
		r = append(r, g.opt(2, g.pick("AS q", "q", "'q'"))...)
		r = append(r, g.opt(2, "FROM", g.pick("t", "main . t", "t AS k", "t k", "nosuch", "t , u"))...)
		if r[len(r)-1] != "" && g.Intn(3) == 0 {
			r = append(append(r, "ORDER", "BY"), g.expr(1)...)
		}
		return "view", "x", 0, append(r, g.opt(4, "LIMIT", "1")...)
	}
	return "table", "x", 3, g.table()
}

// damage drops, repeats, moves or replaces a token or two.
func (g *createGen) damage(toks []string) []string {
	r := strings.Fields(strings.Join(toks, " "))
	for k := 1 + g.Intn(2); k > 0 && len(r) > 3; k-- {
		i := 1 + g.Intn(len(r)-1)
		switch g.Intn(5) {
		case 0:
			r = append(r[:i], r[i+1:]...)
		case 1:
			r = append(r[:i+1], r[i:]...)
		case 2:
			r = r[:i]
		case 3:
			j := 1 + g.Intn(len(r)-1)
			r[i], r[j] = r[j], r[i]
		case 4:
			r[i] = g.pick(",", "(", ")", ";", "UNIQUE", "PRIMARY", "KEY", "AS", "NOT", "NULL", "a", "zz", "1", "ON", "CONFLICT", "IGNORE", "INDEX", "TABLE",
				"WITHOUT", "!", "COLLATE", "\"q", "INDEXED", "LEFT", "GENERATED", "ALWAYS", "FILTER", "WINDOW", ".", "+", "*", "BEGIN", "END", "DEFAULT", "CHECK")
		}
	}
	return r
}

// TestQuotedTypes reads tables whose declared types have quotes, which
// decide whether a column is the rowid.
func TestQuotedTypes(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for _, typ := range []string{`INTEGER`, `"INTEGER"`, `[integer]`, `'integer'`, `"integer" x`, `"integer" "x"`, `[integer] x`, `"int"eger`, `"int""eger"`, `"integer"(3)`, `""`, `"" integer`, `x "integer"`} {
		for _, tab := range []string{"CREATE TABLE t(a " + typ + " PRIMARY KEY, b)", "CREATE TABLE t(a " + typ + ", b, PRIMARY KEY(a))"} {
			db := sqlitecli.NewDB(t, tab+"; INSERT INTO t(rowid, b) VALUES(7, 'x');")
			const q = "SELECT a, b FROM t"
			want := splitLines(sqlitecli.Run(t, db, q+";"))
			got, err := goList(db, q)
			if err != nil || !equalStrings(got, want) {
				t.Errorf("%s: got %q, %v; want %q", tab, got, err, want)
			}
		}
	}
}
