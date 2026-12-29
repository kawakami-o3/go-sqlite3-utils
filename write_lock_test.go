package sqlite3utils_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vfs"
)

// hookFS is the real files, with a function called before each operation
// that changes them.
type hookFS struct {
	vfs.VFS
	before func(op, name string)
}

type hookFile struct {
	vfs.File
	fs   *hookFS
	name string
}

func (h *hookFS) Open(name string, flag int) (vfs.File, error) {
	f, err := h.VFS.Open(name, flag)
	return &hookFile{f, h, name}, err
}

func (h *hookFS) CreateJournal(name, db string) (vfs.File, error) {
	h.before("create", name)
	f, err := h.VFS.CreateJournal(name, db)
	return &hookFile{f, h, name}, err
}

func (h *hookFS) Remove(name string) error {
	h.before("remove", name)
	return h.VFS.Remove(name)
}

func (f *hookFile) WriteAt(b []byte, off int64) (int, error) {
	f.fs.before("write", f.name)
	return f.File.WriteAt(b, off)
}

func (f *hookFile) Truncate(n int64) error {
	f.fs.before("truncate", f.name)
	return f.File.Truncate(n)
}

const lockWrite = "INSERT INTO t(b) VALUES('new')"

// updateAll changes every row of lockSetup, growCopy adds as many, and
// growDup adds them and fails at the last; both copy from copySetup.
var updateAll = "UPDATE t SET b='" + strings.Repeat("y", 100) + "'"

const (
	copySetup = " CREATE TABLE s(a, b); INSERT INTO s SELECT a+100000, b FROM t; INSERT INTO s VALUES(1, 'dup');"
	growCopy  = "INSERT INTO t(b) SELECT b FROM s"
	growDup   = "INSERT INTO t SELECT a, b FROM s"
)

// TestWriteLocked writes a file while sqlite3 holds each of its locks on
// it, against what another sqlite3 gets, and again when the lock is gone.
func TestWriteLocked(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for _, hold := range []string{
		"SELECT 1;",
		"BEGIN; SELECT 1 FROM t LIMIT 0;",
		"BEGIN IMMEDIATE;",
		"BEGIN IMMEDIATE; UPDATE t SET b='z';",
		"BEGIN EXCLUSIVE;",
		halfWritten,
	} {
		for _, sql := range []string{lockWrite, "CREATE TABLE u(a)", "DELETE FROM t WHERE a=1", "INSERT INTO t VALUES(1, 'dup')"} {
			db := sqlitecli.NewDB(t, lockSetup(1024, 200))
			conn, err := sqlite.Open(db)
			if err != nil {
				t.Fatal(err)
			}
			s := startShell(t, db)
			s.do(hold)
			before := readFile(t, db)
			got := errString(conn.Exec(sql))
			if got != "" && !bytes.Equal(readFile(t, db), before) {
				t.Errorf("%s: %s: the file changed", hold, sql)
			}
			_, want := sqlitecli.RunErr(t, db, sql+";")
			want = errNumber.ReplaceAllString(want, "")
			if hold == "SELECT 1;" {
				// Nothing was in the way of either: ours was first.
				if got != "" && !strings.HasPrefix(got, "UNIQUE") {
					t.Errorf("%s: without a lock: %q", sql, got)
				}
				conn.Close()
				continue
			}
			if got != want {
				t.Errorf("%s: %s: err = %q, sqlite3 %q", hold, sql, got, want)
			}
			if _, err := os.Stat(db + "-journal"); err == nil && hold != halfWritten && !strings.Contains(hold, "UPDATE") {
				t.Errorf("%s: %s: the journal is still there", hold, sql)
			}
			// The lock is gone, and so is what the failure left here.
			s.must("ROLLBACK;")
			if got := errString(conn.Exec(sql)); got != "" && !strings.HasPrefix(got, "UNIQUE") {
				t.Errorf("%s: then %s: %v", hold, sql, got)
			}
			if out := s.do("PRAGMA integrity_check; SELECT count(*) FROM t WHERE b<>'new';"); !strings.HasPrefix(out, "ok\n") {
				t.Errorf("%s: then sqlite3: %q", hold, out)
			}
			conn.Close()
		}
	}
}

