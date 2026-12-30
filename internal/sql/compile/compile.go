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
	// colsRead are the columns of tab the names resolved so far read, the
	// rowid aside (colUsed), and query the SELECT being coded, or nil.
	colsRead map[int]bool
	query    *query
	tabName  string // the name that qualifies its columns (alias or name)
	analyzed bool   // the database has ANALYZE statistics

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
	// agg is the table of aggregates of the query being coded, or nil.
	agg *aggInfo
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
	if c.err != nil {
		return c.err
	}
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

// query is a SELECT whose names are resolved.
type query struct {
	cols   []parse.ResultColumn // with * expanded
	where  *parse.Expr
	terms  []orderTerm // ORDER BY, or nil
	group  []orderTerm // GROUP BY, or nil
	having *parse.Expr
	// isAgg is SF_Aggregate: a GROUP BY, or an aggregate in the result.
	isAgg bool
}

// eachExpr calls f for each expression of the query.
func (q *query) eachExpr(f func(e *parse.Expr)) {
	for _, rc := range q.cols {
		f(rc.Expr)
	}
	f(q.where)
	f(q.having)
	for _, t := range slices.Concat(q.terms, q.group) {
		f(t.e)
	}
}

// resolveSelect is the name resolution of a SELECT (sqlite3SelectPrep
// without the type information): the FROM table, the result columns with
// * expanded, LIMIT, HAVING, WHERE, ORDER BY and GROUP BY. A FROM table
// already set in c.tab (a view's, see viewInfo) is used as it is.
func (c *compiler) resolveSelect(s *parse.Select, sch *schema.Schema) (*query, error) {
	if f := s.From; f != nil && c.tab == nil {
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
		if t.IsView {
			// selectExpander: the errors of the view's SELECT come first.
			// The query is refused once its own names are resolved.
			v, err := newViewInfo(t, sch, nil)
			if err != nil {
				return nil, err
			}
			if v == nil {
				return nil, t.Unsupported
			}
			c.selRefusal = t.Unsupported
			if n := len(v.tab.Columns); n != v.nSel {
				// sqlite3Select checks this before it codes anything.
				c.selRefusal = v.errColumns()
			}
			t = v.tab
		}
		if t.Unsupported != nil {
			return nil, t.Unsupported
		}
		c.tab, c.tabName = t, t.Name
		if f.Alias != "" {
			c.tabName = f.Alias
		}
	}

	if c.tab != nil {
		c.nTab = 1 // sqlite3SrcListAssignCursors
	}

	c.colsRead = nil

	// Name resolution (resolveSelectStep): LIMIT and OFFSET, the result
	// columns, HAVING and WHERE, which may refer to their aliases, then
	// ORDER BY and GROUP BY.
	cols, err := c.expandColumns(s.Columns)
	if err != nil {
		return nil, err
	}
	// selectExpander: SQLITE_MAX_COLUMN, after * is expanded.
	if len(cols) > maxColumns {
		return nil, fmt.Errorf("too many columns in result set")
	}
	if err := c.resolveLimit(s.Limit); err != nil {
		return nil, err
	}
	// sqlite3ResolveExprNames and sqlite3ResolveExprListNames check each
	// expression's height first (it matters for a CAST, whose height the
	// parser does not check).
	res := &resolver{c: c, allowAgg: true}
	for _, rc := range cols {
		if rc.Expr.Height > maxExprDepth {
			return nil, errTooDeep
		}
		if err := res.resolve(rc.Expr); err != nil {
			return nil, err
		}
	}
	q := &query{cols: cols, where: s.Where, having: s.Having}
	q.isAgg = s.GroupBy != nil || slices.ContainsFunc(cols, func(rc parse.ResultColumn) bool { return hasAgg(rc.Expr) })
	if s.Having != nil && !q.isAgg {
		return nil, fmt.Errorf("HAVING clause on a non-aggregate query")
	}
	for _, e := range []*parse.Expr{s.Having, s.Where} {
		if e == nil {
			continue
		}
		if e.Height > maxExprDepth {
			return nil, errTooDeep
		}
		r := &resolver{c: c, inWhere: e == s.Where, results: cols, allowAgg: q.isAgg}
		if err := r.resolve(e); err != nil {
			return nil, err
		}
	}
	if len(s.OrderBy) > 0 {
		if q.terms, err = c.resolveOrderBy(s.OrderBy, cols); err != nil {
			return nil, err
		}
	}
	if len(s.GroupBy) > 0 {
		if q.group, err = c.resolveGroupBy(s.GroupBy, cols); err != nil {
			return nil, err
		}
	}
	return q, nil
}

