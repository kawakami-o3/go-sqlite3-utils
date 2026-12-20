package sqlite3utils_test

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// TestOrderBy compares SELECTs with ORDER BY and LIMIT with sqlite3: rows
// in order, column names and EXPLAIN opcodes.
func TestOrderBy(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, valuesSetup+`;
		CREATE TABLE d(k, s);
		INSERT INTO d VALUES (1, 'a'), (2, 'b'), (1, 'c'), (NULL, 'd'), (2, 'e'), (1, 'f'), (NULL, 'g'), (0, 'h');`)
	var queries []string
	// Every kind of value, in every column, each way.
	for _, col := range []string{"id", "i", "r", "t", "n", "b", "c", "x", "nn", "rt"} {
		for _, dir := range []string{"", " ASC", " DESC", " NULLS FIRST", " NULLS LAST", " ASC NULLS LAST", " DESC NULLS FIRST", " DESC NULLS LAST"} {
			queries = append(queries, "SELECT id, "+col+" FROM v ORDER BY "+col+dir)
		}
		queries = append(queries,
			"SELECT id, "+col+" FROM v ORDER BY "+col+" LIMIT 4",
			"SELECT id, "+col+" FROM v ORDER BY "+col+" DESC NULLS FIRST LIMIT 3 OFFSET 2",
			"SELECT * FROM v ORDER BY "+col+" COLLATE nocase, id DESC",
			"SELECT * FROM v ORDER BY "+col+" COLLATE rtrim DESC LIMIT 5",
		)
	}
	queries = append(queries,
		// Several terms; equal keys keep their insertion order.
		"SELECT * FROM d ORDER BY k",
		"SELECT * FROM d ORDER BY k DESC",
		"SELECT * FROM d ORDER BY k NULLS LAST",
		"SELECT * FROM d ORDER BY k LIMIT 3",
		"SELECT * FROM d ORDER BY k DESC LIMIT 4",
		"SELECT * FROM d ORDER BY k LIMIT 2 OFFSET 2",
		"SELECT * FROM d ORDER BY k, s DESC",
		"SELECT * FROM d ORDER BY k DESC, s",
		"SELECT s FROM d ORDER BY k, rowid DESC",
		"SELECT s, k FROM d ORDER BY k IS NULL, k + 1 DESC, s",
		"SELECT id, i, r FROM v ORDER BY i, r DESC",
		"SELECT id, t, c FROM v ORDER BY c, t COLLATE nocase DESC, id",
		"SELECT id, i FROM v ORDER BY id, i DESC",
		"SELECT id, i FROM v ORDER BY i, id",
		"SELECT * FROM v ORDER BY x, b, rowid",
		"SELECT * FROM v ORDER BY i + r, t || 'z'",
		"SELECT * FROM v ORDER BY i > 2, CASE WHEN t IS NULL THEN 1 ELSE 0 END, -i",
		"SELECT * FROM v ORDER BY like('a%', t), id",
		"SELECT * FROM v ORDER BY 'const', id DESC",
		"SELECT * FROM v ORDER BY NULL",

		// Names: aliases, column numbers, result expressions.
		"SELECT id, t FROM v ORDER BY 2",
		"SELECT id, t FROM v ORDER BY 2 DESC, 1",
		"SELECT id, t FROM v ORDER BY (2)",
		"SELECT id, t FROM v ORDER BY +2, -1",
		"SELECT id, t FROM v ORDER BY 0x2",
		"SELECT id, t FROM v ORDER BY 2147483648",
		"SELECT id, t FROM v ORDER BY 2 COLLATE nocase",
		"SELECT id, t FROM v ORDER BY 2 COLLATE nocase COLLATE rtrim",
		"SELECT * FROM v ORDER BY 4",
		"SELECT id AS t, t FROM v ORDER BY t",
		"SELECT i AS t, t FROM v ORDER BY t DESC",
		"SELECT t AS q FROM v ORDER BY q COLLATE rtrim DESC",
		"SELECT t AS q FROM v ORDER BY q || 'x'",
		"SELECT t AS q FROM v ORDER BY v.q",
		"SELECT i + 1, t FROM v ORDER BY i + 1 DESC LIMIT 4",
		"SELECT i + 1, t FROM v ORDER BY i+1",
		"SELECT i + 1, t FROM v ORDER BY 1 + i",
		"SELECT t, t FROM v ORDER BY t",
		"SELECT t, i, t FROM v ORDER BY t LIMIT 3",
		"SELECT t, t COLLATE nocase FROM v ORDER BY t COLLATE nocase",
		"SELECT 1, 0x1, i FROM v ORDER BY 1, 0x1",
		"SELECT TRUE, true, i FROM v ORDER BY true",
		"SELECT x'01', i FROM v ORDER BY x'01'",
		"SELECT NULL, i FROM v ORDER BY NULL, 2",
		"SELECT i IS TRUE, i FROM v ORDER BY i IS TRUE",
		"SELECT i IS NOT TRUE, i FROM v ORDER BY i IS TRUE",
		"SELECT CAST(i AS TEXT), i FROM v ORDER BY CAST(i AS TEXT)",
		"SELECT v.i, i FROM v ORDER BY main.v.i",
		"SELECT a, b FROM p ORDER BY b",
		"SELECT a FROM p ORDER BY b",
		"SELECT a FROM p ORDER BY a, a, b",

		// Without FROM.
		"SELECT 1 ORDER BY 1",
		"SELECT 1 AS x ORDER BY x LIMIT 1",
		"SELECT 1, 2 ORDER BY 2 DESC, 1",
		"SELECT 1 ORDER BY 1 LIMIT 0",
		"SELECT 1 LIMIT 1 OFFSET 1",
		"SELECT 1 WHERE 0 ORDER BY 1",

		// LIMIT and OFFSET.
		"SELECT * FROM v LIMIT 3",
		"SELECT * FROM v LIMIT 3 OFFSET 2",
		"SELECT * FROM v LIMIT 2, 3",
		"SELECT * FROM v LIMIT 0",
		"SELECT * FROM v LIMIT -1",
		"SELECT * FROM v LIMIT -1 OFFSET 3",
		"SELECT * FROM v LIMIT 3 OFFSET -2",
		"SELECT * FROM v LIMIT 100 OFFSET 7",
		"SELECT * FROM v LIMIT 3 OFFSET 100",
		"SELECT * FROM v LIMIT 1+1",
		"SELECT * FROM v LIMIT (2)",
		"SELECT * FROM v LIMIT +2",
		"SELECT * FROM v LIMIT 0x2",
		"SELECT * FROM v LIMIT '2'",
		"SELECT * FROM v LIMIT 2.0",
		"SELECT * FROM v LIMIT ' 2 '",
		"SELECT * FROM v LIMIT 2 OFFSET '1'",
		"SELECT * FROM v LIMIT 9223372036854775807 OFFSET 3",
		"SELECT * FROM v LIMIT 3 OFFSET 9223372036854775807",
		"SELECT * FROM v LIMIT 2147483648",
		"SELECT * FROM v LIMIT 'x'",
		"SELECT * FROM v LIMIT 1.5",
		"SELECT * FROM v LIMIT NULL",
		"SELECT * FROM v LIMIT 1 OFFSET 'x'",
		"SELECT * FROM v LIMIT 1 OFFSET NULL",
		"SELECT * FROM v LIMIT true",
		"SELECT * FROM v LIMIT 1 = 1",
		"SELECT * FROM v WHERE id > 3 LIMIT 2",
		"SELECT * FROM v WHERE i > 0 LIMIT 2 OFFSET 1",
		"SELECT * FROM v WHERE id = 4 LIMIT 0",
		"SELECT * FROM v ORDER BY t LIMIT 0",
		"SELECT * FROM v ORDER BY t LIMIT -1",
		"SELECT * FROM v ORDER BY t LIMIT -1 OFFSET 2",
		"SELECT * FROM v ORDER BY t LIMIT 1+1 OFFSET 1+1",
		"SELECT * FROM v ORDER BY t LIMIT 'x'",
		"SELECT * FROM v ORDER BY t LIMIT 100 OFFSET 7",
		"SELECT * FROM v ORDER BY t LIMIT 3 OFFSET 100",
		"SELECT * FROM v ORDER BY 2, 1 LIMIT 3",

		// Orders the loop gives: no sort, maybe backwards.
		"SELECT * FROM v ORDER BY id",
		"SELECT * FROM v ORDER BY id DESC",
		"SELECT * FROM v ORDER BY rowid DESC NULLS FIRST",
		"SELECT * FROM v ORDER BY id NULLS LAST",
		"SELECT * FROM v ORDER BY _rowid_ DESC LIMIT 3",
		"SELECT * FROM v ORDER BY id COLLATE nocase DESC",
		"SELECT * FROM v ORDER BY id, t",
		"SELECT * FROM v ORDER BY id DESC, t, 1",
		"SELECT * FROM v ORDER BY id DESC LIMIT 2 OFFSET 1",
		"SELECT * FROM p ORDER BY rowid DESC",
		"SELECT * FROM v WHERE id > 3 ORDER BY id DESC",
		"SELECT * FROM v WHERE id >= 3 ORDER BY id DESC",
		"SELECT * FROM v WHERE id < 20 ORDER BY id DESC",
		"SELECT * FROM v WHERE id <= 20 ORDER BY id DESC",
		"SELECT * FROM v WHERE id > 3 AND id <= 20 ORDER BY id DESC",
		"SELECT * FROM v WHERE id >= 3 AND id < 20 ORDER BY id DESC",
		"SELECT * FROM v WHERE id BETWEEN 2 AND 10 ORDER BY id DESC",
		"SELECT * FROM v WHERE id > 3 AND id <= 20 ORDER BY id",
		"SELECT id FROM v WHERE id >= 2.5 AND id < '20' ORDER BY id DESC",
		"SELECT id FROM v WHERE id > 2.5 ORDER BY id DESC",
		"SELECT id FROM v WHERE id < 2.5 ORDER BY id DESC",
		"SELECT id FROM v WHERE id <= 2.5 ORDER BY id DESC",
		"SELECT id FROM v WHERE id <= -2.5 ORDER BY id DESC",
		"SELECT id FROM v WHERE id < 'x' ORDER BY id DESC",
		"SELECT id FROM v WHERE id <= ' 6 ' ORDER BY id DESC",
		"SELECT id FROM v WHERE id < x'01' ORDER BY id DESC",
		"SELECT id FROM v WHERE id < NULL ORDER BY id DESC",
		"SELECT id FROM v WHERE id >= -100 ORDER BY id DESC",
		"SELECT id FROM v WHERE id > 100 ORDER BY id DESC",
		"SELECT id FROM v WHERE id < -100 ORDER BY id DESC",
		"SELECT id FROM v WHERE id < 9223372036854775807.0 ORDER BY id DESC",
		"SELECT id FROM v WHERE id <= 1e300 ORDER BY id DESC",
		"SELECT id FROM v WHERE id < 10 AND t IS NOT NULL ORDER BY id DESC",
		"SELECT id FROM v WHERE id < 21 ORDER BY id DESC LIMIT 3",
		"SELECT id FROM e AS q ORDER BY rowid DESC",
		"SELECT id FROM v WHERE id = 4 ORDER BY t",
		"SELECT id FROM v WHERE id IS 4 ORDER BY t DESC, i",
		"SELECT id FROM v WHERE rowid = 99 ORDER BY t",
		// Equalities that fix a term.
		"SELECT id FROM v WHERE i = 3 ORDER BY i",
		"SELECT id FROM v WHERE i = 3 ORDER BY i DESC, id",
		"SELECT id FROM v WHERE i = 3 ORDER BY i, rowid DESC",
		"SELECT id FROM v WHERE i = 3 ORDER BY i, rowid DESC, t",
		"SELECT id FROM v WHERE i = 3 AND t = 'a' ORDER BY t, i",
		"SELECT id FROM v WHERE i IS NULL ORDER BY i",
		"SELECT id FROM v WHERE i IS NULL ORDER BY i, id DESC",
		"SELECT id FROM v WHERE nn IS NULL ORDER BY nn",
		"SELECT id FROM v WHERE i IS 3 ORDER BY i",
		"SELECT id FROM v WHERE 3 = i ORDER BY i",
		"SELECT id FROM v WHERE t = 'abc' ORDER BY t COLLATE nocase",
		"SELECT id FROM v WHERE t COLLATE nocase = 'abc' ORDER BY t COLLATE nocase",
		"SELECT id FROM v WHERE t = 'abc' COLLATE nocase ORDER BY t",
		"SELECT id FROM v WHERE c = 'abc' ORDER BY c",
		"SELECT id FROM v WHERE c = 'abc' ORDER BY c, id DESC",
		"SELECT id FROM v WHERE c = t ORDER BY c",
		"SELECT id FROM v WHERE t = 5 ORDER BY t",
		"SELECT id FROM v WHERE 5 = t ORDER BY t",
		"SELECT id FROM v WHERE x = 5 ORDER BY x",
		"SELECT id FROM v WHERE i = '5' ORDER BY i",
		"SELECT id FROM v WHERE i = r AND r = 5 ORDER BY i",
		"SELECT id FROM v WHERE i = nn AND nn = 5 ORDER BY i",
		"SELECT id FROM v WHERE i = nn AND nn = 5 ORDER BY nn",
		"SELECT id FROM v WHERE nn = 5 AND i = nn ORDER BY i",
		"SELECT id FROM v WHERE i = nn AND nn = r AND r = 2 ORDER BY i",
		"SELECT id FROM v WHERE i = nn ORDER BY i",
		"SELECT id FROM v WHERE i = t AND t = '5' ORDER BY i",
		"SELECT id FROM v WHERE i = n AND n = 5 ORDER BY i",
		"SELECT id FROM v WHERE t = c AND c = 'a' ORDER BY t",
		"SELECT id FROM v WHERE i = 1 OR i = 2 ORDER BY i",
		"SELECT id FROM v WHERE i = rowid AND rowid > 3 ORDER BY i DESC",
		"SELECT id FROM v WHERE i = 3 AND i = 4 ORDER BY i",
		"SELECT id FROM v WHERE i > 3 ORDER BY i",
		"SELECT id FROM v WHERE i = id + 0 ORDER BY i",
		// Two-way ORs combined into one term (whereCombineDisjuncts).
		"SELECT id FROM v WHERE (i = 3 OR i = 3) ORDER BY i",
		"SELECT id FROM v WHERE (i = 3 AND t = 'b') OR (i = 3 AND x = 2.5) ORDER BY i",
		"SELECT t FROM v WHERE (t = 'b' OR t = 'b') ORDER BY t DESC",
		"SELECT id FROM v WHERE (3 = i OR i = 3) ORDER BY i",
		"SELECT id FROM v WHERE (i = 3 OR i < 3) ORDER BY i",
		"SELECT id FROM v WHERE (i = 3 OR i = 4) ORDER BY i",
		"SELECT id FROM v WHERE (i = 3 OR i = 3 OR i = 3) ORDER BY i",
		"SELECT id FROM v WHERE (i = 3 OR i = 3) AND (t = 'a' OR t = 'a') ORDER BY t, i",
		"SELECT id FROM v WHERE (t COLLATE nocase = 'b' OR t = 'b') ORDER BY t",
		"SELECT id FROM v WHERE (i = r OR i = r) ORDER BY i",
		"SELECT id FROM v WHERE (i > 3 OR i = 3) AND (i < 9 OR i = 9)",
	)
	diffQueries(t, db, queries)
}