// TestWriteLockedStmt: a statement that finds the file locked as it begins
// has not ended. It goes on at the next Step, and holds no lock meanwhile.
func TestWriteLockedStmt(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, lockSetup(1024, 10))
	conn, err := sqlite.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	s := startShell(t, db)
	st, err := conn.Prepare(lockWrite)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s.must("BEGIN IMMEDIATE;")
	for range 2 {
		if _, err := st.Step(); errString(err) != "database is locked" {
			t.Fatalf("Step: %v", err)
		}
	}
	// No shared lock is left behind.
	s.must("UPDATE t SET b='theirs' WHERE a=1; COMMIT;")
	if ok, err := st.Step(); ok || err != nil {
		t.Fatalf("Step without the lock: %v, %v", ok, err)
	}
	if got := s.do("SELECT count(*) FROM t WHERE b IN ('new', 'theirs');"); got != "2\n" {
		t.Errorf("sqlite3 counts %q", got)
	}
	// Reset ends it, returning the error.
	st.Reset()
	s.must("BEGIN IMMEDIATE;")
	st.Step()
	// It counts as a write that runs.
	if err := conn.Exec(lockWrite); !strings.HasPrefix(errString(err), "unsupported: writing while ") {
		t.Errorf("another write: %v", err)
	}
	if err := st.Reset(); errString(err) != "database is locked" {
		t.Errorf("Reset: %v", err)
	}
	s.must("COMMIT;")
	if err := conn.Exec(lockWrite); err != nil {
		t.Errorf("another write after Reset: %v", err)
	}
}

// TestSchemaAfterFailedCommit: a CREATE TABLE that could not commit leaves
// nothing of its table in the connection, even if another program gives its
// own change the same schema cookie.
func TestSchemaAfterFailedCommit(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, lockSetup(1024, 10))
	conn, err := sqlite.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	s := startShell(t, db)
	s.must("BEGIN; SELECT 1 FROM t LIMIT 0;")
	if err := conn.Exec("CREATE TABLE u(ours)"); errString(err) != "database is locked" {
		t.Fatalf("CREATE TABLE: %v", err)
	}
	s.must("COMMIT; CREATE TABLE u(theirs); INSERT INTO u VALUES(7);")
	if got := goLines(conn, "SELECT theirs FROM u"); got != "7\n" {
		t.Errorf("reads %q", got)
	}
}

// TestWriteInterrupted stops at each operation of a write that fills the
// cache: sqlite3 finds the file locked from the first write to it, and a
// copy of the files, as a killed program leaves them, is rolled back to the
// rows before by both.
func TestWriteInterrupted(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, lockSetup(1024, 200))
	before := cliLines(t, db, lockQuery)
	other, err := sqlite.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	n, written := 0, false
	hook := &hookFS{VFS: vfs.OS, before: func(op, name string) {
		n++
		if n > 15 && n%5 != 0 && op != "remove" {
			return
		}
		at := fmt.Sprintf("%d: before %s %s", n, op, filepath.Ext(name))
		// The lock is taken before the journal is synced, a little before
		// the first write to the file.
		got := cliLines(t, db, lockQuery)
		if got != before && (got != locked || n <= 3) || written && got != locked {
			t.Errorf("%s: sqlite3 reads %.80q", at, got)
		}
		if ours := goLines(other, lockQuery); ours != got {
			t.Errorf("%s: another connection reads %.80q", at, ours)
		}
		if got := cliLines(t, db, lockWrite); got != locked {
			t.Errorf("%s: sqlite3 writes: %.80q", at, got)
		}
		if name == db {
			written = true
		}
		files := dirFiles(t, filepath.Dir(db))
		got = diffRecover(t, at, func(dir string) {
			for n, b := range files {
				writeFile(t, filepath.Join(dir, n), []byte(b))
			}
		})
		if got != before {
			t.Errorf("%s: rolled back to %.80q", at, got)
		}
	}}
	conn, err := sqlite.OpenVFS(hook, db, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.Exec(updateAll); err != nil {
		t.Fatal(err)
	}
	if !written || n < 50 {
		t.Errorf("%d operations", n)
	}
	if got := cliLines(t, db, "PRAGMA integrity_check; SELECT count(*) FROM t WHERE b LIKE 'yyy%'"); got != "ok\n200\n" {
		t.Errorf("after the write sqlite3 reads %q", got)
	}
}

