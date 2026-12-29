package sqlite3utils_test

import (
	"bytes"
	"os"
	"path/filepath"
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

// TestSmallRollback: a failing statement that spills nothing.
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

// TestPartialPageFile writes files whose size is not a multiple of the page
// size, against sqlite3.
//
// The last is half a page: its page 1 reads as one page, zeros past the end
// of the file (pagerPagecount, readDbPage), whose cells sqlite3 reports as
// "malformed database schema (?)" and this package as a malformed record
// (issue #28). Either way the statement fails and the file is kept.
func TestPartialPageFile(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	const setup = "PRAGMA page_size=1024; CREATE TABLE t(a INTEGER PRIMARY KEY, b); " +
		"WITH RECURSIVE c(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM c WHERE i<60) INSERT INTO t SELECT i, zeroblob(300) FROM c;" + copySetup
	whole := readFile(t, sqlitecli.NewDB(t, setup))
	noCount := bytes.Clone(whole)
	copy(noCount[28:32], []byte{0, 0, 0, 0})
	for name, data := range map[string][]byte{
		"a part more":           append(bytes.Clone(whole), make([]byte, 100)...),
		"a part more, no count": append(bytes.Clone(noCount), make([]byte, 100)...),
		"pages and a part more": append(bytes.Clone(whole), make([]byte, 3000)...),
		"a part less":           whole[:len(whole)-100],
		"a part less, no count": noCount[:len(whole)-100],
	} {
		for _, sql := range []string{
			"INSERT INTO t VALUES(1000, 'new')",
			"UPDATE t SET b='x' WHERE a=1",
			growCopy,
			growDup,
			"DELETE FROM t WHERE a>5",
			"DELETE FROM t",
			"CREATE TABLE u(a)",
			"UPDATE s SET b='last page' WHERE a=1",
			"DELETE FROM s WHERE a=1",
			"INSERT INTO t VALUES(1001, '" + strings.Repeat("x", 5000) + "'), (1, 'dup')",
		} {
			ours, theirs := filepath.Join(t.TempDir(), "a.db"), filepath.Join(t.TempDir(), "b.db")
			writeFile(t, ours, data)
			writeFile(t, theirs, data)
			_, want := sqlitecli.RunErr(t, theirs, sql+";")
			if got := errString(goExec(ours, sql)); got != errNumber.ReplaceAllString(want, "") {
				t.Errorf("%s: %s: err = %q, sqlite3 %q", name, sql, got, want)
			}
			if a, b := readFile(t, ours), readFile(t, theirs); !bytes.Equal(a, b) {
				t.Errorf("%s: %s: %d bytes, sqlite3 %d; pages that differ: %v", name, sql, len(a), len(b), diffPages(a, b))
			}
		}
	}

	db := sqlitecli.NewDB(t, "PRAGMA page_size=8192; CREATE TABLE t(a); INSERT INTO t VALUES(1);")
	data := readFile(t, db)[:4096]
	copy(data[28:32], []byte{0, 0, 0, 0})
	writeFile(t, db, data)
	if err := goExec(db, "CREATE TABLE u(a)"); err == nil {
		t.Errorf("CREATE TABLE u(a) succeeded on half a page")
	}
	if !bytes.Equal(readFile(t, db), data) {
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
