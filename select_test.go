package sqlite3utils_test

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// quoteIdent quotes an SQL identifier with double quotes.
func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// encode renders a value as "type|content", the same form the reference
// query in cliRows produces: integers in decimal, REALs as the hex of their
// IEEE 754 bits (so the comparison is exact), text and blobs as hex.
func encode(v sqlite.Value) string {
	switch v.Type {
	case sqlite.Integer:
		return fmt.Sprintf("integer|%d", v.Int)
	case sqlite.Real:
		return fmt.Sprintf("real|%016X", math.Float64bits(v.Float))
	case sqlite.Text:
		return "text|" + strings.ToUpper(hex.EncodeToString(v.Bytes))
	case sqlite.Blob:
		return "blob|" + strings.ToUpper(hex.EncodeToString(v.Bytes))
	}
	return "null|"
}

// cliColumns returns the column names of table as sqlite3 sees them.
func cliColumns(t *testing.T, db, table string) []string {
	t.Helper()
	out := sqlitecli.Run(t, db, fmt.Sprintf("SELECT name FROM pragma_table_info(%s);",
		"'"+strings.ReplaceAll(table, "'", "''")+"'"))
	return strings.Split(strings.TrimSuffix(out, "\n"), "\n")
}

// cliRows returns `SELECT * FROM table` as sqlite3 sees it, one line per row,
// each value encoded as by encode.
func cliRows(t *testing.T, db, table string, cols []string) []string {
	t.Helper()
	var exprs []string
	for _, c := range cols {
		c = quoteIdent(c)
		exprs = append(exprs, fmt.Sprintf("typeof(%[1]s), CASE typeof(%[1]s) "+
			"WHEN 'integer' THEN %[1]s WHEN 'real' THEN hex(ieee754_to_blob(%[1]s)) "+
			"WHEN 'null' THEN '' ELSE hex(%[1]s) END", c))
	}
	out := sqlitecli.Run(t, db, fmt.Sprintf(".mode list\n.separator |\nSELECT %s FROM %s;",
		strings.Join(exprs, ", "), quoteIdent(table)))
	if out == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(out, "\n"), "\n")
}

// cliOpcodes returns the opcode column of EXPLAIN as sqlite3 produces it.
func cliOpcodes(t *testing.T, db, sql string) []string {
	t.Helper()
	// .explain off: print EXPLAIN as plain rows, not as an indented table.
	out := sqlitecli.Run(t, db, ".explain off\n.mode list\n.separator |\nEXPLAIN "+sql+";")
	var ops []string
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		ops = append(ops, strings.Split(line, "|")[1])
	}
	return ops
}

// query runs sql on our implementation and returns the column names and rows
// in the same form as cliRows.
func query(t *testing.T, db, sql string) (cols, rows []string, err error) {
	t.Helper()
	conn, err := sqlite.Open(db)
	if err != nil {
		return nil, nil, err
	}
	defer conn.Close()
	return queryConn(conn, sql)
}