// TestSpillWhileReading: a write whose cache fills while sqlite3 reads the
// file goes on without writing the file, keeping new readers out. It can
// commit if the reader has finished by then.
func TestSpillWhileReading(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for _, c := range []struct {
		sql, want string
		finish    bool
	}{
		{updateAll, "database is locked", false},
		{updateAll, "", true},
		{growDup, "UNIQUE constraint failed: t.a", false},
	} {
		db := sqlitecli.NewDB(t, lockSetup(1024, 200)+copySetup)
		before := readFile(t, db)
		s := startShell(t, db)
		s.must("BEGIN; SELECT 1 FROM t LIMIT 0;")
		n, kept, done := 0, false, false
		conn, err := sqlite.OpenVFS(&hookFS{VFS: vfs.OS, before: func(op, name string) {
			// Late enough to have tried, and at the end of the rollback.
			if n++; done || c.finish && n < 25 || !c.finish && op != "remove" {
				return
			}
			done = true
			kept = cliLines(t, db, "SELECT 1 FROM t LIMIT 1") == locked
			if !bytes.Equal(readFile(t, db), before) {
				t.Errorf("%.30s: the file changed under a reader", c.sql)
			}
			if c.finish {
				s.must("COMMIT;")
			}
		}}, db, 10)
		if err != nil {
			t.Fatal(err)
		}
		if got := errString(conn.Exec(c.sql)); got != c.want {
			t.Errorf("%.30s: err = %q, want %q", c.sql, got, c.want)
		}
		if !kept {
			t.Errorf("%.30s: a new reader got in", c.sql)
		}
		if c.want != "" && !bytes.Equal(readFile(t, db), before) {
			t.Errorf("%.30s: the file changed", c.sql)
		}
		if got := cliLines(t, db, "PRAGMA integrity_check"); got != "ok\n" {
			t.Errorf("%.30s: then sqlite3 finds %q", c.sql, got)
		}
		conn.Close()
	}
}