// selectBody codes a SELECT from after Init to the end of its loop and
// returns the result column names. With yield 0 each row is a ResultRow;
// otherwise it goes to the co-routine whose return address is in register
// yield (SRT_Coroutine), in the registers from dest (allocated if 0).
func (c *compiler) selectBody(s *parse.Select, sch *schema.Schema, yield, dest int) ([]string, error) {
	q, err := c.resolveSelect(s, sch)
	if err != nil {
		return nil, err
	}
	if c.selRefusal != nil {
		return nil, c.selRefusal
	}
	if err := c.checkIndexes(q, s.Distinct); err != nil {
		return nil, err
	}
	// sqlite3GenerateColumnNames.
	var names []string
	for _, rc := range q.cols {
		names = append(names, c.columnName(rc))
	}
	nColUsed := colUsed(q)
	c.query = q
	if q.where != nil && q.where.Op == parse.OpAnd {
		c.propagateConstants(q.where)
	}

	o := &selOut{cols: q.cols, yield: yield, dest: dest}
	// A DISTINCT whose result columns are the ORDER BY terms becomes a
	// GROUP BY (tag-select-0500).
	distinct, distinctGroup := s.Distinct, false
	if distinct && !q.isAgg && sameAsOrderBy(q.cols, q.terms) {
		distinct, distinctGroup = false, true
		for i, rc := range q.cols {
			q.group = append(q.group, orderTerm{e: rc.Expr.Copy(), col: i + 1})
		}
		q.isAgg = true
	}

	// The sorting index (tag-select-0600), the LIMIT counters, and the
	// sorter in place of the index without a LIMIT.
	if q.terms != nil {
		ki := c.keyInfo(q.terms)
		o.sort = &sortCtx{terms: q.terms, cursor: c.nTab}
		c.nTab++
		o.sort.addrIndex = c.emit(vdbe.Op{Opcode: vdbe.OpOpenEphemeral, P1: o.sort.cursor,
			P2: len(q.terms) + 1 + len(q.cols), P4: ki})
	}
	iEnd := c.newLabel()
	if s.Limit != nil {
		o.iLimit, o.iOffset = c.computeLimit(s.Limit, iEnd)
	}
	if o.sort != nil && o.iLimit == 0 {
		c.ops[o.sort.addrIndex].Opcode = vdbe.OpSorterOpen
		o.sort.useSorter = true
	}

	// The DISTINCT index (tag-select-0680).
	var dterms []orderTerm
	if distinct {
		for _, rc := range q.cols {
			dterms = append(dterms, orderTerm{e: rc.Expr})
		}
		if len(dterms) == len(q.terms) {
			// sqlite3CopySortOrder, tried for DISTINCT as GROUP BY, stays.
			for i, t := range q.terms {
				dterms[i].flags = t.flags & vdbe.OrderDesc
			}
		}
		o.dist = &distinctCtx{cursor: c.nTab, kind: distinctUnordered}
		c.nTab++
		o.dist.addr = c.emit(vdbe.Op{Opcode: vdbe.OpOpenEphemeral, P1: o.dist.cursor, P4: c.keyInfo(dterms), P5: btreeUnordered})
	}

	var ok bool
	if q.isAgg {
		ok = c.aggregate(q, o, nColUsed, distinctGroup)
	} else {
		ok = c.plainSelect(q, o, nColUsed, s.Limit, dterms)
	}
	if !ok {
		return nil, c.err
	}
	if o.sort != nil {
		c.generateSortTail(o.sort, o.obCol, o.base, yield, o.iLimit, o.iOffset)
	}
	c.resolveLabel(iEnd)
	c.selBase = o.base
	return names, c.err
}

