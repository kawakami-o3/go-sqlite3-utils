package sqlite3utils_test

import (
	"encoding/hex"
	"flag"
	"fmt"
	"math/rand"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	sqlite "github.com/kawakami-o3/go-sqlite3-utils"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

var (
	planSeeds = flag.Int("planseeds", 150, "random schemas of TestIndexPlansRandom")
	planFrom  = flag.Int("planfrom", 0, "the first seed of TestIndexPlansRandom")
)

// indexPlan is a loop on an index in EXPLAIN QUERY PLAN.
var indexPlan = regexp.MustCompile(`(SEARCH|SCAN) \w+ USING (COVERING )?INDEX .*`)

// planCounts are the statements comparePlans compared: those coded with and
// without an index.
type planCounts struct{ indexed, other int }

// comparePlans checks each statement against sqlite3: it has the same
// opcodes, rows and errors. The SELECTs run first, then the others, which leave the
// same file.
func comparePlans(t *testing.T, setup string, stmts []string) (n planCounts) {
	t.Helper()
	b := sqlitecli.NewDB(t, setup)
	a := filepath.Join(t.TempDir(), "go.db")
	writeFile(t, a, readFile(t, b))
	script := cliPrelude
	for _, s := range stmts {
		script += ".print " + marker + "\nEXPLAIN QUERY PLAN " + s + ";\n.print " + marker + "\nEXPLAIN " + s + ";\n"
	}
	stdout, msgs := sqlitecli.RunBoth(t, b, script)
	if len(msgs) > 0 {
		t.Fatalf("sqlite3: %q\n%s", msgs, setup)
	}
	parts := strings.Split(stdout, marker+"\n")[1:]
	var reads, writes []string
	for i, s := range stmts {
		eqp := parts[2*i]
		var want []string
		for _, line := range splitLines(parts[2*i+1]) {
			f := strings.Split(line, unitSep)
			want = append(want, explainOp(f[1], f[7]))
		}
		got, err := goExplain(a, s)
		if err != nil {
			t.Errorf("%s: %v\n want %s\n%s", s, err, eqp, setup)
			continue
		}
		if indexPlan.MatchString(eqp) {
			n.indexed++
		} else {
			n.other++
		}
		if !slices.Equal(got, want) {
			t.Errorf("EXPLAIN %s\n got  %v\n want %v\n%s", s, got, want, setup)
		}
		if slices.Contains(want, "ResultRow") {
			reads = append(reads, s)
		} else {
			writes = append(writes, s)
		}
	}

	conn := openConn(t, a)
	script = ".bail off\n" + cliPrelude + ".mode quote\n.separator \"\\037\"\n"
	for _, s := range reads {
		script += ".print " + marker + "\n" + s + ";\n"
	}
	stdout, msgs = sqlitecli.RunBoth(t, b, script)
	if len(msgs) > 0 {
		t.Fatalf("sqlite3: %q\n%s", msgs, setup)
	}
	for i, part := range strings.Split(stdout, marker+"\n")[1:] {
		want := splitLines(part)
		for k, line := range want {
			want[k] = encodeQuoted(t, line)
		}
		_, got, err := queryConn(conn, reads[i])
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %v\n got  %d %v\n want %d %v\n%s", reads[i], err, len(got), got, len(want), want, setup)
		}
	}
	for _, s := range writes {
		_, want := sqlitecli.RunBoth(t, b, cliPrelude+s+";\n")
		if got := errString(conn.Exec(s)); got != strings.Join(want, "\n") {
			t.Errorf("%s: err = %q, want %q\n%s", s, got, want, setup)
		}
		if string(readFile(t, a)) != string(readFile(t, b)) {
			t.Fatalf("%s: the files differ\n%s", s, setup)
		}
	}
	return n
}

