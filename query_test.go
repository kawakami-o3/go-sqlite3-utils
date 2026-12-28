package sqlite3utils_test

import (
	"encoding/hex"
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sqlitecli"
)

var (
	versionOnce sync.Once
	cliVersion  string
	cliOptions  string
)

// requirePinned skips the test unless the reference sqlite3 is the pinned
// release built with the default options: opcode sequences, and some
// values (text to REAL), differ between releases and builds.
func requirePinned(t *testing.T) {
	t.Helper()
	versionOnce.Do(func() {
		cliVersion = sqlitecli.Version(t)
		if cliVersion == sqlitecli.Pinned {
			cliOptions = sqlitecli.OptionsDiff(t)
		}
	})
	if cliVersion != sqlitecli.Pinned {
		t.Skipf("sqlite3 is %s, the differential tests need %s (set $SQLITE3; see scripts/build-sqlite.sh)", cliVersion, sqlitecli.Pinned)
	}
	if cliOptions != "" {
		t.Skipf("sqlite3 is not the default build of %s (%s); build one with scripts/build-sqlite.sh", sqlitecli.Pinned, cliOptions)
	}
}

// unitSep separates fields in the CLI output; it appears in no column name
// or encoded value.
const unitSep = "\x1f"

const marker = "--marker--"

// cliPrelude configures the shell: double-quoted strings are identifiers
// only (the build default differs between builds), list output separated
// by unitSep.
const cliPrelude = ".output /dev/null\n.dbconfig dqs_dml off\n.dbconfig dqs_ddl off\n.output stdout\n" +
	".mode list\n.separator \"\\037\"\n.explain off\n"

// cliResult is what sqlite3 does with a query.
type cliResult struct {
	cols, rows, ops []string
	err             string
}

func splitLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// cliQuery runs sql on sqlite3 and collects its column names, rows (in the
// form of encode), opcodes and error message.
func cliQuery(t *testing.T, db, sql string) cliResult {
	t.Helper()
	// First the opcodes and the number of columns; a parse error shows here.
	out, msg := sqlitecli.RunErr(t, db, cliPrelude+"EXPLAIN "+sql+";\nSELECT '"+marker+"';\n"+
		"CREATE TEMP VIEW q AS "+sql+";\nSELECT count(*) FROM pragma_table_info('q');\n")
	if msg != "" {
		// Get the message for the statement alone: in the script above,
		// the text after an incomplete statement would join it.
		_, msg = sqlitecli.RunErr(t, db, cliPrelude+sql)
		return cliResult{err: msg}
	}
	var res cliResult
	lines := splitLines(out)
	i := 0
	for ; i < len(lines) && lines[i] != marker; i++ {
		// P4 and the comment may hold newlines: an instruction starts with
		// its address.
		f := strings.Split(lines[i], unitSep)
		if len(f) >= 2 && f[0] == strconv.Itoa(len(res.ops)) {
			res.ops = append(res.ops, f[1])
		}
	}
	n, err := strconv.Atoi(lines[len(lines)-1])
	if err != nil {
		t.Fatalf("%s: column count: %q", sql, out)
	}

	// Then the values, and the column names (the shell prints no header
	// for an empty result, so a row of NULLs is appended).
	var cs, exprs, nulls []string
	for k := 1; k <= n; k++ {
		c := fmt.Sprintf("c%d", k)
		cs = append(cs, c)
		exprs = append(exprs, fmt.Sprintf("typeof(%[1]s), CASE typeof(%[1]s) "+
			"WHEN 'integer' THEN %[1]s WHEN 'real' THEN hex(ieee754_to_blob(%[1]s)) "+
			"WHEN 'null' THEN '' ELSE hex(%[1]s) END", c))
		nulls = append(nulls, "NULL")
	}
	out, msg = sqlitecli.RunErr(t, db, cliPrelude+
		fmt.Sprintf("WITH q(%s) AS (%s) SELECT %s FROM q;\n", strings.Join(cs, ","), sql, strings.Join(exprs, ", ")))
	if msg != "" {
		return cliResult{err: msg}
	}
	for _, line := range splitLines(out) {
		f := strings.Split(line, unitSep)
		var vals []string
		for k := 0; k+1 < len(f); k += 2 {
			vals = append(vals, f[k]+"|"+f[k+1])
		}
		res.rows = append(res.rows, strings.Join(vals, "|"))
	}
	res.cols = cliColumnNames(t, db, sql, nulls)
	return res
}

// cliColumnNames gets the column names of sql from the shell's header,
// which it prints only above a row: a row of NULLs is appended with UNION
// ALL. A SELECT with ORDER BY or LIMIT cannot take a UNION ALL; its header
// comes from its own rows, or for an empty result from the SELECT cut
// before its (upper case) ORDER BY or LIMIT, which name nothing.
func cliColumnNames(t *testing.T, db, sql string, nulls []string) []string {
	t.Helper()
	out, msg := sqlitecli.RunErr(t, db, cliPrelude+".headers on\n"+sql+" UNION ALL SELECT "+strings.Join(nulls, ",")+";\n")
	if strings.Contains(msg, "clause should come after UNION ALL not before") {
		out, msg = sqlitecli.RunErr(t, db, cliPrelude+".headers on\n"+sql+";\n")
		if msg == "" && out == "" {
			cut := sql
			for _, kw := range []string{" ORDER BY ", " LIMIT "} {
				if i := strings.Index(cut, kw); i >= 0 {
					cut = cut[:i]
				}
			}
			out, msg = sqlitecli.RunErr(t, db, cliPrelude+".headers on\n"+cut+" UNION ALL SELECT "+strings.Join(nulls, ",")+";\n")
		}
	}
	if msg != "" {
		t.Fatalf("%s: column names: %s", sql, msg)
	}
	return strings.Split(splitLines(out)[0], unitSep)
}

// diffQuery runs sql on sqlite3 and on this package and checks that they
// agree: the same error message, or the same column names, rows (values
// with their types, REALs bit for bit) and EXPLAIN opcodes.
func diffQuery(t *testing.T, db, sql string) {
	t.Helper()
	want := cliQuery(t, db, sql)
	cols, rows, err := query(t, db, sql)
	if want.err != "" {
		if err == nil || err.Error() != want.err {
			t.Errorf("%s: err = %v, want %q", sql, err, want.err)
		}
		return
	}
	if err != nil {
		t.Errorf("%s: %v", sql, err)
		return
	}
	if !equalStrings(cols, want.cols) {
		t.Errorf("%s: columns\n got %q\nwant %q", sql, cols, want.cols)
	}
	if !equalStrings(rows, want.rows) {
		t.Errorf("%s: rows\n got %q\nwant %q", sql, rows, want.rows)
	}
	_, ops, err := query(t, db, "EXPLAIN "+sql)
	if err != nil {
		t.Errorf("EXPLAIN %s: %v", sql, err)
		return
	}
	var gotOps []string
	for _, row := range ops {
		h, _ := hex.DecodeString(strings.Split(row, "|")[3])
		gotOps = append(gotOps, string(h))
	}
	if !equalStrings(gotOps, want.ops) {
		t.Errorf("EXPLAIN %s: opcodes\n got %q\nwant %q", sql, gotOps, want.ops)
	}
}

// valuesSetup is a table holding every kind of value in columns of every
// affinity and collation.
const valuesSetup = `CREATE TABLE v(id INTEGER PRIMARY KEY, i INT, r REAL, t TEXT, n NUMERIC, b BLOB,
		c TEXT COLLATE NOCASE, x, nn INT NOT NULL, rt TEXT COLLATE RTRIM);
	INSERT INTO v VALUES
		(1, 1, 1.0, '1', 1, x'01', 'abc', 1, 1, 'a '),
		(2, -5, 2.5, 'abc', '12', 'xyz', 'ABC', 'abc', 0, 'a'),
		(3, NULL, NULL, NULL, NULL, NULL, NULL, NULL, 2, NULL),
		(4, 9223372036854775807, -0.0, ' 12 ', '1e3', x'', 'aBc ', 2.5, -1, 'b  '),
		(5, 0, 1e300, '', 'abc', '12', '', x'00ff', 3, ''),
		(6, 12, 12.0, '12abc', 12.0, 12, 'Z', '12', 4, 'Z'),
		(10, -9223372036854775808, 0.1, '0x10', '-7', 3.5, 'b', -3, 5, 'b'),
		(20, 3, -1.5e-7, '3.0', NULL, 'abc', '%a_', '%', 6, '_'),
		(21, 2147483648, 4.5, 'x' || char(0) || 'y', ' 5', x'616263', 'a%c', '  -3.5e2  ', 7, 'A');
	CREATE TABLE p(a, b);
	INSERT INTO p VALUES (1, 2), (3, NULL);
	CREATE TABLE e(a);`

// diffQueries runs diffQuery on each of queries, in parallel subtests
// named by their index (the statement is in any failure message).
func diffQueries(t *testing.T, db string, queries []string) {
	t.Helper()
	for i, q := range queries {
		t.Run(fmt.Sprintf("%03d", i), func(t *testing.T) {
			t.Parallel()
			diffQuery(t, db, q)
		})
	}
}

