package sqlite3utils_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// The tests here step statements interleaved on one connection, one of
// them writing while others are running, with sqlite3-steps
// (scripts/steps.c) and with this package, and compare the output and
// the files.

// goSteps runs a sqlite3-steps script on this package and returns the
// output in the same form.
func goSteps(t *testing.T, path, script string) string {
	t.Helper()
	conn, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	stmts := map[string]*sqlite.Stmt{}
	var out strings.Builder
	for _, line := range strings.Split(script, "\n") {
		cmd, arg, _ := strings.Cut(line, " ")
		if cmd == "exec" {
			if err := conn.Exec(arg); err != nil {
				fmt.Fprintf(&out, "exec error: %v\n", err)
			}
			continue
		}
		name, sql, _ := strings.Cut(arg, " ")
		if cmd != "prepare" && cmd != "" && stmts[name] == nil {
			fmt.Fprintf(&out, "%s not prepared\n", name)
			continue
		}
		switch cmd {
		case "":
		case "prepare":
			s, err := conn.Prepare(sql)
			if err != nil {
				fmt.Fprintf(&out, "%s error: %v\n", name, err)
				continue
			}
			stmts[name] = s
			fmt.Fprintf(&out, "%s prepared\n", name)
		case "step":
			s := stmts[name]
			ok, err := s.Step()
			switch {
			case err != nil:
				fmt.Fprintf(&out, "%s error: %v\n", name, err)
			case !ok:
				fmt.Fprintf(&out, "%s done\n", name)
			default:
				vals := make([]string, s.ColumnCount())
				for i := range vals {
					vals[i] = stepsValue(t, s.Column(i))
				}
				fmt.Fprintf(&out, "%s row: %s\n", name, strings.Join(vals, "|"))
			}
		case "reset":
			if err := stmts[name].Reset(); err != nil {
				fmt.Fprintf(&out, "%s reset error: %v\n", name, err)
			} else {
				fmt.Fprintf(&out, "%s reset\n", name)
			}
		case "finalize":
			stmts[name].Close()
			delete(stmts, name)
		default:
			t.Fatalf("unknown command %q", line)
		}
	}
	for _, s := range stmts {
		s.Close()
	}
	return out.String()
}

// stepsValue formats v as sqlite3-steps does.
func stepsValue(t *testing.T, v sqlite.Value) string {
	switch v.Type {
	case sqlite.Null:
		return "NULL"
	case sqlite.Integer:
		return fmt.Sprint(v.Int)
	case sqlite.Text:
		return v.TextString()
	case sqlite.Blob:
		return fmt.Sprintf("x'%x'", v.Bytes)
	}
	t.Fatalf("a real in a sqlite3-steps test")
	return ""
}

// interleaveCase is a database made by setup with sqlite3 and a script
// run on a copy of it by each engine.
type interleaveCase struct {
	name   string
	setup  string
	script []string
}

func runInterleave(t *testing.T, c interleaveCase) {
	t.Helper()
	dir := t.TempDir()
	a, b := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
	sqlitecli.Run(t, b, c.setup)
	data, err := os.ReadFile(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a, data, 0o644); err != nil {
		t.Fatal(err)
	}
	script := strings.Join(c.script, "\n") + "\n"
	want := withoutExplain(sqlitecli.Steps(t, b, script))
	got := withoutExplain(goSteps(t, a, script))
	if got != want {
		t.Errorf("%s: output differs\nscript:\n%s\ngot:\n%s\nwant:\n%s", c.name, script, got, want)
	}
	da, _ := os.ReadFile(a)
	db, _ := os.ReadFile(b)
	if !bytes.Equal(da, db) {
		t.Errorf("%s: files differ (%d and %d bytes)", c.name, len(da), len(db))
	}
}

// withoutExplain leaves out the rows of statement e, an EXPLAIN: only its
// opcodes are compared, by other tests.
func withoutExplain(out string) string {
	var b strings.Builder
	for _, line := range strings.SplitAfter(out, "\n") {
		if !strings.HasPrefix(line, "e row: ") {
			b.WriteString(line)
		}
	}
	return b.String()
}

// read steps statement r n times.
func read(n int) []string {
	s := make([]string, n)
	for i := range s {
		s[i] = "step r"
	}
	return s
}

