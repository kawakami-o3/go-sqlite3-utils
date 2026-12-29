// Package compile generates VDBE programs from parsed statements, emitting
// the same opcodes in the same order as sqlite3 3.54.1.
package compile

import (
	"fmt"
	"slices"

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
	// multiWrite is Parse.isMultiWrite: the statement may change more
	// than one row (sqlite3MultiWrite, or sqlite3BeginWriteOperation with
	// setStatement).
	multiWrite bool
	tab        *schema.Table // the FROM table, or nil
	tabName    string        // the name that qualifies its columns (alias or name)
	analyzed   bool          // the database has ANALYZE statistics

	ops           []vdbe.Op
	nMem          int
	labels        []int
	consts        []constExpr
	okConstFactor bool
	err           error
	// selBase is the first result register of the last SELECT coded.
	selBase int
	// nTab is the number of cursors allocated (pParse->nTab).
	nTab int
	// inSubrtn holds the subroutine coded for the list of each IN
	// expression (sqlite3's EP_Subrtn and y.sub, which last as long as the
	// Parse).
	inSubrtn map[*parse.Expr]inSub
	// unsupported is a refusal found while coding, returned once coding
	// has found no error.
	unsupported error
	// lateRefusal is the refusal of a statement whose coding goes on for
	// the errors sqlite3 reports: one on a table with indexes, coded as
	// for a table without them, or on a view with triggers; see settle.
	lateRefusal error
	// fnRefusal is the refusal of a statement that calls a function this
	// package cannot run; coding goes on for the errors, see settle.
	fnRefusal error
	// selRefusal is the error or refusal of a SELECT that reads a view, once
	// its names are resolved.
	selRefusal error
	// inView is whether the names being resolved are of a view's SELECT
	// (EP_FromDDL).
	inView bool
}

// Select compiles a SELECT. The layout follows sqlite3Select for a simple
// query, with sqlite3WhereBegin / sqlite3WhereEnd around the result row:
//
//	Init → [constant WHERE terms] → OpenRead → (Rewind | Seek…) → [WHERE terms]
//	→ [result columns] → ResultRow → [Next] → Halt → [Transaction]
//	→ [factored constants] → Goto 1
func Select(s *parse.Select, sch *schema.Schema) (*vdbe.Program, error) {
	coll, sole := soleUnknownCollation(s)
	c := &compiler{okConstFactor: true, analyzed: sch.Analyzed()}
	prog, err := c.selectStmt(s, sch)
	return c.settle(coll, sole, prog, err)
}

func (c *compiler) selectStmt(s *parse.Select, sch *schema.Schema) (*vdbe.Program, error) {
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
	if c.unsupported != nil {
		return nil, c.unsupported
	}
	prog := c.program(max(c.nTab, 1))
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
	if c.err != nil {
		return c.err
	}
	// A refusal found while coding comes after the errors.
	return c.unsupported
}

