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
	jsonFrom  = flag.Int("jsonfrom", 0, "first seed of TestJSONRandom")
	jsonSeeds = flag.Int("jsonseeds", 4, "number of seeds of TestJSONRandom")
)

// jsonTexts are JSON, JSON5 and neither. \x in them is a byte.
var jsonTexts = []string{
	"", " ", "{}", "[]", "[ ]", "{ }", "[]x", "{}x", "[1]x", "[1] x", "[1] ,", "1 2", "}", "]", ",", ":", " ]", "[}", "{]", "[:", "[,1]", "[1,]", "[1,,2]", "[1 2]", "[1", "[1,", "[", "{", "[1 ,2 , 3 ]", "[1\v]", "[1\v,2]", "[1\f2]", "[1/**/]", "[1/**/,/**/2]",
	`{"a":1}`, `{"a" : 1 , "b" : [2] }`, `{"a":1,}`, `{"a":1,,}`, `{,}`, `{"a"}`, `{"a" 1}`, `{"a":}`, `{"a":1 "b":2}`, `{"a":1`, `{"a"`, `{"a":`, `{"a":1]`, `{1:2}`, `{true:1}`, `{null:1}`, `{[]:1}`, `{"a"/**/:/**/1/**/}`, "{\"a\"\v:1\v,\"b\":2}", `{"a":1}}`, `{"a"  ,1}`, "{\"a\"\v,1}", `{"a":x}`, `{"a":1 x}`,
	`{a:1}`, `{a_$9:1}`, `{$:1}`, `{_:1}`, `{9a:1}`, `{é:1}`, `{あ:1}`, "{a\u00a0:1}", "{a\u2003b:1}", "{\u2003a:1}", `{tru:1}`, `{nul:1}`, `{truex:1}`, `{Infinity:1}`, `{NaN:1}`, `{infin:1}`, `{\u0061:1}`, `{a\u0062c:1}`, `{a\u006:1}`, `{\x61:1}`, `{a-b:1}`, `{/**/a/**/:1}`, `{a b:1}`, `{a`, `{a:`, `{a,`, "{\na\n:\n1\n}", `{:1}`, `{+1:1}`,
	`"a"`, `'a'`, `"a'b"`, `'a"b'`, `"a`, `'a`, `"a'`, `"`, `"\`, `"\"`, `"\""`, `"\\"`, `"\/\b\f\n\r\t"`, `"\u00e9"`, `"\u00g9"`, `"\u12"`, `"\x41"`, `"\x4"`, `"\v"`, `"\'"`, `"\0"`, `"\01"`, `"\0a"`, `"\a"`, `"\1"`, "\"a\tb\"", "\"\x01\"", "\"\x7f\"", "\"a\nb\"", "\"a\\\nb\"", "\"a\\\rb\"", "\"a\\\r\nb\"", "\"a\\\u2028b\"", "\"a\\\u2029b\"", "\"a\\\u2027b\"", "\"a\u2028b\"", `"\u0041\x41\u0041"`, `"\x41\n"`, `"\n\x41"`, `'\n"'`, `"あいう"`, `"😀"`, "\"\xff\"", "'\\\"'", `""`, `''`, `"abcdefghijk"`, `"abcdefghijkl"`, `"é`, `"éx\q"`, `["é", あ]`,
	"0", "-0", "+0", "1", "-1", "+1", "01", "-01", "+01", "00", "0x1F", "0X1f", "-0x1f", "+0x1f", "0x", "0xg", "-0x", "1.5", "-1.5", "+1.5", "1.", "-1.", "+1.", ".5", "-.5", "+.5", ".", "-.", "+.", "-", "+", "1.5.5", "1..5", "1e5", "1E5", "1e+5", "1e-5", "1e", "1e+", "1ee5", "1e5e5", "1e5.5", "1.e5", ".e5", "-.e5", "+.e5", ".5e5", "1.5e5", "1.5e", "5.e", "-e5", "- 1", "--1", "+-1", "12345678901234567890", "1a", "1.5x", "0.5", "0e1", "0.", "-0.", "0.e1", "1_0", "1.e", "1.ex",
	"true", "false", "null", "TRUE", "True", "tru", "truex", "true1", "true_", "falsey", "nullx", "nul", "t", "f", "n", "true ", "trueé",
	"inf", "Inf", "INF", "infinity", "Infinity", "INFINITY", "infi", "infinit", "infinityx", "-inf", "+inf", "-Infinity", "+Infinity", "-infinit", "-infx", "-INFINITYx", "-in", "+i", "NaN", "nan", "NAN", "nanx", "QNaN", "qnan", "SNaN", "snan", "-NaN", "xNaN", "na",
	"[nullx]", "[null1]", "[truex]", "[infx]", "{01:1}", "{1.5.5:1}", "\v/*", "[1\v/* x]", "[\f /x]", "/**/1", "/* x */ 1 /* y */", "// c\n1", "1 // c", "1 // c\n", "1//", "/*", "/**", "/*/", "/*/1", "/**/", "/***/1", "1/*", "1/**", "/", "/x", "1 /", "//\n", "// a\r1", "// a\u20281", "// a\u20291", "// a\u20271", "1 // a\u2028", "1 // a\u2028x",
	"\u00a01", "\u16801", "\u20001", "\u200a1", "\u200b1", "\u20281", "\u20291", "\u202f1", "\u205f1", "\u205e1", "\u30001", "\u30011", "\ufeff1", "\ufefe1", "1\ufeff", "1\u00a0 \v", "1 \u00a1", "\xc2", "\xe2\x80", "\xe21", "é", "\v1", "\f1", "\v", "1\v",
	"[1,2.5,\"x\",null,true,false,[],{},[[[]]]]", `{"a":{"b":{"c":[1,{"d":2}]}},"a":3}`, "[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15]", `[0xff,+5,.5,'x',NaN,Infinity,-Infinity,/*c*/{k:1,},]`,
}

