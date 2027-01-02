package compile

import (
	"cmp"
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
)

// flatten merges the subqueries in FROM into q, from the outermost one on, and
// reduces its outer joins, for as long as sqlite3 does: the loop over the FROM
// terms in sqlite3Select (tag-select-0200), which starts again after each merge.
func (c *compiler) flatten(q *query) error {
	for i := 0; q.prior == nil && i < len(q.sources()); i++ {
		src := q.sources()[i]
		q.reduceJoin(i)
		sub, joined := src.sub, q.rest != nil
		if sub == nil {
			continue
		}
		if len(src.tab.Columns) != len(sub.cols) {
			return errViewColumns(src.tab, len(sub.cols))
		}
		if sub.isAgg || src.cte != nil && src.cte.Materialize == parse.MaterializeYes {
			continue
		}
		// An ORDER BY under another, or in a join, does nothing
		// (tag-select-0230).
		if (q.terms != nil || joined) && sub.limit == nil && !q.needsOrder && !sub.recursive() {
			sub.terms = nil
		}
		// In a join, an ORDER BY that is left has a LIMIT or is under an
		// aggregate, which canFlatten refuses too.
		if sub.terms != nil && q.complex || !canFlatten(q, i) || sub.prior != nil && joined && c.numSelects > 500 {
			continue
		}
		c.flattenSubquery(q, i)
		if c.err != nil {
			return c.err
		}
		i = -1
	}
	c.enter(q)
	return nil
}

// canFlatten is the restrictions of flattenSubquery on q and the subquery in term
// i of its FROM; the numbers are those of its comment.
func canFlatten(q *query, i int) bool {
	src := q.sources()[i]
	sub := src.sub
	for p := sub; i > 0 && p != nil; p = p.prior {
		if p.leftOfRight() { // (27a) (27b)
			return false
		}
	}
	switch {
	case sub.tab == nil, // (7)
		sub.recursive(),                    // (22)
		sub.distinct,                       // (4)
		q.terms != nil && sub.terms != nil, // (11)
		q.isAgg && sub.terms != nil,        // (16)
		src.right(),                        // (26)
		src.nullable() && (sub.rest != nil || q.distinct), // (3a) (3d)
		src.nullable() && sub.prior != nil,                // (17f)
		sub.prior != nil && !canFlattenCompound(q, sub):
		return false
	case sub.limit != nil:
		return q.limit == nil && // (13)
			sub.limit.Right == nil && // (14)
			!q.arm && // (15)
			q.rest == nil && !q.isAgg && q.where == nil && !q.distinct // (8) (9) (19) (21)
	}
	return true
}

