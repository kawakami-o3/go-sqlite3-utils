package sqlite3utils_test

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// aggSetup adds to distinctSetup a table of numbers sum() treats in
// different ways.
const aggSetup = distinctSetup + `;
	CREATE TABLE num(id INTEGER PRIMARY KEY, g, v);
	INSERT INTO num(g, v) VALUES
		('int', 1), ('int', 2), ('int', NULL), ('mixed', 1), ('mixed', 0.5), ('mixed', '2'), ('mixed', '1.5x'),
		('text', 'abc'), ('text', '12'), ('text', ' 3 '), ('blob', x'31'), ('blob', x''), ('null', NULL), ('null', NULL),
		('big', 9007199254740993), ('big', 0.5), ('big', -9007199254740993), ('bigfirst', 0.5), ('bigfirst', 9007199254740993),
		('small', 0.1), ('small', 0.2), ('small', 0.3), ('small', 1e100), ('small', 1.0), ('small', -1e100),
		('inf', 1e308), ('inf', 1e308), ('nan', 9e999), ('nan', -9e999), ('-0', -0.0),
		('max', 9223372036854775807), ('max', -1), ('max', 1),
		('cleared', 9223372036854775807), ('cleared', 1), ('cleared', 0.5), ('realfirst', 0.5), ('realfirst', 9223372036854775807), ('realfirst', 1),
		('min', -9223372036854775808), ('min', '0');
	CREATE TABLE ix(a, b, c);
	CREATE INDEX ixb ON ix(b);
	INSERT INTO ix VALUES (1, 2, 3), (4, 5, 6)`