// TestOrderByBig sorts more rows than sqlite3's sorter keeps in memory, on
// a key with many equal values.
func TestOrderByBig(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, `CREATE TABLE big(k, s);
		WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < 120000)
		INSERT INTO big SELECT x * 7919 % 13, printf('%08d-%s', x, substr('abcdefghijklmnopqrstuvwxyz', 1 + x % 26)) FROM c;`)
	diffQueries(t, db, []string{
		"SELECT k, s FROM big ORDER BY k",
		"SELECT k, s FROM big ORDER BY k DESC",
		"SELECT s FROM big ORDER BY k LIMIT 5000 OFFSET 30000",
		"SELECT s FROM big ORDER BY k DESC, s LIKE '%a' LIMIT 300",
	})
}

// TestOrderByErrors compares errors and refusals.
func TestOrderByErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, valuesSetup+`;
		CREATE TABLE ix(a, b, c);
		CREATE INDEX ix_b ON ix(b);
		CREATE INDEX ix_ca ON ix(c, a);`)
	cols := func(n int) string {
		var s []string
		for i := 1; i <= n; i++ {
			s = append(s, "1")
		}
		return strings.Join(s, ", ")
	}
	var queries []string
	// Out of range: the ordinal of the term.
	for _, n := range []int{1, 2, 3, 4, 11, 12, 13, 21, 22, 23, 101, 111, 112} {
		queries = append(queries, "SELECT 1, 2 ORDER BY "+cols(n-1)+strings.Repeat(", ", min(n-1, 1))+"3")
		queries = append(queries, "SELECT 1, 2 ORDER BY "+cols(n-1)+strings.Repeat(", ", min(n-1, 1))+"0")
	}
	queries = append(queries,
		"SELECT t FROM v ORDER BY 2",
		"SELECT t FROM v ORDER BY 0",
		"SELECT t FROM v ORDER BY -1",
		"SELECT t FROM v ORDER BY 65535",
		"SELECT t FROM v ORDER BY 65536",
		"SELECT t FROM v ORDER BY 0x7fffffff",
		"SELECT t FROM v ORDER BY 3, nosuch",
		"SELECT t FROM v ORDER BY 0, nosuch",
		"SELECT t FROM v ORDER BY nosuch, 0",
		"SELECT t FROM v ORDER BY nosuch",
		"SELECT t FROM v ORDER BY v.nosuch",
		"SELECT t FROM v ORDER BY \"nosuch\"",
		"SELECT t FROM v ORDER BY like(t)",
		"SELECT nosuch FROM v ORDER BY nosuch2",
		"SELECT t FROM v WHERE nosuch ORDER BY nosuch2",
		"SELECT t FROM v LIMIT nosuch",
		"SELECT t FROM v LIMIT t",
		"SELECT t FROM v LIMIT rowid",
		"SELECT t FROM v LIMIT 1 OFFSET v.t",
		"SELECT nosuch FROM v LIMIT nosuch2",
		"SELECT t AS q FROM v LIMIT q",
		"SELECT t FROM v ORDER BY t COLLATE x1",
		"SELECT t FROM v ORDER BY t COLLATE x1, i COLLATE x2",
		"SELECT t FROM v ORDER BY 1 COLLATE x1",
		"SELECT t FROM v ORDER BY (t COLLATE x1) + 1",
		"SELECT t FROM v WHERE t COLLATE x1 = 1 ORDER BY t COLLATE x2",
		"SELECT t FROM v WHERE 1 = t COLLATE x1 ORDER BY t COLLATE x2",
		"SELECT t FROM v WHERE t = i COLLATE x1 ORDER BY t COLLATE x2",
		"SELECT t FROM v WHERE t COLLATE x1 > i ORDER BY t COLLATE x2",
		"SELECT t FROM v WHERE t = 5 COLLATE x1 ORDER BY t COLLATE x2",
		"SELECT t FROM v WHERE t = 5 COLLATE x1 AND i = t ORDER BY t COLLATE x2",
		"SELECT t FROM v WHERE t = 5 COLLATE x1 AND i = t ORDER BY t",
		"SELECT *, i AS t FROM v ORDER BY t",
		"SELECT t AS a, i AS a FROM v ORDER BY a",
		"SELECT t = t COLLATE x1 FROM v ORDER BY t COLLATE x2",
		"SELECT t FROM v ORDER BY 1 LIMIT 1 COLLATE x1",
		// Syntax.
		"SELECT t FROM v ORDER BY",
		"SELECT t FROM v ORDER t",
		"SELECT t FROM v ORDER BY t ASC DESC",
		"SELECT t FROM v ORDER BY t NULLS",
		"SELECT t FROM v ORDER BY t NULLS MIDDLE",
		"SELECT t FROM v ORDER BY t,",
		"SELECT t FROM v LIMIT",
		"SELECT t FROM v LIMIT 1,",
		"SELECT t FROM v LIMIT 1 OFFSET",
		"SELECT t FROM v LIMIT 1, 2, 3",
		"SELECT t FROM v LIMIT 1 OFFSET 2 OFFSET 3",
		"SELECT t FROM v LIMIT 1 ORDER BY t",
		"SELECT t FROM v ORDER BY t WHERE 1",
		"SELECT t FROM v ORDER BY t WINDOW w AS ()",
		"DELETE FROM v ORDER BY t",
		"DELETE FROM v LIMIT 1",
		"UPDATE v SET t = 1 ORDER BY t LIMIT 1",
		// Too many terms.
		"SELECT t FROM v ORDER BY "+strings.TrimSuffix(strings.Repeat("t, ", 2000), ", "),
		"SELECT t FROM v ORDER BY "+strings.TrimSuffix(strings.Repeat("t, ", 2001), ", "),
		"SELECT t FROM v ORDER BY "+strings.TrimSuffix(strings.Repeat("t, ", 2001), ", ")+", nosuch",
		"SELECT t FROM v ORDER BY "+strings.TrimSuffix(strings.Repeat("1, ", 2001), ", ")+", 2",
		"SELECT t FROM v ORDER BY "+strings.TrimSuffix(strings.Repeat("t, ", 63), ", "),
		"SELECT t FROM v ORDER BY "+strings.TrimSuffix(strings.Repeat("t, ", 64), ", "),
		"SELECT id FROM v ORDER BY id"+strings.Repeat(", t", 62),
		"SELECT id FROM v ORDER BY id"+strings.Repeat(", t", 63),
		"SELECT 1 ORDER BY 1"+strings.Repeat(", 1", 63),
		"SELECT id FROM v WHERE id = 2 ORDER BY t"+strings.Repeat(", t", 63),
	)
	diffQueries(t, db, queries)
	// What is refused, past the errors.
	for _, q := range []string{
		"SELECT id FROM v WHERE i = 3 ORDER BY i, t",
		"SELECT id FROM v WHERE i IS NULL AND t = 'a' ORDER BY t, i, r",
		"SELECT * FROM ix ORDER BY b",
		"SELECT * FROM ix ORDER BY b DESC LIMIT 1",
		"SELECT a FROM ix ORDER BY b COLLATE nocase",
		"SELECT a FROM ix ORDER BY a",
		"SELECT a FROM ix ORDER BY c, b",
		"SELECT a FROM ix ORDER BY a + 1, b",
		"SELECT b FROM ix WHERE a > 0 ORDER BY a",
		"SELECT id FROM v WHERE (i = 3 OR i = 3) ORDER BY i, t",
		"SELECT t FROM v ORDER BY abs(t)",
		"SELECT t FROM v LIMIT abs(1)",
		"SELECT t FROM v LIMIT 1 UNION ALL SELECT 1",
		"SELECT DISTINCT t FROM v ORDER BY t",
		"SELECT t FROM v GROUP BY t ORDER BY t",
		"SELECT t FROM v ORDER BY abs(t)",
		"SELECT t FROM v LIMIT abs(1)",
		"SELECT t FROM v ORDER BY t UNION SELECT 1",
	} {
		_, _, err := query(t, db, q)
		if err == nil || !strings.HasPrefix(err.Error(), "unsupported:") {
			t.Errorf("%s: err = %v, want unsupported", q, err)
		}
	}
	// A table whose indexes do not hold the ORDER BY column is read as
	// sqlite3 reads it.
	diffQueries(t, db, []string{
		"SELECT a, b FROM ix ORDER BY rowid DESC",
		"SELECT a, b FROM ix WHERE rowid > 1 ORDER BY rowid DESC",
	})
}

