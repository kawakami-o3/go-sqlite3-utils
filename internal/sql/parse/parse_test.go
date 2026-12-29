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
