package compile

import (
	"slices"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/function"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// A view or subquery in FROM that is not flattened is a co-routine, if its rows
// are read once: its code comes first and yields a row at a time, which the loop
// of the outer query reads from registers. Otherwise it is a subroutine that
// puts the rows in an ephemeral table.

// coroutine is a subquery coded as one: the register with its return address,
// its first instruction, and the first register of a row.
type coroutine struct{ yield, start, base int }

// setColumnTypes is sqlite3SubqueryColumnTypes: the columns of tab get the
// affinities and collations of the results of q, its SELECT. In a compound
// SELECT the first query with an affinity gives it, unless another one has
// values of a type it would change. A recursive query reads the columns of tab,
// with what is known of them so far.
func (c *compiler) setColumnTypes(tab *schema.Table, q *query) {
	var arms []*query
	for p := q; p != nil; p = p.prior {
		arms = append(arms, p)
	}
	slices.Reverse(arms)
	for i := range min(len(tab.Columns), len(q.cols)) {
		col := &tab.Columns[i]
		set := func(aff byte) {
			for _, a := range []schema.Affinity{schema.Blob, schema.Text, schema.Numeric, schema.Integer, schema.Real, schema.FlexNum} {
				if aff == colAffinity(a) {
					col.Affinity = a
				}
			}
		}
		first := arms[0].cols[i].Expr
		aff, types, n := affinity(first), 0, 1
		set(aff)
		for ; aff <= byte(vdbe.AffNone) && n < len(arms); n++ {
			types |= dataType(arms[n-1].cols[i].Expr)
			aff = affinity(arms[n].cols[i].Expr)
			set(aff)
		}
		if aff >= byte(vdbe.AffText) && len(arms) > 1 {
			for _, p := range arms[n:] {
				types |= dataType(p.cols[i].Expr)
			}
			numeric := aff >= byte(vdbe.AffNumeric)
			switch {
			case !numeric && types&typeNumber != 0, numeric && types&typeText != 0:
				aff = byte(vdbe.AffBlob)
			case numeric && first.Op == parse.OpCast:
				aff = byte(vdbe.AffFlexnum)
			}
		}
		set(aff)
		col.Collate = c.collSeq(first).name
	}
}

// The types of dataType.
const (
	typeNumber = 1 << iota
	typeText
	typeBlob
)

// dataType is sqlite3ExprDataType: the types that the value of e may have.
func dataType(e *parse.Expr) int {
	switch e.Op {
	case parse.OpCollate, parse.OpUPlus, opIfNullRow:
		return dataType(e.Left)
	case parse.OpNull:
		return 0
	case parse.OpString:
		return typeText
	case parse.OpBlob:
		return typeBlob
	case parse.OpConcat:
		return typeText | typeBlob
	case parse.OpFunction, opCoalesce:
		return typeNumber | typeText | typeBlob
	case parse.OpColumn, opAggColumn, parse.OpSelect, parse.OpCast, parse.OpSelectColumn, parse.OpVector:
		switch aff := affinity(e); {
		case aff >= byte(vdbe.AffNumeric):
			return typeNumber | typeBlob
		case aff == byte(vdbe.AffText):
			return typeText | typeBlob
		}
		return typeNumber | typeText | typeBlob
	case parse.OpCase:
		types := 0
		for i, x := range e.List {
			if i%2 == 1 || i == len(e.List)-1 {
				types |= dataType(x)
			}
		}
		return types
	}
	return typeNumber
}

// addTypes is sqlite3SelectAddTypeInfo: it sets the column types of the FROM
// subqueries of q and of the queries in it, the innermost first. Those of a
// view are known before.
func (c *compiler) addTypes(q *query) {
	if q.prior != nil {
		defer c.addTypes(q.prior)
	}
	q.sel.EachExpr(func(e *parse.Expr) {
		e.EachSubquery(func(e *parse.Expr) { c.addTypes(e.Query.(*query)) })
	})
	for _, src := range q.sources() {
		if src.sub == nil {
			continue
		}
		c.addTypes(src.sub)
		if src.tab.Name == "" {
			c.setColumnTypes(src.tab, src.sub)
		}
	}
}

// codeSub codes the subquery of term i of the FROM of q (tag-select-0400): as a
// co-routine, or as a subroutine that puts its rows in an ephemeral table, which
// two uses of a view share, and all of a common table expression. An error in it
// is left in c.err: sqlite3 goes on with q, where another may replace it.
func (c *compiler) codeSub(q *query, i int) error {
	srcs := q.sources()
	src := srcs[i]
	sub := src.sub
	if src.cte == nil || !src.cte.shared() {
		c.pushDown(srcs, i, q.where)
	}
	src.disableUnused()
	code := func(d *selDest) error {
		err := c.codeQuery(sub, d)
		if err != nil {
			if strings.HasPrefix(err.Error(), "unsupported:") {
				return err
			}
			c.fail(err)
		}
		if c.subRows == nil {
			c.subRows = map[*schema.Table]int{}
		}
		c.subRows[src.tab] = sub.nRow
		return nil
	}
	if canBeCoroutine(srcs, i) {
		co := &coroutine{yield: c.newReg(), start: c.addr() + 1}
		c.emit(vdbe.Op{Opcode: vdbe.OpInitCoroutine, P1: co.yield, P3: co.start})
		d := &selDest{kind: destCoroutine, parm: co.yield}
		if err := code(d); err != nil {
			return err
		}
		co.base = d.base
		c.emit(vdbe.Op{Opcode: vdbe.OpEndCoroutine, P1: co.yield})
		c.jumpHere(co.start - 1)
		src.co = co
		return nil
	}
	if t := src.cte; t != nil && t.fill != nil {
		c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: t.fill.regReturn, P2: t.fill.iAddr})
		if src.cur != t.cur { // a copy has the same
			c.emit(vdbe.Op{Opcode: vdbe.OpOpenDup, P1: src.cur, P2: t.cur})
		}
		return nil
	}
	if prior := src.sameView(srcs[:i]); prior != nil {
		if prior.fill != nil {
			c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: prior.fill.regReturn, P2: prior.fill.iAddr})
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpOpenDup, P1: src.cur, P2: prior.cur})
		return nil
	}
	s := &subRtn{c: c, regReturn: c.newReg()}
	top := c.emit(vdbe.Op{Opcode: vdbe.OpGoto})
	s.iAddr = top + 1
	src.fill = s
	once := -1
	if src.subCorrelated {
		c.emit(vdbe.Op{Opcode: vdbe.OpNoop})
	} else {
		once = c.emit(vdbe.Op{Opcode: vdbe.OpOnce})
	}
	if err := code(&selDest{kind: destTable, parm: src.cur, open: true}); err != nil {
		return err
	}
	if once >= 0 {
		c.jumpHere(once)
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpReturn, P1: s.regReturn, P2: s.iAddr})
	c.jumpHere(top)
	if src.cte != nil && !src.subCorrelated {
		src.cte.fill, src.cte.cur = s, src.cur
	}
	return nil
}