// TestOrderByLimits checks the parser's stack and the expression height in
// ORDER BY and LIMIT at their boundaries, as TestLimits does.
func TestOrderByLimits(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, valuesSetup)
	rep := strings.Repeat
	nest := func(n int) string { return rep("(", n) + "1" + rep(")", n) }
	neg := func(n int) string { return rep("- ", n) + "1" }
	cases := []struct {
		f func(int) string
		n int
	}{
		{func(n int) string { return "SELECT id FROM v ORDER BY " + nest(n) }, 2488},
		{func(n int) string { return "SELECT id FROM v ORDER BY id, " + nest(n) }, 2486},
		{func(n int) string { return "SELECT id FROM v ORDER BY id, t, " + nest(n) }, 2486},
		{func(n int) string { return "SELECT id FROM v ORDER BY " + nest(n) + " DESC" }, 2488},
		{func(n int) string { return "SELECT id FROM v LIMIT " + nest(n) }, 2488},
		{func(n int) string { return "SELECT id FROM v LIMIT 1 OFFSET " + nest(n) }, 2486},
		{func(n int) string { return "SELECT id FROM v LIMIT 1, " + nest(n) }, 2486},
		{func(n int) string { return "SELECT id FROM v LIMIT " + nest(n) + ", 1" }, 2488},
		{func(n int) string { return "SELECT id FROM v ORDER BY 1 LIMIT " + nest(n) }, 2488},
		{func(n int) string { return "SELECT id FROM v ORDER BY " + neg(n) }, 999},
		{func(n int) string { return "SELECT id FROM v ORDER BY id, " + neg(n) }, 999},
		{func(n int) string { return "SELECT id FROM v ORDER BY CAST(" + neg(n) + " AS INT)" }, 999},
		{func(n int) string { return "SELECT id FROM v ORDER BY 1, CAST(" + neg(n) + " AS INT)" }, 999},
		{func(n int) string { return "SELECT id FROM v LIMIT " + neg(n) }, 998},
		{func(n int) string { return "SELECT id FROM v LIMIT 1 OFFSET " + neg(n) }, 998},
		{func(n int) string { return "SELECT id FROM v LIMIT CAST(" + neg(n) + " AS INT)" }, 998},
	}
	check := func(sql string) {
		t.Helper()
		_, want := sqlitecli.RunErr(t, db, cliPrelude+sql+";")
		_, _, err := query(t, db, sql)
		if got := errString(err); got != want {
			t.Errorf("%.60s... (%d bytes): err = %q, want %q", sql, len(sql), got, want)
		}
	}
	for _, c := range cases {
		for _, n := range []int{c.n, c.n + 1} {
			sql := c.f(n)
			check(sql)
			check("EXPLAIN " + sql)
		}
	}
	// Inside INSERT ... SELECT, five entries deeper (EXPLAIN one more).
	insNest := func(prefix string, n int) string { return prefix + nest(n) }
	var stmts []string
	for _, c := range []struct {
		prefix string
		n      int
	}{
		{"INSERT INTO e SELECT 1 FROM v WHERE ", 2487},
		{"INSERT INTO e SELECT ", 2488},
		{"INSERT INTO e SELECT id FROM v ORDER BY ", 2483},
		{"INSERT INTO e SELECT id FROM v ORDER BY id, ", 2481},
		{"INSERT INTO e SELECT id FROM v LIMIT ", 2483},
		{"INSERT INTO e SELECT id FROM v LIMIT 1 OFFSET ", 2481},
	} {
		stmts = append(stmts, insNest(c.prefix, c.n-1), insNest(c.prefix, c.n), insNest(c.prefix, c.n+1))
	}
	runWriteCase(t, writeCase{name: "insert-depth", setup: valuesSetup, stmts: stmts})
}