// sqlBytes is s as a text in SQL.
func sqlBytes(s string) string { return fmt.Sprintf("CAST(x'%x' AS TEXT)", s) }

// TestJSONText compares how a JSON text is read: the JSONB made of it, and
// where it is wrong.
func TestJSONText(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	var stmts []string
	texts := append([]string{
		"\"" + strings.Repeat("x", 255) + "\"", "\"" + strings.Repeat("x", 256) + "\"", "[" + strings.Repeat("1,", 127) + "10]", "[" + strings.Repeat("1,", 127) + "1000]",
		"\"" + strings.Repeat("x", 65535) + "\"", "[[\"" + strings.Repeat("x", 65533) + "\"]]", "{\"a\":\"" + strings.Repeat("x", 65536) + "\"}",
		strings.Repeat("[", 1000) + strings.Repeat("]", 1000), strings.Repeat("[", 1001) + strings.Repeat("]", 1001), strings.Repeat("{a:", 1000) + "1" + strings.Repeat("}", 1000), strings.Repeat("{a:", 1001),
		"[" + strings.Repeat("[],", 1500) + "[]]",
	}, jsonTexts...)
	for _, s := range texts {
		x := sqlBytes(s)
		stmts = append(stmts, fmt.Sprintf("SELECT json_valid(%s), json_valid(%[1]s, 2), json_error_position(%[1]s)", x), showValues("jsonb("+x+")"))
	}
	setup := "CREATE TABLE n(v); INSERT INTO n VALUES (NULL), (0), (-5), (1.5), (1e300), (9e999), (-9e999), ('1'), (9223372036854775807);"
	for _, f := range []string{"jsonb(v)", "json_valid(v)", "json_valid(v, 2)", "json_error_position(v)"} {
		stmts = append(stmts, showValues(f+" FROM n"))
	}
	for f := range 18 {
		stmts = append(stmts, fmt.Sprintf("SELECT json_valid('[1]', %d), json_valid('[1,]', %[1]d), json_valid('[', %[1]d), json_valid(NULL, %[1]d)", f-1))
	}
	stmts = append(stmts, "SELECT json_valid('1', NULL)", "SELECT json_valid('1', '3x')", "SELECT json_valid('1', 2.9)", "SELECT json_valid(x'31', 99)", "SELECT json_valid(NULL, 16)",
		"SELECT json_valid()", "SELECT json_valid(1, 2, 3)", "SELECT jsonb()", "SELECT jsonb(1, 2)", "SELECT json_error_position(1, 2)",
		"SELECT json_error_position('[1,' || char(0) || '2]'), jsonb('1' || char(0) || 'x')", "SELECT typeof(jsonb('[1]')) || 'x', length(jsonb('[1, 2]'))")
	diffQueries(t, sqlitecli.NewDB(t, setup), stmts)
}

