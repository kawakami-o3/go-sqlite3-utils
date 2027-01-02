package sqlite3utils_test

import (
	"flag"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

var (
	formatFrom  = flag.Int("formatfrom", 0, "first seed of TestFormatRandom")
	formatSeeds = flag.Int("formatseeds", 4, "number of seeds of TestFormatRandom")
)

// formatSetup adds to stringSetup: r has numbers near where their rendering
// changes.
const formatSetup = stringSetup + `
	CREATE TABLE r(v);
	INSERT INTO r VALUES (0.5), (1.5), (2.5), (0.05), (0.04), (0.004), (0.005), (0.0005), (9.5), (9.995), (99.995), (999999.5), (1234567.891), (123456789012.0), (1e15), (1e16), (1e17), (1e18), (1e20), (1e21), (1.7976931348623157e308), (5e-324), (2.2250738585072014e-308), (0.1), (0.3), (49.47), (1e-4), (1e-5), (0.00012345), (-0.0004), (-0.5), (-1234.5), (-1e100), (123456789.987654321), (4503599627370496.5), (4503599627370495.5), (-4503599627370497.0), (0.1 + 0.2), (1.0 / 3), (2.0 / 3), (100), (999), (1000), (-1000), (11), (12), (13), (21), (22), (23), (111), (112), (1e999), (-1e999), (1.005), (2.675), (1e23), (9007199254740993), (99999999999999999), (0.99999999999999999), (0.999999999999);`

var formatVerbs = strings.Split("d i u r x X o p f e E g G c s z q Q w j J n % T S y", " ")

// showValues is a query of the values of a column x that sel selects, with the
// bytes that the shell does not print.
func showValues(sel string) string {
	return "WITH c(x) AS MATERIALIZED (SELECT " + sel + ") SELECT hex(x), typeof(x), hex(quote(x)) FROM c"
}

// TestFormat compares printf(), format() and round().
func TestFormat(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	var stmts []string
	run := func(name string) {
		list := stmts
		stmts = nil
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			comparePlans(t, formatSetup, list)
		})
	}
	add := func(f string, args ...any) {
		stmts = append(stmts, showValues(fmt.Sprintf(f, args...)))
	}
	flags := []string{"", "-", "+", " ", "#", "!", "0", ",", "l", "ll", "#!", "#+", "0,", "-0", "0+", "!,", "#0", "+!0,"}
	for _, verb := range formatVerbs {
		var columns []string
		for _, size := range []string{"", "12", ".0", ".1", ".3", "9.2", "3.5", "30.20"} {
			for _, f := range flags {
				if strings.HasPrefix(f, "l") {
					columns = append(columns, "%"+size+f+verb)
				} else {
					columns = append(columns, "%"+f+size+verb)
				}
			}
		}
		for _, table := range []string{"n", "s", "r"} {
			add("printf('<%s>'%s) FROM %s", strings.Join(columns, "|"), strings.Repeat(", v", len(columns)), table)
		}
		run("verb " + verb)
	}
	for _, f := range []string{"%*d", "%-*d", "%.*f", "%*.*f", "%*.*s", "%!.*g", "%.*s", "%*.3lld", "%.*c", "%0*.*d"} {
		if strings.Count(f, "*") == 1 {
			add("printf('<%s>', p.i, n.v, 7) FROM p, n WHERE p.i < 100 AND p.i > -100", f)
		}
		add("format('<%s>', p.i, p2.i, n.v, 7) FROM p, n, p AS p2 WHERE p.i < 100 AND p.i > -100 AND p2.i < 100 AND p2.i > -100 AND n.rowid %% 4 = 0", f)
	}
	run("widths")
	for _, f := range []string{"", "%", "%%", "a%", "%5", "%-", "%.", "%l", "%ll", "%5.", "%*", "%.*", "a%yb%d", "%5l.3d", "%d%d%d%d", "%s%s%s%s", "%4294967301d|", "%.4294967298f|", "%2147483648d|", "é%c%5c%-5c|%.3c|%7.3c|%-7.3c|", "%lld %llu %lf", "%#p %#X", "%- +#!0,8d|", "%.3.4d", "%5*d"} {
		if strings.Contains(f, "*") {
			add("printf('%s', i, v, v) FROM n, p WHERE i < 100 AND i > -100", f) // no text of gigabytes
		} else {
			add("printf('%s', v, v, v) FROM n", f)
		}
		add("printf('%s')", f)
		add("printf('%s', 'あい', 'é', 'x', 1, 2, 3, 4, 5)", f)
	}
	run("odd formats")
	add("printf(v, 1, 2, 3) FROM n")
	add("printf(v, v) FROM s")
	add("printf()")
	add("printf('%%%%d %%%%s', -9223372036854775808, -9223372036854775808)")
	add("printf('%%%%*d|%%%%.*d', -2147483648, 5, -2147483648, 6)")
	add("printf('%%*d|%%.*d|%%-*d', 4294967301, 1, 4294967299, 2, -4294967301, 3)")
	add("printf('%%c|%%.2c|%%9c', x, x, x) FROM (SELECT CAST(x'f09f9880808080' AS TEXT) AS x)")
	add("printf('%%j|%%J|%%#q|%%#Q', x, x, x, x) FROM (SELECT char(1, 7, 8, 9, 10, 11, 12, 13, 14, 31, 127) AS x)")
	add("round(1.5e-31, 31)")
	add("round(v) FROM n")
	add("round(v) FROM r")
	add("round(v, i) FROM r, p")
	add("round(v, i) FROM s, p")
	add("round(r.v, n.v) FROM r, n")
	for i := range 31 {
		add("round(v, %d) FROM r", i)
	}
	stmts = append(stmts,
		"SELECT printf('%d-%s', a, b), round(c, 1), format('%.2f', c) FROM t WHERE printf('%s', b) = 'abc' ORDER BY printf('%03d', a)", "SELECT printf('%d', a), count(*) FROM t GROUP BY printf('%d', a)", "SELECT printf('%d', 3), a FROM t", "UPDATE t SET b = printf('%05d', id), d = round(c)", "SELECT length(printf('%*d', 1000000, 5)), length(printf('%.*f', 1000000, 5)), length(printf('%.1000000c', 'é'))",
		"CREATE INDEX tf ON t(printf('%d', a), round(c))", "CREATE INDEX tg ON t(a) WHERE round(c) > 1",
	)
	run("other")
}