// TestInsertSelectOrder writes rows from SELECTs with ORDER BY and LIMIT
// and compares the files.
func TestInsertSelectOrder(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := tSchema + ";" + uSchema + `;
		INSERT INTO t VALUES (1, 'b', 2), (2, 'a', NULL), (3, 'c', 1.5), (5, 'a', 0), (8, 'B', -1);
		INSERT INTO u VALUES (1, 2, 'x'), (2, 3, NULL), (0, 1, 'y'), (NULL, 4, 'x')`
	runWriteCase(t, writeCase{name: "insert-order", setup: setup, stmts: []string{
		"INSERT INTO u SELECT a, b, c FROM t ORDER BY b",
		"INSERT INTO u SELECT a, b, c FROM t ORDER BY b DESC LIMIT 2",
		"INSERT INTO u SELECT a, b, c FROM t ORDER BY c LIMIT 2 OFFSET 1",
		"INSERT INTO u SELECT a, b, c FROM t ORDER BY b COLLATE nocase, a DESC",
		"INSERT INTO u SELECT a, b, c FROM t ORDER BY 3, 2",
		"INSERT INTO u(z, x) SELECT b, a FROM t ORDER BY 1, 2 DESC",
		"INSERT INTO u(z, x) SELECT b, a FROM t ORDER BY a DESC LIMIT 3",
		"INSERT INTO u(z) SELECT b FROM t ORDER BY c LIMIT 2",
		"INSERT INTO u(y, x, z) SELECT a, b, c FROM t ORDER BY c DESC",
		"INSERT INTO u SELECT a, b, c FROM t LIMIT 2",
		"INSERT INTO u SELECT a, b, c FROM t LIMIT 2 OFFSET 2",
		"INSERT INTO u SELECT a, b, c FROM t LIMIT 0",
		"INSERT INTO u SELECT a, b, c FROM t WHERE a > 1 ORDER BY a DESC",
		"INSERT INTO u SELECT a, b, c FROM t WHERE a < 5 ORDER BY rowid DESC LIMIT 2",
		"INSERT INTO u SELECT 1, 2, 3 ORDER BY 1 LIMIT 1",
		"INSERT INTO u SELECT 1, 2, 3 LIMIT 1 OFFSET 1",
		"INSERT INTO t(b, c) SELECT z, x FROM u ORDER BY z, x LIMIT 4",
		"INSERT INTO t(b, c) SELECT z, x FROM u ORDER BY x DESC NULLS FIRST",
		"INSERT INTO t SELECT x + 100, z, y FROM u ORDER BY y LIMIT 3",
		"INSERT INTO t SELECT x + 200, z, y FROM u ORDER BY y DESC LIMIT 'x'",
		"INSERT INTO u SELECT * FROM t ORDER BY a",
		"INSERT INTO u SELECT * FROM t LIMIT 1",
		"INSERT INTO u SELECT a, b, c FROM t ORDER BY 4",
		"INSERT INTO u SELECT a, b FROM t ORDER BY 1",
		"INSERT INTO u SELECT a, b FROM t WHERE b = 'a' ORDER BY b, c",
		"INSERT INTO u SELECT a, b, c FROM t WHERE (b = 'a' OR b = 'a') ORDER BY b",
	}})
}

