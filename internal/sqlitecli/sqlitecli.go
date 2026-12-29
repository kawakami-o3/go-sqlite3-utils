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
	"sort"
	"strconv"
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

// PinnedOptions are the compile options of the default build of Pinned
// (the amalgamation's ./configure with no options, as scripts/build-sqlite.sh
// and CI make it), without COMPILER=. Code generation depends on some of
// them (ENABLE_PREUPDATE_HOOK adds an OP_Delete to CREATE TABLE,
// ENABLE_STAT4 changes plans after ANALYZE), so the oracle must be this
// build.
var PinnedOptions = []string{
	"ATOMIC_INTRINSICS=1", "DEFAULT_AUTOVACUUM", "DEFAULT_CACHE_SIZE=-2000",
	"DEFAULT_FILE_FORMAT=4", "DEFAULT_JOURNAL_SIZE_LIMIT=-1", "DEFAULT_MMAP_SIZE=0",
	"DEFAULT_PAGE_SIZE=4096", "DEFAULT_PCACHE_INITSZ=20", "DEFAULT_RECURSIVE_TRIGGERS",
	"DEFAULT_SECTOR_SIZE=4096", "DEFAULT_SYNCHRONOUS=2", "DEFAULT_WAL_AUTOCHECKPOINT=1000",
	"DEFAULT_WAL_SYNCHRONOUS=2", "DEFAULT_WORKER_THREADS=0", "DIRECT_OVERFLOW_READ", "DQS=0",
	"ENABLE_BYTECODE_VTAB", "ENABLE_DBPAGE_VTAB", "ENABLE_DBSTAT_VTAB", "ENABLE_EXPLAIN_COMMENTS",
	"ENABLE_FTS3", "ENABLE_FTS4", "ENABLE_MATH_FUNCTIONS", "ENABLE_OFFSET_SQL_FUNC",
	"ENABLE_PERCENTILE", "ENABLE_RTREE", "ENABLE_STMTVTAB", "ENABLE_UNKNOWN_SQL_FUNCTION",
	"MALLOC_SOFT_LIMIT=1024", "MAX_ATTACHED=10", "MAX_COLUMN=2000", "MAX_COMPOUND_SELECT=500",
	"MAX_DEFAULT_PAGE_SIZE=8192", "MAX_EXPR_DEPTH=1000", "MAX_FUNCTION_ARG=1000",
	"MAX_LENGTH=1000000000", "MAX_LIKE_PATTERN_LENGTH=50000", "MAX_MMAP_SIZE=0x7fff0000",
	"MAX_PAGE_COUNT=0xfffffffe", "MAX_PAGE_SIZE=65536", "MAX_SCHEMA=10000000",
	"MAX_SQL_LENGTH=1000000000", "MAX_TRIGGER_DEPTH=1000", "MAX_VARIABLE_NUMBER=32766",
	"MAX_VDBE_OP=250000000", "MAX_WORKER_THREADS=8", "MUTEX_PTHREADS", "STRICT_SUBTYPE",
	"SYSTEM_MALLOC", "TEMP_STORE=1", "THREADSAFE=1",
}

// OptionsDiff compares the compile options of the sqlite3 binary with
// PinnedOptions and describes the difference, or returns "" if they match.
func OptionsDiff(t testing.TB) string {
	t.Helper()
	out, err := exec.Command(Bin(t), ":memory:", "pragma compile_options").Output()
	if err != nil {
		t.Fatalf("sqlite3 pragma compile_options: %v", err)
	}
	return optionsDiff(strings.Fields(string(out)))
}

// optionsDiff compares the options listed with PinnedOptions.
func optionsDiff(options []string) string {
	have := map[string]bool{}
	for _, o := range options {
		if !strings.HasPrefix(o, "COMPILER=") {
			have[o] = true
		}
	}
	var extra, missing []string
	want := map[string]bool{}
	for _, o := range PinnedOptions {
		want[o] = true
		if !have[o] {
			missing = append(missing, o)
		}
	}
	for o := range have {
		if !want[o] {
			extra = append(extra, o)
		}
	}
	if len(extra) == 0 && len(missing) == 0 {
		return ""
	}
	sort.Strings(extra)
	return "extra " + strings.Join(extra, " ") + "; missing " + strings.Join(missing, " ")
}

// StepsBin returns the path of sqlite3-steps (scripts/steps.c), which
// scripts/build-sqlite.sh installs next to sqlite3. When it is missing,
// the test fails if sqlite3 is the pinned build, which the script always
// builds it with (so that a passing run means it ran), and is skipped
// otherwise. It is skipped too when it is not built as the pinned sqlite3.
func StepsBin(t testing.TB) string {
	t.Helper()
	p := filepath.Join(filepath.Dir(Bin(t)), "sqlite3-steps")
	if _, err := os.Stat(p); err != nil {
		if Version(t) == Pinned && OptionsDiff(t) == "" {
			t.Fatalf("sqlite3-steps not found next to the pinned sqlite3 %s; run scripts/build-sqlite.sh again", Bin(t))
		}
		t.Skip("sqlite3-steps not found next to sqlite3; run scripts/build-sqlite.sh")
	}
	cmd := exec.Command(p, ":memory:")
	cmd.Stdin = strings.NewReader("options\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("sqlite3-steps options: %v", err)
	}
	if d := optionsDiff(strings.Fields(string(out))); d != "" {
		t.Skipf("sqlite3-steps is not the pinned build: %s", d)
	}
	return p
}

