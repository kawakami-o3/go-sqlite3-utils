package sqlite3utils_test

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// TestIndexSearch compares searches of the indexes of one table with
// sqlite3's: the opcodes, the rows, and the files after the writes.
func TestIndexSearch(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	fill := func(page, n int, def, exprs string) string {
		return fmt.Sprintf("PRAGMA page_size=%d; %s; WITH RECURSIVE s(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM s WHERE i < %d) INSERT INTO t SELECT %s FROM s;",
			page, def, n, exprs)
	}
	const abcd = "CREATE TABLE t(a, b, c, d)"
	// Keys on interior pages, and some with overflow pages.
	const wide = "i * 7919 % 1000, printf('%04d%0*d', i % 500, 20 + i % 11 * 25, i), i % 7, i"
	for _, c := range []struct {
		name, setup string
		stmts       []string
	}{
		{"LIKE over strings and BLOBs", fill(512, 300, "CREATE TABLE t(a TEXT, b TEXT COLLATE nocase, c BLOB, d); CREATE INDEX ta ON t(a); CREATE INDEX tb ON t(b DESC); CREATE INDEX tc ON t(c)",
			"CASE i % 3 WHEN 0 THEN CAST('ab' || i AS BLOB) ELSE 'ab' || i END, CASE i % 3 WHEN 0 THEN CAST('aB' || i AS BLOB) ELSE 'Ab' || i END, CASE i % 3 WHEN 0 THEN CAST('ab' || i AS BLOB) ELSE 'ab' || i END, i"), []string{
			"SELECT d FROM t WHERE a GLOB 'ab1*'", "SELECT d FROM t WHERE b LIKE 'ab1%'", "SELECT d FROM t WHERE b LIKE 'AB1%'", "SELECT * FROM t WHERE c GLOB 'ab29*'",
			"SELECT a FROM t WHERE a GLOB 'ab1*' LIMIT 3", "SELECT a FROM t WHERE a GLOB 'ab12*' LIMIT 100", "SELECT a FROM t WHERE a GLOB 'ab' ", "SELECT a FROM t WHERE a GLOB 'zz*'",
			"SELECT d FROM t WHERE a GLOB 'ab1*' AND a > 'ab15'", "SELECT count(*), min(d) FROM t WHERE a GLOB 'ab2*'", "SELECT DISTINCT a FROM t WHERE a GLOB 'ab2*' ORDER BY a DESC",
			"UPDATE t SET d = -d WHERE a GLOB 'ab1*'", "UPDATE t SET a = 'ab1' || a WHERE a GLOB 'ab1*'", "DELETE FROM t WHERE b LIKE 'ab2%'", "DELETE FROM t WHERE c GLOB 'ab*'"}},
		{"DESC", fill(512, 400, abcd+"; CREATE INDEX tad ON t(a DESC); CREATE INDEX tcb ON t(c, b DESC)", "CASE WHEN i % 50 THEN i % 90 END, CASE WHEN i % 9 THEN i END, i % 7, i"), []string{
			"SELECT d FROM t WHERE a > 80", "SELECT d FROM t WHERE a < 3", "SELECT d FROM t WHERE a >= 80 AND a < 83", "SELECT d FROM t WHERE a IS NULL", "SELECT d FROM t WHERE c = 3 AND b < 40",
			"SELECT d FROM t WHERE c = 3 AND b >= 380", "SELECT d FROM t WHERE c = 3 AND b IS NULL", "SELECT d FROM t WHERE c IN (1, 2) AND b IN (1, 9, 16, 22)",
			"SELECT DISTINCT a FROM t WHERE a > 80 ORDER BY a", "SELECT DISTINCT a FROM t WHERE a < 9 ORDER BY a DESC", "SELECT DISTINCT b FROM t WHERE c = 3 AND b < 90 ORDER BY b DESC",
			"SELECT DISTINCT b FROM t WHERE c = 3 AND b > 300 ORDER BY b", "UPDATE t SET a = a + 1 WHERE a > 85", "DELETE FROM t WHERE a < 40", "DELETE FROM t WHERE c = 2 AND b > 7"}},
		{"IN", fill(512, 900, "CREATE TABLE t(a INT, b TEXT, c, d); CREATE INDEX tabc ON t(a, b, c); CREATE UNIQUE INDEX td ON t(d)", "i % 10, i % 9, i % 8, i"), []string{
			"SELECT d FROM t WHERE a IN (1, 3, 11, NULL, 5)", "SELECT d FROM t WHERE a = 1 AND b IN (1, '3', 88, 5)", "SELECT d FROM t WHERE a IN (3, 1) AND b IN (4, 2, 7, 2)",
			"SELECT d FROM t WHERE a IN (3, 1) AND b IN (4, 2, 7) AND c IN (1, 5)", "SELECT d FROM t WHERE a IN (3, 1, 77) AND b = 4 AND c > 3", "SELECT d FROM t WHERE a IN (3, 1) AND b IN ('4', NULL) AND c < 3",
			"SELECT * FROM t WHERE d IN (5, 900, 901, 1, 1)", "SELECT d FROM t WHERE rowid IN (5, 900, 901, 1)", "SELECT max(d) FROM t WHERE a IN (1, 2)", "SELECT d FROM t WHERE a IN (1, 3) LIMIT 5",
			"SELECT DISTINCT c FROM t WHERE a = 1 AND b IN (3, 5, 7) ORDER BY c DESC", "SELECT d FROM t WHERE a = b AND b IN (2, 3)", "SELECT d FROM t WHERE a IN (1, 3) AND b IS NULL",
			"SELECT d FROM t WHERE a = '1' AND b IN (NULL, 3)", "SELECT d FROM t WHERE a = '1' AND b IN (99, 0, 3)", "SELECT d FROM t WHERE a IN ('1', NULL) AND b IN (NULL, 3) AND c IN (NULL, 0)",
			"SELECT d FROM t WHERE a IN (1, 3) ORDER BY b NULLS LAST LIMIT 3", "SELECT d FROM t WHERE a IN (1, 3) ORDER BY b DESC NULLS FIRST LIMIT 3", "SELECT d FROM t WHERE a IN (1, 3) ORDER BY b LIMIT 3",
			"SELECT d FROM t WHERE a IN (1, 3) ORDER BY b NULLS LAST, d LIMIT 3", "SELECT d FROM t WHERE a IN (1, 3) ORDER BY b NULLS LAST, d", "SELECT a, b FROM t WHERE a IN (1, 3) AND d > 5 ORDER BY b DESC NULLS FIRST, d LIMIT 3",
			"UPDATE t SET c = c + 1 WHERE a IN (1, 3) AND b IN (4, 5)", "UPDATE t SET b = b + 1 WHERE a IN (1, 3) AND b IN (4, 5)", "UPDATE t SET d = -d WHERE d IN (5, 6)",
			"DELETE FROM t WHERE a IN (2, 4) AND b IN (1, 2, 3, 4)", "DELETE FROM t WHERE d IN (7, 800)", "DELETE FROM t WHERE a IN (1, 2, 3, 4, 5, 6, 7)"}},
		{"keys of all sizes", fill(512, 1000, abcd+"; CREATE INDEX tb ON t(b); CREATE INDEX tab ON t(a, b)", wide), []string{
			"SELECT a, d FROM t WHERE b > '0480'", "SELECT * FROM t WHERE a = 17", "SELECT b FROM t WHERE a > 990", "SELECT d FROM t WHERE a = 17 AND b > '02'", "SELECT count(*), max(d) FROM t WHERE a < 500",
			"UPDATE t SET d = 0 WHERE b > '0450'", "UPDATE t SET b = 'x' || b WHERE b < '0100'", "UPDATE t SET a = -a WHERE a > 700", "DELETE FROM t WHERE b > '0300' AND b < '0400'",
			"DELETE FROM t WHERE a > 100 AND a < 600", "DELETE FROM t WHERE b > '0200'", "DELETE FROM t WHERE a < 0", "DELETE FROM t WHERE a >= 0"}},
		{"entries on interior pages", fill(512, 600, "CREATE TABLE t(a, b, c, d); CREATE INDEX ta ON t(a)", "printf('%05d%0100d', i, 0), i % 3, i % 5, i"), []string{
			"DELETE FROM t WHERE a > '001' AND a < '002' AND b = 1", "DELETE FROM t WHERE a > '002' AND a < '004' AND c <> 2", "UPDATE t SET d = 1 WHERE a > '004' AND b = 2",
			"DELETE FROM t WHERE a > '0005' AND c = 1", "DELETE FROM t WHERE a < '00500'", "DELETE FROM t WHERE a > '0'"}},
		{"DISTINCT in the direction of ORDER BY", fill(1024, 50, "CREATE TABLE t(a TEXT, b TEXT NOT NULL COLLATE nocase, pad); CREATE INDEX i0 ON t(a, b COLLATE nocase DESC)", "i % 3, i % 4, i"), []string{
			"SELECT DISTINCT a, b FROM t WHERE a LIKE 'abc' ORDER BY a COLLATE nocase, rowid DESC", "SELECT DISTINCT a, b FROM t WHERE a LIKE 'abc' ORDER BY a COLLATE nocase, rowid",
			"SELECT DISTINCT a, b FROM t WHERE a LIKE 'abc' ORDER BY rowid DESC", "SELECT DISTINCT pad FROM t WHERE a = '1' ORDER BY rowid DESC"}},
		{"an empty index", abcd + "; CREATE INDEX ta ON t(a); CREATE INDEX tbc ON t(b, c DESC)", []string{
			"SELECT * FROM t WHERE a = 1", "SELECT * FROM t WHERE a < 1", "SELECT a FROM t WHERE a > 1", "SELECT a FROM t", "SELECT c FROM t WHERE b IN (1, 2) AND c IN (3, 4)",
			"SELECT DISTINCT a FROM t WHERE a < 5 ORDER BY a DESC", "UPDATE t SET a = 1 WHERE a = 2", "DELETE FROM t WHERE b = 1 AND c > 2"}},
		{"unique", fill(1024, 300, "CREATE TABLE t(a UNIQUE, b NOT NULL UNIQUE, c, d, UNIQUE(c, d))", "CASE WHEN i % 4 THEN i END, i, i % 20, CASE WHEN i % 6 THEN i END"), []string{
			"SELECT * FROM t WHERE a = 5", "SELECT * FROM t WHERE a IS NULL", "SELECT * FROM t WHERE a IS 5", "SELECT * FROM t WHERE b = 7 AND a = 7", "SELECT * FROM t WHERE c = 4 AND d = 44", "SELECT * FROM t WHERE c = 0 AND d IS NULL",
			"SELECT * FROM t WHERE d IS NULL AND c IN (0, 6, 12)", "SELECT * FROM t WHERE d IS 44 AND c IN (4, 6)",
			"SELECT * FROM t WHERE b = '7'", "SELECT * FROM t WHERE b = 7.0", "SELECT * FROM t WHERE b = NULL", "UPDATE t SET a = 5 WHERE b = 9", "UPDATE t SET b = b + 1000 WHERE b > 200", "UPDATE t SET b = b + 1 WHERE b > 10 AND b < 20",
			"UPDATE t SET b = 1 WHERE a = 7", "DELETE FROM t WHERE a = 5", "DELETE FROM t WHERE b = 1007", "DELETE FROM t WHERE c = 4 AND d = 64"}},
		{"affinities and collations", fill(512, 200, "CREATE TABLE t(a INT, b TEXT COLLATE rtrim, c REAL, d NUMERIC); CREATE INDEX ta ON t(a); CREATE INDEX tb ON t(b); CREATE INDEX tb2 ON t(b COLLATE nocase, a); CREATE INDEX tc ON t(c, d)",
			"i % 40, substr('Ab  ', 1, i % 5) || i % 9, i % 13 / 2.0, i"), []string{
			"SELECT * FROM t WHERE a = '7'", "SELECT * FROM t WHERE a = 7.5", "SELECT * FROM t WHERE a > '7x'", "SELECT * FROM t WHERE a < x'00' AND a > 38", "SELECT * FROM t WHERE b = 'Ab  '", "SELECT * FROM t WHERE b = 3",
			"SELECT * FROM t WHERE b COLLATE nocase = 'AB  4'", "SELECT * FROM t WHERE b COLLATE nocase = 'AB  4' AND a > '20'", "SELECT * FROM t WHERE c = '1.5' AND d > '100'", "SELECT * FROM t WHERE c = 1 AND d IN ('28', 2, 'x')",
			"SELECT c FROM t WHERE c > 5", "SELECT * FROM t WHERE c BETWEEN 1 AND '1.5'", "UPDATE t SET c = 1 WHERE a = '7'", "DELETE FROM t WHERE b = 7", "DELETE FROM t WHERE c >= '3'"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			n := comparePlans(t, c.setup, c.stmts)
			if n.refused > 0 || n.indexed == 0 {
				t.Errorf("%+v", n)
			}
			t.Logf("%+v", n)
		})
	}
}

