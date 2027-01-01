package compile

import (
	"errors"
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
)

// flatten merges the subqueries in FROM into q, from the outermost one on,
// for as long as sqlite3 does: the loop over the FROM terms in sqlite3Select
// (tag-select-0200) for one term.
func (c *compiler) flatten(q *query) error {
	merged := false
	for ; q.sub != nil; merged = true {
		sub := q.sub
		if len(q.tab.Columns) != len(sub.cols) {
			return errViewColumns(q.tab, len(sub.cols))
		}
		if sub.prior != nil {
			return errors.New("unsupported: a compound SELECT in FROM")
		}
		if sub.isAgg {
			break
		}
		// An ORDER BY under another does nothing (tag-select-0230).
		if q.terms != nil && sub.limit == nil && !q.needsOrder {
			sub.terms = nil
		}
		if sub.terms != nil && q.complex || !canFlatten(q, sub) {
			break
		}
		c.flattenSubquery(q, sub)
		if c.err != nil {
			return c.err
		}
	}
	if merged {
		// recomputeColumnsUsed.
		q.colsRead = map[int]bool{}
		q.eachExpr(func(e *parse.Expr) {
			eachColumn(e, q.cur, true, func(col int) { q.colsRead[col] = true })
		})
	}
	c.enter(q)
	return nil
}

// canFlatten is the restrictions of flattenSubquery on a query and a
// subquery without joins; the numbers are those of its comment.
func canFlatten(q, sub *query) bool {
	switch {
	case sub.tab == nil, // (7)
		sub.distinct,                       // (4)
		q.terms != nil && sub.terms != nil, // (11)
		q.isAgg && sub.terms != nil:        // (16)
		return false
	case sub.limit != nil:
		return q.limit == nil && // (13)
			sub.limit.Right == nil && // (14)
			!q.arm && // (15)
			!q.isAgg && q.where == nil && !q.distinct // (9) (19) (21)
	}
	return true
}

// flattenSubquery is the rest of flattenSubquery: sub, in the FROM of q, becomes
// part of q.
func (c *compiler) flattenSubquery(q, sub *query) {
	c.substQuery(q, q.cur, sub.cols, 0)
	if sub.where != nil {
		if q.where == nil {
			q.where = sub.where
		} else {
			q.where = c.newNode(parse.Expr{Op: parse.OpAnd, Left: sub.where, Right: q.where})
		}
	}
	if sub.terms != nil {
		q.terms = sub.terms
		for i := range q.terms {
			q.terms[i].col = 0
		}
	}
	if sub.limit != nil {
		q.limit = sub.limit
	}
	q.tab, q.tabName, q.cur, q.inView, q.sub, q.co = sub.tab, sub.tabName, sub.cur, sub.inView, sub.sub, sub.co
	q.subCorrelated = sub.subCorrelated
}

// substQuery is substSelect, without the subquery in FROM: subst for each
// expression of q. depth counts the SELECTs entered (nSelDepth).
func (c *compiler) substQuery(q *query, cur int, cols []parse.ResultColumn, depth int) {
	depth++
	for i := range q.cols {
		q.cols[i].Expr = c.subst(q.cols[i].Expr, cur, cols, depth)
	}
	for _, t := range slices.Concat(q.group, q.terms) {
		// The terms are shared with the slices of q.
		*t.e = *c.subst(t.e, cur, cols, depth)
	}
	q.having = c.subst(q.having, cur, cols, depth)
	q.where = c.subst(q.where, cur, cols, depth)
}

// subst is substExpr: e with each column of the table of cursor cur replaced by
// the expression of cols it stands for, in its subqueries too.
func (c *compiler) subst(e *parse.Expr, cur int, cols []parse.ResultColumn, depth int) *parse.Expr {
	if e == nil {
		return nil
	}
	if e.Op != parse.OpColumn {
		if e.Has(parse.FlagAgg) && e.AggDepth >= depth {
			// An aggregate of a query further out. It is in the table of that
			// one by now, unless it is misused, as in a WHERE: then sqlite3
			// may take it for one of this query.
			e.AggDepth--
		}
		e.Left, e.Right = c.subst(e.Left, cur, cols, depth), c.subst(e.Right, cur, cols, depth)
		for i, x := range e.List {
			e.List[i] = c.subst(x, cur, cols, depth)
		}
		if q, ok := e.Query.(*query); ok {
			q.eachQuery(depth, func(q *query, depth int) { c.substQuery(q, cur, cols, depth) })
		}
		return e
	}
	if e.Fixed != nil || e.Cursor != cur {
		return e
	}
	n := cols[e.ColIdx].Expr.Copy()
	if vectorSize(n) > 1 {
		c.failRow(n)
		return e
	}
	if n.Op == parse.OpTrueFalse {
		v := "0"
		if n.AlwaysTrue() {
			v = "1"
		}
		n = &parse.Expr{Op: parse.OpInteger, Text: v, Flags: n.Flags, Pos: n.Pos, End: n.End, Height: n.Height}
	}
	switch n.Op {
	case parse.OpColumn:
		return n
	case parse.OpCollate:
	default:
		// The collation the column had, which is no COLLATE of the query.
		coll := c.collSeq(n).name
		if coll == "" {
			coll = "BINARY"
		}
		n = c.newNode(parse.Expr{Op: parse.OpCollate, Text: coll, Left: n, Pos: n.Pos, End: n.End})
	}
	n.Flags &^= parse.FlagCollate
	return n
}

// newNode is sqlite3PExpr: the height of e is set and checked.
func (c *compiler) newNode(e parse.Expr) *parse.Expr {
	e.Height = e.Left.Height + 1
	if e.Right != nil {
		e.Height = max(e.Height, e.Right.Height+1)
	}
	if e.Height > maxExprDepth {
		c.fail(errTooDeep)
	}
	if e.Op != parse.OpCollate {
		e.Flags |= e.Left.Flags & parse.FlagPropagate
		if e.Right != nil {
			e.Flags |= e.Right.Flags & parse.FlagPropagate
		}
	}
	return &e
}
