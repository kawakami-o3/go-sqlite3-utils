package schema

import "testing"

func TestTriggerFires(t *testing.T) {
	for _, c := range []struct {
		tr      Trigger
		op      string
		changes []string
		want    bool
	}{
		// A trigger whose event was not read fires on every statement.
		{Trigger{}, "INSERT", nil, true},
		{Trigger{}, "UPDATE", []string{"a"}, true},
		{Trigger{Op: "DELETE"}, "DELETE", nil, true},
		{Trigger{Op: "DELETE"}, "INSERT", nil, false},
		{Trigger{Op: "UPDATE"}, "UPDATE", []string{"a"}, true},
		{Trigger{Op: "UPDATE", Columns: []string{"B"}}, "UPDATE", []string{"a", "b"}, true},
		{Trigger{Op: "UPDATE", Columns: []string{"B"}}, "UPDATE", []string{"a"}, false},
	} {
		if got := c.tr.Fires(c.op, c.changes); got != c.want {
			t.Errorf("%+v.Fires(%s, %q) = %v", c.tr, c.op, c.changes, got)
		}
	}
}
