package sqlite3utils_test

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"maps"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// shell is a sqlite3 shell kept running, so that it holds its locks while
// the test does something else.
type shell struct {
	t   *testing.T
	in  io.WriteCloser
	out *bufio.Reader
}

func startShell(t *testing.T, db string) *shell {
	t.Helper()
	cmd := exec.Command(sqlitecli.Bin(t), "-batch", db)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		_ = cmd.Wait()
	})
	return &shell{t, in, bufio.NewReader(out)}
}

// do runs sql and returns what the shell printed, errors included.
func (s *shell) do(sql string) string {
	s.t.Helper()
	fmt.Fprintf(s.in, "%s\n.print <end>\n", sql)
	var b strings.Builder
	for {
		line, err := s.out.ReadString('\n')
		if err != nil {
			s.t.Fatalf("sqlite3: %v after %q\nsql: %s", err, b.String(), sql)
		}
		if line == "<end>\n" {
			return b.String()
		}
		b.WriteString(line)
	}
}

// must is do for sql that prints nothing.
func (s *shell) must(sql string) {
	s.t.Helper()
	if out := s.do(sql); out != "" {
		s.t.Fatalf("sqlite3: %s\nsql: %s", out, sql)
	}
}

const lockQuery = "SELECT a, b FROM t"

// goLines runs a query of integers and text and returns its rows as the
// shell prints them, or its error.
func goLines(conn *sqlite.Conn, sql string) string {
	var b strings.Builder
	st, err := conn.Prepare(sql)
	if err != nil {
		return "error: " + err.Error()
	}
	defer st.Close()
	for {
		ok, err := st.Step()
		if err != nil {
			return "error: " + err.Error()
		}
		if !ok {
			return b.String()
		}
		for i := range st.ColumnCount() {
			if i > 0 {
				b.WriteByte('|')
			}
			if v := st.Column(i); v.Type == sqlite.Integer {
				fmt.Fprint(&b, v.Int)
			} else {
				// The shell stops at a NUL.
				text, _, _ := bytes.Cut(v.Bytes, []byte{0})
				b.Write(text)
			}
		}
		b.WriteByte('\n')
	}
}

func goLinesIn(db, sql string) string {
	conn, err := sqlite.Open(db)
	if err != nil {
		return "error: " + err.Error()
	}
	defer conn.Close()
	return goLines(conn, sql)
}

func cliLines(t *testing.T, db, sql string) string {
	t.Helper()
	out, msg := sqlitecli.RunErr(t, db, ".mode list --escape off\n"+sql+";\n")
	if msg != "" {
		return "error: " + errNumber.ReplaceAllString(msg, "")
	}
	return out
}

// lockSetup makes a table t of n rows whose b is all of one letter, on many
// pages.
func lockSetup(pageSize, n int) string {
	return fmt.Sprintf("PRAGMA page_size=%d; CREATE TABLE t(a INTEGER PRIMARY KEY, b); "+
		"WITH RECURSIVE c(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM c WHERE i<%d) "+
		"INSERT INTO t SELECT i, replace(printf('%%0100d', 0), '0', 'x') FROM c;", pageSize, n)
}

// halfWritten is a transaction that has written part of its pages to the
// file, the cache being too small for them.
const halfWritten = "PRAGMA cache_size=5; BEGIN; UPDATE t SET b=replace(b, 'x', 'y');"

// errNumber is the result code the shell puts after some messages.
var errNumber = regexp.MustCompile(` \(\d+\)$`)

const locked = "error: database is locked"