// TestFormatRandom compares printf() with random formats.
func TestFormatRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *formatFrom; seed < *formatFrom+*formatSeeds; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			rnd := rand.New(rand.NewSource(int64(seed)))
			setup := formatSetup + "CREATE TABLE b(v);\n"
			for range 200 {
				setup += fmt.Sprintf("INSERT INTO b VALUES (%.*ge%d);\n", 1+rnd.Intn(18), (rnd.Float64()-0.5)*10, rnd.Intn(40)-20)
			}
			var stmts []string
			for range 300 {
				var f strings.Builder
				n := 1 + rnd.Intn(3)
				for range n {
					f.WriteString("|%")
					for range rnd.Intn(4) {
						f.WriteByte("-+ #!0,"[rnd.Intn(7)])
					}
					if rnd.Intn(2) == 0 {
						fmt.Fprint(&f, 1+rnd.Intn(40))
					}
					if rnd.Intn(2) == 0 {
						fmt.Fprintf(&f, ".%d", rnd.Intn(45))
					}
					f.WriteString(formatVerbs[rnd.Intn(len(formatVerbs)-3)])
				}
				stmts = append(stmts, showValues(fmt.Sprintf("printf('%s'%s) FROM %s", f.String(), strings.Repeat(", v", n), []string{"n", "s", "r", "b", "b"}[rnd.Intn(5)])))
			}
			comparePlans(t, setup, stmts)
		})
	}
}

// TestFormatErrors compares the errors of values that are too long, and of
// calls.
func TestFormatErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, stringSetup)
	for _, s := range []string{
		"SELECT printf('%.*d', 1000000000, 1)", "SELECT printf('%1000000000d', 1)", "SELECT printf('%.2000000000c', 'a')", "SELECT printf('%2000000000c', 'a')", "SELECT printf('%2000000000s', 'a')", "SELECT printf('%2000000000f', 1)", "SELECT printf('%2000000000j', 1)", "SELECT printf('%,.750000000d', 1)",
		"SELECT randomblob(1000000001)", "SELECT round()", "SELECT round(1, 2, 3)", "SELECT random(1)", "SELECT randomblob()", "SELECT changes(1)", "SELECT total_changes(1)", "SELECT last_insert_rowid(1)", "SELECT sqlite_version(1)", "SELECT sqlite_source_id(1)",
		"CREATE INDEX i ON t(random())", "CREATE INDEX i ON t(changes())", "CREATE INDEX i ON t(a) WHERE a > random()", "CREATE INDEX i ON t(sqlite_version())",
	} {
		_, want := sqlitecli.RunErr(t, db, cliPrelude+"BEGIN; "+s+"; ROLLBACK;\n")
		if got := errString(goExec(db, s)); got != want || want == "" {
			t.Errorf("%s: err = %q, want %q", s, got, want)
		}
	}
}