func lines(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func TestWriteWhileReading(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	const small = "CREATE TABLE t(a INTEGER PRIMARY KEY, b); " +
		"INSERT INTO t VALUES(1, 'one'), (2, 'two'), (3, 'three'), (5, 'five'); " +
		"CREATE TABLE u(x); INSERT INTO u VALUES(10), (20);"
	// A table over several leaves of 512-byte pages.
	const big = "PRAGMA page_size=512; CREATE TABLE t(a INTEGER PRIMARY KEY, b); " +
		"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 200) " +
		"INSERT INTO t SELECT i * 10, printf('%040d', i) FROM c; CREATE TABLE u(x);"
	const notNull = "; CREATE TABLE n(a INTEGER PRIMARY KEY, b NOT NULL);"
	const bigNotNull = big + notNull + "INSERT INTO n SELECT a, b FROM t;"
	long := strings.Repeat("x", 200)
	// Writes that spill while a reader holds pages of another table, or of
	// the one written, which it then reads again.
	wide := tableSetup(4096, 3000, "i", "1000")
	cases := []interleaveCase{
		{"spill beside a reader", wide, lines(
			[]string{"prepare r SELECT k FROM src WHERE k > 1500"}, read(2),
			[]string{"exec DELETE FROM t WHERE a % 5 < 3", "exec UPDATE t SET b = b || b WHERE a % 5 = 4"}, read(9))},
		{"spill under a reader", wide, lines(
			[]string{"prepare r SELECT a, b FROM t WHERE a > 1500"}, read(2),
			[]string{"exec DELETE FROM t WHERE a % 5 < 3"}, read(3),
			[]string{"exec UPDATE t SET b = 'x' || b || b WHERE a % 5 = 4"}, read(3))},
		{"insert after", small, lines(
			[]string{"prepare r SELECT a, b FROM t"}, read(1),
			[]string{"exec INSERT INTO t VALUES(4, 'four')", "exec INSERT INTO t VALUES(9, 'nine')"}, read(6))},
		{"insert before", small, lines(
			[]string{"prepare r SELECT a, b FROM t"}, read(3),
			[]string{"exec INSERT INTO t VALUES(0, 'zero')"}, read(3))},
		{"delete the current row", small, lines(
			[]string{"prepare r SELECT a, b FROM t"}, read(2),
			[]string{"exec DELETE FROM t WHERE a = 2"}, read(3))},
		{"delete the rows after", small, lines(
			[]string{"prepare r SELECT a, b FROM t"}, read(1),
			[]string{"exec DELETE FROM t WHERE a > 1"}, read(2))},
		{"delete every row", small, lines(
			[]string{"prepare r SELECT a, b FROM t"}, read(2),
			[]string{"exec DELETE FROM t"}, read(2))},
		{"update the current row, same size", small, lines(
			[]string{"prepare r SELECT a, b FROM t"}, read(2),
			[]string{"exec UPDATE t SET b = 'TWO' WHERE a = 2"}, read(3))},
		{"update the current row, larger", small, lines(
			[]string{"prepare r SELECT a, b FROM t"}, read(2),
			[]string{"exec UPDATE t SET b = 'a much longer value' WHERE a = 2"}, read(3))},
		{"update every row", small, lines(
			[]string{"prepare r SELECT a, b FROM t"}, read(2),
			[]string{"exec UPDATE t SET b = b || '!'"}, read(3))},
		{"descending", small, lines(
			[]string{"prepare r SELECT a, b FROM t ORDER BY a DESC"}, read(2),
			[]string{"exec DELETE FROM t WHERE a = 3", "exec INSERT INTO t VALUES(4, 'four')"}, read(3))},
		{"descending, current row deleted", small, lines(
			[]string{"prepare r SELECT a, b FROM t ORDER BY a DESC"}, read(2),
			[]string{"exec DELETE FROM t WHERE a = 3"}, read(3))},
		{"another table", small, lines(
			[]string{"prepare r SELECT a, b FROM t"}, read(2),
			[]string{"exec INSERT INTO u VALUES(30)", "exec DELETE FROM u WHERE x = 10"}, read(3))},
		{"sorted", small, lines(
			[]string{"prepare r SELECT a, b FROM t ORDER BY b"}, read(2),
			[]string{"exec DELETE FROM t", "exec INSERT INTO t VALUES(7, 'seven')"}, read(4))},
		{"failed write", small, lines(
			[]string{"prepare r SELECT a, b FROM t"}, read(2),
			[]string{"exec INSERT INTO t VALUES(3, 'dup')", "exec INSERT INTO u VALUES(1)"}, read(3))},
		{"two readers", small, lines(
			[]string{"prepare r SELECT a, b FROM t", "prepare s SELECT x FROM u"}, read(2),
			[]string{"step s", "exec INSERT INTO t VALUES(4, 'four')", "exec DELETE FROM u WHERE x = 20", "step s"},
			read(3), []string{"step s"})},
		{"reader of what is written", small, lines(
			[]string{"prepare r SELECT a, b FROM t", "prepare w INSERT INTO t VALUES(8, 'eight')"}, read(1),
			[]string{"step w", "step w"}, read(5))},
		{"splits the reader's leaf", big, lines(
			[]string{"prepare r SELECT a FROM t"}, read(30),
			[]string{"exec INSERT INTO t VALUES(301, '" + long + "1')",
				"exec INSERT INTO t VALUES(302, '" + long + "2')",
				"exec INSERT INTO t VALUES(299, '" + long + "3')",
				"exec INSERT INTO t VALUES(303, '" + long + "4')"},
			read(6))},
		{"frees pages", big, lines(
			[]string{"prepare r SELECT a FROM t"}, read(50),
			[]string{"exec DELETE FROM t WHERE a > 600 AND a < 1500"}, read(5))},
		{"frees the reader's leaf", big, lines(
			[]string{"prepare r SELECT a FROM t"}, read(50),
			[]string{"exec DELETE FROM t WHERE a > 300"}, read(5))},
		// Writes sqlite3 runs under a statement journal: the pages they put
		// on the freelist are written.
		{"journal: rows", small + notNull, lines(
			[]string{"prepare r SELECT a, b FROM t"}, read(2),
			[]string{"exec INSERT INTO t VALUES(4, 'four'), (6, 'six')", "exec INSERT INTO n VALUES(7, 'x'), (8, 'y')"}, read(5))},
		{"journal: rows, one a duplicate", small, lines(
			[]string{"prepare r SELECT a, b FROM t"}, read(2),
			[]string{"exec INSERT INTO t VALUES(4, 'four'), (6, 'six'), (1, 'dup')", "exec INSERT INTO u VALUES(1)"}, read(4))},
		{"journal: UPDATE of a NOT NULL column", bigNotNull, lines(
			[]string{"prepare r SELECT a, b FROM n"}, read(20),
			[]string{"exec UPDATE n SET b = 'short' WHERE a > 100"}, read(5),
			[]string{"exec UPDATE n SET b = b || '" + long + "' WHERE a > 500"}, read(5))},
		{"journal: UPDATE that fails", bigNotNull, lines(
			[]string{"prepare r SELECT a, b FROM n"}, read(20),
			[]string{"exec UPDATE n SET b = CASE WHEN a < 900 THEN 'short' END"}, read(5),
			[]string{"exec UPDATE n SET b = 'z' WHERE a > 1000"}, read(5))},
		{"journal: CREATE TABLE", small, lines(
			[]string{"prepare w INSERT INTO u VALUES(1), (2)", "prepare r SELECT a, b FROM t"}, read(2),
			[]string{"exec CREATE TABLE v(x NOT NULL)", "exec INSERT INTO v VALUES(1), (2)", "step w", "step w"}, read(4),
			[]string{"step r", "finalize r", "prepare r SELECT x FROM v"}, read(3))},
		{"journal: CREATE TABLE that splits the schema", bigNotNull, lines(
			[]string{"prepare r SELECT name FROM sqlite_schema"}, read(1),
			[]string{"exec CREATE TABLE v1(x DEFAULT '" + long + "')", "exec CREATE TABLE v2(x DEFAULT '" + long + "')",
				"exec CREATE TABLE v3(x DEFAULT '" + long + "')"}, read(6))},
		// A CREATE TABLE run again: its schema has changed, and compiling it
		// again fails. The transaction it began, with its savepoint, stays
		// open until the next statement that halts.
		{"journal: left open for a write", bigNotNull, lines(
			[]string{"prepare q CREATE TABLE v(x)", "prepare r SELECT a FROM t"}, read(2),
			[]string{"step q", "step q", "exec DELETE FROM n WHERE a > 300", "exec DELETE FROM t WHERE a > 900"}, read(3))},
		{"journal: left open, a reader finishes", bigNotNull, lines(
			[]string{"prepare q CREATE TABLE v(x)", "prepare r SELECT a FROM t"}, read(2),
			[]string{"step q", "step q", "exec SELECT a FROM t WHERE a = 10", "exec DELETE FROM n WHERE a > 300"}, read(3))},
		{"journal: left open, a reader is reset", bigNotNull, lines(
			[]string{"prepare q CREATE TABLE v(x)", "prepare r SELECT a FROM t"}, read(2),
			[]string{"step q", "step q", "reset r", "exec DELETE FROM n WHERE a > 300"}, read(3))},
		{"journal: left open, an EXPLAIN is reset", bigNotNull, lines(
			[]string{"prepare q CREATE TABLE v(x)", "prepare e EXPLAIN SELECT a FROM t", "step e",
				"step q", "step q", "reset e", "exec DELETE FROM n WHERE a > 300"})},
		{"journal: left open, statements never run are finalized", bigNotNull, lines(
			[]string{"prepare q CREATE TABLE v(x)", "prepare r SELECT a FROM t", "prepare s SELECT a FROM t",
				"prepare e EXPLAIN SELECT a FROM t"}, read(1),
			[]string{"step q", "step q", "finalize s", "finalize e", "exec DELETE FROM n WHERE a > 300"}, read(1))},
		{"journal: left open, SELECT 1 finishes", bigNotNull, lines(
			[]string{"prepare q CREATE TABLE v(x)", "prepare r SELECT 1"}, read(1),
			[]string{"step q", "step q"}, read(1), []string{"exec SELECT 1", "exec DELETE FROM n WHERE a > 300", "exec DELETE FROM t WHERE a > 900"})},
		{"journal: left open, SELECT 1 finishes, two readers", bigNotNull, lines(
			[]string{"prepare q CREATE TABLE v(x)", "prepare r SELECT a FROM t"}, read(1),
			[]string{"step q", "step q", "exec SELECT 1", "exec DELETE FROM n WHERE a > 300", "exec DELETE FROM t WHERE a > 900"}, read(2))},
		{"journal: spill", wide + notNull, lines(
			[]string{"prepare r SELECT k FROM src WHERE k > 1500"}, read(2),
			[]string{"exec INSERT INTO n SELECT k, v FROM src WHERE k > 1000", "exec UPDATE n SET b = 'x' || b || b WHERE a % 5 = 4",
				"exec UPDATE n SET b = 'x' WHERE a % 5 < 3"}, read(5))},
		{"journal: spill, then fails", wide + notNull, lines(
			[]string{"exec INSERT INTO n VALUES(2999, 'dup')", "prepare r SELECT k FROM src WHERE k > 1500"}, read(2),
			[]string{"exec INSERT INTO n SELECT k, v FROM src", "exec INSERT INTO n SELECT k, v FROM src WHERE k < 200"}, read(5))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runInterleave(t, c)
		})
	}
}

