package vdbe

import (
	"errors"
	"math"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// Func is a built-in SQL function called by OP_Function.
type Func struct {
	Name string
	// Call computes the function. coll is the collation of the OP_CollSeq
	// before the call, nil if there is none.
	Call func(args []record.Value, coll Collation) (record.Value, error)
}

// FindFunc returns the scalar function called name, in lower case, for n
// arguments, or nil if it is not implemented (or does not exist).
func FindFunc(name string, n int) *Func {
	if (name == "min" || name == "max") && n < 2 {
		return nil // an aggregate
	}
	return funcs[name]
}

var funcs = func() map[string]*Func {
	m := map[string]*Func{}
	for _, f := range []*Func{
		{"abs", absFunc},
		{"char", charFunc},
		{"concat", concatFunc},
		{"concat_ws", concatWSFunc},
		{"glob", func(args []record.Value, _ Collation) (record.Value, error) { return likeFunc(globInfo, args) }},
		{"hex", hexFunc},
		{"instr", instrFunc},
		{"length", lengthFunc},
		{"like", func(args []record.Value, _ Collation) (record.Value, error) { return likeFunc(likeInfo, args) }},
		{"lower", caseFunc('A', 'Z')},
		{"ltrim", trimFunc(true, false)},
		{"max", minMaxFunc(1)},
		{"min", minMaxFunc(-1)},
		{"nullif", nullifFunc},
		{"octet_length", octetLengthFunc},
		{"quote", quoteFunc(false)},
		{"replace", replaceFunc},
		{"rtrim", trimFunc(false, true)},
		{"sign", signFunc},
		{"substr", substrFunc},
		{"substring", substrFunc},
		{"trim", trimFunc(true, true)},
		{"typeof", typeofFunc},
		{"unhex", unhexFunc},
		{"unicode", unicodeFunc},
		{"unistr", unistrFunc},
		{"unistr_quote", quoteFunc(true)},
		{"upper", caseFunc('a', 'z')},
		{"zeroblob", zeroblobFunc},
	} {
		m[f.Name] = f
	}
	return m
}()

// funcText is sqlite3_value_text with sqlite3_value_bytes: nil for NULL.
func funcText(v record.Value) []byte {
	switch {
	case v.Type == record.Null:
		return nil
	case isNumber(v):
		return Stringify(v)
	}
	return v.Bytes
}

// caseFunc is lower() or upper(): the letters from first to last, of ASCII,
// change their case.
func caseFunc(first, last byte) func([]record.Value, Collation) (record.Value, error) {
	return func(args []record.Value, _ Collation) (record.Value, error) {
		if args[0].IsNull() {
			return null, nil
		}
		b := append([]byte{}, funcText(args[0])...)
		for i, c := range b {
			if first <= c && c <= last {
				b[i] = c ^ 0x20
			}
		}
		return textVal(b), nil
	}
}

// lengthFunc is lengthFunc: the characters of a text before its first NUL,
// counted as sqlite3 does for text that is not UTF-8 too, or the bytes of
// another value.
func lengthFunc(args []record.Value, coll Collation) (record.Value, error) {
	if args[0].Type != record.Text {
		return octetLengthFunc(args, coll)
	}
	z, n := cstr(args[0].Bytes), int64(0)
	for i := 0; z.at(i) != 0; n++ {
		lead := z.at(i) >= 0x80
		for i++; lead && z.at(i)&0xc0 == 0x80; i++ {
		}
	}
	return intVal(n), nil
}

func octetLengthFunc(args []record.Value, _ Collation) (record.Value, error) {
	if args[0].IsNull() {
		return null, nil
	}
	return intVal(int64(len(funcText(args[0])))), nil
}

func typeofFunc(args []record.Value, _ Collation) (record.Value, error) {
	name := "null"
	switch args[0].Type {
	case record.Integer:
		name = "integer"
	case record.Real:
		name = "real"
	case record.Text:
		name = "text"
	case record.Blob:
		name = "blob"
	}
	return textVal([]byte(name)), nil
}

func absFunc(args []record.Value, _ Collation) (record.Value, error) {
	switch v := args[0]; v.Type {
	case record.Null:
		return null, nil
	case record.Integer:
		if v.Int == math.MinInt64 {
			return null, errors.New("integer overflow")
		}
		return intVal(max(v.Int, -v.Int)), nil
	default:
		r := RealValue(v)
		if r < 0 {
			r = -r
		}
		return realVal(r), nil
	}
}

func signFunc(args []record.Value, _ Collation) (record.Value, error) {
	v := args[0]
	if v.Type == record.Text {
		v = applyNumericAffinity(v, false) // sqlite3_value_numeric_type
	}
	if !isNumber(v) {
		return null, nil
	}
	r := RealValue(v)
	return intVal(int64(b2i(r > 0) - b2i(r < 0))), nil
}

func nullifFunc(args []record.Value, coll Collation) (record.Value, error) {
	if Compare(args[0], args[1], coll) == 0 {
		return null, nil
	}
	return copyValue(args[0]), nil
}

// minMaxFunc is minmaxFunc: max() for sign 1 and min() for -1. Of equal
// values max() returns the first and min() the last.
func minMaxFunc(sign int) func([]record.Value, Collation) (record.Value, error) {
	return func(args []record.Value, coll Collation) (record.Value, error) {
		best := args[0]
		for _, v := range args {
			if v.IsNull() {
				return null, nil
			}
		}
		for _, v := range args[1:] {
			if c := Compare(best, v, coll); sign < 0 && c >= 0 || sign > 0 && c < 0 {
				best = v
			}
		}
		return copyValue(best), nil
	}
}
