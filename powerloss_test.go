package sqlite3utils_test

import (
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vfs/crashfs"
)

const (
	powerDB = "test.db"
	// powerCache is few enough pages that the statements write some early.
	powerCache = 10
)

// powerSteps is what is written when the power fails. A step that fails
// must change nothing.
var powerSteps = []string{
	"INSERT INTO t(b) VALUES('one')",
	updateAll,
	growCopy,
	growDup, // fails after pages were written
	"DELETE FROM t WHERE a>30",
	"CREATE TABLE u(a, b)", // takes a page from the freelist
	"INSERT INTO u SELECT b, a FROM s",
	"DELETE FROM u",
	"BEGIN; " + updateAll + "; SAVEPOINT a; INSERT INTO u SELECT b, a FROM s; SAVEPOINT b; DELETE FROM s WHERE a%2=0; ROLLBACK TO a; " +
		"DELETE FROM t WHERE a%3=0; COMMIT",
	"SAVEPOINT a; CREATE TABLE v(a); INSERT INTO t(b) SELECT b FROM s; ROLLBACK TO a; INSERT INTO u SELECT a, b FROM t; RELEASE a",
	"UPDATE s SET b='z' WHERE a=100001",
}

func powerFile(t *testing.T) map[string][]byte {
	t.Helper()
	return map[string][]byte{powerDB: readFile(t, sqlitecli.NewDB(t, lockSetup(1024, 120)+copySetup))}
}

// powerRows is the schema and every row of the database.
func powerRows(conn *sqlite.Conn) string {
	s := goLines(conn, "SELECT name, sql FROM sqlite_schema") + goLines(conn, "SELECT a, b FROM t") + goLines(conn, "SELECT a, b FROM s")
	if strings.Contains(s, "CREATE TABLE u") {
		s += goLines(conn, "SELECT a, b FROM u")
	}
	return s
}

// powerStates returns the rows before each step and after the last.
func powerStates(t *testing.T, files map[string][]byte) []string {
	t.Helper()
	conn := openCrash(t, crashfs.New(files))
	states := []string{powerRows(conn)}
	for _, sql := range powerSteps {
		if err := conn.Exec(sql); (err != nil) != (sql == growDup) {
			t.Fatalf("%s: %v", sql, err)
		}
		states = append(states, powerRows(conn))
	}
	for i, s := range states {
		if strings.Contains(s, "error:") {
			t.Fatalf("state %d: %.200q", i, s)
		}
	}
	return states
}

func openCrash(t *testing.T, fs *crashfs.FS) *sqlite.Conn {
	t.Helper()
	conn, err := sqlite.OpenVFS(fs, powerDB, powerCache)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

// readCrash opens the files after a power failure, which rolls back what
// was under way, and returns the rows or the error.
func readCrash(fs *crashfs.FS) string {
	conn, err := sqlite.OpenVFS(fs, powerDB, powerCache)
	if err != nil {
		return "error: " + err.Error()
	}
	defer conn.Close()
	return powerRows(conn)
}

// failPower runs the steps, with the power failing before every operation
// on the files, and calls check with what the files may then hold and the
// states the rows may be in. The syncs that ignore picks are left out. It
// stops when check returns false.
func failPower(t *testing.T, files map[string][]byte, states []string, seed int64, ignore func(crashfs.Op) bool,
	check func(at string, files map[string][]byte, allowed []string) bool) {
	t.Helper()
	fs := crashfs.New(files)
	rnd := rand.New(rand.NewSource(seed))
	step, ops, stop := 0, 0, false
	fs.Ignore = ignore
	fs.Before = func(op crashfs.Op) error {
		if stop {
			return nil
		}
		ops++
		allowed := states[step : step+2]
		if step > 0 && fs.Unsynced(powerDB+"-journal") {
			// The deletion of a journal is not synced (synchronous=FULL),
			// so the last commit may be undone.
			allowed = states[step-1 : step+2]
		}
		for range 3 {
			at := fmt.Sprintf("seed %d, step %d (%.30s), operation %d, before %v", seed, step, powerSteps[step], ops, op)
			if !check(at, fs.Crash(rnd), allowed) {
				stop = true
				return nil
			}
		}
		return nil
	}
	conn := openCrash(t, fs)
	for i, sql := range powerSteps {
		step = i
		_ = conn.Exec(sql)
	}
	fs.Before = nil
	if stop {
		return
	}
	if ops < 150 {
		t.Errorf("only %d operations", ops)
	}
	if got := powerRows(conn); got != states[len(states)-1] {
		t.Errorf("without a failure the rows are not those expected")
	}
}

func oneOf(s string, list []string) bool {
	for _, l := range list {
		if s == l {
			return true
		}
	}
	return false
}

// TestPowerLoss: whenever the power fails, the rows are those before or
// after a step. Some of the files are read by sqlite3 too, and in some the
// power fails again during the rollback.
func TestPowerLoss(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	files := powerFile(t)
	states := powerStates(t, files)
	for seed := range int64(8) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			n, again := 0, 0
			rnd := rand.New(rand.NewSource(-seed - 1))
			failPower(t, files, states, seed, nil, func(at string, files map[string][]byte, allowed []string) bool {
				n++
				fs := crashfs.New(files)
				if n%20 == 0 {
					fs.Before = func(op crashfs.Op) error {
						again++
						if got := readCrash(crashfs.New(fs.Crash(rnd))); !oneOf(got, allowed) {
							t.Errorf("%s; again before %v: reads %.200q", at, op, got)
						}
						return nil
					}
				}
				if got := readCrash(fs); !oneOf(got, allowed) {
					t.Errorf("%s: reads %.200q", at, got)
					return false
				}
				if n%60 == int(seed)*7 {
					dir := t.TempDir()
					for name, b := range files {
						writeFile(t, filepath.Join(dir, name), b)
					}
					db := filepath.Join(dir, powerDB)
					if got := cliLines(t, db, "PRAGMA integrity_check"); got != "ok\n" {
						t.Errorf("%s: sqlite3 finds %.200q", at, got)
					}
					if got := readCrash(crashfs.New(map[string][]byte{powerDB: readFile(t, db)})); !oneOf(got, allowed) {
						t.Errorf("%s: after sqlite3 rolled back, reads %.200q", at, got)
					}
				}
				return true
			})
			t.Logf("%d failures, %d during a rollback", n, again)
		})
	}
}