// resolveSelect is the name resolution of a SELECT (sqlite3SelectPrep
// without the type information): the FROM table, the result columns with
// * expanded, LIMIT, WHERE and ORDER BY. A FROM table already set in c.tab
// (a view's, see viewInfo) is used as it is.
func (c *compiler) resolveSelect(s *parse.Select, sch *schema.Schema) (cols []parse.ResultColumn, where *parse.Expr, terms []orderTerm, err error) {
	if f := s.From; f != nil && c.tab == nil {
		// The temp schema exists in every connection, holding no tables
		// until one is created; it is not implemented.
		switch n := parse.FoldName(f.Name); {
		case n == "sqlite_temp_master" || n == "sqlite_temp_schema",
			parse.EqualName(f.Schema, "temp") && (n == "sqlite_master" || n == "sqlite_schema"):
			return nil, nil, nil, fmt.Errorf("unsupported: the temp schema")
		}
		if f.Schema != "" && !parse.EqualName(f.Schema, "main") {
			return nil, nil, nil, fmt.Errorf("no such table: %s.%s", f.Schema, f.Name)
		}
		t, ok := sch.Table(f.Name)
		if !ok {
			if f.Schema != "" {
				return nil, nil, nil, fmt.Errorf("no such table: %s.%s", f.Schema, f.Name)
			}
			return nil, nil, nil, fmt.Errorf("no such table: %s", f.Name)
		}
		if t.IsView {
			// selectExpander: the errors of the view's SELECT come first.
			// The query is refused once its own names are resolved.
			v, err := newViewInfo(t, sch, nil)
			if err != nil {
				return nil, nil, nil, err
			}
			if v == nil {
				return nil, nil, nil, t.Unsupported
			}
			c.selRefusal = t.Unsupported
			if n := len(v.tab.Columns); n != v.nSel {
				// sqlite3Select checks this before it codes anything.
				c.selRefusal = v.errColumns()
			}
			t = v.tab
		}
		if t.Unsupported != nil {
			return nil, nil, nil, t.Unsupported
		}
		c.tab, c.tabName = t, t.Name
		if f.Alias != "" {
			c.tabName = f.Alias
		}
	}

	if c.tab != nil {
		c.nTab = 1 // sqlite3SrcListAssignCursors
	}

	// Name resolution (resolveSelectStep): LIMIT and OFFSET, the result
	// columns, WHERE, which may refer to their aliases, then ORDER BY.
	cols, err = c.expandColumns(s.Columns)
	if err != nil {
		return nil, nil, nil, err
	}
	// selectExpander: SQLITE_MAX_COLUMN, after * is expanded.
	if len(cols) > maxColumns {
		return nil, nil, nil, fmt.Errorf("too many columns in result set")
	}
	if err := c.resolveLimit(s.Limit); err != nil {
		return nil, nil, nil, err
	}
	// sqlite3ResolveExprNames and sqlite3ResolveExprListNames check each
	// expression's height first (it matters for a CAST, whose height the
	// parser does not check).
	res := &resolver{c: c, allowAgg: true}
	for _, rc := range cols {
		if rc.Expr.Height > maxExprDepth {
			return nil, nil, nil, errTooDeep
		}
		if err := res.resolve(rc.Expr); err != nil {
			return nil, nil, nil, err
		}
	}
	where = s.Where
	if where != nil {
		if where.Height > maxExprDepth {
			return nil, nil, nil, errTooDeep
		}
		wr := &resolver{c: c, inWhere: true, results: cols, allowAgg: slices.ContainsFunc(cols, func(rc parse.ResultColumn) bool { return hasAgg(rc.Expr) })}
		if err := wr.resolve(where); err != nil {
			return nil, nil, nil, err
		}
	}
	if len(s.OrderBy) > 0 {
		if terms, err = c.resolveOrderBy(s.OrderBy, cols); err != nil {
			return nil, nil, nil, err
		}
	}
	return cols, where, terms, nil
}