// canFlattenCompound is the restrictions on a compound subquery.
func canFlattenCompound(q, sub *query) bool {
	if sub.terms != nil || q.isAgg || q.distinct || q.recursive() || sub.merged() || // (20) (17d) (23) (17a)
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
	if !q.isAgg || q.rest != nil || len(q.cols) != 1 || q.where != nil || q.having != nil || q.group != nil || q.terms != nil ||
		q.correlated || q.sub == nil || q.sub.prior == nil || q.cte != nil || q.sub.merged() {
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

// flattenSubquery is the rest of flattenSubquery: the subquery in term i of the
// FROM of q becomes part of q. For a UNION ALL, q becomes one too, of a copy of q
// for each query of the subquery. Only the last one has the ORDER BY and LIMIT
// of q.
func (c *compiler) flattenSubquery(q *query, i int) {
	src := q.sources()[i]
	sub := src.sub
	src.sub = nil
	lead := sub.first().cols
	if sub.prior != nil {
		sel := *q.sel
		sel.Op = unionAll
		one := *q
		one.sel, one.terms, one.limit = &sel, nil, nil
		last := q
		for p := sub.prior; p != nil; p = p.prior {
			last.prior = one.CopyQuery().(*query)
			last = last.prior
			c.numSelects++
			last.id = c.numSelects
			if q.rest != nil {
				c.renumber(last, i)
			}
		}
		q.sel = &sel
	}
	for ; sub != nil; q, sub = q.prior, sub.prior {
		c.mergeSubquery(q, i, sub, lead)
		q.arm = q.arm || sub.arm
	}
}

// renumber is renumberCursors: the tables of q, a copy, get cursors of their
// own, but for term except of FROM. Those of the subqueries in expressions do
// not.
func (c *compiler) renumber(q *query, except int) {
	curs := map[int]int{}
	var from func(q *query, except int)
	from = func(q *query, except int) {
		for i, src := range q.sources() {
			if cur, ok := curs[src.cur]; ok && src.recursive {
				src.cur = cur // the same in all queries that read it
			} else if i != except {
				curs[src.cur] = c.nTab
				src.cur = c.nTab
				c.nTab++
			}
			for p := src.sub; p != nil; p = p.prior {
				from(p, -1)
			}
		}
	}
	from(q, except)
	q.eachNode(func(e *parse.Expr) bool {
		if cur, ok := curs[e.Cursor]; ok && (e.Op == parse.OpColumn || e.Op == opIfNullRow) {
			e.Cursor = cur
		}
		if cur, ok := curs[e.Join]; ok && e.Flags&parse.FlagsON != 0 {
			e.Join = cur
		}
		return true
	})
}

// mergeSubquery puts sub, a single query, in the place of term i of the FROM of
// q. lead are the results of the first query of the compound SELECT that sub is
// part of.
func (c *compiler) mergeSubquery(q *query, i int, sub *query, lead []parse.ResultColumn) {
	srcs, from := q.sources(), sub.sources()
	old := *srcs[i]
	from[0].join |= old.join
	srcs = slices.Concat(srcs[:i], from, srcs[i+1:])
	q.source, q.rest = *srcs[0], nil
	if len(srcs) > 1 {
		q.rest = srcs[1:]
	}
	if sub.terms != nil {
		q.terms = sub.terms
		for i := range q.terms {
			q.terms[i].col = 0
		}
	}
	s := substitution{cur: old.cur, newCur: from[0].cur, outer: old.nullable(), cols: sub.cols, lead: lead}
	if s.outer {
		setJoinExpr(sub.where, s.newCur, parse.FlagOuterON)
	}
	if sub.where != nil {
		if q.where == nil {
			q.where = sub.where
		} else {
			q.where = c.newNode(parse.Expr{Op: parse.OpAnd, Left: sub.where, Right: q.where})
		}
	}
	c.substQuery(q, s, 0) // the other terms of FROM cannot read this one
	if sub.limit != nil {
		q.limit = sub.limit
	}
	for _, src := range q.sources()[i : i+len(from)] {
		q.recomputeColumns(src)
	}
}

// recomputeColumns is recomputeColumnsUsed: it sets the columns of src, a table
// of q, that q reads.
func (q *query) recomputeColumns(src *source) {
	src.colsRead = map[int]bool{}
	q.eachExpr(func(e *parse.Expr) {
		eachColumn(e, src.cur, true, func(col int) { src.colsRead[col] = true })
	})
}

// substitution is SubstContext: the columns of the table of cursor cur are
// replaced by cols, which read that of newCur, and maybe others. Their
// collations are those of lead, the results of the first query of a compound
// SELECT. outer is set for a table that an outer join may make NULL: cols are NULL
// where newCur is on a row of NULLs.
type substitution struct {
	cur, newCur int
	outer       bool
	cols, lead  []parse.ResultColumn
}

// substQuery is substSelect, without the subqueries in FROM: subst for each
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
	on := e.Flags & parse.FlagsON
	if on != 0 && e.Join == s.cur {
		e.Join = s.newCur
	}
	if e.Op != parse.OpColumn {
		if e.Op == opIfNullRow && e.Cursor == s.cur {
			e.Cursor = s.newCur
		}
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
	if s.outer {
		if n.Op != parse.OpColumn || n.Cursor != s.newCur {
			n = &parse.Expr{Op: opIfNullRow, Left: n, Cursor: s.newCur, ColIdx: ifNullRowCol, Pos: n.Pos, End: n.End}
		}
		n.Flags |= parse.FlagCanBeNull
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
	if on != 0 {
		setJoinExpr(n, e.Join, on)
	}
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