// encodeQuoted turns a row of the shell's quote mode into the form of encode.
func encodeQuoted(t *testing.T, line string) string {
	t.Helper()
	var vals []string
	for _, f := range strings.Split(line, unitSep) {
		var v sqlite.Value
		switch {
		case f == "NULL":
		case f[0] == '\'':
			v = sqlite.Value{Type: sqlite.Text, Bytes: []byte(strings.ReplaceAll(f[1:len(f)-1], "''", "'"))}
		case f[0] == 'x' || f[0] == 'X':
			b, err := hex.DecodeString(f[2 : len(f)-1])
			if err != nil {
				t.Fatalf("%q: %v", line, err)
			}
			v = sqlite.Value{Type: sqlite.Blob, Bytes: b}
		case strings.ContainsAny(f, ".e"):
			x, err := strconv.ParseFloat(f, 64)
			if err != nil {
				t.Fatalf("%q: %v", line, err)
			}
			v = sqlite.Value{Type: sqlite.Real, Float: x}
		default:
			x, err := strconv.ParseInt(f, 10, 64)
			if err != nil {
				t.Fatalf("%q: %v", line, err)
			}
			v = sqlite.Value{Type: sqlite.Integer, Int: x}
		}
		vals = append(vals, encode(v))
	}
	return strings.Join(vals, "|")
}

