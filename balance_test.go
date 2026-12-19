package sqlite3utils_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/pager"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// srcSetup returns the SQL that makes a database with page size pageSize,
// a table src(k, v) of n rows, and an empty table t(a INTEGER PRIMARY KEY,
// b). Row i of src (its rowid) has key k = the SQL expression key and a
// text value of size bytes (the expression size, at least 4), made of i
// padded with zeros, so that the data is the same on every run. Inserting
// from src into t in src's order inserts in the order of key.
func srcSetup(pageSize, n int, key, size string) string {
	return fmt.Sprintf("PRAGMA page_size=%d;\n"+
		"CREATE TABLE src(k INTEGER, v TEXT);\n"+
		"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < %d) "+
		"INSERT INTO src SELECT %s, printf('%%0*d', max(4, %s), i) FROM c;\n"+
		"CREATE TABLE t(a INTEGER PRIMARY KEY, b);\n",
		pageSize, n, key, size)
}

// chunks returns statements inserting src's rows into t, step rows at a
// time.
func chunks(n, step int) []string {
	var s []string
	for lo := 0; lo < n; lo += step {
		s = append(s, fmt.Sprintf("INSERT INTO t SELECT k, v FROM src WHERE rowid > %d AND rowid <= %d", lo, lo+step))
	}
	return s
}

// shuffled is a key expression that visits 1..n-1 in a scattered order
// when n is a prime.
func shuffled(n int) string { return fmt.Sprintf("(i * 7919) %% %d", n) }

const insertAll = "INSERT INTO t SELECT k, v FROM src"

// TestBalance inserts rows that split pages, in increasing and in
// scattered rowid order, with payloads from a few bytes to several
// overflow pages, on several page sizes. The files must be the same as
// sqlite3's, byte for byte.
func TestBalance(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	sizes := "CASE i % 6 WHEN 0 THEN 10 WHEN 1 THEN 200 WHEN 2 THEN 470 + i % 20 " +
		"WHEN 3 THEN 1000 WHEN 4 THEN 3000 ELSE 40 + i % 300 END"
	cases := []writeCase{
		// Appending: balance_quick on the leaves, balance_nonroot on the
		// interior pages, balance_deeper at each new level (depth 4).
		{name: "append 512", setup: srcSetup(512, 4000, "i", "30"), stmts: []string{insertAll}},
		{name: "append 512 chunks", setup: srcSetup(512, 3000, "i", "30"), stmts: chunks(3000, 150)},
		// Scattered order: balance_nonroot on middle siblings of leaves
		// and of interior pages.
		{name: "scattered 512", setup: srcSetup(512, 3001, shuffled(3001), "30"), stmts: []string{insertAll}},
		{name: "scattered 1024 chunks", setup: srcSetup(1024, 4001, shuffled(4001), "20 + i % 90"), stmts: chunks(4000, 400)},
		// Payload sizes around the local limit and over several overflow
		// pages (fillInCell), mixed with small rows.
		{name: "sizes 512", setup: srcSetup(512, 601, shuffled(601), sizes), stmts: chunks(600, 100)},
		{name: "sizes 512 append", setup: srcSetup(512, 600, "i", sizes), stmts: []string{insertAll}},
		{name: "sizes 4096", setup: srcSetup(4096, 2003, shuffled(2003), "CASE WHEN i % 40 = 0 THEN 9000 + i ELSE 20 + i % 1500 END"), stmts: chunks(2002, 500)},
		{name: "sizes 65536", setup: srcSetup(65536, 1009, shuffled(1009), "CASE WHEN i % 50 = 0 THEN 70000 + i ELSE 100 + i * 37 % 3000 END"), stmts: chunks(1008, 300)},
		{name: "sizes 1024 reserve", setup: strings.Replace(srcSetup(1024, 1201, shuffled(1201), sizes), "\n", "\n.filectrl reserve_bytes 12\n", 1), stmts: chunks(1200, 300)},
		{name: "sizes 65536 reserve", setup: strings.Replace(srcSetup(65536, 307, shuffled(307), "CASE WHEN i % 7 = 0 THEN 66000 + i ELSE 30 + i * 37 % 9000 END"), "\n", "\n.filectrl reserve_bytes 40\n", 1), stmts: chunks(306, 100)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runWriteCase(t, c)
		})
	}
}

