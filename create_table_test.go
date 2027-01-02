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

// compareWrites runs each statement here and in sqlite3 on a database of its
// own: they have the same opcodes and errors and leave the same file. refused
// is called for one that this package refuses, with the error of sqlite3 or
// "", and it is not run.
func compareWrites(t *testing.T, setup string, stmts []string, refused func(s, err, want string)) {
	t.Helper()
	b := sqlitecli.NewDB(t, setup)
	a := filepath.Join(t.TempDir(), "go.db")
	writeFile(t, a, readFile(t, b))
	conn := openConn(t, a)
	for _, s := range stmts {
		s += ";"
		ops, err := goExplain(a, s)
		got := errString(err)
		script := ".bail off\n" + cliPrelude + "EXPLAIN " + s + "\n.print " + marker + "\n"
		isRefused := strings.HasPrefix(got, "unsupported:")
		if !isRefused {
			script += s + "\n"
			got = errString(conn.Exec(s))
		}
		stdout, msgs := sqlitecli.RunBoth(t, b, script)
		want := ""
		if len(msgs) > 0 {
			want = msgs[len(msgs)-1]
		}
		if isRefused {
			refused(s, errString(err), want)
			continue
		}
		var wantOps []string
		explain, _, _ := strings.Cut(stdout, marker)
		for _, line := range splitLines(explain) {
			f := strings.Split(line, unitSep)
			wantOps = append(wantOps, explainOp(f[1], f[7]))
		}
		if !slices.Equal(ops, wantOps) {
			t.Errorf("EXPLAIN %s\n got  %v\n want %v", s, ops, wantOps)
		}
		if got != want {
			t.Errorf("%s\n err = %q, want %q", s, got, want)
		}
		if string(readFile(t, a)) != string(readFile(t, b)) {
			t.Fatalf("%s: the files differ", s)
		}
	}
}