// TestQueries compares fixed queries with sqlite3.
func TestQueries(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, valuesSetup)
	queries := []string{
		// Result columns and names.
		"SELECT id, i, r FROM v",
		"SELECT * FROM v",
		"SELECT v.* FROM v",
		"SELECT *, id FROM v",
		"SELECT rowid, oid, _rowid_, id FROM v",
		"SELECT rowid FROM p",
		"SELECT a AS x, b y, (a), +a, a+1, a  +  1 FROM p",
		"SELECT u.a FROM p AS u",
		"SELECT p.a, main.p.b FROM p",
		"SELECT \"a\", [b], `a` FROM p",
		"SELECT a FROM e",
		"SELECT a COLLATE nocase FROM p",
		// Without FROM.
		"SELECT 1",
		"SELECT 1, 'a', x'0aFF', NULL, 1.5, TRUE, false",
		"SELECT 1 WHERE 0",
		"SELECT 1 WHERE 1",
		"SELECT 1 WHERE NULL",
		"SELECT 2 WHERE 'x'",
		"SELECT 1+2, 1+2",
		"SELECT -5, -2.5, - 5, -'5', -x'01', +-5, -+5, - - 5",
		// Literals.
		"SELECT 2147483647, 2147483648, -2147483648, -2147483649, 9223372036854775807",
		"SELECT 9223372036854775808, -9223372036854775808, -9223372036854775809, 18446744073709551616",
		"SELECT 0x10, 0x7fffffff, 0x80000000, 0xffffffffffffffff, -0x10, 0x8000000000000000",
		"SELECT 1_000, 0x1_0, 1_0.5, 1e1_0, .5, 5., 1e3, 1E-3, 0.1e+2",
		"SELECT 'it''s', '', 'あいう'",
		// Arithmetic.
		"SELECT i+1, i-1, i*2, i/2, i%3, -i, i+r, r*2, r/0, i/0, i%0 FROM v",
		"SELECT t+0, t*1, n+0, b+0, x+0, c+0 FROM v",
		"SELECT 9223372036854775807+1, -9223372036854775808-1, 9223372036854775807*2, -9223372036854775808/-1",
		"SELECT 5%-3, -5%3, 5.5%2, 7/2, -7/2, 7.0/2, 1/0.0",
		"SELECT '12abc'+0, ' -3'+0, '0x10'+0, '1e3'+0, '.5'+0, '5.'+0, 'abc'+0, ''+0, '1e400'+0, '-'+0",
		"SELECT x'3132'+0, 1||2, 1.5||'a', NULL||'a', 'a'||x'62'",
		"SELECT -3 % CAST('1e3' AS BLOB), '-0' / 1e300, ' 12 ' % '  -3.5e2  ', '-0' * 1.0, x'316533' + 0",
		"SELECT i & 3, i | 4, i << 2, i >> 1, ~i, 1 << 64, 1 << -1, -1 >> 70, -8 >> 1 FROM v",
		"SELECT 3.7 & 1, '7' | 8, NULL & 1",
		// Comparison and affinity.
		"SELECT i = 1, i < 5, i <= 5, i > 5, i >= 5, i != 1, i <> 1, i == 1 FROM v",
		"SELECT t = 12, t = '12', n = '12', n = 12, i = '1', +i = '1', x = '1', x = 1 FROM v",
		"SELECT r = 1, r = '1', r = '1.0', b = 12, b = '12', c = 'abc', rt = 'a' FROM v",
		"SELECT c = 'ABC', c < 'b', 'ABC' = c, t = c, c = t, rt = 'a  ', 'a' = rt FROM v",
		"SELECT t COLLATE nocase = 'ABC', t = 'ABC' COLLATE nocase, t COLLATE rtrim = 'abc  ' FROM v",
		"SELECT CAST(t AS INT) = '12', CAST(i AS TEXT) = 1, i = CAST('1' AS INTEGER) FROM v",
		"SELECT 1 < 'a', 'a' < x'00', NULL < 1, 1 = 1.0, 9223372036854775807 = 9223372036854775807.0",
		"SELECT 9223372036854775807 < 9223372036854775808.0, 2 > 1.9999999999999999, -0.0 = 0",
		"SELECT i IS 1, i IS NOT 1, i IS NULL, i IS NOT NULL, i ISNULL, i NOTNULL, i NOT NULL FROM v",
		"SELECT NULL IS NULL, 1 IS NULL, 'a' IS NOT NULL, NULL = NULL, NULL IS NOT 1",
		"SELECT id IS NULL, nn IS NULL, id IS NOT NULL FROM v",
		"SELECT i IS TRUE, i IS FALSE, i IS NOT TRUE, i IS NOT FALSE FROM v",
		"SELECT i IS DISTINCT FROM 1, i IS NOT DISTINCT FROM NULL FROM v",
		// Logic.
		"SELECT i AND 1, i OR 0, NOT i, i AND NULL, i OR NULL, NOT NULL FROM v",
		"SELECT i AND r, i OR t, i AND true, i OR false, 0 AND i, 1 OR i FROM v",
		"SELECT (i > 0) AND (r > 0), (i > 0) OR (r < 0), NOT (i = 1) FROM v",
		"SELECT 'abc' AND 1, '1abc' OR 0, 0.5 AND 1, x'01' OR 0",
		"SELECT 0 AND ('a' GLOB 'a'), (1 IS NULL) AND ('a' LIKE 'a'), 0 AND 1, ('a' LIKE 'a' COLLATE nocase) AND 0",
		// BETWEEN, CASE, CAST.
		"SELECT i BETWEEN 0 AND 5, i NOT BETWEEN 0 AND 5, t BETWEEN 'a' AND 'b', c BETWEEN 'A' AND 'B' FROM v",
		"SELECT CASE i WHEN 1 THEN 'one' WHEN 0 THEN 'zero' END FROM v",
		"SELECT CASE WHEN i > 0 THEN 'pos' WHEN i < 0 THEN 'neg' ELSE 'other' END FROM v",
		"SELECT CASE c WHEN 'abc' THEN 1 ELSE 0 END, CASE t WHEN 12 THEN 1 END, CASE NULL WHEN NULL THEN 1 END FROM v",
		"SELECT CAST(t AS INTEGER), CAST(t AS REAL), CAST(t AS NUMERIC), CAST(t AS TEXT), CAST(t AS BLOB) FROM v",
		"SELECT CAST(r AS INTEGER), CAST(r AS TEXT), CAST(i AS REAL), CAST(b AS TEXT), CAST(x AS VARCHAR(10)) FROM v",
		"SELECT CAST(1e300 AS INTEGER), CAST(-1e300 AS INT), CAST('9223372036854775808' AS INTEGER), CAST('  12  ' AS NUMERIC)",
		"SELECT CAST('1e5' AS NUMERIC), CAST('1.0' AS NUMERIC), CAST('0x10' AS NUMERIC), CAST(x'3132' AS INTEGER), CAST(NULL AS TEXT)",
		"SELECT CAST(1 AS FLOATING POINT), CAST('3.5' AS foo), CAST(1.5 AS blob), CAST('x' AS charint)",
		// LIKE and GLOB.
		"SELECT t LIKE 'a%', t LIKE '_2%', c LIKE 'ABC', t NOT LIKE '%c', t GLOB '1*', t GLOB '[0-9]*', t NOT GLOB '*' FROM v",
		"SELECT c LIKE 'a\\%c' ESCAPE '\\', c LIKE '%a_' ESCAPE '_', 'abc' LIKE 'ABC', 'abc' GLOB 'A*', NULL LIKE 'a'",
		"SELECT like('a%', 'abc'), glob('a*', 'abc'), like('a!%', 'a%', '!'), 'a' LIKE NULL, 'a' LIKE 'a' ESCAPE NULL",
		// The extent of the ESCAPE operand and of BETWEEN's bounds.
		"SELECT 'a' LIKE 'a' ESCAPE 'b' < 1, 'a' LIKE 'a' ESCAPE 'b' = 1, 'a' LIKE 'a' < 'b' ESCAPE 'x', 'a' LIKE 'a' || '' ESCAPE 'x'",
		"SELECT 1 BETWEEN 0 = 0 AND 2, 1 BETWEEN NOT 0 AND 2, 1 BETWEEN 0 AND 2 = 1, 2 BETWEEN 1 < 2 AND 3 OR 0",
		"SELECT 'aXb' GLOB 'a[^x]b', 'a]b' GLOB 'a[]]b', 'a-b' GLOB 'a[a-]b', 'あい' LIKE 'あ_', 'éa' LIKE 'É%'",
		"SELECT 12 LIKE '1%', 1.5 LIKE '1._', x'6162' LIKE 'ab', 'x' LIKE x'78'",
		// Conversions to text.
		"SELECT CAST(r AS TEXT), r || '' FROM v",
		"SELECT 1.0/3 || '', 49.47 || '', 1e20 || '', 1e-7 || '', 100.0 || '', -0.0 || '', 1e300*1e10 || ''",
		// WHERE: full scans.
		"SELECT id FROM v WHERE i > 0",
		"SELECT id FROM v WHERE 5 < i",
		"SELECT id FROM v WHERE i",
		"SELECT id FROM v WHERE t",
		"SELECT id FROM v WHERE i > 0 AND r > 0",
		"SELECT id FROM v WHERE i > 0 OR r > 0",
		"SELECT id FROM v WHERE NOT i",
		"SELECT id FROM v WHERE i IS NULL",
		"SELECT id FROM v WHERE i IS NOT NULL",
		"SELECT id FROM v WHERE nn IS NULL",
		"SELECT id FROM v WHERE nn IS NOT NULL",
		"SELECT id FROM v WHERE i BETWEEN 0 AND 5",
		"SELECT id FROM v WHERE i NOT BETWEEN 0 AND 5",
		"SELECT id FROM v WHERE t LIKE '%a%'",
		"SELECT id FROM v WHERE t NOT LIKE '1%' ESCAPE 'x'",
		"SELECT id FROM v WHERE c = 'abc'",
		"SELECT id FROM v WHERE 'abc' = c",
		"SELECT id FROM v WHERE t = c",
		"SELECT id FROM v WHERE c = t",
		"SELECT id FROM v WHERE i = r",
		"SELECT id FROM v WHERE i IS TRUE",
		"SELECT id FROM v WHERE i IS NOT FALSE",
		"SELECT id FROM v WHERE i IS FALSE",
		"SELECT id FROM v WHERE i IS NOT TRUE",
		"SELECT id FROM v WHERE CASE WHEN i > 0 THEN 1 ELSE 0 END",
		"SELECT id FROM v WHERE (i > 0 AND r > 0) OR t = 'abc'",
		"SELECT id FROM v WHERE i > 0 AND (r > 0 OR t IS NULL)",
		"SELECT i + 1 AS z FROM v WHERE z > 2",
		"SELECT i AS id FROM v WHERE id > 2",
		"SELECT id FROM v WHERE true",
		"SELECT id FROM v WHERE false",
		"SELECT id FROM v WHERE 1",
		"SELECT id FROM v WHERE 0",
		"SELECT id FROM v WHERE NULL",
		"SELECT id FROM v WHERE i AND true",
		"SELECT id FROM v WHERE i OR false",
		"SELECT id FROM v WHERE i > 0 AND 0",
		"SELECT id FROM v WHERE 1 = 1 AND i > 0",
		"SELECT id FROM v WHERE 'a' LIKE 'a' AND i > 0",
		"SELECT id, 'a' LIKE 'b', i FROM v",
		"SELECT id FROM v WHERE i = ('a' LIKE 'a')",
		"SELECT id FROM v WHERE x = 1",
		"SELECT id FROM v WHERE (7 - ('' IS 1e300) COLLATE NOCASE) >> (('-0' NOT LIKE ~7) COLLATE NOCASE)",
		"SELECT id FROM v WHERE (i > 0) COLLATE NOCASE",
		"SELECT id FROM v WHERE (i BETWEEN 0 AND 5) COLLATE NOCASE",
		// WHERE: OR terms (exprAnalyzeOrTerm commutes inside alternatives
		// until one offers no table constraint).
		"SELECT id FROM v WHERE 1 < i OR 2 < r",
		// Keywords that fall back to names, and quoted function names.
		"SELECT 1 BY, 2 CAST, 3 END, 4 WINDOW, 5 over, 6 filter, 7 ASC",
		"SELECT like(1, 1) over, like(1, 1) filter FROM p",
		"SELECT a AS left, a AS indexed, a AS cast FROM p",
		"SELECT p.a FROM p AS window",
		"SELECT \"like\"('a', 'a'), [glob]('a*', 'abc'), `LIKE`('A', 'a')",
		"SELECT 'p'.a FROM p",
		"SELECT id FROM v WHERE 'a' = c OR 'b' < t",
		"SELECT id FROM v WHERE (i + 1) > 0 OR (1 < i AND 2 < r)",
		"SELECT id FROM v WHERE (1 < i AND 2 < r) OR (i + 1) > 0",
		"SELECT id FROM v WHERE (i + 1 > 0 AND 1 < r) OR (2 < r AND 1 < i)",
		"SELECT id FROM v WHERE (i > 0 AND 1 < r) OR (i + 0 = 1 AND 2 < r) OR (3 < r AND 1 < i)",
		"SELECT id FROM v WHERE ((5.0 % n) IS NOT NULL) OR ((v.i + FALSE) > nn)",
		"SELECT id FROM v WHERE (i + 0 = 1 AND (i = 1 OR i = 2)) OR (i + 0 = 2 AND 1 < r)",
		"SELECT id FROM v WHERE (i + 0 = 1 AND (i = 1 OR r = 2)) OR (i + 0 = 2 AND 1 < r)",
		"SELECT id FROM v WHERE (i + 0 = 1 AND (c = 'a' OR c = 'b' COLLATE binary)) OR (i + 0 = 2 AND 1 < r)",
		"SELECT id FROM v WHERE (i + 0 = 1 AND (i = 1 OR i = 2.5)) OR (i + 0 = 2 AND 1 < r)",
		"SELECT id FROM v WHERE (i + 0 = 1 AND (t = 1 OR t = CAST(2 AS INT))) OR (i + 0 = 2 AND 1 < r)",
		"SELECT id FROM v WHERE (i + 0 = 1 AND t LIKE 'a%') OR (i + 0 = 2 AND 1 < r)",
		"SELECT id FROM v WHERE (i + 0 = 1 AND i LIKE '1%') OR (i + 0 = 2 AND 1 < r)",
		"SELECT id FROM v WHERE (i + 0 = 1 AND i LIKE 'a%') OR (i + 0 = 2 AND 1 < r)",
		"SELECT id FROM v WHERE (i + 0 = 1 AND i GLOB '-*') OR (i + 0 = 2 AND 1 < r)",
		"SELECT id FROM v WHERE (i + 0 = 1 AND i LIKE '%a') OR (i + 0 = 2 AND 1 < r)",
		"SELECT id FROM v WHERE (i + 0 = 1 AND t LIKE 'a!%' ESCAPE '!') OR (i + 0 = 2 AND 1 < r)",
		"SELECT id FROM v WHERE (i + 0 = 1 AND i NOT NULL) OR (i + 0 = 2 AND 1 < r)",
		"SELECT id FROM v WHERE (i + 0 = 1 AND +i NOT NULL) OR (i + 0 = 2 AND 1 < r)",
		"SELECT id FROM v WHERE (i + 0 = 1 AND i BETWEEN 1 AND 2) OR (i + 0 = 2 AND 1 < r)",
		"SELECT id FROM v WHERE (i + 0 = 1 AND +nn IS NULL) OR (i + 0 = 2 AND 1 < r)",
		"SELECT id FROM v WHERE i < r OR 1 < i",
		"SELECT id FROM v WHERE i + 1 < r OR (i + 0 = 2 AND 1 < r)",
		"SELECT id FROM v WHERE 1 < i OR (2 < r AND 3 > i)",
		// WHERE: constant propagation.
		"SELECT id FROM v WHERE i = 1 AND r = i",
		"SELECT id FROM v WHERE i = 12 AND t = i",
		"SELECT id FROM v WHERE x = 1 AND x LIKE 1",
		"SELECT id FROM v WHERE x = 12 AND i = x",
		"SELECT id FROM v WHERE t = 'abc' AND c = t",
		"SELECT id FROM v WHERE c = 'abc' AND t = c",
		"SELECT id FROM v WHERE i = 1 AND i > 0 AND r = i",
		// WHERE: rowid.
		"SELECT id, i FROM v WHERE id = 5",
		"SELECT id, i FROM v WHERE rowid = 5",
		"SELECT id, i FROM v WHERE 5 = id",
		"SELECT id, i FROM v WHERE id IS 5",
		"SELECT id, i FROM v WHERE id = '5'",
		"SELECT id, i FROM v WHERE id = 5.0",
		"SELECT id, i FROM v WHERE id = 5.5",
		"SELECT id, i FROM v WHERE id = 'abc'",
		"SELECT id, i FROM v WHERE id = NULL",
		"SELECT id, i FROM v WHERE id = 99",
		"SELECT id FROM v WHERE id > 5",
		"SELECT id FROM v WHERE id >= 5",
		"SELECT id FROM v WHERE id < 5",
		"SELECT id FROM v WHERE id <= 5",
		"SELECT id FROM v WHERE 5 < id",
		"SELECT id FROM v WHERE id > 5.5",
		"SELECT id FROM v WHERE id >= 5.5",
		"SELECT id FROM v WHERE id > '5'",
		"SELECT id FROM v WHERE id > 'abc'",
		"SELECT id FROM v WHERE id > NULL",
		"SELECT id FROM v WHERE id < 5.5",
		"SELECT id FROM v WHERE id < NULL",
		"SELECT id FROM v WHERE id > 9223372036854775807",
		"SELECT id FROM v WHERE id >= -9223372036854775808",
		"SELECT id FROM v WHERE id BETWEEN 2 AND 6",
		"SELECT id FROM v WHERE id > 2 AND id < 10",
		"SELECT id FROM v WHERE id < 10 AND id > 2",
		"SELECT id FROM v WHERE id > 3 AND id > 5",
		"SELECT id FROM v WHERE id < 3 AND id < 5",
		"SELECT id FROM v WHERE id >= 2 AND id BETWEEN 3 AND 6",
		"SELECT id FROM v WHERE id < 9 AND id BETWEEN 3 AND 6",
		"SELECT id FROM v WHERE id > 5 AND id = 3",
		"SELECT id FROM v WHERE id = 5 AND id = 3",
		"SELECT id FROM v WHERE id = i",
		"SELECT id FROM v WHERE id > i",
		"SELECT id FROM v WHERE id = i AND i = 1",
		"SELECT id FROM v WHERE id = 5 AND i > 0",
		"SELECT id FROM v WHERE id > 2 AND i > 0",
		"SELECT id FROM v WHERE id != 5",
		"SELECT id FROM v WHERE id = 5 OR i = 1",
		"SELECT id FROM v WHERE id = 5 OR id = i",
		"SELECT id FROM v WHERE id = 5 OR 0",
		"SELECT id FROM v WHERE id = 5 OR false",
		"SELECT id FROM v WHERE id = 5 OR 'x' IS NULL",
		"SELECT id FROM v WHERE id != 5 OR id IS NOT 6",
		"SELECT a FROM p WHERE rowid = 2",
		"SELECT a FROM p WHERE oid > 1",
		// The LIKE optimization's range terms on the rowid.
		"SELECT id FROM v WHERE rowid GLOB 'abc'",
		"SELECT id FROM v WHERE id GLOB 'a*'",
		"SELECT id FROM v WHERE id GLOB '1*'",
		"SELECT id FROM v WHERE rowid LIKE 'abc'",
		"SELECT id FROM v WHERE id LIKE 'a%'",
		"SELECT id FROM v WHERE id LIKE 'a@%'",
		"SELECT id FROM v WHERE rowid GLOB 'a@*'",
		"SELECT id FROM v WHERE glob('abc', rowid)",
		"SELECT id FROM v WHERE rowid GLOB 'abc' AND rowid > 2",
		"SELECT id FROM v WHERE rowid < 9 AND rowid GLOB 'ab*'",
		"SELECT id FROM v WHERE rowid > 2 AND rowid < 9 AND rowid GLOB 'ab*'",
		"SELECT id FROM v WHERE rowid GLOB 'ab*' AND rowid > 2 AND rowid < 9",
		"SELECT id FROM v WHERE rowid GLOB 'a¿*'",
		"SELECT id FROM v WHERE rowid LIKE 'a!%' ESCAPE '!'",
		"SELECT id FROM v WHERE rowid COLLATE nocase GLOB 'ab*'",
		"SELECT id FROM v WHERE rowid > 2 AND id GLOB 'x*'",
		"SELECT id FROM v WHERE id BETWEEN i AND n OR id = 7",
		"SELECT id FROM v WHERE i BETWEEN id AND 3 OR id = 7",
		// IN (list): compared element by element up to two elements or
		// when the list is not constant, else through an ephemeral index.
		"SELECT id, i IN (1, 2, 3), i NOT IN (1, 2, 3), i IN (1, 2), i NOT IN (1, 2) FROM v",
		"SELECT id, i IN (1, NULL, 3), i NOT IN (1, NULL, 3), i IN (1, NULL), i NOT IN (NULL, 1) FROM v",
		"SELECT id, i IN (1, n, 3), i NOT IN (n, 2, 3), i IN (id, i), nn IN (1, 2, 3), nn NOT IN (1, 2, 3) FROM v",
		"SELECT id, t IN ('1', 'abc', 12), n IN ('12', 12, 1), r IN (1, 2.5, '12'), b IN ('12', x'01', 3), x IN (1, 'abc', 2.5) FROM v",
		"SELECT id, c IN ('abc', 'z', 'b'), c IN ('abc', 'z'), rt IN ('a', 'b', 'z'), t COLLATE NOCASE IN ('ABC', '1', 'x'), c IN ('abc' COLLATE BINARY, 'z', 'b') FROM v",
		"SELECT id, id IN (1, 2, 3), rowid NOT IN (2, 3, 4), +id IN (1, 2), id IN (i, 2, 3) FROM v",
		"SELECT i IN (), i NOT IN (), i IN (1), i NOT IN (1), i IN (NULL), i IN (n) FROM v",
		"SELECT 1 IN (1, 2, 3), 4 IN (1, 2, 3), NULL IN (1, 2, 3), NULL NOT IN (), 1 IN (NULL, 2, 3), 1 NOT IN (1, NULL, 3)",
		"SELECT 1 IN (true), 1 IN (like('a', 'a')), 1 IN (1 + 0), 2 IN (1 COLLATE NOCASE), 'a' IN ('A' COLLATE NOCASE, 'b')",
		"SELECT like('a', 'a') IN (), like('a', 'a') NOT IN (), (i IN (1, 2, 3)) BETWEEN 0 AND 1, CASE i IN (1, 2, 3) WHEN 1 THEN 'y' ELSE 'n' END FROM v",
		"SELECT (1 IN (1, 2)) IN (1, 2, 3), 1 IN (1, 2) IN (0, 1), i IN (1, 2, 3) = 1 FROM v",
		"SELECT id FROM v WHERE i IN (1, 2, 3)",
		"SELECT id FROM v WHERE i NOT IN (1, 2, 3)",
		"SELECT id FROM v WHERE i IN (1, 2)",
		"SELECT id FROM v WHERE i NOT IN (1, 2)",
		"SELECT id FROM v WHERE i IN (1, NULL, 3) IS NULL",
		"SELECT id FROM v WHERE NOT (i IN (1, NULL, 3))",
		"SELECT id FROM v WHERE i IN ()",
		"SELECT id FROM v WHERE i NOT IN ()",
		"SELECT id FROM v WHERE c IN ('abc', 'z', 'b')",
		"SELECT id FROM v WHERE id IN (i, 2, 3)",
		// One element is rowid = +e, a seek; a rowid fixed by constant
		// propagation makes the IN a constant.
		"SELECT id FROM v WHERE id IN (2)",
		"SELECT id FROM v WHERE id = 2 AND id IN (1, 2, 3)",
		"SELECT id FROM v WHERE id = 4 AND id NOT IN (1, 3)",
		"SELECT id FROM v WHERE id IN (1, 2, 3) AND id = 2",
		"SELECT id FROM v WHERE (id = 2 AND id IN (1, 2, 3)) OR i = 5",
		"SELECT id FROM v WHERE id = 2 AND i IN (1, -5, 3)",
		"SELECT id FROM v WHERE i IN (1, 2, 3) OR t IN ('abc', '', 'x')",
		"SELECT id FROM v WHERE i IN (1, 2, 3) OR id = 5",
		"SELECT id FROM v WHERE id IN (1, 2, 3) OR i = 12",
		"SELECT id FROM v WHERE (i IN (1, 2, 3) AND r > 0) OR (t IN ('abc', 'x') AND n > 0)",
		"SELECT id FROM v WHERE i IN (1, 2, 3) ORDER BY r",
	}
	diffQueries(t, db, queries)
}