// TestJSONTextPlans compares the programs and the files written with them.
func TestJSONTextPlans(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	comparePlans(t, "CREATE TABLE t(a, b); INSERT INTO t VALUES ('[1]', 1), ('[1,]', 2), ('x', 3), (NULL, 4), (5, 5);", []string{
		"SELECT b FROM t WHERE json_valid(a)", "SELECT json_valid(a), count(*) FROM t GROUP BY 1", "SELECT json_error_position(a) FROM t ORDER BY 1, b", "SELECT jsonb(a) FROM t WHERE json_valid(a, 2)",
		"CREATE INDEX i ON t(json_error_position(a), b)", "CREATE INDEX j ON t(b) WHERE json_valid(a, 2)", "SELECT b FROM t WHERE json_error_position(a) = 0", "SELECT b FROM t WHERE json_valid(a, 2) AND b > 1",
		"INSERT INTO t VALUES ('{a:1}', 6), ('{a 1}', 7)", "UPDATE t SET a = jsonb('[1,2]') WHERE b = 3 AND 0", "UPDATE t SET a = jsonb(a) WHERE json_valid(a) AND 0", "UPDATE t SET b = jsonb('[' || b || ']')",
		"DELETE FROM t WHERE json_error_position(a) > 1", "INSERT INTO t SELECT jsonb('[1,2,3]'), 8", "UPDATE t SET a = jsonb(a) WHERE json_valid(a, 6)", "INSERT INTO t VALUES (x'2b1331', 9)", "INSERT INTO t VALUES (1, jsonb('['))", "UPDATE t SET b = jsonb(a)", "SELECT * FROM t",
	})
}

// jsonbNode is an element of JSONB whose head has n bytes for the size, or as
// few as it takes if n is -1.
func jsonbNode(typ byte, payload string, n int) string {
	size := len(payload)
	if n < 0 {
		for n = 0; size > 11 && n < 8 && (n == 0 || size>>(8*n) > 0); n = max(1, 2*n) {
		}
	}
	if n == 0 {
		return string([]byte{typ | byte(size)<<4}) + payload
	}
	head := []byte{typ | map[int]byte{1: 0xc0, 2: 0xd0, 4: 0xe0, 8: 0xf0}[n]}
	for k := n - 1; k >= 0; k-- {
		head = append(head, byte(size>>(8*k)))
	}
	return string(head) + payload
}

