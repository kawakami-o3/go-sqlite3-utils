package compile

import (
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// This file has how a query uses indexes on expressions.

// indexedExpr is an element of pIdxEpr: inside a loop on an index, field is where
// the entry of cursor idxCur has the value of e for the row of cursor cur.
// nullRow is set if an outer join may put NULLs in the place of either.
type indexedExpr struct {
	e                  *parse.Expr
	cur, idxCur, field int
	nullRow            bool
}

// indexExprs are the expressions of the index ix on t (aColExpr), nil at the
// place of a column and nil without any. Their columns are of cursor -1, for
// exprCompareOn.
func (c *compiler) indexExprs(t *schema.Table, ix *schema.Index) ([]*parse.Expr, error) {
	if ix.Exprs == nil {
		return nil, nil
	}
	if exprs, ok := c.exprsOf[ix]; ok {
		return exprs, nil
	}
	exprs := make([]*parse.Expr, len(ix.Exprs))
	for i, e := range ix.Exprs {
		if e == nil {
			continue
		}
		var err error
		if exprs[i], err = c.indexExpr(t, e, -1); err != nil {
			return nil, err
		}
	}
	if c.exprsOf == nil {
		c.exprsOf = map[*schema.Index][]*parse.Expr{}
	}
	c.exprsOf[ix] = exprs
	return exprs, nil
}

// exprs is indexExprs for an index of src, whose expressions checkIndexes or
// writeIndexes has resolved.
func (c *compiler) exprs(src *source, ix *schema.Index) []*parse.Expr {
	exprs, _ := c.indexExprs(src.tab, ix)
	return exprs
}

// isIndexed is sqlite3ExprCompareSkip: whether e, which may be under a COLLATE, is
// the expression x of an index on the table of cursor cur.
func isIndexed(e, x *parse.Expr, cur int) bool {
	return x != nil && exprCompareOn(skipCollate(e), skipCollate(x), cur) == 0
}

// useIndexed is whereAddIndexedExpr: in the loop l, the expressions of its index
// are read from there.
func (c *compiler) useIndexed(l *whereLevel) {
	for i, x := range c.exprs(l.src, l.ix) {
		if x != nil && !exprConst(x, false) {
			c.indexed = append(c.indexed, indexedExpr{x, l.src.cur, l.idxCur, i, l.src.nullable()})
		}
	}
}

// dropIndexed ends what useIndexed began for the index of cursor idxCur.
func (c *compiler) dropIndexed(idxCur int) {
	c.indexed = slices.DeleteFunc(slices.Clone(c.indexed), func(x indexedExpr) bool { return x.idxCur == idxCur })
}

// codeIndexed is sqlite3IndexedExprLookup: it codes e if the index of a loop has
// its value, and reports whether it did. The value may be wanted where the index
// has no entry, for a row of NULLs of an outer join or, if it is a constant,
// outside of the loop: then e is computed.
func (c *compiler) codeIndexed(e *parse.Expr, target int) bool {
	if c.selfRef {
		return false
	}
	x := c.findIndexed(e)
	if x == nil || e.Has(parse.FlagSubtypeArg) && canReturnSubtype(e) {
		return false // or the index has the value without its subtype
	}
	read := vdbe.Op{Opcode: vdbe.OpColumn, P1: x.idxCur, P2: x.field, P3: target}
	if !x.nullRow && !exprConst(e, false) {
		c.emit(read)
		return true
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpIfNullRow, P1: x.idxCur, P2: c.addr() + 3, P3: target})
	c.emit(read)
	end := c.emit(vdbe.Op{Opcode: vdbe.OpGoto})
	saved := c.indexed
	c.indexed = nil
	c.code(e, target)
	c.indexed = saved
	c.jumpHere(end)
	return true
}

// findIndexed is the element of c.indexed for e, or nil.
func (c *compiler) findIndexed(e *parse.Expr) *indexedExpr {
	for i := len(c.indexed) - 1; i >= 0; i-- {
		if x := &c.indexed[i]; exprCompareOn(e, x.e, x.cur) == 0 {
			return x
		}
	}
	return nil
}

// coversQuery is whereIsCoveringIndex: whether ix has every column of src that the
// SELECT reads outside of the expressions of ix (flagCovering), flagExprIdx if it
// has such an expression, for then it is not certain, or 0.
func (p *planner) coversQuery(src *source, ix *schema.Index, exprs []*parse.Expr) loopFlags {
	flag := flagCovering
	var walk func(e *parse.Expr)
	walk = func(e *parse.Expr) {
		switch {
		case e == nil || flag == 0:
			return
		case e.Op == parse.OpColumn || e.Op == opAggColumn:
			if e.Cursor == src.cur && e.ColIdx >= 0 && !slices.Contains(ix.Cols, e.ColIdx) {
				flag = 0
			}
			return
		case slices.ContainsFunc(exprs, func(x *parse.Expr) bool { return x != nil && exprCompareOn(e, x, src.cur) == 0 }):
			flag = flagExprIdx
			return
		}
		walk(e.Left)
		walk(e.Right)
		for _, x := range e.List {
			walk(x)
		}
		if q, ok := e.Query.(*query); ok {
			q.eachQuery(0, func(q *query, _ int) { q.eachExpr(walk) })
		}
	}
	p.query.eachExpr(walk)
	return flag
}
