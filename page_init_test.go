package sqlite3utils_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// runInitCases runs each case's statements on one connection in both
// engines: the errors and the file must be the same. corrupt tells whether
// sqlite3 finds the last statement's database malformed.
func runInitCases(t *testing.T, cases []inUseCase, corrupt map[string]bool) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			a, b := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
			for _, p := range []string{a, b} {
				if err := os.WriteFile(p, c.data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			gotErrs := execAll(t, a, c.sql)
			wantErrs := sqlitecli.RunAll(t, b, cliPrelude+c.sql+";\n")
			same := len(gotErrs) == len(wantErrs)
			for i := 0; same && i < len(wantErrs); i++ {
				same = strings.HasPrefix(gotErrs[i], strings.TrimSuffix(wantErrs[i], " (11)"))
			}
			if !same {
				t.Errorf("errors = %q, want %q", gotErrs, wantErrs)
			}
			// The case tests what its name says only if sqlite3 agrees.
			last := ""
			if n := len(wantErrs); n > 0 {
				last = wantErrs[n-1]
			}
			if want := corrupt[c.name]; want != strings.Contains(last, "malformed") {
				t.Errorf("sqlite3's errors = %q, want malformed: %v", wantErrs, want)
			}
			got, _ := os.ReadFile(a)
			want, _ := os.ReadFile(b)
			if !bytes.Equal(got, want) {
				t.Errorf("files differ")
			}
		})
	}
}

// execAll runs statements separated by ";\n" on one connection, going on
// after an error, and returns the errors.
func execAll(t *testing.T, db, sql string) (errs []string) {
	t.Helper()
	conn, err := sqlite.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, s := range strings.Split(sql, ";\n") {
		if err := conn.Exec(s); err != nil {
			errs = append(errs, err.Error())
		}
	}
	return errs
}

