// Package compile generates VDBE programs from parsed statements, emitting
// the same opcodes in the same order as sqlite3 3.54.1.
package compile

import (
	"fmt"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// Limits at sqlite3's default values: SQLITE_MAX_COLUMN and
// SQLITE_MAX_EXPR_DEPTH.
const (
	maxColumns   = 2000
	maxExprDepth = 1000
)

var errTooDeep = fmt.Errorf("Expression tree is too large (maximum depth %d)", maxExprDepth)

type compiler struct {
	tab      *schema.Table // the FROM table, or nil
	tabName  string        // the name that qualifies its columns (alias or name)
	analyzed bool          // the database has ANALYZE statistics

	ops           []vdbe.Op
	nMem          int
	labels        []int
	consts        []constExpr
	okConstFactor bool
	err           error
	// selBase is the first result register of the last SELECT coded.
	selBase int
}

// Select compiles a SELECT. The layout follows sqlite3Select for a simple
// query, with sqlite3WhereBegin / sqlite3WhereEnd around the result row:
//
//	Init → [constant WHERE terms] → OpenRead → (Rewind | Seek…) → [WHERE terms]
//	→ [result columns] → ResultRow → [Next] → Halt → [Transaction]
//	→ [factored constants] → Goto 1
func Select(s *parse.Select, sch *schema.Schema) (*vdbe.Program, error) {
	c := &compiler{okConstFactor: true, analyzed: sch.Analyzed()}
	initAddr := c.emit(vdbe.Op{Opcode: vdbe.OpInit})
	names, err := c.selectBody(s, sch, 0, 0)
	if err != nil {
		return nil, err
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpHalt})
	c.ops[initAddr].P2 = c.addr()
	if c.tab != nil {
		c.emit(vdbe.Op{Opcode: vdbe.OpTransaction, P3: int(sch.Cookie), P4: 0, P5: 1})
	}
	if err := c.finishCoding(initAddr); err != nil {
		return nil, err
	}
	prog := c.program(1)
	prog.Columns = names
	return prog, nil
}

// finishCoding is the end of sqlite3FinishCoding: the factored constants,
// then the jump back to the start.
func (c *compiler) finishCoding(initAddr int) error {
	c.okConstFactor = false
	for _, k := range c.consts {
		c.code(k.e, k.reg)
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: initAddr + 1})
	return c.err
}

