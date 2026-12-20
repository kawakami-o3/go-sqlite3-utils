package sqlite3utils_test

import (
	"bytes"
	"os"
	"strings"
	"testing"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// spillRollbackSetup leaves 501 freelist leaves and a src table whose last
// row repeats t's rowid 1, so that INSERT INTO t SELECT k, v FROM src
// reuses the leaves without reading them, changes more pages than sqlite3's
// page cache holds, and fails. sqlite3 does not journal those leaves; ones
// its cache spills stay changed after the rollback.
const spillRollbackSetup = "PRAGMA page_size=4096; CREATE TABLE big(x); " +
	"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 2000) " +
	"INSERT INTO big SELECT printf('%01000d', i) FROM c; " +
	"CREATE TABLE t(a INTEGER PRIMARY KEY, b); INSERT INTO t VALUES(1, 'x'); " +
	"CREATE TABLE src(k INTEGER, v TEXT); " +
	"WITH RECURSIVE c(i) AS (SELECT 2 UNION ALL SELECT i + 1 FROM c WHERE i < 2000) " +
	"INSERT INTO src SELECT i, printf('%01000d', i) FROM c; " +
	"INSERT INTO src VALUES(1, 'dup'); DROP TABLE big;"

// expectRefused runs sql on this package and wants an unsupported: error
// containing want and the file unchanged.
func expectRefused(t *testing.T, db, sql, want string) {
	t.Helper()
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	err = goExec(db, sql)
	if !strings.HasPrefix(errString(err), "unsupported:") || !strings.Contains(errString(err), want) {
		t.Errorf("err = %v, want unsupported: ... %q", err, want)
	}
	after, _ := os.ReadFile(db)
	if !bytes.Equal(before, after) {
		t.Errorf("the file changed")
	}
}

// TestSpillRollback: a failing statement that reused freelist leaves and
// changed many pages is refused, keeping the statement's error.
func TestSpillRollback(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, spillRollbackSetup)
	expectRefused(t, db, "INSERT INTO t SELECT k, v FROM src", "UNIQUE constraint failed: t.a")
}

// TestSpillRollbackTail: pages past the header's page count but within the
// file are not journaled by sqlite3 either, and the rollback does not
// truncate them.
func TestSpillRollbackTail(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "PRAGMA page_size=4096; CREATE TABLE t(a INTEGER PRIMARY KEY, b); "+
		"INSERT INTO t VALUES(1, 'x'); CREATE TABLE src(k INTEGER, v TEXT); "+
		"WITH RECURSIVE c(i) AS (SELECT 2 UNION ALL SELECT i + 1 FROM c WHERE i < 2000) "+
		"INSERT INTO src SELECT i, printf('%01000d', i) FROM c; INSERT INTO src VALUES(1, 'dup');")
	f, err := os.OpenFile(db, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Write(bytes.Repeat([]byte("A"), 700*4096))
	f.Close()
	expectRefused(t, db, "INSERT INTO t SELECT k, v FROM src", "UNIQUE constraint failed: t.a")
}

// TestSmallRollback: below the bound the statement's own error is kept.
func TestSmallRollback(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "CREATE TABLE big(x); "+
		"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 50) "+
		"INSERT INTO big SELECT printf('%01000d', i) FROM c; "+
		"CREATE TABLE t(a INTEGER PRIMARY KEY, b); INSERT INTO t VALUES(1, 'x'); DROP TABLE big;")
	err := goExec(db, "INSERT INTO t VALUES(2, '"+strings.Repeat("y", 5000)+"'), (1, 'dup')")
	if errString(err) != "UNIQUE constraint failed: t.a" {
		t.Errorf("err = %v", err)
	}
}