// queryConn is query on an open connection.
func queryConn(conn *sqlite.Conn, sql string) (cols, rows []string, err error) {
	st, err := conn.Prepare(sql)
	if err != nil {
		return nil, nil, err
	}
	defer st.Close()
	for i := 0; i < st.ColumnCount(); i++ {
		cols = append(cols, st.ColumnName(i))
	}
	for {
		ok, err := st.Step()
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			return cols, rows, nil
		}
		var vals []string
		for i := 0; i < st.ColumnCount(); i++ {
			vals = append(vals, encode(st.Column(i)))
		}
		rows = append(rows, strings.Join(vals, "|"))
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

type selectCase struct {
	name   string
	setup  string
	tables []string
}

// multiPageCases are tables that span many pages: deep trees, trees with
// empty leaves left by deletes, free pages, pointer-map pages, and a
// sqlite_schema that itself spans pages.
func multiPageCases() []selectCase {
	var many strings.Builder
	many.WriteString("PRAGMA page_size = 512;\n")
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&many, "CREATE TABLE t%d(a, b);\n", i)
	}
	many.WriteString("INSERT INTO t0 VALUES (1, 2); INSERT INTO t299 VALUES (3, 4);\n")
	return []selectCase{
		{
			name: "deep tree",
			setup: `PRAGMA page_size = 512;
				CREATE TABLE t(a INTEGER PRIMARY KEY, b, c REAL);
				WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 20000)
				INSERT INTO t SELECT i * 7, randomblob(i % 40), i / 3.0 FROM n;`,
			tables: []string{"t"},
		},
		{
			name: "deletes",
			setup: `PRAGMA page_size = 512;
				CREATE TABLE t(a, b);
				WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 5000)
				INSERT INTO t SELECT i, randomblob(30) FROM n;
				DELETE FROM t WHERE a % 3 = 0 OR a BETWEEN 1000 AND 3000;
				CREATE TABLE gone(a, b);
				WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 2000)
				INSERT INTO gone SELECT i, randomblob(30) FROM n;
				DELETE FROM gone;`,
			tables: []string{"t", "gone"},
		},
		{
			name: "autovacuum",
			setup: `PRAGMA page_size = 512;
				PRAGMA auto_vacuum = FULL;
				CREATE TABLE t(a, b);
				WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 5000)
				INSERT INTO t SELECT i, randomblob(i % 600) FROM n;
				DELETE FROM t WHERE a % 4 = 0;`,
			tables: []string{"t"},
		},
		{
			name:   "many tables",
			setup:  many.String(),
			tables: []string{"sqlite_schema", "t0", "t150", "t299"},
		},
	}
}

// overflowCases store single blobs whose payloads sit on the boundaries of
// the overflow rules (fileformat2.html, "B-tree Cell Format"), for several
// usable sizes U. Contents are random so that a misplaced byte shows up.
func overflowCases() []selectCase {
	var cases []selectCase
	for _, cfg := range []struct {
		pageSize, reserved int
	}{{512, 0}, {4096, 0}, {65536, 0}, {1024, 8}, {4096, 33}} {
		u := cfg.pageSize - cfg.reserved
		x := u - 35             // largest payload kept entirely in the cell
		m := (u-12)*32/255 - 23 // smallest local part when spilling
		var payloads []int
		for _, p := range []int{x - 1, x, x + 1, x + 2} {
			payloads = append(payloads, p)
		}
		for n := 1; n <= 2; n++ {
			// Local part exactly X (the largest K), and one byte more,
			// which wraps K past X so the local part drops to M.
			p := m + n*(u-4) + (x - m)
			payloads = append(payloads, p-1, p, p+1)
			// Overflow pages filled exactly when the local part is M.
			p = m + n*(u-4)
			payloads = append(payloads, p-1, p, p+1)
		}
		var setup strings.Builder
		if cfg.reserved > 0 {
			fmt.Fprintf(&setup, ".filectrl reserve_bytes %d\n", cfg.reserved)
		}
		fmt.Fprintf(&setup, "PRAGMA page_size = %d;\nCREATE TABLE t(b);\n", cfg.pageSize)
		for _, p := range payloads {
			// A one-column record holding a blob of n bytes has a 1-byte
			// header size and the varint of serial type 2n+12.
			n := blobLenForPayload(p)
			if n < 0 {
				continue
			}
			fmt.Fprintf(&setup, "INSERT INTO t VALUES (randomblob(%d));\n", n)
		}
		// Text whose multi-byte characters straddle overflow page boundaries.
		fmt.Fprintf(&setup, "CREATE TABLE s(a TEXT);\n"+
			"INSERT INTO s VALUES (replace(hex(zeroblob(%d)), '00', 'あい'));\n", 3*u)
		cases = append(cases, selectCase{
			name:   fmt.Sprintf("overflow page size %d reserved %d", cfg.pageSize, cfg.reserved),
			setup:  setup.String(),
			tables: []string{"t", "s"},
		})
	}
	return cases
}

