package sqlite3utils_test

import (
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// TestExprSubqueryErrors compares the errors of the parser for subqueries in
// expressions, and the statements that keep one without running it.
func TestExprSubqueryErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	// Queries that sqlite3 runs, or whose names it rejects, are refused.
	refused := func(s, want string) {
		for _, m := range []string{"syntax error", "incomplete input", "overflow", "prohibited"} {
			if strings.Contains(want, m) {
				t.Errorf("%.300s is refused, want %s", s, want)
			}
		}
	}
	compareWrites(t, flattenSetup, []string{
		// Syntax.
		"SELECT EXISTS 1", "SELECT EXISTS (1)", "SELECT EXISTS", "SELECT EXISTS (", "SELECT exists FROM t", "SELECT (SELECT 1", "SELECT (SELECT)", "SELECT (SELECT 1;)", "SELECT (SELECT 1,)", "SELECT ((SELECT 1), (SELECT 2))", "SELECT ((SELECT 1)) x", "SELECT (SELECT 1) (SELECT 2)", "SELECT NOT EXISTS", "SELECT (SELECT 1) 'x' FROM", "SELECT length(SELECT 1)", "SELECT (SELECT 1 ORDER BY 2)", "SELECT (SELECT 1 GROUP BY 2)",
		// Where sqlite3 takes no subquery, and views, which take them.
		"CREATE TABLE q(a, CHECK ((SELECT 1)))", "CREATE TABLE q(a, CHECK (a > EXISTS (SELECT 1) + zz))", "CREATE TABLE q(a DEFAULT (SELECT 1))", "CREATE TABLE q(a DEFAULT ((SELECT 1)))", "CREATE TABLE q(a DEFAULT (EXISTS (SELECT 1)))", "CREATE TABLE q(a DEFAULT (1 + (SELECT 1)))", "CREATE TABLE q(a, b AS ((SELECT 1)))",
		"CREATE INDEX q ON t((SELECT 1))", "CREATE INDEX q ON t(EXISTS (SELECT 1) + zz)", "CREATE INDEX q ON t(b) WHERE (SELECT 1)", "CREATE VIEW q AS SELECT (SELECT 1 FROM aux.t)", "CREATE VIEW q AS SELECT * FROM aux.t WHERE EXISTS (SELECT 1 FROM aux2.t)", "CREATE VIEW q AS SELECT (SELECT (SELECT 1 FROM aux.t) FROM (SELECT 1 FROM aux2.t))",
		"CREATE VIEW q AS SELECT (SELECT max(a) FROM main.t) AS m, EXISTS (SELECT 1 FROM nothere) AS e", "CREATE VIEW r AS SELECT a, (SELECT max(a) FROM u) AS m FROM t WHERE a > (SELECT min(a) FROM u)",
	}, func(s, _, want string) { refused(s, want) })

	// As deep as the parser's stack goes, and more.
	db := sqlitecli.NewDB(t, flattenSetup)
	check := func(s string) {
		_, want := sqlitecli.RunErr(t, db, s+";")
		if _, _, err := query(t, db, s); strings.HasPrefix(errString(err), "unsupported:") {
			refused(s, want)
		} else if errString(err) != want {
			t.Errorf("%.60s... of %d bytes: err = %v, want %q", s, len(s), err, want)
		}
	}
	for n := 1; n < 1400; n = n*5/4 + 1 {
		check(strings.Repeat("SELECT (", n) + "SELECT 1" + strings.Repeat(")", n))
	}
	for _, f := range []struct {
		open   string
		around int
	}{{"SELECT (", 623}, {"SELECT EXISTS (", 498}, {"SELECT 1+(", 415}} {
		for n := f.around - 4; n < f.around+5; n++ {
			for k := range 5 {
				check(strings.Repeat(f.open, n) + "SELECT " + strings.Repeat("(", k) + "1" + strings.Repeat(")", k+n))
			}
		}
	}
}