// TestAggregates compares queries with aggregates and without a GROUP BY.
func TestAggregates(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, aggSetup)
	var queries []string
	for _, col := range []string{"id", "i", "r", "t", "n", "b", "c", "x", "nn", "rt", "3", "NULL", "i + 1", "c COLLATE binary", "t COLLATE nocase"} {
		queries = append(queries,
			fmt.Sprintf("SELECT count(%[1]s), min(%[1]s), max(%[1]s), group_concat(%[1]s) FROM v", col),
			fmt.Sprintf("SELECT count(DISTINCT %[1]s), min(DISTINCT %[1]s), group_concat(DISTINCT %[1]s) FROM v", col),
			"SELECT min("+col+") FROM v",
			"SELECT max("+col+") FROM v",
			"SELECT max("+col+"), id, t FROM v",
			"SELECT id, min("+col+") FROM v WHERE id > 2",
			"SELECT min(DISTINCT "+col+"), id FROM v",
			"SELECT total("+col+"), avg("+col+") FROM v",
			"SELECT count(DISTINCT "+col+") FROM v",
			"SELECT count(DISTINCT "+col+") FROM v WHERE i = 3",
			"SELECT total(DISTINCT "+col+"), id FROM v",
			"SELECT count("+col+") FROM v WHERE id = 4",
			"SELECT max("+col+") FROM v HAVING 1",
			"SELECT max("+col+"), min("+col+"), id FROM v",
		)
	}
	for _, g := range []string{"int", "mixed", "text", "blob", "null", "big", "bigfirst", "small", "inf", "nan", "-0", "cleared", "realfirst", "min", "none", "max"} {
		if g != "max" {
			queries = append(queries, "SELECT sum(v) FROM num WHERE g = '"+g+"'")
		}
		queries = append(queries,
			"SELECT total(v), avg(v), count(v), min(v), max(v) FROM num WHERE g = '"+g+"'",
			"SELECT total(DISTINCT v), id FROM num WHERE g = '"+g+"'",
		)
	}
	queries = append(queries,
		"SELECT sum(v) FROM num WHERE g = 'max'", // integer overflow
		"SELECT sum(v), g FROM num GROUP BY g ORDER BY g DESC",
		// OP_Count and what stops it.
		"SELECT count(*) FROM v",
		"SELECT count() AS n FROM main.v AS w",
		"SELECT count(*) FROM e",
		"SELECT count(*) FROM v LIMIT 1",
		"SELECT count(*) FROM v LIMIT 0",
		"SELECT count(*) FROM v LIMIT 1 OFFSET 1",
		"SELECT count(*) FROM v ORDER BY 1",
		"SELECT DISTINCT count(*) FROM v",
		"SELECT DISTINCT count(*), 1 FROM v ORDER BY 2, count(*) LIMIT 2",
		"SELECT (count(*)) FROM v",
		"SELECT count(*) + 0 FROM v",
		"SELECT count(*), count(*) FROM v",
		"SELECT count(*) FROM v ORDER BY count(*) + 1",
		"SELECT count(*) FROM v ORDER BY max(i)",
		"SELECT count(ALL i) FROM v",
		"SELECT count(1) FROM v",
		"SELECT count(*) FROM v WHERE 1",
		"SELECT count(*) FROM v WHERE 0",
		"SELECT count(*) FROM v HAVING 1",
		// A rowid or NOT NULL column of an aggregate query may be NULL.
		"SELECT sum(nn IN (1, 2, 3, 4)), sum(id IN (1, 2, 3, 4)), sum(nn IN (1, i)) FROM v",
		"SELECT nn IN (1, 2, 3, 4), id IN (1, i), count(*) FROM v",
		"SELECT count(*)",
		"SELECT count(*) WHERE 0",
		"SELECT count(*), max(3), sum(NULL), total(1), group_concat('a', 'b'), count(DISTINCT 3)",
		"SELECT count(DISTINCT 3) WHERE 0",
		"SELECT min(1), max(2)",
		"SELECT max(2)",
		// Shared and unshared aggregates.
		"SELECT sum(nn), SUM(nn) + 1, sum(DISTINCT nn), sum(+nn), sum(nn) FILTER_ FROM v",
		"SELECT min(c), min(c COLLATE binary), min(c COLLATE nocase) FROM v",
		"SELECT max(nn) - min(nn), i FROM v",
		"SELECT max(nn), max(nn), i FROM v",
		// The loop of a min() or max() over the rowid.
		"SELECT max(id) FROM v WHERE id < 10",
		"SELECT min(rowid) FROM v WHERE id > 3",
		"SELECT max(+id) FROM v",
		"SELECT max(id) FROM v WHERE i > 0",
		"SELECT max(id), i FROM v WHERE t = 'abc'",
		"SELECT min(id) FROM v WHERE id IN (20, 5, 7)",
		"SELECT max(id) FROM v WHERE id IN (20, 5, 7)",
		"SELECT max(id) FROM v WHERE id IN (20, 5, 7) AND i > 0",
		"SELECT max(id) FROM v WHERE id = 5",
		"SELECT max(id) FROM v WHERE id = 5 AND id IN (5, 6)",
		"SELECT max(id) FROM v WHERE id = 1 OR id = 20",
		"SELECT max(i) FROM v WHERE i = 3",
		"SELECT max(i) FROM v WHERE i IN (3, 12)",
		"SELECT min(i) FROM v WHERE i IS NULL",
		"SELECT max(id) FROM v HAVING max(id) > 0",
		"SELECT max(id), min(id) FROM v",
		"SELECT max(DISTINCT id) FROM v",
		"SELECT max(id) FROM e2 WHERE id > 5",
		"SELECT max(rowid), a FROM e",
		"SELECT max(rowid), min(rowid), a FROM e",
		"SELECT max(id) FROM v ORDER BY i LIMIT 2",
		// DISTINCT with rows the loop makes distinct, or ordered.
		"SELECT count(DISTINCT id) FROM v WHERE id > 3",
		"SELECT count(DISTINCT i) FROM v WHERE id = 3",
		"SELECT count(DISTINCT i), t FROM v WHERE i = 3",
		"SELECT count(DISTINCT s) FROM dd WHERE s = 'a'",
		"SELECT count(DISTINCT s) FROM dd WHERE s IS NULL",
		"SELECT count(DISTINCT s), sum(DISTINCT k) FROM dd",
		"SELECT count(DISTINCT s), count(DISTINCT s) FROM dd",
		"SELECT count(DISTINCT c), count(DISTINCT c COLLATE binary), count(DISTINCT r) FROM dd",
		// Concatenation.
		"SELECT group_concat(t, NULL), group_concat(t, id), group_concat(id, x''), string_agg(nn, ', ') FROM v",
		"SELECT group_concat(NULL), group_concat(NULL, 'x'), group_concat('', '') FROM v",
		"SELECT group_concat(t) IS NULL, group_concat(t) = '' FROM v WHERE id = 3",
		// HAVING.
		"SELECT sum(nn) FROM v HAVING sum(nn) > 1000",
		"SELECT sum(nn), i FROM v HAVING i IS NOT NULL AND count(*) > 1",
		"SELECT sum(nn) s FROM v HAVING s > 1 AND NULL",
		"SELECT sum(nn) FROM v HAVING 0",
		"SELECT count(*) FROM v HAVING sum(nn) > 0 LIMIT 1",
		// Aggregates in other expressions.
		"SELECT CASE WHEN count(*) > 3 THEN max(t) ELSE 'few' END, i IN (max(nn), 1), -sum(nn) || 'x' FROM v",
		"SELECT max(nn) BETWEEN 1 AND 7, CAST(avg(nn) AS INT), max(c) LIKE 'Z' FROM v",
		"SELECT count(*) AND 0, count(*) OR 1, 0 AND count(*) FROM v",
		"SELECT max(c) = 'z', max(c) COLLATE binary = 'z', min(rt) = 'a' FROM v",
		"SELECT sum(id) AS s, r FROM v ORDER BY s, r",
		"SELECT sum(r), r, i FROM v WHERE i = 1",
		"SELECT sum(r), r FROM v WHERE r = 1",
		"SELECT count(*), * FROM p",
	)
	diffQueries(t, db, queries)
}

