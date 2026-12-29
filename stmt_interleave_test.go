package sqlite3utils_test

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vfs"
)

// The tests here step statements interleaved on one connection, one of
// them writing while others are running, with sqlite3-steps
// (scripts/steps.c) and with this package, and compare the output and
// the files.

// stepper runs lines of a sqlite3-steps script and returns the output.
type stepper interface {
	run(script []string) string
}

// goStepper is sqlite3-steps on this package.
type goStepper struct {
	t     *testing.T
	conn  *sqlite.Conn
	stmts [16]struct {
		name string
		s    *sqlite.Stmt
	}
}

func (g *goStepper) lookup(name string) int {
	for i, e := range g.stmts {
		if e.s != nil && e.name == name {
			return i
		}
	}
	return -1
}

func (g *goStepper) run(script []string) string {
	g.t.Helper()
	var out strings.Builder
	for _, line := range script {
		cmd, arg, _ := strings.Cut(line, " ")
		if cmd == "exec" {
			if err := g.conn.Exec(arg); err != nil {
				fmt.Fprintf(&out, "exec error: %v\n", err)
			}
			continue
		}
		name, sql, _ := strings.Cut(arg, " ")
		at := g.lookup(name)
		if cmd != "prepare" && cmd != "" && at < 0 {
			fmt.Fprintf(&out, "%s not prepared\n", name)
			continue
		}
		switch cmd {
		case "":
		case "prepare":
			s, err := g.conn.Prepare(sql)
			if err != nil {
				fmt.Fprintf(&out, "%s error: %v\n", name, err)
				continue
			}
			for i := range g.stmts {
				if e := &g.stmts[i]; e.s == nil {
					e.name, e.s = name, s
					break
				}
			}
			fmt.Fprintf(&out, "%s prepared\n", name)
		case "step":
			s := g.stmts[at].s
			ok, err := s.Step()
			switch {
			case err != nil:
				fmt.Fprintf(&out, "%s error: %v\n", name, err)
			case !ok:
				fmt.Fprintf(&out, "%s done\n", name)
			default:
				vals := make([]string, s.ColumnCount())
				for i := range vals {
					vals[i] = stepsValue(g.t, s.Column(i))
				}
				fmt.Fprintf(&out, "%s row: %s\n", name, strings.Join(vals, "|"))
			}
		case "reset":
			if err := g.stmts[at].s.Reset(); err != nil {
				fmt.Fprintf(&out, "%s reset error: %v\n", name, err)
			} else {
				fmt.Fprintf(&out, "%s reset\n", name)
			}
		case "finalize":
			g.stmts[at].s.Close()
			g.stmts[at].s = nil
		default:
			g.t.Fatalf("unknown command %q", line)
		}
	}
	return out.String()
}

// goSteps runs a script on the database at path, with a page cache of cache
// pages (0 for the default).
func goSteps(t *testing.T, path, script string, cache int) string {
	t.Helper()
	conn, err := sqlite.OpenVFS(vfs.OS, path, cache)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	g := &goStepper{t: t, conn: conn}
	out := g.run(strings.Split(script, "\n"))
	for _, e := range g.stmts {
		if e.s != nil {
			e.s.Close()
		}
	}
	return out
}

// cliStepper is a running sqlite3-steps.
type cliStepper struct {
	t   *testing.T
	in  io.WriteCloser
	out *bufio.Reader
}

func startSteps(t *testing.T, db string) *cliStepper {
	t.Helper()
	cmd := exec.Command(sqlitecli.StepsBin(t), db)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		_ = cmd.Wait()
	})
	return &cliStepper{t, in, bufio.NewReader(out)}
}

func (s *cliStepper) run(script []string) string {
	s.t.Helper()
	// A syntax error marks the end of the output.
	const end = "end error: near \"END_\": syntax error\n"
	fmt.Fprintf(s.in, "%s\nprepare end END_\n", strings.Join(script, "\n"))
	var b strings.Builder
	for {
		line, err := s.out.ReadString('\n')
		if err != nil {
			s.t.Fatalf("sqlite3-steps: %v after %q", err, b.String())
		}
		if line == end {
			return b.String()
		}
		b.WriteString(line)
	}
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
	runInterleaveIn(t, c, 0)
}

// runInterleaveIn is runInterleave with page caches of cache pages.
func runInterleaveIn(t *testing.T, c interleaveCase, cache int) {
	t.Helper()
	dir := t.TempDir()
	a, b := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
	sqlitecli.Run(t, b, c.setup)
	data, err := os.ReadFile(b)
	if err != nil && c.setup != "" {
		t.Fatal(err)
	}
	if err := os.WriteFile(a, data, 0o644); err != nil {
		t.Fatal(err)
	}
	script := strings.Join(c.script, "\n") + "\n"
	pragma := ""
	if cache > 0 {
		pragma = fmt.Sprintf("exec PRAGMA cache_size=%d\n", cache)
	}
	want := withoutExplain(sqlitecli.Steps(t, b, pragma+script))
	got := withoutExplain(goSteps(t, a, script, cache))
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