// planScript makes a random table with indexes, and statements for it.
func planScript(rnd *rand.Rand) (setup string, stmts []string) {
	pick := func(s ...string) string { return s[rnd.Intn(len(s))] }
	coll := func() string { return pick("", "", "", "", " COLLATE nocase", " COLLATE binary") }
	names := []string{"a", "b", "c", "d", "e"}[:2+rnd.Intn(4)]
	var indexed [][]string // the columns of each index
	keys := func() string {
		var s, cols []string
		defer func() { indexed = append(indexed, cols) }()
		for _, i := range rnd.Perm(len(names))[:1+rnd.Intn(min(4, len(names)))] {
			cols = append(cols, names[i])
			s = append(s, names[i]+coll()+pick("", "", "", " DESC"))
		}
		return strings.Join(s, ", ")
	}
	var defs []string
	ipk := false
	for i, n := range names {
		typ := pick("", "", "INT", "TEXT", "TEXT", "REAL", "NUMERIC", "BLOB", "VARCHAR", "VARCHAR(40)", "CHAR(3)", "BLOB(100)", "BLOB (9)", "VARCHAR(9000)")
		if i == 0 && rnd.Intn(3) == 0 {
			defs = append(defs, n+" INTEGER PRIMARY KEY")
			ipk = true
			continue
		}
		defs = append(defs, n+" "+typ+pick("", "", "", " NOT NULL", " UNIQUE", " UNIQUE NOT NULL")+coll())
	}
	// Columns that no statement and maybe no index names; from the 63rd on
	// they share a bit of colUsed.
	wide := rnd.Intn(8) == 0
	if wide {
		for i := range 60 {
			defs = append(defs, fmt.Sprintf("w%d", i))
		}
		defs = append(defs, "y", "z")
		names = append(names, "y", "z")
	} else if rnd.Intn(2) == 0 {
		defs = append(defs, "pad "+pick("", "TEXT", "CHAR(200)"))
	}
	if rnd.Intn(5) == 0 {
		defs = append(defs, "UNIQUE("+keys()+")")
	}
	setup = fmt.Sprintf("PRAGMA page_size=%d;\n", []int{512, 512, 1024, 4096}[rnd.Intn(4)]) + "CREATE TABLE t(" + strings.Join(defs, ", ") + ");\n"
	for i := range 1 + rnd.Intn(4) {
		setup += fmt.Sprintf("CREATE %sINDEX i%d ON t(%s);\n", pick("", "", "", "UNIQUE "), i, keys())
	}
	// The rows: values that the statements look for, and others that make
	// the trees grow, some with overflow pages. Those that break a
	// constraint are left out.
	long := pick("''", "''", "hex(zeroblob(100))", "hex(zeroblob(i % 7 * 90))")
	vals := []string{}
	for i := range names {
		k := []int{1, 3, 5, 7, 11, 13, 17}[rnd.Intn(7)]
		if i == 0 && ipk {
			vals = append(vals, fmt.Sprintf("(i * %d) %% 1009 - 3", k))
			continue
		}
		vals = append(vals, fmt.Sprintf("CASE i * %d %% %d WHEN 0 THEN 1 WHEN 1 THEN NULL WHEN 2 THEN 'abc' WHEN 3 THEN 'ab' || i || %s "+
			"WHEN 4 THEN i %% 9 WHEN 5 THEN x'01' WHEN 6 THEN CAST('ab' || i AS BLOB) WHEN 7 THEN 'ABc' || i %% 4 WHEN 8 THEN i / 2.0 WHEN 9 THEN '7' ELSE i END", k, 8+rnd.Intn(8), long))
	}
	setup += fmt.Sprintf("WITH RECURSIVE s(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM s WHERE i < %d) INSERT OR IGNORE INTO t(%s) SELECT %s FROM s;\n",
		[]int{1, 10, 100, 400}[rnd.Intn(4)], strings.Join(names, ", "), strings.Join(vals, ", "))
	col := func() string {
		if rnd.Intn(9) == 0 {
			return "rowid"
		}
		return names[rnd.Intn(len(names))]
	}
	val := func() string {
		return pick("1", "1", "5", "'abc'", "2.5", "NULL", "'7'", "1 + 1", "x'01'", "-1", "CAST('5' AS TEXT)", "CAST('5' AS INT)")
	}
	// rowValue is a comparison of row values, mostly of the columns of an index
	// in order.
	rowValue := func() string {
		cols := append(slices.Clone(indexed[rnd.Intn(len(indexed))]), "rowid")
		cols = cols[rnd.Intn(len(cols)-1):]
		for len(cols) < 3 || rnd.Intn(9) == 0 {
			cols = append(cols, col())
		}
		cols = cols[:2+rnd.Intn(2)]
		row := func() string {
			v := make([]string, len(cols))
			for i := range v {
				v[i] = val() + coll()
			}
			return "(" + strings.Join(v, ", ") + ")"
		}
		if rnd.Intn(9) == 0 {
			i := rnd.Intn(len(cols))
			cols[i] = pick("+"+cols[i], cols[i]+" COLLATE nocase", "1")
		}
		l, op := "("+strings.Join(cols, ", ")+")", pick("=", "IS", "<", "<=", ">", ">=", "<>")
		switch rnd.Intn(6) {
		case 0:
			return l + " BETWEEN " + row() + " AND " + row()
		case 1:
			return row() + " " + op + " " + l
		}
		return l + " " + op + " " + row()
	}
	var term func(depth int) string
	term = func(depth int) string {
		c := col()
		switch rnd.Intn(21) {
		case 0, 1, 2, 3:
			return c + " = " + val() + coll()
		case 4:
			return c + pick(" > ", " >= ") + val()
		case 5:
			return c + pick(" < ", " <= ") + val()
		case 6:
			return c + " BETWEEN " + val() + " AND " + val()
		case 7, 8:
			return c + " IN (" + strings.Join([]string{val(), val(), val(), val(), val()}[:2+rnd.Intn(4)], ", ") + ")"
		case 9:
			return c + " IS NULL"
		case 10:
			return c + " IS NOT NULL"
		case 11:
			return c + " LIKE " + pick("'ab%'", "'abc'", "'%a'", "'a_c%'")
		case 12:
			return c + " GLOB " + pick("'ab*'", "'abc'", "'?a'")
		case 13:
			return c + pick(" = ", " IS ", " > ") + col()
		case 14:
			return c + " IS " + val()
		case 15:
			return c + pick(" <> ", " + 1 = ") + val()
		case 16, 17, 18:
			return rowValue()
		}
		if depth == 0 {
			return "+" + c + " = " + val()
		}
		var alts []string
		for range 2 + rnd.Intn(2) {
			alt := term(depth - 1)
			if rnd.Intn(3) == 0 {
				alt = "(" + alt + " AND " + term(depth-1) + ")"
			}
			alts = append(alts, alt)
		}
		return "(" + strings.Join(alts, " OR ") + ")"
	}
	where := func(p int) string {
		if rnd.Intn(p) == 0 {
			return ""
		}
		s := []string{term(1)}
		for rnd.Intn(5) < 3 && len(s) < 5 {
			s = append(s, term(1))
		}
		return " WHERE " + strings.Join(s, " AND ")
	}
	list := func(f func() string) string {
		s := []string{f()}
		for rnd.Intn(2) == 0 && len(s) < 4 {
			s = append(s, f())
		}
		return strings.Join(s, ", ")
	}
	order := func() string {
		return list(func() string {
			return col() + coll() + pick("", "", " DESC") + pick("", "", "", " NULLS LAST", " NULLS FIRST")
		})
	}
	for len(stmts) < 60 {
		s := ""
		switch rnd.Intn(12) {
		case 0:
			s = "DELETE FROM t" + where(1000)
		case 1:
			s = "UPDATE t SET " + names[rnd.Intn(len(names))] + " = " + pick("1", col()) + where(6)
		case 2:
			s = "SELECT " + pick("count(*)", "count("+col()+")", "min("+col()+")", "max("+col()+")", "max("+col()+"), "+col(), "count(DISTINCT "+col()+")", "sum("+col()+"), count(*)") + " FROM t" + where(2)
		case 3:
			s = "SELECT " + pick("count(*)", "min("+col()+")", "count(DISTINCT "+col()+")") + ", " + col() + " FROM t" + where(2) + " GROUP BY " + list(col)
			s += pick("", "", " ORDER BY "+order(), " HAVING count(*) > 1", " HAVING "+col()+" = 1", " HAVING "+rowValue())
		case 4, 5:
			s = "SELECT DISTINCT " + list(col) + " FROM t" + where(2) + pick("", "", " ORDER BY "+order(), " LIMIT 5")
		default:
			s = "SELECT " + pick("*", list(col), list(col), "1") + " FROM t" + where(4)
			if rnd.Intn(2) == 0 {
				s += " ORDER BY " + order()
			}
			s += pick("", "", " LIMIT 1", " LIMIT 10")
		}
		stmts = append(stmts, s)
	}
	return setup, stmts
}