// TestCreateTableKeys creates tables with UNIQUE and PRIMARY KEY constraints.
func TestCreateTableKeys(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	names := func(n int) string { return strings.TrimSuffix(strings.Repeat("a, ", n), ", ") }
	stmts := []string{
		"CREATE TABLE n1(a UNIQUE, b)", "INSERT INTO n1 VALUES(1, 2), (2, 2), (NULL, 1), (NULL, 1)", "UPDATE n1 SET a = 3 WHERE a = 1", "DELETE FROM n1 WHERE a = 2",
		"CREATE TABLE n2(a PRIMARY KEY, b TEXT UNIQUE NOT NULL COLLATE nocase, UNIQUE(b, a DESC))", "INSERT INTO n2 VALUES(1, 'x')", "INSERT INTO n2 VALUES(2, 'X')", "INSERT INTO n2 VALUES(1, 'y')",
		"CREATE TABLE n3(a INTEGER PRIMARY KEY, b, UNIQUE(b, a), UNIQUE(a))", "INSERT INTO n3 VALUES(5, 6)", "CREATE TABLE n4(a INTEGER PRIMARY KEY DESC, b)", "INSERT INTO n4 VALUES(5, 6)", "CREATE TABLE n5(a INTEGER, PRIMARY KEY(a DESC))",
		// The same columns and collations make one index.
		"CREATE TABLE \"n'6 x\"(a UNIQUE, b, UNIQUE(b), UNIQUE(\"a\"), UNIQUE('b' COLLATE nocase), UNIQUE(b COLLATE Binary DESC), PRIMARY KEY(a))", "INSERT INTO \"n'6 x\" VALUES(1, 'q')", "INSERT INTO \"n'6 x\" VALUES(2, 'Q')",
		"CREATE TABLE IF NOT EXISTS t(a UNIQUE, UNIQUE(zz))", "CREATE TABLE IF NOT EXISTS n7(a UNIQUE, UNIQUE(a, a))",
		// ABORT is what there is without an ON CONFLICT; that of NULL does nothing.
		"CREATE TABLE n8(a UNIQUE ON CONFLICT ABORT, b NOT NULL ON CONFLICT ABORT, c NULL ON CONFLICT REPLACE)", "INSERT INTO n8 VALUES(1, 2, NULL)", "INSERT INTO n8 VALUES(1, 2, NULL)",
		"CREATE TABLE nd(a DEFAULT 1_0)", "CREATE TABLE n9(a, UNIQUE(" + names(2000) + "))",
	}
	mistakes := []string{
		// The errors of the constraints, and which is reported first.
		"CREATE TABLE n(a, UNIQUE(" + names(2001) + "))", "CREATE TABLE t(a UNIQUE)", "CREATE TABLE ti(a UNIQUE)",
		"CREATE TABLE n(a, UNIQUE(zz))", "CREATE TABLE n(a, UNIQUE(\"zz\"))", "CREATE TABLE n(a, UNIQUE('zz'))", "CREATE TABLE n(a, UNIQUE(a, 1 + 1))", "CREATE TABLE n(a, UNIQUE(rowid))", "CREATE TABLE n(a, UNIQUE(n.a))", "CREATE TABLE n(a, UNIQUE(count(a)))",
		"CREATE TABLE n(a, UNIQUE(zz COLLATE nosuch))", "CREATE TABLE n(a, UNIQUE(a COLLATE nosuch, zz))", "CREATE TABLE n(a, b PRIMARY KEY, PRIMARY KEY(zz))", "CREATE TABLE n(a, PRIMARY KEY(zz))",
		"CREATE TABLE n(a UNIQUE ON CONFLICT FAIL, UNIQUE(a) ON CONFLICT IGNORE)", "CREATE TABLE n(a TEXT PRIMARY KEY AUTOINCREMENT, a)",
		// An error is reported at the next token, unless that is a syntax error.
		"CREATE TABLE n(a, UNIQUE(zz) 5)", "CREATE TABLE n(a, UNIQUE(zz), 5)", "CREATE TABLE n(a, a UNIQUE 5)", "CREATE TABLE n(a, b, a int 5)", "CREATE TABLE sqlite_x 5", "CREATE TABLE sqlite_x(5)", "CREATE TABLE n(a COLLATE nosuch 5)", "CREATE TABLE n(a DEFAULT (b) 5)", "CREATE TABLE n(a, a, !)", "CREATE TABLE n(a, a !)", "CREATE TABLE n(a) VIRTUAL int", "CREATE TABLE n(a varchar(1_0))", "CREATE TABLE n(a, b AS (n.a), CHECK (zz))", "CREATE TABLE n(a CHECK (zz), b AS (x.a))",
		// The errors of what is refused come before the refusal.
		"CREATE TABLE n(a UNIQUE ON CONFLICT FAIL, a)", "CREATE TABLE n(a INTEGER PRIMARY KEY AUTOINCREMENT, a)", "CREATE TABLE n(a NOT NULL ON CONFLICT FAIL, a)", "CREATE TABLE n(a, b) WITHOUT ROWID", "CREATE TABLE n(a foo UNIQUE) STRICT", "CREATE TABLE n(a INTEGER PRIMARY KEY AUTOINCREMENT) WITHOUT ROWID",
		// An unknown last table option is replaced by sqlite3EndTable errors, while one followed by a comma stays.
		"CREATE TABLE n(a) WITHOUT ROWID, TEXT", "CREATE TABLE n(a) WITHOUT ROWID, WITHOUT FOO", "CREATE TABLE n(a foo) STRICT, TEXT", "CREATE TABLE n(a INTEGER PRIMARY KEY AUTOINCREMENT) WITHOUT ROWID, TEXT", "CREATE TABLE n(a) TEXT, WITHOUT ROWID", "CREATE TABLE n(a) TEXT", "CREATE TABLE n(a) WITHOUT FOO",
	}
	// Where the parser's stack ends.
	for n := 2487; n < 2493; n++ {
		x := strings.Repeat("(", n) + "a" + strings.Repeat(")", n)
		mistakes = append(mistakes, "CREATE TABLE n(a, UNIQUE("+x+", zz))", "CREATE TABLE n(a, UNIQUE(zz, "+x+"))", "CREATE TABLE n(a, UNIQUE(zz, a, "+x+"))", "CREATE TABLE n(a, PRIMARY KEY("+x+", zz))",
			"CREATE TABLE n(a, CHECK ("+x+"), CHECK (zz))", "CREATE TABLE n(a, b AS ("+x+"), CHECK (zz))")
	}
	// Until the rows of sqlite_schema fill a page and more.
	for i := range 6 {
		stmts = append(stmts, fmt.Sprintf("CREATE TABLE m%d(a UNIQUE, b UNIQUE, UNIQUE(a, b), PRIMARY KEY(b, a))", i), fmt.Sprintf("INSERT INTO m%d VALUES(%d, 1)", i, i))
	}
	for name, setup := range map[string]string{"large pages": "", "small pages": "PRAGMA page_size = 512; "} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			setup += "CREATE TABLE t(a); CREATE INDEX ti ON t(a);"
			refused := func(s, err, want string) { t.Errorf("%s: %s", s, err) }
			compareWrites(t, setup, stmts, refused)
			compareWrites(t, setup, mistakes, refused)
			db := sqlitecli.NewDB(t, setup)
			for _, s := range mistakes {
				// One that is none would make the later ones fail for the table there is.
				if err := goExec(db, s); err == nil {
					t.Errorf("%s: no error", s)
				}
			}
		})
	}
	db := sqlitecli.NewDB(t, "CREATE TABLE t(a)")
	expectRefused(t, db, "EXPLAIN CREATE TABLE n(a, UNIQUE(nosuch(a)))", "unknown function")
	if err := goExec(db, "CREATE TABLE n(a, UNIQUE(nosuch(a)))"); errString(err) != "no such function: nosuch" {
		t.Errorf("an unknown function: %v", err)
	}
	for _, c := range []struct{ sql, want string }{
		{"CREATE TABLE n(a UNIQUE ON CONFLICT REPLACE)", "ON CONFLICT"}, {"CREATE TABLE n(a NOT NULL ON CONFLICT IGNORE)", "ON CONFLICT"}, {"CREATE TABLE n(a, PRIMARY KEY(a) ON CONFLICT FAIL)", "ON CONFLICT"},
		{"CREATE TABLE n(a CHECK (a > 0))", "CHECK"}, {"CREATE TABLE n(a, b AS (a))", "generated"},
		{"CREATE TABLE n(a INTEGER PRIMARY KEY AUTOINCREMENT)", "AUTOINCREMENT"}, {"CREATE TABLE n(a INT UNIQUE) STRICT", "STRICT"}, {"CREATE TABLE n(a PRIMARY KEY) WITHOUT ROWID", "WITHOUT ROWID"},
	} {
		expectRefused(t, db, c.sql, c.want)
	}
	comparePlans(t, "CREATE TABLE t(a)", []string{"CREATE TABLE n(a UNIQUE, b TEXT PRIMARY KEY)", "CREATE TABLE n2(a UNIQUE, UNIQUE(a, a))"})
}

