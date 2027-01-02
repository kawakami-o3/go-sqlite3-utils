package parse

import (
	"slices"
	"testing"
)

func TestParseCreateTrigger(t *testing.T) {
	for _, c := range []struct {
		sql, op string
		cols    []string
	}{
		{"CREATE TRIGGER x AFTER INSERT ON t BEGIN SELECT 1; END", "INSERT", nil},
		{"CREATE TRIGGER x DELETE ON t BEGIN SELECT 1; END", "DELETE", nil},
		{"create temp trigger if not exists main.x instead   of update on \"t\" begin select 1; end", "UPDATE", nil},
		{"CREATE TEMPORARY TRIGGER x BEFORE UPDATE OF a, \"B c\" ON t BEGIN SELECT 1; END", "UPDATE", []string{"a", "B c"}},
		{"CREATE TRIGGER x INSTEAD OF UPDATE OF zz ON v BEGIN SELECT 1; END", "UPDATE", []string{"zz"}},
	} {
		ct, err := ParseCreateTrigger(c.sql)
		if err != nil || ct.BodyErr != nil {
			t.Errorf("%s: %v", c.sql, err)
		} else if ct.Op != c.op || !slices.Equal(ct.Columns, c.cols) {
			t.Errorf("%s: %q %q, want %q %q", c.sql, ct.Op, ct.Columns, c.op, c.cols)
		}
	}
	for _, sql := range []string{"CREATE TRIGGER x AFTER ON t", "CREATE TRIGGER x INSTEAD UPDATE ON t", "CREATE TRIGGER x UPDATE OF ON t", "CREATE TABLE t(a)"} {
		if _, err := ParseCreateTrigger(sql); err == nil {
			t.Errorf("%s: no error", sql)
		}
	}
}

func TestCreateTableUnknownOptionErrors(t *testing.T) {
	cases := []struct {
		sql, want string
	}{
		// Last option unknown: sqlite3EndTable runs at the same token and replaces it.
		{"CREATE TABLE x(a) WITHOUT ROWID, TEXT", "PRIMARY KEY missing on table x"},
		{"CREATE TABLE x(a) WITHOUT ROWID, WITHOUT FOO", "PRIMARY KEY missing on table x"},
		{"CREATE TABLE x(a foo) STRICT, TEXT", `unknown datatype for x.a: "foo"`},
		{"CREATE TABLE x(a INTEGER PRIMARY KEY AUTOINCREMENT) WITHOUT ROWID, TEXT", "AUTOINCREMENT not allowed on WITHOUT ROWID tables"},
		{"CREATE TABLE x(a) STRICT, TEXT", "missing datatype for x.a"},
		{"CREATE TABLE x(a) WITHOUT ROWID, STRICT, TEXT", "missing datatype for x.a"},
		{"CREATE TABLE x(a INT) STRICT, WITHOUT ROWID, TEXT", "PRIMARY KEY missing on table x"},
		{"CREATE TABLE x(a, CHECK (zz)) TEXT", "no such column: zz"},
		{"CREATE TABLE x(a, b AS (x.a)) TEXT", `the "." operator prohibited in generated columns`},
		{"CREATE TABLE x(a INT GENERATED ALWAYS AS (1)) TEXT", "must have at least one non-generated column"},
		// Unknown option alone does not enable STRICT or WITHOUT ROWID.
		{"CREATE TABLE x(a) TEXT", "unknown table option: TEXT"},
		{"CREATE TABLE x(a) WITHOUT FOO", "unknown table option: FOO"},
		{"CREATE TABLE x(a INT PRIMARY KEY) WITHOUT ROWID, TEXT", "unknown table option: TEXT"},
		// sqlite3CreateIndex inside convertToWithoutRowidTable does not run after an earlier error.
		{"CREATE TABLE x(a INTEGER PRIMARY KEY ON CONFLICT FAIL, UNIQUE(a) ON CONFLICT IGNORE) WITHOUT ROWID, TEXT", "unknown table option: TEXT"},
		{"CREATE TABLE x(a INTEGER PRIMARY KEY ON CONFLICT FAIL, UNIQUE(a) ON CONFLICT IGNORE, CHECK (zz)) WITHOUT ROWID, TEXT", "no such column: zz"},
		// Unknown option followed by a comma is reported before sqlite3EndTable runs.
		{"CREATE TABLE x(a) TEXT, WITHOUT ROWID", "unknown table option: TEXT"},
		{"CREATE TABLE x(a) WITHOUT FOO, WITHOUT ROWID", "unknown table option: FOO"},
		{"CREATE TABLE x(a foo) TEXT, STRICT", "unknown table option: TEXT"},
		{"CREATE TABLE x(a) WITHOUT ROWID, TEXT, STRICT", "unknown table option: TEXT"},
		{"CREATE TABLE x(a foo) STRICT, FOO, BAR", "unknown table option: FOO"},
		{"CREATE TABLE x(a, CHECK (zz)) TEXT, STRICT", "unknown table option: TEXT"},
		// Earlier errors and syntax errors at the same token keep their precedence.
		{"CREATE TABLE x(a, a) WITHOUT ROWID, TEXT", "duplicate column name: a"},
		{"CREATE TABLE x(a, UNIQUE(zz)) WITHOUT ROWID, TEXT", "no such column: zz"},
		{"CREATE TABLE x(a) WITHOUT ROWID, TEXT 5", `near "5": syntax error`},
	}
	for _, c := range cases {
		if _, err := Parse(c.sql); err == nil || err.Error() != c.want {
			t.Errorf("Parse(%q) = %v, want %q", c.sql, err, c.want)
		}
		if _, err := ParseCreateTable(c.sql, false); err == nil || err.Error() != c.want {
			t.Errorf("ParseCreateTable(%q) = %v, want %q", c.sql, err, c.want)
		}
	}
}