// selectBody codes a SELECT from after Init to the end of its loop and
// returns the result column names. With yield 0 each row is a ResultRow;
// otherwise it goes to the co-routine whose return address is in register
// yield (SRT_Coroutine), in the registers from dest (allocated if 0).
func (c *compiler) selectBody(s *parse.Select, sch *schema.Schema, yield, dest int) ([]string, error) {
	cols, where, terms, err := c.resolveSelect(s, sch)
	if err != nil {
		return nil, err
	}
	if c.selRefusal != nil {
		return nil, c.selRefusal
	}
	// An aggregate query is coded another way, with other errors.
	isAgg := slices.ContainsFunc(cols, func(rc parse.ResultColumn) bool { return hasAgg(rc.Expr) }) ||
		slices.ContainsFunc(terms, func(t orderTerm) bool { return hasAgg(t.e) })
	if isAgg {
		return nil, c.fnRefusal
	}
	if err := c.checkIndexes(cols, where, terms, s.Distinct); err != nil {
		return nil, err
	}
	nColUsed := colUsed(cols, where, terms)
	if where != nil && where.Op == parse.OpAnd {
		c.propagateConstants(where)
	}

	// A DISTINCT whose result columns are the ORDER BY terms becomes a
	// GROUP BY (tag-select-0500), which is not implemented.
	distinct := s.Distinct
	groupBy := distinct && sameAsOrderBy(cols, terms)
	if groupBy {
		distinct = false
	}

	// Constant propagation, the sorter's KeyInfo, the DISTINCT index's
	// KeyInfo, then WHERE analysis: each one's error replaces those before
	// it (sqlite3ErrorMsg overwrites).
	propErr := c.err
	c.err = nil
	var ki, dki *vdbe.KeyInfo
	var kiErr, dkiErr error
	if terms != nil {
		ki, kiErr = c.keyInfo(terms)
	}
	// The DISTINCT index's KeyInfo, or after the rewrite the GROUP BY's,
	// built from the result columns after the ORDER BY's (select.c), so a
	// collation spelled differently there is the one reported.
	var dterms []orderTerm
	if s.Distinct {
		for _, rc := range cols {
			dterms = append(dterms, orderTerm{e: rc.Expr})
		}
		dki, dkiErr = c.keyInfo(dterms)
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
	if dkiErr != nil {
		return nil, dkiErr
	}
	if kiErr != nil {
		return nil, kiErr
	}
	if propErr != nil {
		return nil, propErr
	}

	// The plan, which decides the code below without coding any.
	req := planReq{orderBy: terms, limit: s.Limit, nCols: len(cols)}
	if distinct {
		req.distinct = dterms
	}
	pl := c.plan(w, req)

	// The sorting index (tag-select-0600), the LIMIT counters, and the
	// sorter in place of the index without a LIMIT.
	var sort *sortCtx
	if terms != nil {
		sort = &sortCtx{terms: terms, cursor: c.nTab}
		c.nTab++
		sort.addrIndex = c.emit(vdbe.Op{Opcode: vdbe.OpOpenEphemeral, P1: sort.cursor,
			P2: len(terms) + 1 + len(cols), P4: ki})
	}
	iEnd := c.newLabel()
	iLimit, iOffset := 0, 0
	if s.Limit != nil {
		iLimit, iOffset = c.computeLimit(s.Limit, iEnd)
	}
	if sort != nil && iLimit == 0 {
		c.ops[sort.addrIndex].Opcode = vdbe.OpSorterOpen
		sort.useSorter = true
	}

	// The DISTINCT index (tag-select-0680).
	var dist *distinctCtx
	if distinct {
		dist = &distinctCtx{cursor: c.nTab}
		c.nTab++
		dist.addr = c.emit(vdbe.Op{Opcode: vdbe.OpOpenEphemeral, P1: dist.cursor, P4: dki, P5: btreeUnordered})
		dist.kind = pl.distinct
	}

	nOBSat := 0
	if sort != nil {
		nOBSat = pl.nOBSat
		if nOBSat == len(terms) {
			// sqlite3VdbeChangeToNoop keeps P1 to P3.
			op := &c.ops[sort.addrIndex]
			op.Opcode, op.P4 = vdbe.OpNoop, nil
			sort = nil
		}
	}
	l := c.whereBegin(w, pl, whereFlags{}, nColUsed, 0)

	// selectInnerLoop.
	if sort == nil && dist == nil {
		c.codeOffset(iOffset, l.cont)
	}
	base := dest
	nPrefixReg := 0
	if base == 0 {
		if sort != nil {
			nPrefixReg = len(terms)
			if !sort.useSorter {
				nPrefixReg++
			}
			c.nMem += nPrefixReg
		}
		base = c.nMem + 1
		c.nMem += len(cols)
	}
	// With a sort and no DISTINCT, a result column that an ORDER BY term
	// copies is not loaded (SQLITE_ECEL_OMITREF): the sorter key holds it.
	obCol := make([]int, len(cols))
	if sort != nil && dist == nil {
		for i, t := range terms {
			if t.col > 0 {
				obCol[t.col-1] = i + 1
			}
		}
	}
	nData := 0
	for _, k := range obCol {
		if k == 0 {
			nData++
		}
	}
	var names []string
	for _, rc := range cols {
		names = append(names, c.columnName(rc))
	}
	loadRow := func() {
		k := 0
		for i, rc := range cols {
			if obCol[i] > 0 {
				continue
			}
			if in := c.codeTarget(rc.Expr, base+k); in != base+k {
				c.copyMerged(in, base+k)
			}
			k++
		}
	}
	if sort != nil && dist == nil && iLimit != 0 && nPrefixReg > 0 {
		sort.deferred = loadRow
	} else {
		loadRow()
	}
	regOrig := 0
	if dist != nil {
		c.codeDistinct(dist, l.cont, cols, base)
		if sort == nil {
			c.codeOffset(iOffset, l.cont)
		}
		// No result column is omitted: the ORDER BY terms that copy one
		// copy its register (SQLITE_ECEL_REF).
		regOrig = base
	}
	switch {
	case sort != nil:
		c.pushOntoSorter(sort, base, regOrig, nData, nPrefixReg, iLimit, iOffset)
	case yield != 0:
		c.emit(vdbe.Op{Opcode: vdbe.OpYield, P1: yield})
	default:
		c.emit(vdbe.Op{Opcode: vdbe.OpResultRow, P1: base, P2: len(cols)})
	}
	if sort == nil && iLimit != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpDecrJumpZero, P1: iLimit, P2: l.brk})
	}
	c.selBase = base

	c.whereEnd(l)
	if sort != nil {
		c.generateSortTail(sort, obCol, base, yield, iLimit, iOffset)
	}
	c.resolveLabel(iEnd)
	if nOBSat > 0 && nOBSat < len(terms) {
		// Block sorting (SequenceTest, Compare, ResetSorter, ...) is not
		// implemented. The caller refuses the statement past the errors
		// sqlite3 reports while coding it (an INSERT's value count too).
		c.unsupported = fmt.Errorf("unsupported: ORDER BY partly satisfied by WHERE equalities")
	}
	if groupBy {
		c.unsupported = fmt.Errorf("unsupported: DISTINCT with ORDER BY of the same terms (GROUP BY)")
	}
	return names, c.err
}

