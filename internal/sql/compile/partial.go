package compile

import (
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// This file has how a query uses partial indexes.

// partialColumn is an element of pIdxPartExpr: the column col of the table of
// cursor cur is the constant e, as the WHERE of the partial index of cursor
// idxCur says. nullRow is set if an outer join may put NULLs in its place.
type partialColumn struct {
	cur, col, idxCur int
	e                *parse.Expr
	nullRow          bool
}

// indexCondition is the WHERE of the partial index ix on t, its columns those of
// the cursor cur.
func (c *compiler) indexCondition(t *schema.Table, ix *schema.Index, cur int) (*parse.Expr, error) {
	return c.indexExpr(t, ix.Where, cur)
}

// indexExpr is a copy of e, of the definition of an index on t, with its names
// resolved: its columns are those of the cursor cur.
func (c *compiler) indexExpr(t *schema.Table, e *parse.Expr, cur int) (*parse.Expr, error) {
	saved, outer := c.scope, c.outer
	c.scope, c.outer = scope{source: source{tab: t, tabName: t.Name, cur: cur}}, nil
	e = e.Copy()
	err := (&resolver{c: c, self: true}).resolve(e)
	c.scope, c.outer = saved, outer
	return e, err
}

// usable is whereUsablePartialIndex: whether the terms of wc say that every row
// of src that is wanted is in the partial index ix.
func (p *planner) usable(wc *whereClause, src *source, ix *schema.Index) bool {
	if src.join&parse.JoinLTORJ != 0 {
		return false
	}
	// On no cursor, the condition is implied only if it reads no column.
	on, err := p.c.indexCondition(src.tab, ix, src.cur)
	off, err2 := p.c.indexCondition(src.tab, ix, -1)
	return err == nil && err2 == nil && wc.implies(src, on, off)
}

// implies is usable for a part of the condition, on the cursor of src and on no
// cursor.
func (w *whereClause) implies(src *source, on, off *parse.Expr) bool {
	for on.Op == parse.OpAnd {
		if !w.implies(src, on.Left, off.Left) {
			return false
		}
		on, off = on.Right, off.Right
	}
	return slices.ContainsFunc(w.terms, func(t term) bool {
		outer := t.e.Has(parse.FlagOuterON)
		return (!outer || t.e.Join == src.cur) && (src.join&parse.JoinOuter == 0 || outer) && !t.vnull &&
			impliesExpr(t.e, on) && !impliesExpr(t.e, off)
	})
}

// impliesExpr is sqlite3ExprImpliesExpr: whether b is true if a is, as far as
// can be told.
func impliesExpr(a, b *parse.Expr) bool {
	switch {
	case exprCompare(a, b) == 0,
		b.Op == parse.OpOr && (impliesExpr(a, b.Left) || impliesExpr(a, b.Right)),
		b.Op == parse.OpNotNull && impliesNotNull(a, b.Left, false):
		return true
	}
	return isIIF(a) && impliesExpr(a.List[0], b)
}

// impliesNotNull is exprImpliesNotNull: whether x is not NULL if e is true, or
// with seenNot if e is not NULL.
func impliesNotNull(e, x *parse.Expr, seenNot bool) bool {
	if exprCompare(e, x) == 0 {
		return x.Op != parse.OpNull
	}
	switch e.Op {
	case parse.OpIn:
		return !(seenNot && e.Query != nil) && impliesNotNull(e.Left, x, true)
	case parse.OpBetween:
		return !seenNot && (impliesNotNull(e.List[0], x, true) || impliesNotNull(e.List[1], x, true) || impliesNotNull(e.Left, x, true))
	case parse.OpEq, parse.OpNe, parse.OpLt, parse.OpLe, parse.OpGt, parse.OpGe,
		parse.OpPlus, parse.OpMinus, parse.OpBitOr, parse.OpLShift, parse.OpRShift, parse.OpConcat:
		return impliesNotNull(e.Right, x, true) || impliesNotNull(e.Left, x, true)
	case parse.OpStar, parse.OpRem, parse.OpBitAnd, parse.OpSlash:
		return impliesNotNull(e.Right, x, seenNot) || impliesNotNull(e.Left, x, seenNot)
	case parse.OpCollate, parse.OpUPlus, parse.OpUMinus:
		return impliesNotNull(e.Left, x, seenNot)
	case parse.OpTruth:
		return !seenNot && !e.Not && impliesNotNull(e.Left, x, true)
	case parse.OpBitNot, parse.OpNot:
		return impliesNotNull(e.Left, x, true)
	}
	return false
}

// isIIF is sqlite3ExprIsIIF: e is iif(x, y) or CASE WHEN x THEN y END, maybe with
// a last value that is never true.
func isIIF(e *parse.Expr) bool {
	if e.Op != parse.OpCase && (e.Op != parse.OpFunction || inlineFunc(parse.FoldName(e.Text)) != inlineIif) || e.Left != nil {
		return false
	}
	if len(e.List) != 3 {
		return len(e.List) == 2
	}
	last := e.List[2]
	n, isInt := exprIsInteger(last)
	return last.Op == parse.OpNull || last.Op == parse.OpTrueFalse && !truthValue(last) || isInt && n == 0
}

// partialColumns is wherePartIdxExpr: it calls f with each column of t that the
// WHERE of the partial index ix, or the part e of it, says is a constant, which
// can be coded for it.
func (c *compiler) partialColumns(t *schema.Table, e *parse.Expr, f func(col int, x *parse.Expr)) {
	if e.Op == parse.OpAnd {
		c.partialColumns(t, e.Right, f)
		e = e.Left
	}
	if (e.Op == parse.OpEq || e.Op == parse.OpIs) && e.Left.Op == parse.OpColumn && e.Left.ColIdx >= 0 &&
		exprConst(e.Right, false) && c.compareCollSeq(e).isBinary() && affinity(e.Left) >= byte(vdbe.AffText) {
		f(e.Left.ColIdx, e.Right)
	}
}

// usePartial records the constant columns of the loop l on a partial index.
func (c *compiler) usePartial(l *whereLevel) {
	if l.ix.Where == nil || l.src.right() {
		return
	}
	cond, err := c.indexCondition(l.src.tab, l.ix, l.src.cur)
	if err != nil {
		return // not usable
	}
	c.partialColumns(l.src.tab, cond, func(col int, x *parse.Expr) {
		c.partial = append(c.partial, partialColumn{l.src.cur, col, l.idxCur, x, l.src.join&(parse.JoinLeft|parse.JoinLTORJ) != 0})
	})
}

// codePartial is exprPartidxExprLookup: it codes the column e if it is a
// constant by the WHERE of a partial index, and returns its register, or 0.
func (c *compiler) codePartial(e *parse.Expr, target int) int {
	if c.selfRef {
		return 0
	}
	for _, p := range slices.Backward(c.partial) {
		if p.cur != e.Cursor || p.col != e.ColIdx {
			continue
		}
		skip := -1
		if p.nullRow {
			skip = c.emit(vdbe.Op{Opcode: vdbe.OpIfNullRow, P1: p.idxCur})
		}
		reg := c.codeTarget(p.e, target)
		c.emit(vdbe.Op{Opcode: vdbe.OpAffinity, P1: reg, P2: 1, P4: string([]byte{affinity(e)})})
		if canReturnSubtype(p.e) {
			c.emit(vdbe.Op{Opcode: vdbe.OpClrSubtype, P1: reg})
		}
		if skip >= 0 {
			c.jumpHere(skip)
			c.ops[skip].P3 = reg
		}
		return reg
	}
	return 0
}

// applyPartial is whereApplyPartialIndexConstraints: the terms of w that are the
// WHERE of the partial index, or a part of it, hold for each of its rows.
func (w *whereClause) applyPartial(cond *parse.Expr) {
	for cond.Op == parse.OpAnd {
		w.applyPartial(cond.Left)
		cond = cond.Right
	}
	for i := range w.terms {
		if t := &w.terms[i]; !t.coded && exprCompare(t.e, cond) == 0 {
			t.coded = true
		}
	}
}
