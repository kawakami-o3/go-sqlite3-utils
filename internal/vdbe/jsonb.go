package vdbe

import (
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// jsonbSize is jsonbPayloadSize: the lengths of the head and of the payload
// of the element at b[i]. head is 0 if the element does not fit in b.
func jsonbSize(b []byte, i int) (head, size int) {
	if i >= len(b) {
		return 0, 0
	}
	head, size = 1, int(b[i]>>4)
	if size > 11 {
		n := 1 << (size - 12) // the bytes of the size
		if head += n; i+head > len(b) {
			return 0, 0
		}
		size = 0
		for k, c := range b[i+1 : i+head] {
			if n == 8 && k < 4 && c != 0 {
				return 0, 0
			}
			size = size<<8 | int(c)
		}
	}
	if i+head+size > len(b) {
		return 0, 0
	}
	return head, size
}

// isJSONB is jsonArgIsJsonb: it reports whether v looks like JSONB. Only if
// it could also be a JSON text is all of it checked.
func isJSONB(v record.Value) bool {
	if v.Type != record.Blob || len(v.Bytes) == 0 || v.Bytes[0]&0x0f > jsonbObject {
		return false
	}
	c := v.Bytes[0]
	head, size := jsonbSize(v.Bytes, 0)
	return head > 0 && head+size == len(v.Bytes) && (c&0x0f > jsonbFalse || size == 0) &&
		(size > 7 || c != '{' && c != '[' && !isDigit(c) || checkJSONB(v.Bytes, 0, 1) == 0)
}

// checkJSONB is jsonbValidityCheck: it returns 0 if the element at b[i],
// which fits in b, is right, and otherwise the place of the error, from 1.
func checkJSONB(b []byte, i, depth int) int {
	if depth > jsonMaxDepth {
		return i + 1
	}
	head, size := jsonbSize(b, i)
	from, end := i+head, i+head+size
	ok := true
	switch typ := b[i] & 0x0f; typ {
	case jsonbNull, jsonbTrue, jsonbFalse:
		ok = head+size == 1
	case jsonbInt:
		if size > 0 && b[from] == '-' {
			from++
		}
		for j := from; j < end; j++ {
			if !isDigit(b[j]) {
				return j + 1
			}
		}
		ok = from < end
	case jsonbInt + jsonbJSON5:
		if size > 0 && b[from] == '-' {
			from++
		}
		if end-from < 3 || b[from] != '0' {
			return i + 1
		}
		if b[from+1]|0x20 != 'x' {
			return from + 2
		}
		for j := from + 2; j < end; j++ {
			if !cstr(b).isHex(j, 1) {
				return j + 1
			}
		}
	case jsonbFloat, jsonbFloat + jsonbJSON5:
		return checkJSONBFloat(b, i, from, end)
	case jsonbText, jsonbTextJ, jsonbText5:
		return checkJSONBText(b, typ, from, end)
	case jsonbTextRaw:
	case jsonbArray, jsonbObject:
		label := typ == jsonbObject
		j := from
		for j < end {
			h, n := jsonbSize(b, j)
			if h == 0 || j+h+n > end {
				return j + 1
			}
			if t := b[j] & 0x0f; label && (t < jsonbText || t > jsonbTextRaw) {
				return j + 1
			}
			if bad := checkJSONB(b, j, depth+1); bad != 0 {
				return bad
			}
			label = typ == jsonbObject && !label
			j += h + n
		}
		if typ == jsonbObject && !label {
			return j + 1
		}
	default:
		ok = false
	}
	if !ok {
		return i + 1
	}
	return 0
}

// checkJSONBFloat checks the number b[j:end] of the element at i.
func checkJSONBFloat(b []byte, i, j, end int) int {
	json5 := b[i]&0x0f != jsonbFloat
	if j < end && b[j] == '-' {
		j++
	}
	if end-j < 2 {
		return i + 1
	}
	point, exp := false, false
	switch {
	case b[j] == '.':
		if !json5 || !isDigit(b[j+1]) {
			return j + 1
		}
		point = true
		j += 2
	case b[j] == '0' && !json5:
		if j+3 > end || b[j+1] != '.' && b[j+1]|0x20 != 'e' {
			return j + 1
		}
		j++
	}
	for ; j < end; j++ {
		switch c := b[j]; {
		case isDigit(c):
		case c == '.':
			if point || exp || !json5 && (j == end-1 || !isDigit(b[j+1])) {
				return j + 1
			}
			point = true
		case c|0x20 == 'e':
			if exp || j == end-1 {
				return j + 1
			}
			if b[j+1] == '+' || b[j+1] == '-' {
				if j++; j == end-1 {
					return j + 1
				}
			}
			exp = true
		default:
			return j + 1
		}
	}
	if !point && !exp {
		return i + 1
	}
	return 0
}

// checkJSONBText checks the payload b[j:end] of a string.
func checkJSONBText(b []byte, typ byte, j, end int) int {
	for ; j < end; j++ {
		switch c := b[j]; {
		case c < 0x20 || c == '"':
			if typ != jsonbText5 {
				return j + 1
			}
		case c == '\\':
			if typ == jsonbText || j+1 >= end {
				return j + 1
			}
			switch e := b[j+1]; {
			case strings.IndexByte("\"\\/bfnrt\x00", e) >= 0: // strchr finds the NUL too
				j++
			case e == 'u':
				if j+5 >= end || !cstr(b).isHex(j+2, 4) {
					return j + 1
				}
				j++
			case typ != jsonbText5:
				return j + 1
			default:
				r, n := unescapeJSON(b[j:end])
				if r == jsonBadChar {
					return j + 1
				}
				j += n - 1
			}
		}
	}
	return 0
}

// jsonBadChar is JSON_INVALID_CHAR.
const jsonBadChar = 0x99999

// unescapeJSON is jsonUnescapeOneChar: the character that the escape at the
// start of z stands for, and the length of the escape. Line ends that are
// escaped are skipped. The digits of \u and \x are not checked.
func unescapeJSON(z []byte) (r uint32, n int) {
	if len(z) < 2 {
		return jsonBadChar, len(z)
	}
	hex := func(i, n int) (v uint32) {
		for _, c := range z[i : i+n] {
			v = v<<4 | uint32(c+9*(c>>6&1))&0xf
		}
		return v
	}
	switch c := z[1]; c {
	case 'u':
		if len(z) < 6 {
			return jsonBadChar, len(z)
		}
		r = hex(2, 4)
		if r&0xfc00 == 0xd800 && len(z) >= 12 && z[6] == '\\' && z[7] == 'u' {
			if low := hex(8, 4); low&0xfc00 == 0xdc00 {
				return (r&0x3ff)<<10 + low&0x3ff + 0x10000, 12
			}
		}
		return r, 6
	case 'b':
		return '\b', 2
	case 'f':
		return '\f', 2
	case 'n':
		return '\n', 2
	case 'r':
		return '\r', 2
	case 't':
		return '\t', 2
	case 'v':
		return '\v', 2
	case '0':
		if len(z) > 2 && isDigit(z[2]) {
			return jsonBadChar, 2
		}
		return 0, 2
	case '\'', '"', '/', '\\':
		return uint32(c), 2
	case 'x':
		if len(z) < 4 {
			return jsonBadChar, len(z)
		}
		return hex(2, 2), 4
	case 0xe2, '\r', '\n':
		skip := escapedLineEnds(z)
		switch {
		case skip == 0:
			return jsonBadChar, len(z)
		case skip == len(z):
			return 0, skip
		case z[skip] == '\\':
			r, n = unescapeJSON(z[skip:])
		default:
			r, n = readUTF8(z[skip:])
		}
		return r, skip + n
	}
	return jsonBadChar, 2
}

// escapedLineEnds is jsonBytesToBypass: the length of the line ends at the
// start of z, each after a backslash.
func escapedLineEnds(z cstr) int {
	i := 0
	for z.at(i) == '\\' {
		switch {
		case z.at(i+1) == '\n':
			i += 2
		case z.at(i+1) == '\r' && z.at(i+2) == '\n':
			i += 3
		case z.at(i+1) == '\r':
			i += 2
		case z.isLineSeparator(i + 1):
			i += 4
		default:
			return i
		}
	}
	return i
}

// readUTF8 is sqlite3Utf8ReadLimited: the character at the start of z and its
// length, without a check of its encoding.
func readUTF8(z []byte) (r uint32, n int) {
	r, n = uint32(z[0]), 1
	if r < 0xc0 {
		return r, n
	}
	r = uint32(utf8Trans1[r-0xc0])
	for n < min(len(z), 4) && z[n]&0xc0 == 0x80 {
		r = r<<6 + uint32(z[n]&0x3f)
		n++
	}
	return r, n
}
