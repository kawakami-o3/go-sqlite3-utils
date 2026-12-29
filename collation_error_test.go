package sqlite3utils_test

import (
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// TestCollationErrors: of several unknown collations, the error names the
// last one sqlite3 looks up, which depends on where it stops coding after
// an error.
func TestCollationErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "CREATE TABLE t(a, b); CREATE TABLE p(id INTEGER PRIMARY KEY, c, d);")
	// refused are statements this package refuses though sqlite3 reports an
	// error: some of the rows are a co-routine,
	// coded before the others.
	refused := map[string]bool{
		"INSERT INTO t VALUES (a = 1 COLLATE n1, 1), (1 COLLATE n2, 2), (1 = 1 COLLATE n3, 3)":           true,
		"INSERT INTO t VALUES (CAST(1 AS TEXT) COLLATE n1, 1), (1, 1 = 1 COLLATE n2), (2, 2 COLLATE n3)": true,
		"INSERT INTO t VALUES (1 COLLATE n1 IN (1, 2), 1), (2, 2), (1 IS 1, 3 COLLATE n2 IN (1, 2))":     true,
	}
	stmts := []string{
		"SELECT 1 FROM t WHERE (a COLLATE nope2 IN (1, 2)) + (b COLLATE nope IN (1, 2))",
		"SELECT 1 FROM t WHERE ((b COLLATE nope BETWEEN true AND a) COLLATE nope2 BETWEEN (b + 1) AND (b COLLATE nope))",
		"SELECT (NULL = 1 COLLATE nope2) COLLATE nope IN (1, 2) FROM t",
		// A comparison looks up no collation after an error.
		"SELECT a = 1 COLLATE n1, a = 1 COLLATE n2 FROM t",
		"SELECT a COLLATE n1 IN (1, 2), a = 1 COLLATE n2 FROM t",
		"SELECT a = 1 COLLATE n1, a COLLATE n2 IN (1, 2) FROM t",
		"SELECT CASE a COLLATE n1 WHEN 1 THEN b COLLATE n2 IN (1, 2) END FROM t",
		// IN: compared one by one, or with an index.
		"SELECT a COLLATE n1 IN (b COLLATE n2 IN (1, 2), 2) FROM t",
		"SELECT (a COLLATE n1 IN (1, 2)) COLLATE n2 IN (1, 2, 3) FROM t",
		"SELECT (a COLLATE n1 IN (1, 2, 3)) COLLATE n2 IN (4, 5, 6) FROM t",
		"SELECT 1 COLLATE n1 IN (1, 2, 3 COLLATE n2 IN (1, 2)) FROM t",
		// WHERE: constant propagation, the KeyInfos, LIMIT, the analysis.
		"SELECT a FROM t WHERE a = 1 COLLATE n1 AND b = 1 COLLATE n2",
		"SELECT a FROM t WHERE (a COLLATE n1 = b COLLATE n2) IS NULL",
		"SELECT a FROM t WHERE a COLLATE n1 = b COLLATE n2",
		"SELECT DISTINCT a COLLATE n1 FROM t ORDER BY b COLLATE n2, a COLLATE n3",
		"SELECT a FROM t ORDER BY a COLLATE n1 LIMIT (1 COLLATE n2 IN (1, 2))",
		"SELECT a FROM t ORDER BY a COLLATE n1 LIMIT (1 = 1 COLLATE n2)",
		"SELECT DISTINCT a COLLATE n1 FROM t LIMIT (1 COLLATE n2 IN (1, 2))",
		"SELECT a FROM t WHERE b = a COLLATE n1 LIMIT (1 COLLATE n2 IN (1, 2))",
		"SELECT a = 1 COLLATE n1 FROM t LIMIT 1 OFFSET (1 COLLATE n2 IN (1, 2))",
		// Nothing is coded after an error in the analysis, or in a term
		// that reads no table; the columns are after one in the loop.
		"SELECT a COLLATE n1 IN (1, 2) FROM t WHERE a = b COLLATE n2",
		"SELECT a COLLATE n1 IN (1, 2) FROM t WHERE 1 COLLATE n2 IN (1, 2)",
		"SELECT a COLLATE n1 IN (1, 2) FROM t WHERE a + 1 COLLATE n2 IN (1, 2)",
		"SELECT 1 COLLATE n1 IN (1, 2) WHERE 1 COLLATE n2 IN (1, 2)",
		"SELECT c COLLATE n1 IN (1, 2) FROM p WHERE id = 1 AND c COLLATE n2 IN (2)",
		"UPDATE t SET a = b COLLATE n1 IN (1, 2) WHERE 1 COLLATE n2 IN (1, 2)",
		"UPDATE t SET a = b COLLATE n1 IN (1, 2) WHERE a + 1 COLLATE n2 IN (1, 2)",
		"UPDATE t SET a = b COLLATE n1 IN (1, 2), b = a COLLATE n2 IN (1, 2)",
		"DELETE FROM t WHERE 1 COLLATE n1 IN (1, 2) AND a COLLATE n2 IN (1, 2)",
		"DELETE FROM t WHERE a COLLATE n1 IN (1, 2) AND b COLLATE n2 IN (1, 2)",
		"SELECT a FROM t WHERE b = a COLLATE n1 AND 1 COLLATE n2 IN (1, 2)",
		// The other terms are coded in each branch of an OR loop, then in
		// the loop itself.
		"SELECT 1 FROM p WHERE (id = 1 OR id = 2) AND c COLLATE n1 IN (1, 2) AND d COLLATE n2 IN (1, 2)",
		"SELECT d COLLATE n3 IN (1, 2) FROM p WHERE (id = 1 OR id > 2) AND c COLLATE n1 IN (1, 2) AND d COLLATE n2 = 1",
		// The factored constants, only without an error before them.
		"SELECT 1 COLLATE n1 IN (1, 2), 1 = 1 COLLATE n2 FROM t",
		"SELECT a = 1 COLLATE n1, a + (1 COLLATE n2 IN (1, 2)) FROM t",
		"SELECT a + (1 COLLATE n1 IN (1, 2)), a + (1 COLLATE n2 IN (1, 2)) FROM t",
		"DELETE FROM t WHERE a = 1 COLLATE n1 AND a + (1 COLLATE n2 IN (1, 2))",
		"UPDATE t SET a = b = 1 COLLATE n1, b = a + (1 COLLATE n2 IN (1, 2))",
		// INSERT.
		"INSERT INTO t VALUES (1 COLLATE n1 IN (1, 2), 1 COLLATE n2 IN (1, 2))",
		"INSERT INTO t VALUES (1 COLLATE n1 IN (1, 2), 1), (1 COLLATE n2 IN (1, 2), 2)",
		"INSERT INTO t VALUES (1 = 1 COLLATE n1, 1), (zz, 2), (3)",
		"INSERT INTO t VALUES (1 COLLATE n1 IN (1, 2), 1), (1 IS 1, 1 COLLATE n2 IN (1, 2))",
		"INSERT INTO t VALUES (1 IS 1, 1 COLLATE n1 IN (1, 2)), (1 IS 1, 1 COLLATE n2 IN (1, 2)), (1 IS 1, 1 COLLATE n3 = 1)",
		"INSERT INTO t VALUES (1 IS 1 COLLATE n1, 1 COLLATE n2 IN (1, 2)), (1 IS 1, 1 COLLATE n3 IN (1, 2))",
		"INSERT INTO t VALUES (1 IS 1, 1 COLLATE n1 IN (1, 2)), (1 IS 1 COLLATE n2, 1 COLLATE n3 IN (1, 2)), (1 IS 1, 2 COLLATE n4 IN (1, 2))",
		"INSERT INTO t VALUES (a, 1), (1, 2), (3), (zz, 4)", "INSERT INTO nosuch VALUES (a, 1), (1, 2), (3)", "INSERT INTO t VALUES (a, 1), (1), (3)",
		"INSERT INTO t SELECT c COLLATE n1 IN (1, 2), d COLLATE n2 IN (1, 2) FROM p",
		"INSERT INTO t SELECT c COLLATE n1 IN (1, 2) FROM p",
	}
	for s := range refused {
		stmts = append(stmts, s)
	}
	for _, s := range stmts {
		_, want := sqlitecli.RunErr(t, db, cliPrelude+"EXPLAIN "+s+";\n")
		got := errString(goExec(db, "EXPLAIN "+s))
		if want == "" {
			t.Errorf("%s: sqlite3 reports no error", s)
		}
		if strings.HasPrefix(got, "unsupported:") && refused[s] {
			continue
		}
		if got != want || refused[s] {
			t.Errorf("%s: err = %q, want %q", s, got, want)
		}
	}
}
