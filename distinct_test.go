package sqlite3utils_test

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// distinctSetup adds to valuesSetup a table of repeated values: integers
// and equal reals, case and trailing-space variants, NULLs and blobs.
const distinctSetup = valuesSetup + `;
	CREATE TABLE dd(k, s, c TEXT COLLATE NOCASE, r TEXT COLLATE RTRIM);
	INSERT INTO dd VALUES
		(1, 'a', 'a', 'a'), (1.0, 'A', 'A', 'a '), (2, 'a', 'b', 'a'), (NULL, NULL, NULL, NULL),
		(1, 'a', 'a', 'a  '), (NULL, NULL, 'B', 'b'), ('1', x'61', 'a', 'A'), (2.5, 'b', 'b', 'b'),
		(x'01', x'01', x'01', x'01'), (1, 'A', 'a', 'a'), (NULL, 'a', NULL, ''), (0, '', '', ' ')`

// TestDistinct compares SELECT DISTINCT with sqlite3: rows in order,
// column names and EXPLAIN opcodes.
func TestDistinct(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, distinctSetup)
	var queries []string
	for _, col := range []string{"k", "s", "c", "r", "k, s", "s, c", "c, r", "k, s, c, r", "*", "s COLLATE nocase", "r COLLATE binary", "k + 0", "s || c"} {
		queries = append(queries,
			"SELECT DISTINCT "+col+" FROM dd",
			"SELECT ALL "+col+" FROM dd",
			"SELECT DISTINCT "+col+" FROM dd LIMIT 3",
			"SELECT DISTINCT "+col+" FROM dd LIMIT 2 OFFSET 2",
			"SELECT DISTINCT "+col+" FROM dd WHERE rowid > 3",
			"SELECT DISTINCT "+col+" FROM dd WHERE rowid < 8 ORDER BY rowid DESC",
			"SELECT DISTINCT "+col+" FROM dd ORDER BY rowid DESC LIMIT 4",
		)
	}
	for _, col := range []string{"id", "i", "r", "t", "n", "b", "c", "x", "nn", "rt"} {
		queries = append(queries,
			"SELECT DISTINCT "+col+" FROM v",
			"SELECT DISTINCT "+col+", "+col+" FROM v",
			"SELECT DISTINCT "+col+" FROM v ORDER BY nn DESC, id",
		)
	}
	queries = append(queries,
		// Ordered: the result columns fixed by WHERE equalities.
		"SELECT DISTINCT s FROM dd WHERE s = 'a'",
		"SELECT DISTINCT s, k FROM dd WHERE s = 'a' AND k = 1",
		"SELECT DISTINCT s, k FROM dd WHERE s = 'a' AND k = 1 LIMIT 1 OFFSET 1",
		"SELECT DISTINCT s FROM dd WHERE s IS NULL",
		"SELECT DISTINCT s, k FROM dd WHERE s IS NULL AND k IS NULL",
		"SELECT DISTINCT k, s FROM dd WHERE s IS NULL AND k IS NULL ORDER BY rowid",
		"SELECT DISTINCT c FROM dd WHERE c = 'a'",
		"SELECT DISTINCT c COLLATE binary FROM dd WHERE c = 'a'",
		"SELECT DISTINCT s FROM dd WHERE s = c",
		"SELECT DISTINCT s FROM dd WHERE s = c AND c = 'a'",
		"SELECT DISTINCT 1, s FROM dd WHERE s = 'a'",
		"SELECT DISTINCT s, 1 FROM dd WHERE s = 'a'",
		"SELECT DISTINCT i FROM v WHERE i = 3",
		"SELECT DISTINCT i FROM v WHERE i = '3'",
		"SELECT DISTINCT t FROM v WHERE t = 3",
		"SELECT DISTINCT s FROM dd WHERE s = 'a' ORDER BY k",
		"SELECT DISTINCT s FROM dd WHERE (s = 'a' OR s = 'a')",
		// No FROM.
		"SELECT DISTINCT 1",
		"SELECT DISTINCT NULL",
		"SELECT DISTINCT 1, NULL, 'a'",
		"SELECT DISTINCT 1 WHERE 0",
		"SELECT DISTINCT 1 LIMIT 0",
		"SELECT DISTINCT 1 LIMIT 1 OFFSET 1",
		"SELECT DISTINCT 1, 2 ORDER BY 2",
		"SELECT DISTINCT 1, 2 ORDER BY 2 DESC, 1",
		"SELECT DISTINCT 'a' COLLATE nocase",
		// Unique: the rowid among the result columns, a rowid equality.
		"SELECT DISTINCT rowid, s FROM dd",
		"SELECT DISTINCT s, rowid FROM dd",
		"SELECT DISTINCT s, rowid COLLATE nocase FROM dd",
		"SELECT DISTINCT id, t FROM v",
		"SELECT DISTINCT id FROM v ORDER BY t",
		"SELECT DISTINCT s FROM dd WHERE rowid = 2",
		"SELECT DISTINCT s FROM dd WHERE rowid IS 2",
		"SELECT DISTINCT s FROM dd WHERE rowid = 2 LIMIT 1 OFFSET 1",
		"SELECT DISTINCT t FROM v WHERE id = 2 ORDER BY x",
		// With ORDER BY, not turned into a GROUP BY.
		"SELECT DISTINCT s FROM dd ORDER BY k",
		"SELECT DISTINCT s FROM dd ORDER BY k DESC, rowid",
		"SELECT DISTINCT s FROM dd ORDER BY s NULLS LAST",
		"SELECT DISTINCT s FROM dd ORDER BY s DESC NULLS FIRST",
		"SELECT DISTINCT s FROM dd ORDER BY 1 NULLS LAST",
		"SELECT DISTINCT s AS z FROM dd ORDER BY z NULLS LAST",
		"SELECT DISTINCT s FROM dd ORDER BY s COLLATE nocase",
		"SELECT DISTINCT s, k FROM dd ORDER BY s",
		"SELECT DISTINCT s, k FROM dd ORDER BY 2, 1 NULLS LAST",
		"SELECT DISTINCT s, k FROM dd ORDER BY k, s, rowid",
		"SELECT DISTINCT s, k FROM dd ORDER BY s || k",
		"SELECT DISTINCT s, k + 1 FROM dd ORDER BY k + 1 NULLS LAST, 1",
		"SELECT DISTINCT s FROM dd ORDER BY k LIMIT 2",
		"SELECT DISTINCT s FROM dd ORDER BY k LIMIT 2 OFFSET 1",
		"SELECT DISTINCT s, k FROM dd ORDER BY 1 NULLS LAST LIMIT 3",
		"SELECT DISTINCT s, k FROM dd ORDER BY rowid LIMIT 3",
		"SELECT DISTINCT s, k FROM dd ORDER BY rowid DESC LIMIT 3 OFFSET 1",
		"SELECT DISTINCT s, k FROM dd WHERE s = 'a' ORDER BY rowid DESC",
		"SELECT DISTINCT s, k FROM dd WHERE s = 'a' AND k = 1 ORDER BY rowid",
		"SELECT DISTINCT k FROM dd WHERE k = 1 ORDER BY s LIMIT 2",
		// 64: an ORDER BY too long, a result list too long.
		"SELECT DISTINCT s FROM dd ORDER BY k"+strings.Repeat(", k", 62),
		"SELECT DISTINCT s FROM dd ORDER BY k"+strings.Repeat(", k", 63),
		"SELECT DISTINCT rowid FROM dd ORDER BY k"+strings.Repeat(", k", 63),
		"SELECT DISTINCT s FROM dd WHERE rowid = 2 ORDER BY k"+strings.Repeat(", k", 63),
		"SELECT DISTINCT s FROM dd WHERE s = 'a' ORDER BY k"+strings.Repeat(", k", 63),
		"SELECT DISTINCT 1 ORDER BY 1"+strings.Repeat(", 1", 63),
		"SELECT DISTINCT s"+strings.Repeat(", s", 62)+" FROM dd WHERE s = 'a'",
		"SELECT DISTINCT s"+strings.Repeat(", s", 63)+" FROM dd WHERE s = 'a'",
		"SELECT DISTINCT s"+strings.Repeat(", s", 63)+" FROM dd",
		"SELECT DISTINCT 1"+strings.Repeat(", 1", 63),
		"SELECT DISTINCT 1"+strings.Repeat(", 1", 70),
		// IS NULL on a column that cannot be NULL becomes false.
		"SELECT DISTINCT x FROM v WHERE id COLLATE nocase IS NULL",
		"SELECT DISTINCT x FROM v WHERE nn COLLATE nocase IS NULL",
		"SELECT DISTINCT x FROM v WHERE nn COLLATE nocase ISNULL AND i = 3",
		"SELECT DISTINCT x FROM v WHERE id COLLATE nocase IS NULL ORDER BY i",
		"SELECT x FROM v WHERE id COLLATE nocase IS NULL ORDER BY x",
		"SELECT x FROM v WHERE nn IS NULL ORDER BY nn",
		// A rowid equality reached through a column equivalence is
		// refused below; with a direct rowid term or none it is not.
		"SELECT DISTINCT t FROM v WHERE x IS 'a' AND x = id",
		"SELECT DISTINCT t FROM v WHERE i IS NULL AND id = i",
		"SELECT DISTINCT t FROM v WHERE i = 3 AND id = i",
		"SELECT DISTINCT t FROM v WHERE i IS 3 AND i = id AND id = 3",
		"SELECT DISTINCT t FROM v WHERE i = id AND t > 'a'",
		"SELECT DISTINCT t FROM v WHERE i = id AND id > 2",
		"SELECT DISTINCT t FROM v WHERE (t = 1 OR t = 2) AND i = id",
		// A column compared with the rowid itself is not a rowid
		// constraint, even when propagation fixes the rowid.
		"SELECT DISTINCT s FROM dd WHERE oid = rowid AND rowid = 1.0",
		"SELECT DISTINCT s FROM dd WHERE rowid = rowid AND rowid = 1",
		"SELECT s FROM dd WHERE oid = rowid AND rowid = 1.0",
		"SELECT s FROM dd WHERE rowid IS rowid AND rowid = 1",
		"SELECT t FROM v WHERE id = rowid AND id = 2",
		"SELECT s FROM dd WHERE rowid = rowid",
	)
	diffQueries(t, db, queries)
}