// colUsed is the P4 of OpenRead, from the table's colUsed mask (set as
// names are resolved): one more than the highest column read, the rowid
// not counting.
func colUsed(cols []parse.ResultColumn, where *parse.Expr, terms []orderTerm) int {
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
	for _, t := range terms {
		walk(t.e)
	}
	return n
}

// checkIndexes refuses a query for which sqlite3 might use an index of the
// table: one that holds every column the query reads (a covering index
// scan, which also changes the row order), or one whose first column the
// WHERE clause mentions, or after ANALYZE any of whose columns it mentions
// (a skip-scan over the columns before it). Index plans come with the index feature; until
// then, refusing whenever an index could be chosen keeps every accepted
// query on the table-scan plan sqlite3 also uses.
func (c *compiler) checkIndexes(cols []parse.ResultColumn, where *parse.Expr, terms []orderTerm, distinct bool) error {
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
	// The ORDER BY columns: read (for a covering index), and a column of
	// any index may let sqlite3 scan that index in order.
	orderCols := map[string]bool{}
	for _, t := range terms {
		walk(t.e, false)
		if x := skipCollate(t.e); x.Op == parse.OpColumn && x.ColIdx >= 0 {
			orderCols[parse.FoldName(c.tab.Columns[x.ColIdx].Name)] = true
		}
	}
	// With DISTINCT, the result columns too: a UNIQUE index over them makes
	// the DISTINCT redundant (isDistinctRedundant), and an index on one may
	// be scanned in order for it (WHERE_DISTINCTBY).
	if distinct {
		for _, rc := range cols {
			if x := skipCollate(rc.Expr); x.Op == parse.OpColumn && x.ColIdx >= 0 {
				orderCols[parse.FoldName(c.tab.Columns[x.ColIdx].Name)] = true
			}
		}
	}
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
		ordered := false
		for _, n := range ix.Columns {
			ordered = ordered || orderCols[parse.FoldName(n)]
		}
		if covering || mentioned || ordered {
			c.refuseAfterErrors(fmt.Errorf("unsupported: query on table %s that could use one of its indexes", c.tab.Name))
			return nil
		}
	}
	return nil
}

func isJump(op vdbe.Opcode) bool {
	switch op {
	case vdbe.OpGoto, vdbe.OpRewind, vdbe.OpNext, vdbe.OpEq, vdbe.OpNe, vdbe.OpLt,
		vdbe.OpLe, vdbe.OpGt, vdbe.OpGe, vdbe.OpIsNull, vdbe.OpNotNull, vdbe.OpIf,
		vdbe.OpIfNot, vdbe.OpSeekRowid, vdbe.OpSeekGE, vdbe.OpSeekGT, vdbe.OpOnce,
		vdbe.OpYield, vdbe.OpInitCoroutine, vdbe.OpNotExists, vdbe.OpMustBeInt,
		vdbe.OpSorterSort, vdbe.OpSorterNext, vdbe.OpSort, vdbe.OpLast, vdbe.OpPrev,
		vdbe.OpIdxLE, vdbe.OpIfNotZero, vdbe.OpIfPos, vdbe.OpDecrJumpZero,
		vdbe.OpSeekLT, vdbe.OpSeekLE, vdbe.OpFound, vdbe.OpNotFound, vdbe.OpGosub,
		vdbe.OpRowSetTest:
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
