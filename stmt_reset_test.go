package sqlite3utils_test

import (
	"bytes"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// The tests here step a statement again after it finished, or reset it
// (sqlite3_step's automatic reset, sqlite3_reset). sqlite3's CLI cannot
// step one statement twice, so the rows and errors wanted follow sqlite3's
// source (sqlite3Step, sqlite3VdbeReset, sqlite3VdbeList), and the files
// written are compared with the CLI running the same SQL twice.

// openConn opens db for the test.
func openConn(t *testing.T, db string) *sqlite.Conn {
	t.Helper()
	conn, err := sqlite.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// mustPrepare prepares sql on conn.
func mustPrepare(t *testing.T, conn *sqlite.Conn, sql string) *sqlite.Stmt {
	t.Helper()
	s, err := conn.Prepare(sql)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// stepRows steps s to its end and returns the first column of each row.
func stepRows(s *sqlite.Stmt) ([]string, error) {
	var rows []string
	for {
		ok, err := s.Step()
		if err != nil || !ok {
			return rows, err
		}
		v := s.Column(0)
		if v.Type == sqlite.Integer {
			rows = append(rows, fmt.Sprint(v.Int))
		} else {
			rows = append(rows, v.TextString())
		}
	}
}

// refusesWrite reports whether a write on conn is refused because another
// statement is running.
func refusesWrite(t *testing.T, conn *sqlite.Conn) bool {
	t.Helper()
	err := conn.Exec("INSERT INTO w VALUES(1), (2)")
	if err != nil && !strings.HasPrefix(err.Error(), "unsupported: writing while another statement") {
		t.Fatalf("write: %v", err)
	}
	return err != nil
}

// sameFile fails unless the files at a and b are equal.
func sameFile(t *testing.T, a, b string) {
	t.Helper()
	da, _ := os.ReadFile(a)
	db, _ := os.ReadFile(b)
	if !bytes.Equal(da, db) {
		t.Errorf("files differ: %d and %d bytes", len(da), len(db))
	}
}

// TestStepAgainWrites: a write stepped again after it finished runs again,
// and the file is sqlite3's after the same statement twice.
func TestStepAgainWrites(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	const setup = "CREATE TABLE t(a, b);"
	const insert = "INSERT INTO t VALUES(1, 'x')"
	db := sqlitecli.NewDB(t, setup)
	want := sqlitecli.NewDB(t, setup+insert+";"+insert+";")
	conn := openConn(t, db)
	s := mustPrepare(t, conn, insert)
	for i := range 2 {
		if ok, err := s.Step(); ok || err != nil {
			t.Fatalf("Step %d = %v, %v", i, ok, err)
		}
	}
	s.Close()
	conn.Close()
	sameFile(t, db, want)
}

// TestStepAgainSchema: CREATE TABLE stepped again finds the schema changed,
// is compiled again, and fails as sqlite3 does running it twice; stepped
// once more it is compiled again and fails the same way.
func TestStepAgainSchema(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	const setup = "CREATE TABLE t(a);"
	const create = "CREATE TABLE u(a)"
	db := sqlitecli.NewDB(t, setup)
	want := sqlitecli.NewDB(t, setup)
	_, msg := sqlitecli.RunErr(t, want, create+";"+create+";")
	if msg == "" {
		t.Fatal("sqlite3 created u twice")
	}
	conn := openConn(t, db)
	s := mustPrepare(t, conn, create)
	if _, err := s.Step(); err != nil {
		t.Fatalf("first Step: %v", err)
	}
	for i := range 2 {
		if _, err := s.Step(); errString(err) != msg {
			t.Errorf("Step again %d: err = %v, want %q", i, err, msg)
		}
	}
	if err := s.Reset(); errString(err) != msg {
		t.Errorf("Reset = %v, want %q", err, msg)
	}
	s.Close()
	conn.Close()
	sameFile(t, db, want)
}

// TestStepAgainReads: a query stepped again after its last row returns its
// rows from the first, as they are now.
func TestStepAgainReads(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "CREATE TABLE t(a); INSERT INTO t VALUES(1), (2); CREATE TABLE w(a NOT NULL);")
	conn := openConn(t, db)
	s := mustPrepare(t, conn, "SELECT a FROM t")
	defer s.Close()
	if rows, err := stepRows(s); err != nil || !slices.Equal(rows, []string{"1", "2"}) {
		t.Fatalf("first run: %v, %v", rows, err)
	}
	if refusesWrite(t, conn) {
		t.Errorf("finished: write refused")
	}
	if err := conn.Exec("INSERT INTO t VALUES(3)"); err != nil {
		t.Fatal(err)
	}
	if rows, err := stepRows(s); err != nil || !slices.Equal(rows, []string{"1", "2", "3"}) {
		t.Errorf("second run: %v, %v", rows, err)
	}
}

// TestResetPartway: a query reset partway stops running, so writes are no
// longer refused, and steps again from its first row.
func TestResetPartway(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "CREATE TABLE t(a); INSERT INTO t VALUES(1), (2); CREATE TABLE w(a NOT NULL);")
	want := sqlitecli.NewDB(t, "CREATE TABLE t(a); INSERT INTO t VALUES(1), (2); CREATE TABLE w(a NOT NULL); INSERT INTO w VALUES(1), (2);")
	conn := openConn(t, db)
	s := mustPrepare(t, conn, "SELECT a FROM t")
	defer s.Close()
	if ok, err := s.Step(); !ok || err != nil {
		t.Fatalf("Step = %v, %v", ok, err)
	}
	if !refusesWrite(t, conn) {
		t.Errorf("running: write not refused")
	}
	if err := s.Reset(); err != nil {
		t.Errorf("Reset = %v", err)
	}
	if refusesWrite(t, conn) {
		t.Errorf("reset: write refused")
	}
	if rows, err := stepRows(s); err != nil || !slices.Equal(rows, []string{"1", "2"}) {
		t.Errorf("after Reset: %v, %v", rows, err)
	}
	s.Close()
	conn.Close()
	sameFile(t, db, want)
}

// TestResetAfterError: Reset returns the error of the last Step, once.
func TestResetAfterError(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	const setup = "CREATE TABLE t(a INTEGER PRIMARY KEY); INSERT INTO t VALUES(1);"
	const insert = "INSERT INTO t VALUES(1)"
	db := sqlitecli.NewDB(t, setup)
	_, msg := sqlitecli.RunErr(t, sqlitecli.NewDB(t, setup), insert)
	conn := openConn(t, db)
	s := mustPrepare(t, conn, insert)
	defer s.Close()
	if _, err := s.Step(); errString(err) != msg {
		t.Fatalf("Step: err = %v, want %q", err, msg)
	}
	if err := s.Reset(); errString(err) != msg {
		t.Errorf("Reset = %v, want %q", err, msg)
	}
	if err := s.Reset(); err != nil {
		t.Errorf("Reset again = %v", err)
	}
	// Stepped again, it fails again: the automatic reset runs it anew.
	if _, err := s.Step(); errString(err) != msg {
		t.Errorf("Step after Reset: err = %v, want %q", err, msg)
	}
}

// TestExplainReset: EXPLAIN does not halt. Past its last row it returns
// false and counts as running; Reset lists it again from the first row.
func TestExplainReset(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "CREATE TABLE t(a); CREATE TABLE w(a NOT NULL);")
	conn := openConn(t, db)
	s := mustPrepare(t, conn, "EXPLAIN SELECT a FROM t")
	defer s.Close()
	first, err := stepRows(s)
	if err != nil || len(first) == 0 {
		t.Fatalf("EXPLAIN: %v, %v", first, err)
	}
	if ok, err := s.Step(); ok || err != nil {
		t.Errorf("Step past the end = %v, %v", ok, err)
	}
	if !refusesWrite(t, conn) {
		t.Errorf("finished EXPLAIN: write not refused")
	}
	if err := s.Reset(); err != nil {
		t.Errorf("Reset = %v", err)
	}
	if refusesWrite(t, conn) {
		t.Errorf("reset EXPLAIN: write refused")
	}
	if again, err := stepRows(s); err != nil || !slices.Equal(again, first) {
		t.Errorf("after Reset: %v, %v; want %v", again, err, first)
	}
}

// TestStepClosed: a closed statement does not run (sqlite3 has freed it:
// SQLITE_MISUSE), and does not count as running.
func TestStepClosed(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "CREATE TABLE t(a); INSERT INTO t VALUES(1); CREATE TABLE w(a NOT NULL);")
	conn := openConn(t, db)
	s := mustPrepare(t, conn, "SELECT a FROM t")
	s.Step()
	s.Close()
	for range 2 {
		if ok, err := s.Step(); ok || errString(err) != "bad parameter or other API misuse" {
			t.Errorf("Step after Close = %v, %v", ok, err)
		}
	}
	if refusesWrite(t, conn) {
		t.Errorf("closed: write refused")
	}
}