// TestIndexReaders steps searches of an index while other statements of
// the connection write the table, and compares the rows with sqlite3's.
func TestIndexReaders(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *ixFrom; seed < *ixFrom+*ixSeeds; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			rnd := rand.New(rand.NewSource(int64(seed)))
			pick := func(s ...string) string { return s[rnd.Intn(len(s))] }
			num := func() int { return rnd.Intn(600) }
			key := func() string { return fmt.Sprintf("'%04d'", num()) }
			setup := fmt.Sprintf("PRAGMA page_size=%d; CREATE TABLE t(a INTEGER PRIMARY KEY, b, c, d); "+
				"WITH RECURSIVE s(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM s WHERE i < 300) "+
				"INSERT INTO t SELECT i, printf('%%04d%%0*d', i * 7 %% 600, %s, 0), i %% 9, i * 7 %% 600 FROM s; CREATE INDEX tb ON t(b%s); CREATE INDEX tcd ON t(c, d%s);",
				[]int{512, 1024, 4096}[rnd.Intn(3)], pick("1", "60", "i % 7 * 40"), pick("", " DESC"), pick("", " DESC"))
			where := func() string {
				return pick("b > "+key(), "b < "+key(), "b > "+key()+" AND b < "+key(), fmt.Sprintf("c = %d", rnd.Intn(9)), fmt.Sprintf("c = %d AND d > %d", rnd.Intn(9), num()),
					fmt.Sprintf("c IN (%d, %d)", rnd.Intn(9), rnd.Intn(9)), fmt.Sprintf("c IN (%d, %d) AND d < %d", rnd.Intn(9), rnd.Intn(9), num()), fmt.Sprintf("a > %d", num()/2), fmt.Sprintf("d %% 5 = %d", rnd.Intn(5)))
			}
			var script []string
			for i := range 3 {
				script = append(script, fmt.Sprintf("prepare r%d SELECT %s FROM t WHERE %s", i, pick("a, b", "b", "d, c", "*", "rowid, d"), where()))
			}
			for range 40 {
				switch rnd.Intn(5) {
				case 0:
					script = append(script, "exec "+pick("DELETE FROM t WHERE "+where(), fmt.Sprintf("DELETE FROM t WHERE a = %d", num()/2), "UPDATE t SET d = d + 1 WHERE "+where(), "UPDATE t SET b = 'x' WHERE "+where(),
						fmt.Sprintf("UPDATE t SET b = %s, c = %d WHERE a = %d", key(), rnd.Intn(9), num()/2), fmt.Sprintf("INSERT INTO t VALUES(NULL, %s, %d, %d), (NULL, %s, %d, %d)", key(), rnd.Intn(9), num(), key(), rnd.Intn(9), num())))
				default:
					for range 1 + rnd.Intn(12) {
						script = append(script, fmt.Sprintf("step r%d", rnd.Intn(3)))
					}
				}
			}
			runInterleave(t, interleaveCase{fmt.Sprintf("seed %d", seed), setup, script})
			if t.Failed() {
				t.Log(setup)
			}
		})
	}
}

