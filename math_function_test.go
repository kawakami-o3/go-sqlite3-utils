package sqlite3utils_test

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// mathSetup adds numbers to scalarSetup: m has those around which the
// functions change, and g a range of them.
const mathSetup = scalarSetup + `
	CREATE TABLE m(v); INSERT INTO m VALUES (0.5), (-0.5), (0.9999999), (-0.9999999), (0.99999999999), (0.999), (-0.97), (1.0000001), (2), (3), (8), (10), (100), (1000), (1e5), (1e15), (1e22), (1e-3), (1e-5), (1e-300), (5e-324), (1.7976931348623157e308), (9e999), (-9e999), (4503599627370495.5), (-4503599627370495.5), (1.9999999999999998), (-1.5), (0.1), (0.3), (3.141592653589793), (1.5707963267948966), (90), (180), (360), (-45), (709), (710), (711), (-745), (-746), (1023), (1024), (-1074), (-1075), (19), (7), (-7), ('2.5'), ('1e400'), (' -3.5 ');
	CREATE TABLE h(v, w); WITH RECURSIVE c(i, r) AS (SELECT 1, 12345 UNION ALL SELECT i + 1, (r * 1103515245 + 12345) % 2147483648 FROM c WHERE i < 3000) INSERT INTO h SELECT CAST(r % 1000003 / 1000.0 || 'e' || (i % 41 - 20) AS REAL), (r % 9973 - 4986) / 100.0 FROM c;
	CREATE TABLE g(v); WITH RECURSIVE c(i) AS (SELECT -300 UNION ALL SELECT i + 1 FROM c WHERE i < 300) INSERT INTO g SELECT i * 0.0371 FROM c;
`

var (
	exactMath   = []string{"ceil(%s)", "ceiling(%s)", "floor(%s)", "trunc(%s)", "sqrt(%s)", "radians(%s)", "degrees(%s)"}
	inexactMath = []string{"acos(%s)", "acosh(%s)", "asin(%s)", "asinh(%s)", "atan(%s)", "atanh(%s)", "cos(%s)", "cosh(%s)", "exp(%s)", "ln(%s)", "log(%s)", "log10(%s)", "log2(%s)", "sin(%s)", "sinh(%s)", "tan(%s)", "tanh(%s)"}
)

// TestMath compares the functions whose values do not depend on the C
// library, the types of the others, and the plans.
func TestMath(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	var stmts []string
	for _, table := range []string{"n", "m", "g"} {
		for _, f := range exactMath {
			stmts = append(stmts, showValues(fmt.Sprintf(f, "v")+" FROM "+table))
		}
		for _, f := range inexactMath {
			stmts = append(stmts, fmt.Sprintf("SELECT quote(v), typeof("+f+") FROM %s", "v", table))
		}
	}
	for _, tables := range []string{"n AS a, n AS b", "m AS a, n AS b", "n AS a, m AS b", "m AS a, m AS b"} {
		stmts = append(stmts, showValues("mod(a.v, b.v) FROM "+tables))
		for _, f := range []string{"pow", "power", "atan2", "log"} {
			stmts = append(stmts, fmt.Sprintf("SELECT quote(a.v), quote(b.v), typeof(%s(a.v, b.v)) FROM %s", f, tables))
		}
	}
	comparePlans(t, mathSetup, append(stmts,
		"SELECT pi(), pi() = 3.141592653589793, sin(0), cos(0), exp(0), ln(1), tan(0), atan(0), pow(2, 10), power(0, 0), pow(2, -1), atan2(0, 1)",
		"SELECT a, CAST(log10(x) AS INT), log10(x) = a FROM (SELECT id - 1 AS a, CAST('1e' || (id - 1) AS REAL) AS x FROM t)",
		"SELECT log10(1e22) = 22, log(1000) = 3, log10(1e-5) = -5, log2(1024) = 10, log2(0.125) = -3, pow(10, 15) = 1e15",
		"SELECT ceil(a), floor(c) FROM t WHERE ceil(c) > 1 ORDER BY floor(c), a", "SELECT floor(a / 2.0), count(*) FROM t GROUP BY floor(a / 2.0)", "SELECT a FROM t WHERE c > sqrt(2)", "SELECT max(trunc(c)) FROM t",
		"CREATE INDEX tm ON t(floor(c), sqrt(a))", "CREATE INDEX tp ON t(a) WHERE trunc(c) > 1", "UPDATE t SET d = ceil(c), c = mod(a, 3)", "INSERT INTO u(x, y) SELECT sqrt(id), typeof(sin(a)) FROM t",
	))
	db := sqlitecli.NewDB(t, mathSetup)
	for _, s := range []string{"SELECT pi(1)", "SELECT log()", "SELECT log(1, 2, 3)", "SELECT pow(1)", "SELECT sin()", "SELECT mod(1)", "SELECT ceil(1, 2)"} {
		_, want := sqlitecli.RunErr(t, db, cliPrelude+s+";\n")
		if got := errString(goExec(db, s)); got != want || want == "" {
			t.Errorf("%s: err = %q, want %q", s, got, want)
		}
	}
}

// TestMathValues compares the values that sqlite3 leaves to the C library,
// which may differ in the last digits.
func TestMathValues(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, mathSetup)
	compare := func(x, from string) {
		limit := 1e-15
		if strings.HasPrefix(x, "sin(") || strings.HasPrefix(x, "cos(") || strings.HasPrefix(x, "tan(") {
			limit = 6e-15 // near a zero
		}
		sql := fmt.Sprintf("SELECT coalesce(printf('%%!.17g', %s), 'NULL') FROM %s", x, from)
		got, want := strings.Fields(goLinesIn(db, sql)), strings.Fields(cliLines(t, db, sql))
		if len(got) != len(want) || len(want) < 10 {
			t.Errorf("%s: %d values, want %d", sql, len(got), len(want))
			return
		}
		for i := range want {
			g, _ := strconv.ParseFloat(got[i], 64)
			w, _ := strconv.ParseFloat(want[i], 64)
			if got[i] != want[i] && !(math.Abs(g-w) <= limit*math.Abs(w)) {
				t.Errorf("%s from %s: value %d = %s, want %s", x, from, i, got[i], want[i])
			}
		}
	}
	for _, f := range []string{"exp(w)", "sinh(w)", "cosh(w)", "tanh(w)", "atan(v)", "asinh(v)", "acosh(v)", "ln(v)", "log10(v)", "log2(v)", "pow(v, w)", "pow(w, w)", "pow(v, 3)", "log(v, abs(w))", "atan2(v, w)", "asin(w / 50)", "acos(w / 50)", "atanh(w / 50)", "sin(w)", "cos(w)"} {
		compare(f, "h")
	}
	for _, from := range []string{"n", "m", "g"} {
		for _, f := range inexactMath {
			compare(fmt.Sprintf(f, "v"), from)
		}
	}
	for _, f := range []string{"pow", "power", "atan2", "log"} {
		for _, from := range []string{"n AS a, n AS b", "m AS a, m AS b", "m AS a, g AS b", "g AS a, n AS b"} {
			compare(f+"(a.v, b.v)", from)
		}
	}
}