// selectBody codes a SELECT from after Init to the end of its loop and
// returns the result column names. With yield 0 each row is a ResultRow;
// otherwise it goes to the co-routine whose return address is in register
// yield (SRT_Coroutine), in the registers from dest (allocated if 0).
func (c *compiler) selectBody(s *parse.Select, sch *schema.Schema, yield, dest int) ([]string, error) {
	if f := s.From; f != nil {
		// The temp schema exists in every connection, holding no tables
		// until one is created; it is not implemented.
		switch n := parse.FoldName(f.Name); {
		case n == "sqlite_temp_master" || n == "sqlite_temp_schema",
			parse.EqualName(f.Schema, "temp") && (n == "sqlite_master" || n == "sqlite_schema"):
			return nil, fmt.Errorf("unsupported: the temp schema")
		}
		if f.Schema != "" && !parse.EqualName(f.Schema, "main") {
			return nil, fmt.Errorf("no such table: %s.%s", f.Schema, f.Name)
		}
		t, ok := sch.Table(f.Name)
		if !ok {
			if f.Schema != "" {
				return nil, fmt.Errorf("no such table: %s.%s", f.Schema, f.Name)
			}
			return nil, fmt.Errorf("no such table: %s", f.Name)
		}
		if t.Unsupported != nil {
			return nil, t.Unsupported
		}
		c.tab, c.tabName = t, t.Name
		if f.Alias != "" {
			c.tabName = f.Alias
		}
	}

	// Name resolution: the result columns first, then WHERE, which may
	// refer to their aliases.
	cols, err := c.expandColumns(s.Columns)
	if err != nil {
		return nil, err
	}
	// selectExpander: SQLITE_MAX_COLUMN, after * is expanded.
	if len(cols) > maxColumns {
		return nil, fmt.Errorf("too many columns in result set")
	}
	// sqlite3ResolveExprNames and sqlite3ResolveExprListNames check each
	// expression's height first (it matters for a CAST, whose height the
	// parser does not check).
	res := &resolver{c: c}
	for _, rc := range cols {
		if rc.Expr.Height > maxExprDepth {
			return nil, errTooDeep
		}
		if err := res.resolve(rc.Expr); err != nil {
			return nil, err
		}
	}
	where := s.Where
	if where != nil {
		if where.Height > maxExprDepth {
			return nil, errTooDeep
		}
		wr := &resolver{c: c, inWhere: true, results: cols}
		if err := wr.resolve(where); err != nil {
			return nil, err
		}
	}
	if err := c.checkIndexes(cols, where); err != nil {
		return nil, err
	}
	nColUsed := colUsed(cols, where)
	if where != nil && where.Op == parse.OpAnd {
		c.propagateConstants(where)
	}

	w := &whereClause{c: c, top: true}
	if where != nil {
		w.split(where)
		if err := w.analyzeAll(); err != nil {
			return nil, err
		}
	}
	if c.err != nil {
		return nil, c.err
	}

	const cur = 0
	brk, cont := c.newLabel(), c.newLabel()

	// The False-WHERE-Term-Bypass: terms that read no table are tested once.
	nBase := len(w.terms)
	for i := 0; i < nBase; i++ {
		t := &w.terms[i]
		if !t.virtual && !t.usesTab {
			c.ifFalse(t.e, brk, vdbe.JumpIfNull)
			t.coded = true
		}
	}

	loopOp, loopStart := vdbe.Opcode(0), 0
	if c.tab != nil {
		c.emit(vdbe.Op{Opcode: vdbe.OpOpenRead, P1: cur, P2: int(c.tab.Root), P4: nColUsed, Comment: c.tab.Name})
		if eq := w.firstRowid(parse.OpEq, parse.OpIs); eq >= 0 {
			// codeEqualityTerm, then a single-row lookup.
			reg := c.newReg()
			r := c.codeTarget(w.terms[eq].e.Right, reg)
			w.disable(eq)
			c.emit(vdbe.Op{Opcode: vdbe.OpSeekRowid, P1: cur, P2: cont, P3: r})
		} else {
			btm, top := w.rowidRange()
			if btm >= 0 {
				x := w.terms[btm].e
				r := c.codeTemp(x.Right)
				w.disable(btm)
				op := vdbe.OpSeekGE
				if x.Op == parse.OpGt {
					op = vdbe.OpSeekGT
				}
				c.emit(vdbe.Op{Opcode: op, P1: cur, P2: brk, P3: r})
			} else {
				c.emit(vdbe.Op{Opcode: vdbe.OpRewind, P1: cur, P2: brk})
			}
			var testOp vdbe.Opcode
			endReg := 0
			if top >= 0 {
				x := w.terms[top].e
				endReg = c.newReg()
				c.code(x.Right, endReg)
				testOp = vdbe.OpGt
				if x.Op == parse.OpLt {
					testOp = vdbe.OpGe
				}
				w.disable(top)
			}
			loopOp, loopStart = vdbe.OpNext, c.addr()
			if testOp != 0 {
				r := c.newReg()
				c.emit(vdbe.Op{Opcode: vdbe.OpRowid, P1: cur, P2: r})
				c.emit(vdbe.Op{Opcode: testOp, P1: endReg, P2: brk, P3: r,
					P5: uint16(vdbe.AffNumeric) | vdbe.JumpIfNull})
			}
		}
		for i := range w.terms {
			t := &w.terms[i]
			if t.virtual || t.coded {
				continue
			}
			c.ifFalse(t.e, cont, vdbe.JumpIfNull)
			t.coded = true
		}
	}

	// selectInnerLoop: the result columns into consecutive registers
	// (sqlite3ExprCodeExprList with SQLITE_ECEL_DUP).
	base := dest
	if base == 0 {
		base = c.nMem + 1
		c.nMem += len(cols)
	}
	var names []string
	for i, rc := range cols {
		names = append(names, c.columnName(rc))
		if in := c.codeTarget(rc.Expr, base+i); in != base+i {
			c.copyMerged(in, base+i)
		}
	}
	if yield != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpYield, P1: yield})
	} else {
		c.emit(vdbe.Op{Opcode: vdbe.OpResultRow, P1: base, P2: len(cols)})
	}
	c.selBase = base

	c.resolveLabel(cont)
	if loopOp != 0 {
		c.emit(vdbe.Op{Opcode: loopOp, P1: cur, P2: loopStart, P5: 1})
	}
	c.resolveLabel(brk)
	return names, c.err
}