// TestIndexPlansRandom compares random statements on random tables with
// indexes.
func TestIndexPlansRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *planFrom; seed < *planFrom+*planSeeds; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			setup, stmts := planScript(rand.New(rand.NewSource(int64(seed))))
			t.Logf("%+v", comparePlans(t, setup, stmts))
		})
	}
}

// TestIndexPlans compares plans that the random statements rarely reach.
func TestIndexPlans(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	// 70 columns.
	wide := "c0"
	for i := 1; i < 70; i++ {
		wide += fmt.Sprintf(", c%d", i)
	}
	cases := []struct {
		name, setup string
		stmts       []string
	}{
		// whereShortCut leaves out a unique index of more than three columns.
		{"four unique columns", "CREATE TABLE t(a UNIQUE, b, c, d); CREATE UNIQUE INDEX t4 ON t(a, b, c, d); CREATE TABLE u(a, b, c UNIQUE, d); CREATE UNIQUE INDEX u3 ON u(a, b, c);",
			[]string{"SELECT * FROM t WHERE a = 1 AND b = 1 AND c = 1 AND d = 1", "SELECT * FROM u WHERE a = 1 AND b = 1 AND c = 1"}},
		// With an IN, all columns of a unique index equal is not one row.
		{"IN and a unique index", "CREATE TABLE t(id INTEGER PRIMARY KEY, a NOT NULL, b NOT NULL, c); CREATE UNIQUE INDEX tab ON t(a, b);",
			[]string{"UPDATE t SET id = 5 WHERE a IN (1, 2) AND b = 1", "UPDATE t SET id = 5 WHERE a = 1 AND b = 1", "UPDATE t SET c = 5 WHERE a IN (1, 2) AND b = 1", "UPDATE t SET id = 5 WHERE a = 1"}},
		// An IN on the rowid used for two columns of the index.
		{"one IN twice", "CREATE TABLE t(a INTEGER PRIMARY KEY, b TEXT UNIQUE, c REAL); CREATE UNIQUE INDEX i0 ON t(a);",
			[]string{"SELECT 1 FROM t WHERE a IN (1, '7', '7', '7') ORDER BY a COLLATE nocase, rowid", "SELECT 1 FROM t WHERE a IN (1, '7', '7', '7')"}},
		// An index on every column holds those from the 63rd on for a
		// statement that is not a SELECT too.
		{"many columns", "CREATE TABLE t(" + wide + "); CREATE INDEX tall ON t(c69, " + strings.TrimSuffix(wide, ", c69") + "); CREATE TABLE u(" + wide + ", x); CREATE INDEX uall ON u(c69, c68, c1); CREATE UNIQUE INDEX u65 ON u(c65);",
			[]string{"UPDATE t SET rowid = 1 WHERE c69 = 1 AND c68 = 2", "SELECT c68 FROM t WHERE c69 = 1", "UPDATE u SET rowid = 1 WHERE c69 = 1 AND c68 = 2",
				"SELECT c68 FROM u WHERE c69 = 1", "SELECT c67 FROM u WHERE c69 = 1", "SELECT c1, rowid FROM u", "SELECT c65 FROM u", "SELECT c65 FROM u WHERE c65 = 1"}},
		// Text widths: the narrower of two equal indexes.
		{"widths", "CREATE TABLE t(a, v VARCHAR(400), w VARCHAR, x BLOB(9999999999), y TEXT(1), z CLOB(400)); CREATE INDEX av ON t(a, v); CREATE INDEX aw ON t(a, w); CREATE INDEX ay ON t(a, y); CREATE INDEX ax ON t(a, x); CREATE INDEX az ON t(a, z);",
			[]string{"SELECT * FROM t WHERE a = 1", "SELECT count(*) FROM t", "SELECT a FROM t", "SELECT a, v FROM t", "SELECT a, z FROM t WHERE a > 1"}},
		{"widest", "CREATE TABLE t(a, v VARCHAR(2000), w VARCHAR(4000)); CREATE INDEX av ON t(a, v); CREATE INDEX aw ON t(a, w);",
			[]string{"SELECT * FROM t WHERE a = 1"}},
		{"names", "CREATE TABLE \"t x\"(\"a b\" UNIQUE, c); CREATE INDEX \"i 1\" ON \"t x\"(c, \"a b\");",
			[]string{"SELECT * FROM \"t x\" AS q WHERE \"a b\" = 1", "SELECT * FROM \"t x\" AS q WHERE c = 1 AND \"a b\" > 3"}},
		// IS NULL on a NOT NULL column is false in each branch of an OR.
		{"false in an OR", "CREATE TABLE t(a INTEGER PRIMARY KEY, b NOT NULL, c); CREATE INDEX tc ON t(c, b);",
			[]string{"DELETE FROM t WHERE (b IS NULL AND a > 3) OR a = 5", "DELETE FROM t WHERE (a = 7 AND rowid IS NULL) OR a = 5"}},
		// A range on a row value takes the next columns of the index that are
		// compared as they are ordered, and the rowid after them only when its
		// comparison has a collation.
		{"row value ranges", "CREATE TABLE t(a, b INT, c TEXT COLLATE nocase, id INTEGER PRIMARY KEY); CREATE INDEX abc ON t(a, b, c); CREATE INDEX cb ON t(c, b DESC, a); CREATE INDEX bi ON t(b, id);" +
			"INSERT INTO t VALUES(1, 1, 'a', 1), (1, 2, 'B', 2), (1, NULL, 'b', 3), (2, 1, 'A', 4), (2, 2, NULL, 5), (NULL, 2, 'c', 6), (1, 2, 'b', 7), (1, 2, 'C', 8);",
			[]string{"SELECT * FROM t WHERE (a, b) > (1, 1)", "SELECT * FROM t WHERE (a, b, c) >= (1, 2, 'B') AND (a, b) < (2, 2)", "SELECT * FROM t WHERE (1, 2, 'b') < (a, b, c)", "SELECT * FROM t WHERE (a, b, c) <= (1, 2, 'b' COLLATE binary)", "SELECT * FROM t WHERE (1, 2, 'b' COLLATE binary) >= (a, b, c)",
				"SELECT * FROM t WHERE a = 1 AND (b, c) > (1, 'b')", "SELECT * FROM t WHERE a = 1 AND (b, c, id) > (2, 'b', 2)", "SELECT * FROM t WHERE a = 1 AND (b, c, id) > (2, 'b', 2 COLLATE binary)", "SELECT * FROM t WHERE a = 1 AND (b, c, id, a) > (2, 'b', '2' COLLATE binary, 3)",
				"SELECT * FROM t WHERE (c, b) > ('a', 1)", "SELECT id FROM t WHERE (b, id) > (1, 2 COLLATE binary)", "SELECT id FROM t WHERE (b, a) > (1, 0)", "SELECT * FROM t WHERE (a, b) > (1, 'x')", "SELECT * FROM t WHERE (a, b) > (1, CAST(1 AS TEXT))", "SELECT * FROM t WHERE (a, b) > (NULL, 1)", "SELECT * FROM t WHERE (a, b) > (1, NULL)",
				"SELECT * FROM t WHERE (a, b) > (1, 1) ORDER BY a DESC, b DESC", "SELECT * FROM t WHERE (a, b) BETWEEN (1, 2) AND (2, 1) ORDER BY a DESC",
				"SELECT * FROM t WHERE (id, a) > (2, 1)", "SELECT * FROM t WHERE (id, a) < (7, 2)", "SELECT * FROM t WHERE (id, a) < (7, 2) ORDER BY id DESC", "SELECT * FROM t WHERE ('b' COLLATE nocase, 'b' COLLATE binary) > (c, c COLLATE nocase)", "SELECT * FROM t WHERE (2, 1) <= (id, a) AND (id, a) <= (7, 2) ORDER BY id DESC", "SELECT * FROM t WHERE id = 2 AND (2, 1) <= (id, a)",
				"SELECT * FROM t WHERE (a, b) = (1, 2)", "SELECT * FROM t WHERE (a, b, id) IS (1, 2, 7)", "SELECT * FROM t WHERE (a, b) = (1, 2) OR (c, b) = ('a', 1)", "SELECT * FROM t WHERE (a, b) = (1, 2) AND (c = 'b' OR id = 2)", "SELECT * FROM t WHERE (a, b) > (1, 2) AND (c = 'b' OR id = 2)", "SELECT * FROM t WHERE (a, b) = (b, a)",
				"DELETE FROM t WHERE (a, b) = (1, 2) AND id > 7", "UPDATE t SET b = 9 WHERE (a, b) >= (2, 1)"}},
		// The branches of an OR loop do not take the terms of a row value, and an
		// expression on a column is not the column.
		{"row values beside an OR", "CREATE TABLE t(a TEXT, b, c); CREATE INDEX ba ON t(b, a); INSERT INTO t VALUES('x', 1, 1), ('y', 1, 2), ('x', 2, 1);",
			[]string{"SELECT * FROM t WHERE (c, +a) = (1, 'x') AND (b = 1 OR rowid = 3)", "SELECT * FROM t WHERE (c, +a) > (0, 'x') AND (b = 1 OR rowid = 3)", "SELECT * FROM t WHERE (b, CAST(a AS TEXT)) > (1, 'x')", "SELECT * FROM t WHERE (b, a) > (1, 'x')"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			comparePlans(t, c.setup, c.stmts)
		})
	}
}