// TestReadLocked reads a file while sqlite3 holds each of its locks on it,
// against what another sqlite3 gets.
func TestReadLocked(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	cases := []struct {
		name, hold string
		locked     bool
	}{
		{"shared", "BEGIN; SELECT 1 FROM t LIMIT 0;", false},
		{"reserved", "BEGIN IMMEDIATE; UPDATE t SET b='z';", false},
		{"pending", "BEGIN IMMEDIATE; UPDATE t SET b='z';", true},
		{"exclusive", "BEGIN EXCLUSIVE;", true},
		{"half written", halfWritten, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := sqlitecli.NewDB(t, lockSetup(1024, 500))
			before := cliLines(t, db, lockQuery)
			conn, err := sqlite.Open(db)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			w := startShell(t, db)
			var r *shell
			if c.name == "pending" {
				// A commit that waits for a reader keeps new ones out.
				r = startShell(t, db)
				r.must("BEGIN; SELECT 1 FROM t LIMIT 0;")
			}
			w.must(c.hold)
			if r != nil {
				if out := w.do("COMMIT;"); !strings.Contains(out, "database is locked") {
					t.Fatalf("COMMIT with a reader: %q", out)
				}
			}
			want := before
			if c.locked {
				want = locked
			}
			if got := cliLines(t, db, lockQuery); got != want {
				t.Fatalf("sqlite3 reads %.80q, want %.80q", got, want)
			}
			if got := goLines(conn, lockQuery); got != want {
				t.Errorf("an open connection reads %.80q, want %.80q", got, want)
			}
			late, err := sqlite.Open(db)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer late.Close()
			if got := goLines(late, lockQuery); got != want {
				t.Errorf("a new connection reads %.80q, want %.80q", got, want)
			}
			if c.locked {
				// The syntax is checked before the schema is needed.
				if got := goLines(late, "SELEC 1"); got != `error: near "SELEC": syntax error` {
					t.Errorf("a syntax error is %q", got)
				}
			}
			// The connections go on when the lock is gone.
			w.must("ROLLBACK;")
			for name, conn := range map[string]*sqlite.Conn{"open": conn, "new": late} {
				if got := goLines(conn, lockQuery); got != before {
					t.Errorf("after the lock the %s connection reads %.80q", name, got)
				}
			}
		})
	}
}

// TestReadHoldsLock checks that sqlite3 can read but not commit while a
// query is running here, and can commit when it is over.
func TestReadHoldsLock(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, lockSetup(1024, 100))
	conn, err := sqlite.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	const write = "INSERT INTO t(b) VALUES('new')"
	start := func(conn *sqlite.Conn, sql string) *sqlite.Stmt {
		t.Helper()
		st, err := conn.Prepare(sql)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := st.Step(); !ok || err != nil {
			t.Fatalf("%s: %v, %v", sql, ok, err)
		}
		return st
	}
	canWrite := func(when string, want bool) {
		t.Helper()
		if got := cliLines(t, db, write); (got == "") != want || !want && got != locked {
			t.Errorf("%s: sqlite3 writes: %q", when, got)
		}
	}
	canWrite("idle", true)
	st := start(conn, lockQuery)
	canWrite("reading", false)
	if got := cliLines(t, db, "SELECT count(*) FROM t"); got != "101\n" {
		t.Errorf("sqlite3 reads %q", got)
	}

	// Closing the file elsewhere in the process keeps the lock.
	other, err := sqlite.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	if got := goLines(other, "SELECT a FROM t WHERE a=1"); got != "1\n" {
		t.Errorf("another connection reads %q", got)
	}
	other.Close()
	if _, err := os.ReadFile(db); err != nil {
		t.Fatal(err)
	}
	canWrite("another connection closed", false)

	// Two readers: the lock goes with the last. SELECT 1 does not read.
	st2, one := start(conn, lockQuery), start(conn, "SELECT 1")
	defer one.Close()
	st.Close()
	canWrite("one of two queries closed", false)
	st2.Reset()
	canWrite("both over", true)

	st = start(conn, lockQuery)
	for ok := true; ok; {
		if ok, err = st.Step(); err != nil {
			t.Fatal(err)
		}
	}
	canWrite("run to its end", true)
	st.Close()
}

// TestReadWhileWriting reads again and again while sqlite3 changes every
// row in one transaction after another: each read finds the rows of one
// transaction, or the lock.
func TestReadWhileWriting(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, lockSetup(1024, 300))
	cmd := exec.Command(sqlitecli.Bin(t), "-batch", db)
	script := "PRAGMA cache_size=5;\n.timeout 10000\n"
	for i := range 150 {
		script += fmt.Sprintf("UPDATE t SET b=printf('%%0100d', %d);\n", i)
	}
	cmd.Stdin = strings.NewReader(script)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	conn, err := sqlite.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	reads, busy := 0, 0
	for {
		select {
		case err := <-done:
			if err != nil || out.Len() > 0 {
				t.Errorf("sqlite3: %v\n%s", err, out.String())
			}
			t.Logf("%d reads, %d locked", reads, busy)
			return
		default:
		}
		got := goLines(conn, "SELECT b FROM t")
		if got == locked {
			busy++
			continue
		}
		reads++
		rows := splitLines(got)
		if len(rows) != 300 || len(slices.Compact(rows)) != 1 {
			t.Fatalf("read %d of a mixture of rows: %.300q", len(rows), got)
		}
	}
}

