// Package sqlitecli runs the reference sqlite3 command-line shell from tests.
//
// The real sqlite3 is the test oracle for this project: tests use it to build
// database files for our reader, and to check files written by our writer.
//
// The binary is taken from $SQLITE3 if set, otherwise from PATH. Tests are
// skipped when no binary is found.
package sqlitecli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Bin returns the path to the sqlite3 binary, skipping the test if none is found.
func Bin(t testing.TB) string {
	t.Helper()
	if p := os.Getenv("SQLITE3"); p != "" {
		return p
	}
	p, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 not found; set $SQLITE3 or add it to PATH")
	}
	return p
}

// Pinned is the sqlite3 release the tests are written against. EXPLAIN
// opcode sequences differ between releases, so tests compare them only when
// the oracle is this version.
const Pinned = "3.54.1"

// Version returns the version of the sqlite3 binary, such as "3.54.1".
func Version(t testing.TB) string {
	t.Helper()
	out, err := exec.Command(Bin(t), "--version").Output()
	if err != nil {
		t.Fatalf("sqlite3 --version: %v", err)
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		t.Fatalf("sqlite3 --version: empty output")
	}
	return f[0]
}

// Run feeds sql to sqlite3 on the database at path and returns its stdout.
// The test fails if sqlite3 exits with an error.
func Run(t testing.TB, path, sql string) string {
	t.Helper()
	out, errOut, err := run(t, path, sql)
	if err != nil {
		t.Fatalf("sqlite3 %s: %v\nstderr: %s\nsql:\n%s", path, err, errOut, sql)
	}
	return out
}

// RunErr is like Run, but returns sqlite3's error message instead of failing
// the test. The message is the text after "Parse error near line N: " or
// "Error near line N: " on the first line of stderr, or "" if sqlite3
// succeeded.
func RunErr(t testing.TB, path, sql string) (stdout, errMsg string) {
	t.Helper()
	out, errOut, err := run(t, path, sql)
	if err == nil {
		return out, ""
	}
	line, _, _ := strings.Cut(errOut, "\n")
	for _, prefix := range []string{"Parse error near line ", "Error near line ", "Runtime error near line "} {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			if _, msg, ok := strings.Cut(rest, ": "); ok {
				return out, msg
			}
		}
	}
	if rest, ok := strings.CutPrefix(line, "Error: "); ok {
		return out, rest
	}
	t.Fatalf("sqlite3 %s: %v: unrecognized stderr: %s\nsql:\n%s", path, err, errOut, sql)
	return "", ""
}

func run(t testing.TB, path, sql string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := exec.Command(Bin(t), "-bail", "-batch", path)
	cmd.Stdin = strings.NewReader(sql)
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

// NewDB creates a database file in a fresh temporary directory by running sql,
// and returns its path. The directory is removed when the test ends.
func NewDB(t testing.TB, sql string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	Run(t, path, sql)
	return path
}