// TestDistinctErrors compares errors and refusals.
func TestDistinctErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, distinctSetup+`;
		CREATE TABLE ix(a, b, c);
		CREATE INDEX ix_b ON ix(b);
		CREATE TABLE ux(a, b UNIQUE, c);`)
	diffQueries(t, db, []string{
		"SELECT DISTINCT DISTINCT 1",
		"SELECT DISTINCT ALL 1",
		"SELECT ALL DISTINCT 1",
		"SELECT DISTINCT",
		"SELECT DISTINCT FROM dd",
		"SELECT DISTINCT * FROM nosuch",
		"SELECT DISTINCT z FROM dd",
		"SELECT DISTINCT s FROM dd ORDER BY 2",
		"SELECT DISTINCT s FROM dd ORDER BY z",
		// Collations: propagation, ORDER BY, DISTINCT, then WHERE analysis.
		"SELECT DISTINCT s COLLATE x1 FROM dd",
		"SELECT DISTINCT s COLLATE x1, k COLLATE x2 FROM dd",
		"SELECT DISTINCT s COLLATE x1 FROM dd ORDER BY s COLLATE x2",
		"SELECT DISTINCT s COLLATE x1 FROM dd ORDER BY k COLLATE x2",
		"SELECT DISTINCT s COLLATE x1 FROM dd WHERE 1 = s COLLATE x3",
		"SELECT DISTINCT s COLLATE x1 FROM dd WHERE s = 5 COLLATE x3",
		"SELECT DISTINCT s COLLATE x1 FROM dd WHERE s = 5 COLLATE x3 ORDER BY k COLLATE x2",
		"SELECT DISTINCT s COLLATE x1 FROM dd ORDER BY 1",
		"SELECT DISTINCT s COLLATE x1 FROM dd ORDER BY 1 NULLS LAST",
		"SELECT DISTINCT s COLLATE x1 FROM dd WHERE s = 'a'",
		"SELECT DISTINCT 1 COLLATE x1",
		"SELECT DISTINCT (s COLLATE X1) || '' FROM dd ORDER BY (s COLLATE x1) || ''",
		"SELECT DISTINCT (s COLLATE x1) || '' FROM dd ORDER BY (s COLLATE X1) || ''",
		"SELECT DISTINCT (s COLLATE X1) || '', k COLLATE x2 FROM dd ORDER BY (s COLLATE x1) || '', k COLLATE X2",
		"SELECT DISTINCT 1 COLLATE x1 ORDER BY 1 NULLS LAST",
	})
	// What is refused, past the errors.
	for _, q := range []string{
		"SELECT DISTINCT s FROM dd ORDER BY s",
		"SELECT DISTINCT s FROM dd ORDER BY 1",
		"SELECT DISTINCT s FROM dd ORDER BY s DESC",
		"SELECT DISTINCT s FROM dd ORDER BY s ASC NULLS FIRST",
		"SELECT DISTINCT s AS z FROM dd ORDER BY z",
		"SELECT DISTINCT s, k FROM dd ORDER BY 1, 2 DESC",
		"SELECT DISTINCT s, k FROM dd WHERE s = 'a' ORDER BY s, k",
		"SELECT DISTINCT 1 ORDER BY 1",
		"SELECT DISTINCT 1, 2 ORDER BY 1, 2",
		"SELECT DISTINCT b FROM ix",
		"SELECT DISTINCT b COLLATE nocase FROM ix",
		"SELECT DISTINCT a, b FROM ix ORDER BY c",
		"SELECT DISTINCT b FROM ux",
		"SELECT DISTINCT a, b FROM ux",
		"SELECT DISTINCT s FROM dd WHERE k = 1 ORDER BY k, s",
		"SELECT DISTINCT s FROM dd WHERE s = 'a' ORDER BY s, k",
		"SELECT DISTINCT id FROM v ORDER BY id DESC",
		"SELECT DISTINCT id FROM v ORDER BY rowid",
		"SELECT count(DISTINCT s) FROM dd",
		"SELECT DISTINCT s FROM dd GROUP BY s",
		"SELECT DISTINCT rt COLLATE binary, i+0, b FROM v WHERE nn IS 'a' AND nn = id AND r IS 'a' ORDER BY i COLLATE nocase DESC",
		"SELECT DISTINCT t FROM v WHERE i IS 3 AND i = id",
		"SELECT t FROM v WHERE nn IS 'a' AND nn = id",
		"SELECT t FROM v WHERE i IS 3 AND id = i ORDER BY t",
		"DELETE FROM v WHERE i IS 3 AND i = id",
		"SELECT DISTINCT t FROM v WHERE i > 3 AND i = id",
		"SELECT t FROM v WHERE 3 < i AND i = id",
		"SELECT DISTINCT t FROM v WHERE (id = 1 OR i = 3) AND i = id",
		"SELECT t FROM v WHERE (i = 1 OR i = 3) AND i = id",
		"DELETE FROM v WHERE i > 3 AND i = id",
		"UPDATE v SET t = 1 WHERE i <= 3 AND id = i",
		"SELECT DISTINCT t FROM v WHERE ((i = id AND i = 3) OR id = 5)",
		"SELECT t FROM v WHERE (id = 5 OR (nn IS rowid AND nn IS 3))",
		"DELETE FROM v WHERE ((i = id AND t = 'a') OR id = 5) AND i > 3",
		"UPDATE v SET t = 1 WHERE i IS 3 AND i = id",
	} {
		_, _, err := query(t, db, q)
		if err == nil || !strings.HasPrefix(err.Error(), "unsupported:") {
			t.Errorf("%s: err = %v, want unsupported", q, err)
		}
	}
	// Indexes that hold no result column do not stop a DISTINCT.
	diffQueries(t, db, []string{
		"SELECT DISTINCT a FROM ix",
		"SELECT DISTINCT a, c FROM ix WHERE rowid > 1",
		"SELECT DISTINCT a, c FROM ux",
	})
}

