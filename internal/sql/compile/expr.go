package compile

import (
	"fmt"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/function"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// Properties of expression trees, after sqlite3's expr.c. Each function
// names the routine it follows.

// opRegister is sqlite3's TK_REGISTER: an expression already computed into
// register Cursor. Left is the original expression, which still supplies
// the affinity and collation (sqlite3 keeps the old op in op2).
const opRegister parse.Op = 1000

// opNulls is sqlite3's TK_NULLS: Cursor registers set to NULL.
const opNulls parse.Op = 1001

// opAggColumn is sqlite3's TK_AGG_COLUMN: an OpColumn of a query with
// aggregates, in its table of aggregates (AggInfo).
const opAggColumn parse.Op = 1002

// opIndexColumn is an opAggColumn without a table: field ColIdx of the index of
// cursor Cursor, in the place of an expression in the arguments of an aggregate.
const opIndexColumn parse.Op = 1010

// opIfNullRow is sqlite3's TK_IF_NULL_ROW: NULL if the table of Cursor is on the
// row of NULLs of an outer join, else Left. Its ColIdx, ifNullRowCol, is that of
// no column.
const opIfNullRow parse.Op = 1003

const ifNullRowCol = -99

// toRegister is sqlite3ExprToRegister.
func toRegister(e *parse.Expr, reg int) {
	p := skipCollateAndLikely(e)
	orig := *p
	*p = parse.Expr{Op: opRegister, Left: &orig, Cursor: reg, Flags: orig.Flags & parse.FlagCollate, Pos: orig.Pos, End: orig.End}
}

// skipCollate is sqlite3ExprSkipCollate.
func skipCollate(e *parse.Expr) *parse.Expr {
	for e != nil && e.Op == parse.OpCollate {
		e = e.Left
	}
	return e
}

// skipCollateAndLikely is sqlite3ExprSkipCollateAndLikely: e without the COLLATEs
// and the calls of likely(), unlikely() and likelihood() around it. Before
// name resolution a call is not skipped.
func skipCollateAndLikely(e *parse.Expr) *parse.Expr {
	for e = skipCollate(e); e != nil && e.Has(parse.FlagUnlikely); e = skipCollate(e) {
		e = e.List[0]
	}
	return e
}

var errRowValue = parse.ErrRowValue

// vectorSize is sqlite3ExprVectorSize: the number of elements of a row
// value, and 1 for any other expression.
func vectorSize(e *parse.Expr) int {
	if e != nil && e.Op == opRegister {
		e = e.Left
	}
	switch {
	case e == nil:
	case e.Op == parse.OpVector:
		return len(e.List)
	case e.Op == parse.OpSelect:
		if s, ok := e.Query.(*parse.Select); ok {
			return len(s.Columns) // not expanded yet: * counts as one
		}
		return len(e.Query.(*query).cols)
	}
	return 1
}

// failRow is sqlite3VectorErrorMsg: the row value e is where one value is
// needed.
func (c *compiler) failRow(e *parse.Expr) {
	if e.Op != parse.OpSelect {
		c.fail(errRowValue)
	} else if c.err == nil {
		c.fail(fmt.Errorf("sub-select returns %d columns - expected 1", vectorSize(e)))
	}
}

// hasCollate reports sqlite3's EP_Collate.
func hasCollate(e *parse.Expr) bool { return e != nil && e.Has(parse.FlagCollate) }

// hasFunc reports sqlite3's EP_HasFunc.
func hasFunc(e *parse.Expr) bool {
	if e == nil {
		return false
	}
	if e.Op == parse.OpFunction {
		return true
	}
	if e.Op == parse.OpCollate {
		// sqlite3ExprAddCollateToken does not propagate EP_HasFunc.
		return false
	}
	if hasFunc(e.Left) || hasFunc(e.Right) {
		return true
	}
	for _, x := range e.List {
		if hasFunc(x) {
			return true
		}
	}
	return false
}

// exprConst is exprIsConst: notJoin selects sqlite3ExprIsConstantNotJoin
// (eCode 2), where a column fixed by constant propagation is not constant, and
// nothing in the ON clause of an outer join is; otherwise sqlite3ExprIsConstant (eCode 1), where it is.
func exprConst(e *parse.Expr, notJoin bool) bool {
	if e == nil {
		return true
	}
	if notJoin && e.Has(parse.FlagOuterON) {
		return false
	}
	switch e.Op {
	case parse.OpColumn, opAggColumn:
		if e.Fixed != nil && !notJoin {
			return exprConst(e.Fixed, notJoin)
		}
		return false
	case parse.OpID, opRegister, opIfNullRow, opIndexColumn, parse.OpSelect, parse.OpExists:
		return false
	case parse.OpFunction:
		if !function.Constant(e.Text, len(e.List)) {
			return false
		}
	}
	if !exprConst(e.Left, notJoin) || !exprConst(e.Right, notJoin) {
		return false
	}
	for _, x := range e.List {
		if !exprConst(x, notJoin) {
			return false
		}
	}
	return e.Query == nil
}

// callsVarying reports whether e calls a scalar function that may return another
// value at each call, such as random().
func callsVarying(e *parse.Expr) bool {
	return !eachNode(e, false, func(e *parse.Expr) bool {
		return e.Op != parse.OpFunction || e.Has(parse.FlagAgg) || function.Constant(e.Text, len(e.List))
	})
}

// eachNode calls f with e and each expression in it, those of its subqueries
// too if nested is set, until f returns false. It reports whether f never did.
func eachNode(e *parse.Expr, nested bool, f func(e *parse.Expr) bool) bool {
	if e == nil {
		return true
	}
	if !f(e) || !eachNode(e.Left, nested, f) || !eachNode(e.Right, nested, f) {
		return false
	}
	for _, x := range e.List {
		if !eachNode(x, nested, f) {
			return false
		}
	}
	q, ok := e.Query.(*query)
	return !ok || !nested || q.eachNode(f)
}

// eachNode is the function eachNode for the expressions of q and of the
// queries in it.
func (q *query) eachNode(f func(e *parse.Expr) bool) bool {
	more := true
	q.eachQuery(0, func(q *query, _ int) {
		q.eachExpr(func(e *parse.Expr) { more = more && eachNode(e, true, f) })
	})
	return more
}

// readsCursor reports whether e, or a subquery in it, reads the table of
// cursor cur.
func readsCursor(e *parse.Expr, cur int) bool { return !eachNode(e, true, notColumnOf(cur)) }

func notColumnOf(cur int) func(e *parse.Expr) bool {
	return func(e *parse.Expr) bool {
		return e.Op != parse.OpColumn || e.Cursor != cur || e.Fixed != nil
	}
}

// isColumn reports whether e is column col (-1 for the rowid) of the table of
// cursor cur.
func isColumn(e *parse.Expr, cur, col int) bool {
	return e.Op == parse.OpColumn && e.Cursor == cur && e.ColIdx == col
}

// isTableColumn is isColumn for an opAggColumn too.
func isTableColumn(e *parse.Expr, cur, col int) bool {
	return (e.Op == parse.OpColumn || e.Op == opAggColumn) && e.Cursor == cur && e.ColIdx == col
}

// canBeNull is sqlite3ExprCanBeNull.
func canBeNull(e *parse.Expr) bool {
	for e.Op == parse.OpUPlus || e.Op == parse.OpUMinus || e.Op == opRegister {
		e = e.Left
	}
	switch e.Op {
	case parse.OpInteger, parse.OpString, parse.OpFloat, parse.OpBlob:
		return false
	case parse.OpColumn:
		return e.Has(parse.FlagCanBeNull) || e.ColIdx >= 0 && !columnOf(e).NotNull
	}
	return true
}

// affinity is sqlite3ExprAffinity.
func affinity(e *parse.Expr) byte {
	for {
		switch e.Op {
		case parse.OpColumn, opAggColumn:
			if col := columnOf(e); col != nil {
				return colAffinity(col.Affinity)
			}
			return byte(vdbe.AffInteger)
		case parse.OpCast:
			return affinityType(e.Text)
		case parse.OpCollate, opRegister, opIfNullRow:
			e = e.Left
			continue
		case parse.OpVector, opCoalesce:
			e = e.List[0]
			continue
		case parse.OpSelect:
			e = e.Query.(*query).cols[0].Expr
			continue
		case parse.OpSelectColumn:
			e = vectorField(e.Left, e.ColIdx)
			continue
		case parse.OpInteger:
			return e.Aff // set by codeSubquery
		}
		return 0
	}
}

// compareAffinity is sqlite3CompareAffinity.
func compareAffinity(e *parse.Expr, aff2 byte) byte {
	aff1 := affinity(e)
	if aff1 > byte(vdbe.AffNone) && aff2 > byte(vdbe.AffNone) {
		if aff1 >= byte(vdbe.AffNumeric) || aff2 >= byte(vdbe.AffNumeric) {
			return byte(vdbe.AffNumeric)
		}
		return byte(vdbe.AffBlob)
	}
	if aff1 <= byte(vdbe.AffNone) {
		aff1 = aff2
	}
	return aff1 | byte(vdbe.AffNone)
}

// collation is a collating sequence chosen for a comparison; name "" means
// none (sqlite3ExprCollSeq returned NULL).
type collation struct{ name string }

func (k collation) isBinary() bool {
	return k.name == "" || parse.EqualName(k.name, "BINARY")
}

// collSeq is sqlite3ExprCollSeq.
func (c *compiler) collSeq(e *parse.Expr) collation {
	p := e
	for p != nil {
		switch p.Op {
		case opRegister, parse.OpCast, parse.OpUPlus:
			p = p.Left
			continue
		case parse.OpVector, opCoalesce:
			p = p.List[0]
			continue
		case parse.OpColumn, opAggColumn:
			switch col := columnOf(p); {
			case col == nil:
				return collation{}
			case col.Collate == "":
				return collation{"BINARY"}
			default:
				return collation{col.Collate}
			}
		case parse.OpCollate:
			if _, err := lookupCollation(p.Text); err != nil {
				c.fail(err)
				return collation{}
			}
			return collation{p.Text}
		}
		if !hasCollate(p) {
			break
		}
		if hasCollate(p.Left) {
			p = p.Left
			continue
		}
		next := p.Right
		for _, x := range p.List {
			if hasCollate(x) {
				next = x
				break
			}
		}
		p = next
	}
	return collation{}
}

// binaryCompareCollSeq is sqlite3BinaryCompareCollSeq.
func (c *compiler) binaryCompareCollSeq(l, r *parse.Expr) collation {
	switch {
	case hasCollate(l):
		return c.collSeq(l)
	case r != nil && hasCollate(r):
		return c.collSeq(r)
	}
	if k := c.collSeq(l); k.name != "" {
		return k
	}
	if r == nil {
		return collation{}
	}
	return c.collSeq(r)
}

func lookupCollation(name string) (vdbe.Collation, error) {
	switch parse.UpperName(name) {
	case "BINARY":
		return vdbe.Binary, nil
	case "NOCASE":
		return vdbe.NoCase, nil
	case "RTRIM":
		return vdbe.RTrim, nil
	}
	return nil, fmt.Errorf("no such collation sequence: %s", name)
}

// simplifiedAndOr is sqlite3ExprSimplifiedAndOr.
func simplifiedAndOr(e *parse.Expr) *parse.Expr {
	if e.Op != parse.OpAnd && e.Op != parse.OpOr {
		return e
	}
	right := simplifiedAndOr(e.Right)
	left := simplifiedAndOr(e.Left)
	switch {
	case left.AlwaysTrue() || right.AlwaysFalse():
		if e.Op == parse.OpAnd {
			return right
		}
		return left
	case right.AlwaysTrue() || left.AlwaysFalse():
		if e.Op == parse.OpAnd {
			return left
		}
		return right
	}
	return e
}

// truthValue is sqlite3ExprTruthValue.
func truthValue(e *parse.Expr) bool {
	return skipCollateAndLikely(e).Text == "true"
}

// exprEqual is sqlite3ExprCompare reporting equality, used to share
// factored constants.
func exprEqual(a, b *parse.Expr) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Op != b.Op || a.Not != b.Not || (a.Flags^b.Flags)&parse.FlagDistinct != 0 || len(a.List) != len(b.List) || a.Query != nil {
		return false
	}
	switch a.Op {
	case parse.OpCollate, parse.OpFunction:
		if !parse.EqualName(a.Text, b.Text) {
			return false
		}
	case parse.OpColumn, opAggColumn:
		if a.Cursor != b.Cursor || a.ColIdx != b.ColIdx || !exprEqual(a.Fixed, b.Fixed) {
			return false
		}
	case parse.OpInteger:
		if intText(a.Text) != intText(b.Text) {
			return false
		}
	default:
		if a.Text != b.Text {
			return false
		}
	}
	if !exprEqual(a.Left, b.Left) || !exprEqual(a.Right, b.Right) {
		return false
	}
	for i := range a.List {
		if !exprEqual(a.List[i], b.List[i]) {
			return false
		}
	}
	return true
}

// intText normalizes an integer literal that fits in 32 bits to its value
// (sqlite3 compares those by EP_IntValue), and leaves others as written.
func intText(s string) string {
	if v, ok := parse.Int32Value(s); ok {
		return fmt.Sprint(v)
	}
	return s
}