// canBeCoroutine is fromClauseTermCanBeCoroutine: the rows of term i of srcs, a
// subquery, are read once, in the order they are made.
func canBeCoroutine(srcs []*source, i int) bool {
	if t := srcs[i].cte; t != nil && t.shared() && t.Materialize != parse.MaterializeNo || srcs[0].leftOfRight() || srcs[i].sameView(srcs[i+1:]) != nil {
		return false
	}
	return i == 0 || srcs[i].join&(parse.JoinOuter|parse.JoinCross) == 0 &&
		!slices.ContainsFunc(srcs[:i], func(s *source) bool { return s.sub != nil || s.join&(parse.JoinOuter|parse.JoinCross) != 0 })
}

// sameView is isSelfJoinView: the one of srcs that is the view s is too, with the
// same rows, or nil. Neither is a co-routine then.
func (s *source) sameView(srcs []*source) *source {
	if s.sub.pushed {
		return nil
	}
	for _, o := range srcs {
		switch {
		case o.sub == nil || o.sub.pushed:
		case s.cte != nil && o.cte != nil && parse.EqualName(o.cte.Name, s.cte.Name) && o.sub.id == s.sub.id,
			s.tab.Name != "" && parse.EqualName(o.tab.Name, s.tab.Name):
			return o
		}
	}
	return nil
}

// pushDown is pushDownWhereTerms: the terms of where, the WHERE around srcs, are
// tested in the subquery of term i too.
func (c *compiler) pushDown(srcs []*source, i int, where *parse.Expr) {
	src := srcs[i]
	sub := src.sub
	if where == nil || src.right() || sub.recursive() || sub.merged() && !c.binaryColumns(sub) || sub.limit != nil {
		return
	}
	for ; where.Op == parse.OpAnd; where = where.Left {
		c.pushDown(srcs, i, where.Right)
	}
	if !src.decides(where, srcs) {
		return
	}
	sub.pushed = true
	for lead := sub.first().cols; sub != nil; sub = sub.prior {
		e := where.Copy()
		unsetJoinExpr(e, -1, true)
		e = c.subst(e, substitution{cur: src.cur, newCur: src.cur, cols: sub.cols, lead: lead}, 0)
		if in, ok := e.Query.(*query); ok && e.Op == parse.OpIn {
			in.clonedIn = true
			where.Query.(*query).clonedIn = true
		}
		if sub.isAgg {
			sub.having = c.and(sub.having, e)
		} else {
			sub.where = c.and(sub.where, e)
		}
	}
}