// TestDistinctLimits checks the parser's stack with DISTINCT and ALL: the
// same boundaries as without.
func TestDistinctLimits(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, distinctSetup)
	nest := func(n int) string { return strings.Repeat("(", n) + "1" + strings.Repeat(")", n) }
	cases := []struct {
		prefix string
		n      int
	}{
		{"SELECT DISTINCT ", 2493},
		{"SELECT ALL ", 2493},
		{"SELECT DISTINCT 1 FROM dd WHERE ", 2492},
		{"SELECT DISTINCT s, k FROM dd ORDER BY ", 2488},
	}
	for _, c := range cases {
		for _, n := range []int{c.n, c.n + 1} {
			for _, sql := range []string{c.prefix + nest(n), "EXPLAIN " + c.prefix + nest(n)} {
				_, want := sqlitecli.RunErr(t, db, cliPrelude+sql+";")
				_, _, err := query(t, db, sql)
				if got := errString(err); got != want {
					t.Errorf("%.40s... (%d bytes): err = %q, want %q", sql, len(sql), got, want)
				}
			}
		}
	}
}

// TestInsertSelectDistinct writes rows from SELECT DISTINCT and compares
// the files.
func TestInsertSelectDistinct(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := tSchema + ";" + uSchema + `;
		INSERT INTO t VALUES (1, 'b', 2), (2, 'a', NULL), (3, 'b', 2), (5, 'a', NULL), (8, 'B', 2.0), (9, 'c', NULL);
		INSERT INTO u VALUES (1, 2, 'x'), (2, 3, NULL), (0, 1, 'y'), (NULL, 4, 'x')`
	runWriteCase(t, writeCase{name: "insert-distinct", setup: setup, stmts: []string{
		"INSERT INTO u SELECT DISTINCT b, c, 1 FROM t",
		"INSERT INTO u(z, x) SELECT DISTINCT b, c FROM t",
		"INSERT INTO u SELECT DISTINCT b, c, 1 FROM t ORDER BY a DESC",
		"INSERT INTO u SELECT DISTINCT b, c, 1 FROM t ORDER BY a LIMIT 2",
		"INSERT INTO u SELECT DISTINCT b, c, 1 FROM t LIMIT 2 OFFSET 1",
		"INSERT INTO u SELECT DISTINCT b, c, 1 FROM t WHERE b = 'b' AND c = 2",
		"INSERT INTO u SELECT DISTINCT a, b, c FROM t",
		"INSERT INTO u SELECT DISTINCT b COLLATE nocase, 0, 0 FROM t",
		"INSERT INTO u SELECT DISTINCT 1, 2, 3",
		"INSERT INTO u SELECT DISTINCT * FROM t",
		"INSERT INTO t SELECT DISTINCT * FROM u",
		"INSERT INTO t(b, c) SELECT DISTINCT z, z FROM u",
		"INSERT INTO u SELECT DISTINCT b, c FROM t",
		"INSERT INTO u SELECT DISTINCT b, c FROM t ORDER BY 1, 2",
		"INSERT INTO u SELECT DISTINCT b, c, a FROM t ORDER BY 1, 2 NULLS LAST, 3",
	}})
}