// TestOverwriteInitialized: an UPDATE that writes over a row of the same
// size refuses an overflow page that has been read as a B-tree page since
// it came into the page cache (MemPage.isInit), whoever read it and even
// if nobody holds it now (issue #30).
func TestOverwriteInitialized(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	big := func(b string) string { return "X'" + strings.Repeat(b, 2500) + "'" }
	zero := func(n int) string { return "X'" + strings.Repeat("00", n) + "'" }
	f := newInUseFile(t, "PRAGMA page_size=1024; CREATE TABLE t(a); CREATE TABLE s(b); CREATE TABLE w(c);"+
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<30) INSERT INTO t SELECT zeroblob(200) FROM n;"+
		"INSERT INTO t(rowid, a) VALUES(1000, "+big("AB")+"); INSERT INTO s VALUES(1),(2);"+
		// w needs more pages than the page cache holds (1765 of 1024 bytes).
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<2000) INSERT INTO w SELECT zeroblob(900) FROM n;",
		"t", "s")
	first := 0
	for _, p := range f.pages["t"] {
		if f.types[p] == "overflow" {
			first = p
			break
		}
	}
	root, leaf, s := f.pages["t"][0], f.pages["t"][3], f.pages["s"][0]
	if f.types[leaf] != "leaf" {
		t.Fatalf("page %d is a %s page", leaf, f.types[leaf])
	}
	last := func(target int) []byte { return f.lastOverflow(t, first, target) }
	next := int(binary.BigEndian.Uint32(f.data[28:])) + 1
	seek := "UPDATE t SET a = " + big("CD") + " WHERE rowid = 1000"
	const readS = "SELECT * FROM s;\n"
	corrupt := map[string]bool{}
	var cases []inUseCase
	add := func(name string, data []byte, sql string, malformed bool) {
		corrupt[name] = malformed
		cases = append(cases, inUseCase{name, data, sql})
	}
	add("leaf not read", last(leaf), seek, false)
	add("leaf read by the same statement", last(leaf), "UPDATE t SET a = "+big("CD")+" WHERE rowid + 0 = 1000", true)
	add("leaf read by an earlier statement", last(leaf), "SELECT rowid FROM t;\n"+seek, true)
	add("another table not read", last(s), seek, false)
	add("another table read", last(s), readS+seek, true)
	add("another table written", last(s), "INSERT INTO s VALUES(3);\n"+seek, true)
	add("the root, held", last(root), seek, true)
	add("page 1, held", last(1), seek, true)
	add("the same content", last(s), readS+"UPDATE t SET a = a WHERE rowid = 1000", true)
	add("evicted", last(s), readS+"SELECT rowid FROM w;\n"+seek, false)
	add("not yet evicted", last(s), readS+"SELECT rowid FROM w LIMIT 100;\n"+seek, true)
	add("rolled back", last(s), readS+"INSERT INTO s(rowid, b) VALUES(3, 1),(1, 1);\n"+seek, false)
	add("a rollback that did not change it", last(s), readS+"INSERT INTO t(rowid, a) VALUES(3000, 1),(1, 1);\n"+seek, true)
	add("read again after a rollback", last(s), "INSERT INTO s(rowid, b) VALUES(3, 1),(1, 1);\n"+readS+seek, true)
	add("freed", last(leaf), "SELECT rowid FROM t;\nDELETE FROM t WHERE rowid < 1000;\n"+seek, false)
	add("cleared, made a root", last(s), "DELETE FROM s;\n"+seek, true)
	add("new root page", last(next), "CREATE TABLE x(a);\n"+seek, true)
	add("new leaf", last(next), "INSERT INTO s VALUES("+zero(900)+"),("+zero(900)+");\n"+seek, true)
	add("freed, then an overflow page", last(leaf), "SELECT rowid FROM t;\nDELETE FROM t WHERE rowid < 1000;\n"+
		"INSERT INTO s(rowid, b) VALUES(9, "+zero(9000)+");\nUPDATE s SET b = "+"X'"+strings.Repeat("EF", 9000)+"' WHERE rowid = 9;\n"+seek, false)

	// An INSERT whose balance finds no page to take leaves nothing on the
	// leaf, which it did not write.
	noTrunk := bytes.Clone(f.data)
	binary.BigEndian.PutUint32(noTrunk[32:], uint32(next))
	binary.BigEndian.PutUint32(noTrunk[36:], 1)
	add("a failed balance", noTrunk, "INSERT INTO t VALUES("+zero(900)+");\nINSERT INTO t VALUES(5)", true)

	// A page past the end of the database is written, and the file grows.
	add("past the end", last(next), seek, false)
	add("page 0", last(0), seek, true)

	// An index page is initialized too, though no table cursor stays on it.
	idx := last(s)
	idx[f.page(s)] = 0x0a
	add("an index page read as a table", idx, "SELECT * FROM s;\n"+seek, true)
	// A page that fails to initialize is not.
	bad := last(s)
	bad[f.page(s)] = 0x0b
	add("no B-tree page", bad, "SELECT * FROM t WHERE rowid = 5;\n"+seek, false)

	// A page read as a table's and then taken from the freelist, as a leaf
	// or as a trunk, is not initialized any more.
	g := newInUseFile(t, "PRAGMA page_size=1024; CREATE TABLE t(a); CREATE TABLE s(b); CREATE TABLE junk(c);"+
		"INSERT INTO t VALUES(1); INSERT INTO s VALUES(1),(2);"+
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<9) INSERT INTO junk SELECT zeroblob(900) FROM n; DELETE FROM junk;",
		"s")
	s = g.pages["s"][0]
	reuse := readS + "INSERT INTO t(rowid, a) VALUES(1000, " + zero(1200) + ");\n" +
		"UPDATE t SET a = X'" + strings.Repeat("CD", 1200) + "' WHERE rowid = 1000"
	add("taken as a freelist leaf", g.freelistLeaf(s), reuse, false)
	trunk := g.freelistTrunk(s)
	binary.BigEndian.PutUint32(trunk[36:], 1)
	copy(trunk[g.page(s):], []byte{0x0d, 0, 0, 0, 0, 0, 0, 0}) // no cells, and no leaves
	add("taken as a freelist trunk", trunk, reuse, false)
	runInitCases(t, cases, corrupt)
}

