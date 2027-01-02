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
		"SELECT a COLLATE nocoll, b FROM t",
		"SELECT nofunc(a) FROM t",
		"SELECT abs(a, b) FROM t",
		"SELECT abs(a) FROM t",
		"SELECT count(*) FROM t",
		"SELECT count(DISTINCT a), b FROM t WHERE count(b)",
		"SELECT sum(sum(a)) FROM t",
		"SELECT a FROM t WHERE sum(a)",
		"SELECT row_number() FROM t",
		"SELECT load_extension(a) FROM t",
		"SELECT a -> zz FROM t",
		"SELECT * FROM cols2",
		"SELECT p, q FROM cols2",
		"SELECT p, a FROM cols2",
		"SELECT * FROM few",
		"SELECT zz FROM t GROUP BY a",
		"SELECT a, count(*) FROM t GROUP BY a HAVING zz",
		"SELECT a FROM t HAVING 1",
		"SELECT a, count(*) FROM t GROUP BY a HAVING a > 1",
		"SELECT a FROM t, u",
		"SELECT t.a FROM t JOIN t AS s USING (a, zz)",
		"SELECT a FROM t, t AS s",
		"SELECT * FROM t NATURAL JOIN good",
		"SELECT t.a FROM t, (t AS s JOIN u)",
	}
	views = append(views, "WITH q AS (SELECT 1) SELECT nope FROM q", "WITH q AS (SELECT 1 AS a UNION ALL SELECT a + 1 FROM q WHERE a < 3) SELECT nope FROM q")
	// Views of a form this package cannot resolve, broken in a way sqlite3
	// reports: they are written to as views without errors (issue #16).
	fallback := []string{
		"SELECT nope FROM json_each('[1]')",
	}
	views = append(views, fallback...)
	setup := "CREATE TABLE t(a, b); CREATE VIEW bad AS SELECT * FROM nope; CREATE VIEW good AS SELECT a FROM t;" +
		"CREATE VIEW viabad AS SELECT * FROM bad; CREATE VIEW cols(x) AS SELECT zz FROM t;" +
		"CREATE VIEW cols2(p, q) AS SELECT a, b FROM t; CREATE VIEW few(p) AS SELECT a, b FROM t;" +
		"CREATE VIEW tb AS SELECT x FROM t; CREATE TRIGGER tbt INSTEAD OF DELETE ON tb BEGIN SELECT 1; END;" +
		"CREATE VIEW tg AS SELECT a FROM t; CREATE TRIGGER tgt INSTEAD OF DELETE ON tg BEGIN SELECT 1; END;"
	names := []string{"cols", "cols2", "few", "tb"}
	// Views with triggers of each kind (issue #43): sqlite3 says a view
	// cannot be modified unless a trigger fires on the statement.
	triggered := map[string]string{
		"tg": "",
		"ti": "CREATE TRIGGER tit INSTEAD OF INSERT ON ti BEGIN SELECT 1; END;",
		"tu": "CREATE TRIGGER tut INSTEAD OF UPDATE ON tu BEGIN SELECT 1; END;",
		"tc": "CREATE TRIGGER tct INSTEAD OF UPDATE OF B ON tc BEGIN SELECT 1; END;",
		"tm": "CREATE TRIGGER tmt1 INSTEAD OF UPDATE OF a, zz ON tm BEGIN SELECT 1; END; " +
			"CREATE TRIGGER tmt2 instead   of delete on \"tm\" BEGIN SELECT 1; END;",
		"tn": "CREATE TRIGGER IF NOT EXISTS main.tnt INSTEAD OF UPDATE OF zz ON tn BEGIN SELECT 1; END;",
	}
	for name, tr := range triggered {
		if name != "tg" {
			setup += "CREATE VIEW " + name + " AS SELECT a, b FROM t;" + tr
		}
		names = append(names, name)
	}
	unresolved := map[string]bool{}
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
			"UPDATE " + name + " SET b = 1",
			"UPDATE " + name + " SET A = 1, zz = 2",
		} {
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
				// A trigger fires, and sqlite3 runs the statement.
				if _, ok := triggered[name]; !ok || want != "" {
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

// TestTriggeredViewErrors writes to views with triggers that fire on every
// statement: the errors sqlite3 finds in the statement, or in the view,
// come before the refusal (issue #45).
func TestTriggeredViewErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := "CREATE TABLE t(id INTEGER PRIMARY KEY, a TEXT, b INT NOT NULL);" +
		"CREATE TABLE ix(a, b); CREATE INDEX ixa ON ix(a); CREATE VIEW plain AS SELECT a, b FROM t;"
	for _, v := range []struct{ name, sel string }{
		{"v", "SELECT a, b FROM t"},
		{"vv", "SELECT * FROM v"},
		{"vq", "SELECT q.a, b AS k FROM v AS q"},
		{"vr", "SELECT rowid FROM v"},
		{"vi", "SELECT * FROM ix WHERE a > 1"},
		{"names", `SELECT id, rowid, a, A, a AS "a:1", b+1, true, 'lit', a AS "false", a COLLATE nocase, (b) FROM t`},
		{"many", "SELECT a, a, a, a, a FROM t"},
		{"random", "SELECT a, a, a, a, a, a FROM t"},
		{"collcol", "SELECT a COLLATE nope AS a, b FROM t"},
		{"collcol2", "SELECT * FROM collcol"},
		{"collexpr", "SELECT a = 'x' COLLATE nope AS a, b FROM t"},
		{"collwhere", "SELECT a, b FROM t WHERE a = 'x' COLLATE nope"},
		{"collwhere2", "SELECT * FROM collwhere"},
		{"collorder", "SELECT a, b FROM t ORDER BY a COLLATE nope LIMIT 1"},
		{"ordered", "SELECT a, b FROM collorder2 ORDER BY b"},
		{"collorder2", "SELECT a, b FROM t ORDER BY a COLLATE nope"},
		{"dist", "SELECT DISTINCT a, b FROM t WHERE a = 'x' COLLATE nope"},
		{"collunused", "SELECT a, b FROM t WHERE 0 AND a = 'x' COLLATE nope"},
		{"list(p, P, true)", "SELECT a, b, 1 FROM t"},
		{"short(p)", "SELECT a, b FROM t"},
		{"shortc(p)", "SELECT a, b FROM t WHERE a = 'x' COLLATE nope"},
		{"onshort", "SELECT * FROM short"},
		{"fn", "SELECT abs(a) AS a, max(a, b) AS b FROM t"},
		{"agg", "SELECT count(*) AS a, max(b) AS b FROM t"},
		{"grp", "SELECT count(*) AS a, b FROM t GROUP BY b"},
		{"grpcoll", "SELECT count(*) AS a, b FROM t GROUP BY b COLLATE nope"},
		{"grphav", "SELECT count(*) AS a, b FROM t GROUP BY b HAVING a = 'x' COLLATE nope"},
		{"likely", "SELECT likely(a), unlikely(b COLLATE nocase) COLLATE nocase, likelihood(abs(a), 0.5) FROM t"},
		{"med", "SELECT median(a) AS a FROM t"},
		{"fncoll", "SELECT max(1, a = 'x' COLLATE nope) AS a, b FROM t"},
	} {
		setup += "CREATE VIEW " + v.name + " AS " + v.sel + ";"
		v.name, _, _ = strings.Cut(v.name, "(")
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			setup += "CREATE TRIGGER " + v.name + op + " INSTEAD OF " + op + " ON " + v.name + " BEGIN SELECT 1; END;"
		}
	}
	db := sqlitecli.NewDB(t, setup)
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	// Statements this package refuses though sqlite3 reports an error.
	refused := map[string]bool{
		// Two unknown collations: either may be the one reported.
		"DELETE FROM collwhere WHERE a = 'x' COLLATE nope2": true,
		// A false term, under which sqlite3 may drop the view's WHERE.
		"DELETE FROM collwhere WHERE a = 1 AND 0": true,
	}
	var stmts []string
	for _, v := range []string{"vv", "collcol", "collcol2", "collexpr", "collwhere", "collwhere2", "collorder", "collorder2", "ordered", "dist", "collunused"} {
		stmts = append(stmts, "DELETE FROM "+v, "DELETE FROM "+v+" WHERE a = 1", "DELETE FROM "+v+" WHERE zz",
			"UPDATE "+v+" SET a = 1", "UPDATE "+v+" SET b = a = 1", "UPDATE "+v+" SET zz = 1",
			"INSERT INTO "+v+" VALUES (1, 2)", "INSERT INTO "+v+" VALUES (1)")
	}
	stmts = append(stmts, "UPDATE likely SET a = 1", "UPDATE likely SET b = 1", "UPDATE likely SET \"abs(a)\" = 1", "UPDATE likely SET \"likely(a)\" = 1", "INSERT INTO likely(b, a) SELECT nofunc(), 1")
	stmts = append(stmts, "INSERT INTO v VALUES (1), (1 IS 'x' COLLATE nope AND 1 = 'x' COLLATE nope2)")
	for s := range refused {
		stmts = append(stmts, s)
	}
	for i := 1; i <= 11; i++ {
		stmts = append(stmts, "INSERT INTO names VALUES ("+strings.Repeat("1, ", i)+"1)")
	}
	for _, col := range []string{"id", `"id:1"`, "rowid", "a", `"a:1"`, `"a:2"`, `"a:3"`, `"b+1"`, "column7", `"true"`, `"'lit'"`, `"false"`, "column9", "b", `"(b)"`, `"b:1"`} {
		stmts = append(stmts, "UPDATE names SET "+col+" = 1", "INSERT INTO names("+col+") VALUES (1)", "DELETE FROM names WHERE "+col+" = 1")
	}
	for _, col := range []string{"p", `"P:1"`, "column3", "a"} {
		stmts = append(stmts, "UPDATE list SET "+col+" = 1", "DELETE FROM list WHERE "+col)
	}
	refused["DELETE FROM shortc"] = true
	// The shell does not trust the schema, the library does.
	refused["UPDATE med SET zz = 1"] = true
	stmts = append(stmts, "DELETE FROM shortc", "UPDATE med SET zz = 1", "DELETE FROM short", "DELETE FROM short WHERE p", "DELETE FROM short WHERE zz", "UPDATE short SET p = 1",
		"INSERT INTO short VALUES (1)", "INSERT INTO short VALUES (1, 2)", "DELETE FROM onshort", "UPDATE onshort SET p = 1 WHERE onshort.zz",
		"DELETE FROM fn", "DELETE FROM fn WHERE nofunc(a)", "DELETE FROM fn WHERE abs(a)", "UPDATE fn SET a = sum(b)", "UPDATE fn SET a = abs(b), b = zz",
		"DELETE FROM agg WHERE sum(a)", "DELETE FROM agg WHERE a", "DELETE FROM fncoll", "INSERT INTO fn SELECT abs(a) FROM t",
		`UPDATE many SET "a:4" = 1`, `UPDATE many SET "a:5" = 1`,
		// The SET list, each expression before its column.
		"UPDATE v SET a = zz", "UPDATE v SET a = yy, zz = 1", "UPDATE v SET zz = yy", "UPDATE v SET zz = 1, a = yy",
		"UPDATE v SET rowid = 1", "UPDATE v SET rowid = zz", "UPDATE v SET a = rowid", "UPDATE v SET a = like(1), b = 2",
		"UPDATE v SET a = zz WHERE yy", "UPDATE vi SET zz = 1", "UPDATE vi SET a = 1 WHERE a = 2",
		"UPDATE vq SET b = 1", "UPDATE vq SET k = q.a", "UPDATE vq SET k = 1 WHERE k = 1", "UPDATE vr SET rowid = 1",
		// The WHERE, with the view's name and with an alias.
		"UPDATE v SET a = 1 WHERE rowid = 1", "UPDATE v SET a = 1 WHERE zz = 1", "UPDATE v SET a = 1 WHERE v.a = 1 AND main.v.b = 2",
		"UPDATE v SET a = 1 WHERE like(1)", "DELETE FROM v WHERE rowid = 1", `DELETE FROM v WHERE "zz" = 1`,
		"DELETE FROM v WHERE a IS NULL AND b IS NULL",
		"UPDATE v AS q SET a = q.a", "UPDATE v AS q SET a = v.a", "UPDATE v AS q SET a = 1 WHERE q.a = 1",
		"UPDATE v AS q SET a = 1 WHERE v.a = 1", "UPDATE v AS q SET a = 1 WHERE q.zz = 1", "UPDATE v AS q SET a = 1 WHERE a = 1",
		"UPDATE v AS q SET a = 1 WHERE like(q.a, v.b)", "UPDATE v AS q SET a = 1 WHERE like(v.a, q.b)",
		"UPDATE v AS q SET a = 1 WHERE (q.a IS NULL) = v.a", "UPDATE v AS q SET a = 1 WHERE q.a IS NULL",
		"UPDATE v AS v SET a = 1 WHERE v.a IS NULL", "DELETE FROM v AS q WHERE q.a = 1 AND v.a", "DELETE FROM v AS q WHERE v.a",
		"DELETE FROM v AS q WHERE a IN (q.a, v.b)", "DELETE FROM v AS q WHERE a = 'x' COLLATE nope AND v.b",
		"DELETE FROM v AS q WHERE like(a = 'x' COLLATE nope, v.b)", "DELETE FROM collwhere AS q WHERE v.b",
		"DELETE FROM collwhere AS q WHERE collwhere.b", "DELETE FROM dist WHERE 0", "DELETE FROM dist AS q WHERE dist.b",
		"DELETE FROM ordered AS q WHERE ordered.b",
		"UPDATE v SET a = q.a IS q.b", "DELETE FROM v WHERE q.a IS NOT q.b",
		// Collations.
		"UPDATE v SET a = 'x' COLLATE nope", "UPDATE v SET a = b = 'x' COLLATE nope", "UPDATE v SET a = 1 = 'x' COLLATE nope, a = 1",
		"UPDATE v SET rowid = 1 = 'x' COLLATE nope", "UPDATE v SET a = b = 'x' COLLATE nope WHERE zz",
		"DELETE FROM v WHERE a = 'x' COLLATE nope", "DELETE FROM v WHERE a = 'x' COLLATE nope AND zz",
		"DELETE FROM v WHERE 0 AND a = 'x' COLLATE nope", "DELETE FROM v WHERE a COLLATE nope IN (1, 2)",
		"DELETE FROM vi WHERE a = 'x' COLLATE nope",
		// INSERT.
		"INSERT INTO v VALUES (1, 2)", "INSERT INTO v VALUES (1, 2, 3)", "INSERT INTO v VALUES (1), (2)", "INSERT INTO v VALUES (1, 2), (3, 4)",
		"INSERT INTO v VALUES (zz)", "INSERT INTO v VALUES (a, 1), (2, 3)", "INSERT INTO v(a) VALUES (1, 2)", "INSERT INTO v(zz) VALUES (yy)",
		"INSERT INTO main.v(zz) VALUES (1)", "INSERT INTO main.v VALUES (1)", "INSERT INTO v(a, rowid) VALUES (1, 2)",
		"INSERT INTO v(a, rowid) VALUES (1)", "INSERT INTO v DEFAULT VALUES",
		"INSERT INTO v SELECT a FROM t", "INSERT INTO v SELECT zz FROM t", "INSERT INTO v SELECT * FROM t", "INSERT INTO v SELECT * FROM ix",
		"INSERT INTO v(a) SELECT a, b FROM t", "INSERT INTO v SELECT a FROM t WHERE a = 'x' COLLATE nope",
		"INSERT INTO v(a) VALUES (1 = 'x' COLLATE nope)", "INSERT INTO v(a, a) VALUES (1, 2 = 'x' COLLATE nope)",
		"INSERT INTO v(rowid) VALUES (2 = 'x' COLLATE nope)", "INSERT INTO v VALUES (1 = 'x' COLLATE nope)",
		// The rows of a multi-row VALUES are coded before anything else,
		// for a table too.
		"INSERT INTO v VALUES (1 = 'x' COLLATE nope), (2)", "INSERT INTO plain VALUES (1 = 'x' COLLATE nope), (2)",
		"INSERT INTO t VALUES (1 = 'x' COLLATE nope), (2)", "INSERT INTO t(zz) VALUES (1 = 'x' COLLATE nope), (2)",
		"INSERT INTO nosuch VALUES (1 = 'x' COLLATE nope), (2)",
		// IS after the first row makes it a UNION ALL, coded later.
		"INSERT INTO v(zz) VALUES (2), (1 IS 'x' COLLATE nope)", "INSERT INTO v VALUES (2), (1 IS 'x' COLLATE nope)",
		"INSERT INTO v VALUES (1 IS 'x' COLLATE nope), (2)", "INSERT INTO v VALUES (2), ((1 IS NOT 'x' COLLATE nope) + 1)",
		"INSERT INTO v VALUES (2, 1), ((1 IS 'x' COLLATE nope) + 1, 1)", "INSERT INTO v VALUES (2, 1), (1 IS 2, 1)")
	for _, s := range stmts {
		_, want := sqlitecli.RunErr(t, db, cliPrelude+"BEGIN; "+s+"; ROLLBACK;\n")
		got := errString(goExec(db, s))
		switch {
		case want == "" || refused[s]:
			if !strings.HasPrefix(got, "unsupported:") {
				t.Errorf("%s: err = %q, want a refusal (sqlite3: %q)", s, got, want)
			}
			if refused[s] && want == "" {
				t.Errorf("%s: sqlite3 reports no error", s)
			}
		case got != want:
			t.Errorf("%s: err = %q, want %q", s, got, want)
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
