package sqlite3utils_test

import (
	"flag"
	"fmt"
	"math/rand"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

var (
	planSeeds = flag.Int("planseeds", 150, "random schemas of TestIndexPlansRandom")
	planFrom  = flag.Int("planfrom", 0, "the first seed of TestIndexPlansRandom")
)

// indexPlan is a loop on an index in EXPLAIN QUERY PLAN, and in the refusal
// of a statement for which this package chose it.
var indexPlan = regexp.MustCompile(`(SEARCH|SCAN) \w+ USING (COVERING )?INDEX .*`)

// comparePlans checks each statement against sqlite3: one for which sqlite3
// uses an index is refused with that plan, and another has its opcodes. It
// returns how many had an index, had none, and were refused without one.
func comparePlans(t *testing.T, setup string, stmts []string) (indexed, coded, refused int) {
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
	for i, s := range stmts {
		eqp := parts[2*i]
		var plans, want []string
		for _, line := range splitLines(eqp) {
			if p := indexPlan.FindString(line); p != "" {
				plans = append(plans, p)
			}
		}
		for _, line := range splitLines(parts[2*i+1]) {
			f := strings.Split(line, unitSep)
			want = append(want, explainOp(f[1], f[7]))
		}
		got, err := goExplain(a, s)
		msg := strings.TrimPrefix(errString(err), "unsupported: ")
		switch {
		case indexPlan.MatchString(msg):
			indexed++
			if !slices.Contains(plans, msg) {
				t.Errorf("%s\n got  %s\n want %s\n%s", s, msg, eqp, setup)
			}
		case plans != nil:
			t.Errorf("%s\n got  no index (%v)\n want %s\n%s", s, err, eqp, setup)
		case err == nil:
			coded++
			if !slices.Equal(got, want) {
				t.Errorf("EXPLAIN %s\n got  %v\n want %v\n%s", s, got, want, setup)
			}
		case strings.HasPrefix(err.Error(), "unsupported: "):
			refused++
		default:
			t.Errorf("%s: %v\n%s", s, err, setup)
		}
	}
	return indexed, coded, refused
}

// planScript makes a random table with indexes, and statements for it.
func planScript(rnd *rand.Rand) (setup string, stmts []string) {
	pick := func(s ...string) string { return s[rnd.Intn(len(s))] }
	coll := func() string { return pick("", "", "", "", " COLLATE nocase", " COLLATE binary") }
	names := []string{"a", "b", "c", "d", "e"}[:2+rnd.Intn(4)]
	keys := func() string {
		var s []string
		for _, i := range rnd.Perm(len(names))[:1+rnd.Intn(min(4, len(names)))] {
			s = append(s, names[i]+coll()+pick("", "", "", " DESC"))
		}
		return strings.Join(s, ", ")
	}
	var defs []string
	for i, n := range names {
		typ := pick("", "", "INT", "TEXT", "TEXT", "REAL", "NUMERIC", "BLOB", "VARCHAR", "VARCHAR(40)", "CHAR(3)", "BLOB(100)", "BLOB (9)", "VARCHAR(9000)")
		if i == 0 && rnd.Intn(3) == 0 {
			defs = append(defs, n+" INTEGER PRIMARY KEY")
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
	setup = "CREATE TABLE t(" + strings.Join(defs, ", ") + ");\n"
	for i := range 1 + rnd.Intn(4) {
		setup += fmt.Sprintf("CREATE %sINDEX i%d ON t(%s);\n", pick("", "", "", "UNIQUE "), i, keys())
	}
	col := func() string {
		if rnd.Intn(9) == 0 {
			return "rowid"
		}
		return names[rnd.Intn(len(names))]
	}
	val := func() string {
		return pick("1", "1", "5", "'abc'", "2.5", "NULL", "'7'", "1 + 1", "x'01'", "-1", "CAST('5' AS TEXT)", "CAST('5' AS INT)")
	}
	var term func(depth int) string
	term = func(depth int) string {
		c := col()
		switch rnd.Intn(18) {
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
			s += pick("", "", " ORDER BY "+order(), " HAVING count(*) > 1", " HAVING "+col()+" = 1")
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

// TestIndexPlansRandom compares the plans of random statements on random
// tables with indexes.
func TestIndexPlansRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *planFrom; seed < *planFrom+*planSeeds; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			setup, stmts := planScript(rand.New(rand.NewSource(int64(seed))))
			indexed, coded, refused := comparePlans(t, setup, stmts)
			t.Logf("%d with an index, %d without, %d refused", indexed, coded, refused)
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
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			comparePlans(t, c.setup, c.stmts)
		})
	}
}
