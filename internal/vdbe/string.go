package vdbe

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"strconv"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/fp"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// This file holds the built-in functions on text and blobs (func.c). Some
// read a text up to its first NUL, as a C string, and others all of its
// bytes: cstr is for the first.

// lengthLimit is SQLITE_MAX_LENGTH, the most bytes in a value or a row.
const lengthLimit = 1000000000

var errTooBig = errors.New("string or blob too big")

// substrFunc is substr(x, p1[, p2]): p2 characters, or bytes of a blob, from
// the p1th. A negative p1 counts from the end, and a negative p2 takes those
// before p1.
func substrFunc(args []record.Value, _ Collation) (record.Value, error) {
	b, isBlob := funcText(args[0]), args[0].Type == record.Blob
	if args[0].IsNull() || args[1].IsNull() || len(args) == 3 && args[2].IsNull() || isBlob && len(b) == 0 {
		return null, nil
	}
	z, p1, p2, n := cstr(b), IntValue(args[1]), int64(math.MaxInt64), int64(len(b))
	if len(args) == 3 {
		p2 = IntValue(args[2])
	}
	if p1 < 0 {
		if !isBlob {
			n = int64(utf8CharLen(z))
		}
		p1 += n
		if p1 < 0 {
			if p2 < 0 {
				p2 = 0
			} else {
				p2 += p1
			}
			p1 = 0
		}
	} else if p1 > 0 {
		p1--
	} else if p2 > 0 {
		p2--
	}
	if p2 < 0 {
		if p2 < -p1 {
			p2 = p1
		} else {
			p2 = -p2
		}
		p1 -= p2
	}
	if isBlob {
		p1 = min(p1, n)
		p2 = min(p2, n-p1)
		return record.BlobValue(bytes.Clone(b[p1 : p1+p2])), nil
	}
	// A byte that continues a character is one of its own if it comes
	// first, with those after it: utf8CharLen counts each.
	skip := func(i int, chars int64) int {
		for ; chars > 0 && z.at(i) != 0; chars-- {
			lead := z.at(i) >= 0x80
			for i++; lead && z.at(i)&0xc0 == 0x80; i++ {
			}
		}
		return i
	}
	start := skip(0, p1)
	return textVal(bytes.Clone(b[start:skip(start, p2)])), nil
}

// instrFunc is instr(haystack, needle): the position of needle in characters,
// or in bytes if both are blobs.
func instrFunc(args []record.Value, _ Collation) (record.Value, error) {
	if args[0].IsNull() || args[1].IsNull() {
		return null, nil
	}
	hay, needle := funcText(args[0]), funcText(args[1])
	isText := args[0].Type != record.Blob || args[1].Type != record.Blob
	for n := int64(1); len(needle) <= len(hay); n++ {
		if bytes.HasPrefix(hay, needle) {
			return intVal(n), nil
		}
		for hay = hay[1:]; isText && len(hay) > 0 && hay[0]&0xc0 == 0x80; hay = hay[1:] {
		}
	}
	return intVal(0), nil
}

// trimFunc is trim(x[, chars]), or ltrim or rtrim.
func trimFunc(left, right bool) func([]record.Value, Collation) (record.Value, error) {
	return func(args []record.Value, _ Collation) (record.Value, error) {
		if args[0].IsNull() || len(args) == 2 && args[1].IsNull() {
			return null, nil
		}
		b, chars := funcText(args[0]), [][]byte{{' '}}
		if len(args) == 2 {
			chars = nil
			set := cstr(funcText(args[1]))
			for i := 0; set.at(i) != 0; {
				start := i
				set.skipUTF8(&i)
				chars = append(chars, set[start:i])
			}
		}
		trim := func(cut func(b, char []byte) ([]byte, bool)) {
			for found := true; found && len(b) > 0; {
				for _, c := range chars {
					if b, found = cut(b, c); found {
						break
					}
				}
				found = found && len(chars) > 0
			}
		}
		if left {
			trim(bytes.CutPrefix)
		}
		if right {
			trim(bytes.CutSuffix)
		}
		return textVal(bytes.Clone(b)), nil
	}
}

