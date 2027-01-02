package sqlite3utils_test

import (
	"bytes"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vfs"
)

var (
	txSeeds = flag.Int("txseeds", 60, "random scripts of TestTransactionsRandom")
	txFrom  = flag.Int("txfrom", 0, "the first seed of TestTransactionsRandom")
)

// TestTransactionSyntax compares the error of each statement, and the
// opcodes of those there is none for.
func TestTransactionSyntax(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "CREATE TABLE t(a);")
	conn := openConn(t, db)
	for _, sql := range []string{
		"BEGIN", "begin;", "BEGIN DEFERRED", "BEGIN IMMEDIATE", "BEGIN EXCLUSIVE", "BEGIN TRANSACTION", "BEGIN IMMEDIATE TRANSACTION x",
		"BEGIN TRANSACTION 'x y'", "BEGIN TRANSACTION immediate", "BEGIN x", "BEGIN DEFERRED IMMEDIATE", "BEGIN TRANSACTION x y", "BEGIN TRANSACTION 1",
		"COMMIT", "COMMIT TRANSACTION", "COMMIT TRANSACTION x", "COMMIT x", "COMMIT TO a", "END", "END TRANSACTION x", "END x",
		"ROLLBACK", "ROLLBACK TRANSACTION", "ROLLBACK TRANSACTION x", "ROLLBACK x",
		"SAVEPOINT a", "SAVEPOINT 'a'", "SAVEPOINT [a b]", `SAVEPOINT "a"`, "SAVEPOINT savepoint", "SAVEPOINT", "SAVEPOINT 1", "SAVEPOINT a.b", "SAVEPOINT a b",
		"SAVEPOINT select", "SAVEPOINT indexed", "SAVEPOINT x'00'",
		"RELEASE a", "RELEASE SAVEPOINT a", "RELEASE savepoint savepoint", "RELEASE savepoint", "RELEASE", "RELEASE TO a", "RELEASE TRANSACTION a",
		"ROLLBACK TO a", "ROLLBACK TO SAVEPOINT a", "ROLLBACK TRANSACTION TO a", "ROLLBACK TRANSACTION x TO SAVEPOINT a", "ROLLBACK TO", "ROLLBACK TO SAVEPOINT",
		"ROLLBACK TRANSACTION x y TO a", "ROLLBACK SAVEPOINT a", "/* c */ \n BEGIN /* e */ IMMEDIATE",
	} {
		_, want, _ := strings.Cut(strings.TrimSpace(sqlitecli.Steps(t, db, "prepare s EXPLAIN "+strings.ReplaceAll(sql, "\n", "\r")+"\n")), "s error: ")
		st, err := conn.Prepare("EXPLAIN " + sql)
		if got := errString(err); got != want {
			t.Errorf("%s: err = %q, sqlite3 %q", sql, got, want)
		}
		if err != nil || want != "" {
			continue
		}
		var got []string
		for {
			ok, err := st.Step()
			if err != nil {
				t.Fatal(err)
			}
			if !ok {
				break
			}
			got = append(got, st.Column(1).TextString())
		}
		st.Close()
		out := strings.Split(strings.TrimSpace(sqlitecli.Run(t, db, ".mode list\n.explain off\nEXPLAIN "+sql+";")), "\n")
		for i, l := range out {
			out[i] = strings.Split(l, "|")[1]
		}
		if g, w := strings.Join(got, " "), strings.Join(out, " "); g != w {
			t.Errorf("%s:\n got %s\nwant %s", sql, g, w)
		}
	}
}

const (
	txSmall = "CREATE TABLE t(a INTEGER PRIMARY KEY, b); INSERT INTO t VALUES(1, 'one'), (2, 'two'), (3, 'three'), (5, 'five');" +
		"CREATE TABLE u(x); INSERT INTO u VALUES(10), (20); CREATE TABLE n(a INTEGER PRIMARY KEY, b NOT NULL); CREATE TABLE s(a, b); INSERT INTO s SELECT a, b FROM t;"
	txBig = "PRAGMA page_size=512; CREATE TABLE t(a INTEGER PRIMARY KEY, b); " +
		"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 400) " +
		"INSERT INTO t SELECT i, printf('%0*d', 20 + i % 70 * (i % 7), i) FROM c; CREATE TABLE u(x); CREATE TABLE n(a INTEGER PRIMARY KEY, b NOT NULL);" +
		"INSERT INTO n SELECT a, b FROM t WHERE a%3=0; CREATE TABLE s(a, b); INSERT INTO s SELECT a, b FROM t;"
)

// show steps a query of each table through.
func show(tables ...string) []string {
	var s []string
	for _, t := range tables {
		s = append(s, "prepare q SELECT count(*), max(rowid), min(rowid), changes(), total_changes(), last_insert_rowid() FROM "+t, "step q", "finalize q")
	}
	return s
}

