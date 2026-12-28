package sqlite3utils_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// inUseFile is a database sqlite3 made, to be changed into a corrupt one.
type inUseFile struct {
	data     []byte
	pageSize int
	pages    map[string][]int // each table's pages, root first (dbstat)
	types    map[int]string   // each page's type (dbstat)
}

func newInUseFile(t *testing.T, setup string, tables ...string) inUseFile {
	t.Helper()
	db := sqlitecli.NewDB(t, setup)
	data, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	f := inUseFile{data: data, pageSize: int(binary.BigEndian.Uint16(data[16:])),
		pages: map[string][]int{}, types: map[int]string{}}
	if f.pageSize == 1 {
		f.pageSize = 65536
	}
	for _, table := range tables {
		out := sqlitecli.Run(t, db, "SELECT pageno, pagetype FROM dbstat WHERE name='"+table+"' ORDER BY path;")
		for _, line := range splitLines(out) {
			no, typ, _ := strings.Cut(line, "|")
			n, err := strconv.Atoi(no)
			if err != nil {
				t.Fatal(err)
			}
			f.pages[table] = append(f.pages[table], n)
			f.types[n] = typ
		}
	}
	return f
}

// page returns the offset of page n in the file.
func (f inUseFile) page(n int) int { return (n - 1) * f.pageSize }

// freelistLeaf makes the first freelist trunk hold one leaf, target, and
// no next trunk.
func (f inUseFile) freelistLeaf(target int) []byte {
	b := bytes.Clone(f.data)
	o := f.page(int(binary.BigEndian.Uint32(b[32:])))
	binary.BigEndian.PutUint32(b[o:], 0)
	binary.BigEndian.PutUint32(b[o+4:], 1)
	binary.BigEndian.PutUint32(b[o+8:], uint32(target))
	binary.BigEndian.PutUint32(b[36:], 2)
	return b
}

// freelistTrunk makes target the first freelist trunk.
func (f inUseFile) freelistTrunk(target int) []byte {
	b := bytes.Clone(f.data)
	binary.BigEndian.PutUint32(b[32:], uint32(target))
	return b
}

// lastOverflow points the first overflow page of a two-page chain at
// target, in place of the last page.
func (f inUseFile) lastOverflow(t *testing.T, first, target int) []byte {
	t.Helper()
	b := bytes.Clone(f.data)
	binary.BigEndian.PutUint32(b[f.page(first):], uint32(target))
	return b
}

// firstChild points the first cell of interior page n at target.
func (f inUseFile) firstChild(n, target int) []byte {
	b := bytes.Clone(f.data)
	hdr := f.page(n)
	if n == 1 {
		hdr += 100
	}
	cell := int(binary.BigEndian.Uint16(b[hdr+12:]))
	binary.BigEndian.PutUint32(b[f.page(n)+cell:], uint32(target))
	return b
}

type inUseCase struct {
	name string
	data []byte
	sql  string
}

// runInUseCases runs each statement on a copy of its file in both engines.
// When sqlite3 fails, this package must fail with an error that starts
// with sqlite3's, and leave the file as it was; otherwise both must write
// the same bytes, corrupt as the file may be.
func runInUseCases(t *testing.T, cases []inUseCase) {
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
			_, wantErr := sqlitecli.RunErr(t, b, cliPrelude+c.sql+";\n")
			gotErr := errString(goExec(a, c.sql))
			got, _ := os.ReadFile(a)
			want, _ := os.ReadFile(b)
			switch {
			case wantErr != "":
				if !strings.HasPrefix(gotErr, wantErr) {
					t.Errorf("err = %q, want %q", gotErr, wantErr)
				}
				if !bytes.Equal(got, c.data) {
					t.Errorf("the file changed")
				}
			case gotErr != "":
				t.Errorf("err = %q, want none", gotErr)
			case !bytes.Equal(got, want):
				t.Errorf("files differ")
			}
		})
	}
}

