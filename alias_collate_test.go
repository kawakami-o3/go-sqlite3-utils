package sqlite3utils_test

import "testing"

// TestAliasCollate compares uses of an alias of an expression with a COLLATE:
// the COLLATE counts where the alias is compared or sorted by itself, and not
// in an expression around it.
func TestAliasCollate(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	comparePlans(t, flattenSetup, []string{
		"SELECT a COLLATE nocase AS x FROM w WHERE ('' || x) = 'b'",
		"SELECT a COLLATE nocase AS x FROM w WHERE x = 'b'",
		"SELECT a COLLATE nocase AS x FROM w WHERE 'b' = x",
		"SELECT a COLLATE nocase AS x FROM w WHERE ('' || a COLLATE nocase) = 'b'",
		"SELECT a COLLATE nocase AS x FROM w WHERE ('' || x COLLATE nocase) = 'b'",
		"SELECT a COLLATE nocase AS x FROM w WHERE +x = 'b'",
		"SELECT a COLLATE nocase AS x FROM w WHERE CAST(x AS TEXT) = 'b'",
		"SELECT a COLLATE nocase AS x FROM w ORDER BY '' || x, c DESC",
		"SELECT a COLLATE nocase AS x FROM w ORDER BY x, c DESC",
		"SELECT a COLLATE nocase AS x FROM w ORDER BY 1 COLLATE binary",
		"SELECT a AS x FROM w ORDER BY 1 COLLATE nocase, c DESC",
		"SELECT a COLLATE nocase AS x, count(*) FROM w GROUP BY x",
		"SELECT a COLLATE nocase AS x, count(*) FROM w GROUP BY '' || x",
		"SELECT a COLLATE nocase AS x, count(*) FROM w GROUP BY '' || x HAVING '' || x = 'b'",
		"SELECT DISTINCT a COLLATE nocase AS x FROM w WHERE '' || x > 'A'",
		"SELECT a COLLATE nocase AS x FROM w WHERE ('' || x) IN ('b', 'c', 'd')",
		"SELECT a COLLATE nocase AS x FROM w WHERE x IN ('b', 'c', 'd')",
		"SELECT a COLLATE nocase AS x FROM w WHERE 'b' IN (x, c)",
		"SELECT a COLLATE nocase AS x FROM w WHERE ('' || x) BETWEEN 'a' AND 'c'",
		"SELECT a COLLATE nocase AS x FROM w WHERE x BETWEEN 'a' AND 'c'",
		"SELECT a COLLATE nocase AS x FROM w WHERE CASE x WHEN 'b' THEN 1 END",
		"SELECT a COLLATE nocase AS x FROM w WHERE CASE '' || x WHEN 'b' THEN 1 END",
		"SELECT a COLLATE nocase AS x FROM w WHERE CASE WHEN c THEN x ELSE a END = 'b'",
		"SELECT a COLLATE nocase AS x FROM w WHERE CASE WHEN c THEN a COLLATE nocase ELSE a END = 'b'",
		"SELECT a COLLATE nocase AS x FROM w WHERE (x, c) = ('b', 1)",
		"SELECT a COLLATE nocase AS x FROM w WHERE (x, c) < ('b', 2)",
		"SELECT a COLLATE nocase AS x FROM w WHERE ('' || x, c) = ('b', 1)",
		"SELECT a COLLATE binary AS b0 FROM t WHERE c + 1 = b0 OR c",
		"SELECT a COLLATE nocase AS x FROM w WHERE x = 'b' OR x = 'x'",
		"SELECT a COLLATE nocase AS x FROM w WHERE '' || x = 'b' OR c = 5",
		"SELECT b COLLATE nocase AS x FROM t WHERE x = 'b' OR x = 'x'",
		"SELECT b COLLATE binary AS x FROM t WHERE x = 'b' OR x = 'x'",
		"SELECT c COLLATE binary AS x FROM t WHERE x = a",
		"SELECT c COLLATE binary AS x FROM t WHERE x = 1 AND a = x",
		"SELECT c COLLATE nocase AS x FROM t WHERE c = b AND b = 'x' AND x > 0",
		"SELECT * FROM (SELECT a COLLATE nocase AS x FROM w) WHERE '' || x = 'b'",
		"SELECT * FROM (SELECT a COLLATE nocase AS x FROM w) WHERE x = 'b'",
		"SELECT * FROM (SELECT a COLLATE nocase AS x FROM w LIMIT 3) WHERE '' || x = 'b'",
		"SELECT * FROM (SELECT '' || a COLLATE nocase AS x FROM w) WHERE x = 'b'",
		"SELECT * FROM (SELECT a COLLATE nocase AS y, '' || a AS x FROM w) WHERE x = 'b' AND y || x > 'B'",
		"SELECT a COLLATE nocase AS x FROM w WHERE (SELECT '' || x = 'b')",
		"SELECT a COLLATE nocase AS x FROM w WHERE (SELECT x = 'b')",
		"SELECT a COLLATE nocase AS x FROM w WHERE (SELECT max(b) FROM t WHERE x || b = 'bb')",
		"SELECT 1 COLLATE nocase AS a0 WHERE (SELECT 1 FROM t WHERE a0 AND c + 1 = c OR NOT 1)",
		"SELECT m AS x, '' || m FROM v3 WHERE '' || m = 'B' OR x = 'b'",
		"SELECT max('' || a COLLATE nocase) AS x FROM w HAVING x = 'X '",
		"SELECT max(a COLLATE nocase) AS x, min(a) FROM w HAVING '' || x > 'a'",
		"SELECT b AS x FROM t WHERE b LIKE 'B%' OR x LIKE 'x%'",
		"SELECT a FROM w WHERE a LIKE 'B%'",
		"SELECT b FROM t WHERE b LIKE 'B%'",
		"SELECT b COLLATE binary AS x FROM t WHERE NOT (x = 'b') AND x IS NOT NULL",
		"SELECT -(a COLLATE nocase) AS x FROM w WHERE x || a = '0b'",
		"SELECT a COLLATE nocase AS x FROM w WHERE x NOT NULL AND '' || x >= 'b'",
		"SELECT count(DISTINCT '' || a) AS n, a COLLATE nocase AS x FROM w GROUP BY x HAVING x || '' < 'c'",
		// An explicit COLLATE does count in the operators around it.
		"SELECT a FROM w WHERE (a COLLATE nocase, c) = ('b', 1) OR c + 1 = c",
		"SELECT a FROM w WHERE '' || a COLLATE nocase BETWEEN 'a' COLLATE binary AND 'c' COLLATE binary",
		"SELECT x FROM e WHERE (x COLLATE binary, 1) = (y, 1) AND x = 5",
		"SELECT x FROM e WHERE (x COLLATE binary, y) = (y, 1)",
	})
}
