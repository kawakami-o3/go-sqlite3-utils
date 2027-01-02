package vdbe

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"math"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/fp"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// Func is a built-in SQL function called by OP_Function.
type Func struct {
	Name string
	// Call computes the function. coll is the collation of the OP_CollSeq
	// before the call, nil if there is none.
	Call func(args []record.Value, coll Collation) (record.Value, error)
	// VM, if set, computes it in place of Call, for what depends on the
	// connection, the time or the instruction.
	VM func(vm *VM, args []record.Value) (record.Value, error)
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
		{Name: "->", Call: jsonArrowFunc(false)},
		{Name: "->>", Call: jsonArrowFunc(true)},
		{Name: "abs", Call: absFunc},
		{Name: "changes", VM: countFunc(func(c *Conn) int64 { return c.changes })},
		{Name: "char", Call: charFunc},
		{Name: "concat", Call: concatFunc},
		{Name: "concat_ws", Call: concatWSFunc},
		{Name: "current_date", VM: dateFunc("current_date", formatDate)},
		{Name: "current_time", VM: dateFunc("current_time", formatTime)},
		{Name: "current_timestamp", VM: dateFunc("current_timestamp", formatDatetime)},
		{Name: "date", VM: dateFunc("date", formatDate)},
		{Name: "datetime", VM: dateFunc("datetime", formatDatetime)},
		{Name: "format", Call: printfFunc},
		{Name: "glob", Call: func(args []record.Value, _ Collation) (record.Value, error) { return likeFunc(globInfo, args) }},
		{Name: "hex", Call: hexFunc},
		{Name: "instr", Call: instrFunc},
		{Name: "json", Call: jsonFunc},
		{Name: "json_array", Call: jsonArrayFunc(false)},
		{Name: "json_array_length", Call: jsonArrayLengthFunc},
		{Name: "json_error_position", Call: jsonErrorFunc},
		{Name: "json_extract", Call: jsonExtractFunc(false)},
		{Name: "json_object", Call: jsonObjectFunc(false)},
		{Name: "json_pretty", Call: jsonPrettyFunc},
		{Name: "json_quote", Call: jsonQuoteFunc},
		{Name: "json_type", Call: jsonTypeFunc},
		{Name: "json_valid", Call: jsonValidFunc},
		{Name: "jsonb", Call: jsonbFunc},
		{Name: "jsonb_array", Call: jsonArrayFunc(true)},
		{Name: "jsonb_extract", Call: jsonExtractFunc(true)},
		{Name: "jsonb_object", Call: jsonObjectFunc(true)},
		{Name: "julianday", VM: dateFunc("julianday", julianday)},
		{Name: "last_insert_rowid", VM: countFunc(func(c *Conn) int64 { return c.lastRowid })},
		{Name: "length", Call: lengthFunc},
		{Name: "like", Call: func(args []record.Value, _ Collation) (record.Value, error) { return likeFunc(likeInfo, args) }},
		{Name: "lower", Call: caseFunc('A', 'Z')},
		{Name: "ltrim", Call: trimFunc(true, false)},
		{Name: "max", Call: minMaxFunc(1)},
		{Name: "min", Call: minMaxFunc(-1)},
		{Name: "nullif", Call: nullifFunc},
		{Name: "octet_length", Call: octetLengthFunc},
		{Name: "printf", Call: printfFunc},
		{Name: "quote", Call: quoteFunc(false)},
		{Name: "random", Call: randomFunc},
		{Name: "randomblob", Call: randomblobFunc},
		{Name: "replace", Call: replaceFunc},
		{Name: "round", Call: roundFunc},
		{Name: "rtrim", Call: trimFunc(false, true)},
		{Name: "sign", Call: signFunc},
		{Name: "sqlite_source_id", Call: constFunc("2026-10-16 14:45:20 555e07ef33f69a0957d24d8e555b702464a131d6f1607f4c3c1e4551e8e6ca76")},
		{Name: "sqlite_version", Call: constFunc("3.54.1")},
		{Name: "strftime", VM: strftimeFunc},
		{Name: "substr", Call: substrFunc},
		{Name: "substring", Call: substrFunc},
		{Name: "subtype", Call: subtypeFunc},
		{Name: "time", VM: dateFunc("time", formatTime)},
		{Name: "timediff", VM: timediffFunc},
		{Name: "total_changes", VM: countFunc(func(c *Conn) int64 { return c.totalChanges })},
		{Name: "trim", Call: trimFunc(true, true)},
		{Name: "typeof", Call: typeofFunc},
		{Name: "unhex", Call: unhexFunc},
		{Name: "unicode", Call: unicodeFunc},
		{Name: "unistr", Call: unistrFunc},
		{Name: "unistr_quote", Call: quoteFunc(true)},
		{Name: "unixepoch", VM: dateFunc("unixepoch", unixepoch)},
		{Name: "upper", Call: caseFunc('a', 'z')},
		{Name: "zeroblob", Call: zeroblobFunc},
	} {
		m[f.Name] = f
	}
	for _, f := range mathFuncs {
		m[f.Name] = f
	}
	return m
}()

// countFunc is a function that returns a number of the connection.
func countFunc(f func(*Conn) int64) func(*VM, []record.Value) (record.Value, error) {
	return func(vm *VM, _ []record.Value) (record.Value, error) { return intVal(f(vm.db)), nil }
}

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

// valueNumeric is v as sqlite3_value_numeric_type leaves it: text that looks
// like a number is one.
func valueNumeric(v record.Value) record.Value {
	if v.Type == record.Text {
		return applyNumericAffinity(v, false)
	}
	return v
}

func signFunc(args []record.Value, _ Collation) (record.Value, error) {
	v := valueNumeric(args[0])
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

// roundFunc is round(x[, digits]), digits from 0 to 30.
func roundFunc(args []record.Value, _ Collation) (record.Value, error) {
	n := int64(0)
	if len(args) == 2 {
		if args[1].IsNull() {
			return null, nil
		}
		n = min(max(IntValue(args[1]), 0), 30)
	}
	if args[0].IsNull() {
		return null, nil
	}
	r := RealValue(args[0])
	switch {
	case r < -1<<52 || r > 1<<52:
		// There is nothing after the decimal point.
	case n == 0 && r < 0:
		r = float64(int64(r - 0.5))
	case n == 0:
		r = float64(int64(r + 0.5))
	default:
		r, _, _ = fp.AtoF(fp.Append(nil, r, fp.Spec{Verb: 'f', Precision: int(n), Full: true}))
	}
	return realVal(r), nil
}

// randomFunc is random(): never the smallest integer, which has no abs().
func randomFunc([]record.Value, Collation) (record.Value, error) {
	var b [8]byte
	_, _ = rand.Read(b[:]) // never fails
	r := int64(binary.NativeEndian.Uint64(b[:]))
	if r < 0 {
		r = -(r & math.MaxInt64)
	}
	return intVal(r), nil
}

func randomblobFunc(args []record.Value, _ Collation) (record.Value, error) {
	n := max(IntValue(args[0]), 1)
	if n > lengthLimit {
		return null, errTooBig
	}
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails
	return record.BlobValue(b), nil
}

func constFunc(s string) func([]record.Value, Collation) (record.Value, error) {
	return func([]record.Value, Collation) (record.Value, error) { return textVal([]byte(s)), nil }
}