// counters steps a query of what the connection counts through.
var counters = []string{"prepare q SELECT changes(), total_changes(), last_insert_rowid()", "step q", "finalize q"}

func ex(sql ...string) []string {
	for i, s := range sql {
		sql[i] = "exec " + s
	}
	return sql
}

func TestTransactions(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	const many = "INSERT INTO t(b) SELECT b || b || b FROM s"
	cases := []interleaveCase{
		{"commit", txSmall, ex("BEGIN", "INSERT INTO t VALUES(4, 'four')", "DELETE FROM u", "COMMIT", "INSERT INTO u VALUES(1)")},
		{"commit: a change of each kind once", txBig, ex("BEGIN", "DELETE FROM t WHERE a > 100", "CREATE TABLE v(x)", "INSERT INTO v SELECT b FROM t", "END")},
		{"rollback", txBig, lines(ex("BEGIN", "DELETE FROM t WHERE a > 100", "CREATE TABLE v(x)", "ROLLBACK"), show("t"), ex("INSERT INTO v VALUES(1)", "CREATE TABLE w(x)"))},
		{"misplaced", txSmall, ex("COMMIT", "ROLLBACK", "RELEASE a", "ROLLBACK TO a", "BEGIN", "BEGIN", "SAVEPOINT a", "BEGIN IMMEDIATE", "RELEASE b",
			"ROLLBACK TO b", "INSERT INTO u VALUES(1)", "COMMIT", "COMMIT", "RELEASE a")},
		{"empty transactions", txSmall, ex("BEGIN", "COMMIT", "BEGIN IMMEDIATE", "COMMIT", "BEGIN EXCLUSIVE", "ROLLBACK", "SAVEPOINT a", "RELEASE a", "SAVEPOINT a", "ROLLBACK TO a", "COMMIT")},
		{"names", txSmall, ex("SAVEPOINT 'Ab'", "INSERT INTO u VALUES(1)", "SAVEPOINT aB", "INSERT INTO u VALUES(2)", "ROLLBACK TO [AB]", "RELEASE \"ab\"", "RELEASE ab", "RELEASE ab",
			"SAVEPOINT é", "RELEASE É", "RELEASE é")},
		{"failed statement", txSmall, lines(ex("BEGIN", "INSERT INTO u VALUES(1)", "INSERT INTO t VALUES(7, 'x'), (8, 'y'), (1, 'dup')", "INSERT INTO t VALUES(1, 'dup')", "INSERT INTO n VALUES(1, 1), (2, NULL)"),
			show("t", "u", "n"), ex("COMMIT"))},
		{"failed statement, big", txBig, lines(ex("BEGIN", "UPDATE n SET b = 'q'", "UPDATE n SET b = CASE WHEN a < 300 THEN b || b END", "INSERT INTO n SELECT a + 100, b FROM t"), show("t", "n"), ex("COMMIT"))},
		{"savepoints", txBig, lines(ex("BEGIN", "DELETE FROM t WHERE a%3=0", "SAVEPOINT a", many, "SAVEPOINT b", "DELETE FROM t WHERE a%2=0", "ROLLBACK TO b"), show("t"),
			ex("UPDATE t SET b = 'x' WHERE a%5=0", "RELEASE b"), show("t"), ex("ROLLBACK TO a"), show("t"), ex("INSERT INTO u VALUES(1)", "ROLLBACK TO a", "ROLLBACK TO a", "COMMIT"))},
		{"savepoint alone", txBig, lines(ex("SAVEPOINT a", "DELETE FROM t WHERE a%3=0", "ROLLBACK TO a"), show("t"), ex("INSERT INTO u VALUES(1)", "SAVEPOINT b", many, "ROLLBACK TO b", "RELEASE a", "COMMIT"))},
		{"savepoint alone, rolled back and released", txBig, ex("SAVEPOINT a", many, "ROLLBACK TO a", "RELEASE a", "INSERT INTO u VALUES(1)")},
		{"savepoint shrinks the file", txBig, ex("BEGIN", "SAVEPOINT a", many, many, many, "ROLLBACK TO a", "INSERT INTO u VALUES(1)", "COMMIT")},
		{"savepoint frees pages", txBig, ex("BEGIN", "SAVEPOINT a", "DELETE FROM t", "SAVEPOINT b", "INSERT INTO n SELECT a + 1000, b FROM s", "ROLLBACK TO b", "INSERT INTO u VALUES(1)", "ROLLBACK TO a", "DELETE FROM n", "COMMIT")},
		{"schema and savepoints", txSmall, lines(ex("BEGIN", "CREATE TABLE v(x)", "SAVEPOINT a", "CREATE TABLE w(x)", "INSERT INTO w VALUES(1)", "ROLLBACK TO a", "INSERT INTO w VALUES(1)", "INSERT INTO v VALUES(1)",
			"CREATE TABLE w(x, y)", "INSERT INTO w VALUES(1, 2)", "COMMIT"), show("w", "v"))},
		{"tables with indexes and savepoints", txSmall, lines(ex("BEGIN", "CREATE TABLE v(x UNIQUE, y)", "INSERT INTO v VALUES(1, 2)", "SAVEPOINT a", "CREATE TABLE w(x PRIMARY KEY, y UNIQUE)", "INSERT INTO w VALUES(1, 2)",
			"ROLLBACK TO a", "INSERT INTO w VALUES(1, 2)", "CREATE TABLE w(x, y UNIQUE)", "INSERT INTO w VALUES(1, 2), (1, 3)", "INSERT INTO w VALUES(5, 3)", "INSERT INTO v VALUES(1, 3)", "COMMIT"), show("v", "w"))},
		{"indexes and savepoints", txBig, lines(ex("BEGIN", "CREATE INDEX i ON t(b)", "SAVEPOINT a", "CREATE UNIQUE INDEX j ON s(b, a)", "DELETE FROM s WHERE a%3=0", "ROLLBACK TO a", "INSERT INTO s VALUES(1, 2)",
			"CREATE INDEX j ON s(a)", "UPDATE s SET a = a + 1 WHERE a > 390", "DELETE FROM t WHERE b > '1'", "COMMIT"), show("s"))},
		{"indexes rolled back", txBig, lines(ex("BEGIN", "CREATE INDEX i ON t(b)", "CREATE INDEX j ON s(b DESC)", "UPDATE t SET b = a", "ROLLBACK", "CREATE INDEX i ON s(b)", "INSERT INTO s VALUES(1, 2)"), show("s"))},
		{"a unique index that fails", txBig, lines(ex("BEGIN", "INSERT INTO s SELECT a, b FROM t WHERE a = 200", "CREATE UNIQUE INDEX i ON s(b)", "INSERT INTO u VALUES(1)", "CREATE INDEX i ON s(b)", "COMMIT"), show("s"))},
		{"a reader goes on after an index is made", txBig, lines([]string{"prepare r SELECT a, b FROM t", "prepare w INSERT INTO t VALUES(1000, 1)"}, read(20), ex("CREATE INDEX i ON t(b)"), read(2), []string{"step w"}, ex("DELETE FROM t WHERE a > 30"), read(3))},
		{"tables with indexes rolled back", txBig, lines(ex("BEGIN", "CREATE TABLE v(x UNIQUE, y UNIQUE)", "INSERT INTO v SELECT a, b FROM t", "ROLLBACK", "INSERT INTO v VALUES(1, 2)", "CREATE TABLE v(x UNIQUE)", "INSERT INTO v VALUES(1)"), show("v"))},
		{"schema: a prepared statement", txSmall, ex("BEGIN", "CREATE TABLE v(x, y)")},
		{"schema: the same cookie again", txSmall, []string{"exec SAVEPOINT a", "exec CREATE TABLE v(x)", "prepare w INSERT INTO v VALUES(1)", "exec ROLLBACK TO a",
			"exec CREATE TABLE z(q, r)", "step w", "exec CREATE TABLE v(x, y)", "step w", "reset w", "exec RELEASE a"}},
		{"a reader goes on after a rollback", txBig, lines([]string{"prepare r SELECT a, b FROM t", "exec BEGIN"}, read(20), ex("DELETE FROM t WHERE a > 10 AND a < 200"), read(2), ex("ROLLBACK"), read(3))},
		{"a reader goes on after a savepoint", txBig, lines([]string{"prepare r SELECT a, b FROM t", "exec BEGIN", "exec INSERT INTO u VALUES(1)", "exec SAVEPOINT a"}, read(20),
			ex("DELETE FROM t WHERE a > 10 AND a < 200"), read(2), ex("ROLLBACK TO a"), read(3), ex("INSERT INTO u VALUES(1)", "COMMIT"), read(3))},
		{"a reader stops after the schema is rolled back", txBig, lines([]string{"prepare r SELECT a, b FROM t", "exec BEGIN"}, read(20), ex("CREATE TABLE v(x)"), read(2), ex("ROLLBACK"), read(3), ex("INSERT INTO u VALUES(1)"))},
		{"a reader and a savepoint with the schema", txBig, lines([]string{"prepare r SELECT a, b FROM t", "exec BEGIN", "exec SAVEPOINT a"}, read(20), ex("CREATE TABLE v(x)"), read(2), ex("ROLLBACK TO a"), read(3),
			ex("INSERT INTO u VALUES(1)", "COMMIT"))},
		{"a reader before the transaction", txBig, lines([]string{"prepare r SELECT a, b FROM t"}, read(5), ex("BEGIN", "DELETE FROM t WHERE a > 50", "COMMIT"), read(2), ex("BEGIN IMMEDIATE", "ROLLBACK"), read(2))},
		{"a reader of the new file", "", lines(ex("SAVEPOINT a", "CREATE TABLE v(x)", "ROLLBACK TO a", "CREATE TABLE w(x)", "INSERT INTO w VALUES(1)", "RELEASE a"), show("w"))},
		{"a new file rolled back", "", lines(ex("BEGIN", "CREATE TABLE v(x)", "ROLLBACK", "BEGIN IMMEDIATE", "COMMIT", "SAVEPOINT a", "CREATE TABLE v(x)", "INSERT INTO v VALUES(1)", "ROLLBACK TO a", "RELEASE a"))},
		{"begin a new file", "", ex("BEGIN IMMEDIATE", "COMMIT")},
		{"begin a new file, exclusive", "", ex("BEGIN EXCLUSIVE", "SAVEPOINT a", "CREATE TABLE v(x)", "ROLLBACK TO a", "COMMIT")},
		{"an EXPLAIN of a write runs", txSmall, []string{"prepare e EXPLAIN INSERT INTO u VALUES(2)", "step e", "exec INSERT INTO u VALUES(3)", "exec INSERT INTO t VALUES(1, 2)", "exec COMMIT", "exec SAVEPOINT a", "exec BEGIN",
			"exec INSERT INTO u VALUES(4)", "exec COMMIT", "exec SAVEPOINT a", "exec RELEASE a", "reset e", "exec COMMIT", "exec INSERT INTO u VALUES(5)"}},
		{"an EXPLAIN of a write runs, then ends", txSmall, []string{"prepare e EXPLAIN INSERT INTO u VALUES(2)", "step e", "exec INSERT INTO u VALUES(3)", "exec CREATE TABLE v(x)", "reset e", "exec ROLLBACK"}},
		{"an EXPLAIN of a write runs, then a rollback", txSmall, []string{"prepare e EXPLAIN INSERT INTO u VALUES(2)", "step e", "exec BEGIN", "exec INSERT INTO u VALUES(3)", "exec ROLLBACK", "step e", "finalize e", "exec INSERT INTO u VALUES(5)"}},
		{"an EXPLAIN of a write, a failure in a transaction", txSmall, []string{"prepare e EXPLAIN INSERT INTO u VALUES(2)", "step e", "exec INSERT INTO u VALUES(3)", "exec INSERT INTO n VALUES(3, 1), (4, NULL)", "exec SELECT 1", "reset e"}},
		{"EXPLAIN of a transaction", txSmall, []string{"prepare e EXPLAIN BEGIN IMMEDIATE", "step e", "exec INSERT INTO u VALUES(3)", "finalize e", "exec COMMIT", "prepare e EXPLAIN COMMIT", "step e", "exec BEGIN", "exec INSERT INTO u VALUES(1)", "exec COMMIT", "reset e"}},
		{"statements run again", txSmall, []string{"prepare b BEGIN", "prepare c COMMIT", "prepare w INSERT INTO u VALUES(7)", "step b", "step w", "step c", "step b", "step b", "reset b", "step w", "step c", "step c", "reset c", "step w"}},
		{"changes counted", txSmall, lines(counters, ex("CREATE TABLE v(x UNIQUE, y)", "CREATE INDEX vy ON v(y)"), counters, ex("INSERT INTO v SELECT a, b FROM t"), counters, ex("INSERT INTO v VALUES(9, 9), (1, 2)"), counters,
			ex("UPDATE v SET y = 1 WHERE x > 1"), counters, ex("DELETE FROM v WHERE x = 5"), counters, ex("DELETE FROM v WHERE x = 5"), counters, ex("DELETE FROM v"), counters, ex("BEGIN", "INSERT INTO v VALUES(1, 2), (2, 3)", "SAVEPOINT a", "INSERT INTO v VALUES(1, 2)"), counters,
			ex("INSERT INTO v VALUES(4, 2)", "ROLLBACK TO a"), counters, ex("ROLLBACK"), counters, ex("SELECT 1", "CREATE TABLE z(x)"), counters, ex("INSERT INTO u SELECT total_changes() FROM t", "INSERT INTO u SELECT last_insert_rowid() + changes() FROM t"), counters, ex("EXPLAIN SELECT 1"), counters, ex("EXPLAIN DELETE FROM t"), counters)},
		{"changes of many pages", txBig, lines(ex("CREATE INDEX i ON t(b)", "DELETE FROM t"), counters, ex("DELETE FROM n WHERE a > 50"), counters, ex("UPDATE s SET b = a"), counters)},
		{"changes read by a statement compiled again", txSmall, lines([]string{"prepare w INSERT INTO t(b) SELECT changes() FROM u"}, ex("INSERT INTO s VALUES(1, 2), (3, 4), (5, 6)", "CREATE TABLE v(x)"), []string{"step w", "prepare q SELECT b FROM t ORDER BY a DESC LIMIT 1", "step q", "finalize q"}, counters)},
		{"changes of a statement compiled again", txSmall, lines([]string{"prepare w INSERT INTO u VALUES(1)"}, ex("INSERT INTO u VALUES(1), (2)", "CREATE TABLE v(x)"), counters, []string{"step w"}, counters, []string{"prepare w2 DELETE FROM v"}, ex("UPDATE u SET x = 3", "INSERT INTO v VALUES(1), (2)", "CREATE TABLE z(x)"), counters, []string{"step w2"}, counters,
			[]string{"prepare e EXPLAIN INSERT INTO u VALUES(1)", "step e"}, counters, []string{"reset e"}, counters)},
		{"left open", txSmall, ex("BEGIN", "INSERT INTO u VALUES(1)")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runInterleave(t, c)
			c.name += ", small cache"
			runInterleaveIn(t, c, 10)
		})
	}
}