// TestTermTablesPlans has terms whose right side reads the table itself or one
// of the query around it, which an index can use or not.
func TestTermTablesPlans(t *testing.T) {
	requirePinned(t)
	setup := `CREATE TABLE ti(k INTEGER PRIMARY KEY, a INT, b INT, c TEXT COLLATE nocase, d REAL);
CREATE INDEX i1 ON ti(a, b, c);
CREATE INDEX i2 ON ti(b DESC, a DESC);
CREATE INDEX i3 ON ti(c, d);
CREATE TABLE t(a INT, b INT, c TEXT, d REAL, k INT);
INSERT INTO ti VALUES(1,1,1,'b',1.0),(2,1,2,'B',2.5),(3,2,2,'1',NULL),(4,NULL,5,'ab',5.0),(5,5,5,NULL,0.0);
INSERT INTO t SELECT a, b, c, d, k FROM ti;`
	comparePlans(t, setup, []string{
		"SELECT b, c FROM ti WHERE a IN (b, 1) AND c > '1'",
		"SELECT b FROM ti WHERE a = 1 AND a = b",
		"SELECT b FROM ti WHERE a = b AND b = 2 ORDER BY a",
		"SELECT k FROM ti WHERE a = b OR c = 'b'",
		"SELECT max(rowid) FROM ti WHERE c = a AND k IN (2, 5)",
		"SELECT (SELECT min(a) FROM ti AS i WHERE i.a = ti.b OR ti.d = i.a) FROM ti",
		"SELECT (SELECT k FROM ti AS i WHERE i.b = ti.c AND i.a = i.b) FROM ti",
		"SELECT (SELECT count(*) FROM (SELECT b AS p, d AS q FROM t WHERE b = ti.b LIMIT 9) AS s WHERE s.p = 2) FROM ti",
		"UPDATE ti SET c = a WHERE k >= a AND d IN (b, 1)",
		"DELETE FROM ti WHERE (c >= 'z' OR d = 0) AND (c = 1 OR a BETWEEN 1 AND 5)",
	})
}
