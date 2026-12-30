package sqlite3utils_test

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// indexedSetup is tables with indexes, for statements that are refused when
// sqlite3 could use an index, unless it reports an error first.
const indexedSetup = `CREATE TABLE ix(a, b, c);
	CREATE INDEX ix_b ON ix(b);
	CREATE INDEX ix_ca ON ix(c, a);
	CREATE TABLE ux(a UNIQUE, b);
	INSERT INTO ix VALUES (1, 'a', 2), (2, 'B', 3);
	INSERT INTO ux VALUES (1, 'a');`

// indexRefusalCase runs sql on a copy of the database data, on sqlite3
// and on this package, and returns their errors ("" for none). After a
// statement that this package ran, its copy must be the same as sqlite3's,
// and otherwise unchanged.
func indexRefusalCase(t *testing.T, data []byte, sql string) (want, got string) {
	t.Helper()
	dir := t.TempDir()
	a, b := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
	for _, p := range []string{a, b} {
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_, want = sqlitecli.RunErr(t, b, cliPrelude+sql+";\n")
	got = errString(goExec(a, sql))
	after, err := os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	if got == "" {
		data = readFile(t, b)
	}
	if !bytes.Equal(after, data) {
		t.Errorf("%s: the file is not as expected", sql)
	}
	return want, got
}

// TestIndexRefusalAfterErrors checks that a statement on a table with
// indexes reports sqlite3's error, a missing collation, before the
// refusal for the indexes (issue #20), and is refused where the error
// sqlite3 would report is not certain.
func TestIndexRefusalAfterErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	data, err := os.ReadFile(sqlitecli.NewDB(t, indexedSetup))
	if err != nil {
		t.Fatal(err)
	}
	// sqlite3's error.
	for i, q := range []string{
		"SELECT * FROM ix ORDER BY b COLLATE x1",
		"SELECT * FROM ix ORDER BY a, c COLLATE x1",
		"SELECT * FROM ix WHERE b COLLATE x1 = 1",
		"SELECT * FROM ix WHERE b = 1 COLLATE x1",
		"SELECT * FROM ix WHERE a = 1 AND a COLLATE x1 = b",
		"SELECT * FROM ix WHERE a = 1 OR c COLLATE x1 > 2",
		"SELECT DISTINCT b COLLATE x1 FROM ix",
		"SELECT DISTINCT a FROM ix WHERE c COLLATE x1 = 1 ORDER BY a",
		"SELECT b FROM ix WHERE b COLLATE x1 = 'a' COLLATE x1",
		"SELECT b FROM ix WHERE b COLLATE X1 = 'a' COLLATE X1",
		"SELECT b FROM ux WHERE a COLLATE x1 = 1",
		"SELECT b FROM ix ORDER BY b COLLATE x1 LIMIT 1",
		"DELETE FROM ix WHERE b COLLATE x1 = 1",
		"DELETE FROM ix WHERE a COLLATE x1 = 1",
		"DELETE FROM ux WHERE b > 1 COLLATE x1",
		"UPDATE ix SET c = 1 WHERE b COLLATE x1 = 1",
		"UPDATE ix SET c = (b COLLATE x1 = 1)",
		"UPDATE ux SET b = 1 WHERE a COLLATE x1 = 1",
		"INSERT INTO ix VALUES ((1 COLLATE x1) = 2, 2, 3)",
		"INSERT INTO ix SELECT a, b, c FROM ix ORDER BY a COLLATE x1",
		"INSERT INTO ix SELECT a, b, c FROM ix WHERE c COLLATE x1 = 1",
		"INSERT INTO ux SELECT a, b FROM ux WHERE b COLLATE x1 = 1",
	} {
		t.Run(fmt.Sprintf("error%02d", i), func(t *testing.T) {
			t.Parallel()
			want, got := indexRefusalCase(t, data, q)
			if !strings.HasPrefix(want, "no such collation sequence") || got != want {
				t.Errorf("%s: err = %q, want %q", q, got, want)
			}
		})
	}
	// Refused, sqlite3 reporting an error or not.
	for i, c := range []struct{ sql, why string }{
		{"SELECT * FROM ix WHERE b = 1", "no error"},
		{"DELETE FROM ix WHERE b = 1", "no error"},
		{"UPDATE ix SET a = 1 WHERE c = 1", "no error"},
		{"SELECT * FROM ix WHERE a COLLATE x3 >= 2 COLLATE x4 AND b COLLATE x2 >= 1", "three unknown collations: sqlite3 names x2"},
		{"SELECT b FROM ix WHERE b COLLATE x1 = 'a' COLLATE X1", "two spellings"},
		{"INSERT INTO ix SELECT a, b, c FROM ix WHERE rowid COLLATE x1 < 'a' ORDER BY b",
			"sqlite3 codes the rowid term only with the index plan"},
		{"SELECT * FROM ix WHERE b = 0x10000000000000000", "an error other than a collation's"},
	} {
		t.Run(fmt.Sprintf("refused%02d", i), func(t *testing.T) {
			t.Parallel()
			_, got := indexRefusalCase(t, data, c.sql)
			if !strings.HasPrefix(got, "unsupported:") {
				t.Errorf("%s (%s): err = %q, want unsupported", c.sql, c.why, got)
			}
		})
	}
}