// merged reports whether an operator of the compound SELECT q is another than
// UNION ALL.
func (q *query) merged() bool {
	for ; q.prior != nil; q = q.prior {
		if q.sel.Op != unionAll {
			return true
		}
	}
	return false
}

// binaryColumns reports whether no result column of q has another collation
// than BINARY.
func (c *compiler) binaryColumns(q *query) bool {
	for ; q != nil; q = q.prior {
		for _, rc := range q.cols {
			if !c.collSeq(rc.Expr).isBinary() {
				return false
			}
		}
	}
	return true
}

// tableConst is sqlite3ExprIsTableConstant: e reads no table but that of cursor
// cur, and calls no function whose value may change. A subquery that reads no
// outer table is constant (exprSelectWalkTableConstant).
func tableConst(e *parse.Expr, cur int) bool {
	return eachNode(e, false, func(e *parse.Expr) bool {
		switch e.Op {
		case parse.OpColumn, opAggColumn:
			return e.Fixed != nil || e.Cursor == cur
		case parse.OpFunction:
			return function.Constant(e.Text, len(e.List))
		case opIfNullRow:
			return false
		}
		q, ok := e.Query.(*query)
		return !ok || !q.correlated
	})
}

// disableUnused is disableUnusedSubqueryResultColumns: the results of the
// subquery of s that are not read become NULL. Their operands stay, for
// colsRead.
func (s *source) disableUnused() {
	sub := s.sub
	if s.subCorrelated || s.cte != nil || sub.merged() {
		return
	}
	for p := sub; p != nil; p = p.prior {
		if p.distinct || p.isAgg {
			return
		}
	}
	bit := func(col int) int { return min(col, bms-1) } // of colUsed
	used := map[int]bool{}
	for col := range s.colsRead {
		used[bit(col)] = true
	}
	for _, t := range sub.terms {
		if t.col > 0 {
			used[bit(t.col-1)] = true
		}
	}
	for p := sub; p != nil; p = p.prior {
		for i, rc := range p.cols {
			if !used[bit(i)] && rc.Expr.Op != parse.OpNull {
				rc.Expr.Op = parse.OpNull
				p.pushed = true
			}
		}
	}
}

// matchSubOrder is wherePathMatchSubqueryOB: it sets sat for the terms that
// the ORDER BY of the subquery satisfies, and returns whether the loop runs
// backwards. That of a recursive one does not order its rows.
func (s *source) matchSubOrder(terms []orderTerm, mode orderMode, sat []bool) (rev bool) {
	if s.sub.recursive() {
		return false
	}
	i := 0
	for i < len(sat) && sat[i] {
		i++
	}
	for j, o := range s.sub.terms {
		if i == len(terms) || o.col == 0 || !isTableColumn(terms[i].e, s.cur, o.col-1) {
			return rev
		}
		if mode&groupByMode == 0 {
			diff := terms[i].flags ^ o.flags
			back := diff&vdbe.OrderDesc != 0
			// A co-routine cannot run backwards.
			if diff&vdbe.OrderBigNull != 0 || back && s.co != nil || j > 0 && back != rev {
				return rev
			}
			rev = back
		}
		sat[i] = true
		i++
	}
	return rev
}

// resumeSub starts the loop over the rows of the co-routine co, which goes to
// brk after the last, and returns the address that gets the next row.
func (c *compiler) resumeSub(co *coroutine, brk int) int {
	c.emit(vdbe.Op{Opcode: vdbe.OpInitCoroutine, P1: co.yield, P3: co.start})
	return c.emit(vdbe.Op{Opcode: vdbe.OpYield, P1: co.yield, P2: brk})
}

// columnsToCopies is translateColumnToCopy for the code from address start on:
// the columns of the co-routine of src are in registers.
func (c *compiler) columnsToCopies(src *source, start int) {
	for i := start; i < c.addr(); i++ {
		if op := &c.ops[i]; op.Opcode == vdbe.OpColumn && op.P1 == src.cur {
			*op = vdbe.Op{Opcode: vdbe.OpCopy, P1: src.co.base + op.P2, P2: op.P3, P5: vdbe.CopyClrSubtype}
		}
	}
}

// readsTable is readsTable: the code so far reads t or an index of it.
func (c *compiler) readsTable(t *schema.Table) bool {
	return slices.ContainsFunc(c.ops, func(op vdbe.Op) bool {
		return op.Opcode == vdbe.OpOpenRead && (op.P2 == int(t.Root) ||
			slices.ContainsFunc(t.Indexes, func(ix *schema.Index) bool { return op.P2 == int(ix.Root) }))
	})
}
