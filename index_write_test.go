package sqlite3utils_test

import (
	"flag"
	"fmt"
	"math/rand"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

var (
	ixSeeds = flag.Int("ixseeds", 60, "random scripts of TestIndexWritesRandom")
	ixFrom  = flag.Int("ixfrom", 0, "the first seed of TestIndexWritesRandom")
)

// indexSetup makes t(a INTEGER PRIMARY KEY, b, c, z), which indexes are
// made on, and src(k, v, w) of n rows to fill it from: k is the expression
// key of the row number i, v a text of size bytes that starts with i
// scattered, w is i % 10.
func indexSetup(pageSize, n int, key, size, indexes string) string {
	return fmt.Sprintf("PRAGMA page_size=%d;\nCREATE TABLE src(k INTEGER, v TEXT, w);\n"+
		"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < %d) "+
		"INSERT INTO src SELECT %s, printf('%%05d%%0*d', (i * 7919) %% 100003, max(1, %s), i), i %% 10 FROM c;\n"+
		"CREATE TABLE t(a INTEGER PRIMARY KEY, b, c, z);\n%s;\n", pageSize, n, key, size, indexes)
}

const (
	indexFill  = "INSERT INTO t SELECT k, v, w, k FROM src"
	indexMixed = "CASE i % 5 WHEN 0 THEN 3 WHEN 1 THEN 90 WHEN 2 THEN 400 WHEN 3 THEN 2500 ELSE 10 + i % 150 END"
)

// stale is the setup of a table t emptied while its index was not in the
// schema, so that the entries are still there.
func stale(size, index string) string {
	return ".dbconfig defensive off\n" + indexSetup(512, 400, "i", size, index) + indexFill + ";" +
		"PRAGMA writable_schema=1; CREATE TABLE keep AS SELECT * FROM sqlite_schema WHERE name = 'tb'; DELETE FROM sqlite_schema WHERE name = 'tb';" +
		"PRAGMA writable_schema=RESET; DELETE FROM t; PRAGMA writable_schema=1; INSERT INTO sqlite_schema SELECT * FROM keep; PRAGMA writable_schema=RESET;"
}

// TestIndexWrites compares the opcodes, the errors and the files of
// INSERT, UPDATE and DELETE on tables with indexes with sqlite3's.
func TestIndexWrites(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	const abc = "CREATE TABLE t(a INTEGER PRIMARY KEY, b, c, z);"
	// Every kind of statement on a table filled from src.
	churn := []string{indexFill,
		"DELETE FROM t WHERE z % 3 = 0", "UPDATE t SET b = z || b WHERE z % 5 = 1", "UPDATE t SET c = z WHERE z % 7 < 3",
		"UPDATE t SET z = -z WHERE a > 100 AND a < 200", "UPDATE t SET a = a + 1000000 WHERE a % 11 = 4",
		"DELETE FROM t WHERE a < 300", "INSERT INTO t SELECT k + 5000000, v, w, k FROM src WHERE k % 4 = 1",
		"DELETE FROM t WHERE z % 10 <> 0", "DELETE FROM t WHERE z > 0", "INSERT INTO t VALUES(1, 2, 3, 4)", "DELETE FROM t", indexFill}
	two := "CREATE INDEX tb ON t(b); CREATE INDEX tcb ON t(c, b DESC)"
	cases := []writeCase{
		{name: "one row", setup: abc + "CREATE INDEX tb ON t(b); CREATE UNIQUE INDEX tc ON t(c); CREATE INDEX tza ON t(z, a);",
			stmts: []string{"INSERT INTO t VALUES(1, 2, 3, 4)", "INSERT INTO t VALUES(2, 2, 3, 4)", "INSERT INTO t VALUES(1, 2, 5, 4)", "INSERT INTO t(b) VALUES('x')",
				"INSERT INTO t(b, c) VALUES('y', NULL), ('y', NULL)", "INSERT INTO t(b, c) VALUES('y', 10), ('y', 11), ('z', 10)",
				"INSERT INTO t DEFAULT VALUES", "INSERT INTO t(rowid, c) VALUES(77, 77)", "INSERT INTO t VALUES(NULL, 1, 1.5, 1)",
				"UPDATE t SET b = 5 WHERE a = 1", "UPDATE t SET c = 77 WHERE a = 1", "UPDATE t SET c = 3 WHERE a = 1", "UPDATE t SET c = 78 WHERE a = 1",
				"UPDATE t SET a = 5 WHERE a = 1", "UPDATE t SET a = 77 WHERE a = 5", "UPDATE t SET a = 5 WHERE a = 5", "UPDATE t SET b = c, c = b WHERE a = 5",
				"UPDATE t SET c = c", "UPDATE t SET c = 1", "UPDATE t SET b = 1, z = 2", "UPDATE t SET z = 9 WHERE a > 3", "UPDATE t SET rowid = rowid + 100",
				"UPDATE t SET a = a + 1", "DELETE FROM t WHERE a = 105", "DELETE FROM t WHERE a = 1000", "DELETE FROM t WHERE a > 175", "DELETE FROM t WHERE a > 0", "DELETE FROM t"}},
		{name: "constraints", setup: "CREATE TABLE k(a TEXT PRIMARY KEY, b UNIQUE NOT NULL, c NOT NULL UNIQUE, d, UNIQUE(c, d), UNIQUE(b), UNIQUE(d, c COLLATE nocase));",
			stmts: []string{"INSERT INTO k VALUES(1, 2, 3, 4)", "INSERT INTO k VALUES('1', 5, 6, 7)", "INSERT INTO k VALUES(2, 2, 6, 7)", "INSERT INTO k VALUES(2, 5, 3, 7)",
				"INSERT INTO k VALUES(2, 5, 'x', 7)", "INSERT INTO k VALUES(3, 6, 'X', 7)", "INSERT INTO k VALUES(NULL, 7, 8, 9), (NULL, 8, 9, 9)", "INSERT INTO k VALUES(4, NULL, 1, 1)",
				"UPDATE k SET a = 1", "UPDATE k SET d = 1", "UPDATE k SET b = b + 1", "UPDATE k SET b = -b", "UPDATE k SET rowid = -rowid", "DELETE FROM k WHERE rowid % 2 = 0", "DELETE FROM k WHERE rowid < 0"}},
		{name: "key declarations", setup: "CREATE TABLE p(a INTEGER PRIMARY KEY DESC, b); CREATE TABLE q(a INTEGER, b, UNIQUE(a, b), PRIMARY KEY(a)); CREATE TABLE r(a INTEGER PRIMARY KEY, b NOT NULL, UNIQUE(b, a), UNIQUE(b));",
			stmts: []string{"INSERT INTO p VALUES(1, 2), (NULL, 3), (5, 4)", "INSERT INTO p VALUES(5, 2)", "DELETE FROM p WHERE b = 3", "UPDATE p SET a = 6 WHERE b = 2",
				"INSERT INTO q VALUES(1, 2), (2, 2)", "INSERT INTO q VALUES(1, 3)", "UPDATE q SET b = 7", "DELETE FROM q WHERE a = 2",
				"INSERT INTO r VALUES(1, 2), (2, 3)", "INSERT INTO r VALUES(3, 3)", "UPDATE r SET b = b + 10", "UPDATE r SET a = a + 10", "DELETE FROM r WHERE a = 11"}},
		// The registers of a key are those of the one before, or not.
		{name: "shared key columns", setup: abc + "CREATE INDEX i1 ON t(b, c); CREATE INDEX i2 ON t(b, z); CREATE INDEX i3 ON t(b); CREATE INDEX i4 ON t(b, c, z); CREATE INDEX i5 ON t(c, b, z);" +
			"CREATE INDEX i6 ON t(z); CREATE INDEX i7 ON t(z, a); CREATE INDEX i8 ON t(b, a, c, z);",
			stmts: []string{"INSERT INTO t VALUES(1, 2, 3, 4), (2, 3, 4, 5), (3, 4, 5, 6)", "UPDATE t SET b = c", "UPDATE t SET z = 1 WHERE a = 2", "UPDATE t SET a = 9 WHERE a = 2", "DELETE FROM t WHERE a = 1", "DELETE FROM t WHERE a > 2"}},
		{name: "keys without the rowid", setup: "CREATE TABLE n(b NOT NULL, c NOT NULL, d NOT NULL, z); CREATE UNIQUE INDEX n1 ON n(b); CREATE UNIQUE INDEX n2 ON n(c); CREATE UNIQUE INDEX n3 ON n(b, c); CREATE UNIQUE INDEX n4 ON n(b, d); CREATE INDEX n5 ON n(b, d); CREATE UNIQUE INDEX n6 ON n(b, c, d); CREATE UNIQUE INDEX n7 ON n(b, z);",
			stmts: []string{"INSERT INTO n VALUES(1, 2, 3, 4), (2, 3, 4, NULL), (3, 4, 5, NULL)", "INSERT INTO n VALUES(2, 9, 9, 9)", "UPDATE n SET b = b + 10", "UPDATE n SET c = c + 10 WHERE rowid = 1", "DELETE FROM n WHERE rowid = 2", "DELETE FROM n WHERE rowid > 2"}},
		{name: "REPLACE last", setup: "CREATE TABLE c(a UNIQUE ON CONFLICT REPLACE, b UNIQUE, d UNIQUE ON CONFLICT REPLACE, z, UNIQUE(b, d), UNIQUE(a)); CREATE INDEX cz ON c(z, a); INSERT INTO c VALUES(1, 2, 3, 4), (2, 3, 4, 5), (3, 4, 5, 6);",
			stmts: []string{"DELETE FROM c WHERE rowid = 2", "DELETE FROM c WHERE rowid > 0", "DELETE FROM c"}},
		{name: "strict", setup: "CREATE TABLE s(a TEXT PRIMARY KEY, b REAL) STRICT; CREATE UNIQUE INDEX sa ON s(a, b); CREATE UNIQUE INDEX sa2 ON s(a DESC); INSERT INTO s VALUES(1, 2), (2, 3), (3, 4);",
			stmts: []string{"DELETE FROM s WHERE rowid = 2", "DELETE FROM s"}},
		{name: "affinity", setup: "CREATE TABLE f(r REAL, i INTEGER, x TEXT, n NUMERIC, b BLOB); CREATE INDEX fr ON f(r, i); CREATE UNIQUE INDEX fx ON f(x, n); CREATE INDEX fb ON f(b, r); CREATE TABLE g(b BLOB, c); CREATE INDEX gb ON g(b);",
			stmts: []string{"INSERT INTO f VALUES(1, '2', 3, '4.0', 5)", "INSERT INTO f VALUES(140737488355327, 1, 2.5, 'x', '1'), (140737488355328, 1.0, 7, 1e3, x'00'), (-140737488355328, 9, 'a', 1, 1), (-140737488355329, 9, 'b', 1, 1), (9223372036854775807, 9, 'c', 1, 1)",
				"INSERT INTO f VALUES('12', 'y', 1e20, ' 7 ', 1.0), ('1e400', 1, 'w', -0.0, 0.0), (-0.0, 1, 'v', 1, 2)", "INSERT INTO f VALUES(5, 5, '3', 4, 5)",
				"UPDATE f SET r = i", "UPDATE f SET r = 140737488355328 WHERE rowid = 2", "UPDATE f SET x = r WHERE rowid < 3", "UPDATE f SET rowid = rowid + 50", "DELETE FROM f WHERE rowid % 2 = 0", "DELETE FROM f WHERE rowid > 0",
				"INSERT INTO g VALUES('1', 1), (1, '1')", "UPDATE g SET b = c", "DELETE FROM g WHERE c = 1"}},
		{name: "collations", setup: "CREATE TABLE l(a TEXT COLLATE nocase UNIQUE, b TEXT, c TEXT COLLATE rtrim, z); CREATE UNIQUE INDEX lb ON l(b COLLATE nocase DESC); CREATE INDEX lc ON l(c, a COLLATE binary); CREATE UNIQUE INDEX lbc ON l(b COLLATE rtrim, c COLLATE nocase);",
			stmts: []string{"INSERT INTO l VALUES('a', 'x', 'q ', 1), ('B', 'Y', 'q', 2), ('c', 'z ', 'Q', 3)", "INSERT INTO l VALUES('A', 'w', 'q', 1)", "INSERT INTO l VALUES('d', 'X', 'q', 1)", "INSERT INTO l VALUES('e', 'z', 'q', 1)",
				"INSERT INTO l VALUES('f', 'v', 'q  ', 1), ('é', 'É', 'é', 2), ('É', 'é', 'É', 2)", "UPDATE l SET a = 'C' WHERE z = 3", "UPDATE l SET a = 'b' WHERE z = 3", "UPDATE l SET b = b || ' '", "DELETE FROM l WHERE z = 1", "DELETE FROM l WHERE z > 0"}},
		{name: "IN lists", setup: indexSetup(1024, 500, "i", "20", two), stmts: []string{indexFill, "DELETE FROM t WHERE a IN (1, 5, 300, 9)", "DELETE FROM t WHERE z % 7 IN (1, 2)", "DELETE FROM t WHERE a = 40 OR a = 41", "DELETE FROM t WHERE a < 60 OR a > 450", "UPDATE t SET b = 1 WHERE z % 5 IN (1, 3)"}},
		{name: "churn 512", setup: indexSetup(512, 1500, "i", "i % 60", two), stmts: churn},
		{name: "churn 1024 mixed", setup: indexSetup(1024, 1500, "i", indexMixed, two), stmts: churn},
		{name: "churn 1024 scattered", setup: indexSetup(1024, 1499, shuffled(1499), indexMixed, "CREATE UNIQUE INDEX tba ON t(b, a); CREATE INDEX tb ON t(b); CREATE INDEX tz ON t(c)"), stmts: churn},
		{name: "churn 4096", setup: indexSetup(4096, 3000, "i", "i % 400", two), stmts: churn},
		{name: "churn 65536", setup: indexSetup(65536, 600, "i", "CASE i % 3 WHEN 0 THEN 9000 WHEN 1 THEN 20000 ELSE 100 END", two), stmts: churn},
		{name: "churn reserve", setup: strings.Replace(indexSetup(1024, 1000, "i", indexMixed, two), "\n", "\n.filectrl reserve_bytes 33\n", 1), stmts: churn},
		// Entries whose rows are gone: an equal one is written over, on a
		// leaf or not, with one of the same size or another.
		{name: "stale entries", setup: stale("i % 7 * 100", "CREATE INDEX tb ON t(b)"), stmts: []string{indexFill, "DELETE FROM t WHERE a % 3 = 0"}},
		{name: "stale entries of other sizes", setup: stale("60", "CREATE INDEX tb ON t(b COLLATE rtrim)"),
			stmts: []string{"INSERT INTO t SELECT k, v || CASE k % 3 WHEN 0 THEN '' WHEN 1 THEN ' ' ELSE '          ' END, w, k FROM src", "DELETE FROM t WHERE a % 3 = 0"}},
		// The shortest entries.
		{name: "small entries", setup: "PRAGMA page_size=512; CREATE TABLE t(a INTEGER PRIMARY KEY, b, c, z);" +
			"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 3000) INSERT INTO t SELECT i, NULL, i % 2, i FROM c; CREATE INDEX tb ON t(b); CREATE INDEX tc ON t(c);",
			stmts: []string{"DELETE FROM t WHERE a % 3 = 0", "INSERT INTO t(b) VALUES(NULL), (1), (NULL)", "UPDATE t SET c = 1 - c WHERE a % 5 = 0", "DELETE FROM t WHERE a > 100 AND a < 2000", "DELETE FROM t WHERE a < 90", "UPDATE t SET b = 0"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runWriteCase(t, c)
		})
	}
}

// TestIndexWritesRefused: what is not built yet is refused, leaving the
// file.
func TestIndexWritesRefused(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := "CREATE TABLE r(a INTEGER PRIMARY KEY, b, z); CREATE INDEX ra ON r(a, b); INSERT INTO r VALUES(1, 2, 3), (2, 3, 4), (3, 4, 5), (4, 5, 6);" +
		"CREATE TABLE t(a INTEGER PRIMARY KEY, b, c); CREATE INDEX tb ON t(b, c); INSERT INTO t VALUES(1, 2, 3);" +
		"CREATE TABLE x(a, b); CREATE INDEX xe ON x(a + b); INSERT INTO x VALUES(1, 2);" +
		"CREATE TABLE p(a, b); CREATE INDEX pa ON p(a) WHERE b > 1; INSERT INTO p VALUES(1, 2);" +
		"CREATE TABLE o(a UNIQUE ON CONFLICT REPLACE, b); INSERT INTO o VALUES(1, 2);"
	cases := []struct{ sql, want string }{
		{"UPDATE t SET c = 1 WHERE b = 2", "one of its indexes"},
		{"DELETE FROM t WHERE b > 2", "one of its indexes"},
		{"DELETE FROM t WHERE a = 1 AND b = 2", "one of its indexes"},
		{"UPDATE r SET z = 1 WHERE a > 0", "one of its indexes"},
		{"DELETE FROM r WHERE rowid < 1 OR a > 5", "one of its indexes"},
		{"DELETE FROM r WHERE a > 0 AND b = 1", "one of its indexes"},
		{"INSERT INTO x VALUES(1, 2)", "on expressions"},
		{"UPDATE x SET a = 1", "on expressions"},
		{"DELETE FROM x WHERE a = 1", "on expressions"},
		{"INSERT INTO p VALUES(1, 2)", "partial"},
		{"UPDATE p SET a = 1", "partial"},
		{"DELETE FROM p WHERE rowid = 1", "partial"},
		{"INSERT INTO o VALUES(1, 2)", "ON CONFLICT"},
		{"UPDATE o SET b = 1", "ON CONFLICT"},
	}
	db := sqlitecli.NewDB(t, setup)
	for _, c := range cases {
		expectRefused(t, db, c.sql, c.want)
	}
	// With statistics a constraint on a later column may use the index.
	expectRefused(t, sqlitecli.NewDB(t, setup+"ANALYZE;"), "DELETE FROM t WHERE c = 2", "one of its indexes")
	// Without WHERE every index is emptied, of any kind.
	// The rowid itself is found in the table, an index on it or not.
	runWriteCase(t, writeCase{name: "rowid", setup: setup, stmts: []string{"UPDATE r SET z = 1 WHERE a = 1", "UPDATE r SET b = 1 WHERE a > 1 AND z > 1",
		"DELETE FROM r WHERE a IN (1, 9)", "DELETE FROM r WHERE a = 2 OR a = 3", "DELETE FROM r WHERE a > 0 AND z > 1"}})
	runWriteCase(t, writeCase{name: "clear", setup: setup, stmts: []string{"DELETE FROM x", "DELETE FROM p", "DELETE FROM o", "DELETE FROM t WHERE c = 2", "DELETE FROM t WHERE c = 3"}})
}

// indexScript makes a random schema and statements for it.
func indexScript(rnd *rand.Rand) (setup string, stmts []string) {
	pick := func(s ...string) string { return s[rnd.Intn(len(s))] }
	coll := func() string { return pick("", "", "", " COLLATE nocase", " COLLATE rtrim", " COLLATE binary") }
	cols := []string{"a", "b", "c", "d"}
	size := pick("i % 30", "i % 200", indexMixed, "i % 5 * 300", "600 + i % 2000")
	n := 100 + rnd.Intn(500)
	key := pick("i", shuffled(601), fmt.Sprintf("%d - i", n+1))
	keys := func() string {
		p := rnd.Perm(len(cols))[:1+rnd.Intn(3)]
		var s []string
		for _, i := range p {
			s = append(s, cols[i]+coll()+pick("", "", " DESC"))
		}
		return strings.Join(s, ", ")
	}
	def := fmt.Sprintf("CREATE TABLE t(a %s, b%s%s, c %s%s, d %s%s, z",
		pick("INTEGER PRIMARY KEY", "INTEGER PRIMARY KEY", "INT", "INTEGER NOT NULL"), pick("", " TEXT"), coll(),
		pick("REAL", "", "NUMERIC"), pick("", "", " NOT NULL", " UNIQUE"), pick("", "BLOB", "TEXT"), coll())
	if rnd.Intn(3) == 0 {
		def += ", UNIQUE(" + keys() + ")"
	}
	def += ");\n"
	for i := rnd.Intn(4); i >= 0; i-- {
		def += fmt.Sprintf("CREATE %sINDEX i%d ON t(%s);\n", pick("", "", "UNIQUE "), i, keys())
	}
	page := []int{512, 512, 1024, 1024, 4096}[rnd.Intn(5)]
	setup = fmt.Sprintf("PRAGMA page_size=%d;\nCREATE TABLE src(k INTEGER, v TEXT, w);\n"+
		"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < %d) "+
		"INSERT INTO src SELECT %s, printf('%%05d%%0*d', (i * 7919) %% 100003, max(1, %s), i), i %% %d FROM c;\n%s",
		page, n, key, size, 2+rnd.Intn(300), def)
	expr := func() string {
		return pick("k", "v", "w", "-k", "k * 1.5", "w || v", "NULL", "k + 140737488355000", "k % 3", "v || k", "x'00ff'", "k * 1000003")
	}
	set := func() string {
		return pick("a = rowid", "b = z", "b = z || b", "b = NULL", "c = z * 2", "c = -c", "c = c + 0.5", "d = b", "d = z % 4", "d = c", "z = z + 1", "b = d, d = b", "a = a", "rowid = rowid + 100000", "c = z, b = 'same'", "rowid = -rowid")
	}
	where := func() string {
		m := 2 + rnd.Intn(9)
		return pick(fmt.Sprintf("z %% %d = %d", m, rnd.Intn(m)), fmt.Sprintf("z %% %d <> %d", m, rnd.Intn(m)),
			fmt.Sprintf("rowid > %d", rnd.Intn(n)), fmt.Sprintf("rowid < %d", rnd.Intn(n)), fmt.Sprintf("rowid = %d", rnd.Intn(n)),
			fmt.Sprintf("rowid > %d AND rowid < %d", rnd.Intn(n/2), n/2+rnd.Intn(n/2)), fmt.Sprintf("z > %d", rnd.Intn(n)))
	}
	stmts = append(stmts, fmt.Sprintf("INSERT INTO t SELECT k, %s, %s, %s, k FROM src", expr(), pick("k", "w", "k * 1.5"), expr()))
	stmts = append(stmts, fmt.Sprintf("INSERT INTO t SELECT k + 5000, k, k + 5000, k, k FROM src WHERE k %% %d = 0", 1+rnd.Intn(3)))
	off := 10000
	for len(stmts) < 16 {
		off += 1000
		switch rnd.Intn(8) {
		case 0, 1:
			stmts = append(stmts, fmt.Sprintf("INSERT INTO t SELECT k + %d, %s, %s, %s, k FROM src WHERE %s", off, expr(), pick("k", "NULL", fmt.Sprintf("k + %d", off)), expr(),
				strings.NewReplacer("rowid", "k", "z", "k").Replace(where())))
		case 2:
			stmts = append(stmts, fmt.Sprintf("INSERT INTO t VALUES(%d, %d, %d, 'x', %d), (%d, 'y', %d, NULL, 5)", off, rnd.Intn(100), off, off, off+rnd.Intn(4), off+rnd.Intn(5)))
		case 3, 4, 5:
			stmts = append(stmts, "UPDATE t SET "+set()+" WHERE "+where())
		case 6:
			stmts = append(stmts, "DELETE FROM t WHERE "+where())
		default:
			stmts = append(stmts, pick("DELETE FROM t WHERE "+where(), "DELETE FROM t WHERE "+where(), "UPDATE t SET "+set(), "DELETE FROM t"))
		}
	}
	return setup, stmts
}

// TestIndexWritesRandom runs random statements on tables with random
// indexes on one connection.
func TestIndexWritesRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *ixFrom; seed < *ixFrom+*ixSeeds; seed++ {
		setup, stmts := indexScript(rand.New(rand.NewSource(int64(seed))))
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			a, b := filepath.Join(t.TempDir(), "go.db"), sqlitecli.NewDB(t, setup)
			writeFile(t, a, readFile(t, b))
			// A rowid range may use an index that starts with a.
			stmts = slices.DeleteFunc(stmts, func(s string) bool {
				_, err := goExplain(a, s)
				return strings.HasSuffix(errString(err), "could use one of its indexes") && regexp.MustCompile(`(KEY,|\(a).*\(a`).MatchString(strings.ReplaceAll(setup, "\n", ""))
			})
			// The opcodes depend on the schema only.
			script := cliPrelude
			for _, s := range stmts {
				script += "EXPLAIN " + s + ";\n"
			}
			var want [][]string
			for _, line := range splitLines(sqlitecli.Run(t, b, script)) {
				f := strings.Split(line, unitSep)
				if len(f) < 8 {
					continue
				}
				if f[0] == "0" {
					want = append(want, nil)
				}
				if k := len(want) - 1; k >= 0 && f[0] == strconv.Itoa(len(want[k])) {
					want[k] = append(want[k], explainOp(f[1], f[7]))
				}
			}
			for i, s := range stmts {
				got, err := goExplain(a, s)
				if err != nil || i >= len(want) || !slices.Equal(got, want[i]) {
					t.Errorf("EXPLAIN %s: %v\n got  %v\n want %v", s, err, got, want[min(i, len(want)-1)])
				}
			}
			wantErrs := sqlitecli.RunAll(t, b, cliPrelude+strings.Join(stmts, ";\n")+";\n")
			var errs []string
			conn := openConn(t, a)
			for _, s := range stmts {
				if err := conn.Exec(s); err != nil {
					errs = append(errs, err.Error())
				}
			}
			if !slices.Equal(errs, wantErrs) {
				t.Errorf("errors:\n got  %q\n want %q", errs, wantErrs)
			}
			compareFiles(t, "files", a, b)
			if t.Failed() {
				t.Logf("setup:\n%s\nstatements:\n%s;", setup, strings.Join(stmts, ";\n"))
			}
		})
	}
}

