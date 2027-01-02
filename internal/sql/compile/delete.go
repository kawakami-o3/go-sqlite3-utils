package compile

import (
	"fmt"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// Delete compiles a DELETE on a rowid table without triggers,
// following sqlite3DeleteFrom (133514) and sqlite3GenerateRowDelete
// (133971):
//
//	Init → Clear, one for each index (no WHERE)
//	Init → Null → [WHERE loop opened with OpenWrite, one-pass]
//	→ [FinishSeek] → Rowid → [Once → OpenWrite of the indexes]
//	→ [key, IdxDelete] → Delete → [Delete] → [Next] → Halt → Transaction
//	→ [constants] → Goto 1
//	Init → Null → [WHERE loop] → Rowid → RowSetAdd → [Next] → OpenWrite
//	→ RowSetRead → NotExists → [key, IdxDelete] → Delete → Goto → Halt …
//
// The last is for a WHERE with a subquery, which may read the table: the
// rowids are collected first, unless the loop is for one row.
//
// A loop on an index deletes that entry last, through the loop's cursor.
func Delete(d *parse.Delete, sch *schema.Schema) (*vdbe.Program, error) {
	coll, sole := soleUnknownCollation(d)
	c := &compiler{okConstFactor: true, analyzed: sch.Analyzed(), writes: true, sch: sch}
	prog, err := c.deleteStmt(d, sch)
	return c.settle(coll, sole, prog, err)
}

func (c *compiler) deleteStmt(d *parse.Delete, sch *schema.Schema) (*vdbe.Program, error) {
	initAddr := c.emit(vdbe.Op{Opcode: vdbe.OpInit})
	if err := c.writeCoroutines(d.Coroutines, d.Table.Name); err != nil {
		return nil, err
	}
	c.pushWith(d.With)

	t, err := writeTable(d.Table.Schema, d.Table.Name, sch, "DELETE from", nil)
	if err != nil {
		return nil, err
	}
	if t.Unsupported != nil {
		return nil, t.Unsupported
	}
	c.tab, c.tabName = t, t.Name
	c.nTab = max(c.nTab, 1+len(t.Indexes)) // the table is cursor 0
	if d.Table.Alias != "" {
		c.tabName = d.Table.Alias
	}
	// sqlite3ResolveExprNames without NC_Where: IS NULL on a NOT NULL
	// column is not folded, and there are no result columns to name.
	where := d.Where
	if where != nil {
		if where.Height > maxExprDepth {
			return nil, errTooDeep
		}
		if t.IsView {
			// Resolved by materializeView, after the view's own SELECT.
		} else if err := (&resolver{c: c}).resolve(where); err != nil {
			return nil, err
		}
	}
	if t.IsView {
		if err := c.materializeView(t, where, sch, "DELETE from"); err != nil {
			return nil, err
		}
	}
	switch {
	case t.IsView:
		c.refuseAfterErrors(errViewTriggers("DELETE from"))
	case t.HasTriggers:
		return nil, fmt.Errorf("unsupported: DELETE from a table with triggers")
	case where != nil:
		if err := c.writeIndexes(t, where, "DELETE from"); err != nil {
			c.refuseAfterErrors(err)
			noIndexes := *t
			noIndexes.Indexes = nil
			t = &noIndexes
		}
	}

	if where == nil {
		// The truncate optimization.
		c.emit(vdbe.Op{Opcode: vdbe.OpClear, P1: int(t.Root), P3: -1, P4: t.Name})
		for _, ix := range t.Indexes {
			c.emit(vdbe.Op{Opcode: vdbe.OpClear, P1: int(ix.Root)})
		}
	} else {
		iRowSet := c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: iRowSet})
		// WHERE_ONEPASS_DESIRED | WHERE_DUPLICATES_OK, and without a
		// subquery WHERE_ONEPASS_MULTIROW: the loop opens the table for
		// writing. Constants are not propagated (that is select.c's).
		desire := onePassMulti
		if where.HasSubquery() {
			desire = onePassSingle
		}
		c.nColUsed = colUsed(&query{where: where}, c.cur)
		w := c.newWhere()
		w.split(where)
		if err := w.analyzeAll(); err != nil {
			return nil, err
		}
		if c.err != nil {
			return nil, c.err
		}
		wi := c.whereBegin(w, c.plan(w, planReq{desire: desire}), whereFlags{desire: desire, dupOK: true}, len(t.Columns))
		if wi == nil {
			return nil, c.err
		}
		l, cur := wi.inner(), c.cur
		if wi.onePass != onePassSingle {
			c.multiWrite = true // sqlite3MultiWrite (delete.c 532)
		}
		if wi.deferred {
			c.emit(vdbe.Op{Opcode: vdbe.OpFinishSeek, P1: cur})
		}
		iKey := c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpRowid, P1: cur, P2: iKey})
		loop, next := 0, 0
		switch wi.onePass {
		case onePassMulti:
			c.openIndexesOnce(t, cur, nil, l.atIx)
		case onePassSingle:
			c.openIndexes(t, cur, nil, l.atIx)
		default:
			c.emit(vdbe.Op{Opcode: vdbe.OpRowSetAdd, P1: iRowSet, P2: iKey})
			c.whereEnd(wi)
			c.emit(vdbe.Op{Opcode: vdbe.OpOpenWrite, P1: cur, P2: int(t.Root), P4: len(t.Columns), Comment: t.Name})
			c.openIndexes(t, cur, nil, -1)
			loop = c.emit(vdbe.Op{Opcode: vdbe.OpRowSetRead, P1: iRowSet, P3: iKey})
			next = c.newLabel()
			c.emit(vdbe.Op{Opcode: vdbe.OpNotExists, P1: cur, P2: next, P3: iKey})
		}
		c.deleteIndexes(t, cur, nil, l.atIx)
		last := c.emit(vdbe.Op{Opcode: vdbe.OpDelete, P1: cur, P2: vdbe.FlagNChange, P4: t.Name})
		if l.atIx >= 0 {
			last = c.emit(vdbe.Op{Opcode: vdbe.OpDelete, P1: l.idxCur})
		}
		if wi.onePass == onePassMulti {
			// The cursor of the loop goes on from the row deleted.
			c.ops[last].P5 = vdbe.FlagSavePosition
		}
		if wi.onePass != onePassOff {
			c.whereEnd(wi)
		} else {
			c.resolveLabel(next)
			c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: loop})
			c.jumpHere(loop)
		}
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpHalt})
	c.ops[initAddr].P2 = c.addr()
	c.emit(vdbe.Op{Opcode: vdbe.OpTransaction, P2: 1, P3: int(sch.Cookie), P4: 0, P5: 1})
	if err := c.finishCoding(initAddr); err != nil {
		return nil, err
	}
	prog := c.program(c.nTab)
	prog.CountChanges = true
	return prog, nil
}