// TestQueryErrors compares error messages with sqlite3.
func TestQueryErrors(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, valuesSetup)
	queries := []string{
		"SELECT",
		"SELECT 1 +",
		"SELECT 1 FROM",
		"SELECT a FROM p WHERE",
		"SELECT (1",
		"SELECT 1 2",
		"SELECT * FROM p WHERE a = = 1",
		"SELECT 1abc",
		"SELECT 'abc",
		"SELECT x'0g'",
		"SELECT x'012'",
		"SELECT 1_",
		"SELECT 1__0",
		"SELECT !1",
		"SELECT \"abc",
		"SELECT [abc",
		"SELECT nope FROM p",
		"SELECT p.nope FROM p",
		"SELECT q.a FROM p",
		"SELECT main.q.a FROM p",
		"SELECT p.a FROM p AS u",
		"SELECT \"nope\" FROM p",
		"SELECT [nope] FROM p",
		"SELECT a",
		"SELECT *",
		"SELECT q.* FROM p",
		"SELECT * FROM nope",
		"SELECT a AS z, z FROM p",
		"SELECT a FROM p WHERE p.z = 1",
		"SELECT \"true\"",
		"SELECT a FROM p WHERE a = 1 COLLATE nope",
		"SELECT 1 = 1 COLLATE nope",
		"SELECT 0x10000000000000000",
		"SELECT -0x8000000000000000",
		"SELECT 'a' LIKE 'a' ESCAPE 'ab'",
		"SELECT a FROM p WHERE 'a' LIKE b ESCAPE ''",
		"SELECT like('a')",
		"SELECT glob('a', 'b', 'c')",
		"SELECT 'a' GLOB 'a' ESCAPE 'b'",
		"SELECT 'a' GlOb 'a' ESCAPE 'b'",
		"SELECT 1 BETWEEN 0 OR 1 AND 2",
		// Errors inside a function or ISNULL / NOTNULL do not stop the
		// walk of their siblings; the last message is reported.
		"SELECT like(zz)",
		"SELECT glob(zz, 1, yy)",
		"SELECT like(1) + id FROM v",
		"SELECT (i IS NULL) + id",
		"SELECT (i NOTNULL) + id",
		"SELECT like(i, 1) + id",
		"SELECT id FROM v WHERE (zz IS NULL) AND yy",
		"SELECT id FROM v WHERE like(zz, 1) AND yy",
		"SELECT id FROM v WHERE (zz IS NULL) AND (yy + 1)",
		"SELECT CASE WHEN zz ISNULL THEN yy END FROM v",
		"SELECT 'a' LIKE 'b' ESCAPE i BETWEEN id AND 4",
		"SELECT like(1), id",
		"SELECT like(1) FROM v WHERE zz",
		"SELECT CASE WHEN zz THEN yy END FROM v",
		"SELECT 1 BETWEEN 0 OR 1 AND 2 AND 3",
		"SELECT LIKE('a')",
		"SELECT 1 NOT",
		"SELECT 1 NOT +",
		"SELECT 1 NOT FROM p",
		"SELECT a NOT 1 FROM p",
		"SELECT 1 AS select",
		"SELECT a AS from FROM p",
		"SELECT * FROM p AS where",
		"SELECT COMMIT FROM p",
		"SELECT a AS FROM p",
		"SELECT a left FROM p",
		"SELECT * FROM main.nope",
		"SELECT current_time(1)",
		"SELECT CAST.* FROM p",
		"SELECT raise FROM p",
		"SELECT 1 IN (1,)",
		"SELECT 1 IN 1",
		"SELECT 1 IN (1",
		"SELECT 1 IN ()",
		"SELECT 1 NOT IN",
		"SELECT 1 IN (zz, yy, 3)",
		"SELECT 1 IN (zz, 2)",
		"SELECT zz IN (yy)",
		"SELECT a FROM p WHERE a IN (1, 2, 3 COLLATE nope)",
		"SELECT a FROM p WHERE a COLLATE nope IN (1, 2, 3)",
		"SELECT a COLLATE nope IN (1, 2) FROM p",
		"SELECT 1 IN (like('a'), 2, 3)",
	}
	diffQueries(t, db, queries)
}