// TestCorruptRowidOrder searches trees whose rowids are out of order or
// repeated: the cells sqlite3BtreeTableMoveto probes decide what is found.
func TestCorruptRowidOrder(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	f := newInUseFile(t, "PRAGMA page_size=1024; CREATE TABLE t(a);"+
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<20) INSERT INTO t SELECT 5 FROM n;", "t")
	leaf := f.page(f.pages["t"][0])
	order := func(rows ...int) []byte {
		data := bytes.Clone(f.data)
		for i, r := range rows {
			copy(data[leaf+8+2*i:], f.data[leaf+8+2*(r-1):][:2])
		}
		return data
	}
	var queries []string
	for k := 0; k <= 21; k++ {
		for _, where := range []string{"= %d", "> %d", ">= %d", "< %d ORDER BY rowid DESC", "<= %d ORDER BY rowid DESC"} {
			queries = append(queries, "SELECT rowid FROM t WHERE rowid "+fmt.Sprintf(where, k))
		}
	}
	for name, data := range map[string][]byte{
		"mixed":    order(7, 3, 18, 1, 12, 9, 20, 5, 14, 2, 16, 11, 4, 19, 8, 13, 6, 17, 10, 15),
		"repeated": order(1, 2, 3, 4, 5, 5, 5, 5, 9, 10, 10, 10, 13, 13, 13, 13, 13, 18, 19, 19),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			diffCorrupt(t, data, queries)
		})
	}

	// The last leaf is in the tree twice: a DELETE meets its rows again,
	// and seeks one it has deleted.
	f = newInUseFile(t, "PRAGMA page_size=1024; CREATE TABLE t(a);"+
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<40) INSERT INTO t SELECT zeroblob(130) FROM n;", "t")
	root := f.page(f.pages["t"][0])
	n := int(f.data[root+4])
	var cases []inUseCase
	for back := 1; back < n; back++ {
		twice := bytes.Clone(f.data)
		cell := int(binary.BigEndian.Uint16(twice[root+12+2*(n-back):]))
		copy(twice[root+cell:][:4], twice[root+8:][:4])
		for k := 1; k < 40; k++ {
			cases = append(cases, inUseCase{fmt.Sprintf("leaf %d from the end is the last, rowid > %d", back, k), twice,
				fmt.Sprintf("DELETE FROM t WHERE rowid > %d", k)})
		}
	}
	runInUseCases(t, cases)
}

// TestCorruptBtreePages reads trees with pages that btreeInitPage,
// moveToChild or moveToRoot refuse.
func TestCorruptBtreePages(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	f := newInUseFile(t, "PRAGMA page_size=1024; CREATE TABLE t(a);"+
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<30) INSERT INTO t SELECT zeroblob(200) FROM n;", "t")
	root, leaf := f.pages["t"][0], f.pages["t"][3]
	queries := []string{"SELECT rowid FROM t", "SELECT rowid FROM t ORDER BY rowid DESC",
		"SELECT rowid FROM t WHERE rowid = 14", "SELECT rowid FROM t WHERE rowid = 25",
		"SELECT rowid FROM t WHERE rowid > 14", "SELECT rowid FROM t WHERE rowid < 25 ORDER BY rowid DESC"}
	// cells is a cell count and as many pointers to the leaf's first row.
	cells := func(n int) []byte {
		p := f.data[f.page(leaf)+8:][:2]
		return append([]byte{0, byte(n), 3, 0, 0}, bytes.Repeat(p, n)...)
	}
	for _, c := range []struct {
		name  string
		page  int
		at    int
		bytes []byte
	}{
		{"leaf without cells", leaf, 3, []byte{0, 0}},
		{"leaf with the most cells", leaf, 3, cells(169)},
		{"leaf with too many cells", leaf, 3, cells(170)},
		{"index leaf", leaf, 0, []byte{0x0a}},
		{"leaf of no type", leaf, 0, []byte{0x0b}},
		{"root without cells", root, 3, []byte{0, 0}},
		{"root with too many cells", root, 3, []byte{0, 170}},
		{"leaf with a cell pointer of 0", leaf, 8, []byte{0, 0}},
		{"leaf with a cell pointer past the page", leaf, 8, append([]byte{f.data[f.page(leaf)+8] | 0xf0}, f.data[f.page(leaf)+9])},
		{"leaf with its rowids out of order", leaf, 8, append(bytes.Clone(f.data[f.page(leaf)+12:][:4]), f.data[f.page(leaf)+8:][:4]...)},
		{"index root", root, 0, []byte{0x02}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			data := bytes.Clone(f.data)
			copy(data[f.page(c.page)+c.at:], c.bytes)
			diffCorrupt(t, data, queries)
		})
	}
}

