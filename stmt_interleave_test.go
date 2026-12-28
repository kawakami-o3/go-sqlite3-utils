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
	want := sqlitecli.Steps(t, b, script)
	got := goSteps(t, a, script)
	if got != want {
		t.Errorf("%s: output differs\nscript:\n%s\ngot:\n%s\nwant:\n%s", c.name, script, got, want)
	}
	da, _ := os.ReadFile(a)
	db, _ := os.ReadFile(b)
	if !bytes.Equal(da, db) {
		t.Errorf("%s: files differ (%d and %d bytes)", c.name, len(da), len(db))
	}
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
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runInterleave(t, c)
		})
	}
}

// TestWriteWhileReadingRefused: a write that sqlite3 runs under a
// statement journal while another reader is running is refused, and the
// file is left as it was; one with no other reader is not.
func TestWriteWhileReadingRefused(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "CREATE TABLE t(a INTEGER PRIMARY KEY, b NOT NULL); "+
		"INSERT INTO t VALUES(1, 'x'), (2, 'y'); CREATE TABLE u(x);")
	before, _ := os.ReadFile(db)
	conn := openConn(t, db)
	r := mustPrepare(t, conn, "SELECT a FROM t")
	defer r.Close()
	if ok, err := r.Step(); !ok || err != nil {
		t.Fatalf("Step = %v, %v", ok, err)
	}
	for _, sql := range []string{
		"INSERT INTO t VALUES(3, 'a'), (4, 'b')",
		"UPDATE t SET b = 'z'",
		"CREATE TABLE v(a)",
	} {
		if err := conn.Exec(sql); !strings.HasPrefix(errString(err), "unsupported: writing while another statement") {
			t.Errorf("%s: err = %v", sql, err)
		}
	}
	if after, _ := os.ReadFile(db); !bytes.Equal(before, after) {
		t.Errorf("the file changed")
	}
	// A write with no statement journal runs.
	if err := conn.Exec("INSERT INTO u VALUES(1)"); err != nil {
		t.Errorf("INSERT INTO u while reading: %v", err)
	}
	r.Reset()

	// EXPLAIN of a statement that reads a table counts as a reader, as
	// long as it is not reset; EXPLAIN SELECT 1 opens no transaction and
	// does not (Vdbe.bIsReader).
	for _, c := range []struct {
		sql    string
		reader bool
	}{{"EXPLAIN SELECT a FROM t", true}, {"EXPLAIN SELECT 1", false}} {
		e := mustPrepare(t, conn, c.sql)
		if ok, err := e.Step(); !ok || err != nil {
			t.Fatalf("%s: Step = %v, %v", c.sql, ok, err)
		}
		err := conn.Exec("UPDATE t SET b = 'z'")
		if refused := err != nil; refused != c.reader {
			t.Errorf("UPDATE while %s runs: %v", c.sql, err)
		}
		e.Close()
	}

	// EXPLAIN of a write counts in db->nVdbeWrite, so sqlite3 would not
	// commit a write at its halt until the EXPLAIN ends: refused.
	e := mustPrepare(t, conn, "EXPLAIN INSERT INTO u VALUES(2)")
	defer e.Close()
	if ok, err := e.Step(); !ok || err != nil {
		t.Fatalf("EXPLAIN INSERT: Step = %v, %v", ok, err)
	}
	before, _ = os.ReadFile(db)
	if err := conn.Exec("INSERT INTO u VALUES(3)"); !strings.HasPrefix(errString(err), "unsupported: writing while an EXPLAIN of a write") {
		t.Errorf("INSERT while EXPLAIN INSERT runs: %v", err)
	}
	if after, _ := os.ReadFile(db); !bytes.Equal(before, after) {
		t.Errorf("the file changed under EXPLAIN INSERT")
	}
}