func replaceFunc(args []record.Value, _ Collation) (record.Value, error) {
	if args[0].IsNull() || args[1].IsNull() {
		return null, nil
	}
	s, pattern := funcText(args[0]), funcText(args[1])
	if cstr(pattern).at(0) == 0 {
		return textVal(bytes.Clone(s)), nil
	}
	if args[2].IsNull() {
		return null, nil
	}
	with := funcText(args[2])
	if grow := len(with) - len(pattern); len(s) >= lengthLimit || grow > 0 && len(s)+bytes.Count(s, pattern)*grow > lengthLimit {
		return null, errTooBig
	}
	return textVal(bytes.ReplaceAll(s, pattern, with)), nil
}

// upperHex returns the hexadecimal digits of b after before.
func upperHex(before string, b []byte) []byte {
	out := hex.AppendEncode(append(make([]byte, 0, len(before)+2*len(b)+1), before...), b)
	copy(out[len(before):], bytes.ToUpper(out[len(before):]))
	return out
}

func hexFunc(args []record.Value, _ Collation) (record.Value, error) {
	b := funcText(args[0])
	if 2*len(b)+1 > lengthLimit {
		return null, errTooBig
	}
	return textVal(upperHex("", b)), nil
}

// hexDigits reads n hexadecimal digits at i, and reports whether they all are.
func (s cstr) hexDigits(i, n int) (uint32, bool) {
	var v uint32
	for end := i + n; i < end; i++ {
		c := s.at(i)
		switch {
		case '0' <= c && c <= '9':
			c -= '0'
		case 'a' <= c|0x20 && c|0x20 <= 'f':
			c = c | 0x20 - 'a' + 10
		default:
			return 0, false
		}
		v = v<<4 | uint32(c)
	}
	return v, true
}

// unhexFunc is unhex(x[, pass]): NULL if x is not pairs of digits, with only
// characters of pass between them.
func unhexFunc(args []record.Value, _ Collation) (record.Value, error) {
	if args[0].IsNull() || len(args) == 2 && args[1].IsNull() {
		return null, nil
	}
	pass := map[uint32]bool{}
	if len(args) == 2 {
		p := cstr(funcText(args[1]))
		for i := 0; i < len(p); {
			pass[p.utf8Read(&i)] = true
		}
	}
	z := cstr(funcText(args[0]))
	out := []byte{}
	for i := 0; z.at(i) != 0; {
		if _, ok := z.hexDigits(i, 1); !ok {
			if !pass[z.utf8Read(&i)] {
				return null, nil
			}
			continue
		}
		v, ok := z.hexDigits(i, 2)
		if !ok {
			return null, nil
		}
		out = append(out, byte(v))
		i += 2
	}
	return record.BlobValue(out), nil
}

func unicodeFunc(args []record.Value, _ Collation) (record.Value, error) {
	z := cstr(funcText(args[0]))
	if z.at(0) == 0 {
		return null, nil
	}
	i := 0
	return intVal(int64(z.utf8Read(&i))), nil
}

// appendUTF8 is sqlite3AppendOneUtf8Character: unlike utf8.AppendRune it
// takes surrogates, and cuts what is over 21 bits.
func appendUTF8(b []byte, c uint32) []byte {
	switch tail := 0x80 | byte(c&0x3f); {
	case c < 0x80:
		return append(b, byte(c))
	case c < 0x800:
		return append(b, 0xc0|byte(c>>6), tail)
	case c < 0x10000:
		return append(b, 0xe0|byte(c>>12), 0x80|byte(c>>6&0x3f), tail)
	default:
		return append(b, 0xf0|byte(c>>18&7), 0x80|byte(c>>12&0x3f), 0x80|byte(c>>6&0x3f), tail)
	}
}

func charFunc(args []record.Value, _ Collation) (record.Value, error) {
	out := []byte{}
	for _, v := range args {
		c := IntValue(v)
		if c < 0 || c > 0x10ffff {
			c = 0xfffd
		}
		out = appendUTF8(out, uint32(c))
	}
	return textVal(out), nil
}

