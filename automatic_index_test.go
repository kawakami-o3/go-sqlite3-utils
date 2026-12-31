package sqlite3utils_test

import (
	"flag"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

// autoIndexSetup has views that sqlite3 runs as co-routines, and one of more
// columns than a Bitmask has bits.
func autoIndexSetup() string {
	var cols []string
	for i := range 70 {
		cols = append(cols, fmt.Sprintf("k + %d AS c%d", i%3, i))
	}
	return `CREATE TABLE o(x INTEGER PRIMARY KEY, y TEXT, z REAL);
	INSERT INTO o VALUES (1, 'a', 1), (2, 'B', 2), (3, 'b', 2.5), (4, NULL, NULL), (5, '2', 3);
	CREATE TABLE s(k INT, s TEXT COLLATE nocase, r REAL, v);
	INSERT INTO s VALUES (1, 'a', 1, 'a'), (1, 'A', 1, 2), (2, 'b', 2.5, 'B'), (2, 'B', 3, NULL), (3, '2', 2, x'62'), (NULL, NULL, NULL, 1), (3, 'abcdefghij', 2.5, 'abcdefghij');
	CREATE TABLE p(i INTEGER PRIMARY KEY, a INT, b TEXT, c REAL, UNIQUE(b, a));
	INSERT INTO p SELECT NULL, k, s, r FROM s;
	CREATE VIEW g AS SELECT k, s, r, v, count(*) AS n FROM s GROUP BY k, s, r, v;
	CREATE VIEW d AS SELECT DISTINCT k, s, r, v FROM s;
	CREATE VIEW wide AS SELECT DISTINCT ` + strings.Join(cols, ", ") + ` FROM s;`
}

func TestAutomaticIndex(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	stmts := []string{
		// The outer row is compared with a column of the index.
		"SELECT x, (SELECT n FROM g WHERE k = 2) FROM o", "SELECT x, (SELECT v FROM d WHERE k = o.x) FROM o", "SELECT x, (SELECT v FROM d WHERE o.x = k AND r > 1) FROM o", "SELECT x, (SELECT count(*) FROM d WHERE k = o.x) FROM o", "SELECT x, (SELECT v FROM d WHERE k IS o.x) FROM o", "SELECT x, (SELECT r FROM d WHERE k IS NULL) FROM o",
		// Several terms, two on one column, one on no column.
		"SELECT x, (SELECT v FROM d WHERE k = o.x AND s = o.y) FROM o", "SELECT x, (SELECT v FROM d WHERE k = o.x AND k = 2) FROM o", "SELECT x, (SELECT v FROM d WHERE k = 1 AND k = o.x AND r = o.z) FROM o", "SELECT x, (SELECT v FROM d WHERE k = o.x AND s = r) FROM o", "SELECT x, (SELECT v FROM d WHERE k = o.x AND o.y = 'a') FROM o", "SELECT x, (SELECT v FROM d WHERE k = o.x AND (r > 1 OR s = 'a')) FROM o", "SELECT x, (SELECT v FROM d WHERE k = o.x AND (r > o.x OR s = 'a')) FROM o", "SELECT x, (SELECT v FROM d WHERE k = o.x AND 1) FROM o",
		// A subquery in a term keeps it out of the partial index.
		"SELECT x, (SELECT v FROM d WHERE k = 2 AND r > (SELECT min(r) FROM s)) FROM o", "SELECT x, (SELECT v FROM d WHERE k = 2 AND r IN (SELECT r FROM s)) FROM o", "SELECT x, (SELECT v FROM d WHERE k = 2 AND r IN (1, 2, 2.5, 3)) FROM o",
		// Collations: only BINARY has a Bloom filter.
		"SELECT x, (SELECT k FROM d WHERE s = o.y) FROM o", "SELECT x, (SELECT k FROM d WHERE v = o.y) FROM o", "SELECT x, (SELECT k FROM d WHERE v = o.y COLLATE nocase) FROM o", "SELECT x, (SELECT k FROM d WHERE s = o.y COLLATE binary) FROM o", "SELECT x, (SELECT k FROM d WHERE v COLLATE rtrim = o.y AND k = o.x) FROM o", "SELECT x, (SELECT k FROM d WHERE v = 'abcdefghij') FROM o",
		// Affinities, and REAL columns.
		"SELECT x, (SELECT k FROM d WHERE r = o.x) FROM o", "SELECT x, (SELECT r FROM d WHERE r = o.z) FROM o", "SELECT x, (SELECT r FROM d WHERE k = o.y) FROM o", "SELECT x, (SELECT r FROM d WHERE k = '2') FROM o", "SELECT x, (SELECT r FROM d WHERE s = 2) FROM o", "SELECT x, (SELECT 'r' || r FROM d WHERE k = 2) FROM o", "SELECT x, (SELECT 1 FROM g WHERE n = '1') FROM o", "SELECT x, (SELECT k FROM d WHERE v = x'62') FROM o", "SELECT x, (SELECT v FROM d WHERE k = NULL) FROM o",
		// The query around the index.
		"SELECT x, (SELECT v FROM d WHERE k = o.x ORDER BY v DESC) FROM o", "SELECT x, (SELECT v FROM d WHERE k = o.x ORDER BY k) FROM o", "SELECT x, (SELECT max(r) FROM d WHERE k = o.x) FROM o", "SELECT x, (SELECT min(r) FROM d WHERE k = o.x) FROM o", "SELECT x, (SELECT DISTINCT s FROM d WHERE k = o.x LIMIT 1 OFFSET 1) FROM o", "SELECT x, (SELECT sum(r) FROM d WHERE k = o.x GROUP BY s) FROM o", "SELECT x, (SELECT group_concat(v) FROM d WHERE k = o.x) FROM o", "SELECT x, (SELECT count(DISTINCT s) FROM d WHERE k = o.x) FROM o",
		"SELECT x FROM o WHERE x IN (SELECT k FROM d WHERE r = o.z)", "SELECT x FROM o WHERE x NOT IN (SELECT k FROM g WHERE n = 1 AND r = o.z)", "SELECT x, EXISTS (SELECT 1 FROM d WHERE k = o.x) FROM o", "SELECT x, (SELECT (SELECT r + d.r FROM s WHERE k = d.k) FROM d WHERE k = o.x) FROM o", "SELECT x, (SELECT (SELECT max(r + d.r) FROM g WHERE k = d.k) FROM d WHERE k = o.x) FROM o", "SELECT x FROM o WHERE (SELECT k FROM d WHERE k = o.x) ORDER BY (SELECT r FROM d WHERE k = o.x)",
		// The columns that are not read are in the index too, but for those past
		// the 63rd.
		"SELECT x, (SELECT q FROM (SELECT DISTINCT k, s, r AS q, v FROM s) WHERE k = o.x) FROM o", "SELECT x, (SELECT 1 FROM (SELECT DISTINCT k, s FROM s) WHERE k = o.x) FROM o", "SELECT x, (SELECT q FROM (SELECT k, s AS q, v FROM s LIMIT 5) AS z WHERE k = o.x) FROM o", "SELECT x, (SELECT m FROM (SELECT k, max(r) AS m FROM s GROUP BY k) WHERE k = o.x) FROM o",
		"SELECT x, (SELECT c5 FROM wide WHERE c0 = 2) FROM o", "SELECT x, (SELECT c69 FROM wide WHERE c0 = 2) FROM o", "SELECT x, (SELECT c62 FROM wide WHERE c65 = 2) FROM o", "SELECT x, (SELECT c69 FROM wide WHERE c65 = 2 AND c66 = 2) FROM o", "SELECT x, (SELECT c69 FROM (SELECT * FROM wide LIMIT 9) WHERE c0 = 2) FROM o", "SELECT x, (SELECT c1 FROM (SELECT * FROM wide LIMIT 9) WHERE c63 = 2) FROM o", "SELECT x, (SELECT c1 FROM (SELECT * FROM wide LIMIT 9) WHERE c62 = 2) FROM o",
		// A table has one only with a DISTINCT in FROM, and an OR that is one =.
		"SELECT x, (SELECT count(*) FROM (SELECT DISTINCT v FROM s WHERE k = 2 OR 2 = k)) FROM o", "SELECT x, (SELECT count(*) FROM (SELECT DISTINCT v, rowid FROM s WHERE k = 2 OR 2 = k)) FROM o", "SELECT x, (SELECT sum(q) FROM (SELECT DISTINCT r + rowid AS q FROM s WHERE k = 1 OR 1 = k)) FROM o", "SELECT x, (SELECT sum(q) FROM (SELECT DISTINCT c + i AS q FROM p WHERE a = 2 OR 2 = a)) FROM o", "SELECT x, (SELECT sum(q) FROM (SELECT DISTINCT r AS q FROM s WHERE (k = 2 OR 2 = k) AND r > 1)) FROM o", "SELECT x, (SELECT count(*) FROM (SELECT DISTINCT v FROM s WHERE k = 99 OR 99 = k)) FROM o", "SELECT x, (SELECT group_concat(b) FROM (SELECT DISTINCT b, c FROM p WHERE (a = 2 OR 2 = a) AND i > 1)) FROM o", "SELECT x, (SELECT count(*) FROM (SELECT DISTINCT a, c FROM p WHERE b = 'b' OR 'b' = b)) FROM o", "SELECT x, (SELECT count(*) FROM (SELECT DISTINCT c FROM p WHERE (b = 'b' OR 'b' = b) AND (a = 2 OR 2 = a))) FROM o", "SELECT x, (SELECT count(*) FROM (SELECT DISTINCT y FROM (SELECT * FROM o WHERE 0) WHERE z = 2 OR 2 = z)) FROM o", "SELECT x, (SELECT max(k) FROM d WHERE (2 = s OR s = 2) ORDER BY s) FROM o",
	}
	setup := autoIndexSetup()
	comparePlans(t, setup, stmts)

	db, n := sqlitecli.NewDB(t, setup), 0
	for _, s := range stmts {
		if ops, err := goExplain(db, s); err != nil {
			t.Errorf("%s: %v", s, err)
		} else if strings.Contains(fmt.Sprint(ops), "OpenAutoindex") {
			n++
		}
	}
	if n < len(stmts)/2 {
		t.Errorf("only %d of %d statements have an automatic index", n, len(stmts))
	}
}

var (
	autoFrom  = flag.Int("autofrom", 0, "first seed of TestAutomaticIndexRandom")
	autoSeeds = flag.Int("autoseeds", 4, "number of seeds of TestAutomaticIndexRandom")
)

// TestAutomaticIndexRandom compares subqueries that search a co-routine.
func TestAutomaticIndexRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *autoFrom; seed < *autoFrom+*autoSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			g := rand.New(rand.NewSource(int64(seed)))
			pick := func(s ...string) string { return s[g.Intn(len(s))] }
			col := func() string { return pick("k", "k", "s", "r", "v") }
			value := func() string { return pick("o.x", "o.x", "o.y", "o.z", "1", "2", "'b'", "2.5", "NULL") }
			var stmts []string
			for range 100 {
				var where []string
				for range 1 + g.Intn(3) {
					l, r := col()+pick("", "", "", " COLLATE nocase", " COLLATE binary"), value()
					if g.Intn(4) == 0 {
						l, r = r, l
					}
					where = append(where, pick(l+" = "+r, l+" = "+r, l+" = "+r, l+" IS "+r, col()+pick(" > ", " <> ")+value(), "("+l+" = "+r+" OR "+col()+" = 2)", col()+" IS NOT NULL", col()+" = "+col(), col()+" IN (1, 'b', 2.5)"))
				}
				either := func(col, v string) string { return "(" + col + " = " + v + " OR " + v + " = " + col + ")" }
				table := "(SELECT DISTINCT " + pick("+rowid AS k, s, r, v", "k, s, r, v", "k, 1 AS s, r, 2 AS v", "1 AS k, s, 1 AS r, +rowid AS v") + " FROM s WHERE " + either(pick("k", "k", "r", "s", "v"), pick("1", "2", "'b'", "2.5")) + pick("", " AND "+either(col(), "2"), " AND "+col()+" > 1") + ")"
				from := pick("s", table, table, "d", "g", "g", "(SELECT DISTINCT * FROM s)", "(SELECT * FROM s LIMIT 6)", "(SELECT DISTINCT v, r, s, k FROM s WHERE k > 0)", "(SELECT k, s, max(r) AS r, v FROM s GROUP BY k, s)")
				sub := "SELECT " + pick(col(), col(), "count(*)", "max("+col()+")", "DISTINCT "+col(), col()+" || "+col()) + " FROM " + from + " WHERE " + strings.Join(where, " AND ") + pick("", " ORDER BY "+col(), " ORDER BY "+col()+" DESC, "+col(), " GROUP BY "+col())
				stmts = append(stmts, pick("SELECT x, ("+sub+") FROM o", "SELECT x, ("+sub+") FROM o", "SELECT x FROM o WHERE x IN ("+sub+")", "SELECT x FROM o ORDER BY ("+sub+"), x"))
			}
			comparePlans(t, autoIndexSetup(), stmts)
		})
	}
}
