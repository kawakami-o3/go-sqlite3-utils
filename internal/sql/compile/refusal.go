package compile

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// A statement on a table with indexes is refused, as sqlite3 may plan it
// with an index, which this package cannot. The refusal is recorded
// (refuseAfterErrors) and coding goes on as for a table without indexes,
// so that an error sqlite3 reports can be returned instead (settle).
//
// Coding without indexes makes the errors sqlite3 makes for the table
// without indexes, which are those for the table with them only in part.
// sqlite3 looks up collations while planning with an index too
// (whereLoopAddBtreeIndex), and a later failed lookup replaces an earlier
// one (sqlite3ErrorMsg), so with two unknown collations the message may
// name the other one. With one unknown collation, comparing sqlite3 3.54.1
// with and without indexes on some 3,800 generated statements, an error
// without indexes was always the same error with them (an index cannot
// serve a term of an unknown collation, so the term is still coded, or the
// collation looked up while planning). With indexes there may be an error
// without them none: then the statement is refused, as before.

// A write to a view with triggers is refused the same way: its rows are
// coded as those of a table with the view's columns.

// refuseAfterErrors records the refusal of a statement; the first one
// recorded is kept.
func (c *compiler) refuseAfterErrors(err error) {
	if c.lateRefusal == nil {
		c.lateRefusal = err
	}
}

// refuseFunction records the refusal of a statement that calls function
// name.
func (c *compiler) refuseFunction(name string) {
	if c.fnRefusal == nil {
		c.fnRefusal = fmt.Errorf("unsupported: function %s", name)
	}
}

// settle ends the compilation of a statement: with a refusal recorded, it returns the error found while coding if that is the
// failed lookup of the statement's one unknown collation (coll, when sole
// is set), and the refusal otherwise.
func (c *compiler) settle(coll string, sole bool, prog *vdbe.Program, err error) (*vdbe.Program, error) {
	refusal := c.lateRefusal
	if refusal == nil {
		// Errors other than of collations do not depend on how the
		// functions are coded.
		if refusal = c.fnRefusal; refusal == nil || err != nil && !strings.HasPrefix(err.Error(), "no such collation sequence: ") {
			return prog, err
		}
	}
	if err != nil && sole && err.Error() == "no such collation sequence: "+coll {
		return nil, err
	}
	return nil, refusal
}

// oneCollationError is the error found while coding stmt, c.err, if stmt
// names one unknown collation, and refusal if it names more: sqlite3 may
// report another one of them.
func (c *compiler) oneCollationError(stmt any, refusal error) error {
	if _, sole := soleUnknownCollation(stmt); !sole {
		return refusal
	}
	return c.err
}

// soleUnknownCollation returns the name of the one unknown collation that
// stmt names, as written, and whether there is exactly one such name. The
// names are taken from the statement as parsed, before coding rewrites it
// (constant propagation, ORDER BY aliases), and from all of it, since
// sqlite3 may look up a collation this package's plan does not. The walk
// goes through every field so that a clause added later is not missed.
func soleUnknownCollation(stmt any) (string, bool) {
	names := map[string]bool{}
	unknownCollations(reflect.ValueOf(stmt), names)
	if len(names) != 1 {
		return "", false
	}
	for n := range names {
		return n, true
	}
	return "", false
}

var exprType = reflect.TypeOf(parse.Expr{})

func unknownCollations(v reflect.Value, names map[string]bool) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			unknownCollations(v.Elem(), names)
		}
	case reflect.Struct:
		if v.Type() == exprType && parse.Op(v.FieldByName("Op").Int()) == parse.OpCollate {
			n := v.FieldByName("Text").String()
			if _, err := lookupCollation(n); err != nil {
				names[n] = true
			}
		}
		for i := range v.NumField() {
			unknownCollations(v.Field(i), names)
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			unknownCollations(v.Index(i), names)
		}
	}
}