// TestVaryingFunctions compares the plans of the functions that may return
// another value at each call. Their own values are not shown where they are
// random.
func TestVaryingFunctions(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	stmts := []string{"SELECT sqlite_version(), sqlite_source_id()", "SELECT a, sqlite_version() FROM t WHERE sqlite_version() > '3'", "SELECT length(randomblob(a)), length(randomblob(-1)), length(randomblob(100)) FROM t WHERE a > -5"}
	for _, f := range []string{"changes()", "total_changes()", "last_insert_rowid()", "(random() IS NULL)", "length(randomblob(3))"} {
		for _, s := range []string{
			"SELECT %s", "SELECT typeof(%s), %[1]s FROM t", "SELECT a, %s FROM t WHERE %[1]s = 0", "SELECT a FROM t WHERE a = %s", "SELECT a FROM t WHERE a > %s AND b > 'a'", "SELECT a FROM t WHERE a IN (%s, 1, 2)", "SELECT a FROM t WHERE %s IN (0, 3)", "SELECT a, b FROM t ORDER BY %s, a", "SELECT %s AS k, a FROM t ORDER BY k, a", "SELECT %s AS k, a FROM t ORDER BY %[1]s, a",
			"SELECT %s, count(*) FROM t GROUP BY %[1]s", "SELECT %s AS k, count(*) FROM t GROUP BY k", "SELECT b, count(*) FROM t GROUP BY b HAVING %s = 0", "SELECT b, max(a + %s) FROM t GROUP BY b", "SELECT DISTINCT %s FROM t", "SELECT max(%s) FROM t", "SELECT count(*) FROM t WHERE %s = 0",
			"SELECT * FROM (SELECT a, %s AS k FROM t) WHERE k = 0", "SELECT * FROM (SELECT a, %s AS k FROM t LIMIT 3) WHERE k = 0 AND a > 1", "SELECT * FROM (SELECT b, %s AS k FROM t GROUP BY b) WHERE k = 0", "SELECT x.k, x.k FROM (SELECT %s AS k FROM t) AS x", "SELECT * FROM t JOIN u ON t.a = u.z AND %s = 0", "SELECT * FROM t LEFT JOIN u ON t.a = u.z AND %s = 0", "SELECT * FROM t LEFT JOIN u ON t.a = u.z WHERE %s = 0",
			"SELECT a, (SELECT %s) FROM t", "SELECT a FROM t WHERE EXISTS (SELECT 1 FROM u WHERE u.z = t.a AND %s = 0)", "SELECT a, (SELECT max(z) FROM u WHERE z > %s) FROM t", "SELECT a FROM t WHERE a IN (SELECT z + %s FROM u)", "WITH c AS (SELECT a, %s AS k FROM t) SELECT x.a, y.k FROM c AS x, c AS y WHERE x.a = y.a", "SELECT a FROM t UNION SELECT %s ORDER BY 1", "SELECT a FROM t LIMIT 1 + %s", "VALUES (%s), (%[1]s)",
			"INSERT INTO u(y) VALUES (%s), (%[1]s)", "INSERT INTO u(y, z) SELECT b, %s FROM t", "INSERT INTO u(y) SELECT %s FROM u", "UPDATE t SET d = %s", "UPDATE t SET d = %s WHERE a = 1", "UPDATE t SET id = id + 10 + %s", "DELETE FROM t WHERE a > %s", "DELETE FROM t WHERE %s = 0", "SELECT CASE %s WHEN 0 THEN 'a' ELSE 'b' END, iif(%[1]s, 1, 2), coalesce(NULL, %[1]s) FROM t", "SELECT %s BETWEEN 0 AND 1, %[1]s IS NULL, NOT %[1]s FROM t", "SELECT (a, %s) = (1, 0), (a, %[1]s) < (2, 0) FROM t",
		} {
			if !strings.HasPrefix(s, "SELECT") && !strings.HasPrefix(s, "VALUES") && !strings.HasPrefix(s, "WITH") {
				// comparePlans runs the writes on one connection here and on
				// one each in sqlite3, which count differently.
				stmts = append(stmts, fmt.Sprintf(s, "("+f+" IS NULL)"))
				continue
			}
			stmts = append(stmts, fmt.Sprintf(s, f))
		}
	}
	comparePlans(t, scalarSetup, stmts)
}