// TestIndexUnknownCollation: a statement that opens an index with a
// collation sqlite3 does not have fails, and one that does not open it runs.
func TestIndexUnknownCollation(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	b := sqlitecli.NewDB(t, ".dbconfig defensive off\nPRAGMA writable_schema=1; CREATE TABLE t(a, b, z); CREATE INDEX ta ON t(a COLLATE nocase);"+
		"INSERT INTO t VALUES(1, 2, 3); UPDATE sqlite_schema SET sql = replace(sql, 'nocase', 'nosuch');")
	a := filepath.Join(t.TempDir(), "go.db")
	writeFile(t, a, readFile(t, b))
	for _, s := range []string{"INSERT INTO t VALUES(1, 2, 3)", "UPDATE t SET a = 1", "UPDATE t SET b = 1", "DELETE FROM t WHERE z = 1", "DELETE FROM t"} {
		_, want := sqlitecli.RunErr(t, b, cliPrelude+s+";\n")
		if got := errString(goExec(a, s)); got != want {
			t.Errorf("%s: err = %q, want %q", s, got, want)
		}
		if string(readFile(t, a)) != string(readFile(t, b)) {
			t.Fatalf("%s: the files differ", s)
		}
	}
}

// TestIndexWritesSpill runs the statements of TestIndexWritesRandom in
// transactions and savepoints, with a page cache of 10 pages.
func TestIndexWritesSpill(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *ixFrom; seed < *ixFrom+*ixSeeds/2; seed++ {
		rnd := rand.New(rand.NewSource(int64(seed) + 1<<32))
		setup, stmts := indexScript(rnd)
		script := []string{"exec BEGIN", "exec SAVEPOINT a"}
		for _, s := range stmts {
			script = append(script, "exec "+s)
			if rnd.Intn(3) == 0 {
				script = append(script, []string{"exec SAVEPOINT a", "exec ROLLBACK TO a", "exec ROLLBACK TO a", "exec COMMIT", "exec BEGIN", "exec ROLLBACK", "exec RELEASE a"}[rnd.Intn(7)])
			}
		}
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			a := sqlitecli.NewDB(t, setup)
			script := slices.DeleteFunc(slices.Clone(script), func(s string) bool {
				_, err := goExplain(a, strings.TrimPrefix(s, "exec "))
				return strings.HasSuffix(errString(err), "could use one of its indexes")
			})
			runInterleaveIn(t, interleaveCase{t.Name(), setup, append(script, "exec COMMIT")}, 10)
		})
	}
}