// txScript makes a random script of statements in and out of transactions.
func txScript(rnd *rand.Rand) []string {
	// Something is read first: until a connection has, sqlite3 takes any
	// file for one that was empty, and ROLLBACK TO the savepoint that began
	// the transaction empties it (BTS_INITIALLY_EMPTY). This package keeps
	// the data.
	s := show("t")
	add := func(f string, a ...any) { s = append(s, fmt.Sprintf(f, a...)) }
	pick := func(l ...string) string { return l[rnd.Intn(len(l))] }
	names := []string{"a", "b", "c"}
	tables := 0
	prepared := map[string]bool{}
	for range 15 + rnd.Intn(45) {
		if rnd.Intn(3) == 0 {
			s = append(s, counters...)
		}
		k, k2 := rnd.Intn(450), rnd.Intn(450)
		switch rnd.Intn(24) {
		case 0, 1:
			add("exec BEGIN%s", pick("", "", " IMMEDIATE", " EXCLUSIVE"))
		case 2:
			add("exec COMMIT")
		case 3:
			add("exec ROLLBACK")
		case 4, 5, 6:
			add("exec SAVEPOINT %s", pick(names...))
		case 7, 8:
			add("exec RELEASE %s", pick(names...))
		case 9, 10, 11:
			add("exec ROLLBACK TO %s", pick(names...))
		case 12:
			add("exec DELETE FROM %s WHERE a > %d AND a < %d", pick("t", "n"), min(k, k2), max(k, k2))
		case 13:
			add("exec INSERT INTO %s(b) SELECT b || b FROM s WHERE a < %d", pick("t", "n"), k)
		case 14:
			add("exec UPDATE %s SET b = %s WHERE a %% %d = 0", pick("t", "n"), pick("'x'", "b || b", "a || 'zzzzzzzz'"), 1+k%9)
		case 15:
			add("exec UPDATE n SET b = CASE WHEN a < %d THEN 'y' || b END", k)
		case 16:
			add("exec INSERT INTO n SELECT a + %d, b FROM t", k)
		case 17:
			tables++
			add("exec CREATE TABLE v%d(x, y%d)", rnd.Intn(4), tables)
		case 18:
			add("exec INSERT INTO v%d(x) SELECT b FROM t WHERE a < %d", rnd.Intn(4), k)
		case 19:
			add("exec DELETE FROM %s", pick("t", "n", "u", "v1"))
		case 20, 21:
			n := pick("r", "s")
			if !prepared[n] {
				prepared[n] = true
				add("prepare %s SELECT a, b FROM %s", n, pick("t", "n"))
			}
			for range 1 + rnd.Intn(8) {
				add("step %s", n)
			}
		case 22:
			if n := pick("r", "s"); prepared[n] {
				add("reset %s", n)
			}
		case 23:
			if !prepared["e"] {
				prepared["e"] = true
				add("prepare e EXPLAIN %s", pick("INSERT INTO u VALUES(1)", "SELECT a FROM t", "BEGIN IMMEDIATE", "COMMIT"))
			}
			add("%s e", pick("step", "reset"))
		}
	}
	s = append(s, show("t", "n")...)
	if rnd.Intn(4) > 0 {
		add("exec COMMIT")
	}
	return s
}