// TestFreelistInUse: a freelist or overflow chain that points at a page
// in use is corrupt where sqlite3 counts a reference to the page
// (sqlite3PagerPageRefcount, issue #12): the writing cursor's path, the
// pages balance holds, the path of another cursor of the statement (or
// its root once it ran off the end), the ancestors of a page being
// cleared. A page in use that nothing holds is reused, as in sqlite3.
func TestFreelistInUse(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	const rows = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<%d) INSERT INTO %s SELECT randomblob(60) FROM n;"
	big := "X'" + strings.Repeat("AB", 3000) + "'"
	mid := "X'" + strings.Repeat("CD", 300) + "'"
	var cases []inUseCase

	// The freelist's one leaf is a page of src or t.
	f := newInUseFile(t, "PRAGMA page_size=1024; CREATE TABLE src(a); CREATE TABLE t(a); CREATE TABLE junk(a);"+
		fmt.Sprintf(rows, 40, "src")+fmt.Sprintf(rows, 40, "t")+fmt.Sprintf(rows, 40, "junk")+"DELETE FROM junk;",
		"src", "t")
	stmts := []struct{ name, sql string }{
		{"overflow", "INSERT INTO t VALUES(" + big + ")"},
		{"balance at the end", "INSERT INTO t VALUES(" + strings.Repeat(mid+"),(", 5) + mid + ")"},
		{"balance at the start", "INSERT INTO t(rowid, a) VALUES(-1," + mid + "),(-2," + mid + "),(-3," + mid + "),(-4," + mid + ")"},
		{"from src", "INSERT INTO t SELECT " + big + " FROM src LIMIT 2"},
		{"from src read to the end", "INSERT INTO t SELECT " + big + " FROM src ORDER BY a LIMIT 2"},
	}
	for _, table := range []string{"src", "t"} {
		for _, pg := range f.pages[table] {
			for _, s := range stmts {
				cases = append(cases, inUseCase{fmt.Sprintf("leaf is %s page %d (%s), %s", table, pg, f.types[pg], s.name),
					f.freelistLeaf(pg), s.sql})
			}
		}
	}

	// The last page of an overflow chain is a page of src or t.
	f = newInUseFile(t, "PRAGMA page_size=1024; CREATE TABLE src(a); CREATE TABLE t(a);"+
		fmt.Sprintf(rows, 40, "src")+fmt.Sprintf(rows, 30, "t")+"INSERT INTO t(rowid, a) VALUES(1000, "+big+");",
		"src", "t")
	var ovfl []int
	for _, pg := range f.pages["t"] {
		if f.types[pg] == "overflow" {
			ovfl = append(ovfl, pg)
		}
	}
	if len(ovfl) != 2 {
		t.Fatalf("setup: overflow pages %v, want 2", ovfl)
	}
	same := "X'" + strings.Repeat("EF", 3000) + "'"
	for _, pg := range append(f.pages["t"][:1], f.pages["src"][:2]...) {
		for _, s := range []struct{ name, sql string }{
			{"DELETE the row", "DELETE FROM t WHERE rowid = 1000"},
			{"UPDATE in place", "UPDATE t SET a = " + same + " WHERE rowid = 1000"},
			{"DELETE all", "DELETE FROM t"},
		} {
			cases = append(cases, inUseCase{fmt.Sprintf("overflow ends at page %d (%s), %s", pg, f.types[pg], s.name),
				f.lastOverflow(t, ovfl[0], pg), s.sql})
		}
	}
	leaf := f.pages["t"][len(f.pages["t"])-len(ovfl)-1] // the leaf of rowid 1000
	cases = append(cases, inUseCase{fmt.Sprintf("overflow ends at its own leaf %d, DELETE the row", leaf),
		f.lastOverflow(t, ovfl[0], leaf), "DELETE FROM t WHERE rowid = 1000"})

	// src's first child is a leaf of t, which INSERT … SELECT then
	// balances (balance) or reuses as a sibling (balance_nonroot); t's
	// first child is t's root (clearDatabasePage) or src's root.
	f = newInUseFile(t, "PRAGMA page_size=1024; CREATE TABLE src(a); CREATE TABLE t(a);"+
		fmt.Sprintf(rows, 40, "src")+fmt.Sprintf(rows, 40, "t"), "src", "t")
	// With LIMIT the statement ends after the first leaf splits with that
	// leaf as a sibling: only balance_nonroot's check stops it there.
	for _, pg := range f.pages["t"][1:] {
		for _, limit := range []string{"", " LIMIT 3"} {
			cases = append(cases, inUseCase{fmt.Sprintf("src's child is t's leaf %d%s", pg, limit),
				f.firstChild(f.pages["src"][0], pg), "INSERT INTO t(rowid, a) SELECT -rowid, " + mid + " FROM src" + limit})
		}
	}
	// Only balance's own check stops these: a row added after the last one
	// goes on to balance_quick, which, unlike balance_nonroot, checks no
	// references. src's cursor is still on the shared leaf then.
	last := f.pages["t"][len(f.pages["t"])-1]
	for _, s := range []struct{ name, sql string }{
		{"new rowids", "INSERT INTO t SELECT " + mid + " FROM src"},
		{"larger rowids", "INSERT INTO t(rowid, a) SELECT rowid + 1000, " + mid + " FROM src"},
	} {
		cases = append(cases, inUseCase{fmt.Sprintf("src's child is t's last leaf %d, %s", last, s.name),
			f.firstChild(f.pages["src"][0], last), s.sql})
	}
	cases = append(cases,
		inUseCase{"t's child is t's root, DELETE all", f.firstChild(f.pages["t"][0], f.pages["t"][0]), "DELETE FROM t"},
		inUseCase{"t's child is src's root, DELETE all", f.firstChild(f.pages["t"][0], f.pages["src"][0]), "DELETE FROM t"})

	// A freelist trunk with no leaves (bytes 4..8 zero, as on an empty
	// leaf of 65536 bytes) is the page allocated, unless in use.
	f = newInUseFile(t, "PRAGMA page_size=65536; CREATE TABLE e(a); CREATE TABLE t(a); CREATE TABLE junk(a);"+
		"INSERT INTO junk VALUES(randomblob(200000)); DELETE FROM junk;", "e", "t")
	huge := "INSERT INTO t VALUES(X'" + strings.Repeat("AB", 70000) + "')"
	cases = append(cases,
		inUseCase{"trunk is t's root", f.freelistTrunk(f.pages["t"][0]), huge},
		inUseCase{"trunk is e's root", f.freelistTrunk(f.pages["e"][0]), huge})

	runInUseCases(t, cases)
}

