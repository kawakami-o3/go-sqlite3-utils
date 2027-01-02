package compile

import (
	"fmt"
	"slices"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// This file has what INSERT, UPDATE and DELETE do to the indexes of a
// table. The cursor of index i of the table's list is that of the table
// plus 1 + i.

// writeIndexes tells whether a statement (as "UPDATE of") can keep the
// indexes of t in step. With statistics, whose costs plan does not know, it is
// refused too when sqlite3 could use an index to find the rows of its WHERE, one
// with a column that the WHERE mentions (maybe a skip-scan), a partial one or one on expressions.
func (c *compiler) writeIndexes(t *schema.Table, where *parse.Expr, verb string) error {
	mentioned := map[int]bool{}
	var walk func(e *parse.Expr)
	walk = func(e *parse.Expr) {
		if e == nil {
			return
		}
		if e.Op == parse.OpColumn {
			if e.ColIdx >= 0 {
				mentioned[e.ColIdx] = true
			} else {
				mentioned[t.RowidAlias] = true
			}
		}
		walk(e.Left)
		walk(e.Right)
		for _, x := range e.List {
			walk(x)
		}
	}
	if c.analyzed {
		walk(where)
	}
	for _, ix := range t.Indexes {
		_, err := c.indexExprs(t, ix)
		if ix.Opaque || err != nil && where != nil {
			return fmt.Errorf("unsupported: %s a table with an index on expressions or with a WHERE that is not supported", verb)
		}
		if c.analyzed && where != nil && (ix.Where != nil || ix.Exprs != nil) || slices.ContainsFunc(ix.Cols, func(i int) bool { return mentioned[i] }) {
			return fmt.Errorf("unsupported: %s table %s that could use one of its indexes", verb, t.Name)
		}
	}
	return nil
}

// allocIndexRegs allocates the registers of an index entry (an element of
// aRegIdx): one for the record, then one for each field.
func (c *compiler) allocIndexRegs(ix *schema.Index) int {
	reg := c.newReg()
	c.nMem += len(ix.Cols) + 1
	return reg
}

// openIndexes is the indexes' part of sqlite3OpenTableAndIndices, for
// those with registers in regs, or all when regs is nil. The WHERE loop has
// opened the one at place open of the list already (-1 for none).
func (c *compiler) openIndexes(t *schema.Table, cur int, regs []int, open int) {
	for i, ix := range t.Indexes {
		if i != open && (regs == nil || regs[i] != 0) {
			c.emit(vdbe.Op{Opcode: vdbe.OpOpenWrite, P1: cur + 1 + i, P2: int(ix.Root), P4: c.indexKeyInfo(ix)})
		}
	}
}

// openIndexesOnce opens the indexes inside a loop over the table.
func (c *compiler) openIndexesOnce(t *schema.Table, cur int, regs []int, open int) {
	once := c.emit(vdbe.Op{Opcode: vdbe.OpOnce})
	c.openIndexes(t, cur, regs, open)
	// sqlite3VdbeJumpHereOrPopInst.
	if c.addr() == once+1 {
		c.ops = c.ops[:once]
	} else {
		c.jumpHere(once)
	}
}

// indexKeyInfo is sqlite3KeyInfoOfIndex.
func (c *compiler) indexKeyInfo(ix *schema.Index) *vdbe.KeyInfo {
	ki := &vdbe.KeyInfo{}
	if c.err != nil {
		return ki
	}
	for i, name := range ix.Colls {
		coll, err := lookupCollation(name)
		if err != nil {
			c.fail(err)
		}
		if parse.EqualName(name, "BINARY") {
			coll = nil
		}
		flags := uint8(0)
		if ix.Desc[i] {
			flags = vdbe.OrderDesc
		}
		ki.Colls, ki.Flags = append(ki.Colls, coll), append(ki.Flags, flags)
	}
	ki.NKey = len(ki.Colls)
	// The rowid (nAllField).
	ki.Colls, ki.Flags = append(ki.Colls, nil), append(ki.Flags, 0)
	return ki
}

// indexKeyLen is how many fields identify an entry: those of the key, and
// the rowid unless the key alone does.
func indexKeyLen(ix *schema.Index) int {
	if ix.UniqNotNull {
		return len(ix.Cols)
	}
	return len(ix.Cols) + 1
}

// prepareIndexes is the part of sqlite3GenerateConstraintChecks for the
// indexes: it makes the entry of each with registers in regs, for the row
// whose rowid is in regRowid and columns in the registers after it, and
// checks those of unique indexes. For an UPDATE regOld is the register of
// the old rowid, otherwise 0. The result is the affinity the record of the
// table is still to be made with.
func (c *compiler) prepareIndexes(t *schema.Table, cur int, regs []int, regRowid, regData, regOld int) string {
	aff, done := tableAffinity(t), false
	for i, ix := range t.Indexes {
		reg := regs[i]
		if reg == 0 {
			continue
		}
		if !done && aff != "" {
			c.emit(vdbe.Op{Opcode: vdbe.OpAffinity, P1: regData, P2: len(aff), P4: aff})
		}
		done = true
		c.emit(vdbe.Op{Opcode: vdbe.OpNoop, Comment: "prep index"})
		ok := c.newLabel()
		if ix.Where != nil {
			// The record stays NULL for a row that is not in the index.
			c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: reg})
			c.indexWhere(t, ix, -1, regRowid, ok)
		}
		for k, col := range ix.Cols {
			if col == schema.ExprCol {
				c.indexField(t, ix, k, -1, regRowid, reg+1+k)
			} else if col == t.RowidAlias {
				c.emit(vdbe.Op{Opcode: vdbe.OpIntCopy, P1: regRowid, P2: reg + 1 + k})
			} else {
				c.emit(vdbe.Op{Opcode: vdbe.OpSCopy, P1: regData + col, P2: reg + 1 + k})
			}
		}
		nKey := len(ix.Cols)
		c.emit(vdbe.Op{Opcode: vdbe.OpIntCopy, P1: regRowid, P2: reg + 1 + nKey})
		c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: reg + 1, P2: nKey + 1, P3: reg})
		if !ix.Unique {
			c.resolveLabel(ok)
			continue
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpNoConflict, P1: cur + 1 + i, P2: ok, P3: reg + 1, P4: nKey})
		if regOld != 0 {
			// The entry of the row itself is no conflict.
			r := c.newReg()
			c.emit(vdbe.Op{Opcode: vdbe.OpIdxRowid, P1: cur + 1 + i, P2: r})
			c.emit(vdbe.Op{Opcode: vdbe.OpEq, P1: r, P2: ok, P3: regOld, P5: cmpNotNull})
		}
		c.uniqueConstraint(t, ix)
		c.resolveLabel(ok)
	}
	if done {
		return ""
	}
	return aff
}