// TestTransactionsRandom runs random scripts, with page caches of several
// sizes, so that some pages are written before the end.
func TestTransactionsRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *txFrom; seed < *txFrom+*txSeeds; seed++ {
		rnd := rand.New(rand.NewSource(int64(seed)))
		setup, cache := []string{txBig, txBig, txSmall}[rnd.Intn(3)], []int{0, 10, 30}[rnd.Intn(3)]
		c := interleaveCase{fmt.Sprintf("seed %d", seed), setup, txScript(rnd)}
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runInterleaveIn(t, c, cache)
		})
	}
}

// TestTransactionLocks runs transactions while sqlite3 has the file, against
// another sqlite3, and steps again what found it locked.
func TestTransactionLocks(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	const read, write = "BEGIN; SELECT 1 FROM t LIMIT 0;", "BEGIN IMMEDIATE;"
	for _, c := range []struct {
		name, hold    string
		before, after []string // while the lock is held, and then
	}{
		{"begin", write, ex("BEGIN", "INSERT INTO u VALUES(1)", "INSERT INTO u VALUES(2)", "COMMIT", "BEGIN IMMEDIATE", "BEGIN EXCLUSIVE"), ex("BEGIN EXCLUSIVE", "INSERT INTO u VALUES(3)", "COMMIT")},
		{"begin exclusive with a reader", read, []string{"prepare b BEGIN EXCLUSIVE", "step b", "step b"}, []string{"step b", "exec INSERT INTO u VALUES(3)", "exec COMMIT"}},
		{"begin exclusive, both reading", read, []string{"prepare r SELECT a FROM t", "step r", "prepare b BEGIN EXCLUSIVE", "step b", "reset b", "step r", "exec BEGIN EXCLUSIVE", "reset r"},
			ex("BEGIN IMMEDIATE", "INSERT INTO u VALUES(3)", "COMMIT")},
		{"commit", read, []string{"exec BEGIN", "exec INSERT INTO u VALUES(1)", "prepare c COMMIT", "step c", "step c", "reset c", "exec INSERT INTO u VALUES(2)", "step c"}, []string{"step c", "exec INSERT INTO u VALUES(3)"}},
		{"commit, given up", read, ex("BEGIN", "INSERT INTO u VALUES(1)", "COMMIT", "COMMIT", "ROLLBACK"), ex("COMMIT", "INSERT INTO u VALUES(3)")},
		{"commit without a change", read, ex("BEGIN IMMEDIATE", "COMMIT", "UPDATE u SET x=1 WHERE x=77", "COMMIT", "ROLLBACK", "UPDATE u SET x=1 WHERE x=77"), ex("BEGIN IMMEDIATE", "COMMIT")},
		{"release", read, []string{"exec SAVEPOINT a", "exec INSERT INTO u VALUES(1)", "prepare c RELEASE a", "step c", "exec SAVEPOINT b", "reset c", "exec ROLLBACK TO a", "step c", "reset c", "exec INSERT INTO u VALUES(2)"}, []string{"step c", "exec INSERT INTO u VALUES(3)"}},
		{"a waiting write", write, []string{"prepare w INSERT INTO u VALUES(1)", "step w", "exec INSERT INTO u VALUES(2)", "exec BEGIN", "exec COMMIT", "exec SAVEPOINT a"}, []string{"exec INSERT INTO u VALUES(3)", "step w", "exec COMMIT", "exec INSERT INTO u VALUES(4)"}},
		{"a waiting write is reset", write, []string{"prepare w INSERT INTO u VALUES(1)", "step w"}, []string{"exec INSERT INTO u VALUES(3)", "exec INSERT INTO t VALUES(8, 8)", "reset w", "exec COMMIT", "exec INSERT INTO u VALUES(4)"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			sqlitecli.StepsBin(t)
			var out, files []string
			for _, run := range []func(db string) stepper{
				func(db string) stepper { return startSteps(t, db) },
				func(db string) stepper { return &goStepper{t: t, conn: openConn(t, db)} },
			} {
				db := sqlitecli.NewDB(t, txSmall)
				holder := startShell(t, db)
				st := run(db)
				o := st.run(show("t")) // both have read the schema
				holder.do(c.hold)
				o += st.run(c.before)
				// What the other can do shows the locks held.
				o += "holder: " + holder.do("UPDATE t SET b='theirs' WHERE a=1; COMMIT;") + "\n"
				o += st.run(c.after)
				out = append(out, errNumber.ReplaceAllString(o, ""))
				files = append(files, string(readFile(t, db)))
			}
			if out[0] != out[1] {
				t.Errorf("got:\n%s\nwant:\n%s", out[1], out[0])
			}
			if files[0] != files[1] {
				t.Errorf("the files differ (%d and %d bytes)", len(files[1]), len(files[0]))
			}
		})
	}
}

