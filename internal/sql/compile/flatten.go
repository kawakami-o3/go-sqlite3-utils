package compile

import (
	"cmp"
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
)

// flatten merges the subqueries in FROM into q, from the outermost one on,
// for as long as sqlite3 does: the loop over the FROM terms in sqlite3Select
// (tag-select-0200) for one term.
func (c *compiler) flatten(q *query) error {
	for q.sub != nil && q.prior == nil {
		sub := q.sub
		if len(q.tab.Columns) != len(sub.cols) {
			return errViewColumns(q.tab, len(sub.cols))
		}
		if sub.isAgg {
			break
		}
		// An ORDER BY under another does nothing (tag-select-0230).
		if q.terms != nil && sub.limit == nil && !q.needsOrder {
			sub.terms = nil
		}
		for p := sub; p != nil; p = p.prior {
			if p.rest != nil {
				return errJoin
			}
		}
		if sub.terms != nil && q.complex || !canFlatten(q, sub) {
			break
		}
		c.flattenSubquery(q, sub)
		if c.err != nil {
			return c.err
		}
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
			!q.isAgg && q.where == nil && !q.distinct && // (9) (19) (21)
			(sub.prior == nil || canFlattenCompound(q, sub))
	}
	return sub.prior == nil || canFlattenCompound(q, sub)
}

// canFlattenCompound is the restrictions on a compound subquery.
func canFlattenCompound(q, sub *query) bool {
	if sub.terms != nil || q.isAgg || q.distinct || sub.merged() || // (20) (17d) (17a)
		slices.ContainsFunc(q.terms, func(t orderTerm) bool { return t.col == 0 }) { // (18)
		return false
	}
	for p := sub; p != nil; p = p.prior {
		if p.distinct || p.isAgg || p.tab == nil { // (17b) (17c)
			return false
		}
		for i, rc := range p.cols { // (17h)
			if affinity(rc.Expr) != affinity(sub.cols[i].Expr) {
				return false
			}
		}
	}
	return true
}

// countOfView is countOfViewOptimization: if q is a count(*) of a UNION ALL, it
// becomes the sum of the counts of its queries.
func (c *compiler) countOfView(q *query) {
	if !q.isAgg || len(q.cols) != 1 || q.where != nil || q.having != nil || q.group != nil || q.terms != nil ||
		q.correlated || q.sub == nil || q.sub.prior == nil || q.sub.merged() {
		return
	}
	if e := q.cols[0].Expr; e.Op != parse.OpFunction || !e.Has(parse.FlagAgg) || parse.FoldName(e.Text) != "count" || len(e.List) != 0 {
		return
	}
	for p := q.sub; p != nil; p = p.prior {
		if p.where != nil || p.limit != nil || p.isAgg || p.distinct {
			return
		}
	}
	count, sub := q.cols[0].Expr, q.sub
	var sum *parse.Expr
	for sub != nil {
		p := sub
		sub, p.prior = p.prior, nil
		p.arm, p.isAgg = false, true
		p.cols = []parse.ResultColumn{{Expr: count.Copy()}}
		n := &parse.Expr{Op: parse.OpSelect, Query: p, Flags: parse.FlagSubquery, Height: 2}
		if sum == nil {
			sum = n
		} else {
			sum = c.newNode(parse.Expr{Op: parse.OpPlus, Left: n, Right: sum})
		}
	}
	// sqlite3Select goes on as for an aggregate query (isAgg).
	q.cols[0].Expr = sum
	q.tab, q.sub, q.co, q.cur = nil, nil, nil, -1
	c.enter(q)
}

// flattenSubquery is the rest of flattenSubquery: sub, in the FROM of q, becomes
// part of q. For a UNION ALL, q becomes one too, of a copy of q for each query
// of sub. Only the last one has the ORDER BY and LIMIT of q.
func (c *compiler) flattenSubquery(q, sub *query) {
	lead := sub.first().cols
	if sub.prior != nil {
		sel := *q.sel
		sel.Op = unionAll
		one := *q
		one.sel, one.sub, one.terms, one.limit = &sel, nil, nil, nil
		last := q
		for p := sub.prior; p != nil; p = p.prior {
			last.prior = one.CopyQuery().(*query)
			last = last.prior
		}
		q.sel = &sel
	}
	for ; sub != nil; q, sub = q.prior, sub.prior {
		c.mergeSubquery(q, sub, lead)
		q.arm = q.arm || sub.arm
		// recomputeColumnsUsed.
		q.colsRead = map[int]bool{}
		q.eachExpr(func(e *parse.Expr) {
			eachColumn(e, q.cur, true, func(col int) { q.colsRead[col] = true })
		})
	}
}

// mergeSubquery puts sub, a single query, in the place of the FROM of q. lead are
// the results of the first query of the compound SELECT that sub is part of.
func (c *compiler) mergeSubquery(q, sub *query, lead []parse.ResultColumn) {
	c.substQuery(q, substitution{q.cur, sub.cols, lead}, 0)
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

// substitution is SubstContext: the columns of the table of cursor cur are
// replaced by cols. Their collations are those of lead, the results of the
// first query of a compound SELECT.
type substitution struct {
	cur        int
	cols, lead []parse.ResultColumn
}

// substQuery is substSelect, without the subquery in FROM: subst for each
// expression of q. depth counts the SELECTs entered (nSelDepth).
func (c *compiler) substQuery(q *query, s substitution, depth int) {
	depth++
	for i := range q.cols {
		q.cols[i].Expr = c.subst(q.cols[i].Expr, s, depth)
	}
	for _, t := range slices.Concat(q.group, q.terms) {
		// The terms are shared with the slices of q.
		*t.e = *c.subst(t.e, s, depth)
	}
	q.having = c.subst(q.having, s, depth)
	q.where = c.subst(q.where, s, depth)
}

// subst is substExpr: e with each column that s is for replaced by the
// expression it stands for, in its subqueries too.
func (c *compiler) subst(e *parse.Expr, s substitution, depth int) *parse.Expr {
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
		e.Left, e.Right = c.subst(e.Left, s, depth), c.subst(e.Right, s, depth)
		for i, x := range e.List {
			e.List[i] = c.subst(x, s, depth)
		}
		if q, ok := e.Query.(*query); ok {
			q.eachQuery(depth, func(q *query, depth int) { c.substQuery(q, s, depth) })
		}
		return e
	}
	if e.Fixed != nil || e.Cursor != s.cur {
		return e
	}
	n := s.cols[e.ColIdx].Expr.Copy()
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
	// The collation the column had, which is no COLLATE of the query.
	coll := c.collSeq(s.lead[e.ColIdx].Expr).name
	if !parse.EqualName(c.collSeq(n).name, coll) || n.Op != parse.OpColumn && n.Op != parse.OpCollate {
		n = c.newNode(parse.Expr{Op: parse.OpCollate, Text: cmp.Or(coll, "BINARY"), Left: n, Pos: n.Pos, End: n.End})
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