// TestCount counts the rows of B-trees of several levels, and of ones with
// pages emptied by a DELETE.
func TestCount(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := "PRAGMA page_size=512;"
	var queries []string
	for _, n := range []int{1, 9, 10, 100, 1000, 5000} {
		table := fmt.Sprintf("t%d", n)
		setup += fmt.Sprintf(`CREATE TABLE %[1]s(a, b);
			WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x<%[2]d) INSERT INTO %[1]s SELECT x, zeroblob(40 + x %% 50) FROM c;
			CREATE TABLE d%[2]d AS SELECT * FROM %[1]s; DELETE FROM d%[2]d WHERE a %% 97 > 20;`, table, n)
		queries = append(queries, "SELECT count(*) FROM "+table, fmt.Sprintf("SELECT count(*) FROM d%d", n),
			"SELECT count(*), count(a), sum(a), max(rowid) FROM "+table, "SELECT a % 7, count(*), sum(a) FROM "+table+" GROUP BY 1")
	}
	diffQueries(t, sqlitecli.NewDB(t, setup), queries)
}

// TestGroupBy compares queries with a GROUP BY, or a DISTINCT that is made
// one.
func TestGroupBy(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, aggSetup)
	var queries []string
	for _, col := range []string{"k", "s", "c", "r", "k, s", "c, r", "s COLLATE nocase", "c COLLATE binary", "k + 0", "s || c", "rowid", "rowid, k", "k, rowid", "1", "NULL", "'a'"} {
		queries = append(queries,
			"SELECT "+col+", count(*) FROM dd GROUP BY "+col,
			"SELECT "+col+" FROM dd GROUP BY "+col,
			"SELECT "+col+", s, max(k) FROM dd GROUP BY "+col+" ORDER BY "+col,
			"SELECT "+col+", count(DISTINCT s) FROM dd GROUP BY "+col+" LIMIT 2 OFFSET 1",
			"SELECT count(DISTINCT k), "+col+" FROM dd WHERE rowid > 3 GROUP BY "+col+" ORDER BY "+col+" DESC LIMIT 2",
			"SELECT DISTINCT "+col+" FROM dd ORDER BY "+col,
			"SELECT DISTINCT "+col+" FROM dd ORDER BY "+col+" DESC",
			"SELECT DISTINCT "+col+" FROM dd WHERE rowid < 9 ORDER BY "+col+" LIMIT 3 OFFSET 1",
			"SELECT DISTINCT "+col+" FROM dd WHERE s = 'a' ORDER BY "+col,
			"SELECT DISTINCT "+col+" FROM dd ORDER BY "+col+" NULLS LAST",
			"SELECT DISTINCT count(*), "+col+" FROM dd GROUP BY "+col+" ORDER BY 1 DESC",
		)
	}
	queries = append(queries,
		// Groups in the order of the rowid.
		"SELECT rowid, sum(k), s FROM dd GROUP BY rowid ORDER BY rowid DESC",
		"SELECT rowid, count(*) FROM dd GROUP BY rowid ORDER BY rowid NULLS LAST",
		"SELECT rowid, count(*) FROM dd WHERE rowid > 4 GROUP BY rowid ORDER BY 1 DESC LIMIT 3",
		"SELECT id, count(*) FROM v WHERE id = 5 GROUP BY id ORDER BY id",
		"SELECT id, count(*) FROM v WHERE id = 5 GROUP BY i ORDER BY i DESC",
		"SELECT id, count(*) FROM v WHERE id IN (5, 3) GROUP BY id",
		"SELECT id, max(i) FROM v GROUP BY id",
		"SELECT DISTINCT id FROM v ORDER BY id DESC",
		"SELECT DISTINCT id, t FROM v ORDER BY id, t DESC",
		"SELECT DISTINCT id FROM v WHERE id = 3 ORDER BY id",
		"SELECT DISTINCT id FROM v WHERE id IN (3, 1) ORDER BY id",
		// Terms fixed by WHERE.
		"SELECT s, count(*) FROM dd WHERE s = 'a' GROUP BY s",
		"SELECT s, k, count(*) FROM dd WHERE s = 'a' GROUP BY k, s",
		"SELECT s, k, count(*) FROM dd WHERE s = 'a' AND k = 1 GROUP BY k, s ORDER BY k, s",
		"SELECT s, count(*) FROM dd WHERE s = 'a' GROUP BY s ORDER BY s DESC",
		"SELECT DISTINCT s, k FROM dd WHERE s = 'a' AND k = 1 ORDER BY s DESC, k",
		"SELECT count(DISTINCT s) FROM dd WHERE s = 'a' AND k = 1 GROUP BY k",
		// Directions copied from an ORDER BY with as many terms.
		"SELECT k, count(*) FROM dd GROUP BY k ORDER BY count(*) DESC",
		"SELECT k, count(*) FROM dd GROUP BY k ORDER BY 1 + 1 DESC",
		"SELECT k, count(*) FROM dd GROUP BY k ORDER BY 1 + 1 DESC, 1",
		"SELECT k, s FROM dd GROUP BY k, s ORDER BY k DESC, s",
		"SELECT k, s FROM dd GROUP BY k, s ORDER BY s, k",
		"SELECT k, s FROM dd GROUP BY k, s ORDER BY k",
		"SELECT k FROM dd GROUP BY k ORDER BY k NULLS LAST",
		"SELECT k FROM dd GROUP BY k ORDER BY k DESC NULLS FIRST",
		"SELECT c FROM dd GROUP BY c ORDER BY c COLLATE binary",
		"SELECT c FROM dd GROUP BY c ORDER BY c COLLATE nocase",
		// Numbers, aliases and names of the terms.
		"SELECT k a, s b FROM dd GROUP BY 2, 1",
		"SELECT k a, s b FROM dd GROUP BY a, b HAVING b > 'A'",
		"SELECT k + 1 s, count(*) FROM dd GROUP BY s",
		"SELECT s k, count(*) FROM dd GROUP BY k",
		"SELECT k + 1, k + 1 FROM dd GROUP BY k + 1",
		"SELECT (k + 1), (k + 1) * 2, k FROM dd GROUP BY k + 1",
		"SELECT k + 1 COLLATE nocase, 1 FROM dd GROUP BY 1, 2",
		"SELECT * FROM dd GROUP BY 1, 2",
		"SELECT 1, 2 FROM dd GROUP BY 1",
		"SELECT 1 GROUP BY 1",
		"SELECT 1, count(*) GROUP BY 1 ORDER BY 1",
		"SELECT 1 WHERE 0 GROUP BY 1",
		"SELECT DISTINCT 1 ORDER BY 1",
		"SELECT DISTINCT 1, 2 ORDER BY 1, 2 DESC LIMIT 1",
		"SELECT DISTINCT 'x' AS a ORDER BY a",
		// HAVING, whose terms may move to WHERE.
		"SELECT k, count(*) FROM dd GROUP BY k HAVING count(*) > 1",
		"SELECT k, count(*) FROM dd GROUP BY k HAVING k > 1",
		"SELECT k, count(*) FROM dd GROUP BY k HAVING k > 1 AND count(*) > 0 AND 1",
		"SELECT k, count(*) FROM dd GROUP BY k HAVING k > 1 OR count(*) > 2",
		"SELECT k, count(*) FROM dd GROUP BY k HAVING s = 'a'",
		"SELECT c, count(*) FROM dd GROUP BY c HAVING c = 'a'",
		"SELECT s, count(*) FROM dd GROUP BY s COLLATE nocase HAVING s = 'a'",
		"SELECT s, count(*) FROM dd GROUP BY s HAVING s COLLATE nocase = 'a'",
		"SELECT s, count(*) FROM dd WHERE k = 1 GROUP BY s HAVING s = 'a' OR s = 'A'",
		"SELECT s, count(*) FROM dd GROUP BY s HAVING s LIKE 'A'",
		"SELECT s, count(*) FROM dd WHERE k = 1 GROUP BY s HAVING s LIKE 'A' AND 0",
		"SELECT k, count(*) FROM dd GROUP BY k HAVING 0",
		"SELECT k, count(*) FROM dd GROUP BY k HAVING 1",
		"SELECT k, count(*) FROM dd GROUP BY k HAVING NULL",
		"SELECT k, count(*) FROM dd GROUP BY k HAVING 2 > 3",
		"SELECT k, count(*) FROM dd WHERE 0 GROUP BY k HAVING k > 1",
		"SELECT k, count(*) FROM dd WHERE k > 0 GROUP BY k HAVING k = 1 AND k < 5",
		"SELECT rowid, s FROM dd GROUP BY rowid HAVING rowid = 3",
		"SELECT rowid, s FROM dd GROUP BY rowid HAVING rowid IN (3, 1) ORDER BY rowid",
		"SELECT k + 1 FROM dd GROUP BY k + 1 HAVING k + 1 > 2",
		"SELECT k, max(s) m FROM dd GROUP BY k HAVING m IS NOT NULL ORDER BY m",
		// Real columns through the sorter, and columns of other rows.
		"SELECT r, sum(r), i FROM v GROUP BY r",
		"SELECT nn > 3, sum(r), r FROM v GROUP BY nn > 3",
		"SELECT nn > 3, max(id), r, t FROM v GROUP BY 1",
		"SELECT nn > 3, min(i), max(r), id FROM v GROUP BY 1",
		"SELECT nn > 3, id, t FROM v GROUP BY 1",
		"SELECT i, r FROM v WHERE r = 1 GROUP BY i, r",
		"SELECT g, total(v), avg(v), group_concat(v, '/') FROM num GROUP BY g",
		"SELECT g, count(DISTINCT v), count(v) FROM num GROUP BY g HAVING count(DISTINCT v) < count(v)",
		"SELECT g, sum(v) FROM num WHERE g <> 'max' GROUP BY g ORDER BY 2 LIMIT 5",
		"SELECT count(*), a FROM e GROUP BY a",
		"SELECT DISTINCT a FROM e ORDER BY a",
		"SELECT k, count(DISTINCT s), count(DISTINCT c) FROM dd GROUP BY k",
		"SELECT k, count(DISTINCT rowid) FROM dd GROUP BY k",
		"SELECT rowid, count(DISTINCT s) FROM dd GROUP BY rowid",
		"SELECT k, count(DISTINCT k) FROM dd GROUP BY k",
		"SELECT DISTINCT k, max(s) FROM dd GROUP BY c ORDER BY k, 2",
		"SELECT k, s, count(*) FROM dd WHERE s = 'a' GROUP BY k ORDER BY s, k",
	)
	diffQueries(t, db, queries)
}