// TestBalanceSchema splits page 1 (sqlite_schema) with CREATE TABLE.
func TestBalanceSchema(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	var many []string
	for i := range 60 {
		cols := strings.Repeat(fmt.Sprintf(", c%d_%%d TEXT", i), 1+i%9)
		var args []any
		for j := range 1 + i%9 {
			args = append(args, j)
		}
		many = append(many, fmt.Sprintf("CREATE TABLE s%d(a INTEGER PRIMARY KEY"+cols+")", append([]any{i}, args...)...))
	}
	cases := []writeCase{
		{name: "many tables 512", setup: "PRAGMA page_size=512;", stmts: many},
		{name: "many tables 1024", setup: "PRAGMA page_size=1024;", stmts: many},
	}
	// One row too big for page 1 but not for a page without the file
	// header: page 1 becomes an interior page with no cells and one
	// child (balance_deeper, then balance_nonroot with one page).
	for _, n := range []int{300, 380, 400, 420, 440, 460, 480, 700} {
		cases = append(cases, writeCase{
			name:  fmt.Sprintf("one table %d", n),
			setup: "PRAGMA page_size=512;",
			stmts: []string{fmt.Sprintf("CREATE TABLE x(a DEFAULT '%s')", strings.Repeat("y", n)), "CREATE TABLE y(a)"},
		})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runWriteCase(t, c)
		})
	}
}

// TestFreelistReuse writes to files with pages on the freelist:
// allocateBtreePage takes the trunk when it has no leaves, otherwise the
// leaf nearest to the page asked for, without reading it unless it was
// freed in the same transaction.
func TestFreelistReuse(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	// big fills about 150 pages of 512 bytes; dropping it puts them on
	// the freelist, more than one trunk holds (usable/4-8 = 120 leaves).
	big := "CREATE TABLE big(x); WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 150) " +
		"INSERT INTO big SELECT printf('%0400d', i) FROM c;"
	small := "CREATE TABLE sm(x); WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 40) " +
		"INSERT INTO sm SELECT printf('%0400d', i) FROM c;"
	// src is made before the freelist: row 1 needs overflow pages, the
	// others split pages in a scattered order.
	src := "CREATE TABLE src(k INTEGER, v TEXT); " +
		"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 60) " +
		"INSERT INTO src SELECT CASE i WHEN 1 THEN 1 ELSE 100 + i * 7 % 61 END, " +
		"printf('%0*d', CASE i WHEN 1 THEN 1500 ELSE 120 END, i) FROM c; "
	rows := []string{
		"CREATE TABLE t(a INTEGER PRIMARY KEY, b)",
		"INSERT INTO t SELECT k, v FROM src WHERE rowid = 1",
		"INSERT INTO t SELECT k, v FROM src WHERE rowid > 1",
	}
	cases := []writeCase{
		{name: "trunk without leaves", setup: "PRAGMA page_size=512; CREATE TABLE a(x); CREATE TABLE b(x); DROP TABLE a;",
			stmts: []string{"CREATE TABLE t(x)", "INSERT INTO b VALUES(1)", "CREATE TABLE u(x)"}},
		{name: "one trunk", setup: "PRAGMA page_size=512; " + src + small + " CREATE TABLE keep(x); DROP TABLE sm;", stmts: rows},
		{name: "two trunks", setup: "PRAGMA page_size=512; " + src + big + " CREATE TABLE keep(x); DROP TABLE big;", stmts: rows},
		{name: "two trunks 1024", setup: "PRAGMA page_size=1024; " + src + big + " CREATE TABLE keep(x); DROP TABLE big;", stmts: rows},
		{name: "deleted rows", setup: "PRAGMA page_size=512; " + src + big + " DELETE FROM big WHERE rowid % 3 = 0;",
			stmts: append([]string{"INSERT INTO big SELECT v FROM src WHERE rowid > 20"}, rows...)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runWriteCase(t, c)
		})
	}
}