// colUsed is the P4 of OpenRead, from the table's colUsed mask (set as
// names are resolved): one more than the highest column read, the rowid
// not counting.
func colUsed(cols []parse.ResultColumn, where *parse.Expr) int {
	n := 0
	var walk func(e *parse.Expr)
	walk = func(e *parse.Expr) {
		if e == nil {
			return
		}
		if e.Op == parse.OpColumn && e.ColIdx+1 > n {
			n = e.ColIdx + 1
		}
		walk(e.Left)
		walk(e.Right)
		for _, x := range e.List {
			walk(x)
		}
	}
	for _, rc := range cols {
		walk(rc.Expr)
	}
	walk(where)
	return n
}

// checkIndexes refuses a query for which sqlite3 might use an index of the
// table: one that holds every column the query reads (a covering index
// scan, which also changes the row order), or one whose first column the
// WHERE clause mentions, or after ANALYZE any of whose columns it mentions
// (a skip-scan over the columns before it). Index plans come with the index feature; until
// then, refusing whenever an index could be chosen keeps every accepted
// query on the table-scan plan sqlite3 also uses.
func (c *compiler) checkIndexes(cols []parse.ResultColumn, where *parse.Expr) error {
	if c.tab == nil || len(c.tab.Indexes) == 0 {
		return nil
	}
	used := map[string]bool{}
	var walk func(e *parse.Expr, inWhere bool)
	whereCols := map[string]bool{}
	walk = func(e *parse.Expr, inWhere bool) {
		if e == nil {
			return
		}
		if e.Op == parse.OpColumn && e.ColIdx >= 0 {
			n := parse.FoldName(c.tab.Columns[e.ColIdx].Name)
			used[n] = true
			if inWhere {
				whereCols[n] = true
			}
		}
		if e.Op == parse.OpColumn && e.ColIdx < 0 && inWhere && c.analyzed && c.tab.RowidAlias >= 0 {
			// The rowid is the INTEGER PRIMARY KEY column, which an index
			// may name. Without statistics sqlite3 prefers the rowid plan
			// to such an index; with them it may not.
			whereCols[parse.FoldName(c.tab.Columns[c.tab.RowidAlias].Name)] = true
		}
		walk(e.Left, inWhere)
		walk(e.Right, inWhere)
		for _, x := range e.List {
			walk(x, inWhere)
		}
	}
	for _, rc := range cols {
		walk(rc.Expr, false)
	}
	walk(where, true)
	for _, ix := range c.tab.Indexes {
		if ix.Opaque {
			return fmt.Errorf("unsupported: query on table %s, which has an index on expressions or a partial index", c.tab.Name)
		}
		in := map[string]bool{}
		for _, n := range ix.Columns {
			in[parse.FoldName(n)] = true
		}
		covering := true
		for n := range used {
			if !in[n] {
				covering = false
			}
		}
		cols := ix.Columns
		if len(cols) > 0 && !c.analyzed {
			cols = cols[:1]
		}
		mentioned := false
		for _, n := range cols {
			mentioned = mentioned || whereCols[parse.FoldName(n)]
		}
		if covering || mentioned {
			return fmt.Errorf("unsupported: query on table %s that could use one of its indexes", c.tab.Name)
		}
	}
	return nil
}

func isJump(op vdbe.Opcode) bool {
	switch op {
	case vdbe.OpGoto, vdbe.OpRewind, vdbe.OpNext, vdbe.OpEq, vdbe.OpNe, vdbe.OpLt,
		vdbe.OpLe, vdbe.OpGt, vdbe.OpGe, vdbe.OpIsNull, vdbe.OpNotNull, vdbe.OpIf,
		vdbe.OpIfNot, vdbe.OpSeekRowid, vdbe.OpSeekGE, vdbe.OpSeekGT, vdbe.OpOnce,
		vdbe.OpYield, vdbe.OpInitCoroutine, vdbe.OpNotExists, vdbe.OpMustBeInt:
		return true
	}
	return false
}

// copyMerged emits Copy in → to, extending the previous Copy when it
// copies the registers just before (sqlite3ExprCodeExprList with
// SQLITE_ECEL_DUP).
func (c *compiler) copyMerged(in, to int) {
	last := &c.ops[len(c.ops)-1]
	if last.Opcode == vdbe.OpCopy && last.P1+last.P3+1 == in && last.P2+last.P3+1 == to {
		last.P3++
		return
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: in, P2: to})
}