// indexWhere codes the WHERE of the partial index ix on t: a jump to dest if it
// is false or NULL for the row of the cursor cur, or for that in the registers
// from regRow on, its rowid first, if regRow is not 0.
func (c *compiler) indexWhere(t *schema.Table, ix *schema.Index, cur, regRow, dest int) {
	c.codeSelf(t, ix.Where, cur, regRow, func(e *parse.Expr) { c.ifFalse(e, dest, vdbe.JumpIfNull) })
}

// indexField codes the expression that is field k of the index ix on t to the
// register target, for the row that cur and regRow tell as for indexWhere.
func (c *compiler) indexField(t *schema.Table, ix *schema.Index, k, cur, regRow, target int) {
	c.codeSelf(t, ix.Exprs[k], cur, regRow, func(e *parse.Expr) { c.code(e, target) })
}

// codeSelf calls code with the expression e of the definition of an index on t.
func (c *compiler) codeSelf(t *schema.Table, e *parse.Expr, cur, regRow int, code func(*parse.Expr)) {
	e, err := c.indexExpr(t, e, cur)
	if err != nil {
		if strings.HasPrefix(err.Error(), "unsupported:") {
			c.refuseAfterErrors(err)
		} else {
			c.fail(err)
		}
		return
	}
	c.selfRef, c.regRow = true, regRow
	code(e)
	c.selfRef, c.regRow = false, 0
}

// uniqueConstraint is sqlite3UniqueConstraint.
func (c *compiler) uniqueConstraint(t *schema.Table, ix *schema.Index) {
	var names []string
	if ix.Exprs != nil {
		names = []string{"index '" + strings.ReplaceAll(ix.Name, "'", "''") + "'"}
	} else {
		for _, col := range ix.Cols {
			names = append(names, t.Name+"."+t.Columns[col].Name)
		}
	}
	code := vdbe.ErrConstraintUnique
	if ix.PrimaryKey {
		code = vdbe.ErrConstraintPK
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpHalt, P1: code, P2: 2, P4: strings.Join(names, ", "), P5: vdbe.ConstraintUnique})
}