// TestFreedPageReused: pages freed in a write are allocated again, in the
// same operation (an UPDATE frees a row's overflow pages, then balance
// splits the leaf) or in the next statement, and are not taken for pages
// in use: the references are released as sqlite3 releases them.
func TestFreedPageReused(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	const setup = "PRAGMA page_size=1024; CREATE TABLE t(a);" +
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<60) INSERT INTO t SELECT randomblob(i*40) FROM n;"
	for _, c := range []writeCase{
		{name: "overflow freed, then balance", setup: setup,
			stmts: []string{"UPDATE t SET a = X'" + strings.Repeat("AB", 2500) + "' WHERE rowid % 3 = 0"}},
		{name: "rows deleted, then rows added in another statement", setup: setup,
			stmts: []string{"DELETE FROM t WHERE rowid % 4 != 0",
				"INSERT INTO t VALUES(" + strings.Repeat("X'"+strings.Repeat("EF", 500)+"'),(", 11) + "X'" + strings.Repeat("EF", 500) + "')"}},
		{name: "a row replaced by a bigger one", setup: setup,
			stmts: []string{"UPDATE t SET a = X'" + strings.Repeat("CD", 900) + "' WHERE rowid BETWEEN 20 AND 30"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runWriteCase(t, c)
		})
	}
}