// TestWriteWhileRunning: a write that sqlite3 runs under a statement
// journal (a multi-row INSERT with a NOT NULL check) is refused while
// another statement on the connection is running.
func TestWriteWhileRunning(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "CREATE TABLE t(a NOT NULL); INSERT INTO t VALUES(1), (2);")
	before, _ := os.ReadFile(db)
	conn, err := sqlite.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	write := func(name string, want bool) {
		t.Helper()
		err := conn.Exec("INSERT INTO t VALUES(3), (4)")
		if refused := strings.HasPrefix(errString(err), "unsupported:"); refused != want || (!want && err != nil) {
			t.Errorf("%s: err = %v, want refused %v", name, err, want)
		}
	}
	step := func(s *sqlite.Stmt) error { _, err := s.Step(); return err }
	prepare := func(sql string) *sqlite.Stmt {
		s, err := conn.Prepare(sql)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	// Stepped once, not finished.
	s := prepare("SELECT a FROM t")
	step(s)
	write("running", true)
	if after, _ := os.ReadFile(db); !bytes.Equal(before, after) {
		t.Errorf("running: the file changed")
	}
	// Prepared, never stepped: not running.
	n := prepare("SELECT a FROM t")
	s.Close()
	write("prepared", false)
	n.Close()

	// Finished: not running.
	s = prepare("SELECT a FROM t WHERE a = 0")
	step(s)
	write("finished", false)
	// Stepped again after finishing: it runs again, and stops running
	// when it finishes again.
	s.Close()
	s = prepare("SELECT a FROM t")
	for {
		ok, err := s.Step()
		if err != nil || !ok {
			break
		}
	}
	if ok, err := s.Step(); !ok || err != nil {
		t.Errorf("stepped again: %v, %v", ok, err)
	}
	write("stepped again", true)
	s.Reset()
	write("reset", false)
	s.Close()
	write("closed", false)

	// EXPLAIN of a query that reads a table runs until Close even when
	// finished.
	s = prepare("EXPLAIN SELECT a FROM t")
	for {
		ok, err := s.Step()
		if err != nil || !ok {
			break
		}
	}
	write("explain finished", true)
	s.Close()
	write("explain closed", false)
}

// TestPartialPageFile: a file whose size is not a multiple of the page size
// is not written, including one whose header counts no pages (not made an
// empty database over it).
//
// The second file is half a page: its page 1 reads as one page, zeros past
// the end of the file (pagerPagecount, readDbPage), whose cells sqlite3
// reports as "malformed database schema (?)" and this package as a malformed
// record (issue #28). Either way the statement fails and the file is kept.
func TestPartialPageFile(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "CREATE TABLE t(a); INSERT INTO t VALUES(1);")
	f, err := os.OpenFile(db, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Write(make([]byte, 100))
	f.Close()
	expectRefused(t, db, "INSERT INTO t VALUES(2)", "not a multiple of the page size")

	db = sqlitecli.NewDB(t, "PRAGMA page_size=8192; CREATE TABLE t(a); INSERT INTO t VALUES(1);")
	data, _ := os.ReadFile(db)
	data = data[:4096]
	copy(data[28:32], []byte{0, 0, 0, 0})
	if err := os.WriteFile(db, data, 0o644); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(db)
	if err := goExec(db, "CREATE TABLE u(a)"); err == nil {
		t.Errorf("CREATE TABLE u(a) succeeded on half a page")
	}
	if after, _ := os.ReadFile(db); !bytes.Equal(before, after) {
		t.Errorf("the file changed")
	}
}

// TestEmptyAndClosedStmt: an empty statement steps and closes without
// effect, and a statement stepped after Close does not block writes.
func TestEmptyAndClosedStmt(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "CREATE TABLE t(a); INSERT INTO t VALUES(1);")
	conn, err := sqlite.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, sql := range []string{"", "  ;"} {
		s, err := conn.Prepare(sql)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := s.Step(); ok || err != nil {
			t.Errorf("%q: Step = %v, %v", sql, ok, err)
		}
		if err := s.Close(); err != nil {
			t.Errorf("%q: Close = %v", sql, err)
		}
	}
	s, err := conn.Prepare("SELECT a FROM t")
	if err != nil {
		t.Fatal(err)
	}
	s.Step()
	s.Close()
	s.Step()
	if err := conn.Exec("INSERT INTO t VALUES(2)"); err != nil {
		t.Errorf("write after a closed statement was stepped: %v", err)
	}
}