// TestAggregateErrors compares the errors of queries with aggregates.
func TestAggregateErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, aggSetup)
	many := func(n int) string { return strings.TrimSuffix(strings.Repeat("k,", n), ",") }
	var aggs []string
	for i := range 2002 {
		aggs = append(aggs, fmt.Sprintf("sum(k+%d)", i))
	}
	diffQueries(t, db, []string{
		"SELECT k FROM dd HAVING 1",
		"SELECT k FROM dd HAVING count(*) > 1",
		"SELECT k FROM dd HAVING zz",
		"SELECT k FROM dd ORDER BY count(*)",
		"SELECT k FROM dd WHERE count(*) > 1",
		"SELECT k FROM dd WHERE count(*) > 1 GROUP BY k",
		"SELECT max(k) m FROM dd WHERE m > 1",
		"SELECT max(k) FROM dd WHERE max(k) > 1",
		"SELECT count(max(k)) FROM dd",
		"SELECT k FROM dd GROUP BY count(*)",
		"SELECT count(*) FROM dd GROUP BY 1",
		"SELECT count(*) c FROM dd GROUP BY c",
		"SELECT k FROM dd GROUP BY 0",
		"SELECT k FROM dd GROUP BY 2",
		"SELECT k, s FROM dd GROUP BY 1, 2, 3",
		"SELECT k, s FROM dd GROUP BY -1",
		"SELECT k FROM dd GROUP BY zz",
		"SELECT k FROM dd GROUP BY k HAVING zz",
		"SELECT k FROM dd GROUP BY zz HAVING yy ORDER BY xx",
		"SELECT k FROM dd WHERE ww GROUP BY zz HAVING yy ORDER BY xx",
		"SELECT vv FROM dd WHERE ww GROUP BY zz HAVING yy ORDER BY xx LIMIT uu",
		"SELECT k FROM dd GROUP BY zz ORDER BY xx",
		"SELECT count(DISTINCT) FROM dd",
		"SELECT count(DISTINCT *) FROM dd",
		"SELECT count(DISTINCT k), group_concat(DISTINCT k, ',') FROM dd",
		"SELECT group_concat(DISTINCT k, ',') FROM dd",
		"SELECT s, group_concat(DISTINCT k, ',') FROM dd GROUP BY s",
		"SELECT DISTINCT count(DISTINCT) FROM dd ORDER BY 1",
		"SELECT sum(k, s) FROM dd",
		"SELECT count(k, s) FROM dd",
		"SELECT string_agg(k) FROM dd",
		"SELECT max(k COLLATE nope) FROM dd",
		"SELECT max(k COLLATE nope), sum(k) FROM dd",
		"SELECT count(DISTINCT k COLLATE nope) FROM dd",
		"SELECT k FROM dd GROUP BY k COLLATE nope",
		"SELECT DISTINCT k COLLATE nope FROM dd ORDER BY 1",
		"SELECT sum(k) FROM dd HAVING s = 'a' COLLATE nope",
		"SELECT sum(k) FROM dd GROUP BY s HAVING s = 'a' COLLATE nope",
		"SELECT k FROM dd GROUP BY",
		"SELECT k FROM dd GROUP k",
		"SELECT k FROM dd GROUP BY k,",
		"SELECT k FROM dd GROUP BY k DESC",
		"SELECT k FROM dd HAVING",
		"SELECT k FROM dd HAVING 1 GROUP BY k",
		"SELECT k FROM dd ORDER BY k GROUP BY k",
		"SELECT k FROM dd GROUP BY k WHERE 1",
		"SELECT count(*) FROM nosuch GROUP BY zz",
		"SELECT " + many(2000) + " FROM dd GROUP BY " + many(2001),
		"SELECT k FROM dd GROUP BY " + many(2000) + " LIMIT 1",
		"SELECT 1 FROM dd HAVING " + strings.Join(aggs[:3], "+"),
		"SELECT count(*) FROM dd ORDER BY " + strings.Join(aggs[:2000], ","),
		"SELECT count(*) FROM dd ORDER BY " + strings.Join(aggs[:2000], ",") + " LIMIT max(1)",
		"SELECT count(*) FROM dd HAVING " + aggs[0] + " IN (" + strings.Join(aggs[1:2000], ",") + ")",
		"SELECT count(*) FROM dd HAVING " + aggs[0] + " IN (" + strings.Join(aggs[1:2001], ",") + ")",
	})
	// Several errors, functions this package does not have, and tables with
	// an index.
	diffQueries(t, sqlitecli.NewDB(t, `CREATE TABLE t(a, b); INSERT INTO t VALUES (1, 2), (3, 4);
		CREATE TABLE ix(a, b); CREATE INDEX ixa ON ix(a); INSERT INTO ix VALUES (1, 2)`), []string{
		"SELECT a FROM t WHERE sum(a) AND count(b)",
		"SELECT max(a) FROM t WHERE sum(a) AND count(b)",
		"SELECT a FROM t ORDER BY sum(a), count(b)",
		"SELECT a FROM t ORDER BY sum(a) + count(b)",
		"SELECT a FROM t ORDER BY sum(a), count(b) LIMIT 1",
		"SELECT abs(a) FROM t ORDER BY sum(a)",
		"SELECT abs(a), max(a) FROM t WHERE sum(a) > 1",
		"SELECT max(a) FROM t WHERE sum(a) > 1 AND abs(a)",
		"SELECT group_concat(DISTINCT a, ',') FROM ix",
		"SELECT a FROM ix ORDER BY sum(a)",
		"SELECT max(a) FROM ix WHERE sum(a) = 1",
		"SELECT b, group_concat(DISTINCT a, ',') FROM ix GROUP BY b",
		"SELECT b, group_concat(DISTINCT a, ','), abs(a) FROM t GROUP BY b",
		"SELECT group_concat(DISTINCT a, ',') FROM t WHERE sum(a)",
		"SELECT b, group_concat(DISTINCT a, ',') FROM t WHERE sum(a) GROUP BY b",
		"SELECT b, group_concat(DISTINCT a, ',') FROM t GROUP BY b HAVING count(DISTINCT)",
		"SELECT count(DISTINCT) FROM t WHERE sum(b)",
		"SELECT count(DISTINCT a COLLATE nope), max(b) FROM t",
		"SELECT group_concat(DISTINCT a, ','), max(b COLLATE nope) FROM t",
		"SELECT max(b COLLATE nope) FROM t WHERE sum(a)",
		"SELECT max(b COLLATE nope) FROM t ORDER BY a COLLATE nope2",
		"SELECT a FROM t ORDER BY sum(a) COLLATE nope",
		"SELECT a FROM t ORDER BY sum(a) AND 0",
		"SELECT a FROM t WHERE 0 AND sum(a)",
		"SELECT max(a) FROM t WHERE 0 AND sum(a)",
		"SELECT max(a) FROM t WHERE sum(a) AND 0",
		"SELECT max(a), min(a COLLATE nope) FROM t GROUP BY b HAVING 0",
		"SELECT median(a) FROM t WHERE sum(a)",
		"SELECT percentile(DISTINCT a, 1) FROM t",
		"SELECT count(*) FROM t GROUP BY a COLLATE nope ORDER BY sum(a) COLLATE nope",
		"SELECT count(*) FROM t GROUP BY a, b LIMIT max(1)",
		"SELECT a FROM t LIMIT count(1)",
	})
	for _, q := range []string{
		"SELECT count(*) FILTER (WHERE k > 1) FROM dd",
		"SELECT group_concat(k ORDER BY s) FROM dd",
		"SELECT count(*) OVER () FROM dd",
		"SELECT row_number() OVER () FROM dd",
		"SELECT count(*) FROM dd WINDOW w AS ()",
		"SELECT median(k) FROM dd",
		"SELECT json_group_array(k), count(*) FROM dd GROUP BY s",
		"SELECT count(*), sqlite_compileoption_used(k) FROM dd GROUP BY s HAVING 0",
		"SELECT sqlite_compileoption_used(max(k)), count(*) FROM dd",
	} {
		_, _, err := query(t, db, q)
		if err == nil || !strings.HasPrefix(err.Error(), "unsupported:") {
			t.Errorf("%s: err = %v, want unsupported", q, err)
		}
	}
	// sqlite3 scans the table for these, or takes the order of an index.
	diffQueries(t, db, []string{
		"SELECT max(b) FROM ix",
		"SELECT a FROM ix GROUP BY b",
		"SELECT count(DISTINCT b), a FROM ix WHERE rowid > 0",
		"SELECT a FROM ix GROUP BY a HAVING b > 1",
		"SELECT a, max(c) FROM ix GROUP BY a ORDER BY sum(b)",
	})
}

