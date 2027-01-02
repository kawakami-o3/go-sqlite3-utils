package vdbe

import (
	"bytes"
	"errors"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// The JSON functions, after json.c. A JSON text is turned into JSONB, the
// binary form that the jsonb functions return: each element is a byte with
// its type in the low 4 bits and the size of its payload, or how many bytes
// after it hold that size, in the high 4, and then the payload.
const (
	jsonbNull    = 0
	jsonbTrue    = 1
	jsonbFalse   = 2
	jsonbInt     = 3
	jsonbFloat   = 5
	jsonbText    = 7  // no escapes
	jsonbTextJ   = 8  // with the escapes of JSON
	jsonbText5   = 9  // with those of JSON5
	jsonbTextRaw = 10 // to be escaped
	jsonbArray   = 11
	jsonbObject  = 12

	// Added to jsonbInt: a number that only JSON5 allows, and one that is
	// not an integer.
	jsonbJSON5    = 1
	jsonbNotAnInt = 2
)

const jsonMaxDepth = 1000

var errMalformedJSON = errors.New("malformed JSON")

// What jsonParse.element returns when it finds no element: errPos is the
// place of the character, unless it is at the end of the text.
const (
	jsonEnd      = 0
	jsonError    = -1
	jsonEndBrace = -2
	jsonEndArray = -3
	jsonComma    = -4
	jsonColon    = -5
)

// jsonParse is JsonParse: a JSON text and the JSONB made of it.
type jsonParse struct {
	text   cstr
	blob   []byte
	depth  int
	nonstd bool // the text uses JSON5
	errPos int  // where the text is wrong
}

// parseJSON is jsonConvertTextToBlob. It reports whether text is JSON, or
// JSON5; if not, errPos is set.
func parseJSON(text cstr) (*jsonParse, bool) {
	p := &jsonParse{text: text}
	i := p.element(0)
	if i <= 0 {
		return p, false
	}
	i = p.skipSpace(i)
	if text.at(i) != 0 {
		i += text.json5Space(i)
		if text.at(i) != 0 {
			return p, false
		}
		p.nonstd = true
	}
	return p, true
}

// appendNode is jsonBlobAppendNode: it appends the head of an element with n
// bytes of payload, and the payload if it is known.
func (p *jsonParse) appendNode(typ byte, n int, payload []byte) {
	p.blob = append(appendJSONBHead(p.blob, typ, n), payload...)
}

func appendJSONBHead(b []byte, typ byte, n int) []byte {
	switch {
	case n <= 11:
		return append(b, typ|byte(n)<<4)
	case n <= 0xff:
		return append(b, typ|0xc0, byte(n))
	case n <= 0xffff:
		return append(b, typ|0xd0, byte(n>>8), byte(n))
	}
	return append(b, typ|0xe0, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
}

// setSize is jsonBlobChangePayloadSize: it makes n the payload size of the
// element at i. It returns by how much the head grew.
func (p *jsonParse) setSize(i, n int) int {
	old := 1
	switch p.blob[i] >> 4 {
	case 12:
		old = 2
	case 13:
		old = 3
	case 14:
		old = 5
	case 15:
		old = 9
	}
	var buf [5]byte
	head := appendJSONBHead(buf[:0], p.blob[i]&0x0f, n)
	if len(head) == old {
		copy(p.blob[i:], head)
	} else {
		p.blob = append(p.blob[:i], append(head, p.blob[i+old:]...)...)
	}
	return len(head) - old
}

// fail records a syntax error at i.
func (p *jsonParse) fail(i int) int {
	p.errPos = i
	return jsonError
}

// failUnless is fail unless x, a result of element, is an error already.
func (p *jsonParse) failUnless(x, i int) int {
	if x != jsonError {
		p.errPos = i
	}
	return jsonError
}

// element is jsonTranslateTextToBlob: it appends the element at text[i] to
// the blob and returns the place after it, or one of the codes above.
func (p *jsonParse) element(i int) int {
	z := p.text
	for {
		switch z.at(i) {
		case '{':
			return p.object(i)
		case '[':
			return p.array(i)
		case '\'', '"':
			return p.str(i)
		case 't':
			return p.word(i, "true", jsonbTrue)
		case 'f':
			return p.word(i, "false", jsonbFalse)
		case '+', '-', '.', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
			return p.number(i)
		case '}':
			p.errPos = i
			return jsonEndBrace
		case ']':
			p.errPos = i
			return jsonEndArray
		case ',':
			p.errPos = i
			return jsonComma
		case ':':
			p.errPos = i
			return jsonColon
		case 0:
			return jsonEnd
		case '\t', '\n', '\r', ' ':
			i = p.skipSpace(i)
		case '\v', '\f', '/', 0xc2, 0xe1, 0xe2, 0xe3, 0xef:
			n := z.json5Space(i)
			if n == 0 {
				return p.fail(i)
			}
			i += n
			p.nonstd = true
		default:
			if bytes.HasPrefix(z[i:], []byte("null")) && !isAlnum(z.at(i+4)) {
				p.blob = append(p.blob, jsonbNull)
				return i + 4
			}
			return p.nanOrInf(i)
		}
	}
}

func (p *jsonParse) word(i int, word string, typ byte) int {
	if !bytes.HasPrefix(p.text[i:], []byte(word)) || isAlnum(p.text.at(i+len(word))) {
		return p.fail(i)
	}
	p.blob = append(p.blob, typ)
	return i + len(word)
}

func (p *jsonParse) nanOrInf(i int) int {
	for _, w := range []string{"inf", "infinity", "NaN", "QNaN", "SNaN"} {
		if !p.text.hasPrefixFold(i, w) || isAlnum(p.text.at(i+len(w))) {
			continue
		}
		if w[0] == 'i' {
			p.appendNode(jsonbFloat, 5, []byte("9e999"))
		} else {
			p.blob = append(p.blob, jsonbNull)
		}
		p.nonstd = true
		return i + len(w)
	}
	return p.fail(i)
}

// open begins the object or array at text[i]. It returns the place of its
// head in the blob; its size is set when the end is found.
func (p *jsonParse) open(typ byte, i int) (head int, ok bool) {
	head = len(p.blob)
	p.appendNode(typ, len(p.text)-i, nil)
	p.depth++
	if p.depth > jsonMaxDepth {
		p.errPos = i
		return 0, false
	}
	return head, true
}

func (p *jsonParse) close(head, start int) {
	p.setSize(head, len(p.blob)-start)
	p.depth--
}

// after looks for a comma or the end of an object or array, whose code is
// end, from text[j] on. more is set at a comma.
func (p *jsonParse) after(j int, end byte, code int) (next int, more, ok bool) {
	j = p.skipSpace(j)
	switch p.text.at(j) {
	case ',':
		return j, true, true
	case end:
		return j, false, true
	}
	switch p.element(j) { // JSON5 space
	case jsonComma:
		return p.errPos, true, true
	case code:
		return p.errPos, false, true
	}
	p.errPos = j
	return 0, false, false
}

func (p *jsonParse) array(i int) int {
	head, ok := p.open(jsonbArray, i)
	if !ok {
		return jsonError
	}
	start := len(p.blob)
	for j, more := i+1, true; ; j++ {
		x := p.element(j)
		if x == jsonEndArray {
			j = p.errPos
			p.nonstd = p.nonstd || len(p.blob) != start // a comma at the end
			more = false
		} else if x <= 0 {
			return p.failUnless(x, j)
		} else if j, more, ok = p.after(x, ']', jsonEndArray); !ok {
			return jsonError
		}
		if !more {
			p.close(head, start)
			return j + 1
		}
	}
}

func (p *jsonParse) object(i int) int {
	head, ok := p.open(jsonbObject, i)
	if !ok {
		return jsonError
	}
	start := len(p.blob)
	for j, more := i+1, true; ; j++ {
		label := len(p.blob)
		x := p.element(j)
		if x == jsonEndBrace {
			j = p.errPos
			p.nonstd = p.nonstd || len(p.blob) != start
			p.close(head, start)
			return j + 1
		}
		if x <= 0 {
			j += p.text.json5Space(j)
			if n := p.name(j); n > 0 {
				x = j + n
			} else {
				return p.failUnless(x, j)
			}
		}
		if t := p.blob[label] & 0x0f; t < jsonbText || t > jsonbTextRaw {
			return p.fail(j)
		}
		if j = p.skipSpace(x); p.text.at(j) != ':' {
			if x = p.element(j); x != jsonColon {
				return p.failUnless(x, j)
			}
			j = p.errPos
		}
		j++
		if x = p.element(j); x <= 0 {
			return p.failUnless(x, j)
		}
		if j, more, ok = p.after(x, '}', jsonEndBrace); !ok {
			return jsonError
		}
		if !more {
			p.close(head, start)
			return j + 1
		}
	}
}

// name appends the label without quotes at text[j], as JSON5 allows, and
// returns its length, 0 if there is none.
func (p *jsonParse) name(j int) int {
	z, typ, k := p.text, byte(jsonbText), j
	for {
		c := z.at(k)
		switch {
		case c == '\\' && z.at(k+1) == 'u' && z.isHex(k+2, 4):
			typ = jsonbTextJ
		case !isIDChar(c) || k == j && isDigit(c) || k > j && z.json5Space(k) > 0:
			if k > j {
				p.appendNode(typ, k-j, z[j:k])
				p.nonstd = true
			}
			return k - j
		}
		k++
	}
}

func (p *jsonParse) str(i int) int {
	z, typ := p.text, byte(jsonbText)
	quote := z[i]
	if quote == '\'' {
		p.nonstd = true
	}
	json5 := func() { typ, p.nonstd = jsonbText5, true }
	j := i + 1
	for ; z.at(j) != quote; j++ {
		switch c := z.at(j); {
		case c == 0:
			return p.fail(j)
		case c < 0x20:
			json5()
		case c == '"':
			typ = jsonbText5
		case c == '\\':
			j++
			switch c := z.at(j); {
			case bytes.IndexByte([]byte(`"\/bfnrt`), c) >= 0 || c == 'u' && z.isHex(j+1, 4):
				if typ == jsonbText {
					typ = jsonbTextJ
				}
			case c == '\'' || c == 'v' || c == '\n' || c == '0' && !isDigit(z.at(j+1)) || z.isLineSeparator(j) || c == 'x' && z.isHex(j+1, 2):
				json5()
			case c == '\r':
				if z.at(j+1) == '\n' {
					j++
				}
				json5()
			default:
				return p.fail(j)
			}
		}
	}
	p.appendNode(typ, j-i-1, z[i+1:j])
	return j + 1
}

func (p *jsonParse) number(i int) int {
	z := p.text
	var isJSON5, point, exp bool
	json5 := func() { isJSON5, p.nonstd = true, true }
	done := func(j int) int {
		typ := byte(jsonbInt)
		if point || exp {
			typ += jsonbNotAnInt
		}
		if isJSON5 {
			typ += jsonbJSON5
		}
		if z[i] == '+' {
			i++
		}
		p.appendNode(typ, j-i, z[i:j])
		return j
	}
	digits := i // after the sign
	switch z[i] {
	case '+', '-':
		p.nonstd = p.nonstd || z[i] == '+'
		digits++
		switch {
		case isDigit(z.at(digits)):
		case z.hasPrefixFold(digits, "inf"):
			p.nonstd = true
			if z[i] == '-' {
				p.appendNode(jsonbFloat, 6, []byte("-9e999"))
			} else {
				p.appendNode(jsonbFloat, 5, []byte("9e999"))
			}
			if z.hasPrefixFold(i+4, "inity") {
				return i + 9
			}
			return i + 4
		case z.at(digits) == '.':
			json5()
		default:
			return p.fail(i)
		}
	case '.':
		if !isDigit(z.at(i + 1)) {
			return p.fail(i)
		}
		json5()
	}
	if z.at(digits) == '0' {
		if x := z.at(digits + 1); isDigit(x) {
			return p.fail(i + 1)
		} else if (x == 'x' || x == 'X') && z.isHex(digits+2, 1) {
			json5()
			j := digits + 3
			for z.isHex(j, 1) {
				j++
			}
			return done(j)
		}
	}
	// endsInPoint allows a point without digits after it, as JSON5 does.
	endsInPoint := func(j int) bool {
		if isDigit(z[j-1]) {
			return true
		}
		if z[j-1] != '.' || j-2 < i || !isDigit(z[j-2]) {
			p.errPos = j
			return false
		}
		json5()
		return true
	}
	for j := digits; ; j++ {
		switch c := z.at(j); {
		case isDigit(c):
		case c == '.':
			if point || exp {
				return p.fail(j)
			}
			point = true
		case c == 'e' || c == 'E':
			if !endsInPoint(j) {
				return jsonError
			}
			if exp {
				return p.fail(j)
			}
			exp = true
			if s := z.at(j + 1); s == '+' || s == '-' {
				j++
			}
			if !isDigit(z.at(j + 1)) {
				return p.fail(j)
			}
		default:
			if !endsInPoint(j) {
				return jsonError
			}
			return done(j)
		}
	}
}

// skipSpace returns the place after the spaces of JSON at text[i].
func (p *jsonParse) skipSpace(i int) int {
	for {
		switch p.text.at(i) {
		case '\t', '\n', '\r', ' ':
			i++
		default:
			return i
		}
	}
}

// isHex reports whether s has n hexadecimal digits at i.
func (s cstr) isHex(i, n int) bool {
	_, ok := s.hexDigits(i, n)
	return ok
}

// hasPrefixFold reports whether s has w at i, in any case.
func (s cstr) hasPrefixFold(i int, w string) bool {
	return i+len(w) <= len(s) && equalFold(string(s[i:i+len(w)]), w)
}

func isAlnum(c byte) bool { return isDigit(c) || 'a' <= c|0x20 && c|0x20 <= 'z' }

// isIDChar is sqlite3IsIdChar.
func isIDChar(c byte) bool { return isAlnum(c) || c == '_' || c == '$' || c >= 0x80 }

// isLineSeparator reports whether U+2028 or U+2029 is at i.
func (s cstr) isLineSeparator(i int) bool {
	return s.at(i) == 0xe2 && s.at(i+1) == 0x80 && s.at(i+2)|1 == 0xa9
}

// json5Space is json5Whitespace: the length of the spaces and comments that
// JSON5 allows at s[i].
func (s cstr) json5Space(i int) int {
	from := i
	for {
		switch c := s.at(i); {
		case '\t' <= c && c <= '\r' || c == ' ':
			i++
		case c == '/' && s.at(i+1) == '*':
			n := bytes.Index(s[i+2:], []byte("*/"))
			if n < 0 {
				return i - from
			}
			i += n + 4
		case c == '/' && s.at(i+1) == '/':
			for i += 2; s.at(i) != 0 && s.at(i) != '\n' && s.at(i) != '\r' && !s.isLineSeparator(i); i++ {
			}
			if s.isLineSeparator(i) {
				i += 2
			}
			if s.at(i) != 0 {
				i++
			}
		case c >= 0x80:
			n := s.unicodeSpace(i)
			if n == 0 {
				return i - from
			}
			i += n
		default:
			return i - from
		}
	}
}

// unicodeSpace returns the length of the space outside ASCII at s[i], 0 if
// there is none.
func (s cstr) unicodeSpace(i int) int {
	for _, r := range "\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff" {
		if w := string(r); i+len(w) <= len(s) && string(s[i:i+len(w)]) == w {
			return len(w)
		}
	}
	return 0
}

// parseJSONArg is parseJSON of an argument that is not JSONB. A BLOB is read
// as a text.
func parseJSONArg(v record.Value) (*jsonParse, bool) {
	z, _ := cText(v)
	return parseJSON(z)
}

// jsonArg is jsonParseFuncArg: the JSONB of an argument, nil for NULL or after
// an error.
func jsonArg(v record.Value) ([]byte, error) {
	if v.Type == record.Null {
		return nil, nil
	}
	if isJSONB(v) {
		return v.Bytes, nil
	}
	p, ok := parseJSONArg(v)
	if !ok {
		return nil, errMalformedJSON
	}
	return p.blob, nil
}

func jsonbFunc(args []record.Value, _ Collation) (record.Value, error) {
	blob, err := jsonArg(args[0])
	switch {
	case blob == nil:
		return null, err
	case len(blob) > lengthLimit:
		return null, errTooBig
	}
	return record.BlobValue(blob), nil
}

func jsonValidFunc(args []record.Value, _ Collation) (record.Value, error) {
	flags := int64(1)
	if len(args) == 2 {
		if flags = IntValue(args[1]); flags < 1 || flags > 15 {
			return null, errors.New("FLAGS parameter to json_valid() must be between 1 and 15")
		}
	}
	if args[0].Type == record.Null {
		return null, nil
	}
	if isJSONB(args[0]) {
		return intVal(int64(b2i(flags&4 != 0 || flags&8 != 0 && checkJSONB(args[0].Bytes, 0, 1) == 0))), nil
	}
	p, ok := parseJSONArg(args[0])
	return intVal(int64(b2i(ok && (flags&2 != 0 || flags&1 != 0 && !p.nonstd)))), nil
}

func jsonErrorFunc(args []record.Value, _ Collation) (record.Value, error) {
	if args[0].Type == record.Null {
		return null, nil
	}
	if isJSONB(args[0]) {
		return intVal(int64(checkJSONB(args[0].Bytes, 0, 1))), nil
	}
	p, ok := parseJSONArg(args[0])
	if ok {
		return intVal(0), nil
	}
	return intVal(int64(p.errPos - continuations(p.text[:p.errPos]) + 1)), nil
}