// blobLenForPayload returns the blob length n whose one-column record is
// exactly p bytes long, or -1 if no such n exists.
func blobLenForPayload(p int) int {
	for n := p - 12; n <= p; n++ {
		if n < 0 {
			continue
		}
		st := uint64(2*n + 12)
		hdr := 1
		for v := st; ; v >>= 7 {
			hdr++
			if v < 0x80 {
				break
			}
		}
		if hdr+n == p {
			return n
		}
	}
	return -1
}

// TestSelectStar builds databases with sqlite3 and checks that
// `SELECT * FROM table` returns exactly what sqlite3 returns: the same
// column names, the same rows in the same order, and every value with the
// same type and content (REALs bit for bit). It also checks that EXPLAIN
// produces the same sequence of opcodes.
func TestSelectStar(t *testing.T) {
	t.Parallel()
	cases := []selectCase{
		{
			name: "integers",
			setup: `CREATE TABLE t(a);
				INSERT INTO t VALUES (0),(1),(-1),(2),(127),(128),(-128),(-129),
				(32767),(32768),(-32768),(-32769),(8388607),(8388608),(-8388609),
				(2147483647),(2147483648),(-2147483649),
				(140737488355327),(140737488355328),(-140737488355329),
				(9223372036854775807),(-9223372036854775808);`,
			tables: []string{"t"},
		},
		{
			name: "reals",
			setup: `CREATE TABLE t(r REAL, x, f FLOAT, d DOUBLE PRECISION);
				INSERT INTO t VALUES (2.0, 2.0, 2.0, 2.0), (0.1, 0.1, 0.1, 0.1),
				(-0.0, -0.0, -0.0, -0.0), (-1.5, -1.5, -1.5, -1.5),
				(1e15, 1e15, 1e15, 1e15), (1e20, 1e20, 1e20, 1e20),
				(1.7976931348623157e308, 1.7976931348623157e308, 0, 0),
				(4.9e-324, 4.9e-324, 2.2250738585072014e-308, 2.2250738585072014e-308),
				(1e999, -1e999, 1e999, -1e999),
				(3, 3, 9223372036854775807, -9223372036854775808);`,
			tables: []string{"t"},
		},
		{
			name: "text blob null",
			setup: `CREATE TABLE t(s TEXT, b BLOB, n);
				INSERT INTO t VALUES ('', x'', NULL), ('abc', x'00', NULL),
				('あいう', x'00ff10', 'it''s'), ('a|b', zeroblob(3), 10),
				(10, 10, 1.5);`,
			tables: []string{"t"},
		},
		{
			name: "rowid aliases",
			setup: `CREATE TABLE t(id INTEGER PRIMARY KEY, v);
				INSERT INTO t VALUES (10, 'a'), (-5, 'b'), (NULL, 'c');
				CREATE TABLE u(v, id integer, PRIMARY KEY(id DESC));
				INSERT INTO u VALUES ('a', 7), ('b', 3);
				CREATE TABLE w(id INTEGER PRIMARY KEY DESC, v);
				INSERT INTO w VALUES (10, 'a'), (20, 'b');
				CREATE TABLE x(id INT PRIMARY KEY, v);
				INSERT INTO x VALUES (10, 'a');`,
			tables: []string{"t", "u", "w", "x"},
		},
		{
			name: "added column",
			setup: `CREATE TABLE t(a);
				INSERT INTO t VALUES (1);
				ALTER TABLE t ADD COLUMN b REAL;
				ALTER TABLE t ADD COLUMN c DEFAULT NULL;
				INSERT INTO t VALUES (2, 3, 4);
				CREATE TABLE u(a);
				ALTER TABLE u ADD COLUMN b DEFAULT 5;
				INSERT INTO u VALUES (1, 2);`,
			tables: []string{"t", "u"},
		},
		{
			name: "empty table",
			setup: `CREATE TABLE t(a, b);
				CREATE TABLE u(a); INSERT INTO u VALUES (1); DELETE FROM u;`,
			tables: []string{"t", "u"},
		},
		{
			name: "quoted identifiers",
			setup: `CREATE TABLE "my ""t"" "("a b" TEXT, [c d], ` + "`e`" + `, 'f' INTEGER);
				INSERT INTO "my ""t"" " VALUES ('x', 'y', 'z', 1);`,
			tables: []string{`my "t" `},
		},
		{
			name: "declared types with sizes and constraints",
			setup: `CREATE TABLE t(
				a VARCHAR(10) NOT NULL DEFAULT 'x',
				b DECIMAL(10, 5) CHECK (b > (0)),
				c UNSIGNED BIG INT UNIQUE,
				d NUMERIC COLLATE NOCASE,
				e CONSTRAINT pos CHECK(e >= 0) REFERENCES t(a),
				CONSTRAINT u UNIQUE (a, b),
				CHECK (a <> ''));
				INSERT INTO t VALUES ('1', 2.50, 3, '4.0', 5);`,
			tables: []string{"t"},
		},
		{
			name: "page size 512",
			setup: `PRAGMA page_size = 512;
				CREATE TABLE t(a, b);
				INSERT INTO t VALUES (1, 'one'), (2, 'two');`,
			tables: []string{"t", "sqlite_schema"},
		},
		{
			name: "page size 65536",
			setup: `PRAGMA page_size = 65536;
				CREATE TABLE t(a, b);
				INSERT INTO t VALUES (1, 'one'), (2, 'two');`,
			tables: []string{"t", "sqlite_schema"},
		},
		{
			name: "reserved bytes",
			setup: `.filectrl reserve_bytes 8
				CREATE TABLE t(a, b);
				INSERT INTO t VALUES (1, 'one'), (2, 'two');`,
			tables: []string{"t"},
		},
		{
			name: "schema table",
			setup: `CREATE TABLE t(a);
				CREATE INDEX i ON t(a);
				CREATE VIEW v AS SELECT * FROM t;
				CREATE TABLE s(id INTEGER PRIMARY KEY AUTOINCREMENT, a);
				INSERT INTO s(a) VALUES (1);`,
			// t is left out: its index holds every column, so a query on
			// it is refused until indexes are implemented.
			tables: []string{"sqlite_schema", "sqlite_master", "s", "sqlite_sequence"},
		},
	}
	cases = append(cases, multiPageCases()...)
	cases = append(cases, overflowCases()...)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			db := sqlitecli.NewDB(t, c.setup)
			for _, table := range c.tables {
				sql := "SELECT * FROM " + quoteIdent(table)
				wantCols := cliColumns(t, db, table)
				wantRows := cliRows(t, db, table, wantCols)
				cols, rows, err := query(t, db, sql)
				if err != nil {
					t.Errorf("%s: %v", sql, err)
					continue
				}
				if !equalStrings(cols, wantCols) {
					t.Errorf("%s: columns\n got %q\nwant %q", sql, cols, wantCols)
				}
				if !equalStrings(rows, wantRows) {
					t.Errorf("%s: rows\n got %q\nwant %q", sql, rows, wantRows)
				}

				_, ops, err := query(t, db, "EXPLAIN "+sql)
				if err != nil {
					t.Errorf("EXPLAIN %s: %v", sql, err)
					continue
				}
				var gotOps []string
				for _, row := range ops {
					// row is "integer|<addr>|text|<hex opcode>|..."
					h, _ := hex.DecodeString(strings.Split(row, "|")[3])
					gotOps = append(gotOps, string(h))
				}
				if want := cliOpcodes(t, db, sql); !equalStrings(gotOps, want) {
					t.Errorf("EXPLAIN %s: opcodes\n got %q\nwant %q", sql, gotOps, want)
				}
			}
		})
	}
}