// TestStmtJournalReaders: which statements count as running readers
// (db->nVdbeRead) shows in the file a write leaves: under a statement
// journal, the pages it frees are written.
func TestStmtJournalReaders(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	const setup = "PRAGMA page_size=512; CREATE TABLE n(a INTEGER PRIMARY KEY, b NOT NULL); " +
		"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 200) " +
		"INSERT INTO n SELECT i, printf('%0100d', i) FROM c;"
	for _, c := range []struct {
		name   string
		script []string
	}{
		{"no other statement", nil},
		{"prepared", []string{"prepare r SELECT a FROM n"}},
		{"running", []string{"prepare r SELECT a FROM n", "step r"}},
		{"finished", []string{"prepare r SELECT a FROM n WHERE a = 1", "step r", "step r"}},
		{"stepped again", []string{"prepare r SELECT a FROM n WHERE a = 1", "step r", "step r", "step r"}},
		{"reset", []string{"prepare r SELECT a FROM n", "step r", "reset r"}},
		{"finalized", []string{"prepare r SELECT a FROM n", "step r", "finalize r"}},
		{"no table read", []string{"prepare r SELECT 1", "step r"}},
		{"EXPLAIN", []string{"prepare e EXPLAIN SELECT a FROM n", "step e"}},
		{"EXPLAIN finished", lines([]string{"prepare e EXPLAIN SELECT a FROM n WHERE a = 1"}, strings.Fields(strings.Repeat("step_e ", 12)))},
		{"EXPLAIN reset", []string{"prepare e EXPLAIN SELECT a FROM n", "step e", "reset e"}},
		{"EXPLAIN, no table read", []string{"prepare e EXPLAIN SELECT 1", "step e"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for i := range c.script {
				c.script[i] = strings.ReplaceAll(c.script[i], "step_e", "step e")
			}
			runInterleave(t, interleaveCase{c.name, setup, append(c.script, "exec UPDATE n SET b = 'x'", "exec UPDATE n SET b = 'yy'")})
		})
	}
}

