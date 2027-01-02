package compile

import (
	"fmt"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// affinityChar is the SQLITE_AFF_* letter of a column affinity.
var affinityChar = map[schema.Affinity]byte{
	schema.Blob: 'A', schema.Text: 'B', schema.Numeric: 'C', schema.Integer: 'D', schema.Real: 'E',
}

// Insert compiles an INSERT, following sqlite3Insert,
// sqlite3GenerateConstraintChecks and sqlite3CompleteInsertion for a table
// with no triggers, CHECK constraints or AUTOINCREMENT.
func Insert(ins *parse.Insert, sch *schema.Schema) (*vdbe.Program, error) {
	coll, sole := soleUnknownCollation(ins)
	c := &compiler{okConstFactor: true, analyzed: sch.Analyzed(), writes: true, sch: sch}
	prog, err := c.insertStmt(ins, sch)
	return c.settle(coll, sole, prog, err)
}

func (c *compiler) insertStmt(ins *parse.Insert, sch *schema.Schema) (*vdbe.Program, error) {
	initAddr := c.emit(vdbe.Op{Opcode: vdbe.OpInit})
	if err := c.codeCoroutines(ins.Coroutines); err != nil {
		return nil, err
	}
	c.pushWith(ins.With)
	// sqlite3BeginWriteOperation(pParse, pSelect || pTrigger, iDb).
	c.multiWrite = ins.Select != nil

	t, err := writeTable(ins.Schema, ins.Table, sch, "INSERT into", nil)
	if err != nil {
		return nil, err
	}
	tabName := ins.Table
	if ins.Schema != "" {
		tabName = ins.Schema + "." + ins.Table
	}
	if sel := ins.Select; sel != nil && ins.With == nil && ins.Columns == nil && xferCandidate(sel, sch, t) {
		return nil, fmt.Errorf("unsupported: INSERT INTO ... SELECT * (the transfer optimization)")
	}
	nCol := len(t.Columns)
	regRowid := c.nMem + 1
	c.nMem += nCol + 1
	regData := regRowid + 1

	// The column list.
	ipkColumn := -1
	inOrder := true
	var colMap []int // per table column: 1 + its index in the list, or 0
	if ins.Columns != nil {
		colMap = make([]int, nCol)
		for i, name := range ins.Columns {
			j := columnIndex(t, name)
			if j >= 0 {
				if colMap[j] == 0 {
					colMap[j] = i + 1
				}
				if i != j {
					inOrder = false
				}
				if j == t.RowidAlias {
					ipkColumn = i
				}
				continue
			}
			if isRowidName(name) {
				ipkColumn = i
				inOrder = false
				continue
			}
			return nil, fmt.Errorf("table %s has no column named %s", tabName, name)
		}
	}
	// A table this package cannot read (generated columns, WITHOUT ROWID),
	// past the column names: sqlite3 counts values differently for it.
	if t.Unsupported != nil {
		return nil, t.Unsupported
	}

	// The source of the data.
	var nColumn, regFromSelect, yield int
	var list []*parse.Expr
	cur := 0
	switch {
	case ins.Select != nil && ins.Select.Prior == nil && len(ins.Select.From) == 1 && ins.Select.From[0].Coroutine:
		// The rows come from the co-routine of a VALUES.
		rows := c.rows[ins.Select.From[0].Sub]
		yield, regFromSelect = rows.co.yield, rows.co.base
		cur = c.nTab
		nColumn = len(rows.q.cols)
		if inOrder && nColumn == nCol {
			regData = regFromSelect
			regRowid = regData - 1
		}
	case ins.Select != nil:
		yield = c.newReg()
		addrTop := c.addr() + 1
		c.emit(vdbe.Op{Opcode: vdbe.OpInitCoroutine, P1: yield, P3: addrTop})
		dest := &selDest{kind: destCoroutine, parm: yield}
		if inOrder {
			dest.base = regData
		}
		names, err := c.selectBody(ins.Select, sch, dest)
		if err != nil {
			return nil, err
		}
		regFromSelect = dest.base
		c.emit(vdbe.Op{Opcode: vdbe.OpEndCoroutine, P1: yield})
		c.jumpHere(addrTop - 1)
		nColumn = len(names)
		// The table opens on the cursor after those of the SELECT (its
		// table, sorter and pseudo cursor).
		cur = c.nTab
	case ins.Values != nil:
		list = ins.Values
		nColumn = len(list)
		res := &resolver{c: c}
		for _, e := range list {
			if e.Height > maxExprDepth {
				return nil, errTooDeep
			}
			if err := res.resolve(e); err != nil {
				return nil, err
			}
		}
		// The table opens on the cursor after those of the subqueries.
		cur = c.nTab
	}
	// useTempTable: a SELECT that reads the table runs to its end first, its
	// rows kept in the ephemeral table of srcTab.
	srcTab := -1
	if ins.Select != nil && c.readsTable(t) {
		srcTab = cur
		cur++
		regRec, regTempRowid := c.newReg(), c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpOpenEphemeral, P1: srcTab, P2: nColumn})
		addrL := c.emit(vdbe.Op{Opcode: vdbe.OpYield, P1: yield})
		c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: regFromSelect, P2: nColumn, P3: regRec})
		c.emit(vdbe.Op{Opcode: vdbe.OpNewRowid, P1: srcTab, P2: regTempRowid})
		c.emit(vdbe.Op{Opcode: vdbe.OpInsert, P1: srcTab, P2: regRec, P3: regTempRowid})
		c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: addrL})
		c.jumpHere(addrL)
	}
	if ins.Columns == nil && nColumn > 0 {
		ipkColumn = t.RowidAlias
		if nColumn != nCol {
			return nil, fmt.Errorf("table %s has %d columns but %d values were supplied", tabName, nCol, nColumn)
		}
	}
	if ins.Columns != nil && nColumn != len(ins.Columns) {
		return nil, fmt.Errorf("%d values for %d columns", nColumn, len(ins.Columns))
	}

	// What this package does not support yet, past the errors sqlite3
	// reports first.
	if t.IsView {
		c.refuseAfterErrors(errViewTriggers("INSERT into"))
	} else if err := insertUnsupported(t, ins, colMap, nColumn); err != nil {
		return nil, err
	} else if err := c.writeIndexes(t, nil, "INSERT into"); err != nil {
		// Coding goes on, without the indexes, for the errors sqlite3
		// reports (settle).
		c.refuseAfterErrors(err)
		noIndexes := *t
		noIndexes.Indexes = nil
		t = &noIndexes
	}

	// sqlite3OpenTableAndIndices.
	c.emit(vdbe.Op{Opcode: vdbe.OpOpenWrite, P1: cur, P2: int(t.Root), P4: nCol, Comment: t.Name})
	c.openIndexes(t, cur, nil, -1)
	c.nTab = cur + 1 + len(t.Indexes) // the values of one row are coded after the open
	regIdx := make([]int, len(t.Indexes))
	for i, ix := range t.Indexes {
		regIdx[i] = c.allocIndexRegs(ix)
	}
	regRec := c.newReg()

	addrInsTop, addrCont := 0, 0
	if srcTab >= 0 {
		addrInsTop = c.emit(vdbe.Op{Opcode: vdbe.OpRewind, P1: srcTab})
		addrCont = c.addr()
	} else if yield != 0 {
		addrCont = c.emit(vdbe.Op{Opcode: vdbe.OpYield, P1: yield})
		if ipkColumn >= 0 {
			c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: regFromSelect + ipkColumn, P2: regRowid})
		}
	}
	for i := 0; i < nCol; i++ {
		reg := regData + i
		if i == t.RowidAlias {
			c.emit(vdbe.Op{Opcode: vdbe.OpSoftNull, P1: reg})
			continue
		}
		k := i
		if colMap != nil {
			if colMap[i] == 0 {
				c.codeDefault(&t.Columns[i], reg)
				continue
			}
			k = colMap[i] - 1
		} else if nColumn == 0 {
			c.codeDefault(&t.Columns[i], reg)
			continue
		}
		if srcTab >= 0 {
			c.emit(vdbe.Op{Opcode: vdbe.OpColumn, P1: srcTab, P2: k, P3: reg})
		} else if yield != 0 {
			if regFromSelect != regData {
				c.emit(vdbe.Op{Opcode: vdbe.OpSCopy, P1: regFromSelect + k, P2: reg})
			}
		} else if y := c.codeTarget(list[k], reg); y != reg {
			op := vdbe.OpSCopy
			if list[k].Has(parse.FlagSubquery) {
				op = vdbe.OpCopy
			}
			c.emit(vdbe.Op{Opcode: op, P1: y, P2: reg})
		}
	}

	// The rowid. appendFlag: a new rowid from OP_NewRowid, likely past
	// the last row.
	appendFlag := false
	if ipkColumn >= 0 {
		appendRow := false
		if srcTab >= 0 {
			c.emit(vdbe.Op{Opcode: vdbe.OpColumn, P1: srcTab, P2: ipkColumn, P3: regRowid})
		} else if yield == 0 {
			if ipk := list[ipkColumn]; ipk.Op == parse.OpNull {
				c.emit(vdbe.Op{Opcode: vdbe.OpNewRowid, P1: cur, P2: regRowid})
				appendRow, appendFlag = true, true
			} else {
				c.code(ipk, regRowid)
			}
		}
		if !appendRow {
			a := c.emit(vdbe.Op{Opcode: vdbe.OpNotNull, P1: regRowid})
			c.emit(vdbe.Op{Opcode: vdbe.OpNewRowid, P1: cur, P2: regRowid})
			c.jumpHere(a)
			c.emit(vdbe.Op{Opcode: vdbe.OpMustBeInt, P1: regRowid})
		}
	} else {
		c.emit(vdbe.Op{Opcode: vdbe.OpNewRowid, P1: cur, P2: regRowid})
		appendFlag = true
	}

	// sqlite3GenerateConstraintChecks: NOT NULL, the rowid, then the
	// indexes.
	for i, col := range t.Columns {
		if !col.NotNull || i == t.RowidAlias {
			continue
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpHaltIfNull, P1: vdbe.ErrConstraintNotNull, P2: 2, P3: regData + i,
			P4: t.Name + "." + col.Name, P5: vdbe.ConstraintNotNull})
	}
	if ipkColumn >= 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpNoop, Comment: "uniqueness check for ROWID"})
		ok := c.emit(vdbe.Op{Opcode: vdbe.OpNotExists, P1: cur, P3: regRowid})
		msg, code := t.Name+".rowid", 2579 // SQLITE_CONSTRAINT_ROWID
		if t.RowidAlias >= 0 {
			msg, code = t.Name+"."+t.Columns[t.RowidAlias].Name, vdbe.ErrConstraintPK
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpHalt, P1: code, P2: 2, P4: msg, P5: vdbe.ConstraintUnique})
		c.jumpHere(ok)
	}

	aff := c.prepareIndexes(t, cur, regIdx, regRowid, regData, 0)
	c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: regData, P2: nCol, P3: regRec, P4: aff})
	// sqlite3CompleteInsertion.
	c.insertIndexes(t, cur, regIdx, vdbe.FlagUseSeek)
	// OPFLAG_USESEEKRESULT: there is no REPLACE.
	p5 := uint16(vdbe.FlagNChange | vdbe.FlagLastRowid | vdbe.FlagUseSeek)
	if appendFlag {
		p5 |= vdbe.FlagAppend
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpInsert, P1: cur, P2: regRec, P3: regRowid, P4: t.Name, P5: p5})
	if srcTab >= 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpNext, P1: srcTab, P2: addrCont})
		c.jumpHere(addrInsTop)
		c.emit(vdbe.Op{Opcode: vdbe.OpClose, P1: srcTab})
	} else if yield != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: addrCont})
		c.jumpHere(addrCont)
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpHalt})
	c.ops[initAddr].P2 = c.addr()
	c.emit(vdbe.Op{Opcode: vdbe.OpTransaction, P2: 1, P3: int(sch.Cookie), P4: 0, P5: 1})
	if err := c.finishCoding(initAddr); err != nil {
		return nil, err
	}
	if c.unsupported != nil {
		return nil, c.unsupported
	}
	return c.program(c.nTab), nil
}

