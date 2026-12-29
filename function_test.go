package sqlite3utils_test

import (
	"os"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// TestFunctionErrors: a statement that calls a function this package cannot
// run reports the errors sqlite3 finds in it, and is refused only if there
// is none.
func TestFunctionErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "CREATE TABLE t(a, b); INSERT INTO t VALUES(1, 2); CREATE TABLE ix(a, b); CREATE INDEX ixa ON ix(a);"+
		"CREATE VIEW v AS SELECT a, b FROM t; CREATE VIEW broken AS SELECT zz FROM t; CREATE VIEW list(p) AS SELECT a FROM t; CREATE VIEW short(p) AS SELECT a, b FROM t;")
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	// Statements refused though sqlite3 reports an error: aggregates are
	// not coded.
	refused := map[string]bool{
		"INSERT INTO t VALUES (count(1) AND (1 IS NULL), 2, 3), (4, 5, 6)": true,
		"SELECT a FROM t ORDER BY sum(a)":                                  true,
		"SELECT max(a COLLATE nope) FROM t":                                true,
		"INSERT INTO t SELECT count(*) FROM t":                             true,
		"SELECT max(a = 'x' COLLATE n1, b = 'x' COLLATE n2) FROM t":        true,
	}
	stmts := []string{
		"SELECT nofunc()", "SELECT nofunc(a) FROM t", "SELECT NoFunc(zz), yy FROM t", "SELECT a FROM t WHERE nofunc(a) OR zz",
		"SELECT [no func](a) FROM t", "SELECT nofunc(DISTINCT 1)", "SELECT nofunc(*)", "SELECT nofunc(ALL 1, 2)",
		"SELECT abs()", "SELECT ABS(a, b) FROM t", "SELECT abs(*) FROM t", "SELECT abs(ALL *) FROM t", "SELECT count(DISTINCT *) FROM t",
		"SELECT like(*)", "SELECT like(DISTINCT 1, 2)", "SELECT like(ALL 1, 2)", "SELECT coalesce(1)", "SELECT coalesce(1, zz)",
		"SELECT max()", "SELECT max(1, 2)", "SELECT max(a, zz) FROM t", "SELECT char()", "SELECT sum() FROM t", "SELECT count(a, b) FROM t",
		"SELECT abs(1), zz", "SELECT abs(1) FROM t WHERE zz", "SELECT abs(a) FROM t ORDER BY 2", "SELECT abs(1) LIMIT a",
		"SELECT a -> 1 FROM t", "SELECT a ->> zz FROM t", "SELECT a -> 1 || zz FROM t", "SELECT current_time, zz",
		"SELECT likelihood(a, 1) FROM t", "SELECT likelihood(a, 1.5) FROM t", "SELECT likelihood(a, 1.0) FROM t",
		"SELECT likelihood(a, 1e0) FROM t", "SELECT likelihood(zz, 2) FROM t", "SELECT likelihood(a, -0.5) FROM t",
		"SELECT sqlite_rename_table(1)", "SELECT sqlite_fail(1, 2)", "SELECT load_extension(zz)",
		"SELECT sum(sum(a)) FROM t", "SELECT sum(max(a, b)) FROM t", "SELECT a FROM t WHERE sum(a)", "SELECT count(a) FROM t LIMIT max(1)",
		"SELECT count(a) c FROM t WHERE count(c)", "SELECT count(a) c FROM t ORDER BY sum(c)", "SELECT a + count(b) c FROM t WHERE max(c)",
		"SELECT rank() FROM t", "SELECT lag(zz) FROM t", "SELECT median(a), nofunc(1) FROM t",
		"UPDATE t SET a = sum(b)", "UPDATE t SET a = abs(1), a = abs(b, 1) WHERE zz", "UPDATE t SET a = abs(1), zz = 2",
		"UPDATE t SET a = abs(1) WHERE nofunc(a)", "UPDATE t SET a = abs(b)", "DELETE FROM t WHERE sum(a)", "DELETE FROM t WHERE abs(a) AND zz",
		"DELETE FROM t WHERE abs(a)", "DELETE FROM ix WHERE abs(a, b)", "UPDATE ix SET a = abs(a) = 'x' COLLATE nope",
		"INSERT INTO t VALUES (count(1), 2)", "INSERT INTO t VALUES (abs(1))", "INSERT INTO t(a) VALUES (abs(1), 2)",
		"INSERT INTO t VALUES (3, 4), (count(1), 2), (nofunc(1), 3)", "INSERT INTO t VALUES (zz, 1), (yy, 2)",
		"INSERT INTO t(a, a) VALUES (1), (1 IS 1, 2)", "INSERT INTO t VALUES (random(), 2), (random()), (count(1), 1)", "INSERT INTO t VALUES (zz, 2), (3)",
		"INSERT INTO t VALUES (1), (1, 2)", "INSERT INTO t VALUES (1), (1, 2) syntax error", "INSERT INTO t VALUES (1 = 'x' COLLATE nope), (1, 2)",
		"INSERT INTO t VALUES (likelihood(1, 1)), (1, 2)", "INSERT INTO t VALUES (1, 2), (likelihood(1, 1), 2)",
		"INSERT INTO t VALUES (1, 2), (likelihood(1, 1), zz)", "INSERT INTO t VALUES (likelihood(1, 1), 2), (3, 4)", "INSERT INTO t VALUES (1, 2), (likelihood(1, 1), 2 = 1 COLLATE nope)", "INSERT INTO t VALUES (1), (like(1)), (1, 2)",
		"SELECT a FROM t WHERE (abs(a) IS NULL) AND zz",

		"INSERT INTO t VALUES (count(1), 2), (3, 4)", "INSERT INTO t(zz) VALUES (abs(1)), (1, 2)", "INSERT INTO nosuch VALUES (1 = 'x' COLLATE nope), (abs(1))",
		"INSERT INTO nosuch VALUES (1 = 'x' COLLATE nope), (random())", "SELECT * FROM short", "SELECT zz FROM short", "SELECT count(*) FROM short",
		"INSERT INTO t VALUES (abs(1), 2), (3, 4)", "INSERT INTO t VALUES (abs(1)), (abs(2))",
		"INSERT INTO t SELECT abs(a) FROM t", "INSERT INTO t SELECT abs(a, b), b FROM ix",
		"SELECT abs(a = 'x' COLLATE nope) FROM t", "SELECT max(a, b COLLATE nope) FROM t", "SELECT max(1, b COLLATE nope) FROM t",
		"SELECT nullif(1, b COLLATE nope) FROM t", "SELECT abs(b COLLATE nope) FROM t", "SELECT iif(0, a = 'x' COLLATE nope, 1) FROM t",
		"SELECT a FROM t WHERE unlikely(a) = b COLLATE nope", "SELECT abs(a) COLLATE nope FROM t ORDER BY 1",
		"SELECT abs(a = 'x' COLLATE n1, b = 'x' COLLATE n2) FROM t WHERE 0",
		"SELECT * FROM v", "SELECT zz FROM v", "SELECT rowid FROM v", "SELECT v.a FROM v AS q", "SELECT a FROM v WHERE nofunc(a)",
		"SELECT * FROM broken", "SELECT zz FROM broken", "SELECT p FROM list", "SELECT a FROM list", "INSERT INTO t SELECT * FROM broken",
		"INSERT INTO t SELECT zz, 1 FROM v",
		"SELECT nofunc(" + strings.Repeat("1, ", 999) + "1)", "SELECT \"no func\"(" + strings.Repeat("1, ", 1000) + "1)",
		"EXPLAIN SELECT load_extension(1)", "EXPLAIN SELECT abs()", "EXPLAIN SELECT nofunc()", "EXPLAIN SELECT nofunc(zz)",
	}
	for s := range refused {
		stmts = append(stmts, s)
	}
	for _, s := range stmts {
		// The transaction keeps the statements that work from changing db.
		_, want := sqlitecli.RunErr(t, db, cliPrelude+"BEGIN; "+s+"; ROLLBACK;\n")
		got := errString(goExec(db, s))
		if unsup := strings.HasPrefix(got, "unsupported:"); unsup && (want == "" || refused[s]) {
			continue
		}
		if got != want || refused[s] {
			t.Errorf("%.80s: err = %q, want %q", s, got, want)
		}
	}
	after, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Error("the file changed")
	}
}