// TestRollbackBeforeReading is what TestTransactionsRandom leaves out.
func TestRollbackBeforeReading(t *testing.T) {
	t.Parallel()
	db := sqlitecli.NewDB(t, txSmall)
	conn := openConn(t, db)
	mustExec(t, conn, "SAVEPOINT a")
	if err := conn.Exec("BEGIN IMMEDIATE"); errString(err) != "cannot start a transaction within a transaction" {
		t.Errorf("BEGIN IMMEDIATE: %v", err)
	}
	mustExec(t, conn, "ROLLBACK TO a; RELEASE a")
	if got := sqlitecli.Run(t, db, "PRAGMA integrity_check; SELECT count(*) FROM t;"); got != "ok\n4\n" {
		t.Errorf("sqlite3 reads %q", got)
	}
}

// tempFS counts the temporary files, and fails to make one with err.
type tempFS struct {
	vfs.VFS
	made int
	err  error
}

func (f *tempFS) CreateTemp() (vfs.File, error) {
	if f.made++; f.err != nil {
		return nil, f.err
	}
	return f.VFS.CreateTemp()
}

// TestSubJournalFile: what savepoints need goes to a temporary file once it
// is larger than 64 KB, without which the statement fails.
func TestSubJournalFile(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{os.ErrPermission, "unable to open database file"},
		{vfs.ErrNoTempDir, "disk I/O error"},
	} {
		db := sqlitecli.NewDB(t, tableSetup(1024, 400, "i", "700"))
		fs := &tempFS{VFS: vfs.OS, err: c.err}
		conn, err := sqlite.OpenVFS(fs, db, 0)
		if err != nil {
			t.Fatal(err)
		}
		before := readFile(t, db)
		mustExec(t, conn, "BEGIN; UPDATE t SET b='x' || b; SAVEPOINT a; UPDATE t SET b='y' WHERE a<30")
		if fs.made != 0 {
			t.Errorf("a temporary file for a few pages")
		}
		if err := conn.Exec("UPDATE t SET b='z' || b"); errString(err) != c.want {
			t.Errorf("err = %q, want %q", errString(err), c.want)
		}
		if fs.made == 0 {
			t.Errorf("no temporary file")
		}
		if c.want == "disk I/O error" {
			// The transaction is over.
			if err := conn.Exec("COMMIT"); errString(err) != "cannot commit - no transaction is active" {
				t.Errorf("COMMIT: %v", err)
			}
			if !bytes.Equal(before, readFile(t, db)) {
				t.Errorf("the file changed")
			}
		} else {
			mustExec(t, conn, "ROLLBACK TO a; COMMIT")
			if got := sqlitecli.Run(t, db, "PRAGMA integrity_check; SELECT count(*) FROM t WHERE b LIKE 'x%';"); got != "ok\n"+sqlitecli.Run(t, db, "SELECT count(*) FROM t;") {
				t.Errorf("sqlite3 reads %q", got)
			}
		}
		conn.Close()
	}
}