var (
	createFrom  = flag.Int("createfrom", 0, "first seed of TestCreateTableRandom")
	createSeeds = flag.Int("createseeds", 8, "number of seeds of TestCreateTableRandom")
)

// TestCreateTableRandom runs random CREATE TABLE statements, some damaged, and
// writes to the tables.
func TestCreateTableRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *createFrom; seed < *createFrom+*createSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			g := &createGen{rand.New(rand.NewSource(int64(seed)))}
			var stmts []string
			for i := range 60 {
				toks := g.table()
				name := fmt.Sprintf("x%d", i)
				toks[2] = strings.NewReplacer("x", name, "X", name).Replace(toks[2])
				if g.Intn(4) == 0 {
					toks = g.damage(toks)
				}
				if strings.Count(strings.Join(toks, ""), `"`)%2 == 1 {
					// It would take in the rest of the script of sqlite3.
					continue
				}
				stmts = append(stmts, strings.Join(toks, " "))
				for range 2 {
					stmts = append(stmts, fmt.Sprintf("INSERT INTO %s VALUES(%s, %s, %s)", name, g.pick("1", "'a'"), g.pick("1", "NULL", "'b'"), g.pick("1", "'A'", "2.5")))
				}
			}
			nRefused := 0
			compareWrites(t, "CREATE TABLE t(a); CREATE TABLE u(a UNIQUE, b);", stmts, func(s, err, want string) {
				nRefused++
				if want != "" {
					t.Logf("known: %s\n %s, want %q", s, err, want)
				}
			})
			t.Logf("%d of %d refused", nRefused, len(stmts))
		})
	}
}