// TestInsertSelectAggregate writes rows from queries with aggregates and
// compares the files.
func TestInsertSelectAggregate(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := tSchema + ";" + uSchema + `;
		INSERT INTO t VALUES (1, 'b', 2), (2, 'a', NULL), (3, 'b', 2), (5, 'a', NULL), (8, 'B', 2.0), (9, 'c', NULL);
		INSERT INTO u VALUES (1, 2, 'x'), (2, 3, NULL), (0, 1, 'y'), (NULL, 4, 'x')`
	runWriteCase(t, writeCase{name: "insert-aggregate", setup: setup, stmts: []string{
		"INSERT INTO u SELECT b, count(*), sum(c) FROM t GROUP BY b",
		"INSERT INTO u(z, x) SELECT max(b), min(a) FROM t",
		"INSERT INTO u(x) SELECT count(*) FROM t",
		"INSERT INTO u(x) SELECT count(*) FROM t LIMIT 0",
		"INSERT INTO u SELECT b, c, count(DISTINCT a) FROM t GROUP BY c, b HAVING count(*) > 1 ORDER BY 3 DESC, b LIMIT 1",
		"INSERT INTO u SELECT DISTINCT b, c, 1 FROM t ORDER BY 1, 2, 3",
		"INSERT INTO u SELECT DISTINCT b, c, 1 FROM t ORDER BY 1 DESC, 2, 3 LIMIT 2 OFFSET 1",
		"INSERT INTO u SELECT * FROM t GROUP BY a",
		"INSERT INTO u SELECT * FROM t GROUP BY b, c HAVING c > 1",
		"INSERT INTO t SELECT max(x) + 100, z, avg(y) FROM u GROUP BY z",
		"INSERT INTO t(b, c) SELECT group_concat(z), total(y) FROM u",
		"INSERT INTO u SELECT count(*) FROM t",
		"INSERT INTO u SELECT a, b, c FROM t GROUP BY zz",
		"INSERT INTO u(x) SELECT b FROM t ORDER BY count(*)",
	}})
}