// TestRowidOr compares ORs of rowid constraints, which sqlite3 may search
// one alternative at a time.
func TestRowidOr(t *testing.T) {
	t.Parallel()
	db := sqlitecli.NewDB(t, valuesSetup)
	diffQueries(t, db, []string{
		"SELECT a FROM p WHERE rowid IN (1, 2) OR rowid = 5",
		"SELECT a FROM p WHERE rowid = 1 OR rowid > 5",
		"SELECT a FROM p WHERE (rowid = 1 AND a = 1) OR rowid = 2",
		"SELECT a FROM p WHERE rowid GLOB 'abc' OR rowid = 2",
		"SELECT a FROM p WHERE ((rowid > 5 OR rowid < 2) AND a > 0) OR rowid = 2",
		"SELECT a FROM p WHERE ((rowid = 1 OR rowid = 2) AND a > 0) OR rowid = 3",
		"SELECT a FROM p WHERE (a = 1 AND (rowid = 5 OR rowid = 6)) OR rowid = 2",
		"SELECT a FROM p WHERE (a > 0 AND (rowid = 1 OR (rowid = 2 AND a = 3))) OR rowid = 4",
		"SELECT a FROM p WHERE rowid BETWEEN a AND 3 OR rowid = 7",
		"SELECT a FROM p WHERE 3 BETWEEN rowid AND 3 OR rowid = 7",
		"SELECT a FROM p WHERE 3 BETWEEN a AND rowid OR rowid = 7",
	})
}