// jsonbPayloads are payloads of numbers and strings, good and bad.
var jsonbPayloads = []string{
	"", "0", "1", "-", "-1", "12", "1a", "-a", "a", "--1", "0x1", "0X1F", "-0x1f", "-0x", "0x", "0xg", "0x1g", "1x1", "0y1", "-1x1", "00x1",
	"1.5", "-1.5", "1.", "-1.", ".5", "-.5", ".", "-.", "..", "0.5", "-0.5", "0.", "00.5", "01.5", "0e1", "0E1", "0.0", "0x5", "1e5", "1E5", "1e+5", "1e-5", "1e", "1e+", "1e+e", "1ee5", "1e5e5", "1.5.5", "1e5.5", "1.e5", ".e5", "15", "1.5e5", "1.a", "9e999", "-9e999", "1e+.", "-5", "+1.5",
	"abc", "a'b", `a"b`, `a\b`, "a\tb", "a\x1fb", "a\x7fb", "é", "\xff", `\`, `a\`, `\n`, `\"`, `\\`, `\/\b\f\r\t`, "\\\x00", "\\\x00x", `\u0041`, `\u004`, `\u004g`, `\u00e9x`, `\v`, `\'`, `\0`, `\01`, `\0a`, `\x41`, `\x4`, `\xzz`, `\xz`, `\a`, `\1`,
	"\\\n", "\\\r", "\\\r\n", "\\\na", "\\\r\na", "\\\ra", "\\\n\\\n", "\\\n\\\r\\", "\\\n\\", "\\\n\\uzzzz", "\\\n\\uzzz", "\\\n\\xzz", "\\\n\\q", "\\\n\\v\"", "\\\n\"", "\\\n\\01", "\\\n\\ud83d\\ude00\"", "\\\n\\ud83d\\u0041\"", "\\\n\\ud83d\\uzezz\"", "\\\n\\ud83d\\utezz", "\\\n\\u0041\\utezz", "\\\r\n\\q", "\\\n\xf8\x82\x99\xa6\x99",
	"\\\u2028", "\\\u2029a", "\\\u2027", "\\\xe2", "\\\xe2\x80", "\\\u2028\\", "\\\né\"", "\\\n\xe3\x81", "\\\n\xff\x80\x80\x80\x80\"", "\\\n\xf2\x99\xa6\x99", "\\\n\xf2\x99\xa6\x98", "\\\n\xc0\x80\"", "\\\n\x80\"", "\\\n\xe3a\"",
	"abcdefg", "abcdefgh", "abcdefghijk", "abcdefghijkl", "12345678901234567890",
}

// TestJSONB compares how BLOBs are read: as JSONB, or as JSON texts.
func TestJSONB(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	blobs := []string{"", "\x00", "\x01", "\x02", "\x10\x00", "\x11a", "\x0d", "\x0e", "\x0f", "\x1d1", "\xc0", "\xc0\x00", "\xd0\x00", "\xd0\x00\x00", "\xe0\x00\x00\x00", "\xe0\x00\x00\x00\x00", "\xf0\x00\x00\x00\x00\x00\x00\x00", "\xf0\x00\x00\x00\x00\x00\x00\x00\x00",
		"\xf3\x00\x00\x00\x00\x00\x00\x00\x0112", "\xf3\x00\x00\x00\x01\x00\x00\x00\x011", "\xf3\x01\x00\x00\x00\x00\x00\x00\x011", "\xe3\xff\xff\xff\xff1", "\xf3\x00\x00\x00\x00\xff\xff\xff\xff1", "\xc3\x021", "\x131x", "\x23", "\x2b\x131", "\x3b\x131", "\x3b\x131\x00", "\x2b\x23"}
	blobs = append(blobs, jsonTexts...) // also {, [ and digits as heads
	for typ := range byte(16) {
		for _, x := range jsonbPayloads {
			n := jsonbNode(typ, x, -1)
			blobs = append(blobs, n, jsonbNode(11, n, 1), jsonbNode(12, jsonbNode(7, "a", 0)+n, 4))
		}
		one := jsonbNode(3, "1", 0)
		blobs = append(blobs, jsonbNode(12, jsonbNode(typ, "", 0)+one, -1), jsonbNode(12, jsonbNode(typ, "abc", 2)+one, 8), jsonbNode(12, jsonbNode(7, "abcdefg", 1)+one+jsonbNode(typ, "", 0), 1), jsonbNode(12, strings.Repeat(jsonbNode(7, "ab", 0)+one, 3)+jsonbNode(typ, "x", 0)+one, -1))
	}
	for _, n := range []int{255, 256, 65535, 65536} {
		for _, k := range []int{-1, 4, 8} {
			blobs = append(blobs, jsonbNode(7, strings.Repeat("x", n), k), jsonbNode(11, strings.Repeat("\x00", n), k))
		}
	}
	for _, n := range []int{998, 999, 1000, 1001} {
		x, y := "\x00", "\x00"
		for range n {
			x, y = jsonbNode(11, x, -1), jsonbNode(12, "\x07"+y, -1)
		}
		blobs = append(blobs, x, y)
	}
	// The four digits go on in the next element.
	blobs = append(blobs, jsonbNode(11, jsonbNode(8, `\u004`, 0)+jsonbNode(3, "123", 0)+jsonbNode(7, "abcdef", 0), -1))
	compareJSONB(t, blobs)
}