// TestSelectErrors checks statements that must fail, with sqlite3's message
// where sqlite3 has one.
func TestSelectErrors(t *testing.T) {
	t.Parallel()
	db := sqlitecli.NewDB(t, `CREATE TABLE t(a);
		CREATE TABLE nr(a PRIMARY KEY) WITHOUT ROWID;
		CREATE TABLE def(a); INSERT INTO def VALUES (1);
		ALTER TABLE def ADD COLUMN b DEFAULT 5;
		CREATE TABLE gv(a, b AS (a * 2)); INSERT INTO gv(a) VALUES (1);
		CREATE TABLE gs(a, b GENERATED ALWAYS AS (a + 1) STORED); INSERT INTO gs(a) VALUES (1);
		CREATE VIEW v AS SELECT DISTINCT a FROM t;`)
	cases := []struct{ sql, want string }{
		{"SELECT * FROM nope", "no such table: nope"},
		{"SELECT * FROM nr", "unsupported: WITHOUT ROWID table nr"},
		{"SELECT * FROM def", "unsupported: DEFAULT value of column b"},
		{"SELECT * FROM gv", "unsupported: generated column b in table gv"},
		{"SELECT * FROM gs", "unsupported: generated column b in table gs"},
		{"SELECT * FROM v", "unsupported: view v"},
	}
	for _, c := range cases {
		_, _, err := query(t, db, c.sql)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %q", c.sql, err, c.want)
		}
	}

	empty := filepath.Join(t.TempDir(), "empty.db")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := query(t, empty, "SELECT * FROM t"); err == nil ||
		err.Error() != "no such table: t" {
		t.Errorf("empty database: err = %v, want no such table: t", err)
	}
}

