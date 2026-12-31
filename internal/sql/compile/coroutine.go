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

// outerCol is added to the ColIdx of a column of an outer query. Such a column
// comes in a term pushed down, with a constant for its value (Fixed).
const outerCol = 1 << 16

// setColumnTypes is sqlite3SubqueryColumnTypes: the columns of q.tab have the
// affinities and collations of the results of q.sub. The error of an unknown
// collation is for lookupTypes to make, after all names are resolved.
func (c *compiler) setColumnTypes(q *query) {
	for i := range min(len(q.tab.Columns), len(q.sub.cols)) {
		e, col := q.sub.cols[i].Expr, &q.tab.Columns[i]
		col.Affinity = schema.NoAffinity
		for _, a := range []schema.Affinity{schema.Blob, schema.Text, schema.Numeric, schema.Integer, schema.Real} {
			if affinity(e) == colAffinity(a) {
				col.Affinity = a
			}
		}
		col.Collate = c.collSeq(e).name
	}
	for _, rc := range q.cols {
		if rc.Expr.Op == parse.OpColumn {
			c.bindColumn(rc.Expr, rc.Expr.ColIdx) // made from *
		}
	}
}

// lookupTypes is sqlite3SelectAddTypeInfo, for its errors: those of
// sqlite3SubqueryColumnTypes for the FROM subqueries of q and of the queries
// in it, the innermost first.
func (c *compiler) lookupTypes(q *query) {
	q.sel.EachExpr(func(e *parse.Expr) {
		e.EachSubquery(func(e *parse.Expr) { c.lookupTypes(e.Query.(*query)) })
	})
	if q.sub == nil {
		return
	}
	c.lookupTypes(q.sub)
	for _, rc := range q.sub.cols {
		c.collSeq(rc.Expr)
	}
}

// codeSub codes q.sub as a co-routine (tag-select-0400). An error in it is
// left in c.err: sqlite3 goes on with q, where another may replace it.
func (c *compiler) codeSub(q *query) error {
	c.pushDown(q.sub, q.where)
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

// pushDown is pushDownWhereTerms: the terms of where, the WHERE of the query
// around sub, are tested in sub too.
func (c *compiler) pushDown(sub *query, where *parse.Expr) {
	if where == nil || sub.limit != nil {
		return
	}
	for ; where.Op == parse.OpAnd; where = where.Left {
		c.pushDown(sub, where.Right)
	}
	if !tableConst(where) {
		return
	}
	e := c.subst(where.Copy(), sub.cols)
	if sub.isAgg {
		sub.having = c.and(sub.having, e)
	} else {
		sub.where = c.and(sub.where, e)
	}
}

// tableConst is sqlite3ExprIsTableConstant for the only table: e calls no
// function whose value may change. A subquery that reads no outer table is
// constant (exprSelectWalkTableConstant).
func tableConst(e *parse.Expr) bool {
	return e == nil || (e.Op != parse.OpFunction || function.Constant(e.Text, len(e.List))) &&
		tableConst(e.Left) && tableConst(e.Right) &&
		!slices.ContainsFunc(e.List, func(x *parse.Expr) bool { return !tableConst(x) })
}

// disableUnused is disableUnusedSubqueryResultColumns: the results of q.sub
// that q does not read become NULL. Their operands stay, for colsRead.
func (q *query) disableUnused() {
	sub := q.sub
	if sub.distinct || sub.isAgg {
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
		if t.e.Op != parse.OpColumn || t.e.ColIdx != s.col-1 || mode&groupByMode == 0 && t.flags != s.flags {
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