// TestRowidEquivalence compares rowid constraints that whereScanNext
// reaches through column equivalences (i = id): rows, column names and
// EXPLAIN opcodes.
func TestRowidEquivalence(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, valuesSetup+`;
		CREATE TABLE w(id INTEGER PRIMARY KEY, c1 INT, c2 INT, c3 INT, c4 INT, c5 INT, c6 INT,
			c7 INT, c8 INT, c9 INT, c10 INT, c11 INT, c12 INT);
		INSERT INTO w VALUES (1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1), (2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2)`)
	diffQueries(t, db, []string{
		// Equalities (whereShortCut, WHERE_TRANSCONS keeps i = id).
		"SELECT t FROM v WHERE i IS 3 AND i = id",
		"SELECT t FROM v WHERE id = i AND 3 IS i",
		"SELECT t FROM v WHERE i IS id AND i IS 20",
		"SELECT t FROM v WHERE n IS 3 AND n = i AND i = id",
		"SELECT t FROM v WHERE i = n AND n = id AND n IS '3'",
		"SELECT t FROM v WHERE r IS 1 AND r = id",
		"SELECT t FROM v WHERE nn IS 4 AND nn IS id",
		"SELECT t FROM v WHERE i IS 3 AND id = 5 AND i = id",
		"SELECT t FROM v WHERE i = 3 AND i = id",
		"SELECT t FROM v WHERE i = 3 AND i IN (3, 4) AND i = id",
		// The term found is itself an equivalence (its left side fixed by
		// propagation), so it stays as a filter.
		"SELECT t FROM v WHERE n = 3 AND n = i AND i = id",
		"SELECT t FROM v WHERE r = 1 AND i = r AND id = i",
		"SELECT t FROM v WHERE nn = 3 AND nn = i AND id = i",
		// Ranges and IN.
		"SELECT t FROM v WHERE i > 3 AND i = id",
		"SELECT t FROM v WHERE 10 > i AND id = i",
		"SELECT t FROM v WHERE i >= 2 AND i <= 6 AND i = id",
		"SELECT t FROM v WHERE i BETWEEN 1 AND 5 AND i = id",
		"SELECT t FROM v WHERE i > 3 AND id < 10 AND i = id",
		"SELECT t FROM v WHERE i IN (1, 3, 5, 20) AND i = id",
		"SELECT t FROM v WHERE i IN (2) AND id = i",
		"SELECT t FROM v WHERE i IN (1, 3) AND i = id ORDER BY id DESC",
		// Not an equivalence: affinity, collation, or no rowid constraint.
		"SELECT t FROM v WHERE t IS '3' AND t = id",
		"SELECT t FROM v WHERE c IS '3' AND c = id",
		"SELECT t FROM v WHERE x IS 3 AND x = id",
		"SELECT t FROM v WHERE i IS 3 AND i = id COLLATE binary",
		"SELECT t FROM v WHERE i IS NULL AND i = id",
		"SELECT t FROM v WHERE i IS NOT NULL AND i = id",
		"SELECT t FROM v WHERE i = t AND i = id",
		"SELECT t FROM v WHERE i LIKE '1%' AND i = id",
		// OR: an equivalence inside an alternative, or outside the OR.
		"SELECT t FROM v WHERE (i = 1 OR id = 5) AND i = id",
		"SELECT t FROM v WHERE (i = 1 OR i = 3) AND i = id",
		"SELECT t FROM v WHERE ((i = id AND i = 3) OR id = 5)",
		"SELECT t FROM v WHERE ((i = id AND i > 3) OR id < 2)",
		"SELECT t FROM v WHERE (n = 1 OR i > 10) AND n = i AND i = id",
		"SELECT t FROM v WHERE (id = 5 OR (nn IS rowid AND nn IS 3))",
		"SELECT t FROM v WHERE (i = 1 OR id = 5) AND i = id ORDER BY t",
		// DISTINCT, ORDER BY and LIMIT.
		"SELECT DISTINCT t FROM v WHERE i IS 3 AND i = id",
		"SELECT DISTINCT t FROM v WHERE i > 3 AND i = id",
		"SELECT t FROM v WHERE i IS 3 AND id = i ORDER BY t",
		"SELECT t FROM v WHERE i > 3 AND i = id ORDER BY id DESC",
		"SELECT t FROM v WHERE i < 10 AND i = id ORDER BY t LIMIT 2",
		// The term on the rowid is coded only as the seek: no collation is
		// looked up, unlike when it stays as a filter.
		"SELECT t FROM v WHERE i IS 3 COLLATE x1 AND i = id",
		"SELECT t FROM v WHERE i IS 3 COLLATE x1",
		// At most ten columns are followed from the rowid.
		"SELECT c1 FROM w WHERE id = c1 AND c1 = c2 AND c2 = c3 AND c3 = c4 AND c4 = c5 AND c5 = c6 AND c6 = c7 AND c7 = c8 AND c8 = c9 AND c9 = c10 AND c10 IS 2",
		"SELECT c1 FROM w WHERE id = c1 AND c1 = c2 AND c2 = c3 AND c3 = c4 AND c4 = c5 AND c5 = c6 AND c6 = c7 AND c7 = c8 AND c8 = c9 AND c9 = c10 AND c10 = c11 AND c11 IS 2",
		"SELECT c1 FROM w WHERE id = c1 AND c1 = c2 AND c2 = c3 AND c3 = c4 AND c4 = c5 AND c5 = c6 AND c6 = c7 AND c7 = c8 AND c8 = c9 AND c9 = c10 AND c10 = c11 AND c11 > 1",
		"SELECT c1 FROM w WHERE c12 IN (1, 2) AND id = c1 AND c1 = c2 AND c2 = c3 AND c3 = c4 AND c4 = c5 AND c5 = c6 AND c6 = c7 AND c7 = c8 AND c8 = c9 AND c9 = c10 AND c10 = c11 AND c11 = c12",
	})
}