// TestCorruptLoop checks that a table whose interior page points back at
// itself fails with an error instead of looping forever.
func TestCorruptLoop(t *testing.T) {
	t.Parallel()
	db := sqlitecli.NewDB(t, `PRAGMA page_size = 512;
		CREATE TABLE t(a, b);
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 1000)
		INSERT INTO t SELECT i, randomblob(30) FROM n;`)
	root, err := strconv.Atoi(strings.TrimSpace(sqlitecli.Run(t, db,
		"SELECT rootpage FROM sqlite_schema WHERE name = 't';")))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	// The root is an interior table page; point its right-most child at itself.
	page := b[(root-1)*512:]
	if page[0] != 0x05 {
		t.Fatalf("root page %d has type %#x, want an interior table page", root, page[0])
	}
	binary.BigEndian.PutUint32(page[8:], uint32(root))
	if err := os.WriteFile(db, b, 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err = query(t, db, "SELECT * FROM t")
	if err == nil || !strings.Contains(err.Error(), "database disk image is malformed") {
		t.Errorf("err = %v, want database disk image is malformed", err)
	}
}

// TestCorruptOverflowChain checks that an overflow chain that ends before the
// payload does is reported as corruption.
func TestCorruptOverflowChain(t *testing.T) {
	t.Parallel()
	db := sqlitecli.NewDB(t, `PRAGMA page_size = 512;
		CREATE TABLE t(b);
		INSERT INTO t VALUES (randomblob(2000));`)
	root, err := strconv.Atoi(strings.TrimSpace(sqlitecli.Run(t, db,
		"SELECT rootpage FROM sqlite_schema WHERE name = 't';")))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	page := b[(root-1)*512 : root*512]
	if page[0] != 0x0d {
		t.Fatalf("root page %d has type %#x, want a table leaf", root, page[0])
	}
	// The single cell: payload size varint, rowid varint, local part, then
	// the 4-byte number of the first overflow page. Zero it.
	cell := page[binary.BigEndian.Uint16(page[8:]):]
	p, n := sqliteVarint(cell)
	_, m := sqliteVarint(cell[n:])
	u := 512
	mm := (u-12)*32/255 - 23
	local := mm + (p-mm)%(u-4)
	if local > u-35 {
		local = mm
	}
	binary.BigEndian.PutUint32(cell[n+m+local:], 0)
	if err := os.WriteFile(db, b, 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err = query(t, db, "SELECT * FROM t")
	if err == nil || !strings.Contains(err.Error(), "database disk image is malformed: overflow chain ends") {
		t.Errorf("err = %v, want database disk image is malformed: overflow chain ends ...", err)
	}
}

// sqliteVarint decodes an SQLite varint (not Go's encoding/binary varint).
func sqliteVarint(b []byte) (v, n int) {
	for n < 8 {
		c := b[n]
		n++
		v = v<<7 | int(c&0x7f)
		if c&0x80 == 0 {
			return v, n
		}
	}
	return v<<8 | int(b[8]), 9
}