// codeDefault is sqlite3ExprCodeFactorable of a column's DEFAULT (NULL
// when it has none).
func (c *compiler) codeDefault(col *schema.Column, reg int) {
	e := &parse.Expr{Op: parse.OpNull}
	if col.Default != nil {
		e = col.Default.Copy()
		res := &resolver{c: c}
		if err := res.resolve(e); err != nil {
			c.fail(err)
			return
		}
	}
	if c.okConstFactor && exprConst(e, true) {
		// sqlite3AddDefaultValue stores the expression under a TK_SPAN
		// node without EP_HasFunc, so sqlite3ExprCodeRunJustOnce never
		// takes its OP_Once path for a DEFAULT: the whole expression is
		// coded with the factored constants.
		c.consts = append(c.consts, constExpr{e: e, reg: reg})
		return
	}
	c.code(e, reg)
}

// insertUnsupported refuses the INSERTs this package cannot do yet.
func insertUnsupported(t *schema.Table, ins *parse.Insert, colMap []int, nColumn int) error {
	switch {
	case t.HasTriggers:
		return fmt.Errorf("unsupported: INSERT into a table with triggers")
	case t.HasCheck:
		return fmt.Errorf("unsupported: INSERT into a table with CHECK constraints")
	case t.Strict:
		return fmt.Errorf("unsupported: INSERT into a STRICT table")
	case t.Conflict:
		return fmt.Errorf("unsupported: INSERT into a table with ON CONFLICT clauses")
	case t.Autoincrement:
		return fmt.Errorf("unsupported: INSERT into a table with AUTOINCREMENT")
	}
	for i := range t.Columns {
		col := &t.Columns[i]
		used := i != t.RowidAlias && (colMap != nil && colMap[i] == 0 || colMap == nil && nColumn == 0)
		if !used {
			continue
		}
		if col.DefaultUnusable {
			return fmt.Errorf("unsupported: the DEFAULT of column %s", col.Name)
		}
		if f := findFunc(col.Default); f != "" {
			return fmt.Errorf("unsupported: function %s", f)
		}
	}
	return nil
}

