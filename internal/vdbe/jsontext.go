package vdbe

import (
	"errors"
	"strconv"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

var errJSONTooDeep = errors.New("JSON nested too deep")

// jsonWriter is JsonString: it makes a JSON text of JSONB.
type jsonWriter struct {
	blob  []byte
	out   []byte
	depth int // of arrays and objects around
	err   error

	indent []byte // of json_pretty
}

// fail records an error. That the JSON is too deep goes before others.
func (w *jsonWriter) fail(err error) {
	if w.err != errJSONTooDeep {
		w.err = err
	}
}

func (w *jsonWriter) write(s string) { w.out = append(w.out, s...) }

// result is jsonReturnString.
func (w *jsonWriter) result() (record.Value, error) {
	if w.err == nil && len(w.out) > lengthLimit {
		w.err = errTooBig
	}
	if w.err != nil {
		return null, w.err
	}
	return textVal(w.out), nil
}

// appendJSONChars appends s as it is written in a JSON string.
func appendJSONChars(out, s []byte) []byte {
	for _, b := range s {
		switch {
		case b == '"' || b == '\\':
			out = append(out, '\\', b)
		case b >= 0x20:
			out = append(out, b)
		case 1<<b&0x3700 != 0:
			out = append(out, '\\', "btn?fr"[b-8])
		default:
			out = append(out, '\\', 'u', '0', '0', hexDigits[b>>4], hexDigits[b&15])
		}
	}
	return out
}

// element is jsonTranslateBlobToText: it writes the element at blob[i] and
// returns the place after it. Not every error in the blob is found.
func (w *jsonWriter) element(i int) int {
	head, size := jsonbSize(w.blob, i)
	if head == 0 {
		w.fail(errMalformedJSON)
		return len(w.blob) + 1
	}
	from := i + head
	end := from + size
	payload := w.blob[from:end]
	switch typ := w.blob[i] & 0x0f; typ {
	case jsonbNull:
		w.write("null")
		return i + 1
	case jsonbTrue:
		w.write("true")
		return i + 1
	case jsonbFalse:
		w.write("false")
		return i + 1
	case jsonbInt, jsonbFloat, jsonbInt + jsonbJSON5, jsonbFloat + jsonbJSON5:
		switch {
		case size == 0:
			w.fail(errMalformedJSON)
		case typ == jsonbInt+jsonbJSON5:
			w.hex(payload)
		case typ == jsonbFloat+jsonbJSON5:
			w.float5(payload)
		default:
			w.out = append(w.out, payload...)
		}
	case jsonbText, jsonbTextJ:
		w.out = append(append(append(w.out, '"'), payload...), '"')
	case jsonbText5:
		w.text5(payload)
	case jsonbTextRaw:
		w.out = append(appendJSONChars(append(w.out, '"'), payload), '"')
	case jsonbArray, jsonbObject:
		open, end, seps := jsonBrackets(typ)
		w.write(open)
		if w.depth++; w.depth > jsonMaxDepth {
			w.fail(errJSONTooDeep)
		}
		n, j := 0, from
		for ; j < from+size && w.err == nil; n++ {
			if n > 0 {
				w.out = append(w.out, seps[n%2])
			}
			j = w.element(j)
		}
		w.depth--
		if j > from+size || typ == jsonbObject && n%2 == 1 {
			w.fail(errMalformedJSON)
		}
		w.write(end)
	default:
		w.fail(errMalformedJSON)
	}
	return end
}

// jsonBrackets returns what is around the elements of an array or object, and
// what is between them, before those with an even and an odd number.
func jsonBrackets(typ byte) (open, end, seps string) {
	if typ == jsonbArray {
		return "[", "]", ",,"
	}
	return "{", "}", ",:"
}

// hex writes the hexadecimal integer z in decimal.
func (w *jsonWriter) hex(z cstr) {
	k := 2
	if z[0] == '-' {
		w.write("-")
		k++
	} else if z[0] == '+' {
		k++
	}
	var u uint64
	big := false
	for ; k < len(z); k++ {
		d, ok := z.hexDigits(k, 1)
		if !ok {
			w.fail(errMalformedJSON)
			return
		}
		if u>>60 != 0 {
			big = true
		} else {
			u = u<<4 | uint64(d)
		}
	}
	if big {
		w.write("9.0e999")
	} else {
		w.out = strconv.AppendUint(w.out, u, 10)
	}
}

// float5 writes the number z with digits on both sides of its point.
func (w *jsonWriter) float5(z cstr) {
	k := 0
	if z[0] == '-' {
		w.write("-")
		if k++; len(z) == 1 {
			w.fail(errMalformedJSON)
			return
		}
	}
	if z[k] == '.' {
		w.write("0")
	}
	for ; k < len(z); k++ {
		w.out = append(w.out, z[k])
		if z[k] == '.' && !isDigit(z.at(k+1)) {
			w.write("0")
		}
	}
}

// text5 writes the payload z of a string with the escapes of JSON5.
func (w *jsonWriter) text5(z cstr) {
	w.write(`"`)
	for i := 0; i < len(z); i++ {
		if z[i] != '\\' {
			w.out = appendJSONChars(w.out, z[i:i+1])
			continue
		}
		if i++; i == len(z) {
			w.fail(errMalformedJSON)
			break
		}
		switch z[i] {
		case '\'':
			w.write("'")
		case 'v':
			w.write(`\u000b`)
		case 'x':
			if i+2 >= len(z) {
				w.fail(errMalformedJSON)
				return
			}
			w.write(`\u00`)
			w.out = append(w.out, z[i+1:i+3]...)
			i += 2
		case '0':
			w.write(`\u0000`)
		case '\r':
			if z.at(i+1) == '\n' {
				i++
			}
		case '\n':
		case 0xe2:
			if !z.isLineSeparator(i) {
				w.fail(errMalformedJSON)
				return
			}
			i += 2
		default:
			w.out = append(w.out, '\\', z[i])
		}
	}
	w.write(`"`)
}

// pretty is jsonTranslateBlobToPrettyText: element with each value on a line
// of its own.
func (w *jsonWriter) pretty(i, level int) int {
	head, size := jsonbSize(w.blob, i)
	typ := byte(jsonbNull)
	if head > 0 {
		typ = w.blob[i] & 0x0f
	}
	if typ != jsonbArray && typ != jsonbObject {
		return w.element(i)
	}
	open, end, _ := jsonBrackets(typ)
	w.write(open)
	j, last := i+head, i+head+size
	if j < last {
		level++
		if level >= jsonMaxDepth {
			w.fail(errJSONTooDeep)
		}
		for sep := "\n"; w.err == nil; sep = ",\n" {
			w.write(sep)
			w.margin(level)
			if typ == jsonbObject {
				w.depth = level
				if j = w.element(j); j > last {
					w.fail(errMalformedJSON)
					break
				}
				w.write(": ")
			}
			if j = w.pretty(j, level); j >= last {
				if j > last && typ == jsonbArray {
					w.fail(errMalformedJSON)
				}
				break
			}
		}
		w.write("\n")
		w.margin(level - 1)
	}
	w.write(end)
	return last
}

func (w *jsonWriter) margin(level int) {
	for range level {
		if len(w.out) > lengthLimit {
			w.fail(errTooBig)
			return
		}
		w.out = append(w.out, w.indent...)
	}
}

func jsonFunc(args []record.Value, _ Collation) (record.Value, error) {
	blob, err := jsonArg(args[0])
	if blob == nil {
		return null, err
	}
	w := &jsonWriter{blob: blob}
	w.element(0)
	return w.result()
}

func jsonPrettyFunc(args []record.Value, _ Collation) (record.Value, error) {
	blob, err := jsonArg(args[0])
	if blob == nil {
		return null, err
	}
	w := &jsonWriter{blob: blob, indent: []byte("    ")}
	if len(args) == 2 {
		if z, ok := cText(args[1]); ok {
			w.indent = z
		}
	}
	w.pretty(0, 0)
	return w.result()
}