// TestWriteWhileExplainingRefused: a write while an EXPLAIN of a write is
// running is refused, and the file is left as it was: the EXPLAIN counts in
// db->nVdbeWrite, so sqlite3 would not commit the write at its halt until
// the EXPLAIN ends.
func TestWriteWhileExplainingRefused(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "CREATE TABLE u(x);")
	conn := openConn(t, db)
	e := mustPrepare(t, conn, "EXPLAIN INSERT INTO u VALUES(2)")
	defer e.Close()
	if ok, err := e.Step(); !ok || err != nil {
		t.Fatalf("EXPLAIN INSERT: Step = %v, %v", ok, err)
	}
	before, _ := os.ReadFile(db)
	if err := conn.Exec("INSERT INTO u VALUES(3)"); !strings.HasPrefix(errString(err), "unsupported: writing while an EXPLAIN of a write") {
		t.Errorf("INSERT while EXPLAIN INSERT runs: %v", err)
	}
	if after, _ := os.ReadFile(db); !bytes.Equal(before, after) {
		t.Errorf("the file changed under EXPLAIN INSERT")
	}
	e.Reset()
	if err := conn.Exec("INSERT INTO u VALUES(3)"); err != nil {
		t.Errorf("INSERT after the EXPLAIN is reset: %v", err)
	}
}