// beginWhere is the first part of sqlite3WhereBegin: the clause split and
// analyzed. It returns nil if the statement has an error so far, with
// which sqlite3WhereBegin gives up.
func (c *compiler) beginWhere(where *parse.Expr) *whereClause {
	w := &whereClause{c: c, top: true}
	if where != nil {
		w.split(where)
		if err := w.analyzeAll(); err != nil {
			c.fail(err)
		}
	}
	if c.err != nil {
		return nil
	}
	return w
}

// plainSelect codes the loop of a query without aggregates and GROUP BY
// (tag-select-0700). It reports false if sqlite3 stops at an error.
func (c *compiler) plainSelect(q *query, o *selOut, nColUsed int, limit *parse.Expr, dterms []orderTerm) bool {
	w := c.beginWhere(q.where)
	if w == nil {
		return false
	}
	pl := c.plan(w, planReq{orderBy: q.terms, limit: limit, nCols: len(q.cols), distinct: dterms})
	if o.dist != nil {
		o.dist.kind = pl.distinct
	}
	partly := false
	if o.sort != nil {
		if pl.nOBSat == len(q.terms) {
			c.toNoop(o.sort.addrIndex)
			o.sort = nil
		} else {
			partly = pl.nOBSat > 0
		}
	}
	l := c.whereBegin(w, pl, whereFlags{}, nColUsed, 0)
	if l == nil {
		return false
	}
	c.innerLoop(o, l.cont, l.brk)
	c.whereEnd(l)
	if partly {
		// Block sorting (SequenceTest, Compare, ResetSorter, ...) is not
		// implemented. The caller refuses the statement past the errors
		// sqlite3 reports while coding it (an INSERT's value count too).
		c.unsupported = fmt.Errorf("unsupported: ORDER BY partly satisfied by WHERE equalities")
	}
	return true
}

// selOut is where the rows of a SELECT go: through DISTINCT, ORDER BY and
// LIMIT to a ResultRow, or to the co-routine whose return address is in
// register yield (SRT_Coroutine).
type selOut struct {
	cols            []parse.ResultColumn
	sort            *sortCtx     // nil without an ORDER BY, or with one the loop satisfies
	dist            *distinctCtx // nil without a DISTINCT
	yield           int
	dest            int // the result registers asked for, or 0
	iLimit, iOffset int
	// base is the first result register, and obCol the ORDER BY term (from
	// 1) that holds each result column in the sorter, or 0.
	base  int
	obCol []int
}

// innerLoop is selectInnerLoop: the code for one row of the result, which
// jumps to cont to go on to the next row and to brk to end the query.
func (c *compiler) innerLoop(o *selOut, cont, brk int) {
	sort, dist, cols := o.sort, o.dist, o.cols
	if sort == nil && dist == nil {
		c.codeOffset(o.iOffset, cont)
	}
	base := o.dest
	nPrefixReg := 0
	if base == 0 {
		if sort != nil {
			nPrefixReg = len(sort.terms)
			if !sort.useSorter {
				nPrefixReg++
			}
			c.nMem += nPrefixReg
		}
		base = c.nMem + 1
		c.nMem += len(cols)
	}
	o.base = base
	// With a sort and no DISTINCT, a result column that an ORDER BY term
	// copies is not loaded (SQLITE_ECEL_OMITREF): the sorter key holds it.
	obCol := make([]int, len(cols))
	o.obCol = obCol
	if sort != nil && dist == nil {
		for i, t := range sort.terms {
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
	if sort != nil && dist == nil && o.iLimit != 0 && nPrefixReg > 0 {
		sort.deferred = loadRow
	} else {
		loadRow()
	}
	regOrig := 0
	if dist != nil {
		var exprs []*parse.Expr
		for _, rc := range cols {
			exprs = append(exprs, rc.Expr)
		}
		c.codeDistinct(dist, cont, exprs, base)
		c.fixDistinct(dist)
		if sort == nil {
			c.codeOffset(o.iOffset, cont)
		}
		// No result column is omitted: the ORDER BY terms that copy one
		// copy its register (SQLITE_ECEL_REF).
		regOrig = base
	}
	switch {
	case sort != nil:
		c.pushOntoSorter(sort, base, regOrig, nData, nPrefixReg, o.iLimit, o.iOffset)
	case o.yield != 0:
		c.emit(vdbe.Op{Opcode: vdbe.OpYield, P1: o.yield})
	default:
		c.emit(vdbe.Op{Opcode: vdbe.OpResultRow, P1: base, P2: len(cols)})
	}
	if sort == nil && o.iLimit != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpDecrJumpZero, P1: o.iLimit, P2: brk})
	}
}

