package compile

import (
	"fmt"
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// SQLITE_NOTNULL: the P5 of the Eq that skips the rowid check when the
// rowid does not change (SQLITE_NULLEQ | SQLITE_JUMPIFNULL).
const cmpNotNull = 0x90

// Update compiles an UPDATE on a rowid table without triggers,
// following sqlite3Update (update.c 296) with
// sqlite3GenerateConstraintChecks and sqlite3CompleteInsertion:
//
//	one pass:  Init → Null → Noop → [WHERE loop opened with OpenWrite]
//	           → Rowid → [OpenWrite of the indexes] → IsNull → [new row]
//	           → [checks] → MakeRecord → [IdxDelete] → [IdxInsert]
//	           → Insert → [Next] → Halt → Transaction → [constants] → Goto 1
//	two pass:  Init → Null → OpenEphemeral → [WHERE loop opened with
//	           OpenRead] → Rowid → Insert(ephemeral) → Next → OpenWrite
//	           → Rewind(ephemeral) → Rowid → NotExists → [new rowid, new row,
//	           checks] → MakeRecord → NotExists → [IdxDelete] → Delete
//	           → [IdxInsert] → Insert → Next …
//
// A loop on an index whose entries change takes two passes too, both opened
// with OpenWrite. Only the indexes whose entries change are updated: those on
// a column that is set, or all when the rowid is.
func Update(u *parse.Update, sch *schema.Schema) (*vdbe.Program, error) {
	coll, sole := soleUnknownCollation(u)
	c := &compiler{okConstFactor: true, analyzed: sch.Analyzed(), writes: true, sch: sch}
	prog, err := c.updateStmt(u, sch)
	return c.settle(coll, sole, prog, err)
}

func (c *compiler) updateStmt(u *parse.Update, sch *schema.Schema) (*vdbe.Program, error) {
	initAddr := c.emit(vdbe.Op{Opcode: vdbe.OpInit})
	if err := c.writeCoroutines(u.Coroutines, u.Table.Name); err != nil {
		return nil, err
	}
	c.pushWith(u.With)

	var changes []string
	for _, it := range u.Set {
		changes = append(changes, it.Column)
	}
	t, err := writeTable(u.Table.Schema, u.Table.Name, sch, "UPDATE", changes)
	if err != nil {
		return nil, err
	}
	if t.Unsupported != nil {
		return nil, t.Unsupported
	}
	c.tab, c.tabName = t, t.Name
	if u.Table.Alias != "" {
		c.tabName = u.Table.Alias
	}
	nCol := len(t.Columns)
	// The table and its indexes; the cursors of subqueries follow.
	c.nTab = max(c.nTab, 1+len(t.Indexes))

	// Each SET expression is resolved, then its column looked up. The
	// name context is NC_UUpsert without NC_Where, as for the WHERE.
	xref := make([]int, nCol) // aXRef: the SET item of each column, or -1
	for i := range xref {
		xref[i] = -1
	}
	chngRowid := false
	var rowidExpr *parse.Expr
	for i, s := range u.Set {
		if s.Expr.Height > maxExprDepth {
			return nil, errTooDeep
		}
		if err := (&resolver{c: c}).resolve(s.Expr); err != nil {
			return nil, err
		}
		j := columnIndex(t, s.Column)
		switch {
		case j >= 0:
			// The last SET of a column wins.
			xref[j] = i
			if j == t.RowidAlias {
				chngRowid, rowidExpr = true, s.Expr
			}
		case isRowidName(s.Column):
			chngRowid, rowidExpr = true, s.Expr
		default:
			return nil, fmt.Errorf("no such column: %s", s.Column)
		}
	}
	// sqlite3Update: the SET expressions are not read in the loop.
	c.colsRead = nil
	where := u.Where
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
		if err := c.materializeView(t, where, sch, "UPDATE"); err != nil {
			return nil, err
		}
	}
	switch {
	case t.IsView:
		c.refuseAfterErrors(errViewTriggers("UPDATE"))
	case t.HasTriggers:
		return nil, fmt.Errorf("unsupported: UPDATE of a table with triggers")
	case t.HasCheck:
		return nil, fmt.Errorf("unsupported: UPDATE of a table with CHECK constraints")
	case t.Strict:
		return nil, fmt.Errorf("unsupported: UPDATE of a STRICT table")
	case t.Conflict:
		return nil, fmt.Errorf("unsupported: UPDATE of a table with ON CONFLICT clauses")
	default:
		if err := c.writeIndexes(t, where, "UPDATE of"); err != nil {
			c.refuseAfterErrors(err)
			noIndexes := *t
			noIndexes.Indexes = nil
			t = &noIndexes
		}
	}

	// Registers: the entries of the indexes that change (aRegIdx, 0 for one
	// that does not), the record (also the RowSet), the old rowid, the new one
	// when the rowid changes, then the new row.
	const cur = 0
	// The rowset, allocated even for a one-pass loop.
	iEph := c.nTab
	c.nTab++
	regIdx := make([]int, len(t.Indexes))
	for i, ix := range t.Indexes {
		// The rows of a partial index change with the columns of its WHERE.
		changes := chngRowid || slices.ContainsFunc(ix.Cols, func(col int) bool { return col >= 0 && xref[col] >= 0 })
		if ix.Where != nil {
			if cond, err := c.indexCondition(t, ix, cur); err == nil {
				eachColumn(cond, cur, false, func(col int) { changes = changes || xref[col] >= 0 })
			} else {
				changes = true // to be refused
			}
		}
		exprs, err := c.indexExprs(t, ix)
		changes = changes || err != nil // to be refused
		for _, x := range exprs {
			eachColumn(x, -1, false, func(col int) { changes = changes || xref[col] >= 0 })
		}
		if changes {
			regIdx[i] = c.allocIndexRegs(ix)
		}
	}
	regRowSet := c.newReg()
	regOldRowid := c.newReg()
	regNewRowid := regOldRowid
	if chngRowid {
		regNewRowid = c.newReg()
	}
	regNew := c.nMem + 1
	c.nMem += nCol

	labelBreak := c.newLabel()
	labelContinue := labelBreak
	c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: regRowSet, P3: regOldRowid})
	addrOpen := c.emit(vdbe.Op{Opcode: vdbe.OpOpenEphemeral, P1: iEph, P3: regRowSet})

	c.nColUsed = colUsed(&query{where: where}, cur)
	w := c.newWhere()
	if where != nil {
		w.split(where)
		if err := w.analyzeAll(); err != nil {
			return nil, err
		}
	}
	if c.err != nil {
		return nil, c.err
	}
	// WHERE_ONEPASS_DESIRED, with WHERE_ONEPASS_MULTIROW unless the rowid
	// changes or the WHERE has a subquery, which may read the table (not one
	// under a COLLATE: EP_Subquery stops there).
	desire := onePassMulti
	if chngRowid || where != nil && where.Has(parse.FlagSubquery) {
		desire = onePassSingle
	}
	wi := c.whereBegin(w, c.plan(w, planReq{desire: desire}), whereFlags{desire: desire}, nCol)
	if wi == nil {
		return nil, c.err
	}
	l, onePass := wi.inner(), wi.onePass
	if onePass != onePassSingle {
		c.multiWrite = true // sqlite3MultiWrite (update.c 769)
	}
	if onePass == onePassMulti && l.atIx >= 0 && regIdx[l.atIx] != 0 {
		// The loop is on an index whose entries change: the rows are
		// collected first, so as not to meet one again.
		onePass = onePassOff
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpRowid, P1: cur, P2: regOldRowid})
	regRec := regRowSet
	if onePass == onePassOff {
		regRec = c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpInsert, P1: iEph, P2: regRowSet, P3: regOldRowid})
	} else {
		// sqlite3VdbeChangeToNoop keeps the operands.
		c.ops[addrOpen].Opcode = vdbe.OpNoop
	}
	if onePass != onePassMulti {
		c.whereEnd(wi)
	}

	// sqlite3OpenTableAndIndices (the one-pass loop has the table open),
	// then the top of the update loop.
	addrTop := 0
	if onePass != onePassOff {
		if onePass == onePassMulti {
			labelContinue = c.newLabel()
			c.openIndexesOnce(t, cur, regIdx, l.atIx)
		} else {
			c.openIndexes(t, cur, regIdx, l.atIx)
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpIsNull, P1: regOldRowid, P2: labelBreak})
	} else {
		c.emit(vdbe.Op{Opcode: vdbe.OpOpenWrite, P1: cur, P2: int(t.Root), P4: nCol, Comment: t.Name})
		c.openIndexes(t, cur, regIdx, -1)
		c.emit(vdbe.Op{Opcode: vdbe.OpRewind, P1: iEph, P2: labelBreak})
		labelContinue = c.newLabel()
		addrTop = c.emit(vdbe.Op{Opcode: vdbe.OpRowid, P1: iEph, P2: regOldRowid})
		c.emit(vdbe.Op{Opcode: vdbe.OpNotExists, P1: cur, P2: labelContinue, P3: regOldRowid})
	}

	if chngRowid {
		c.code(rowidExpr, regNewRowid)
		c.emit(vdbe.Op{Opcode: vdbe.OpMustBeInt, P1: regNewRowid})
	}
	// The new row: NULL for the INTEGER PRIMARY KEY, the SET expression,
	// or the column as it is.
	finishSeek := wi.deferred
	for i := 0; i < nCol; i++ {
		k := regNew + i
		switch {
		case i == t.RowidAlias:
			c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: k})
		case xref[i] >= 0:
			c.code(u.Set[xref[i]].Expr, k)
		default:
			c.codeColumn(i, k)
			finishSeek = false // reading the column does it
		}
	}

	// sqlite3GenerateConstraintChecks: NOT NULL on the columns that change,
	// then the new rowid, the indexes and the record.
	for i, col := range t.Columns {
		if !col.NotNull || i == t.RowidAlias || xref[i] < 0 {
			continue
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpHaltIfNull, P1: vdbe.ErrConstraintNotNull, P2: 2, P3: regNew + i,
			P4: t.Name + "." + col.Name, P5: vdbe.ConstraintNotNull})
	}
	if chngRowid {
		ok := c.newLabel()
		c.emit(vdbe.Op{Opcode: vdbe.OpEq, P1: regNewRowid, P2: ok, P3: regOldRowid, P5: cmpNotNull})
		c.emit(vdbe.Op{Opcode: vdbe.OpNoop, Comment: "uniqueness check for ROWID"})
		c.emit(vdbe.Op{Opcode: vdbe.OpNotExists, P1: cur, P2: ok, P3: regNewRowid})
		msg, code := t.Name+".rowid", 2579 // SQLITE_CONSTRAINT_ROWID
		if t.RowidAlias >= 0 {
			msg, code = t.Name+"."+t.Columns[t.RowidAlias].Name, vdbe.ErrConstraintPK
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpHalt, P1: code, P2: 2, P4: msg, P5: vdbe.ConstraintUnique})
		c.resolveLabel(ok)
	}
	aff := c.prepareIndexes(t, cur, regIdx, regNewRowid, regNew, regOldRowid)
	c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: regNew, P2: nCol, P3: regRec, P4: aff})

	// The check moved the cursor: seek the old row again and delete it,
	// after its index entries.
	if chngRowid {
		c.emit(vdbe.Op{Opcode: vdbe.OpNotExists, P1: cur, P2: labelContinue, P3: regOldRowid})
	}
	c.deleteIndexes(t, cur, regIdx, -1)
	if finishSeek {
		c.emit(vdbe.Op{Opcode: vdbe.OpFinishSeek, P1: cur})
	}
	if chngRowid {
		c.emit(vdbe.Op{Opcode: vdbe.OpDelete, P1: cur})
	}
	// sqlite3CompleteInsertion.
	c.insertIndexes(t, cur, regIdx, true, 0)
	p5 := uint16(vdbe.FlagNChange | vdbe.FlagIsUpdate)
	if onePass == onePassMulti {
		p5 |= vdbe.FlagSavePosition
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpInsert, P1: cur, P2: regRec, P3: regNewRowid, P4: t.Name, P5: p5})

	switch onePass {
	case onePassSingle:
	case onePassMulti:
		c.resolveLabel(labelContinue)
		c.whereEnd(wi)
	default:
		c.resolveLabel(labelContinue)
		c.emit(vdbe.Op{Opcode: vdbe.OpNext, P1: iEph, P2: addrTop})
	}
	c.resolveLabel(labelBreak)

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
