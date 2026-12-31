package sqlite3utils_test

import (
	"flag"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// indexRows is a table t of n rows: b has every storage class, c texts that
// differ in case and spaces, d long texts, and r REAL values stored as
// integers. Column e was added after the rows.
func indexRows(n int) string {
	return "CREATE TABLE t(a INTEGER PRIMARY KEY, b, c TEXT, d COLLATE nocase, r REAL, u);" +
		fmt.Sprintf("WITH RECURSIVE s(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM s WHERE i < %d) INSERT INTO t ", n) +
		"SELECT i, CASE i%5 WHEN 0 THEN NULL WHEN 1 THEN i%7 WHEN 2 THEN i%11 + 0.5 WHEN 3 THEN 'x' || i%13 ELSE x'00ff' END," +
		" substr('abABa  b', i%7, 2), printf('%0*d', i*37%400, i%50), i*7919%1000, i*7919%100003 FROM s;" +
		"ALTER TABLE t ADD COLUMN e; CREATE INDEX ti ON t(c);"
}

// TestCreateIndex makes indexes of tables with rows and writes to them.
func TestCreateIndex(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	stmts := []string{
		"CREATE INDEX i1 ON t(b)", "CREATE INDEX main . \"i 2\" /*x*/ ON t(c DESC, b) /* the end */", "CREATE INDEX IF NOT EXISTS [i'3] ON \"t\"('d', a)  ", "CREATE INDEX i4 ON t(r, r DESC)", "CREATE INDEX \"it's\" ON t(d)",
		"CREATE INDEX i5 ON t(a DESC)", "CREATE INDEX i6 ON t(e)", "CREATE INDEX i7 ON t(((d)) COLLATE binary, c COLLATE RTRIM)", "CREATE INDEX i8 ON t(e COLLATE nocase, d, b, c, a, r)",
		"CREATE UNIQUE INDEX u1 ON t(u)", "CREATE UNIQUE INDEX u2 ON t(b)", "CREATE UNIQUE INDEX u3 ON t(c, d)", "CREATE UNIQUE INDEX u4 ON t(e, c)", "CREATE UNIQUE INDEX u5 ON t(a)", "CREATE UNIQUE INDEX u6 ON t(d COLLATE binary DESC, a)",
		"CREATE INDEX IF NOT EXISTS ti ON t(zz)", "CREATE INDEX tr ON empty(a)", "CREATE INDEX it ON tt(a)", "CREATE UNIQUE INDEX eu ON empty(a, b)", "INSERT INTO empty VALUES(1, 2), (1, 3)", "INSERT INTO empty VALUES(1, 2)",
		// The plans use the new indexes.
		"SELECT a FROM t WHERE u = 5", "SELECT a FROM t WHERE b = 3 ORDER BY a", "SELECT max(r) FROM t", "SELECT * FROM t WHERE d > '3' ORDER BY d",
		"INSERT INTO t(a, u) VALUES(-1, -1)", "INSERT INTO t(u) VALUES(-1)", "UPDATE t SET b = c, d = 'q' WHERE a%9 = 0", "DELETE FROM t WHERE a%4 = 1", "CREATE INDEX i9 ON t(d, u)",
	}
	mistakes := []string{
		"CREATE INDEX nosuch.i ON t(a)", "CREATE INDEX \"no such\".i ON t(a)", "CREATE INDEX temp.i ON t(a)", "CREATE INDEX temp.i ON nosuch(a)", "CREATE INDEX temp.i ON sqlite_master(name)", "CREATE INDEX temp.i ON sqlite_temp_schema(name)",
		"CREATE INDEX i ON sqlite_temp_master(name)", "CREATE INDEX main.i ON sqlite_temp_master(name)", "CREATE INDEX i ON sqlite_master(name)", "CREATE INDEX i ON SQLITE_SCHEMA(name)", "CREATE INDEX sqlite_i ON sqlite_master(name)",
		"CREATE INDEX i ON v(a)", "CREATE INDEX sqlite_i ON v(a)", "CREATE INDEX i ON nosuch(a)", "CREATE INDEX sqlite_i ON t(b)", "CREATE INDEX IF NOT EXISTS ti ON nosuch(a)",
		"CREATE INDEX ti ON t(zz)", "CREATE INDEX TI ON empty(a)", "CREATE INDEX t ON t(b)", "CREATE INDEX v ON t(b)", "CREATE INDEX IF NOT EXISTS t ON t(b)",
		"CREATE INDEX i ON t(zz)", "CREATE INDEX i ON t(\"zz\")", "CREATE INDEX i ON t(rowid)", "CREATE INDEX i ON t(t.a)", "CREATE INDEX i ON t(a COLLATE nosuch, zz)", "CREATE INDEX i ON t(zz, a COLLATE nosuch)", "CREATE INDEX i ON t(zz COLLATE nosuch)", "CREATE INDEX i ON odd(a)", "CREATE INDEX i ON odd(b, a, zz)", "CREATE INDEX i ON odd(zz, a)", "CREATE INDEX i ON vt(a)", "CREATE INDEX sqlite_i ON vt(a)",
		"CREATE INDEX i ON nosuch(a, b DESC NULLS LAST, c NULLS FIRST)", "CREATE INDEX i ON t(a NULLS FIRST)", "CREATE INDEX i ON w(b) WHERE rowid", "CREATE UNIQUE INDEX \"it's\" ON t(zz)",
		"CREATE INDEX i ON t(yy) WHERE zz", "CREATE INDEX i ON t(random())", "CREATE INDEX i ON t(a) WHERE random()", "CREATE INDEX i ON t(count(a))", "CREATE INDEX i ON w(zz)", "CREATE INDEX i ON w(rowid)",
		"CREATE INDEX i ON t(a) 5", "CREATE INDEX i ON nosuch() ", "CREATE INDEX i ON main.t(a)", "CREATE TEMP INDEX i ON t(a)", "CREATE UNIQUE i ON t(a)", "CREATE UNIQUE", "CREATE INDEX i ON t(a) WHERE", "CREATE INDEX i ON t", "CREATE INDEX IF EXISTS i ON t(a)",
		"CREATE INDEX i ON empty(" + strings.Repeat("a, ", 2000) + "zz)", "CREATE INDEX i ON empty(" + strings.Repeat("a, ", 1999) + "zz)",
	}
	// Where the parser's stack ends.
	for n := 2485; n < 2490; n++ {
		x := strings.Repeat("(", n) + "a" + strings.Repeat(")", n)
		mistakes = append(mistakes, "CREATE INDEX i ON t(zz, "+x+")", "CREATE INDEX i ON t("+x+", zz)", "CREATE INDEX i ON t(zz) WHERE "+x)
	}
	more := "CREATE TABLE empty(a, b); CREATE TABLE tt(a); CREATE VIEW v AS SELECT 1 AS a; CREATE TABLE w(a PRIMARY KEY, b) WITHOUT ROWID; CREATE TRIGGER tr AFTER DELETE ON tt BEGIN SELECT 1; END;" +
		"\n.dbconfig defensive off\nPRAGMA writable_schema = 1; CREATE TABLE odd(a, b); UPDATE sqlite_schema SET sql = 'CREATE TABLE odd(a COLLATE nosuch, b)' WHERE name = 'odd'; INSERT INTO sqlite_schema VALUES('table', 'vt', 'vt', 0, 'CREATE VIRTUAL TABLE vt USING nosuch(a)'); PRAGMA writable_schema = 0;"
	noRefusal := func(s, err, want string) { t.Errorf("%.200s: %s", s, err) }
	for name, setup := range map[string]string{
		"large pages": indexRows(3000), "small pages": "PRAGMA page_size = 512; " + indexRows(1500), "few rows": indexRows(9),
		"free pages": "PRAGMA page_size = 1024; CREATE TABLE x(a); INSERT INTO x VALUES(zeroblob(300000)); " + indexRows(700) + "DROP TABLE x;",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			compareWrites(t, setup+more, stmts, noRefusal)
		})
	}
	setup := indexRows(9) + more
	compareWrites(t, setup, mistakes, noRefusal)
	db := sqlitecli.NewDB(t, setup)
	for _, s := range mistakes {
		if err := goExec(db, s); err == nil {
			t.Errorf("%.200s: no error", s)
		}
	}
	// Without a ";", the text goes on to the end.
	if err := goExec(db, "CREATE INDEX end1 ON t(a) -- x  "); err != nil {
		t.Error(err)
	}
	if _, rows, err := queryConn(openConn(t, db), "SELECT count(*) FROM sqlite_schema WHERE name = 'end1' AND sql = 'CREATE INDEX end1 ON t(a) -- x  '"); err != nil || len(rows) != 1 || rows[0] != "integer|1" {
		t.Errorf("the text of an index: %q %v", rows, err)
	}
	for _, c := range []struct{ sql, want string }{
		{"CREATE INDEX i ON t(a + 1)", "expressions"}, {"CREATE INDEX i ON t(a) WHERE b", "WHERE"}, {"CREATE INDEX i ON w(b)", "WITHOUT ROWID"},
	} {
		expectRefused(t, db, c.sql, c.want)
	}
}