// crash returns the file and journal of a transaction stopped partway.
func crash(t *testing.T, setup, sql string) (db, journal []byte) {
	t.Helper()
	path := sqlitecli.NewDB(t, setup)
	s := startShell(t, path)
	s.must(sql)
	db, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if journal, err = os.ReadFile(path + "-journal"); err != nil {
		t.Fatal(err)
	}
	if len(journal) == 0 || journal[0] == 0 {
		t.Fatal("the journal is not hot")
	}
	return db, journal
}

// dirFiles returns the files of a directory by name.
func dirFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[e.Name()] = string(b)
	}
	return files
}

// diffRecover lays out the same directory twice, reads test.db in it here
// and with sqlite3, and compares the rows and what is left in the
// directory. It returns the rows.
func diffRecover(t *testing.T, name string, layout func(dir string)) string {
	t.Helper()
	var res [2]string
	var files [2]map[string]string
	for i := range res {
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		layout(dir)
		db := filepath.Join(dir, "test.db")
		if i == 0 {
			res[i] = goLinesIn(db, lockQuery)
		} else {
			res[i] = cliLines(t, db, lockQuery)
		}
		_ = os.Chmod(dir, 0o755)
		files[i] = dirFiles(t, dir)
		for n, b := range files[i] {
			if strings.Contains(b, dir) {
				// A super-journal's name, and its checksum with it.
				files[i][n] = fmt.Sprintf("%d bytes with the directory", len(b))
			}
		}
	}
	// This package says more of a damaged page than sqlite3.
	if res[0] != res[1] && !(strings.HasPrefix(res[1], "error: database disk image is malformed") && strings.HasPrefix(res[0], res[1]+": ")) {
		a, b := strings.Split(res[0], "\n"), strings.Split(res[1], "\n")
		i := 0
		for i < min(len(a), len(b))-1 && a[i] == b[i] {
			i++
		}
		t.Errorf("%s: line %d of %d reads %.200q, sqlite3 (of %d) %.200q", name, i, len(a), a[i], len(b), b[i])
	}
	for _, f := range [2]int{0, 1} {
		for n, b := range files[f] {
			if o, ok := files[1-f][n]; !ok || o != b {
				t.Errorf("%s: %s differs: %d bytes, sqlite3 %d", name, n, len(files[0][n]), len(files[1][n]))
			}
		}
	}
	return res[1]
}

