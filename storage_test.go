package sqlite3utils

import (
	"fmt"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

func TestSimpleLoad(t *testing.T) {
	path := sqlitecli.NewDB(t, `
CREATE TABLE person(id integer, name text, hp integer);
INSERT INTO person VALUES (1, 'hoge', 10);
INSERT INTO person VALUES (2, 'foo', 100);
INSERT INTO person VALUES (3, 'bar', 1000);
`)

	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"1", "hoge"}, {"2", "foo"}, {"3", "bar"}}
	entries := s.Tables["person"].Entries
	if len(entries) != len(want) {
		t.Fatalf("got %d rows, want %d", len(entries), len(want))
	}
	for i, w := range want {
		for j, v := range w {
			if got := entries[i].Datas[j].Value; got != v {
				t.Errorf("row %d col %d: got %q, want %q", i, j, got, v)
			}
		}
	}
}

// TestManyRows spans several leaf pages under an interior table page.
func TestManyRows(t *testing.T) {
	const n = 5000
	var sql strings.Builder
	sql.WriteString("CREATE TABLE person(id integer, name text);\nBEGIN;\n")
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&sql, "INSERT INTO person VALUES (%d, 'abc');\n", i)
	}
	sql.WriteString("COMMIT;\n")
	path := sqlitecli.NewDB(t, sql.String())

	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	entries := s.Tables["person"].Entries
	if len(entries) != n {
		t.Fatalf("got %d rows, want %d", len(entries), n)
	}
	for i, e := range entries {
		if got, want := e.Datas[0].Value, fmt.Sprint(i+1); got != want {
			t.Fatalf("row %d: got id %q, want %q", i, got, want)
		}
	}
}

// TestOverflow stores a value larger than a page, so its payload continues on
// overflow pages.
func TestOverflow(t *testing.T) {
	big := strings.Repeat("x", 10000)
	path := sqlitecli.NewDB(t, fmt.Sprintf(`
CREATE TABLE t(id integer, body text);
INSERT INTO t VALUES (1, '%s');
`, big))

	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	entries := s.Tables["t"].Entries
	if len(entries) != 1 {
		t.Fatalf("got %d rows, want 1", len(entries))
	}
	if got := entries[0].Datas[1].Value; got != big {
		t.Errorf("body: got %d bytes, want %d", len(got), len(big))
	}
}