// compareJSONB compares the JSON functions on blobs, and on the same as texts
// as far as they go.
func compareJSONB(t *testing.T, blobs []string) {
	t.Helper()
	var rows []string
	for _, b := range blobs {
		rows = append(rows, fmt.Sprintf("(x'%x')", b))
	}
	var flags []string
	for f := 1; f < 16; f++ {
		flags = append(flags, fmt.Sprintf("json_valid(v, %d)", f))
	}
	diffQueries(t, sqlitecli.NewDB(t, "CREATE TABLE j(v); INSERT INTO j VALUES "+strings.Join(rows, ",")+";"), []string{
		"SELECT rowid, json_valid(v), " + strings.Join(flags, ", ") + ", json_error_position(v), substr(hex(v), 1, 200) FROM j",
		"SELECT rowid, hex(jsonb(v)), typeof(jsonb(v)) FROM j WHERE json_valid(v, 6)",
		"SELECT jsonb(v) FROM j WHERE NOT json_valid(v, 6)",
	})
}

// jsonGen makes random JSON5.
type jsonGen struct{ r *rand.Rand }

func (g jsonGen) pick(list ...string) string { return list[g.r.Intn(len(list))] }

func (g jsonGen) space() string {
	if g.r.Intn(5) > 0 {
		return ""
	}
	return g.pick(" ", "\n", "\t ", "\r\n", "\v", "/* c */", "// c\n", "\u00a0", "\u2028", "  ")
}

func (g jsonGen) str() string {
	quote := g.pick(`"`, `"`, `"`, `'`)
	var b strings.Builder
	for range g.r.Intn(6) {
		b.WriteString(g.pick("a", "xyz", "é", "あ", `\n`, `\"`, `\\`, `\u0041`, `\u00e9`, `\ud83d\ude00`, `\x41`, `\'`, `\0`, "\\\n", "\t", " ", "0123456789", "/", "$"))
	}
	return quote + b.String() + quote
}

func (g jsonGen) value(depth int) string {
	s := g.space()
	switch k := g.r.Intn(10); {
	case k < 2 && depth > 0:
		var items []string
		for range g.r.Intn(5) {
			items = append(items, g.value(depth-1))
		}
		s += "[" + strings.Join(items, ",") + g.pick("", "", "", ",") + g.space() + "]"
	case k < 4 && depth > 0:
		var items []string
		for range g.r.Intn(5) {
			items = append(items, g.space()+g.pick(g.str(), g.str(), "a", "b_1", "$x", "é", `\u0061b`, "nul")+g.space()+":"+g.value(depth-1))
		}
		s += "{" + strings.Join(items, ",") + g.pick("", "", "", ",") + g.space() + "}"
	case k < 6:
		s += g.str()
	default:
		s += g.pick("0", "1", "-12", "3.25", "1e5", "-1.5E-3", "0x1F", "+7", ".5", "5.", "true", "false", "null", "NaN", "Infinity", "-inf", "123456789012345678901234567890")
	}
	return s + g.space()
}