var (
	indexFrom  = flag.Int("indexfrom", 0, "first seed of TestCreateIndexRandom")
	indexSeeds = flag.Int("indexseeds", 8, "number of seeds of TestCreateIndexRandom")
)

// TestCreateIndexRandom makes random indexes of tables of random rows, between
// other writes.
func TestCreateIndexRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *indexFrom; seed < *indexFrom+*indexSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewSource(int64(seed)))
			pick := func(s ...string) string { return s[r.Intn(len(s))] }
			value := func() string {
				return pick("NULL", "abs(random()%5)", fmt.Sprint(r.Intn(1000)), "i", "i", "-i", "i%7", "i/3", "i*0.25", "i*7919%1009", "'k' || i%20", "printf('%0*d', i*31%"+pick("90", "700", "3000")+", i%30)", "zeroblob(i%300)", "9e99*i")
			}
			// random() would differ between the two.
			value2 := func() string { return strings.ReplaceAll(value(), "abs(random()%5)", "i%5") }
			setup := fmt.Sprintf("PRAGMA page_size = %s; CREATE TABLE t(a INTEGER PRIMARY KEY, b %s, c %s, d);", pick("512", "1024", "4096", "65536"), pick("", "TEXT", "REAL", "INT"), pick("", "COLLATE nocase", "TEXT COLLATE rtrim"))
			rows := func(from int) string {
				return fmt.Sprintf("INSERT INTO t SELECT i, %s, %s, %s FROM (SELECT a + %d AS i FROM n WHERE a <= %d)", value2(), value2(), value2(), from, r.Intn(1+r.Intn(1200)))
			}
			setup += "CREATE TABLE n(a INTEGER PRIMARY KEY); WITH RECURSIVE s(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM s WHERE i < 1200) INSERT INTO n SELECT i FROM s;" + rows(0) + ";"
			var stmts []string
			for i := range 8 {
				var cols []string
				for range 1 + r.Intn(3) {
					cols = append(cols, pick("a", "b", "b", "c", "c", "d", "d")+pick("", "", "", " COLLATE nocase", " COLLATE binary", " COLLATE rtrim")+pick("", "", " DESC", " ASC"))
				}
				stmts = append(stmts, fmt.Sprintf("CREATE %sINDEX i%d ON t(%s)", pick("", "", "UNIQUE "), i, strings.Join(cols, ", ")))
				switch r.Intn(4) {
				case 0:
					stmts = append(stmts, fmt.Sprintf("DELETE FROM t WHERE a%%%d = 0", 2+r.Intn(9)))
				case 1:
					stmts = append(stmts, fmt.Sprintf("UPDATE t SET %s = %d WHERE a%%%d = 0", pick("b", "c", "d"), r.Intn(99), 2+r.Intn(90)))
				}
			}
			compareWrites(t, setup, stmts, func(s, err, want string) { t.Errorf("%s: %s", s, err) })
		})
	}
}
