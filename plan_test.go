package sqlite3utils_test

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// planSetup is a table whose rowid is an INTEGER PRIMARY KEY, with 60 rows.
const planSetup = `CREATE TABLE t(a INTEGER PRIMARY KEY, b, c);
	WITH RECURSIVE s(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM s WHERE i < 60)
	INSERT INTO t SELECT i, i % 7, 'x' || (i % 5) FROM s;`

// orEq is n rowid equalities joined by OR, on odd rowids.
func orEq(n int) string {
	var alts []string
	for i := 0; i < n; i++ {
		alts = append(alts, fmt.Sprintf("a = %d", 2*i+1))
	}
	return strings.Join(alts, " OR ")
}

// TestRowidPlans compares queries whose loop sqlite3 chooses by cost among
// a full scan, a rowid range, a rowid IN loop and one search per OR
// alternative, with sqlite3, opcodes included. Both the OR loop and the
// others must occur.
func TestRowidPlans(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, planSetup)
	var queries []string
	// ORed equalities become an IN loop below 11 alternatives and from 17
	// to 35 but 18; the costs differ with an ORDER BY, DISTINCT or LIMIT.
	mods := []string{"", " ORDER BY a", " ORDER BY a DESC", " ORDER BY b", " ORDER BY b LIMIT 3", " LIMIT 2"}
	for _, n := range []int{2, 10, 11, 16, 17, 18, 19, 35, 36} {
		for _, m := range mods {
			queries = append(queries,
				"SELECT b FROM t WHERE "+orEq(n)+m,
				"SELECT DISTINCT c FROM t WHERE "+orEq(n)+m)
		}
	}
	for _, w := range []string{
		"a IN (1, 2)",
		"a IN (5, 3, 1, 3)",
		"a IN (1, 'x', 2.5, NULL, '7')",
		"a IN (1, 2, 3) AND a > 1",
		"a IN (1, 2, 3) AND a BETWEEN 1 AND 2",
		"a IN (1, 2, 3) AND b IN (1, 2)",
		"a IN (1, 2, 3) AND c LIKE 'x1%'",
		"a IN (1, 2, 3) AND a IN (2, 3)",
		"a > 0 AND a IN (1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20)",
		"a > 1 AND a < 10",
		"a BETWEEN 2 AND 5",
		"a > 1 OR a < -5",
		"a = 1 OR b = 2",
		"(a = 1 OR a = 2) AND a > 5",
		"(a = 1 OR b = 2) AND a > 5",
		"(a = 1 OR b = 2) AND a IN (1, 2, 3)",
		"(a > 5 AND b = 1) OR a = 3",
		"(a = 1 AND b = 2) OR (a = 3 AND c = 'x4')",
		"a = 1 OR (a = 2 AND (a = 3 OR a = 4))",
		"a IN (1, 2, 3) OR a IN (4, 5)",
		"(a = 1 OR a = 2) AND (a = 3 OR a = 4)",
		"a = 1 OR a = 2 COLLATE nocase",
		"a = '1' OR a = 2",
		"a IS 1 OR a IS 2",
		"a = 1 OR a = 1",
		"a = 1 OR a = b",
		"a = 1 OR c IS NOT NULL",
		"b = 1 AND (a = 1 OR a = 2)",
		"a = 3 OR a = 4 OR a = 5 OR a = 6 OR a > 50",
		// The OR loop, with the other terms pushed into each branch.
		"a < 3 OR a > 55",
		"a < 10 OR a < 20",
		"a < 3 OR a > 55 OR a = 30",
		"(a < 3 OR a > 55) AND c IN ('x1', 'x2', 'x3')",
		"(a < 3 OR a > 55) AND c IN ('x1', 'x2')",
		"(a < 3 OR a > 55) AND c LIKE 'x1%'",
		"(a < 3 OR a > 55) AND b BETWEEN 1 AND 4",
		"(a < 3 OR a > 55) AND c IS NOT NULL",
		"(a < 3 OR a > 55) AND b = c",
		"(a < 3 OR a > 55) AND (b = 1 OR c = 'x2')",
		"(a < 3 OR a > 55) AND a < 58",
		"(a < 3 OR a > 55) AND b IN (1, 2, 3) AND c IN ('x1', 'x2', 'x3')",
		"a < 3 OR a IN (7, 8, 9)",
		"a < 3 OR (a > 50 AND b = 2)",
		"a < 3 OR (a > 50 AND (a = 55 OR a > 57))",
		"(a < 3 OR a > 55) AND 1",
	} {
		for _, m := range []string{"", " ORDER BY a", " ORDER BY a DESC", " ORDER BY b", " ORDER BY a NULLS LAST", " ORDER BY a DESC LIMIT 1"} {
			queries = append(queries, "SELECT b FROM t WHERE "+w+m, "SELECT DISTINCT a, c FROM t WHERE "+w+m)
		}
	}
	// With an ORDER BY, the terms a loop leaves lower its row estimate
	// (whereLoopOutputAdjust), which moves the IN or OR choice.
	queries = append(queries,
		"SELECT b FROM t WHERE a > 25 AND b IN (1,2) AND (a = 115 OR a = 273 OR a = 278 OR a = 258 OR a = 169 OR a = 115 OR a = 100 OR a = 123 OR a = 206 OR a = 117 OR a = 103 OR a = 266 OR a = 253 OR a = 183 OR a = 15 OR a = 15 OR a = 144 OR a = 242) AND b IS NULL ORDER BY b",
		"SELECT DISTINCT c FROM t WHERE (a = 105 OR a = 248 OR a = 1 OR a = 246 OR a = 177 OR a = 44 OR a = 62 OR a = 199 OR a = 103 OR a = 245 OR a = 92 OR a = 223 OR a = 171 OR a = 45 OR a = 203 OR a = 238 OR a = 206 OR a = 44) AND (a > 60 OR a < 3) AND b = 1 LIMIT 5")
	for _, m := range []string{" LIMIT 3", " LIMIT 2 OFFSET 3", " ORDER BY c LIMIT 2 OFFSET 1"} {
		queries = append(queries, "SELECT b FROM t WHERE (a < 5 OR a > 55)"+m)
	}
	var multiOr, other atomic.Int32
	t.Run("q", func(t *testing.T) {
		for i, q := range queries {
			t.Run(fmt.Sprintf("%03d", i), func(t *testing.T) {
				t.Parallel()
				want := cliQuery(t, db, q)
				or := false
				for _, op := range want.ops {
					or = or || op == "RowSetTest"
				}
				if or {
					multiOr.Add(1)
				} else {
					other.Add(1)
				}
				diffQuery(t, db, q)
			})
		}
	})
	if multiOr.Load() == 0 || other.Load() == 0 {
		t.Errorf("OR loops %d, others %d: both kinds of plan are expected", multiOr.Load(), other.Load())
	}
}