// TestRefusedInTransaction: where this package gives up partway through a
// write, the whole transaction is undone and over.
func TestRefusedInTransaction(t *testing.T) {
	t.Parallel()
	for _, cache := range []int{0, 10} {
		db := sqlitecli.NewDB(t, txBig+"CREATE TABLE m(x); INSERT INTO m(rowid, x) VALUES(9223372036854775807, 1);")
		before := readFile(t, db)
		conn, err := sqlite.OpenVFS(vfs.OS, db, cache)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, conn, "BEGIN; DELETE FROM t WHERE a%2=0; SAVEPOINT a; INSERT INTO t(b) SELECT b||b||b FROM s; ROLLBACK TO a; CREATE TABLE v(x)")
		if err := conn.Exec("INSERT INTO m SELECT b FROM t"); !strings.HasPrefix(errString(err), "unsupported:") {
			t.Fatalf("err = %v", err)
		}
		if !bytes.Equal(before, readFile(t, db)) {
			t.Errorf("cache %d: the file changed", cache)
		}
		if err := conn.Exec("COMMIT"); errString(err) != "cannot commit - no transaction is active" {
			t.Errorf("COMMIT: %v", err)
		}
		// Refused before anything is written, a statement fails alone.
		mustExec(t, conn, "BEGIN; CREATE TABLE v(x)")
		if err := conn.Exec("DROP TABLE v"); !strings.HasPrefix(errString(err), "unsupported:") {
			t.Fatalf("err = %v", err)
		}
		mustExec(t, conn, "INSERT INTO v VALUES(1); COMMIT")
		conn.Close()
		if got := sqlitecli.Run(t, db, "PRAGMA integrity_check; SELECT count(*) FROM v;"); got != "ok\n1\n" {
			t.Errorf("sqlite3 reads %q", got)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(db), "test.db-journal")); err == nil {
			t.Errorf("a journal is left")
		}
	}
}

