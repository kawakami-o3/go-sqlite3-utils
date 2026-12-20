package sqlite3utils_test

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// goList runs sql and returns its rows as sqlite3's list mode prints them
// (NULL as an empty field, fields joined by "|"; no reals), up to the end
// or the first error, and that error.
func goList(db, sql string) ([]string, error) {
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
		var f []string
		for i := 0; i < st.ColumnCount(); i++ {
			v := st.Column(i)
			switch v.Type {
			case sqlite.Null:
				f = append(f, "")
			case sqlite.Integer:
				f = append(f, strconv.FormatInt(v.Int, 10))
			case sqlite.Real:
				f = append(f, "real")
			default:
				f = append(f, string(v.Bytes))
			}
		}
		rows = append(rows, strings.Join(f, "|"))
	}
}

// diffCorrupt runs each query on a copy of data with sqlite3 and with this
// package: the rows read before the end or an error must be the same, and
// the error must start with sqlite3's (this package adds a detail to
// "database disk image is malformed").
func diffCorrupt(t *testing.T, data []byte, queries []string) {
	t.Helper()
	for _, q := range queries {
		dir := t.TempDir()
		a, b := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
		for _, p := range []string{a, b} {
			if err := os.WriteFile(p, data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		out, wantErr := sqlitecli.RunErr(t, b, ".mode list\n"+q+";\n")
		want := splitLines(out)
		got, err := goList(a, q)
		if !equalStrings(got, want) {
			t.Errorf("%s: rows\n got %q\nwant %q", q, got, want)
		}
		wantErr = strings.TrimSuffix(wantErr, " (11)")
		if gotErr := errString(err); wantErr == "" && gotErr != "" ||
			wantErr != "" && !strings.HasPrefix(gotErr, wantErr) {
			t.Errorf("%s: err = %q, want %q", q, gotErr, wantErr)
		}
	}
}

// TestCorruptRecord reads records that sqlite3 never writes, as OP_Column
// does (issue #28): the header only as far as the column read, a header
// size of 0 as a record without fields, and the other malformed headers
// as corrupt.
func TestCorruptRecord(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	base, err := os.ReadFile(sqlitecli.NewDB(t, "PRAGMA page_size=1024; CREATE TABLE t(a, b); "+
		"INSERT INTO t VALUES (1, 'x'), (2, zeroblob(300)), (3, 'z');"))
	if err != nil {
		t.Fatal(err)
	}
	// withCell replaces the cell of rowid 2 on page 2 with one holding
	// payload, followed on the page by next.
	withCell := func(payload []byte, next byte) []byte {
		data := append([]byte(nil), base...)
		page := data[1024:2048]
		off := int(binary.BigEndian.Uint16(page[8+2:]))
		cell := record.AppendVarint(nil, uint64(len(payload)))
		cell = append(record.AppendVarint(cell, 2), payload...)
		copy(page[off:], append(cell, next))
		return data
	}
	nan := []byte{0x7f, 0xf8, 0, 0, 0, 0, 0, 1}
	queries := []string{
		"SELECT a FROM t", "SELECT b FROM t", "SELECT rowid, a, b FROM t", "SELECT b, a FROM t",
		"SELECT b FROM t WHERE a = 1", "SELECT a FROM t WHERE b IS NOT NULL",
	}
	for _, c := range []struct {
		name    string
		payload []byte
		next    byte
	}{
		{"header size 0", []byte{0, 1, 2, 3}, 0},
		{"empty, next 0", nil, 0},
		{"empty, next 5", nil, 5},
		{"empty, next 0x81", nil, 0x81},
		{"header size 1", []byte{1}, 0},
		{"header size 1 with body", []byte{1, 5}, 0},
		{"header past the payload", []byte{5, 1, 1}, 0},
		{"header size varint past the payload", []byte{0x81}, 0x80},
		{"type past the header", []byte{2, 0x81, 1, 5}, 0},
		{"body left over", []byte{3, 1, 1, 5, 6, 7}, 0},
		{"body short", []byte{3, 1, 6, 5}, 0},
		{"body short in a", []byte{3, 6, 1, 5}, 0},
		{"one field", []byte{2, 1, 9}, 0},
		{"three fields", []byte{4, 1, 1, 1, 7, 8, 9}, 0},
		{"types 10 and 11", []byte{3, 10, 11}, 0},
		{"NaN", append(append([]byte{3, 7, 1}, nan...), 4), 0},
		{"header size as a long varint", []byte{0x80, 3, 1, 1, 5, 6}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			diffCorrupt(t, withCell(c.payload, c.next), queries)
		})
	}
}

// TestCorruptPages is the table of issue #28: pages cut short, so that
// cells read as zeros, and a schema whose rows do not fit the file.
func TestCorruptPages(t *testing.T) {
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
	big := read(sqlitecli.NewDB(t, "PRAGMA page_size=8192; CREATE TABLE t(a); INSERT INTO t VALUES(1),(2);"))
	file := func(data []byte, size int, count uint32) []byte {
		b := make([]byte, size)
		copy(b, data)
		if size >= 32 {
			binary.BigEndian.PutUint32(b[28:], count)
		}
		return b
	}
	queries := []string{"SELECT rowid FROM t", "SELECT a FROM t", "SELECT rowid, a FROM t"}
	for _, c := range []struct {
		name string
		data []byte
	}{
		{"page 2 cut to 476 bytes, count 0", file(small, 1024+476, 0)},
		{"page 2 cut to 476 bytes, count 2", file(small, 1024+476, 2)},
		{"page 2 cut to 76 bytes, count 0", file(small, 1024+76, 0)},
		{"page 2 cut to 76 bytes, count 2", file(small, 1024+76, 2)},
		{"page 1 only, count 0", file(small, 1024, 0)},
		{"500 bytes", file(small, 500, 0)},
		{"8192-byte pages cut to 4096", file(big, 4096, 0)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			diffCorrupt(t, c.data, queries)
		})
	}
}