// findFunc returns the name of a function other than like and glob called
// in e, or "".
func findFunc(e *parse.Expr) string {
	if e == nil {
		return ""
	}
	if e.Op == parse.OpFunction && !parse.EqualName(e.Text, "like") && !parse.EqualName(e.Text, "glob") {
		return e.Text
	}
	for _, x := range append([]*parse.Expr{e.Left, e.Right}, e.List...) {
		if f := findFunc(x); f != "" {
			return f
		}
	}
	return ""
}

// columnIndex is sqlite3ColumnIndex: the column called name, or -1.
func columnIndex(t *schema.Table, name string) int {
	for i, col := range t.Columns {
		if parse.EqualName(col.Name, name) {
			return i
		}
	}
	return -1
}

// tableAffinity is the affinity string of sqlite3TableAffinity: a letter
// per column, trailing BLOB affinities dropped.
func tableAffinity(t *schema.Table) string {
	b := make([]byte, len(t.Columns))
	for i, col := range t.Columns {
		b[i] = affinityChar[col.Affinity]
	}
	return strings.TrimRight(string(b), "A")
}

// xferCandidate reports whether sqlite3's xferOptimization may copy the
// rows of the SELECT directly: SELECT * from one ordinary table other than
// the target, with as many columns, and no WHERE. The test is wider than
// xferOptimization's, so as never to code an INSERT it would transfer.
func xferCandidate(s *parse.Select, sch *schema.Schema, t *schema.Table) bool {
	if s.With != nil || s.Prior != nil || len(s.From) != 1 || s.Where != nil || s.GroupBy != nil || s.Having != nil || s.Distinct || s.OrderBy != nil || s.Limit != nil ||
		len(s.Columns) != 1 || !s.Columns[0].Star || s.Columns[0].Table != "" {
		return false
	}
	src, ok := sch.Table(s.From[0].Name)
	return ok && !src.IsView && src.Unsupported == nil && src.Root != t.Root && len(src.Columns) == len(t.Columns)
}