// TestGeneratedIndexRefusal compares generated statements with unknown
// collations on a table with indexes: this package reports sqlite3's
// error or refuses the statement.
func TestGeneratedIndexRefusal(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	data, err := os.ReadFile(sqlitecli.NewDB(t, indexedSetup))
	if err != nil {
		t.Fatal(err)
	}
	rnd := rand.New(rand.NewSource(20))
	pick := func(s ...string) string { return s[rnd.Intn(len(s))] }
	cols := []string{"a", "b", "c", "rowid"}
	coll := func() string { return pick("", "", " COLLATE x1", " COLLATE nocase", " COLLATE rtrim", " COLLATE x2") }
	val := func() string { return pick("1", "'a'", "b", "c", "a", "rowid", "2") + coll() }
	term := func() string {
		c := pick(cols...) + coll()
		switch rnd.Intn(7) {
		case 0:
			return c + " BETWEEN " + val() + " AND " + val()
		case 1:
			return c + " LIKE " + val()
		case 2:
			return "CASE WHEN " + c + " = " + val() + " THEN 1 END"
		case 3:
			return "upper(" + c + ") = " + val()
		case 4:
			return c + " IS NOT NULL"
		}
		return c + " " + pick("=", "<", ">", "IS", "!=", ">=", "<=") + " " + val()
	}
	where := func() string {
		s := term()
		for n := rnd.Intn(3); n > 0; n-- {
			s += pick(" AND ", " AND ", " OR ") + term()
		}
		return s
	}
	orderBy := func() string {
		s := pick(cols...) + coll() + pick("", " DESC")
		if rnd.Intn(2) == 0 {
			s += ", " + pick(cols...) + coll()
		}
		return s
	}
	var queries []string
	for len(queries) < 300 {
		var q string
		switch rnd.Intn(7) {
		case 0:
			q = "SELECT * FROM ix WHERE " + where()
		case 1:
			q = "SELECT a, b FROM ix WHERE " + where() + " ORDER BY " + orderBy()
		case 2:
			q = "SELECT DISTINCT " + pick(cols...) + coll() + ", a FROM ix WHERE " + where()
		case 3:
			q = "DELETE FROM ix WHERE " + where()
		case 4:
			q = "UPDATE ix SET c = (" + term() + ") WHERE " + where()
		case 5:
			q = "SELECT b FROM ix ORDER BY " + orderBy() + " LIMIT 2"
		default:
			q = "INSERT INTO ix SELECT a, b, c FROM ix WHERE " + where() + " ORDER BY " + orderBy()
		}
		if strings.Contains(q, " COLLATE x") {
			queries = append(queries, q)
		}
	}
	// How many of sqlite3's errors are reported, and how many refused.
	var reported, refused atomic.Int32
	t.Cleanup(func() {
		t.Logf("of %d statements sqlite3 rejects, %d get its error, %d are refused", reported.Load()+refused.Load(), reported.Load(), refused.Load())
	})
	for i, q := range queries {
		t.Run(fmt.Sprintf("%03d", i), func(t *testing.T) {
			t.Parallel()
			want, got := indexRefusalCase(t, data, q)
			switch {
			case strings.HasPrefix(got, "unsupported:"):
				if want != "" {
					refused.Add(1)
				}
			case got != want:
				t.Errorf("%s: err = %q, want %q or unsupported", q, got, want)
			default:
				reported.Add(1)
			}
		})
	}
}