// colUsed is the P4 of OpenRead, from the table's colUsed mask (set as
// names are resolved): one more than the highest column read, the rowid
// not counting.
func colUsed(q *query) int {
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
	for _, rc := range q.cols {
		walk(rc.Expr)
	}
	walk(q.where)
	walk(q.having)
	for _, t := range slices.Concat(q.terms, q.group) {
		walk(t.e)
	}
	return n
}

// checkIndexes refuses a query on a table with an index on expressions or a
// partial one, and with statistics, whose costs plan does not know, one for
// which sqlite3 might use an index: one that holds every column the query
// reads (a covering index scan), one with a column the WHERE clause mentions
// (maybe a skip-scan over the columns before it), or one with a column that
// orders the rows.
func (c *compiler) checkIndexes(q *query, distinct bool) error {
	if c.tab == nil || len(c.tab.Indexes) == 0 {
		return nil
	}
	for _, ix := range c.tab.Indexes {
		if ix.Opaque {
			return fmt.Errorf("unsupported: query on table %s, which has an index on expressions or a partial index", c.tab.Name)
		}
	}
	if !c.analyzed {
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
		if e.Op == parse.OpColumn && e.ColIdx < 0 && inWhere && c.tab.RowidAlias >= 0 {
			// The rowid is the INTEGER PRIMARY KEY column, which an index
			// may name.
			whereCols[parse.FoldName(c.tab.Columns[c.tab.RowidAlias].Name)] = true
		}
		walk(e.Left, inWhere)
		walk(e.Right, inWhere)
		for _, x := range e.List {
			walk(x, inWhere)
		}
	}
	for _, rc := range q.cols {
		walk(rc.Expr, false)
	}
	walk(q.where, true)
	// Terms of HAVING may move to WHERE.
	walk(q.having, true)
	// The ORDER BY columns: read (for a covering index), and a column of
	// any index may let sqlite3 scan that index in order.
	orderCols := map[string]bool{}
	ordered := func(e *parse.Expr) {
		if x := skipCollate(e); x.Op == parse.OpColumn && x.ColIdx >= 0 {
			orderCols[parse.FoldName(c.tab.Columns[x.ColIdx].Name)] = true
		}
	}
	for _, t := range slices.Concat(q.terms, q.group) {
		walk(t.e, false)
		ordered(t.e)
	}
	// So may the argument of min(), max() and a DISTINCT aggregate.
	args := func(f *parse.Expr) {
		for _, a := range f.List {
			ordered(a)
		}
	}
	eachAgg(q.having, args)
	for _, rc := range q.cols {
		eachAgg(rc.Expr, args)
	}
	for _, t := range q.terms {
		eachAgg(t.e, args)
	}
	// With DISTINCT, the result columns too: a UNIQUE index over them makes
	// the DISTINCT redundant (isDistinctRedundant), and an index on one may
	// be scanned in order for it (WHERE_DISTINCTBY).
	if distinct {
		for _, rc := range q.cols {
			ordered(rc.Expr)
		}
	}
	for _, ix := range c.tab.Indexes {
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
		mentioned := false
		for _, n := range ix.Columns {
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
		vdbe.OpRowSetTest, vdbe.OpJump, vdbe.OpNoConflict,
		vdbe.OpIdxGT, vdbe.OpIdxLT, vdbe.OpIdxGE, vdbe.OpIfNoHope:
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