// TestRefusedAfterRandom refuses a write after random ones in a transaction:
// the file is as it was, though pages were written early and savepoints
// rolled back.
func TestRefusedAfterRandom(t *testing.T) {
	t.Parallel()
	// Free pages are used again without going into the journal.
	setup := sqlitecli.NewDB(t, txBig+"CREATE TABLE m(x); INSERT INTO m(rowid, x) VALUES(9223372036854775807, 1); DELETE FROM t WHERE a > 100;")
	before := readFile(t, setup)
	for seed := range 200 {
		db := filepath.Join(t.TempDir(), "test.db")
		if err := os.WriteFile(db, before, 0o644); err != nil {
			t.Fatal(err)
		}
		rnd := rand.New(rand.NewSource(int64(seed)))
		conn, err := sqlite.OpenVFS(vfs.OS, db, []int{10, 15, 30}[seed%3])
		if err != nil {
			t.Fatal(err)
		}
		var script []string
		for _, l := range txScript(rnd) {
			sql, ok := strings.CutPrefix(l, "exec ")
			if ok && sql != "COMMIT" && sql != "ROLLBACK" {
				script = append(script, sql)
			}
		}
		mustExec(t, conn, "BEGIN; UPDATE t SET b='q'")
		for _, sql := range script {
			_ = conn.Exec(sql) // may fail, as for a savepoint there is not
		}
		if err := conn.Exec("INSERT INTO m SELECT b FROM s"); !strings.HasPrefix(errString(err), "unsupported:") {
			t.Fatalf("seed %d: err = %v", seed, err)
		}
		if !bytes.Equal(before, readFile(t, db)) {
			t.Errorf("seed %d: the file changed\n%s", seed, strings.Join(script, "\n"))
		}
		conn.Close()
	}
}