// TestIndexWithoutRow: an entry whose row is missing from the table is an
// error once a column of the row is read.
func TestIndexWithoutRow(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	b := sqlitecli.NewDB(t, ".dbconfig defensive off\nCREATE TABLE t(a, b, c); CREATE INDEX ta ON t(a); INSERT INTO t VALUES(1, 1, 1), (2, 2, 2), (3, 3, 3);"+
		"PRAGMA writable_schema=1; CREATE TABLE keep AS SELECT * FROM sqlite_schema WHERE name = 'ta'; DELETE FROM sqlite_schema WHERE name = 'ta';"+
		"PRAGMA writable_schema=RESET; DELETE FROM t WHERE a = 2; PRAGMA writable_schema=1; INSERT INTO sqlite_schema SELECT * FROM keep;")
	data := readFile(t, b)
	for i, s := range []string{"SELECT b FROM t WHERE a > 0", "SELECT b FROM t WHERE a = 2", "SELECT a FROM t WHERE a > 0", "SELECT rowid, a FROM t WHERE a = 2", "SELECT rowid FROM t WHERE a = 2 AND b = 1",
		"UPDATE t SET b = 1 WHERE a = 2", "UPDATE t SET a = 1 WHERE a > 0", "UPDATE t SET a = 9 WHERE a = 2", "DELETE FROM t WHERE a = 2", "DELETE FROM t WHERE a > 0", "DELETE FROM t WHERE a > 0 AND b > 0"} {
		dir := t.TempDir()
		x, y := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
		writeFile(t, x, data)
		writeFile(t, y, data)
		var got, want string
		if strings.HasPrefix(s, "SELECT") {
			got, want = goSteps(t, x, "prepare r "+s+"\n"+strings.Repeat("step r\n", 4), 0), sqlitecli.Steps(t, y, "prepare r "+s+"\n"+strings.Repeat("step r\n", 4))
		} else {
			got = errString(goExec(x, s))
			_, want = sqlitecli.RunErr(t, y, cliPrelude+s+";\n")
		}
		if got != want {
			t.Errorf("%d %s:\n got  %s\n want %s", i, s, got, want)
		}
		if string(readFile(t, x)) != string(readFile(t, y)) {
			t.Errorf("%s: the files differ", s)
		}
	}
}

