package sqlite3utils_test

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// goRowids runs sql, which returns one integer column, and returns the
// values read before the end or the first error, and that error.
func goRowids(db, sql string) ([]string, error) {
	conn, err := sqlite.Open(db)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	st, err := conn.Prepare(sql)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	var rows []string
	for {
		ok, err := st.Step()
		if err != nil || !ok {
			return rows, err
		}
		rows = append(rows, strconv.FormatInt(st.Column(0).Int, 10))
	}
}

// TestPartialPageRead reads files whose size is not a multiple of the page
// size, or whose header counts other pages, as sqlite3 does (issue #13):
// the page count from the size rounded up (pagerPagecount), the part of a
// page past the end of the file as zeros (readDbPage), and a page past the
// page count as corrupt (getAndInitPage). The rows read before an error
// must match too; the error matches sqlite3's as a prefix (this package
// adds a detail to "database disk image is malformed").
func TestPartialPageRead(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	read := func(db string) []byte {
		data, err := os.ReadFile(db)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	small := read(sqlitecli.NewDB(t, "PRAGMA page_size=1024; CREATE TABLE t(a); INSERT INTO t VALUES(1),(2);"))
	big := read(sqlitecli.NewDB(t, "PRAGMA page_size=1024; CREATE TABLE t(a); "+
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<200) INSERT INTO t SELECT randomblob(20) FROM n;"))
	if len(small) != 2*1024 || len(big) != 8*1024 {
		t.Fatalf("setup: %d and %d bytes, want 2 and 8 pages", len(small), len(big))
	}
	// file cuts or extends data to size bytes and sets the header's page
	// count; stale makes the count stale (version-valid-for != change
	// counter).
	file := func(data []byte, size int, count uint32, stale bool) []byte {
		b := make([]byte, size)
		copy(b, data)
		if size >= 32 {
			binary.BigEndian.PutUint32(b[28:], count)
		}
		if stale && size >= 96 {
			binary.BigEndian.PutUint32(b[92:], binary.BigEndian.Uint32(b[24:])+1)
		}
		return b
	}
	for _, c := range []struct {
		name string
		data []byte
	}{
		{"2 pages + 100, count 2", file(small, 2148, 2, false)},
		{"2 pages + 100, count 3", file(small, 2148, 3, false)},
		{"2 pages + 100, count 4", file(small, 2148, 4, false)},
		{"2 pages + 100, count 0", file(small, 2148, 0, false)},
		{"2 pages + 100, stale count 9", file(small, 2148, 9, true)},
		{"1 page exact, count 2", file(small, 1024, 2, false)},
		{"last page cut by 300, count 0", file(big, 8*1024-300, 0, false)},
		{"last page cut by 300, count 8", file(big, 8*1024-300, 8, false)},
		{"last page cut by 1000, count 0", file(big, 8*1024-1000, 0, false)},
		{"last page cut by 1000, count 8", file(big, 8*1024-1000, 8, false)},
		{"cut by 1.5 pages, count 0", file(big, 8*1024-1536, 0, false)},
		{"cut by 1.5 pages, count 8", file(big, 8*1024-1536, 8, false)},
		{"60 bytes", file(small, 60, 0, false)},
		{"100 bytes", file(small, 100, 2, false)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			a, b := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
			for _, p := range []string{a, b} {
				if err := os.WriteFile(p, c.data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			const sql = "SELECT rowid FROM t"
			out, wantErr := sqlitecli.RunErr(t, b, cliPrelude+sql+";\n")
			want := splitLines(out)
			got, err := goRowids(a, sql)
			if !equalStrings(got, want) {
				t.Errorf("rows\n got %q\nwant %q", got, want)
			}
			if gotErr := errString(err); wantErr == "" && gotErr != "" ||
				wantErr != "" && !strings.HasPrefix(gotErr, strings.TrimSuffix(wantErr, " (11)")) {
				t.Errorf("err = %q, want %q", gotErr, wantErr)
			}
		})
	}
}