// TestGroupByLimits checks the parser's stack in GROUP BY and HAVING.
func TestGroupByLimits(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, aggSetup)
	nest := func(n int) string { return strings.Repeat("(", n) + "k" + strings.Repeat(")", n) }
	for _, c := range []struct {
		prefix string
		n      int // the largest sqlite3 accepts
	}{
		{"SELECT k FROM dd GROUP BY ", 2490},
		{"SELECT k FROM dd WHERE 1 GROUP BY ", 2490},
		{"SELECT k FROM dd GROUP BY k, ", 2488},
		{"SELECT k FROM dd GROUP BY k, s, ", 2488},
		{"SELECT k FROM dd GROUP BY k HAVING ", 2490},
		{"SELECT max(k) FROM dd HAVING ", 2490},
	} {
		for _, explain := range []string{"", "EXPLAIN "} {
			for n := c.n - 2; n <= c.n+1; n++ {
				sql := explain + c.prefix + nest(n)
				_, want := sqlitecli.RunErr(t, db, cliPrelude+sql+";\n")
				got := errString(goExec(db, sql))
				if got != want {
					t.Errorf("%s%s %d: err = %q, want %q", explain, c.prefix, n, got, want)
				}
				if fails := n > c.n || explain != "" && n == c.n; fails != (want != "") {
					t.Errorf("%s%s %d: sqlite3's err = %q: the test's boundary is wrong", explain, c.prefix, n, want)
				}
			}
		}
	}
}