// TestGeneratedDistinct compares random SELECT DISTINCTs.
func TestGeneratedDistinct(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, distinctSetup)
	rnd := rand.New(rand.NewSource(20261219))
	cols := []string{"k", "s", "c", "r", "rowid", "k + 1", "s COLLATE nocase", "1"}
	pick := func(s ...string) string { return s[rnd.Intn(len(s))] }
	var queries []string
	for n := 0; n < 300; n++ {
		var sel []string
		for k := 1 + rnd.Intn(3); k > 0; k-- {
			sel = append(sel, pick(cols...))
		}
		q := "SELECT DISTINCT " + strings.Join(sel, ", ") + " FROM dd"
		switch rnd.Intn(5) {
		case 0:
			q += " WHERE " + pick("k", "s", "c", "r") + " = " + pick("1", "'a'", "NULL", "2.5")
		case 1:
			q += " WHERE " + pick("k", "s", "c", "r") + " IS " + pick("1", "'a'", "NULL") + " AND " + pick("k", "s", "c", "r") + " = " + pick("1", "'a'")
		case 2:
			q += " WHERE rowid " + pick(">", "<", ">=", "<=", "=") + " " + pick("2", "5", "8.5")
		}
		if rnd.Intn(2) == 0 {
			var terms []string
			for k := 1 + rnd.Intn(3); k > 0; k-- {
				terms = append(terms, pick("k", "s", "rowid", "1", "2", "c COLLATE binary")+pick("", " DESC", " NULLS LAST", " DESC NULLS FIRST"))
			}
			q += " ORDER BY " + strings.Join(terms, ", ")
		}
		switch rnd.Intn(3) {
		case 0:
			q += fmt.Sprintf(" LIMIT %d", rnd.Intn(5))
		case 1:
			q += fmt.Sprintf(" LIMIT %d OFFSET %d", rnd.Intn(5), rnd.Intn(3))
		}
		_, _, err := query(t, db, q)
		if err != nil && strings.HasPrefix(err.Error(), "unsupported:") {
			continue
		}
		queries = append(queries, q)
	}
	diffQueries(t, db, queries)
}