// writeTable finds the table a writing statement names
// (sqlite3SrcListLookup) and makes the checks of sqlite3IsReadOnly; verb
// words the refusal of a view with triggers ("INSERT into"), and its first
// word is the statement. changes are the columns an UPDATE sets. For a view
// with triggers that fire, the table returned has the view's columns.
func writeTable(schemaName, name string, sch *schema.Schema, verb string, changes []string) (*schema.Table, error) {
	tabName := name
	if schemaName != "" {
		tabName = schemaName + "." + name
	}
	// The temp schema holds no table but its own schema table (temp
	// tables are not implemented), and it is searched first.
	switch n := parse.FoldName(name); {
	case schemaName == "" && (n == "sqlite_temp_master" || n == "sqlite_temp_schema"),
		parse.EqualName(schemaName, "temp") && (n == "sqlite_temp_master" || n == "sqlite_temp_schema" || n == "sqlite_master" || n == "sqlite_schema"):
		return nil, fmt.Errorf("table sqlite_temp_master may not be modified")
	case parse.EqualName(schemaName, "temp"):
		return nil, fmt.Errorf("no such table: %s", tabName)
	}
	t, ok := sch.Table(name)
	if schemaName != "" && !parse.EqualName(schemaName, "main") {
		ok = false
	}
	if !ok {
		return nil, fmt.Errorf("no such table: %s", tabName)
	}
	// sqlite3IsReadOnly.
	if t.Root == 1 {
		return nil, fmt.Errorf("table sqlite_master may not be modified")
	}
	if t.IsView {
		return writeView(t, sch, verb, changes)
	}
	return t, nil
}