// TestGeneratedAggregates compares random queries with aggregates, GROUP
// BY, HAVING, DISTINCT, ORDER BY and LIMIT.
func TestGeneratedAggregates(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, aggSetup)
	diffQueries(t, db, generateAggregates(t, db, 20261229, 500))
}

// generateAggregates makes n queries on dd and v, leaving out those this
// package refuses.
func generateAggregates(t *testing.T, db string, seed int64, n int) []string {
	rnd := rand.New(rand.NewSource(seed))
	pick := func(s ...string) string { return s[rnd.Intn(len(s))] }
	var queries []string
	refused := 0
	for len(queries) < n {
		table, cols := "dd", []string{"k", "s", "c", "r", "rowid"}
		if rnd.Intn(3) == 0 {
			table, cols = "v", []string{"id", "i", "r", "t", "b", "c", "nn", "rt"}
		}
		col := func() string { return pick(cols...) }
		scalar := func() string {
			switch rnd.Intn(6) {
			case 0:
				return col() + pick(" + 1", " COLLATE nocase", " COLLATE binary", " > 1", " || 'x'", " IS NULL")
			case 1:
				return pick("1", "'a'", "NULL", "2.5")
			}
			return col()
		}
		agg := func() string {
			d := pick("", "", "DISTINCT ")
			return pick("count(*)", "count("+d+scalar()+")", "min("+d+scalar()+")", "max("+d+scalar()+")", "total("+d+scalar()+")",
				"group_concat("+d+scalar()+")", "avg("+d+scalar()+")", "group_concat("+scalar()+", "+scalar()+")")
		}
		any := func() string {
			switch rnd.Intn(5) {
			case 0, 1:
				return agg()
			case 2:
				return agg() + pick(" > 1", " || 'y'", " + 0", " IS NULL")
			}
			return scalar()
		}
		var sel []string
		for k := 1 + rnd.Intn(3); k > 0; k-- {
			sel = append(sel, any())
		}
		grouped := rnd.Intn(3) > 0
		var group []string
		if grouped {
			for k := 1 + rnd.Intn(2); k > 0; k-- {
				group = append(group, pick(scalar(), scalar(), "1"))
			}
			if rnd.Intn(2) == 0 {
				sel[0] = group[0]
			}
		}
		q := "SELECT " + pick("", "", "DISTINCT ") + strings.Join(sel, ", ") + " FROM " + table
		term := func(f func() string) string {
			return f() + pick(" > ", " = ", " IS ", " < ", " = ") + pick("1", "'a'", "NULL", "2.5", "5")
		}
		var where []string
		for k := rnd.Intn(3); k > 0; k-- {
			where = append(where, term(scalar))
		}
		if len(where) > 0 {
			q += " WHERE " + strings.Join(where, pick(" AND ", " AND ", " OR "))
		}
		if grouped {
			q += " GROUP BY " + strings.Join(group, ", ")
		}
		if rnd.Intn(3) == 0 {
			having := term(any)
			if rnd.Intn(2) == 0 {
				having += pick(" AND ", " AND ", " OR ") + term(any)
			}
			if grouped && rnd.Intn(2) == 0 {
				having += " AND " + group[0] + pick(" > 1", " IS NOT NULL", " = 'a'")
			}
			q += " HAVING " + having
		}
		if rnd.Intn(2) == 0 {
			terms := []string{any()}
			if grouped && rnd.Intn(2) == 0 {
				terms = append([]string(nil), group...)
			} else if rnd.Intn(2) == 0 {
				terms = append([]string(nil), sel...)
			}
			for i := range terms {
				terms[i] += pick("", "", " DESC", " NULLS LAST")
			}
			q += " ORDER BY " + strings.Join(terms, ", ")
		}
		if rnd.Intn(3) == 0 {
			q += fmt.Sprintf(" LIMIT %d OFFSET %d", rnd.Intn(5), rnd.Intn(3))
		}
		if _, _, err := query(t, db, q); err != nil && strings.HasPrefix(err.Error(), "unsupported:") {
			refused++
			if refused > n/2 {
				t.Fatalf("too many queries are refused: %s: %v", q, err)
			}
			continue
		}
		queries = append(queries, q)
	}
	return queries
}