// Steps runs script on the database at path with sqlite3-steps (one
// command a line: prepare, step, reset, finalize, exec) and returns its
// output.
func Steps(t testing.TB, path, script string) string {
	t.Helper()
	cmd := exec.Command(StepsBin(t), path)
	cmd.Stdin = strings.NewReader(script)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("sqlite3-steps %s: %v: %s\nscript:\n%s", path, err, errOut.String(), script)
	}
	return out.String()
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
	msg, ok := errorMessage(line)
	if !ok {
		t.Fatalf("sqlite3 %s: %v: unrecognized stderr: %s\nsql:\n%s", path, err, errOut, sql)
	}
	return out, msg
}

// errorMessage takes the message out of a line the shell reports an error
// with.
func errorMessage(line string) (string, bool) {
	for _, prefix := range []string{"Parse error near line ", "Error near line ", "Runtime error near line "} {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			if _, msg, ok := strings.Cut(rest, ": "); ok {
				return msg, true
			}
		}
	}
	return strings.CutPrefix(line, "Error: ")
}

// RunAll runs sql, going on after a statement that fails, and returns the
// message of each error.
func RunAll(t testing.TB, path, sql string) (errMsgs []string) {
	t.Helper()
	_, errMsgs = RunBoth(t, path, sql)
	return errMsgs
}

// RunBoth is like RunAll, and returns the output too.
func RunBoth(t testing.TB, path, sql string) (stdout string, errMsgs []string) {
	t.Helper()
	stdout, errOut, _ := run(t, path, ".bail off\n"+sql)
	for _, line := range strings.Split(errOut, "\n") {
		if msg, ok := errorMessage(line); ok {
			errMsgs = append(errMsgs, msg)
		}
	}
	return stdout, errMsgs
}

// RunUnsafe is like Run, with sqlite3's --unsafe-testing option, which
// lets sql use the .testctrl commands that change sqlite3's internals.
func RunUnsafe(t testing.TB, path, sql string) string {
	t.Helper()
	out, errOut, err := run(t, path, sql, "--unsafe-testing")
	if err != nil {
		t.Fatalf("sqlite3 %s: %v\nstderr: %s\nsql:\n%s", path, err, errOut, sql)
	}
	return out
}

func run(t testing.TB, path, sql string, opts ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := exec.Command(Bin(t), append(opts, "-bail", "-batch", path)...)
	cmd.Stdin = strings.NewReader(sql)
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

// NewDB creates a database file in a fresh temporary directory by running sql,
// and returns its path. The directory is removed when the test ends. The
// file is not synced, which does not show in it.
func NewDB(t testing.TB, sql string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	Run(t, path, "PRAGMA synchronous=OFF;\n"+sql)
	return path
}

// CacheStats runs the statements one after another on a copy of the
// database at path, on one connection, with sqlite3's statistics on, and
// returns for each the page cache hits, misses, writes and spills (the
// "Page cache" lines of .stats, which the shell resets after each
// statement). A statement that fails still reports its counters.
func CacheStats(t testing.TB, path string, stmts []string) [][4]int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cp := filepath.Join(t.TempDir(), "stats.db")
	if err := os.WriteFile(cp, data, 0o644); err != nil {
		t.Fatal(err)
	}
	res, _ := CacheStatsIn(t, cp, stmts)
	return res
}

// CacheStatsIn is CacheStats on the database at path itself, which the
// statements change. It also returns what sqlite3 printed.
func CacheStatsIn(t testing.TB, path string, stmts []string) ([][4]int, string) {
	t.Helper()
	script := ".stats on\n"
	for _, s := range stmts {
		script += s + ";\n"
	}
	cmd := exec.Command(Bin(t), "-batch", path)
	cmd.Stdin = strings.NewReader(script)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	_ = cmd.Run()
	var res [][4]int
	for _, line := range strings.Split(out.String(), "\n") {
		for i, name := range []string{"hits", "misses", "writes", "spills"} {
			rest, ok := strings.CutPrefix(line, "Page cache "+name+":")
			if !ok {
				continue
			}
			n, err := strconv.Atoi(strings.TrimSpace(rest))
			if err != nil {
				t.Fatalf("sqlite3 .stats: %q: %v", line, err)
			}
			if i == 0 {
				res = append(res, [4]int{})
			}
			res[len(res)-1][i] = n
		}
	}
	if len(res) != len(stmts) {
		t.Fatalf("sqlite3 .stats printed %d counts for %d statements\n%s", len(res), len(stmts), out.String())
	}
	return res, out.String()
}