// TestBalanceFree inserts rows that let balance_nonroot put three
// siblings on two pages and free the third (freePage2): as a new trunk
// when the freelist is empty, as a leaf when the first trunk has room.
// A page freed as a leaf after it was changed in the same statement is
// not written (sqlite3PagerDontWrite), and if it was the last page the
// file is extended at commit (pager_truncate).
func TestBalanceFree(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	// Leaves of 5, 2 and 2 rows, then 5, 2, 2, ... (80-byte rows,
	// rowid = 10 * i); a 100-byte row in a 5-row leaf makes the three
	// siblings fit on two pages.
	base := "PRAGMA page_size=512; CREATE TABLE t(a INTEGER PRIMARY KEY, b); " +
		"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 200) " +
		"INSERT INTO t SELECT i * 10, printf('%080d', i) FROM c; " +
		"DELETE FROM t WHERE ((rowid / 10 - 1) / 5) % 3 <> 1 AND ((rowid / 10 - 1) % 5) >= 2;"
	withTrunk := base + " CREATE TABLE z(x); DROP TABLE z;"
	row := func(id, n int) string { return fmt.Sprintf("(%d, '%0*d')", id, n, id) }
	var stmts []string
	for _, id := range []int{225, 375, 75, 525, 675} {
		stmts = append(stmts, "INSERT INTO t VALUES"+row(id, 100))
	}
	// Several rows in one statement, so that a page freed as a leaf was
	// changed before in the same statement.
	var multi []string
	add := func(rows ...string) { multi = append(multi, "INSERT INTO t VALUES"+strings.Join(rows, ", ")) }
	// 265 goes into the third sibling of 225's leaf, which 225's balance
	// frees.
	add(row(265, 10), row(225, 100))
	// 2001-2004 fill the last leaf and append a page (balance_quick);
	// 375 frees a page (a new trunk when the freelist was empty); 1975
	// makes the last three leaves fit on two and frees the appended page,
	// the last of the file, as a leaf: it is not written, and the file is
	// extended at commit.
	add(row(2001, 80), row(2002, 80), row(2003, 80), row(2004, 80), row(375, 100), row(1975, 100))
	// The same, then rows appended until the freed page is allocated
	// again in the same statement, with its content.
	add(row(2001, 80), row(2002, 80), row(2003, 80), row(2004, 80), row(375, 100), row(1975, 100),
		row(2010, 80), row(2020, 80), row(2030, 80), row(2040, 80), row(2050, 80))
	cases := []writeCase{
		{name: "new trunk", setup: base, stmts: stmts},
		{name: "leaf", setup: withTrunk, stmts: stmts},
	}
	for i, s := range multi {
		cases = append(cases,
			writeCase{name: fmt.Sprintf("multi %d new trunk", i), setup: base, stmts: []string{s}},
			writeCase{name: fmt.Sprintf("multi %d leaf", i), setup: withTrunk, stmts: []string{s}})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runWriteCase(t, c)
		})
	}
}

// TestBalanceAtomic checks that a statement that fails after splitting
// pages and writing overflow pages leaves the file as it was.
func TestBalanceAtomic(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	runWriteCase(t, writeCase{
		name:  "constraint after splits",
		setup: srcSetup(512, 1001, "CASE WHEN i = 1001 THEN 1 ELSE i END", "CASE WHEN i % 10 = 0 THEN 900 ELSE 60 END"),
		stmts: []string{insertAll, "INSERT INTO t SELECT k, v FROM src WHERE rowid < 1001"},
	})
}

