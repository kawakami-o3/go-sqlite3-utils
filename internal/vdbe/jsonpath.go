package vdbe

import (
	"bytes"
	"errors"
	"fmt"
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// What lookup returns for no element.
const (
	lookupNotFound = -1 - iota
	lookupMalformed
	lookupTooDeep
	lookupBadPath
)

// jsonDoc is JSONB to search.
type jsonDoc struct {
	blob  []byte
	depth int
}

// lookup is jsonLookupStep: the place of the element that path, without its $,
// leads to from the element at root, or why there is none. A mistake in the path
// is found only if the elements before it are.
func (p *jsonDoc) lookup(root int, path cstr) int {
	if len(path) == 0 {
		return root
	}
	typ := p.blob[root] & 0x0f
	head, size := jsonbSize(p.blob, root)
	j, end := root+head, root+head+size
	switch path[0] {
	case '.':
		key, raw, rest := pathKey(path[1:])
		if rest == nil {
			return lookupBadPath
		}
		if typ != jsonbObject {
			return lookupNotFound
		}
		for j < end {
			t := p.blob[j] & 0x0f
			head, size = jsonbSize(p.blob, j)
			label := j + head
			value := label + size
			if t < jsonbText || t > jsonbTextRaw || head == 0 || value >= end || p.blob[value]&0x0f > jsonbObject {
				return lookupMalformed
			}
			head, size = jsonbSize(p.blob, value)
			j = value + head + size
			if sameLabel(key, raw, p.blob[label:value], t == jsonbText || t == jsonbTextRaw) {
				if head == 0 || j > end {
					return lookupMalformed
				}
				return p.into(value, rest)
			}
			if head == 0 {
				return lookupMalformed
			}
		}
	case '[':
		if typ != jsonbArray {
			return lookupNotFound
		}
		k, rest := p.pathIndex(root, path)
		if rest == nil {
			return k
		}
		for ; j < end; k-- {
			if k == 0 {
				return p.into(j, rest)
			}
			if head, size = jsonbSize(p.blob, j); head == 0 {
				return lookupMalformed
			}
			j += head + size
		}
	default:
		return lookupBadPath
	}
	if j > end {
		return lookupMalformed
	}
	return lookupNotFound
}

func (p *jsonDoc) into(i int, rest cstr) int {
	if p.depth++; p.depth >= jsonMaxDepth {
		return lookupTooDeep
	}
	defer func() { p.depth-- }()
	return p.lookup(i, rest)
}

// pathKey splits path after the name at its start, which raw tells to have no
// escapes. rest is nil if there is no name.
func pathKey(path cstr) (key []byte, raw bool, rest cstr) {
	if path.at(0) != '"' {
		n := bytes.IndexAny(path, ".[")
		if n < 0 {
			n = len(path)
		}
		if n == 0 {
			return nil, false, nil
		}
		return path[:n], true, path[n:]
	}
	i := 1
	for i < len(path) && path[i] != '"' {
		if path[i] == '\\' && i+1 < len(path) {
			i++
		}
		i++
	}
	if i >= len(path) {
		return nil, false, nil
	}
	key = path[1:i]
	return key, !slices.Contains(key, '\\'), path[i+1:]
}

// pathIndex reads the index in brackets at the start of path, for the array at
// root. If rest is nil, k is the result of lookup.
func (p *jsonDoc) pathIndex(root int, path cstr) (k int, rest cstr) {
	// A number too big for any array stays so, whatever digits follow.
	number := func(i int) (n, next int) {
		for ; isDigit(path.at(i)); i++ {
			if n < 0xffffffff {
				n = n*10 + int(path[i]-'0')
			}
		}
		return n, i
	}
	k, i := number(1)
	if i == 1 && path.at(1) == '#' {
		k, i = jsonbCount(p.blob, root), 2
		if path.at(2) == '-' && isDigit(path.at(3)) {
			var n int
			if n, i = number(3); n > k {
				return lookupNotFound, nil
			}
			k -= n
		}
	}
	if i == 1 || path.at(i) != ']' {
		return lookupBadPath, nil
	}
	return k, path[i+1:]
}

// jsonbCount is jsonbArrayCount: the number of elements in the array at b[i].
func jsonbCount(b []byte, i int) (k int) {
	head, size := jsonbSize(b, i)
	end := i + head + size
	for i += head; head > 0 && i < end; k++ {
		head, size = jsonbSize(b, i)
		i += head + size
	}
	return k
}

// sameLabel is jsonLabelCompare: whether the names a and b are equal, where raw
// ones have no escapes.
func sameLabel(a []byte, rawA bool, b []byte, rawB bool) bool {
	if rawA && rawB {
		return bytes.Equal(a, b)
	}
	next := func(z *[]byte, raw bool) (r uint32) {
		n := 0
		switch {
		case len(*z) == 0:
			return 0
		case raw || (*z)[0] != '\\':
			r, n = readUTF8(*z)
		default:
			r, n = unescapeJSON(*z)
		}
		*z = (*z)[n:]
		return r
	}
	for {
		r := next(&a, rawA)
		if r != next(&b, rawB) {
			return false
		}
		if r == 0 {
			return true
		}
	}
}

// jsonPathError is jsonBadPathError.
func jsonPathError(path cstr, rc int) error {
	switch rc {
	case lookupMalformed:
		return errMalformedJSON
	case lookupTooDeep:
		return errors.New("JSON path too deep")
	}
	return fmt.Errorf("bad JSON path: '%s'", bytes.ReplaceAll(path, []byte("'"), []byte("''")))
}

// sqlValue is jsonReturnFromBlob: the element at b[i] as an SQL value, which for
// an array or object is JSONB or a JSON text.
func sqlValue(b []byte, i int, asBlob bool) (record.Value, error) {
	head, size := jsonbSize(b, i)
	if head == 0 {
		return null, errMalformedJSON
	}
	z := b[i+head : i+head+size]
	switch typ := b[i] & 0x0f; typ {
	case jsonbNull, jsonbTrue, jsonbFalse:
		switch {
		case size > 0:
			return null, errMalformedJSON
		case typ == jsonbNull:
			return null, nil
		case typ == jsonbTrue:
			return intVal(1), nil
		}
		return intVal(0), nil
	case jsonbInt, jsonbInt + jsonbJSON5:
		return jsonInteger(z)
	case jsonbFloat, jsonbFloat + jsonbJSON5:
		return jsonReal(z)
	case jsonbText, jsonbTextRaw:
		return textVal(z), nil
	case jsonbTextJ, jsonbText5:
		out := []byte{}
		for len(z) > 0 {
			if z[0] != '\\' {
				out, z = append(out, z[0]), z[1:]
				continue
			}
			r, n := unescapeJSON(z)
			if r != jsonBadChar {
				out = appendUTF8(out, r)
			}
			z = z[n:]
		}
		return textVal(out), nil
	case jsonbArray, jsonbObject:
		b = b[i : i+head+size]
		if asBlob {
			return record.BlobValue(b), nil
		}
		w := &jsonWriter{blob: b}
		w.element(0)
		return w.result()
	}
	return null, errMalformedJSON
}

func jsonReal(z []byte) (record.Value, error) {
	r, rc := atof(z)
	if rc <= 0 {
		return null, errMalformedJSON
	}
	return realVal(r), nil
}

// jsonInteger is the value of an integer, decimal or hexadecimal, as a real if
// it does not fit.
func jsonInteger(all cstr) (record.Value, error) {
	z := all
	neg := z.at(0) == '-'
	if neg {
		z = z[1:]
	}
	v, rc := decOrHexToI64(z)
	switch {
	case rc == 0 && v < 0:
		// All 64 bits of a hexadecimal number.
		r := float64(uint64(v))
		if neg {
			r = -r
		}
		return realVal(r), nil
	case rc == 0 && neg:
		return intVal(-v), nil
	case rc == 0:
		return intVal(v), nil
	case rc == 3 && neg:
		return intVal(-1 << 63), nil
	case rc == 1:
		return null, errMalformedJSON
	}
	return jsonReal(all)
}

// decOrHexToI64 is sqlite3DecOrHexToI64 up to the first NUL, with the rc of
// atoi64.
func decOrHexToI64(z cstr) (int64, int) {
	z, _, _ = bytes.Cut(z, []byte{0})
	if z.at(0) != '0' || z.at(1)|0x20 != 'x' {
		n := 0
		for n < len(z) && bytes.IndexByte([]byte("+- \n\t0123456789"), z[n]) >= 0 {
			n++
		}
		return atoi64(z[:min(n+1, len(z))])
	}
	i := 2
	for z.at(i) == '0' {
		i++
	}
	var u uint64
	k := i
	for ; z.isHex(k, 1); k++ {
		d, _ := z.hexDigits(k, 1)
		u = u<<4 | uint64(d)
	}
	switch {
	case k-i > 16:
		return int64(u), 2
	case z.at(k) != 0:
		return int64(u), 1
	}
	return int64(u), 0
}

// jsonExtractFunc is json_extract() and jsonb_extract().
func jsonExtractFunc(asBlob bool) func([]record.Value, Collation) (record.Value, error) {
	return func(args []record.Value, _ Collation) (record.Value, error) {
		if len(args) < 2 {
			return null, nil
		}
		blob, err := jsonArg(args[0])
		if blob == nil {
			return null, err
		}
		p := &jsonDoc{blob: blob}
		w := &jsonWriter{blob: blob}
		w.write("[")
		for _, arg := range args[1:] {
			path, ok := cText(arg)
			if !ok {
				if w.err == errJSONTooDeep {
					return null, w.err
				}
				return null, nil
			}
			i := lookupBadPath
			if path.at(0) == '$' {
				i = p.lookup(0, path[1:])
			}
			switch {
			case i < 0 && i != lookupNotFound:
				return null, jsonPathError(path, i)
			case len(args) == 2 && i < 0:
				return null, nil
			case len(args) == 2:
				v, err := sqlValue(blob, i, asBlob)
				if !asBlob && blob[i]&0x0f >= jsonbArray {
					v.Subtype = jsonSubtype
				}
				return v, err
			}
			if w.separator(); i < 0 {
				w.write("null")
			} else {
				w.element(i)
			}
		}
		w.write("]")
		v, err := w.marked(asBlob)
		if asBlob {
			v.Subtype = 0
		}
		return v, err
	}
}

// jsonArrowFunc is -> , or ->> if asSQL is set.
func jsonArrowFunc(asSQL bool) func([]record.Value, Collation) (record.Value, error) {
	return func(args []record.Value, _ Collation) (record.Value, error) {
		blob, err := jsonArg(args[0])
		if blob == nil {
			return null, err
		}
		path, ok := cText(args[1])
		if !ok {
			return null, nil
		}
		p := &jsonDoc{blob: blob}
		i := p.lookup(0, arrowPath(args[1].Type, path))
		switch {
		case i == lookupNotFound:
			return null, nil
		case i < 0:
			return null, jsonPathError(path, i)
		case asSQL:
			return sqlValue(blob, i, false)
		}
		w := &jsonWriter{blob: blob}
		w.element(i)
		return w.marked(false)
	}
}

// arrowPath is the path, without its $, that z on the right of an arrow is
// short for.
func arrowPath(typ record.Type, z cstr) cstr {
	switch {
	case z.at(0) == '$':
		return z[1:]
	case typ == record.Integer && z[0] == '-':
		return cstr("[#" + string(z) + "]")
	case typ == record.Integer:
		return cstr("[" + string(z) + "]")
	case len(z) == 0:
		return cstr(".") // a mistake, where ."" would be a name
	case z[0] == '[' && len(z) >= 3 && z[len(z)-1] == ']':
		return z
	}
	return cstr(`."` + string(z) + `"`)
}

// jsonAt finds the element that the optional path in args leads to. ok is false
// if there is none.
func jsonAt(args []record.Value) (blob []byte, i int, ok bool, err error) {
	blob, err = jsonArg(args[0])
	if blob == nil || len(args) == 1 {
		return blob, 0, blob != nil, err
	}
	path, ok := cText(args[1])
	if !ok {
		return nil, 0, false, nil
	}
	i = lookupBadPath
	if path.at(0) == '$' {
		p := &jsonDoc{blob: blob}
		i = p.lookup(0, path[1:])
	}
	if i < 0 && i != lookupNotFound {
		err = jsonPathError(path, i)
	}
	return blob, i, i >= 0, err
}

// jsonbTypes are the names of the types of JSONB (jsonbType).
var jsonbTypes = [16]string{"null", "true", "false", "integer", "integer", "real", "real", "text", "text", "text", "text", "array", "object"}

func jsonTypeFunc(args []record.Value, _ Collation) (record.Value, error) {
	blob, i, ok, err := jsonAt(args)
	if !ok {
		return null, err
	}
	return record.TextValue(jsonbTypes[blob[i]&0x0f]), nil
}

func jsonArrayLengthFunc(args []record.Value, _ Collation) (record.Value, error) {
	blob, i, ok, err := jsonAt(args)
	switch {
	case !ok:
		return null, err
	case blob[i]&0x0f != jsonbArray:
		return intVal(0), nil
	}
	return intVal(int64(jsonbCount(blob, i))), nil
}