// TestStaleHeader: when the journal goes over one a program left, which has
// a header where the next would be, the old records are not rolled back
// after a crash.
func TestStaleHeader(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, lockSetup(1024, 200))
	data, before := readFile(t, db), cliLines(t, db, lockQuery)
	const sql = "UPDATE t SET b='z' WHERE a=1"
	run := func(before func(op, name string)) {
		conn, err := sqlite.OpenVFS(&hookFS{VFS: vfs.OS, before: before}, db, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	var journal []byte
	run(func(op, name string) {
		if op == "remove" {
			journal = readFile(t, name)
		}
	})
	next := (len(journal) + 511) / 512 * 512
	// The old journal: a header there, and a record that spoils page 2.
	old := make([]byte, next)
	old = append(old, journal[:512]...)
	binary.BigEndian.PutUint32(old[next+8:], 1)
	old = binary.BigEndian.AppendUint32(old, 2)
	old = append(old, make([]byte, 1024)...)
	old = append(old, journal[12:16]...)

	writeFile(t, db, data)
	writeFile(t, db+"-journal", old)
	stopped := false
	run(func(op, name string) {
		if name != db || stopped {
			return
		}
		stopped = true
		files := dirFiles(t, filepath.Dir(db))
		got := diffRecover(t, "stopped before the first write", func(dir string) {
			for n, b := range files {
				writeFile(t, filepath.Join(dir, n), []byte(b))
			}
		})
		if got != before {
			t.Errorf("rolled back to %.80q", got)
		}
	})
	if !stopped {
		t.Error("the file was not written")
	}
}

// TestJournal compares the journal with the one sqlite3 writes, which
// journal_mode=PERSIST leaves with only the first header zeroed.
func TestJournal(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for _, pageSize := range []int{512, 1024, 4096} {
		for _, sql := range []string{
			lockWrite,
			updateAll,
			growCopy,
			"DELETE FROM t WHERE a>20",
			"CREATE TABLE u(a)",
		} {
			name := fmt.Sprintf("%d: %s", pageSize, sql)
			setup := lockSetup(pageSize, 1000) + copySetup
			theirs := sqlitecli.NewDB(t, setup)
			sqlitecli.Run(t, theirs, "PRAGMA journal_mode=PERSIST; PRAGMA cache_size=20; "+sql+";")
			want := readFile(t, theirs+"-journal")

			db := sqlitecli.NewDB(t, setup)
			var got []byte
			conn, err := sqlite.OpenVFS(&hookFS{VFS: vfs.OS, before: func(op, name string) {
				if op == "remove" {
					got = readFile(t, name)
				}
			}}, db, 20)
			if err != nil {
				t.Fatal(err)
			}
			if err := conn.Exec(sql); err != nil {
				t.Fatal(err)
			}
			conn.Close()
			if !bytes.Equal(readFile(t, db), readFile(t, theirs)) {
				t.Errorf("%s: the files differ", name)
			}
			if len(got) != len(want) {
				t.Errorf("%s: a journal of %d bytes, sqlite3's %d", name, len(got), len(want))
				continue
			}
			copy(want, got[:28])
			headers := unrandom(t, name, got, pageSize)
			if h := unrandom(t, name+" (sqlite3)", want, pageSize); h != headers {
				t.Errorf("%s: %d headers, sqlite3 %d", name, headers, h)
			}
			if !bytes.Equal(got, want) {
				i := 0
				for got[i] == want[i] {
					i++
				}
				t.Errorf("%s: the journals differ from byte %d of %d", name, i, len(got))
			}
			if headers < 2 && strings.HasPrefix(sql, "UPDATE") {
				t.Errorf("%s: nothing spilled", name)
			}
		}
	}
}

// unrandom takes the random start of the checksums out of a journal's
// headers and records, and returns the number of headers. The first header
// may hold another journal's: its records tell.
func unrandom(t *testing.T, name string, j []byte, pageSize int) (headers int) {
	t.Helper()
	sum := func(off int) uint32 {
		data, n := j[off+4:off+4+pageSize], binary.BigEndian.Uint32(j[off+4+pageSize:])
		for i := pageSize - 200; i > 0; i -= 200 {
			n -= uint32(data[i])
		}
		return n
	}
	for off := 0; off < len(j); headers++ {
		n := int(binary.BigEndian.Uint32(j[off+8:]))
		if off+512+n*(pageSize+8) > len(j) {
			t.Errorf("%s: %d records at %d", name, n, off)
			return headers
		}
		start := binary.BigEndian.Uint32(j[off+12:])
		if off == 0 && n > 0 {
			start = sum(512)
		}
		clear(j[off+12 : off+16])
		for off += 512; n > 0; n-- {
			if s := sum(off); s != start {
				t.Errorf("%s: the record at %d has a bad checksum", name, off)
			}
			clear(j[off+4+pageSize : off+8+pageSize])
			off += pageSize + 8
		}
		off = (off + 511) / 512 * 512
	}
	return headers
}

// TestLeftoverJournal writes beside a journal that is not hot, as a program
// with journal_mode PERSIST or TRUNCATE leaves, and others.
func TestLeftoverJournal(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	src := sqlitecli.NewDB(t, lockSetup(1024, 300)+copySetup)
	sqlitecli.Run(t, src, "PRAGMA journal_mode=PERSIST; PRAGMA cache_size=5; UPDATE t SET b=replace(b, 'x', 'y');")
	data, persisted := readFile(t, src), readFile(t, src+"-journal")
	for name, journal := range map[string][]byte{
		"persisted": persisted,
		"truncated": {},
		"a zero":    {0},
	} {
		for _, sql := range []string{
			lockWrite,
			"UPDATE t SET b='z' WHERE a<100",
			"INSERT INTO t VALUES(1000, 'a'), (1, 'dup')",
		} {
			var files [2]map[string]string
			var errs [2]string
			for i := range files {
				db := filepath.Join(t.TempDir(), "test.db")
				writeFile(t, db, data)
				writeFile(t, db+"-journal", journal)
				if i == 0 {
					errs[i] = errString(goExec(db, sql))
				} else {
					_, msg := sqlitecli.RunErr(t, db, sql+";")
					errs[i] = errNumber.ReplaceAllString(msg, "")
				}
				files[i] = dirFiles(t, filepath.Dir(db))
			}
			if errs[0] != errs[1] || files[0]["test.db"] != files[1]["test.db"] || len(files[0]) != len(files[1]) {
				t.Errorf("%s: %s: err = %q and %d files, sqlite3 %q and %d", name, sql, errs[0], len(files[0]), errs[1], len(files[1]))
			}
		}
	}
	// A rollback after pages were written, past the old records.
	db := filepath.Join(t.TempDir(), "test.db")
	writeFile(t, db, data)
	writeFile(t, db+"-journal", persisted)
	conn, err := sqlite.OpenVFS(vfs.OS, db, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.Exec(growDup); !strings.HasPrefix(errString(err), "UNIQUE") {
		t.Errorf("err = %v", err)
	}
	if !bytes.Equal(readFile(t, db), data) {
		t.Error("the rollback did not restore the file")
	}

	// A WAL file beside an empty database.
	var files [2]map[string]string
	for i := range files {
		db := filepath.Join(t.TempDir(), "test.db")
		writeFile(t, db, nil)
		writeFile(t, db+"-wal", []byte("x"))
		if i == 0 {
			if err := goExec(db, "CREATE TABLE t(a)"); err != nil {
				t.Error(err)
			}
		} else {
			sqlitecli.Run(t, db, "CREATE TABLE t(a);")
		}
		files[i] = dirFiles(t, filepath.Dir(db))
	}
	if len(files[0]) != len(files[1]) || files[0]["test.db"] != files[1]["test.db"] {
		t.Errorf("with a WAL file: %d files, sqlite3 %d", len(files[0]), len(files[1]))
	}
}

// TestJournalAccess writes where the journal cannot be made or written.
func TestJournalAccess(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	if os.Geteuid() == 0 {
		t.Skip("root can write any file")
	}
	for _, c := range []struct {
		name, want string
		change     func(db string) error
	}{
		{"read-only directory", "attempt to write a readonly database", func(db string) error { return os.Chmod(filepath.Dir(db), 0o555) }},
		{"journal is a directory", "disk I/O error", func(db string) error { return os.Mkdir(db+"-journal", 0o755) }},
		{"linked journal", "unable to open database file", func(db string) error { return os.Symlink("elsewhere", db+"-journal") }},
		{"read-only journal", "disk I/O error", func(db string) error { return os.WriteFile(db+"-journal", []byte{0}, 0o444) }},
	} {
		var errs [2]string
		for i := range errs {
			db := sqlitecli.NewDB(t, lockSetup(1024, 10))
			before := readFile(t, db)
			if err := c.change(db); err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				errs[i] = errString(goExec(db, lockWrite))
			} else {
				_, msg := sqlitecli.RunErr(t, db, lockWrite+";")
				errs[i] = errNumber.ReplaceAllString(msg, "")
			}
			_ = os.Chmod(filepath.Dir(db), 0o755)
			if !bytes.Equal(readFile(t, db), before) {
				t.Errorf("%s: the file changed", c.name)
			}
		}
		if errs[0] != errs[1] || errs[0] != c.want {
			t.Errorf("%s: err = %q, sqlite3 %q, want %q", c.name, errs[0], errs[1], c.want)
		}
	}

	// A file moved away from an open connection.
	db := sqlitecli.NewDB(t, lockSetup(1024, 10))
	conn, err := sqlite.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	s := startShell(t, db)
	s.do("SELECT count(*) FROM t;")
	if err := os.Rename(db, db+"2"); err != nil {
		t.Fatal(err)
	}
	const want = "attempt to write a readonly database"
	if got := s.do(lockWrite + ";"); !strings.Contains(got, want) {
		t.Errorf("sqlite3 writes a moved file: %q", got)
	}
	if err := conn.Exec(lockWrite); errString(err) != want {
		t.Errorf("a moved file: %v", err)
	}
}

// TestWriteTogether has connections here and in sqlite3 add to the same row
// at once: no addition is lost.
func TestWriteTogether(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "CREATE TABLE n(k INTEGER PRIMARY KEY, v); INSERT INTO n VALUES(1, 0); CREATE TABLE log(who, v);")
	const each = 25
	var wg sync.WaitGroup
	for i := range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := sqlite.Open(db)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			for range each {
				for _, sql := range []string{"UPDATE n SET v=v+1", fmt.Sprintf("INSERT INTO log SELECT %d, v FROM n", i)} {
					err := conn.Exec(sql)
					for errString(err) == "database is locked" {
						time.Sleep(time.Millisecond)
						err = conn.Exec(sql)
					}
					if err != nil {
						t.Errorf("%s: %v", sql, err)
						return
					}
				}
			}
		}()
	}
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(sqlitecli.Bin(t), "-batch", db)
			cmd.Stdin = strings.NewReader(".timeout 60000\n" + strings.Repeat(fmt.Sprintf("UPDATE n SET v=v+1; INSERT INTO log SELECT %d, v FROM n;\n", 10+i), each))
			if out, err := cmd.CombinedOutput(); err != nil || len(out) > 0 {
				t.Errorf("sqlite3: %v: %s", err, out)
			}
		}()
	}
	wg.Wait()
	want := fmt.Sprintf("ok\n%d\n%d\n", 5*each, 5*each)
	if got := cliLines(t, db, "PRAGMA integrity_check; SELECT v FROM n; SELECT count(*) FROM log"); got != want {
		t.Errorf("sqlite3 reads %q, want %q", got, want)
	}
}