// TestUnsupported checks that what is left for later features fails with
// an "unsupported" error instead of a wrong result.
func TestUnsupported(t *testing.T) {
	t.Parallel()
	db := sqlitecli.NewDB(t, valuesSetup)
	queries := []string{
		"SELECT a FROM p WHERE a IN (SELECT 1)",
		"SELECT a FROM p WHERE a IN p",
		"SELECT a FROM p WHERE a NOT IN main.p",
		"SELECT a FROM p WHERE (a, b) IN ((1, 2))",
		"SELECT (SELECT 1)",
		"SELECT EXISTS (SELECT 1)",
		"SELECT a FROM p WHERE (abs(a) IS NULL) AND zz",
		"SELECT abs(1)",
		"SELECT count(*) FROM p",
		"SELECT ?",
		"SELECT (1, 2) = (1, 2)",
		"SELECT 'a' REGEXP 'a'",
		"SELECT 'a' -> 'a'",
		"SELECT CURRENT_TIME",
		"SELECT a FROM p, p AS q",
		"SELECT a FROM p GROUP BY a",
		"SELECT * FROM pragma_table_info('p')",
		"SELECT * FROM sqlite_temp_master",
		"SELECT * FROM temp.sqlite_schema",
		"SELECT * FROM p NATURAL JOIN p",
	}
	for _, q := range queries {
		_, _, err := query(t, db, q)
		if err == nil || !strings.Contains(err.Error(), "unsupported") {
			t.Errorf("%s: err = %v, want unsupported", q, err)
		}
	}
}

// TestLimits checks the parser's limits (the expression height, the LALR
// stack, the number of result columns) against sqlite3 at their
// boundaries: whether a statement fails and with which message, alone and
// under EXPLAIN (which takes one more stack entry). Values are not
// compared: near the stack limit, the harness's wrapping of a statement
// would itself overflow.
func TestLimits(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, valuesSetup)
	rep := strings.Repeat
	nest := func(open, leaf, close string) func(int) string {
		return func(n int) string { return rep(open, n) + leaf + rep(close, n) }
	}
	cases := []struct {
		f func(int) string
		n int // the largest n sqlite3 accepts
	}{
		// Stack: each nesting keeps the entries of its construct.
		{nest("SELECT ", "1", ""), 0},
		{func(n int) string { return "SELECT " + nest("(", "1", ")")(n) }, 2493},
		{func(n int) string { return "SELECT id FROM v WHERE " + nest("(", "1", ")")(n) }, 2492},
		{func(n int) string { return "SELECT " + nest("(", "1 ISNULL", ")")(n) }, 2493},
		{func(n int) string { return "SELECT " + nest("(", "1 NOT NULL", ")")(n) }, 2492},
		{func(n int) string { return "SELECT " + nest("(", "v.i", ")")(n) + " FROM v" }, 2492},
		{func(n int) string { return "SELECT " + nest("(", "1 COLLATE nocase", ")")(n) }, 2492},
		{func(n int) string { return "SELECT " + nest("like(", "1", ",1)")(n) }, 830},
		{func(n int) string { return "SELECT " + nest("like(1,", "1", ")")(n) }, 498},
		{func(n int) string { return "SELECT " + nest("like(1,1,(", "'a'", "))")(n) }, 415},
		{func(n int) string { return "SELECT " + nest("1+(", "1", ")")(n) }, 831},
		{func(n int) string { return "SELECT " + nest("NOT(", "1", ")")(n) }, 1246},
		{func(n int) string { return "SELECT " + nest("CASE WHEN 1 THEN (", "1", ") END")(n) }, 415},
		{func(n int) string { return "SELECT " + nest("CASE (", "1", ") WHEN 1 THEN 1 END")(n) }, 1245},
		{func(n int) string { return "SELECT " + nest("CASE WHEN (", "1", ") THEN 1 END")(n) }, 623},
		{func(n int) string { return "SELECT " + nest("CASE WHEN 1 THEN 1 WHEN (", "1", ") THEN 1 END")(n) }, 498},
		{func(n int) string { return "SELECT " + nest("CASE WHEN 1 THEN 1 WHEN 1 THEN (", "1", ") END")(n) }, 356},
		{func(n int) string { return "SELECT " + nest("CASE WHEN 1 THEN 1 ELSE (", "1", ") END")(n) }, 498},
		{func(n int) string { return "SELECT " + nest("CAST((", "1", ") AS INT)")(n) }, 830},
		{func(n int) string { return "SELECT " + nest("CAST((", "1", ") AS VARCHAR(10))")(n) }, 830},
		{func(n int) string { return "SELECT " + nest("1 BETWEEN (", "1", ") AND 2")(n) }, 831},
		{func(n int) string { return "SELECT " + nest("1 BETWEEN 1 AND (", "1", ")")(n) }, 498},
		{func(n int) string { return "SELECT " + nest("1 IS NOT (", "1", ")")(n) }, 623},
		{func(n int) string { return "SELECT " + nest("1 IS DISTINCT FROM (", "1", ")")(n) }, 498},
		{func(n int) string { return "SELECT " + nest("1 IS NOT DISTINCT FROM (", "1", ")")(n) }, 415},
		{func(n int) string { return "SELECT " + nest("1 NOT LIKE (", "1", ")")(n) }, 831},
		{func(n int) string { return "SELECT " + nest("1 LIKE 1 ESCAPE (", "'a'", ")")(n) }, 498},
		{func(n int) string { return "SELECT " + nest("1 IN (", "1", ",2,3)")(n) }, 830},
		{func(n int) string { return "SELECT " + nest("1 IN (1,", "1", ")")(n) }, 498},
		{func(n int) string { return "SELECT " + nest("1 IN (1,2,", "1", ")")(n) }, 498},
		// Height: one more than the tallest operand.
		{func(n int) string { return "SELECT " + strings.Repeat("1+", n) + "1" }, 999},
		{func(n int) string { return "SELECT " + rep("- ", n) + "1" }, 999},
		{func(n int) string { return "SELECT " + rep("NOT ", n) + "1" }, 999},
		{func(n int) string { return "SELECT " + rep("~", n) + "1" }, 999},
		{func(n int) string { return "SELECT " + rep("1 LIKE ", n) + "1" }, 999},
		{func(n int) string { return "SELECT " + rep("1 IS ", n) + "1" }, 999},
		{func(n int) string { return "SELECT " + rep("1 AND ", n) + "1" }, 999},
		{func(n int) string { return "SELECT " + rep("- ", n) + "v.i FROM v" }, 998},
		{func(n int) string { return "SELECT " + rep("- ", n) + "(- 1) COLLATE nocase" }, 997},
		{func(n int) string { return "SELECT " + rep("- ", n) + "CAST(- 1 AS INT)" }, 997},
		{func(n int) string { return "SELECT " + rep("- ", n) + "(1 NOT BETWEEN 1 AND - 1)" }, 996},
		{func(n int) string { return "SELECT " + nest("1 NOT IN (", "1", ",2,3)")(n) }, 499},
		{func(n int) string { return "SELECT " + nest("(", "1", " IN (1,2,3))")(n) }, 999},
		{func(n int) string { return "SELECT " + rep("- ", n) + "(1 IN (1, 2, - 1))" }, 997},
		{func(n int) string { return "SELECT " + rep("- ", n) + "(- 1 IN (1, 2, 3))" }, 997},
		{func(n int) string { return "SELECT " + rep("- ", n) + "(1 IN ())" }, 999},
		{func(n int) string { return "SELECT " + rep("- ", n) + "CASE WHEN 1 THEN - 1 END" }, 997},
		{func(n int) string { return "SELECT " + rep("- ", n) + "like(1, - 1)" }, 997},
		{func(n int) string { return "SELECT " + rep("- ", n) + "(- i) ISNULL FROM v" }, 997},
		{func(n int) string { return "SELECT CAST(" + rep("- ", n) + "1 AS INT)" }, 999},
		{func(n int) string { return "SELECT CAST(" + rep("- ", n) + "1 AS INT) FROM nope" }, 999},
		{func(n int) string { return "SELECT (" + rep("- ", n) + "1) COLLATE nocase FROM nope" }, 999},
		{func(n int) string { return "SELECT (" + rep("- ", n) + "1) COLLATE nocase )" }, 999},
		{func(n int) string { return "SELECT " + rep("- ", n) + "1 )" }, 999},
		{func(n int) string { return "SELECT " + rep("- ", n) + "1 WHERE nope" }, 999},
		{func(n int) string { return "SELECT " + rep("0 AND ", n) + "0" }, 3000},
		// Result columns, counted after * is expanded.
		{func(n int) string { return "SELECT " + strings.TrimSuffix(rep("1,", n), ",") }, 2000},
		{func(n int) string { return "SELECT *" + rep(", 1", n-12) + " FROM v" }, 2000},
		{func(n int) string { return "SELECT " + strings.TrimSuffix(rep("1,", n), ",") + " FROM nope" }, 2000},
	}
	check := func(sql string) {
		t.Helper()
		_, want := sqlitecli.RunErr(t, db, cliPrelude+sql+";")
		_, _, err := query(t, db, sql)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("%.60s... (%d bytes): err = %q, want %q", sql, len(sql), got, want)
		}
	}
	for _, c := range cases {
		for _, n := range []int{c.n, c.n + 1} {
			if n <= 0 {
				continue
			}
			sql := c.f(n)
			check(sql)
			check("EXPLAIN " + sql)
		}
	}
	// Deep nesting fails without exhausting the Go stack.
	for _, sql := range []string{
		"SELECT " + rep("(", 1000000) + "1",
		"SELECT " + rep("- ", 1000000) + "1",
		"SELECT " + rep("1+", 1000000) + "1",
		"SELECT " + rep("like(", 1000000) + "1",
	} {
		if _, _, err := query(t, db, sql); err == nil {
			t.Errorf("%.20s...: no error", sql)
		}
	}
}