// TestGeneratedOrderBy compares random SELECTs with ORDER BY, LIMIT and
// rowid ranges.
func TestGeneratedOrderBy(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, valuesSetup)
	rnd := rand.New(rand.NewSource(20261212))
	cols := []string{"id", "i", "r", "t", "n", "b", "c", "x", "nn", "rt", "rowid"}
	pick := func(s ...string) string { return s[rnd.Intn(len(s))] }
	term := func() string {
		var e string
		switch rnd.Intn(5) {
		case 0:
			e = fmt.Sprintf("%d", 1+rnd.Intn(3))
		case 1:
			e = pick(cols...) + " + " + pick("1", "i", "0.5")
		case 2:
			e = pick(cols...) + " COLLATE " + pick("nocase", "rtrim", "binary")
		default:
			e = pick(cols...)
		}
		return e + pick("", "", " ASC", " DESC") + pick("", "", "", " NULLS FIRST", " NULLS LAST")
	}
	var queries []string
	for k := 0; k < 300; k++ {
		sel := []string{pick(cols...), pick(cols...), pick(cols...)}
		q := "SELECT " + strings.Join(sel, ", ") + " FROM v"
		switch rnd.Intn(4) {
		case 0:
			q += " WHERE rowid " + pick(">", ">=", "<", "<=") + " " + pick("3", "4.5", "'6'", "-1", "20")
		case 1:
			q += " WHERE rowid " + pick(">", ">=") + " " + pick("2", "4.5") + " AND rowid " + pick("<", "<=") + " " + pick("10", "20.5")
		}
		if rnd.Intn(5) > 0 {
			var terms []string
			for n := 1 + rnd.Intn(3); n > 0; n-- {
				terms = append(terms, term())
			}
			q += " ORDER BY " + strings.Join(terms, ", ")
		}
		switch rnd.Intn(4) {
		case 0:
			q += fmt.Sprintf(" LIMIT %d", rnd.Intn(6)-1)
		case 1:
			q += fmt.Sprintf(" LIMIT %d OFFSET %d", rnd.Intn(6), rnd.Intn(4)-1)
		}
		queries = append(queries, q)
	}
	diffQueries(t, db, queries)
}