func concatFunc(args []record.Value, _ Collation) (record.Value, error) {
	return joinValues(args, nil), nil
}

func concatWSFunc(args []record.Value, _ Collation) (record.Value, error) {
	if args[0].IsNull() {
		return null, nil
	}
	return joinValues(args[1:], funcText(args[0])), nil
}

// joinValues is concatFuncCore: the values that are not NULL, with sep between.
func joinValues(args []record.Value, sep []byte) record.Value {
	var parts [][]byte
	for _, v := range args {
		if !v.IsNull() {
			parts = append(parts, funcText(v))
		}
	}
	return textVal(bytes.Join(parts, sep))
}

// quoteFunc is quote(), or unistr_quote() with escape: the value as an SQL
// literal (sqlite3QuoteValue).
func quoteFunc(escape bool) func([]record.Value, Collation) (record.Value, error) {
	return func(args []record.Value, _ Collation) (record.Value, error) {
		var out []byte
		switch v := args[0]; v.Type {
		case record.Null:
			out = []byte("NULL")
		case record.Integer:
			out = strconv.AppendInt(nil, v.Int, 10)
		case record.Real:
			switch {
			case math.IsInf(v.Float, 1):
				out = []byte("9.0e+999")
			case math.IsInf(v.Float, -1):
				out = []byte("-9.0e+999")
			default:
				out = []byte(fp.Format(v.Float))
			}
		case record.Blob:
			if 2*len(v.Bytes)+5 > lengthLimit {
				return null, errTooBig
			}
			out = append(upperHex("X'", v.Bytes), '\'')
		case record.Text:
			s, _, _ := bytes.Cut(v.Bytes, []byte{0})
			s = bytes.ReplaceAll(s, []byte("'"), []byte("''"))
			if escape && bytes.ContainsFunc(s, func(r rune) bool { return r < 0x20 }) {
				out = append(escapeControls([]byte("unistr('"), s), "')"...)
			} else {
				out = append(append(append(make([]byte, 0, len(s)+2), '\''), s...), '\'')
			}
			if len(out) >= lengthLimit {
				return null, errTooBig
			}
		}
		return textVal(out), nil
	}
}

// escapeControls appends s to out with its backslashes and control
// characters as unistr() reads them.
func escapeControls(out, s []byte) []byte {
	for _, c := range s {
		switch {
		case c == '\\':
			out = append(out, `\\`...)
		case c < 0x20:
			out = hex.AppendEncode(append(out, `\u00`...), []byte{c})
		default:
			out = append(out, c)
		}
	}
	return out
}

// unistrFunc is unistr(): \XXXX, \uXXXX, \+XXXXXX and \UXXXXXXXX are
// characters, and \\ is a backslash.
func unistrFunc(args []record.Value, _ Collation) (record.Value, error) {
	if args[0].IsNull() {
		return null, nil
	}
	z := cstr(funcText(args[0]))
	out := make([]byte, 0, len(z))
	for i := 0; i < len(z); {
		if z[i] == 0 { // the search for the next backslash ends
			out = append(out, z[i:]...)
			break
		}
		if z[i] != '\\' {
			out = append(out, z[i])
			i++
			continue
		}
		i++
		digits := 4
		switch z.at(i) {
		case '\\':
			out = append(out, '\\')
			i++
			continue
		case '+':
			digits = 6
			i++
		case 'u':
			i++
		case 'U':
			digits = 8
			i++
		}
		c, ok := z.hexDigits(i, digits)
		if !ok {
			return null, errors.New("invalid Unicode escape")
		}
		out = appendUTF8(out, c)
		i += digits
	}
	return textVal(out), nil
}

// zeroblobFunc is zeroblob(n). sqlite3 keeps the number of zeros alone for as
// long as it can; the values are the same.
func zeroblobFunc(args []record.Value, _ Collation) (record.Value, error) {
	n := max(IntValue(args[0]), 0)
	if n > lengthLimit {
		return null, errTooBig
	}
	return record.BlobValue(make([]byte, n)), nil
}