// TestPowerLossFinds: with a kind of sync left out, TestPowerLoss would
// fail. (Not so for the first of the two syncs of the journal alone: the
// checksums cover for it.)
func TestPowerLossFinds(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	files := powerFile(t)
	states := powerStates(t, files)
	for name, op := range map[string]crashfs.Op{
		"database":  {Kind: crashfs.Sync, Name: powerDB},
		"journal":   {Kind: crashfs.Sync, Name: powerDB + "-journal"},
		"directory": {Kind: crashfs.SyncDir, Name: powerDB},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			found := false
			for seed := int64(0); seed < 4 && !found; seed++ {
				failPower(t, files, states, seed, func(o crashfs.Op) bool { return o == op }, func(at string, files map[string][]byte, allowed []string) bool {
					found = !oneOf(readCrash(crashfs.New(files)), allowed)
					return !found
				})
			}
			if !found {
				t.Error("no failure of the power showed it")
			}
		})
	}
}

// TestDiskErrors has each operation on the files fail once: the statement
// fails and changes nothing, or did not need it, and the connection goes on.
func TestDiskErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	files := powerFile(t)
	states := powerStates(t, files)
	for _, e := range []struct {
		err  error
		want string
	}{
		{syscall.EIO, "disk I/O error"},
		{syscall.ENOSPC, "database or disk is full"},
	} {
		t.Run(e.want, func(t *testing.T) {
			t.Parallel()
			failed := 0
			for at := 1; ; at++ {
				fs := crashfs.New(files)
				ops, hit := 0, crashfs.Op{}
				fs.Before = func(op crashfs.Op) error {
					if ops++; ops != at {
						return nil
					}
					hit = op
					return e.err
				}
				conn := openCrash(t, fs)
				for i, sql := range powerSteps {
					before := hit
					err := conn.Exec(sql)
					where := fmt.Sprintf("operation %d, %v, in step %d (%.30s)", at, hit, i, sql)
					if hit != before && err != nil && !strings.HasPrefix(err.Error(), "UNIQUE") {
						failed++
						// Only what writes finds the disk full.
						want := e.want
						if hit.Kind != crashfs.Write {
							want = "disk I/O error"
						}
						if hit.Kind == crashfs.Create {
							want = "unable to open database file"
						}
						if err.Error() != want {
							t.Errorf("%s: err = %q, want %q", where, err, want)
						}
						_ = conn.Exec("ROLLBACK") // of a transaction still open
						if got := powerRows(conn); got != states[i] {
							t.Errorf("%s: then reads %.200q", where, got)
						}
						err = conn.Exec(sql)
					}
					if (err != nil) != (sql == growDup) || errors.Is(err, e.err) {
						t.Errorf("%s: err = %v", where, err)
					}
					if got := powerRows(conn); got != states[i+1] {
						t.Fatalf("%s: reads %.200q", where, got)
					}
				}
				if len(fs.Files()) != 1 {
					t.Errorf("operation %d, %v: a journal is left", at, hit)
				}
				if hit.Kind == "" {
					break
				}
			}
			t.Logf("%d statements failed", failed)
		})
	}
}
