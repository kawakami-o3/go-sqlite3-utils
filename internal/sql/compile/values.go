package compile

import (
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// rowSource is a co-routine with rows of VALUES, and the query of its first
// row.
type rowSource struct {
	q  *query
	co *coroutine
}

// codeCoroutines codes the co-routines of a statement, which come before the
// rest of it, as the parser of sqlite3 does in sqlite3MultiValues.
func (c *compiler) codeCoroutines(refs []*parse.TableRef) error {
	for _, ref := range refs {
		co := &coroutine{yield: c.newReg(), start: c.addr() + 1, nRow: 200}
		c.emit(vdbe.Op{Opcode: vdbe.OpInitCoroutine, P1: co.yield, P3: co.start})
		first := ref.Sub
		// Two registers before the row are for an INSERT to use.
		co.base = c.nMem + 3
		c.nMem += 2 + len(first.Columns)
		var row []*parse.Expr
		for _, rc := range first.Columns {
			row = append(row, rc.Expr)
		}
		if err := c.codeValues(row, co, true); err != nil {
			return err
		}
		for _, row := range ref.Rows {
			if err := c.codeValues(row, co, false); err != nil {
				return err
			}
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpEndCoroutine, P1: co.yield})
		c.jumpHere(co.start - 1)
		if c.rows == nil {
			c.rows = map[*parse.Select]rowSource{}
		}
		q := &query{sel: first, id: first.ID, scope: scope{source: source{cur: -1, colsRead: map[int]bool{}}}, cols: first.Columns, resolved: true}
		c.rows[first] = rowSource{q, co}
	}
	return nil
}

// writeCoroutines is codeCoroutines for an UPDATE or DELETE of table name, whose
// cursors are the first ones.
func (c *compiler) writeCoroutines(refs []*parse.TableRef, name string) error {
	if t, ok := c.sch.Table(name); ok {
		c.nTab = 1 + len(t.Indexes)
	}
	return c.codeCoroutines(refs)
}

// codeValues codes a row of the co-routine co. The first one goes through
// selectInnerLoop (SQLITE_ECEL_DUP: Copy), the others, which sqlite3 does not
// resolve, through sqlite3ExprCodeExprList (SCopy).
func (c *compiler) codeValues(row []*parse.Expr, co *coroutine, first bool) error {
	r := &resolver{c: c, laterRow: !first}
	for i, e := range row {
		if err := r.resolve(e); err != nil {
			return err
		}
		switch in := c.codeTarget(e, co.base+i); {
		case in == co.base+i:
		case first:
			c.copyMerged(in, co.base+i)
		default:
			c.emit(vdbe.Op{Opcode: vdbe.OpSCopy, P1: in, P2: co.base + i})
		}
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpYield, P1: co.yield})
	return c.err
}

// CodeRow is the parse.RowCoder.
func CodeRow(row []*parse.Expr, first bool) error {
	c := &compiler{okConstFactor: true}
	copied := make([]*parse.Expr, len(row))
	for i, e := range row {
		copied[i] = e.Copy()
	}
	err := c.codeValues(copied, &coroutine{base: 1}, first)
	if err != nil && strings.HasPrefix(err.Error(), "unsupported:") {
		return nil // found again when the statement is compiled
	}
	return err
}

// codeMultiValue is multiSelectValues: the rows of a VALUES that is a UNION
// ALL. An outer LIMIT, that of a subquery that needs one row, leaves the first.
// As in sqlite3, an error stays in c.err and coding goes on.
func (c *compiler) codeMultiValue(q *query, d *selDest) error {
	if c.err != nil {
		return c.err // as sqlite3Select
	}
	var rows []*query
	for p := q; p != nil; p = p.prior {
		rows = append(rows, p)
	}
	for i := len(rows) - 1; i >= 0; i-- {
		c.enter(rows[i])
		c.query = rows[i]
		c.innerLoop(&selOut{cols: rows[i].cols, dest: d}, 0, 0)
		if q.limit != nil {
			break
		}
		rows[i].nRow = len(rows)
	}
	return nil
}