// text is a JSON text, often with a few bytes changed.
func (g jsonGen) text() string {
	s := []byte(g.value(4))
	for range g.r.Intn(4) {
		i := g.r.Intn(len(s) + 1)
		switch g.r.Intn(3) {
		case 0:
			s = append(s[:i:i], append([]byte(g.pick("[", "]", "{", "}", ",", ":", `"`, "'", `\`, "0", "1", "e", ".", "-", "+", "x", "/", "*", " ", "\x01", "\xe2", "u")), s[i:]...)...)
		case 1:
			if i < len(s) {
				s = append(s[:i:i], s[i+1:]...)
			}
		case 2:
			if len(s) > 1 && g.r.Intn(3) == 0 {
				s = s[:max(i, 1)]
			}
		}
	}
	return string(s)
}

// TestJSONRandom compares the JSON functions on random texts.
func TestJSONRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *jsonFrom; seed < *jsonFrom+*jsonSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			g := jsonGen{rand.New(rand.NewSource(int64(seed)))}
			var rows []string
			for range 1000 {
				rows = append(rows, "("+sqlBytes(g.text())+")")
			}
			diffQueries(t, sqlitecli.NewDB(t, "CREATE TABLE j(v); INSERT INTO j VALUES "+strings.Join(rows, ",")+";"), []string{
				"SELECT rowid, json_valid(v), json_valid(v, 2), json_error_position(v), hex(v) FROM j",
				"SELECT rowid, hex(jsonb(v)), hex(v) FROM j WHERE json_valid(v, 2)",
				"SELECT count(*) > 200 AND count(*) < 900 FROM j WHERE json_valid(v, 2)",
			})
		})
	}
}

// jsonb is random JSONB. Some of it is not valid.
func (g jsonGen) jsonb(depth int) string {
	size := []int{-1, -1, -1, -1, 1, 2, 4, 8}[g.r.Intn(8)]
	if k := g.r.Intn(10); k < 4 && depth > 0 {
		var b strings.Builder
		for range g.r.Intn(5) {
			if k < 2 {
				b.WriteString(jsonbNode(7, g.pick("a", "b", "key", ""), -1))
			}
			b.WriteString(g.jsonb(depth - 1))
		}
		return jsonbNode([]byte{12, 11}[k/2], b.String(), size)
	}
	switch k := g.r.Intn(8); k {
	case 0:
		return string([]byte{byte(g.r.Intn(3))})
	case 1:
		return jsonbNode(3, g.pick("0", "1", "-12", "12345678901234567890"), size)
	case 2:
		return jsonbNode(5, g.pick("1.5", "-0.25", "1e5", "1.5e+300", "9e999"), size)
	case 3:
		return jsonbNode(g.pick("\x04", "\x06")[0], g.pick("0x1F", "-0xab", ".5", "5.", "-.5e1"), size)
	case 4:
		return jsonbNode(byte(7+g.r.Intn(4)), jsonbPayloads[g.r.Intn(len(jsonbPayloads))], size)
	}
	s := g.str()
	return jsonbNode(byte(9+g.r.Intn(2)), s[1:len(s)-1], size)
}

// TestJSONBRandom compares the JSON functions on random JSONB, often with a few
// bytes changed.
func TestJSONBRandom(t *testing.T) {
	t.Parallel()
	requirePinned(t)
	for seed := *jsonFrom; seed < *jsonFrom+*jsonSeeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			g := jsonGen{rand.New(rand.NewSource(int64(seed)))}
			var blobs []string
			for range 1000 {
				b := []byte(g.jsonb(4))
				for range g.r.Intn(3) {
					if i := g.r.Intn(len(b)); g.r.Intn(2) == 0 {
						b[i] = byte(g.r.Intn(256))
					} else {
						b[i] ^= 1 << g.r.Intn(8)
					}
				}
				blobs = append(blobs, string(b))
			}
			compareJSONB(t, blobs)
		})
	}
}
