package compile

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// affinityChar is the SQLITE_AFF_* letter of a column affinity.
var affinityChar = map[schema.Affinity]byte{
	schema.Blob: 'A', schema.Text: 'B', schema.Numeric: 'C', schema.Integer: 'D', schema.Real: 'E',
}

var unionAllRefusal = fmt.Errorf("unsupported: multi-row VALUES coded as a UNION ALL")

// Insert compiles an INSERT, following sqlite3Insert,
// sqlite3GenerateConstraintChecks and sqlite3CompleteInsertion for a table
// with no triggers, CHECK constraints or AUTOINCREMENT.
func Insert(ins *parse.Insert, sch *schema.Schema) (*vdbe.Program, error) {
	coll, sole := soleUnknownCollation(ins)
	c := &compiler{okConstFactor: true, analyzed: sch.Analyzed(), writes: true}
	prog, err := c.insertStmt(ins, sch)
	return c.settle(coll, sole, prog, err)
}

func (c *compiler) insertStmt(ins *parse.Insert, sch *schema.Schema) (*vdbe.Program, error) {
	initAddr := c.emit(vdbe.Op{Opcode: vdbe.OpInit})

	// A multi-row VALUES is coded as a co-routine while it is parsed
	// (sqlite3MultiValues), before anything else.
	var mv struct{ yield, result, fill int }
	multi := len(ins.Values) > 1 || ins.WrongTerms
	// sqlite3BeginWriteOperation(pParse, pSelect || pTrigger, iDb): a
	// single-row VALUES is made pList, more rows or a SELECT stay pSelect.
	c.multiWrite = multi || ins.Select != nil
	// Otherwise sqlite3 makes it a UNION ALL, refused after the checks
	// on the table.
	unionAll := multi && !ins.ValuesCoroutine
	if multi && !unionAll {
		mv.yield = c.newReg()
		mv.fill = c.addr() + 1
		c.emit(vdbe.Op{Opcode: vdbe.OpInitCoroutine, P1: mv.yield, P3: mv.fill})
		mv.result = c.nMem + 3
		c.nMem += 2 + len(ins.Values[0])
		// The first row goes through selectInnerLoop (SQLITE_ECEL_DUP:
		// Copy), the others through sqlite3ExprCodeExprList (SCopy).
		for r, row := range ins.Values {
			res := &resolver{c: c, laterRow: r > 0}
			for i, e := range row {
				if err := res.resolve(e); err != nil {
					return nil, err
				}
				in := c.codeTarget(e, mv.result+i)
				switch {
				case in == mv.result+i:
				case r > 0:
					c.emit(vdbe.Op{Opcode: vdbe.OpSCopy, P1: in, P2: mv.result + i})
				default:
					c.copyMerged(in, mv.result+i)
				}
			}
			// The parser stops after a row with an error, before
			// sqlite3Insert.
			if c.err != nil {
				return nil, c.err
			}
			c.emit(vdbe.Op{Opcode: vdbe.OpYield, P1: mv.yield})
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpEndCoroutine, P1: mv.yield})
		c.jumpHere(mv.fill - 1)
		if ins.WrongTerms {
			return nil, parse.ErrValuesTerms
		}
	}

	if ins.ValuesMixed {
		// The rows of the co-routine are coded while parsing: an error in
		// them comes before all others.
		names := map[string]bool{}
		unknownCollations(reflect.ValueOf(ins), names)
		if len(names) > 0 {
			return nil, unionAllRefusal
		}
		if ins.WrongTerms {
			return nil, parse.ErrValuesTerms
		}
	}

	t, err := writeTable(ins.Schema, ins.Table, sch, "INSERT into", nil)
	if err != nil {
		return nil, err
	}
	tabName := ins.Table
	if ins.Schema != "" {
		tabName = ins.Schema + "." + ins.Table
	}
	if sel := ins.Select; sel != nil && ins.Columns == nil && xferCandidate(sel, sch, t) {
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
	case unionAll:
		// sqlite3Select resolves and codes the rows before the value
		// counts.
		nColumn = len(ins.Values[0])
		aggs, dropped := map[string]bool{}, false
		// resolveSelectStep goes from the last row to the first.
		for i := len(ins.Values) - 1; i >= 0; i-- {
			res := &resolver{c: c, allowAgg: true}
			for _, e := range ins.Values[i] {
				if err := res.resolve(e); err != nil {
					return nil, err
				}
				eachAgg(e, func(e *parse.Expr) { aggs[e.Text] = true })
				dropped = dropped || dropsAgg(e)
			}
			if i+1 < len(ins.Values) && len(ins.Values[i]) != len(ins.Values[i+1]) {
				return nil, parse.ErrValuesTerms
			}
		}
		if len(aggs) > 0 {
			// multiSelectValues codes the rows without the aggregates. Of
			// two errors, the last one coded is reported.
			names := map[string]bool{}
			unknownCollations(reflect.ValueOf(ins), names)
			if len(aggs) > 1 || len(names) > 0 || dropped {
				if c.fnRefusal != nil {
					return nil, c.fnRefusal
				}
				return nil, unionAllRefusal
			}
			for name := range aggs {
				return nil, fmt.Errorf("misuse of aggregate: %s()", name)
			}
		}
		for _, row := range ins.Values {
			for _, e := range row {
				c.codeTarget(e, c.newReg())
			}
		}
		if c.err != nil {
			return nil, c.err
		}
	case multi:
		yield, regFromSelect = mv.yield, mv.result
		// The table opens on the cursor after those the rows used.
		cur = c.nTab
		nColumn = len(ins.Values[0])
		if inOrder && nColumn == nCol {
			regData = regFromSelect
			regRowid = regData - 1
		}
	case ins.Select != nil:
		yield = c.newReg()
		addrTop := c.addr() + 1
		c.emit(vdbe.Op{Opcode: vdbe.OpInitCoroutine, P1: yield, P3: addrTop})
		dest := 0
		if inOrder {
			dest = regData
		}
		names, err := c.selectBody(ins.Select, sch, yield, dest)
		if err != nil {
			return nil, err
		}
		regFromSelect = c.selBase
		c.emit(vdbe.Op{Opcode: vdbe.OpEndCoroutine, P1: yield})
		c.jumpHere(addrTop - 1)
		nColumn = len(names)
		// The table opens on the cursor after those of the SELECT (its
		// table, sorter and pseudo cursor).
		cur = c.nTab
	case len(ins.Values) == 1:
		list = ins.Values[0]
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
	if ins.Select != nil && readsTable(ins.Select, t) {
		return nil, fmt.Errorf("unsupported: INSERT ... SELECT reading the table it inserts into")
	}
	if unionAll {
		if c.fnRefusal != nil && c.err == nil {
			return nil, c.fnRefusal
		}
		// The factored constants are coded last, with their errors.
		if err := c.finishCoding(initAddr); err != nil {
			return nil, err
		}
		return nil, unionAllRefusal
	}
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

	addrCont := 0
	if yield != 0 {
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
		if yield != 0 {
			if regFromSelect != regData {
				c.emit(vdbe.Op{Opcode: vdbe.OpSCopy, P1: regFromSelect + k, P2: reg})
			}
		} else if y := c.codeTarget(list[k], reg); y != reg {
			c.emit(vdbe.Op{Opcode: vdbe.OpSCopy, P1: y, P2: reg})
		}
	}

	// The rowid. appendFlag: a new rowid from OP_NewRowid, likely past
	// the last row.
	appendFlag := false
	if ipkColumn >= 0 {
		appendRow := false
		if yield == 0 {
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
	if yield != 0 {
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

// readsTable reports whether the SELECT reads table t.
func readsTable(s *parse.Select, t *schema.Table) bool {
	return s.From != nil && parse.EqualName(s.From.Name, t.Name) &&
		(s.From.Schema == "" || parse.EqualName(s.From.Schema, "main"))
}

// xferCandidate reports whether sqlite3's xferOptimization may copy the
// rows of the SELECT directly: SELECT * from one ordinary table with as
// many columns as the target and no WHERE. The test is wider than
// xferOptimization's, so as never to code an INSERT it would transfer.
func xferCandidate(s *parse.Select, sch *schema.Schema, t *schema.Table) bool {
	if s.From == nil || s.Where != nil || s.GroupBy != nil || s.Having != nil || s.Distinct || s.OrderBy != nil || s.Limit != nil ||
		len(s.Columns) != 1 || !s.Columns[0].Star || s.Columns[0].Table != "" {
		return false
	}
	src, ok := sch.Table(s.From.Name)
	return ok && !src.IsView && src.Unsupported == nil && len(src.Columns) == len(t.Columns)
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