// TestPendingByte moves PENDING_BYTE to 0x10000, which is page 129 with
// 512-byte pages, as sqlite3's tests do (SQLITE_TESTCTRL_PENDING_BYTE).
// Allocation must skip that page.
//
// It does not call t.Parallel: PENDING_BYTE is a package variable of the
// pager, and the other tests, which do, run only after it.
func TestPendingByte(t *testing.T) {
	requirePinned(t)
	restore := pager.SetPendingByteForTest(0x10000)
	defer restore()
	const prelude = ".testctrl pending_byte 0x10000\n"
	dir := t.TempDir()
	a, b := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
	sqlitecli.RunUnsafe(t, b, prelude+srcSetup(512, 401, shuffled(401), "CASE WHEN i % 13 = 0 THEN 600 ELSE 30 + i % 50 END"))
	data, err := os.ReadFile(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a, data, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, s := range chunks(400, 100) {
		if err := goExec(a, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		sqlitecli.RunUnsafe(t, b, prelude+s+";\n")
	}
	if out := sqlitecli.RunUnsafe(t, a, prelude+"PRAGMA integrity_check;\n"); out != "ok\n" {
		t.Errorf("integrity_check: %s", out)
	}
	da, _ := os.ReadFile(a)
	db, _ := os.ReadFile(b)
	if len(db) < 130*512 {
		t.Errorf("the file has %d pages, not past the PENDING_BYTE page", len(db)/512)
	}
	if !bytes.Equal(da, db) {
		for i := range min(len(da), len(db)) {
			if da[i] != db[i] {
				t.Fatalf("files differ (sizes %d, %d), first at page %d offset %d", len(da), len(db), i/512+1, i%512)
			}
		}
		t.Fatalf("files differ in size: %d, %d", len(da), len(db))
	}
}

// TestBalanceShallower makes the root lose its last cell: the root has two
// interior children, the right one just above a third full (sqlite3 did
// not balance it when the rows were deleted); a row whose balance puts
// three leaves on two takes a cell from it, so balance_nonroot puts both
// interior pages on one page, which then moves into the root (the
// isRoot branch of balance_nonroot, 81716).
func TestBalanceShallower(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := "PRAGMA page_size=512; CREATE TABLE t(a INTEGER PRIMARY KEY, b); " +
		"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 330) " +
		"INSERT INTO t SELECT i * 10, printf('%080d', i) FROM c; " +
		"DELETE FROM t WHERE ((rowid / 10 - 1) / 5) % 3 <> 1 AND ((rowid / 10 - 1) % 5) >= 2; " +
		"DELETE FROM t WHERE rowid > 2500 AND rowid <= 3150;"
	for _, id := range []int{1725, 2325} {
		runWriteCase(t, writeCase{
			name:  fmt.Sprintf("row %d", id),
			setup: setup,
			stmts: []string{fmt.Sprintf("INSERT INTO t VALUES(%d, '%0100d')", id, id), "INSERT INTO t VALUES(5, 'x')"},
		})
	}
}

// TestBalanceSpill covers a statement that changes more pages than
// sqlite3's page cache holds, then frees a changed page as a freelist leaf.
// sqlite3 may have written that page out early (cache spill), leaving its
// content of that time in the file, which this package does not model:
// the statement is refused and the file is unchanged.
func TestBalanceSpill(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "PRAGMA page_size=4096; CREATE TABLE t(a INTEGER PRIMARY KEY, b); "+
		"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 6000) "+
		"INSERT INTO t SELECT i * 10, printf('%0700d', i) FROM c; "+
		"DELETE FROM t WHERE ((rowid / 10 - 1) / 5) % 3 <> 1 AND ((rowid / 10 - 1) % 5) >= 2; "+
		"CREATE TABLE src(k INTEGER, v TEXT); INSERT INTO src VALUES(265, 'small'); "+
		"WITH RECURSIVE g(n) AS (SELECT 9 UNION ALL SELECT n + 1 FROM g WHERE n < 1199) "+
		"INSERT INTO src SELECT (5 * n + 1) * 10 + 5, 'small' FROM g WHERE n % 3 <> 1; "+
		"INSERT INTO src VALUES(225, printf('%01000d', 225)); CREATE TABLE z(x); DROP TABLE z;")
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	err = goExec(db, "INSERT INTO t SELECT k, v FROM src")
	if err == nil || !strings.HasPrefix(err.Error(), "unsupported:") {
		t.Errorf("err = %v, want unsupported:", err)
	}
	after, _ := os.ReadFile(db)
	if !bytes.Equal(before, after) {
		t.Errorf("the file changed")
	}
}

// TestBalanceSpillLate is TestBalanceSpill with the page freed early in
// the statement, while few pages have changed: sqlite3 may spill it later,
// and read it back from the file when it reuses it. The statement is
// refused once it changes enough pages.
func TestBalanceSpillLate(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "PRAGMA page_size=4096; CREATE TABLE t(a INTEGER PRIMARY KEY, b); "+
		"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 6000) "+
		"INSERT INTO t SELECT i * 10, printf('%0700d', i) FROM c; "+
		"DELETE FROM t WHERE ((rowid / 10 - 1) / 5) % 3 <> 1 AND ((rowid / 10 - 1) % 5) >= 2; "+
		"CREATE TABLE src(k INTEGER, v TEXT); INSERT INTO src VALUES(265, 'small'); "+
		"INSERT INTO src VALUES(225, printf('%01000d', 225)); "+
		"WITH RECURSIVE g(n) AS (SELECT 9 UNION ALL SELECT n + 1 FROM g WHERE n < 1199) "+
		"INSERT INTO src SELECT (5 * n + 1) * 10 + 5, 'small' FROM g WHERE n % 3 <> 1; "+
		"WITH RECURSIVE g(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM g WHERE n < 4) "+
		"INSERT INTO src SELECT 60000 + n * 10, printf('%0700d', n) FROM g; "+
		"CREATE TABLE z(x); DROP TABLE z;")
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	err = goExec(db, "INSERT INTO t SELECT k, v FROM src")
	if err == nil || !strings.HasPrefix(err.Error(), "unsupported:") {
		t.Errorf("err = %v, want unsupported:", err)
	}
	after, _ := os.ReadFile(db)
	if !bytes.Equal(before, after) {
		t.Errorf("the file changed")
	}
}

// TestBalanceFree64K frees a changed page as a freelist leaf with 64 KiB
// pages, where sqlite3's page cache holds only about 30 pages: a small
// statement is not refused.
func TestBalanceFree64K(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	setup := "PRAGMA page_size=65536; CREATE TABLE t(a INTEGER PRIMARY KEY, b); " +
		"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 60) " +
		"INSERT INTO t SELECT i * 10, printf('%013000d', i) FROM c; " +
		"DELETE FROM t WHERE ((rowid / 10 - 1) / 5) % 3 <> 1 AND ((rowid / 10 - 1) % 5) >= 2; " +
		"CREATE TABLE z(x); DROP TABLE z;"
	runWriteCase(t, writeCase{
		name:  "64K",
		setup: setup,
		stmts: []string{fmt.Sprintf("INSERT INTO t VALUES(265, 'small'), (225, '%02000d')", 225)},
	})
}