// TestCorruptSchema checks the rows of sqlite_schema as
// sqlite3InitCallback does (corruptSchema), on schemas written with
// writable_schema.
func TestCorruptSchema(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for _, c := range []struct {
		name, sql string
	}{
		{"rootpage text", "UPDATE sqlite_master SET rootpage = '2'"},
		{"rootpage blob", "UPDATE sqlite_master SET rootpage = x'32'"},
		{"rootpage text with NUL", "UPDATE sqlite_master SET rootpage = CAST(x'3200' AS TEXT)"},
		{"rootpage NULL", "UPDATE sqlite_master SET rootpage = NULL"},
		{"rootpage past the file", "UPDATE sqlite_master SET rootpage = 5"},
		{"rootpage negative", "UPDATE sqlite_master SET rootpage = -1"},
		{"rootpage past 32 bits", "UPDATE sqlite_master SET rootpage = 4294967297"},
		{"rootpage text 2x", "UPDATE sqlite_master SET rootpage = '2x'"},
		{"rootpage empty", "UPDATE sqlite_master SET rootpage = ''"},
		{"sql not CREATE", "UPDATE sqlite_master SET sql = 'xyz'"},
		{"sql with a leading space", "UPDATE sqlite_master SET sql = '  CREATE TABLE t(a)'"},
		{"sql NULL", "UPDATE sqlite_master SET sql = NULL"},
		{"sql empty", "UPDATE sqlite_master SET sql = ''"},
		{"name and sql NULL", "UPDATE sqlite_master SET name = NULL, sql = NULL"},
		{"name real", "UPDATE sqlite_master SET name = 1.5, rootpage = NULL"},
		{"name with NUL", "UPDATE sqlite_master SET name = 't' || char(0) || 'x', rootpage = NULL"},
		{"another table past the file", "INSERT INTO sqlite_master VALUES ('table', 'u', 'u', 9, 'CREATE TABLE u(b)')"},
		{"two bad rows", "INSERT INTO sqlite_master VALUES ('table', 'u', 'u', 9, 'CREATE TABLE u(b)'); " +
			"INSERT INTO sqlite_master VALUES ('table', 'w', 'w', NULL, 'CREATE TABLE w(b)')"},
		{"row of two columns", "INSERT INTO sqlite_master(type, name) VALUES ('x', 'y')"},
		{"index without sql", "INSERT INTO sqlite_master VALUES ('index', 'i9', 't', 2, NULL)"},
		{"index named as one before", "CREATE TABLE u(b); CREATE INDEX i1 ON u(b); " +
			"INSERT INTO sqlite_master SELECT 'index', 'i1', 'u', rootpage, NULL FROM sqlite_master WHERE name = 'i1'"},
		{"view rootpage 0", "CREATE VIEW v AS SELECT 1"},
		{"trigger", "CREATE TRIGGER tr AFTER INSERT ON t BEGIN SELECT 1; END"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			db := filepath.Join(t.TempDir(), "s.db")
			sqlitecli.Run(t, db, ".dbconfig defensive off\nPRAGMA page_size=1024; CREATE TABLE t(a); "+
				"INSERT INTO t VALUES (1), (2); PRAGMA writable_schema=ON; "+c.sql+";\n")
			data, err := os.ReadFile(db)
			if err != nil {
				t.Fatal(err)
			}
			diffCorrupt(t, data, []string{"SELECT rowid FROM t"})
		})
	}
}