// sqliteKeywords are the keywords of sqlite3 3.54.1 (its zKWText table),
// with a few words that are not keywords.
var sqliteKeywords = strings.Fields(
	"ABORT ACTION ADD AFTER ALL ALTER ALWAYS ANALYZE AND AS ASC ATTACH " +
		"AUTOINCREMENT BEFORE BEGIN BETWEEN BY CASCADE CASE CAST CHECK COLLATE " +
		"COLUMN COMMIT CONFLICT CONSTRAINT CREATE CROSS CURRENT CURRENT_DATE " +
		"CURRENT_TIME CURRENT_TIMESTAMP DATABASE DEFAULT DEFERRABLE DEFERRED " +
		"DELETE DESC DETACH DISTINCT DO DROP EACH ELSE END ESCAPE EXCEPT " +
		"EXCLUDE EXCLUSIVE EXISTS EXPLAIN FAIL FILTER FIRST FOLLOWING FOR " +
		"FOREIGN FROM FULL GENERATED GLOB GROUP GROUPS HAVING IF IGNORE " +
		"IMMEDIATE IN INDEX INDEXED INITIALLY INNER INSERT INSTEAD INTERSECT " +
		"INTO IS ISNULL JOIN KEY LAST LEFT LIKE LIMIT MATCH MATERIALIZED " +
		"NATURAL NO NOT NOTHING NOTNULL NULL NULLS OF OFFSET ON OR ORDER OTHERS " +
		"OUTER OVER PARTITION PLAN PRAGMA PRECEDING PRIMARY QUERY RAISE RANGE " +
		"RECURSIVE REFERENCES REGEXP REINDEX RELEASE RENAME REPLACE RESTRICT " +
		"RETURNING RIGHT ROLLBACK ROW ROWS SAVEPOINT SELECT SET TABLE TEMP " +
		"TEMPORARY THEN TIES TO TRANSACTION TRIGGER UNBOUNDED UNION UNIQUE " +
		"UPDATE USING VACUUM VALUES VIEW VIRTUAL WHEN WHERE WINDOW WITH WITHOUT" +
		" TRUE FALSE ROWID x")

// TestKeywordPositions puts every keyword in each place a name can go and
// checks that the statement fails or succeeds as in sqlite3, with the same
// message. A statement this package refuses as unsupported is skipped:
// after a construct that is not implemented, sqlite3 may go on to a
// different syntax error.
func TestKeywordPositions(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, valuesSetup)
	forms := []string{
		"SELECT %s FROM p",
		"SELECT %s",
		"SELECT 1 %s",
		"SELECT a %s FROM p",
		"SELECT 1 AS %s",
		"SELECT * FROM %s",
		"SELECT * FROM p %s",
		"SELECT * FROM p AS %s",
		"SELECT * FROM main.%s",
		"SELECT a FROM p WHERE %s",
		"SELECT a FROM p WHERE a = %s",
		"SELECT %s(1)",
		"SELECT %s()",
		"SELECT p.%s FROM p",
		"SELECT %s.a FROM p",
		"SELECT CAST(1 AS %s)",
		"SELECT CAST(1 AS INT %s)",
		"SELECT 1 COLLATE %s = 1",
		"SELECT 1 %s 2",
		"SELECT -%s",
		"SELECT (%s)",
		"SELECT like(1, 1) %s",
		"SELECT 1 NOT %s",
		"SELECT 1 IS %s",
		"SELECT %s.* FROM p",
	}
	for _, f := range forms {
		t.Run(f, func(t *testing.T) {
			t.Parallel()
			for _, k := range sqliteKeywords {
				// The case of a keyword does not change its class.
				for _, w := range []string{k} {
					sql := fmt.Sprintf(f, w)
					want := cliQuery(t, db, sql)
					cols, rows, err := query(t, db, sql)
					if err != nil && strings.HasPrefix(err.Error(), "unsupported") {
						continue
					}
					switch {
					case want.err != "" || err != nil:
						if err == nil || err.Error() != want.err {
							t.Errorf("%s: err = %v, want %q", sql, err, want.err)
						}
					case !equalStrings(cols, want.cols) || !equalStrings(rows, want.rows):
						t.Errorf("%s: got %q %q, want %q %q", sql, cols, rows, want.cols, want.rows)
					}
				}
			}
		})
	}
}

// TestIndexedTables checks that a query sqlite3 might answer through an
// index is refused, and that other queries on tables with indexes still
// match sqlite3.
func TestIndexedTables(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, `CREATE TABLE t(a, b, c);
		CREATE INDEX tb ON t(b);
		INSERT INTO t VALUES (1, 'z', 10), (2, 'a', 20), (3, 'm', 30);
		CREATE TABLE u(a UNIQUE, b);
		INSERT INTO u VALUES (3, 'x'), (1, 'y'), (2, 'z');
		CREATE TABLE w(id INTEGER PRIMARY KEY DESC, v);
		INSERT INTO w VALUES (10, 'a'), (20, 'b');
		CREATE TABLE k(a, b, c, PRIMARY KEY(a, b));
		INSERT INTO k VALUES (2, 1, 'p'), (1, 2, 'q');
		CREATE TABLE e(a, b);
		CREATE INDEX ee ON e(a + b);
		INSERT INTO e VALUES (1, 2);
		CREATE TABLE q(a, b);
		CREATE INDEX qp ON q(b) WHERE b > 0;
		INSERT INTO q VALUES (1, 2);
		CREATE TABLE m(id INTEGER PRIMARY KEY, a, b);
		CREATE INDEX "m i" ON m("a" COLLATE nocase DESC, b);
		INSERT INTO m VALUES (1, 'B', 2), (2, 'a', 1);`)
	refused := []string{
		"SELECT b FROM t",
		"SELECT rowid FROM t",
		"SELECT a FROM t WHERE b > 'b'",
		"SELECT * FROM t WHERE b = 'a'",
		"SELECT a FROM u",
		"SELECT * FROM u WHERE a = 1",
		"SELECT id FROM w",
		"SELECT * FROM w WHERE id > 5",
		"SELECT a, b FROM k",
		"SELECT * FROM k WHERE a = 1",
		"SELECT * FROM e",
		"SELECT * FROM q",
		"SELECT a, b FROM m",
		"SELECT * FROM m WHERE a = 'a'",
		// sqlite3 scans the table here (the index row is not narrower), but
		// telling that needs its row-width estimates, so these are refused.
		"SELECT * FROM m WHERE b = 1",
		"SELECT id, b FROM m WHERE id > 1",
	}
	for _, q := range refused {
		_, _, err := query(t, db, q)
		if err == nil || !strings.Contains(err.Error(), "unsupported") {
			t.Errorf("%s: err = %v, want unsupported", q, err)
		}
	}
	diffQueries(t, db, []string{
		"SELECT * FROM t",
		"SELECT a, c FROM t WHERE c > 10",
		"SELECT * FROM t WHERE a = 2 OR c = 30",
		"SELECT * FROM t WHERE rowid = 2",
		"SELECT * FROM u WHERE b = 'y'",
		"SELECT * FROM w",
		"SELECT v FROM w WHERE v = 'a'",
		"SELECT * FROM k WHERE b = 1",
	})
}

