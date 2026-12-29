package sqlite3utils_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// writeCase is a sequence of statements run one at a time on a database
// made by setup (empty if ""), on sqlite3 and on this package.
type writeCase struct {
	name  string
	setup string
	stmts []string
}

// goExplain returns the opcodes of EXPLAIN sql on this package, or its error.
func goExplain(db, sql string) ([]string, error) {
	conn, err := sqlite.Open(db)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	st, err := conn.Prepare("EXPLAIN " + sql)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	var ops []string
	for {
		ok, err := st.Step()
		if err != nil {
			return nil, err
		}
		if !ok {
			return ops, nil
		}
		ops = append(ops, explainOp(string(st.Column(1).Bytes), string(st.Column(7).Bytes)))
	}
}

// explainOp is the opcode name, followed for OP_Transaction by its comment
// usesStmtJournal=N, so that the comparison of opcodes also compares
// whether the statement runs under a statement journal.
func explainOp(name, comment string) string {
	if name == "Transaction" && strings.HasPrefix(comment, "usesStmtJournal=") {
		return name + " " + comment
	}
	return name
}

// goExec runs sql on this package with a new connection.
func goExec(db, sql string) error {
	conn, err := sqlite.Open(db)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Exec(sql)
}

// cliExplain returns the opcodes of EXPLAIN sql on sqlite3, or its error.
func cliExplain(t *testing.T, db, sql string) ([]string, string) {
	t.Helper()
	out, msg := sqlitecli.RunErr(t, db, cliPrelude+"EXPLAIN "+sql+";\n")
	if msg != "" {
		return nil, msg
	}
	var ops []string
	for _, line := range splitLines(out) {
		f := strings.Split(line, unitSep)
		if len(f) >= 2 && f[0] == strconv.Itoa(len(ops)) {
			comment := ""
			if len(f) >= 8 {
				comment = f[7]
			}
			ops = append(ops, explainOp(f[1], comment))
		}
	}
	return ops, ""
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// runWriteCase runs the statements on both engines, checking each one's
// opcodes and error, then compares the files.
func runWriteCase(t *testing.T, c writeCase) {
	t.Helper()
	dir := t.TempDir()
	a, b := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
	if c.setup != "" {
		sqlitecli.Run(t, b, c.setup)
		data, err := os.ReadFile(b)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(a, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range c.stmts {
		wantOps, wantErr := cliExplain(t, b, s)
		gotOps, err := goExplain(a, s)
		if wantErr != "" {
			if errString(err) != wantErr {
				t.Errorf("%s: EXPLAIN %s: err = %v, want %q", c.name, s, err, wantErr)
			}
		} else if err != nil {
			t.Errorf("%s: EXPLAIN %s: %v", c.name, s, err)
		} else if !equalStrings(gotOps, wantOps) {
			t.Errorf("%s: EXPLAIN %s:\n got  %v\n want %v", c.name, s, gotOps, wantOps)
		}
		_, wantErr = sqlitecli.RunErr(t, b, cliPrelude+s+";\n")
		if got := errString(goExec(a, s)); got != wantErr {
			t.Errorf("%s: %s: err = %q, want %q", c.name, s, got, wantErr)
		}
	}
	compareFiles(t, c.name, a, b)
}

// compareFiles checks that sqlite3 finds the file this package wrote sound
// and the same as its own, byte for byte.
func compareFiles(t *testing.T, name, a, b string) {
	t.Helper()
	if _, err := os.Stat(a); os.IsNotExist(err) {
		if _, err := os.Stat(b); err == nil {
			t.Errorf("%s: no file written", name)
		}
		return
	}
	if out := sqlitecli.Run(t, a, "PRAGMA integrity_check;"); out != "ok\n" {
		t.Errorf("%s: integrity_check: %s", name, out)
	}
	dump := "SELECT type, name, tbl_name, rootpage, sql FROM sqlite_schema;\n"
	if ga, gb := sqlitecli.Run(t, a, dump), sqlitecli.Run(t, b, dump); ga != gb {
		t.Errorf("%s: sqlite_schema:\n got  %s\n want %s", name, ga, gb)
	}
	for _, table := range splitLines(sqlitecli.Run(t, b, "SELECT name FROM sqlite_schema WHERE type='table';")) {
		q := cliPrelude + "SELECT rowid, * FROM " + quoteIdent(table) + ";\n"
		if ra, rb := sqlitecli.Run(t, a, q), sqlitecli.Run(t, b, q); ra != rb {
			t.Errorf("%s: rows of %s:\n got  %q\n want %q", name, table, ra, rb)
		}
	}
	da, err := os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	db, err := os.ReadFile(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(da) >= 100 && len(db) >= 100 && !bytes.Equal(da[:100], db[:100]) {
		t.Errorf("%s: header:\n got  % x\n want % x", name, da[:100], db[:100])
	}
	if !bytes.Equal(da, db) {
		pageSize := 4096
		if len(db) >= 18 {
			if pageSize = int(db[16])<<8 | int(db[17]); pageSize == 1 {
				pageSize = 65536
			}
		}
		for i := range min(len(da), len(db)) {
			if da[i] != db[i] {
				t.Errorf("%s: files differ (sizes %d, %d), first at byte %d (page %d, offset %d)",
					name, len(da), len(db), i, i/pageSize+1, i%pageSize)
				return
			}
		}
		t.Errorf("%s: files differ in size: %d, %d", name, len(da), len(db))
	}
}

const tSchema = "CREATE TABLE t(a INTEGER PRIMARY KEY, b TEXT NOT NULL DEFAULT 'z', c REAL)"
const uSchema = "CREATE TABLE u(x, y DEFAULT (1+2), z TEXT)"

func TestCreateInsert(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	cases := []writeCase{
		{name: "create", stmts: []string{tSchema, uSchema,
			"CREATE TABLE IF NOT EXISTS t(q)", "CREATE TABLE t(q)", "CREATE TABLE T(q)",
			"CREATE TABLE main.v(a, b)", "CREATE TABLE nosuch.w(a)", "CREATE TABLE sqlite_w(a)",
			`CREATE TABLE "odd name"("a b" int, [c], ` + "`d`" + ` text)`,
			"CREATE TABLE w(a, A)", "CREATE TABLE w(a PRIMARY KEY, b PRIMARY KEY)",
			"CREATE TABLE w(a int, b varchar(10) DEFAULT 'x' COLLATE nocase NOT NULL, c DEFAULT -1, d DEFAULT +2.5, e DEFAULT true, f DEFAULT x'00ff', g DEFAULT NULL, h DEFAULT CURRENT_TIMESTAMP)",
			"CREATE TABLE w2(a DEFAULT (b))",
			"CREATE TABLE w4(a INTEGER, PRIMARY KEY(a))",
			"CREATE TABLE w5(a REFERENCES t(a) ON DELETE CASCADE, FOREIGN KEY(a) REFERENCES u)",
			"CREATE TABLE w6(a) foo",
		}},
		{name: "insert", setup: tSchema + ";" + uSchema, stmts: []string{
			"INSERT INTO t VALUES(1, 'x', 2.5)",
			"INSERT INTO t VALUES(1, 'y', 3)",
			"INSERT INTO t VALUES(NULL, 'x', 3)",
			"INSERT INTO t(b, c) VALUES('p', 1), ('q', 2)",
			"INSERT INTO t VALUES(10, 'p', 1), (11, 'q', 2)",
			"INSERT INTO t VALUES(12, 'p', 1), (12, 'q', 2)",
			"INSERT INTO t(c) VALUES(7)",
			"INSERT INTO t DEFAULT VALUES",
			"INSERT INTO t(b) VALUES(NULL)",
			"INSERT INTO t(rowid, b) VALUES(20, 'k')",
			"INSERT INTO t(a, b) VALUES('21', 'k')",
			"INSERT INTO t(a, b) VALUES('x', 'k')",
			"INSERT INTO t(a, b) VALUES(2.0, 'k')",
			"INSERT INTO t(a, b) VALUES(2.5, 'k')",
			// The cursors of IN lists: after the table for one row, before
			// it for several.
			"INSERT INTO t VALUES(30, 'p' IN ('p', 'q', 'r'), 3 NOT IN (1, 2, NULL))",
			"INSERT INTO t VALUES(31, 'p' IN ('p', 'q', 'r'), 1), (32, 'z' IN ('p', 'q', 'r'), 4 IN (4, 5, 6))",
			"CREATE TABLE di(a, b DEFAULT (1 IN (1, 2, 3)), c DEFAULT (2 NOT IN (1, 3)))",
			"INSERT INTO di(a) VALUES(1), (2)",
			"INSERT INTO di(a) VALUES(3)",
			"INSERT INTO di(a) VALUES(4)",
			"INSERT INTO u VALUES(1, 2, 3)",
			"INSERT INTO u(z, x) VALUES(4, 5)",
			"INSERT INTO u(x) VALUES(-1)",
			"INSERT INTO u(rowid, z) VALUES(30, 'a'), (31, 'b')",
			"INSERT INTO u(oid, z) VALUES(30, 'a')",
			"INSERT INTO u SELECT a, b, c FROM t",
			"INSERT INTO u(z) SELECT 1 FROM t WHERE a > 2",
			"INSERT INTO u(z, x) SELECT b, a FROM t WHERE a < 3",
			"INSERT INTO t(c, b) SELECT x, z FROM u WHERE z IS NOT NULL AND rowid < 5",
			"INSERT INTO t(b, c) VALUES(1, glob('a', 'b')), (2, like('a', 'A'))",
			"INSERT INTO main.t(b) VALUES('m')",
			"INSERT INTO u VALUES(1, 2, 3), (4, 5, CAST(6 AS TEXT)), (7, 8, 9)",
			"INSERT INTO nosuch VALUES(1)",
			"INSERT INTO nosuch.t VALUES(1)",
			"INSERT INTO t VALUES(1, 2)",
			"INSERT INTO t(a, b) VALUES(1)",
			"INSERT INTO t(q) VALUES(1)",
			"INSERT INTO t VALUES(1, 2, 3), (4, 5)",
			"INSERT INTO t(a, a, b) VALUES(40, 41, 'd')",
			"INSERT INTO sqlite_master VALUES(1, 2, 3, 4, 5)",
			"INSERT INTO t VALUES(zz, 1, 2)",
			"INSERT INTO temp.sqlite_master VALUES(1, 2, 3, 4, 5)",
			"INSERT INTO sqlite_temp_master VALUES(1, 2, 3, 4, 5)",
			"INSERT INTO TEMP.Sqlite_Temp_Schema VALUES(1, 2, 3, 4, 5)",
			"INSERT INTO main.sqlite_temp_master VALUES(1)",
			"INSERT INTO temp.u VALUES(1, 2, 3)",
			"INSERT INTO nosuch VALUES(1, 2), (zz, 2)",
			"INSERT INTO t(q) VALUES(1, 2), (zz, 2)",
			"INSERT INTO t SELECT nosuch FROM t",
			"INSERT INTO \u212A VALUES(1)",
			"CREATE TABLE k(k, \u212A)",
			"INSERT INTO k(\u212A, k) VALUES(1, 2)",
			"INSERT INTO k(\u212A) VALUES(1), (2)",
			"\u017FELECT 1",
			"CREATE TABLE w(a INTEGER, PRIMARY KEY(a DESC))",
			"INSERT INTO w VALUES(5)",
			"CREATE TABLE ti(a \u0131ntext)",
			"INSERT INTO ti VALUES(5)",
			"INSERT INTO t VALUES(b, 1, 2), (1, 2, 3)",
			"INSERT INTO t SELECT 1 FROM t",
			"SELECT 'a' = 'A' COLLATE noca\u017Fe",
			"INSERT INTO u(x, y) SELECT a, b FROM t WHERE a < 3",
			"INSERT INTO t(a, b) SELECT rowid + 100, z FROM u WHERE z IS NOT NULL",
			"INSERT INTO u(x, y, z) VALUES(1, 2, 3), (4, 5, 6)",
			"INSERT INTO t(a, b, c) VALUES(200, 2, 3), (201, 5, 6)",
			"INSERT INTO u(x, y) VALUES(1, 2), (4, 5)",
			"INSERT INTO u(y, x) VALUES(1, 2), (4, 5)",
		}},
		{name: "values", setup: "CREATE TABLE v(i INTEGER, r REAL, n NUMERIC, x TEXT, b BLOB, a)", stmts: []string{
			"INSERT INTO v VALUES(1, 1, 1, 1, 1, 1)",
			"INSERT INTO v VALUES('12', '12', '12', '12', '12', '12')",
			"INSERT INTO v VALUES('1.5', '1.5', '1.5', '1.5', '1.5', '1.5')",
			"INSERT INTO v VALUES(' 3', ' 3 ', '3e2', 'abc', x'00ff', -0.0)",
			"INSERT INTO v VALUES(1e20, 9007199254740993, 1.0, 2.0, 2.5, 9223372036854775807)",
			"INSERT INTO v VALUES(-9223372036854775808, 4611686018427387904, '9223372036854775808', 'héllo', '', NULL)",
			"INSERT INTO v VALUES(127, 128, 32767, 32768, 8388607, 8388608)",
			"INSERT INTO v VALUES(2147483647, 2147483648, 140737488355327, 140737488355328, -1, 0)",
			"INSERT INTO v VALUES(1.0, 0.5, '0x10', 'NaN', -1e308, 1e-320)",
			"INSERT INTO v VALUES(1 + 2, 1 / 2, 'a' || 'b', 3 % 2, NOT 0, -(5))",
		}},
		{name: "defaults", setup: "CREATE TABLE d(k, a DEFAULT -1, b DEFAULT +2.5, c DEFAULT true, e DEFAULT x'00ff', f DEFAULT NULL, " +
			"g DEFAULT (like('a', 'b')), h DEFAULT 9223372036854775807, i DEFAULT -9223372036854775808, j DEFAULT 's', l DEFAULT (-(1)), m DEFAULT false, n INTEGER DEFAULT '1.0')", stmts: []string{
			"INSERT INTO d DEFAULT VALUES",
			"INSERT INTO d(k) VALUES(1)",
			"INSERT INTO d(g, k) VALUES(2, 3)",
		}},
		{name: "freeblocks", setup: "CREATE TABLE f(a, b); " +
			"INSERT INTO f VALUES(1, 'aaaa'), (2, 'bbbbbbbbbbbb'), (3, 'c'), (4, 'dddddddddddddddddddd'), (5, 'e');" +
			"DELETE FROM f WHERE a IN (2, 4);", stmts: []string{
			"INSERT INTO f VALUES(6, 'ff')", "INSERT INTO f VALUES(8, 'h')",
			"INSERT INTO f VALUES(7, 'ggggggggggggggg')",
			"INSERT INTO f(rowid, a) VALUES(2, 'x')",
			"INSERT INTO f(rowid, a, b) VALUES(9, 'longer than before', 'yes')",
		}},
		{name: "multi-level", setup: "CREATE TABLE m(a, b);" +
			"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 400) " +
			"INSERT INTO m SELECT i, printf('%.*c', 60, 'x') FROM c;" +
			"DELETE FROM m WHERE rowid > 395 OR rowid BETWEEN 100 AND 104;", stmts: []string{
			"INSERT INTO m VALUES(1, 'end')",
			"INSERT INTO m(rowid, a) VALUES(101, 'middle')",
			"INSERT INTO m(rowid, a) VALUES(50, 'taken')",
			"INSERT INTO m(a) SELECT a FROM t2",
		}},
		{name: "existing file", setup: "PRAGMA page_size=1024; CREATE TABLE e(a); INSERT INTO e VALUES(1);", stmts: []string{
			"INSERT INTO e VALUES(2)", tSchema, "INSERT INTO t(b) VALUES('x')",
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runWriteCase(t, c)
		})
	}
}

// TestExecSequence runs a sequence as one Exec on one connection, so each
// statement must see the schema the previous one changed.
func TestExecSequence(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	sql := tSchema + "; INSERT INTO t(b) VALUES('a'); " + uSchema +
		"; INSERT INTO u SELECT * FROM t WHERE a < 0; INSERT INTO u(x) VALUES(1), (2);"
	dir := t.TempDir()
	a, b := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
	if err := goExec(a, sql); err != nil {
		t.Fatal(err)
	}
	sqlitecli.Run(t, b, sql)
	compareFiles(t, "exec", a, b)

	// A failing statement stops Exec; the ones before it keep their effect.
	err := goExec(a, "INSERT INTO u(x) VALUES(3); INSERT INTO t VALUES(1, 'dup', 0); INSERT INTO u(x) VALUES(4)")
	_, msg := sqlitecli.RunErr(t, b, "INSERT INTO u(x) VALUES(3); INSERT INTO t VALUES(1, 'dup', 0); INSERT INTO u(x) VALUES(4);")
	if errString(err) != msg {
		t.Errorf("err = %v, want %q", err, msg)
	}
	compareFiles(t, "exec error", a, b)
}

// TestWriteUnsupported checks that what this package does not do yet is
// refused with an unsupported: error and leaves the file as it was.
func TestWriteUnsupported(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := tSchema + ";" + uSchema + ";" +
		"CREATE TABLE ix(a UNIQUE); CREATE TABLE ck(a CHECK(a > 0)); CREATE TABLE ai(a INTEGER PRIMARY KEY AUTOINCREMENT);" +
		"CREATE TABLE st(a INT) STRICT; CREATE TABLE fn(a, b DEFAULT (random())); CREATE TABLE tr(a);" +
		"CREATE TRIGGER trg AFTER INSERT ON tr BEGIN SELECT 1; END; CREATE VIEW vw AS SELECT 1;" +
		"CREATE TABLE big(a); INSERT INTO big VALUES(zeroblob(3000)); CREATE TABLE ts(a, b DEFAULT CURRENT_TIMESTAMP);"
	db := sqlitecli.NewDB(t, setup)
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		"INSERT INTO ix VALUES(1)",
		"INSERT INTO ck VALUES(1)",
		"INSERT INTO ai VALUES(1)",
		"INSERT INTO st VALUES(1)",
		"INSERT INTO fn(a) VALUES(1)",
		"INSERT INTO tr VALUES(1)",
		"INSERT INTO ts(a) VALUES(1)",
		"INSERT INTO t SELECT * FROM t",
		"INSERT INTO u SELECT x, y, z FROM u",
		"INSERT INTO u VALUES(1, 2, 3), (4, 5, abs(1))",
		"INSERT INTO u VALUES(1, 2, CAST(3 AS TEXT)), (4, 5, 6)",
		"CREATE TABLE w(a INTEGER PRIMARY KEY DESC)",
		"CREATE TABLE w(a, b, PRIMARY KEY(a))",
		"CREATE TABLE w(a PRIMARY KEY, b)",
		"REPLACE INTO u VALUES(1, 2, 3)",
		"INSERT OR IGNORE INTO u VALUES(1, 2, 3)",
		"INSERT INTO u VALUES(1, 2, 3) RETURNING x",
		"CREATE TABLE w(a UNIQUE)",
		"CREATE TABLE w(a) WITHOUT ROWID",
		"CREATE TABLE w(a) STRICT",
		"CREATE TABLE w(a CHECK(a))",
		"CREATE TEMP TABLE w(a)",
		"CREATE TABLE w AS SELECT 1",
		"CREATE INDEX i ON u(x)",
		"CREATE VIEW v2 AS SELECT 1",
	} {
		err := goExec(db, s)
		if err == nil || !strings.HasPrefix(err.Error(), "unsupported:") {
			t.Errorf("%s: err = %v, want unsupported:", s, err)
		}
		after, rerr := os.ReadFile(db)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if !bytes.Equal(before, after) {
			t.Fatalf("%s: the file changed", s)
		}
	}
}

// TestWriteRefused checks the files this package will not write to: one
// with a journal beside it (one that is not hot, as journal_mode=PERSIST
// leaves), a WAL database, an autovacuum database and a file it cannot
// write. The file must not change.
func TestWriteRefused(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	cases := []struct {
		name, setup, want string
		prepare           func(db string)
	}{
		{"journal", "CREATE TABLE t(a);", "unsupported: writing while ", func(db string) {
			if err := os.WriteFile(db+"-journal", []byte("\x00"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"wal", "PRAGMA journal_mode=wal; CREATE TABLE t(a);", "unsupported: writing to a WAL database", nil},
		{"autovacuum", "PRAGMA auto_vacuum=full; CREATE TABLE t(a);", "unsupported: writing to an autovacuum database", nil},
		{"utf-16", "PRAGMA encoding='UTF-16le'; CREATE TABLE t(a);", "unsupported: text encoding 2", nil},
		{"read-only", "CREATE TABLE t(a);", "attempt to write a readonly database", func(db string) {
			if err := os.Chmod(db, 0o444); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		db := sqlitecli.NewDB(t, c.setup)
		if c.prepare != nil {
			c.prepare(db)
		}
		before, err := os.ReadFile(db)
		if err != nil {
			t.Fatal(err)
		}
		err = goExec(db, "INSERT INTO t VALUES(1)")
		if err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
		after, _ := os.ReadFile(db)
		if !bytes.Equal(before, after) {
			t.Errorf("%s: the file changed", c.name)
		}
	}
}

// TestConnAfterError keeps one connection through failing statements: a
// failure must leave the pages, the page count and the schema as they were,
// so the statements after it write what sqlite3 writes without the failures.
func TestConnAfterError(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	long := strings.Repeat("x", 900)
	var setup []string
	for i := 1; i <= 4; i++ {
		setup = append(setup, "CREATE TABLE a"+strconv.Itoa(i)+"(x DEFAULT '"+long+"')")
	}
	steps := []struct {
		sql  string
		fail bool
	}{
		{tSchema, false},
		{"INSERT INTO t VALUES(50, 'a', 1), (50, 'b', 2)", true},
		{"INSERT INTO t(b) VALUES('n')", false},
		// Page 1 splits.
		{"CREATE TABLE a5(x DEFAULT '" + long + "')", false},
		// The constraint fails after rows have split pages and filled
		// overflow pages.
		{"INSERT INTO t VALUES" + strings.Repeat("(NULL, '"+long+long+"', 1), ", 20) + "(1, 'dup', 2)", true},
		{"INSERT INTO a1 DEFAULT VALUES", false},
		{"INSERT INTO t(a, b) VALUES(50, 'c')", false},
		{"  -- trailing comment\n", false},
	}
	dir := t.TempDir()
	a, b := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
	sqlitecli.Run(t, a, strings.Join(setup, ";\n")+";\n")
	sqlitecli.Run(t, b, strings.Join(setup, ";\n")+";\n")
	conn, err := sqlite.Open(a)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, s := range steps {
		err := conn.Exec(s.sql)
		if s.fail {
			if err == nil {
				t.Fatalf("%s: no error", s.sql)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", s.sql, err)
		}
		sqlitecli.Run(t, b, s.sql+";\n")
	}
	compareFiles(t, "after errors", a, b)
}

// TestStaleSchema covers statements prepared before another changed the
// schema (sqlite3 recompiles them: SQLITE_SCHEMA), and a file another
// connection wrote while this one was open.
func TestStaleSchema(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	dir := t.TempDir()
	a := filepath.Join(dir, "go.db")
	conn, err := sqlite.Open(a)
	if err != nil {
		t.Fatal(err)
	}
	s1, err := conn.Prepare("CREATE TABLE a(x)")
	if err != nil {
		t.Fatal(err)
	}
	s2, err := conn.Prepare("CREATE TABLE a(y)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s1.Step(); err != nil {
		t.Fatal(err)
	}
	s1.Close()
	if _, err := s2.Step(); errString(err) != "table a already exists" {
		t.Errorf("second CREATE: err = %v", err)
	}
	// Stepped again, it is reset and compiled again, and fails the same way
	// (sqlite3_step's automatic reset, then sqlite3Reprepare).
	if _, err := s2.Step(); errString(err) != "table a already exists" {
		t.Errorf("second CREATE, stepped again: err = %v", err)
	}
	s2.Close()

	// Another connection (sqlite3) writes; this one goes on.
	b := filepath.Join(dir, "sqlite.db")
	sqlitecli.Run(t, b, "CREATE TABLE a(x);")
	sqlitecli.Run(t, a, "CREATE TABLE u(b); INSERT INTO u VALUES('from sqlite');")
	sqlitecli.Run(t, b, "CREATE TABLE u(b); INSERT INTO u VALUES('from sqlite');")
	for _, s := range []string{"CREATE TABLE v(c)", "INSERT INTO v VALUES('from go')", "INSERT INTO u VALUES(1)"} {
		if err := conn.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		sqlitecli.Run(t, b, s+";")
	}
	conn.Close()
	compareFiles(t, "other writer", a, b)
}

// TestHeaderPageCount: the page count comes from the header when it is
// current, not from the file size (a file with a trailing page).
func TestHeaderPageCount(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	dir := t.TempDir()
	a, b := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
	sqlitecli.Run(t, b, "CREATE TABLE t(a);")
	data, _ := os.ReadFile(b)
	data = append(data, make([]byte, 4096)...)
	for _, p := range []string{a, b} {
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := goExec(a, "CREATE TABLE u(a)"); err != nil {
		t.Fatal(err)
	}
	sqlitecli.Run(t, b, "CREATE TABLE u(a);")
	compareFiles(t, "trailing page", a, b)
}
