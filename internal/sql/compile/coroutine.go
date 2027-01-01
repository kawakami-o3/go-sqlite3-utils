package compile

import (
	"slices"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/function"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// A view or subquery in FROM that is not flattened is a co-routine: its code
// comes first and yields a row at a time, which the loop of the outer query
// reads from registers.
//
// sqlite3 also passes the estimated number of rows (nSelectRow) to the plan
// of the outer query. Without joins that plan is a scan whatever it costs.

// coroutine is a subquery coded as one: the register with its return address,
// its first instruction, the first register of a row, and the estimated rows.
type coroutine struct{ yield, start, base, nRow int }

// setColumnTypes is sqlite3SubqueryColumnTypes: the columns of tab get the
// affinities and collations of cols, the results of its SELECT.
func (c *compiler) setColumnTypes(tab *schema.Table, cols []parse.ResultColumn) {
	for i := range min(len(tab.Columns), len(cols)) {
		col, aff := &tab.Columns[i], affinity(cols[i].Expr)
		for _, a := range []schema.Affinity{schema.Blob, schema.Text, schema.Numeric, schema.Integer, schema.Real} {
			if aff == colAffinity(a) {
				col.Affinity = a
			}
		}
		col.Collate = c.collSeq(cols[i].Expr).name
	}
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
	if q.sub == nil {
		return
	}
	c.addTypes(q.sub)
	if q.tab.Name == "" {
		c.setColumnTypes(q.tab, q.sub.first().cols)
	}
}

// codeSub codes q.sub as a co-routine (tag-select-0400). An error in it is
// left in c.err: sqlite3 goes on with q, where another may replace it.
func (c *compiler) codeSub(q *query) error {
	c.pushDown(q, q.where)
	q.disableUnused()
	co := &coroutine{yield: c.newReg(), start: c.addr() + 1}
	c.emit(vdbe.Op{Opcode: vdbe.OpInitCoroutine, P1: co.yield, P3: co.start})
	d := &selDest{kind: destCoroutine, parm: co.yield}
	if err := c.codeQuery(q.sub, d); err != nil {
		if strings.HasPrefix(err.Error(), "unsupported:") {
			return err
		}
		c.fail(err)
	}
	co.base = d.base
	c.emit(vdbe.Op{Opcode: vdbe.OpEndCoroutine, P1: co.yield})
	c.jumpHere(co.start - 1)
	co.nRow = q.sub.nRow
	q.co = co
	c.enter(q)
	return nil
}

// pushDown is pushDownWhereTerms: the terms of where, the WHERE of q, are
// tested in q.sub too.
func (c *compiler) pushDown(q *query, where *parse.Expr) {
	sub := q.sub
	if where == nil || sub.limit != nil {
		return
	}
	for ; where.Op == parse.OpAnd; where = where.Left {
		c.pushDown(q, where.Right)
	}
	if !tableConst(where, q.cur) {
		return
	}
	e := c.subst(where.Copy(), q.cur, sub.cols, 0)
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
		}
		q, ok := e.Query.(*query)
		return !ok || !q.correlated
	})
}

// disableUnused is disableUnusedSubqueryResultColumns: the results of q.sub
// that q does not read become NULL. Their operands stay, for colsRead.
func (q *query) disableUnused() {
	sub := q.sub
	if q.subCorrelated || sub.distinct || sub.isAgg {
		return
	}
	bit := func(col int) int { return min(col, bms-1) } // of colUsed
	used := map[int]bool{}
	for col := range q.colsRead {
		used[bit(col)] = true
	}
	for _, t := range sub.terms {
		if t.col > 0 {
			used[bit(t.col-1)] = true
		}
	}
	for i, rc := range sub.cols {
		if !used[bit(i)] {
			rc.Expr.Op = parse.OpNull
		}
	}
}

// matchSubOrder is wherePathMatchSubqueryOB: it sets sat for the terms that
// the ORDER BY of the subquery satisfies.
func (p *planner) matchSubOrder(terms []orderTerm, mode orderMode, sat []bool) {
	i := 0
	for i < len(sat) && sat[i] {
		i++
	}
	for _, s := range p.c.query.sub.terms {
		if i == len(terms) {
			return
		}
		// A co-routine cannot run backwards.
		t := terms[i]
		if !isTableColumn(t.e, p.c.cur, s.col-1) || mode&groupByMode == 0 && t.flags != s.flags {
			return
		}
		sat[i] = true
		i++
	}
}

// resumeSub starts the loop over the rows of the co-routine c.co, which goes to
// brk after the last, and returns the address that gets the next row.
func (c *compiler) resumeSub(brk int) int {
	c.emit(vdbe.Op{Opcode: vdbe.OpInitCoroutine, P1: c.co.yield, P3: c.co.start})
	return c.emit(vdbe.Op{Opcode: vdbe.OpYield, P1: c.co.yield, P2: brk})
}

// columnsToCopies is translateColumnToCopy for the code from address start on:
// the columns of the co-routine c.co are in registers.
func (c *compiler) columnsToCopies(start int) {
	for i := start; i < c.addr(); i++ {
		if op := &c.ops[i]; op.Opcode == vdbe.OpColumn && op.P1 == c.cur {
			*op = vdbe.Op{Opcode: vdbe.OpCopy, P1: c.co.base + op.P2, P2: op.P3}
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
