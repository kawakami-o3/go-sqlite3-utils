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

// Run feeds sql to sqlite3 on the database at path and returns its stdout.
// The test fails if sqlite3 exits with an error.
func Run(t testing.TB, path, sql string) string {
	t.Helper()
	cmd := exec.Command(Bin(t), "-bail", "-batch", path)
	cmd.Stdin = strings.NewReader(sql)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("sqlite3 %s: %v\nstderr: %s\nsql:\n%s", path, err, stderr.String(), sql)
	}
	return stdout.String()
}

// NewDB creates a database file in a fresh temporary directory by running sql,
// and returns its path. The directory is removed when the test ends.
func NewDB(t testing.TB, sql string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	Run(t, path, sql)
	return path
}
