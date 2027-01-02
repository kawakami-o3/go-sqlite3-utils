package vdbe

import (
	"errors"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/fp"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// jsonSubtype is the subtype of a text that is JSON (JSON_SUBTYPE).
const jsonSubtype = 'J'

var errJSONBlob = errors.New("JSON cannot hold BLOB values")

// value is jsonAppendSqlValue: it writes an SQL value as JSON.
func (w *jsonWriter) value(v record.Value) {
	switch v.Type {
	case record.Null:
		w.write("null")
	case record.Real:
		w.out = fp.Append(w.out, v.Float, fp.Spec{Verb: 'g', Precision: 17, Full: true, Zero: true})
	case record.Integer:
		w.out = append(w.out, Stringify(v)...)
	case record.Text:
		if v.Subtype == jsonSubtype {
			w.out = append(w.out, v.Bytes...)
		} else {
			w.str(v.Bytes)
		}
	default:
		if isJSONB(v) {
			w.blob = v.Bytes
			w.element(0)
		} else if w.err == nil {
			w.err = errJSONBlob
		}
	}
}

// separator writes the comma before a value, unless what is before it ends like
// the start of an array or object.
func (w *jsonWriter) separator() {
	if last := w.out[len(w.out)-1]; last != '[' && last != '{' {
		w.write(",")
	}
}

// str writes s as a JSON string.
func (w *jsonWriter) str(s []byte) {
	w.out = append(appendJSONChars(append(w.out, '"'), s), '"')
}

// marked is result with the subtype of JSON, in JSONB if asked for. As in
// sqlite3, JSONB that nests too deep ends early, without an error.
func (w *jsonWriter) marked(asBlob bool) (record.Value, error) {
	v, err := w.result()
	if err != nil {
		return null, err
	}
	if asBlob {
		p, _ := parseJSON(v.Bytes)
		v = record.BlobValue(p.blob)
	}
	v.Subtype = jsonSubtype
	return v, nil
}

func jsonQuoteFunc(args []record.Value, _ Collation) (record.Value, error) {
	w := &jsonWriter{}
	w.value(args[0])
	return w.marked(false)
}

func jsonArrayFunc(asBlob bool) func([]record.Value, Collation) (record.Value, error) {
	return func(args []record.Value, _ Collation) (record.Value, error) {
		w := &jsonWriter{}
		w.write("[")
		for _, v := range args {
			w.separator()
			w.value(v)
		}
		w.write("]")
		return w.marked(asBlob)
	}
}

func jsonObjectFunc(asBlob bool) func([]record.Value, Collation) (record.Value, error) {
	return func(args []record.Value, _ Collation) (record.Value, error) {
		if len(args)%2 == 1 {
			return null, errors.New("json_object() requires an even number of arguments")
		}
		w := &jsonWriter{}
		w.write("{")
		for i := 0; i < len(args); i += 2 {
			if args[i].Type != record.Text {
				return null, errors.New("json_object() labels must be TEXT")
			}
			w.separator()
			w.str(args[i].Bytes)
			w.write(":")
			w.value(args[i+1])
		}
		w.write("}")
		return w.marked(asBlob)
	}
}

func subtypeFunc(args []record.Value, _ Collation) (record.Value, error) {
	return intVal(int64(args[0].Subtype)), nil
}