// TestCorruptFreeblock: a page with a freeblock under 4 bytes is corrupt
// when its free space is computed (btreeComputeFreeSpace).
func TestCorruptFreeblock(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	f := newInUseFile(t, "PRAGMA page_size=1024; CREATE TABLE t(a);"+
		"INSERT INTO t VALUES(zeroblob(50)),(zeroblob(50)),(zeroblob(50)),(zeroblob(50)); DELETE FROM t WHERE rowid = 2;", "t")
	leaf := f.page(f.pages["t"][0])
	block := leaf + int(binary.BigEndian.Uint16(f.data[leaf+1:]))
	if n := binary.BigEndian.Uint16(f.data[block+2:]); n < 50 {
		t.Fatalf("freeblock of %d bytes, want the deleted row's", n)
	}
	var cases []inUseCase
	corrupt := map[string]bool{}
	for size := 0; size <= 5; size++ {
		data := bytes.Clone(f.data)
		binary.BigEndian.PutUint16(data[block+2:], uint16(size))
		for _, sql := range []string{"INSERT INTO t VALUES(1)", "DELETE FROM t WHERE rowid = 3", "UPDATE t SET a = 1 WHERE rowid = 4"} {
			name := fmt.Sprintf("%d bytes, %s", size, sql[:6])
			cases = append(cases, inUseCase{name, data, sql})
			corrupt[name] = size < 4
		}
	}
	runInitCases(t, cases, corrupt)
}

// TestCorruptFreeblockOverlap: balance puts cells in a freeblock that runs
// over cells the page keeps, whose sizes it then reads from what is there
// (cachedCellSize).
func TestCorruptFreeblockOverlap(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	f := newInUseFile(t, "PRAGMA page_size=512; CREATE TABLE t(a);"+
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<30) INSERT INTO t SELECT zeroblob(60) FROM n;"+
		"DELETE FROM t WHERE rowid IN (20, 23, 28);", "t")
	var cases []inUseCase
	for _, p := range f.pages["t"][1:] {
		leaf := f.page(p)
		block := int(binary.BigEndian.Uint16(f.data[leaf+1:]))
		if block == 0 {
			continue
		}
		for size := 65; size < 512-block; size += 7 {
			data := bytes.Clone(f.data)
			binary.BigEndian.PutUint16(data[leaf+block+2:], uint16(size))
			for _, k := range []int{12, 17, 21, 25} {
				cases = append(cases, inUseCase{fmt.Sprintf("page %d, %d bytes, rowid > %d", p, size, k), data,
					fmt.Sprintf("DELETE FROM t WHERE rowid > %d", k)})
			}
		}
	}
	if len(cases) == 0 {
		t.Fatal("no leaf has a freeblock")
	}
	runInUseCases(t, cases)
}