// fullFile is a temporary file on a full disk.
type fullFile struct{ vfs.File }

func (fullFile) WriteAt([]byte, int64) (int, error) { return 0, syscall.ENOSPC }

type fullTempFS struct{ vfs.VFS }

func (f fullTempFS) CreateTemp() (vfs.File, error) {
	t, err := f.VFS.CreateTemp()
	return fullFile{t}, err
}

// TestTempFull: when there is no room for what a statement needs to be
// undone, the statement alone is undone if it can be (sqlite3VdbeHalt), and
// otherwise the transaction.
func TestTempFull(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ sql, commit string }{
		{"UPDATE n SET b = CASE WHEN a > 0 THEN b || 'z' END", ""},
		{"UPDATE t SET b = b || 'z'", "cannot commit - no transaction is active"},
	} {
		db := sqlitecli.NewDB(t, tableSetup(1024, 400, "i", "700")+"CREATE TABLE n(a INTEGER PRIMARY KEY, b NOT NULL); INSERT INTO n SELECT a, b FROM t;")
		conn, err := sqlite.OpenVFS(fullTempFS{vfs.OS}, db, 0)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, conn, "BEGIN; UPDATE t SET b='x' || b; UPDATE n SET b='x' || b; SAVEPOINT a")
		if err := conn.Exec(c.sql); errString(err) != "database or disk is full" {
			t.Errorf("%s: %v", c.sql, err)
		}
		if err := conn.Exec("COMMIT"); errString(err) != c.commit {
			t.Errorf("%s: COMMIT: %v", c.sql, err)
		}
		want := "ok\n800\n"
		if c.commit != "" {
			want = "ok\n0\n"
		}
		if got := sqlitecli.Run(t, db, "PRAGMA integrity_check; SELECT (SELECT count(*) FROM t WHERE b GLOB 'x*[^z]') + (SELECT count(*) FROM n WHERE b GLOB 'x*[^z]');"); got != want {
			t.Errorf("%s: sqlite3 reads %q, want %q", c.sql, got, want)
		}
		conn.Close()
	}
}

var malformedAt = regexp.MustCompile(`malformed: .*\n`)

// TestCorruptInTransaction: once a transaction finds the file corrupt, it
// can only be rolled back (SQLITE_CorruptRdOnly).
func TestCorruptInTransaction(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for i, script := range [][]string{
		ex("BEGIN", "INSERT INTO u VALUES(1)", "DELETE FROM t WHERE a = 1", "INSERT INTO u VALUES(2)", "SELECT x FROM u", "SAVEPOINT a", "COMMIT", "COMMIT", "INSERT INTO u VALUES(3)"),
		ex("BEGIN", "INSERT INTO u VALUES(1)", "SELECT a FROM t", "INSERT INTO u VALUES(2)", "ROLLBACK", "INSERT INTO u VALUES(3)"),
		ex("SAVEPOINT a", "INSERT INTO u VALUES(1)", "SELECT a FROM t", "ROLLBACK TO a", "INSERT INTO u VALUES(2)", "RELEASE a", "RELEASE a", "ROLLBACK", "INSERT INTO u VALUES(3)"),
		ex("SELECT a FROM t", "BEGIN", "INSERT INTO u VALUES(2)", "COMMIT"),
	} {
		var out []string
		var files [][]byte
		for _, run := range []func(db string) stepper{
			func(db string) stepper { return startSteps(t, db) },
			func(db string) stepper { return &goStepper{t: t, conn: openConn(t, db)} },
		} {
			db := sqlitecli.NewDB(t, txSmall)
			b := readFile(t, db)
			b[4096] = 0xff // the root of t
			if err := os.WriteFile(db, b, 0o644); err != nil {
				t.Fatal(err)
			}
			// This package also says where.
			out = append(out, malformedAt.ReplaceAllString(run(db).run(script), "malformed\n"))
			files = append(files, readFile(t, db))
		}
		if out[0] != out[1] || !strings.Contains(out[0], "malformed") {
			t.Errorf("script %d: got:\n%s\nwant:\n%s", i, out[1], out[0])
		}
		if !bytes.Equal(files[0], files[1]) {
			t.Errorf("script %d: the files differ", i)
		}
	}
}

func mustExec(t *testing.T, conn *sqlite.Conn, sql string) {
	t.Helper()
	if err := conn.Exec(sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}