// TestIndexDamaged compares searches of indexes with a page that has some
// bytes changed. Only the start of the error is compared: this package goes
// on to say what is wrong.
func TestIndexDamaged(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	base := readFile(t, sqlitecli.NewDB(t, "PRAGMA page_size=512; CREATE TABLE t(a, b, c, d); CREATE INDEX tb ON t(b); CREATE INDEX tcd ON t(c, d DESC); "+
		"WITH RECURSIVE s(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM s WHERE i < 200) INSERT INTO t SELECT i, printf('%04d%0*d', i * 7 % 200, 1 + i % 5 * 150, 0), i % 9, i FROM s;"))
	var pages []int
	for at := 512; at < len(base); at += 512 {
		if base[at] == 2 || base[at] == 10 {
			pages = append(pages, at)
		}
	}
	detail := regexp.MustCompile(`(database disk image is malformed): .*`)
	for seed := range 24 {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			rnd := rand.New(rand.NewSource(int64(seed)))
			data := slices.Clone(base)
			at := pages[rnd.Intn(len(pages))]
			for range 1 + rnd.Intn(3) {
				o := rnd.Intn(512)
				if rnd.Intn(2) == 0 {
					o = rnd.Intn(40)
				}
				data[at+o] = byte(rnd.Intn(256))
			}
			for _, q := range []string{"SELECT a FROM t WHERE b > '0050'", "SELECT rowid FROM t WHERE b = '01000'", "SELECT * FROM t WHERE c IN (1, 5) AND d > 50", "SELECT d FROM t WHERE c = 3",
				"UPDATE t SET a = 0 WHERE b < '0100'", "DELETE FROM t WHERE c = 4", "UPDATE t SET c = c + 1 WHERE c = 2"} {
				dir := t.TempDir()
				x, y := filepath.Join(dir, "go.db"), filepath.Join(dir, "sqlite.db")
				writeFile(t, x, data)
				writeFile(t, y, data)
				script := "prepare r " + q + "\n" + strings.Repeat("step r\n", 210)
				got, want := detail.ReplaceAllString(goSteps(t, x, script, 0), "$1"), sqlitecli.Steps(t, y, script)
				if got != want {
					t.Errorf("%s:\n got  %s\n want %s", q, got, want)
				}
				if string(readFile(t, x)) != string(readFile(t, y)) {
					t.Errorf("%s: the files differ", q)
				}
			}
		})
	}
}