// insertIndexes is the indexes' part of sqlite3CompleteInsertion. An UPDATE leaves
// an entry as it is if its record is NULL (see deleteIndexes).
func (c *compiler) insertIndexes(t *schema.Table, cur int, regs []int, update bool, p5 uint16) {
	for i, ix := range t.Indexes {
		if regs[i] != 0 {
			if ix.Where != nil || update && ix.Exprs != nil {
				c.emit(vdbe.Op{Opcode: vdbe.OpIsNull, P1: regs[i], P2: c.addr() + 2})
			}
			c.emit(vdbe.Op{Opcode: vdbe.OpIdxInsert, P1: cur + 1 + i, P2: regs[i], P3: regs[i] + 1, P4: indexKeyLen(ix), P5: p5})
		}
	}
}

// tempRange follows which registers sqlite3 keeps to use again
// (sqlite3GetTempRange and sqlite3ReleaseTempRange), by numbers of its own: the
// code here takes new ones, but what is in them already depends on it. Only the
// arguments of functions and the keys of deleteIndexes are followed.
type tempRange struct{ last, free, n int }

// get returns the first of n registers, 0 for a single one, which is always the
// same.
func (r *tempRange) get(n int) int {
	at := r.free
	switch {
	case n == 1:
		return 0
	case n <= r.n:
		r.free, r.n = r.free+n, r.n-n
	default:
		at, r.last = r.last+1, r.last+n
	}
	return at
}

func (r *tempRange) release(at, n int) {
	if n > 1 && n > r.n {
		r.free, r.n = at, n
	}
}

// deleteIndexes is sqlite3GenerateRowIndexDelete: it deletes the entries
// of the row the table's cursor is on, from the indexes with registers in
// regs, or from all when regs is nil, but not from the one at place noSeek of
// the list, whose cursor is on the entry already (-1 for none).
//
// A column that the index before has at the same place is not read again
// when the key goes to the same registers in sqlite3 (see tempRange).
//
// The record in regs of an index on expressions becomes NULL if it is the entry
// already.
func (c *compiler) deleteIndexes(t *schema.Table, cur int, regs []int, noSeek int) {
	var prior *schema.Index
	var at, reg int
	for i, ix := range t.Indexes {
		if regs != nil && regs[i] == 0 || i == noSeek {
			continue
		}
		nCol := indexKeyLen(ix)
		skip := c.newLabel()
		if ix.Where != nil {
			c.indexWhere(t, ix, cur, 0, skip)
		}
		was := at
		at = c.temps.get(nCol)
		c.temps.release(at, nCol)
		if prior == nil || at != was {
			reg = c.nMem + 1
			c.nMem += nCol
			prior = nil
		}
		if ix.Where != nil || prior != nil && prior.Where != nil {
			prior = nil
		}
		// column is the table column of field k, -1 for the rowid.
		column := func(ix *schema.Index, k int) int {
			if k == len(ix.Cols) {
				return -1
			}
			return ix.Cols[k]
		}
		for k := 0; k < nCol; k++ {
			col := column(ix, k)
			if col == schema.ExprCol {
				c.indexField(t, ix, k, cur, 0, reg+k)
				continue
			}
			if prior != nil && k <= len(prior.Cols) && column(prior, k) == col {
				continue
			}
			if col == t.RowidAlias {
				col = -1
			}
			c.codeColumn(col, reg+k)
			// The value goes to an index as the table has it, a REAL
			// maybe as an integer.
			if last := &c.ops[len(c.ops)-1]; last.Opcode == vdbe.OpRealAffinity {
				*last = vdbe.Op{Opcode: vdbe.OpNoop}
			}
		}
		del := vdbe.Op{Opcode: vdbe.OpIdxDelete, P1: cur + 1 + i, P2: reg, P5: uint16(nCol)}
		if ix.Exprs != nil {
			var fields []int
			for k, col := range ix.Cols {
				if col == schema.ExprCol {
					fields = append(fields, k)
				}
			}
			del.P4 = fields
			if regs != nil {
				del.P3 = regs[i]
			}
		}
		c.emit(del)
		c.resolveLabel(skip)
		prior = ix
	}
}
