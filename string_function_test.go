package sqlite3utils_test

import (
	"fmt"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// stringSetup adds to scalarSetup: s has texts and blobs for the functions on
// them, and p has positions and lengths.
const stringSetup = scalarSetup + `
	CREATE TABLE s(v);
	INSERT INTO s VALUES (NULL), (''), (x''), ('a'), ('ab'), ('abcabca'), (' a b '), ('あいうあ'), ('い'), (x'e38182'), (x'82'), (x'6162'), (x'0061'), (12.5), (1212), (-9223372036854775808), (1e999), (-1e999), ('it''s'), ('''a\'),
		('4142'), ('4a 4B-4c'), ('4 1'), ('41 '), (' -'), ('-あ'), ('あ41あ'), ('4g'), ('\0041\u3042\+01F600\U0000d800\\'), ('\00'), ('a\'), ('\x'), ('\+00e9'), ('\Uffffffff'), ('\0000b'),
		(CAST(x'610062' AS TEXT)), (CAST(x'6100625c' AS TEXT)), (CAST(x'0061' AS TEXT)), (CAST(x'5c303034315c6100' AS TEXT)), (CAST(x'8182e381' AS TEXT)), (CAST(x'818141e3818261' AS TEXT)), (CAST(x'01091f205c27' AS TEXT)), (CAST(x'61270a' AS TEXT)), (CAST(x'7f5c' AS TEXT)), (CAST(x'ff80c0' AS TEXT)), (x'e3818261'), (CAST(x'1f' AS TEXT));
	CREATE TABLE p(i);
	INSERT INTO p VALUES (NULL), (0), (1), (2), (3), (-1), (-2), (-3), (-9), (9), (9223372036854775807), (-9223372036854775808), ('2'), (1.9);`

// TestStringFunctions compares the values of the functions on text and blobs.
// They are stored: the files show those the shell does not print.
func TestStringFunctions(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	// Each statement has its own table to fill, so that none grows s.
	setup := stringSetup
	var stmts []string
	add := func(f string, args ...any) {
		r := fmt.Sprintf("r%d", len(stmts))
		setup += "CREATE TABLE " + r + "(x);\n"
		stmts = append(stmts, "INSERT INTO "+r+" SELECT "+fmt.Sprintf(f, args...))
	}
	for _, f := range []string{"trim", "ltrim", "rtrim", "hex", "unhex", "unicode", "char", "concat", "quote", "unistr_quote"} {
		add("%s(v) FROM s", f)
		add("%s(v) FROM n", f)
	}
	add("unistr(v) FROM s WHERE rowid NOT IN (20, 30, 31, 32, 33, 39, 42, 44)")
	for _, f := range []string{"instr", "trim", "ltrim", "rtrim", "unhex", "concat", "concat_ws"} {
		add("%s(a.v, b.v) FROM s AS a, s AS b", f)
	}
	add("instr(a.v || b.v, b.v) FROM s AS a, s AS b")
	add("replace(a.v, b.v, c.v) FROM s AS a, s AS b, s AS c WHERE a.rowid < 20 AND b.rowid < 20 AND c.rowid IN (1, 2, 4, 5, 8, 12, 14)")
	add("replace(a.v, b.v, 'xyz') FROM s AS a, s AS b")
	for _, f := range []string{"substr", "substring"} {
		add("%s(v, i) FROM s, p", f)
		add("%s(v, a.i, b.i) FROM s, p AS a, p AS b", f)
	}
	for _, v := range []string{"0", "0x7f", "0x80", "0x7ff", "0x800", "0xd800", "0xffff", "0x10000", "0x10ffff", "0x110000", "-1", "'65'", "NULL"} {
		add("char(65, %[1]s, %[1]s)", v)
	}
	add("char()")
	add("zeroblob(i) FROM p WHERE i < 10")
	add("concat_ws(v, 1, NULL, '', x'61', 2.5) FROM s")
	add("unistr(unistr_quote(v)) FROM s WHERE rowid < 20")
	comparePlans(t, setup, append(stmts,
		"SELECT substr(b, 2), instr(b, 'b'), replace(b, 'a', e) FROM t WHERE substr(b, 1, 1) = 'a' ORDER BY hex(b)", "SELECT trim(b), count(*) FROM t GROUP BY trim(b) HAVING unicode(b) > 1", "SELECT substr('abc', 2, 1), substr('abc', a) FROM t", "SELECT id FROM t WHERE a = unicode(char(2)) AND b > concat('', 'A')",
		"SELECT hex(zeroblob(3) || 'a'), length(zeroblob(5)), zeroblob(2) = x'0000', typeof(zeroblob(0)), substr(zeroblob(4), 2), hex(zeroblob(2))", "SELECT length(hex(zeroblob(1000000)))", "SELECT length(zeroblob(100000000))",
		"INSERT INTO t(b, c, d) VALUES (zeroblob(5000), 1, zeroblob(3)), (hex(zeroblob(3000)), 2, zeroblob(9000))", "UPDATE t SET b = replace(b, 'a', 'bb'), d = zeroblob(id) WHERE id < 4", "DELETE FROM t WHERE instr(b, 'b')",
		"WITH RECURSIVE q(x) AS (SELECT 'a' UNION ALL SELECT concat(x, '-', x) FROM q WHERE length(x) < 50) SELECT x FROM q",
	))
}

// TestStringFunctionErrors compares the errors of the functions, and of values
// that are too long.
func TestStringFunctionErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, stringSetup)
	for _, s := range []string{
		`SELECT unistr('\00')`, `SELECT unistr('a\')`, `SELECT unistr('\x')`, `SELECT unistr('\+0041')`, `SELECT unistr('\u004g')`, `SELECT unistr('\U0000004')`, "SELECT unistr(v) FROM s", "INSERT INTO n SELECT unistr(v) FROM s",
		"SELECT zeroblob(1000000001)", "SELECT zeroblob(9223372036854775807)", "INSERT INTO n VALUES (zeroblob(1000000001))", "UPDATE t SET d = zeroblob(a * 1000000001)",
		"SELECT hex(zeroblob(500000000))", "SELECT quote(zeroblob(499999998))", "SELECT zeroblob(600000000) || zeroblob(600000000)", "SELECT replace(hex(zeroblob(100000)), '0', hex(zeroblob(3000)))", "INSERT INTO u VALUES (zeroblob(600000000), 1, zeroblob(600000000))",
		"SELECT substr(b) FROM t", "SELECT substr(b, 1, 2, 3) FROM t", "SELECT instr(b) FROM t", "SELECT trim(b, 1, 2) FROM t", "SELECT concat()", "SELECT concat_ws(1)", "SELECT replace(b, 1) FROM t", "SELECT zeroblob()", "SELECT unhex(1, 2, 3)", "SELECT quote(1, 2)",
	} {
		_, want := sqlitecli.RunErr(t, db, cliPrelude+"BEGIN; "+s+"; ROLLBACK;\n")
		if got := errString(goExec(db, s)); got != want || want == "" {
			t.Errorf("%s: err = %q, want %q", s, got, want)
		}
	}
}
