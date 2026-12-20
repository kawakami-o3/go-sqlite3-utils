package sqlite3utils_test

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// TestViewWriteErrors writes to views, broken and not: sqlite3 resolves
// the names of a view's SELECT (sqlite3ViewGetColumnNames) before it
// says that a view cannot be modified (issue #16).
func TestViewWriteErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	views := []string{
		"SELECT * FROM u",
		"SELECT a FROM main.u",
		"SELECT x FROM t",
		"SELECT t.x FROM t",
		"SELECT main.t.x FROM t",
		"SELECT a FROM t AS q WHERE t.a",
		"SELECT a FROM t AS q WHERE q.a",
		`SELECT "zz" FROM t`,
		"SELECT u.* FROM t",
		"SELECT *",
		"SELECT 1",
		"SELECT like(a) FROM t",
		"SELECT glob(a, b, a) FROM t",
		"SELECT like(zz, b) FROM t",
		"SELECT a FROM t LIMIT a",
		"SELECT a FROM t ORDER BY 5",
		"SELECT a FROM t ORDER BY zz",
		"SELECT a FROM t WHERE x = 1",
		"SELECT a AS k FROM t WHERE k",
		"SELECT a FROM t ORDER BY a COLLATE nocoll",
		"SELECT like(a, b) FROM t WHERE x",
		"SELECT * FROM bad",
		"SELECT * FROM good",
		"SELECT * FROM viabad",
		"SELECT a, b FROM t",
	}
	// Views of a form this package cannot resolve, broken in a way sqlite3
	// reports: they are written to as views without errors (issue #16).
	fallback := []string{
		"SELECT a FROM t, u",
		"SELECT nofunc(a) FROM t",
		"SELECT abs(a, b) FROM t",
	}
	views = append(views, fallback...)
	setup := "CREATE TABLE t(a, b); CREATE VIEW bad AS SELECT * FROM nope; CREATE VIEW good AS SELECT a FROM t;" +
		"CREATE VIEW viabad AS SELECT * FROM bad; CREATE VIEW cols(x) AS SELECT zz FROM t;" +
		"CREATE VIEW tb AS SELECT x FROM t; CREATE TRIGGER tbt INSTEAD OF DELETE ON tb BEGIN SELECT 1; END;" +
		"CREATE VIEW tg AS SELECT a FROM t; CREATE TRIGGER tgt INSTEAD OF DELETE ON tg BEGIN SELECT 1; END;"
	names := []string{"cols", "tb", "tg"}
	unresolved := map[string]bool{"cols": true}
	for i, v := range views {
		name := fmt.Sprintf("v%d", i)
		setup += fmt.Sprintf("CREATE VIEW %s AS %s;", name, v)
		names = append(names, name)
		unresolved[name] = i >= len(views)-len(fallback)
	}
	db := sqlitecli.NewDB(t, setup)
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		for _, s := range []string{
			"INSERT INTO " + name + " VALUES (1)",
			"DELETE FROM " + name,
			"UPDATE " + name + " SET a = 1",
		} {
			if name == "tg" && !strings.HasPrefix(s, "DELETE") {
				// The refusal of a view with triggers does not look at
				// the trigger's statement (issue #43).
				continue
			}
			_, want := sqlitecli.RunErr(t, db, cliPrelude+s+";\n")
			got := errString(goExec(db, s))
			if unresolved[name] {
				if want == got {
					t.Errorf("%s: matches sqlite3 (%q): move the view out of the fallbacks", s, got)
				}
				want = "cannot modify " + name + " because it is a view"
			}
			switch {
			case strings.HasPrefix(got, "unsupported:"):
				// A view with an INSTEAD OF trigger, which sqlite3 runs.
				if want != "" {
					t.Errorf("%s: err = %q, want %q", s, got, want)
				}
			case got != want:
				t.Errorf("%s: err = %q, want %q", s, got, want)
			}
		}
	}
	after, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("the file changed")
	}
}