func writeFile(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestHotJournal reads files a writer left partway, with their journals
// whole and damaged.
func TestHotJournal(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	put := func(j []byte, off int, v uint32) []byte {
		j = bytes.Clone(j)
		binary.BigEndian.PutUint32(j[off:], v)
		return j
	}
	for _, src := range []struct {
		name     string
		pageSize int
		sql      string
	}{
		{"update", 1024, halfWritten},
		{"update, 4096", 4096, halfWritten},
		{"grow", 512, "PRAGMA cache_size=5; BEGIN; INSERT INTO t(b) SELECT b FROM t;"},
		{"shrink", 1024, "PRAGMA cache_size=5; BEGIN; DELETE FROM t WHERE a>20; UPDATE t SET b='y';"},
		{"no syncs", 1024, "PRAGMA synchronous=OFF; " + halfWritten},
	} {
		t.Run(src.name, func(t *testing.T) {
			t.Parallel()
			rows := 500
			if src.pageSize == 4096 {
				rows = 2000
			}
			db, j := crash(t, lockSetup(src.pageSize, rows), src.sql)
			layout := func(db, j []byte) func(string) {
				return func(dir string) {
					writeFile(t, filepath.Join(dir, "test.db"), db)
					if j != nil {
						writeFile(t, filepath.Join(dir, "test.db-journal"), j)
					}
				}
			}
			got := diffRecover(t, "whole", layout(db, j))
			if n := strings.Count(got, "x\n"); n != rows {
				t.Fatalf("sqlite3 reads %d of the %d old rows", n, rows)
			}
			rec := src.pageSize + 8
			page := bytes.Clone(j)
			page[512+4+src.pageSize-200]++
			later := bytes.Clone(j)
			later[512+3*rec+4+src.pageSize-200]++
			for _, c := range []struct {
				name  string
				db, j []byte
			}{
				{"empty journal", db, []byte{}},
				{"one byte", db, []byte{1}},
				{"header cut", db, j[:511]},
				{"header only", db, j[:512]},
				{"first record cut", db, j[:512+rec-1]},
				{"fourth record cut in its number", db, j[:512+3*rec+2]},
				{"fourth record cut in its checksum", db, j[:512+4*rec-2]},
				{"half", db, j[:len(j)/2]},
				{"starts with zero", db, append([]byte{0}, j[1:]...)},
				{"bad magic", db, put(j, 4, 0)},
				{"no records", db, put(j, 8, 0)},
				{"two records", db, put(j, 8, 2)},
				{"records from the size", db, put(j, 8, 0xffffffff)},
				{"too many records", db, put(j, 8, 0xfffffffe)},
				{"checksum start", db, put(j, 12, 1)},
				{"no pages before", db, put(j, 16, 0)},
				{"ten pages before", db, put(j, 16, 10)},
				{"more pages before", db, put(j, 16, 700)},
				{"sector 0", db, put(j, 20, 0)},
				{"sector 48", db, put(j, 20, 48)},
				{"sector 1024", db, put(j, 20, 1024)},
				{"page size 0", db, put(j, 24, 0)},
				{"page size 100", db, put(j, 24, 100)},
				{"page size 8192", db, put(j, 24, 8192)},
				{"first page damaged", db, page},
				{"fourth page damaged", db, later},
				{"page number 0", db, put(j, 512+rec, 0)},
				{"lock page", db, put(j, 512+rec, uint32(0x40000000/src.pageSize+1))},
				{"page past the end", db, put(j, 512+rec, 100000)},
				{"file cut", db[:len(db)/2], j},
				{"file cut in a page", db[:len(db)/2+100], j},
				{"file of one byte", db[:1], j},
				{"empty file", nil, j},
				{"file longer", append(bytes.Clone(db), make([]byte, 5000)...), j},
				{"file not a database", append([]byte("not"), db[3:]...), j},
			} {
				diffRecover(t, c.name, layout(c.db, c.j))
			}
			rnd := rand.New(rand.NewSource(int64(src.pageSize)))
			for i := range 30 {
				m := bytes.Clone(j)
				var what []string
				for range 1 + rnd.Intn(3) {
					// The headers and the starts of the records.
					off := rnd.Intn(32)
					if rnd.Intn(2) == 0 {
						off = 512 + rnd.Intn(len(m)/rec)*rec + rnd.Intn(8) - 4
					}
					if off >= len(m) || off == 16 || off == 17 {
						// Not a file of gigabytes.
						continue
					}
					m[off] = byte(rnd.Intn(256))
					what = append(what, fmt.Sprintf("%d=%d", off, m[off]))
				}
				diffRecover(t, fmt.Sprintf("random %d %v", i, what), layout(db, m))
			}
		})
	}
}

// TestSuperJournal reads files whose journal names a super-journal, which
// sqlite3 makes for a transaction over several files.
func TestSuperJournal(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db, j := crash(t, lockSetup(1024, 500), halfWritten)
	naming := func(j []byte, super string) []byte {
		sum := uint32(0)
		for _, c := range []byte(super) {
			sum += uint32(c)
		}
		j = binary.BigEndian.AppendUint32(bytes.Clone(j), 0x40000000/1024+1)
		j = append(j, super...)
		j = binary.BigEndian.AppendUint32(j, uint32(len(super)))
		j = binary.BigEndian.AppendUint32(j, sum)
		return append(j, j[:8]...)
	}
	const super = "test.db-mj0123AB9CD"
	for _, c := range []struct {
		name, super string
		list        []string // nil: no super-journal
		child       string   // what other.db-journal names, "-" for no file
		committed   bool
	}{
		{"gone", super, nil, "-", true},
		{"only this", super, []string{"test.db-journal"}, "-", false},
		{"other is done", super, []string{"test.db-journal", "other.db-journal"}, "-", false},
		{"other waits", super, []string{"other.db-journal", "test.db-journal"}, super, false},
		{"other is of another", super, []string{"test.db-journal", "other.db-journal"}, "x-mj000000900", false},
		{"other names none", super, []string{"test.db-journal", "other.db-journal"}, "", false},
		{"does not list this", super, []string{"third.db-journal"}, "-", false},
		{"not a super-journal's name", "test.db-mj0123AB8CD", nil, "-", false},
		{"short name", "x-mj", nil, "-", false},
	} {
		got := diffRecover(t, c.name, func(dir string) {
			writeFile(t, filepath.Join(dir, "test.db"), db)
			writeFile(t, filepath.Join(dir, "test.db-journal"), naming(j, filepath.Join(dir, c.super)))
			if c.list != nil {
				var b []byte
				for _, n := range c.list {
					b = append(append(b, filepath.Join(dir, n)...), 0)
				}
				writeFile(t, filepath.Join(dir, c.super), b)
			}
			switch c.child {
			case "-":
			case "":
				writeFile(t, filepath.Join(dir, "other.db-journal"), j)
			default:
				writeFile(t, filepath.Join(dir, "other.db-journal"), naming(j, filepath.Join(dir, c.child)))
			}
		})
		if old := strings.Count(got, "x\n") == 500; old == c.committed {
			t.Errorf("%s: sqlite3 rolled back: %v", c.name, old)
		}
	}
}

// TestHotJournalAccess reads files with a hot journal that cannot be rolled
// back, or not at the path given.
func TestHotJournalAccess(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	if os.Geteuid() == 0 {
		t.Skip("root can write any file")
	}
	db, j := crash(t, lockSetup(1024, 500), halfWritten)
	chmod := func(path string, mode os.FileMode) {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name, want string // want is a prefix
		change     func(dir string)
	}{
		{"read-only file", "error: attempt to write a readonly database", func(dir string) {
			chmod(filepath.Join(dir, "test.db"), 0o444)
		}},
		{"read-only journal", "error: unable to open database file", func(dir string) {
			chmod(filepath.Join(dir, "test.db-journal"), 0o444)
		}},
		{"read-only directory", "error: disk I/O error", func(dir string) { chmod(dir, 0o555) }},
		{"linked file", "1|x", func(dir string) {
			for _, f := range []string{"test.db", "test.db-journal"} {
				if err := os.Rename(filepath.Join(dir, f), filepath.Join(dir, "real"+strings.TrimPrefix(f, "test"))); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink("real.db", filepath.Join(dir, "test.db")); err != nil {
				t.Fatal(err)
			}
		}},
		{"linked journal", "error: unable to open database file", func(dir string) {
			if err := os.Rename(filepath.Join(dir, "test.db-journal"), filepath.Join(dir, "j")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("j", filepath.Join(dir, "test.db-journal")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		got := diffRecover(t, c.name, func(dir string) {
			writeFile(t, filepath.Join(dir, "test.db"), db)
			writeFile(t, filepath.Join(dir, "test.db-journal"), j)
			c.change(dir)
		})
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: sqlite3 reads %.80q, want %q", c.name, got, c.want)
		}
	}
}

// TestHotJournalLocked leaves a hot journal alone while sqlite3 reads the
// file, which keeps the exclusive lock away.
func TestHotJournalLocked(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, lockSetup(1024, 500))
	hot, j := crash(t, lockSetup(1024, 500), halfWritten)
	s := startShell(t, db)
	s.must("BEGIN; SELECT 1 FROM t LIMIT 0;")
	writeFile(t, db, hot)
	writeFile(t, db+"-journal", j)
	if got := cliLines(t, db, lockQuery); got != locked {
		t.Fatalf("sqlite3 reads %.80q", got)
	}
	if got := goLinesIn(db, lockQuery); got != locked {
		t.Errorf("reads %.80q", got)
	}
	if b, err := os.ReadFile(db + "-journal"); err != nil || !bytes.Equal(b, j) {
		t.Errorf("the journal changed: %v", err)
	}
	if b, err := os.ReadFile(db); err != nil || !bytes.Equal(b, hot) {
		t.Errorf("the file changed: %v", err)
	}
	// With the reader gone, an open connection rolls it back too.
	s.must("COMMIT;")
	if got := goLinesIn(db, lockQuery); strings.Count(got, "x\n") != 500 {
		t.Errorf("then reads %.80q", got)
	}
}

// TestLiveJournal reads past the journal of a writer that is alive, which
// holds RESERVED.
func TestLiveJournal(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, lockSetup(1024, 500))
	_, j := crash(t, lockSetup(1024, 500), halfWritten)
	s := startShell(t, db)
	s.must("BEGIN IMMEDIATE;")
	writeFile(t, db+"-journal", j)
	want := cliLines(t, db, lockQuery)
	if strings.Count(want, "x\n") != 500 {
		t.Fatalf("sqlite3 reads %.80q", want)
	}
	if got := goLinesIn(db, lockQuery); got != want {
		t.Errorf("reads %.80q", got)
	}
	if b, err := os.ReadFile(db + "-journal"); err != nil || !bytes.Equal(b, j) {
		t.Errorf("the journal changed: %v", err)
	}
}

// TestHotJournalRace has connections here and in sqlite3 find the same hot
// journal at once: one rolls it back, and the others wait for it or read
// what it restored.
func TestHotJournalRace(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	hot, j := crash(t, lockSetup(1024, 500), halfWritten)
	for range 20 {
		db := filepath.Join(t.TempDir(), "test.db")
		writeFile(t, db, hot)
		writeFile(t, db+"-journal", j)
		var wg sync.WaitGroup
		got := make([]string, 8)
		for i := range got {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if i == 0 {
					out, _ := exec.Command(sqlitecli.Bin(t), "-batch", "-cmd", ".timeout 5000", db, lockQuery).CombinedOutput()
					got[i] = string(out)
					return
				}
				got[i] = goLinesIn(db, lockQuery)
			}()
		}
		wg.Wait()
		for i, g := range got {
			if g != locked && strings.Count(g, "x\n") != 500 {
				t.Errorf("connection %d reads %.100q", i, g)
			}
		}
		if g := goLinesIn(db, lockQuery); strings.Count(g, "x\n") != 500 {
			t.Errorf("after them reads %.100q", g)
		}
	}
}

// TestWALRefused: a WAL database is not read, with rows still in its WAL
// file or without one, nor one that has a WAL file but does not say WAL in
// its header. The files must not change.
func TestWALRefused(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "PRAGMA journal_mode=wal; CREATE TABLE t(a, b); INSERT INTO t VALUES(1, 'x');")
	refused := func(name, db string) {
		t.Helper()
		before := dirFiles(t, filepath.Dir(db))
		if got := goLinesIn(db, lockQuery); !strings.HasPrefix(got, "error: unsupported: reading a ") {
			t.Errorf("%s: reads %q", name, got)
		}
		if after := dirFiles(t, filepath.Dir(db)); !maps.Equal(before, after) {
			t.Errorf("%s: the files changed", name)
		}
	}
	refused("no WAL file", db)
	s := startShell(t, db)
	s.must("INSERT INTO t VALUES(2, 'y');")
	refused("a WAL file", db)
	wal, err := os.ReadFile(db + "-wal")
	if err != nil || len(wal) == 0 {
		t.Fatalf("the WAL file: %d bytes, %v", len(wal), err)
	}

	plain := sqlitecli.NewDB(t, "CREATE TABLE t(a, b); INSERT INTO t VALUES(1, 'x');")
	writeFile(t, plain+"-wal", wal)
	refused("a WAL file beside another database", plain)

	// A connection opened before the file went to WAL.
	db = sqlitecli.NewDB(t, "CREATE TABLE t(a, b); INSERT INTO t VALUES(1, 'x');")
	conn, err := sqlite.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	sqlitecli.Run(t, db, "PRAGMA journal_mode=wal;")
	if got := goLines(conn, lockQuery); got != "error: unsupported: reading a WAL database" {
		t.Errorf("after the change to WAL: reads %q", got)
	}
}