// TestAnalyzedTables checks that after ANALYZE a constraint on a later
// index column, which sqlite3 may meet with a skip-scan, is refused, and
// that queries leaving the index columns alone still match.
func TestAnalyzedTables(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, `CREATE TABLE ix2(a, b, c);
		CREATE INDEX ix2i ON ix2(a, b);
		WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM n WHERE x < 300)
		INSERT INTO ix2 SELECT x % 3, 'b' || (x % 10), 'c' || x FROM n;
		CREATE TABLE t(id INTEGER PRIMARY KEY, a, b, c);
		CREATE INDEX ti ON t(id);
		INSERT INTO t SELECT rowid, a, b, c FROM ix2;
		CREATE TABLE s(id INTEGER PRIMARY KEY, a, b);
		CREATE INDEX sai ON s(a, id);
		INSERT INTO s SELECT rowid, a, b FROM ix2;
		CREATE TABLE r(a, b);
		CREATE INDEX ra ON r(a);
		INSERT INTO r SELECT a, b FROM ix2;
		CREATE TABLE u(a INTEGER PRIMARY KEY, b);
		INSERT INTO u SELECT rowid, b FROM ix2;
		ANALYZE;`)
	for _, q := range []string{
		"SELECT c FROM ix2 WHERE b = 'b7'",
		"SELECT c FROM ix2 WHERE c = 'c7' AND b > 'b'",
		"SELECT b FROM t WHERE id > 290",
		"SELECT b FROM t WHERE rowid > 290",
		"SELECT b FROM t WHERE id GLOB 'a*'",
		"SELECT b FROM t WHERE id BETWEEN 5 AND 9",
		"SELECT b FROM s WHERE id > 290",
		// sqlite_stat1 holds the row count of u, which weighs an IN or
		// OR loop against a scan differently.
		"SELECT b FROM u WHERE a IN (1, 2)",
		"SELECT b FROM u WHERE a = 1 OR a = 2",
	} {
		_, _, err := query(t, db, q)
		if err == nil || !strings.Contains(err.Error(), "unsupported") {
			t.Errorf("%s: err = %v, want unsupported", q, err)
		}
	}
	diffQueries(t, db, []string{
		"SELECT c FROM ix2 WHERE c = 'c7'",
		"SELECT * FROM sqlite_stat1",
		"SELECT b FROM t WHERE b = 'b7'",
		"SELECT b FROM r WHERE rowid > 290",
		"SELECT b FROM u WHERE a > 290",
	})
}

// exprGen generates random expressions over the columns of v.
type exprGen struct {
	r *rand.Rand
}

var (
	genLeaves = []string{
		"0", "1", "-1", "2", "7", "2147483648", "9223372036854775807", "-9223372036854775808",
		"0.5", "-2.5", "1e300", "3.0", "0.1", "'1'", "'abc'", "'ABC'", "' 12 '", "'12abc'", "''",
		"'1e3'", "'-0'", "x'01'", "x''", "x'3132'", "NULL", "TRUE", "FALSE",
		"id", "i", "r", "t", "n", "b", "c", "x", "nn", "rt",
	}
	genBinary = []string{"+", "-", "*", "/", "%", "||", "&", "|", "<<", ">>",
		"=", "!=", "<", "<=", ">", ">=", "IS", "IS NOT", "AND", "OR", "LIKE", "GLOB", "NOT LIKE"}
	genUnary = []string{"-", "+", "~", "NOT "}
	genTypes = []string{"INTEGER", "REAL", "TEXT", "BLOB", "NUMERIC"}
)

func (g *exprGen) expr(depth int) string {
	if depth <= 0 || g.r.Intn(4) == 0 {
		return genLeaves[g.r.Intn(len(genLeaves))]
	}
	switch g.r.Intn(14) {
	case 0:
		return genUnary[g.r.Intn(len(genUnary))] + g.expr(depth-1)
	case 1:
		return fmt.Sprintf("CAST(%s AS %s)", g.expr(depth-1), genTypes[g.r.Intn(len(genTypes))])
	case 2:
		return fmt.Sprintf("(%s BETWEEN %s AND %s)", g.expr(depth-1), g.expr(depth-1), g.expr(depth-1))
	case 3:
		return fmt.Sprintf("CASE %s WHEN %s THEN %s ELSE %s END", g.expr(depth-1), g.expr(depth-1), g.expr(depth-1), g.expr(depth-1))
	case 4:
		return fmt.Sprintf("CASE WHEN %s THEN %s WHEN %s THEN %s END", g.expr(depth-1), g.expr(depth-1), g.expr(depth-1), g.expr(depth-1))
	case 5:
		return fmt.Sprintf("(%s IS NULL)", g.expr(depth-1))
	case 6:
		return fmt.Sprintf("(%s COLLATE NOCASE)", g.expr(depth-1))
	case 7:
		return fmt.Sprintf("(%s IS %s)", g.expr(depth-1), []string{"TRUE", "FALSE", "NOT TRUE", "NOT FALSE"}[g.r.Intn(4)])
	case 8:
		return fmt.Sprintf("(%s NOT NULL)", g.expr(depth-1))
	case 9:
		return fmt.Sprintf("(%s %s %s)", genLeaves[g.r.Intn(len(genLeaves))],
			[]string{"LIKE", "GLOB"}[g.r.Intn(2)], []string{"'a%'", "'1%'", "'-*'", "'A_'", "'%'", "'ab'"}[g.r.Intn(6)])
	case 10:
		// The rowid on the left of IN would be an IN loop in WHERE, which is
		// refused.
		left := g.expr(depth - 1)
		for left == "id" || strings.HasPrefix(left, "(id COLLATE") {
			left = g.expr(depth - 1)
		}
		list := make([]string, g.r.Intn(5))
		for k := range list {
			list[k] = g.expr(depth - 1)
		}
		return fmt.Sprintf("(%s %sIN (%s))", left, []string{"", "NOT "}[g.r.Intn(2)], strings.Join(list, ", "))
	}
	return fmt.Sprintf("(%s %s %s)", g.expr(depth-1), genBinary[g.r.Intn(len(genBinary))], g.expr(depth-1))
}

// TestGeneratedExpressions compares random expressions, as result columns
// and as WHERE clauses, with sqlite3.
func TestGeneratedExpressions(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, valuesSetup)
	g := &exprGen{r: rand.New(rand.NewSource(1))}
	n := 150
	if testing.Short() {
		n = 20
	}
	var queries []string
	for k := 0; k < n; k++ {
		queries = append(queries, fmt.Sprintf("SELECT %s, %s FROM v", g.expr(3), g.expr(2)))
		queries = append(queries, fmt.Sprintf("SELECT id FROM v WHERE %s", g.expr(3)))
		// OR terms are analyzed alternative by alternative.
		queries = append(queries, fmt.Sprintf("SELECT id FROM v WHERE (%s) OR (%s AND %s)", g.expr(2), g.expr(2), g.expr(2)))
		queries = append(queries, fmt.Sprintf("SELECT %s", strings.NewReplacer().Replace(g.constExpr(3))))
	}
	diffQueries(t, db, queries)
}

// constExpr is an expression without columns, for SELECT without FROM.
func (g *exprGen) constExpr(depth int) string {
	for {
		e := g.expr(depth)
		hasCol := false
		for _, c := range []string{"id", "i", "r", "t", "n", "b", "c", "x", "nn", "rt"} {
			for _, f := range strings.FieldsFunc(e, func(r rune) bool {
				return !(r >= 'a' && r <= 'z')
			}) {
				if f == c {
					hasCol = true
				}
			}
		}
		if !hasCol {
			return e
		}
	}
}

// TestNumberConversions compares conversions between text and numbers.
func TestNumberConversions(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	db := sqlitecli.NewDB(t, "CREATE TABLE z(a);")
	r := rand.New(rand.NewSource(2))
	var exprs []string
	for k := 0; k < 60; k++ {
		var s string
		switch k % 4 {
		case 0:
			s = strconv.FormatFloat(r.NormFloat64()*1e3, 'g', -1, 64)
		case 1:
			s = fmt.Sprintf("%d.%de%d", r.Intn(100000), r.Intn(1000000), r.Intn(600)-300)
		case 2:
			s = fmt.Sprintf(" %d%d%d ", r.Int63(), r.Int63(), r.Intn(10))
		default:
			s = fmt.Sprintf("%de-%d", r.Int63(), r.Intn(330))
		}
		exprs = append(exprs, fmt.Sprintf("'%s' + 0, CAST('%s' AS REAL), CAST(CAST('%s' AS REAL) AS TEXT)", s, s, s))
	}
	var queries []string
	for i := 0; i < len(exprs); i += 10 {
		queries = append(queries, "SELECT "+strings.Join(exprs[i:i+10], ", "))
	}
	diffQueries(t, db, queries)
}
