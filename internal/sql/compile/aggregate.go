package compile

import (
	"errors"
	"fmt"
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/function"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// Queries with aggregate functions or a GROUP BY, after select.c
// (sqlite3Select from tag-select-0800 on) and expr.c (analyzeAggregate).

var errDistinctArgs = errors.New("DISTINCT aggregates must have exactly one argument")

// maxAggTerms is SQLITE_LIMIT_COLUMN as the limit of the aggregates of a
// query.
const maxAggTerms = maxColumns

// aggInfo is AggInfo: the columns and the aggregate functions a query reads
// outside of its GROUP BY and WHERE, each with a register that holds its
// value for the group.
type aggInfo struct {
	cols  []aggCol
	funcs []*aggFunc
	// nAccumulator is the number of columns read outside of the aggregates'
	// arguments; those come first in cols.
	nAccumulator int
	group        []orderTerm
	nSorting     int // nSortingColumn: the fields of the sorter's records
	firstReg     int // iFirstReg: the registers of cols, then those of funcs
	// direct is directMode: the columns are read from the table, or with
	// sorted (useSortingIdx) from the sorter's record in cursor sortTab.
	direct, sorted bool
	sortTab        int
}

type aggCol struct {
	e         *parse.Expr
	cur, col  int
	index     bool // e is an expression: field col of the index of cursor cur
	sorterCol int  // iSorterColumn
}

type aggFunc struct {
	e    *parse.Expr
	f    *vdbe.Aggregate // nil for one this package cannot run
	dist *distinctCtx    // nil without DISTINCT
}

func (a *aggInfo) colReg(i int) int  { return a.firstReg + i }
func (a *aggInfo) funcReg(i int) int { return a.firstReg + len(a.cols) + i }

// analyzeAgg is sqlite3ExprAnalyzeAggregates: it enters the columns and the
// aggregates of e in the table, and marks them in e, those in the subqueries of
// e too, where depth counts the SELECTs entered. The arguments of the aggregates
// are entered later (inArgs), and the aggregates in those not at all. There, what
// an index of the loop has the value of is a column of the index.
func (c *compiler) analyzeAgg(a *aggInfo, e *parse.Expr, depth int, inArgs bool) {
	if e == nil {
		return
	}
	switch {
	case e.Op == parse.OpColumn || e.Op == opAggColumn || e.Op == opIfNullRow:
		if slices.ContainsFunc(c.sources(), func(s *source) bool { return s.cur == e.Cursor }) {
			c.aggColumn(a, e)
		}
		if e.Op != opIfNullRow {
			return
		}
	case e.Has(parse.FlagAgg) && !inArgs && e.AggDepth == depth && e.AggInfo == nil:
		i := 0
		for i < len(a.funcs) && exprCompare(a.funcs[i].e, e) != 0 {
			i++
		}
		if i > maxAggTerms {
			c.fail(fmt.Errorf("more than %d aggregate terms", maxAggTerms))
			i = maxAggTerms
		} else if i == len(a.funcs) {
			f := &aggFunc{e: e, f: vdbe.FindAggregate(parse.FoldName(e.Text))}
			if e.Flags&parse.FlagDistinct != 0 {
				f.dist = &distinctCtx{cursor: c.nTab}
				c.nTab++
			}
			a.funcs = append(a.funcs, f)
		}
		e.AggInfo, e.Agg = a, i
		return
	case inArgs:
		if x := c.findIndexed(e); x != nil && slices.ContainsFunc(c.sources(), func(s *source) bool { return s.cur == x.cur }) {
			e.AggInfo = a
			e.Agg = c.addAggColumn(a, aggCol{e: e, cur: x.idxCur, col: x.field, index: true})
			a.cols[e.Agg].e = e
			return
		}
	}
	c.analyzeAgg(a, e.Left, depth, inArgs)
	c.analyzeAgg(a, e.Right, depth, inArgs)
	for _, x := range e.List {
		c.analyzeAgg(a, x, depth, inArgs)
	}
	if q, ok := e.Query.(*query); ok {
		q.eachQuery(depth+1, func(q *query, depth int) {
			q.eachExpr(func(e *parse.Expr) { c.analyzeAgg(a, e, depth, inArgs) })
		})
	}
}

// aggColumn is findOrCreateAggInfoColumn. An opIfNullRow is a column of its own
// each time.
func (c *compiler) aggColumn(a *aggInfo, e *parse.Expr) {
	column := e.Op != opIfNullRow
	if e.AggInfo = a; column {
		e.Op = opAggColumn
	}
	e.Agg = c.addAggColumn(a, aggCol{e: e, cur: e.Cursor, col: e.ColIdx})
}

// addAggColumn enters col in the table, if it is not there, and returns its index.
func (c *compiler) addAggColumn(a *aggInfo, col aggCol) int {
	if col.e.Op != opIfNullRow {
		if i := slices.IndexFunc(a.cols, func(x aggCol) bool { return x.cur == col.cur && x.col == col.col }); i >= 0 {
			return i
		}
	}
	if len(a.cols) > maxAggTerms {
		c.fail(fmt.Errorf("more than %d aggregate terms", maxAggTerms))
	}
	col.sorterCol = slices.IndexFunc(a.group, func(t orderTerm) bool { return isColumn(t.e, col.cur, col.col) })
	if col.sorterCol < 0 {
		col.sorterCol = a.nSorting
		a.nSorting++
	}
	a.cols = append(a.cols, col)
	return len(a.cols) - 1
}

// useIndexedInArgs is optimizeAggregateUseOfIndexedExpr: the arguments of the
// aggregates are entered again, now that the loop has an index on expressions.
func (c *compiler) useIndexedInArgs(a *aggInfo) {
	a.cols = a.cols[:a.nAccumulator]
	a.nSorting = len(a.group)
	for _, col := range a.cols {
		a.nSorting = max(a.nSorting, col.sorterCol+1)
	}
	c.analyzeArgs(a)
}

// analyzeArgs is analyzeAggFuncArgs.
func (c *compiler) analyzeArgs(a *aggInfo) {
	for _, f := range a.funcs {
		for _, x := range f.e.List {
			c.analyzeAgg(a, x, 0, true)
		}
	}
}

// convertIndexed is aggregateConvertIndexedExprRefToColumn: the expressions that
// useIndexedInArgs entered become columns of the index. Those in a subquery stay,
// with the columns in them as they were entered at first.
func (a *aggInfo) convertIndexed() {
	for _, f := range a.funcs {
		for _, x := range f.e.List {
			eachNode(x, false, func(e *parse.Expr) bool {
				if e.AggInfo == a && a.cols[e.Agg].index && e.Op != opAggColumn && !e.Has(parse.FlagAgg) {
					col := a.cols[e.Agg]
					*e = parse.Expr{Op: opIndexColumn, AggInfo: a, Agg: e.Agg, Cursor: col.cur, ColIdx: col.col, Height: 1}
				}
				return true
			})
		}
	}
}

// codeAggColumn is TK_AGG_COLUMN in sqlite3ExprCodeTarget. It returns 0 for a
// column that is read from the table. A column of an expression that is entered
// itself may be in the table no more.
func (c *compiler) codeAggColumn(e *parse.Expr, target int) int {
	a := e.AggInfo.(*aggInfo)
	switch {
	case e.Agg >= len(a.cols):
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: target})
		return target
	case !a.direct:
		return a.colReg(e.Agg)
	case a.sorted:
		c.emit(vdbe.Op{Opcode: vdbe.OpColumn, P1: a.sortTab, P2: a.cols[e.Agg].sorterCol, P3: target})
		if col := a.cols[e.Agg]; !col.index && col.col >= 0 && affinity(col.e) == byte(vdbe.AffReal) {
			c.emit(vdbe.Op{Opcode: vdbe.OpRealAffinity, P1: target})
		}
		return target
	case e.Op == opIndexColumn:
		c.emit(vdbe.Op{Opcode: vdbe.OpColumn, P1: e.Cursor, P2: e.ColIdx, P3: target})
		return target
	}
	return 0
}

// aggregate codes a query with aggregates or a GROUP BY into o, up to the
// loop over the sorted result. distinctGroup is set when the GROUP BY was a
// DISTINCT. It reports false if sqlite3 stops at an error.
func (c *compiler) aggregate(q *query, o *selOut, distinctGroup bool) bool {
	orderByGrp := false
	if q.group != nil && len(q.group) == len(q.terms) {
		// sqlite3CopySortOrder: the groups come in the directions of the
		// ORDER BY, whatever its expressions.
		orderByGrp = true
		for i, t := range q.terms {
			g := &q.group[i]
			g.flags = t.flags & vdbe.OrderDesc
			orderByGrp = orderByGrp && g.flags == t.flags && exprCompare(g.e, t.e) == 0
		}
	}
	addrEnd := c.newLabel()

	a := &aggInfo{group: q.group, nSorting: len(q.group)}
	for _, rc := range q.cols {
		c.analyzeAgg(a, rc.Expr, 0, false)
	}
	for _, t := range q.terms {
		c.analyzeAgg(a, t.e, 0, false)
	}
	if q.having != nil {
		if q.group != nil {
			c.havingToWhere(q, q.having)
		}
		c.analyzeAgg(a, q.having, 0, false)
	}
	a.nAccumulator = len(a.cols)
	req := planReq{nCols: len(q.cols)}
	if q.group == nil && q.having == nil && len(a.funcs) == 1 {
		req.orderBy = c.minMaxOrder(a.funcs[0].e)
		if req.orderBy != nil {
			req.mode = minMaxMode
		}
	}
	c.analyzeArgs(a)

	if q.group != nil {
		req.sortByGroup = orderByGrp
		if !c.groupBy(q, o, a, req, addrEnd, distinctGroup) {
			return false
		}
	} else {
		if c.simpleCount(q, a) {
			cur := c.nTab
			c.nTab++
			open := vdbe.Op{Opcode: vdbe.OpOpenRead, P1: cur, P2: int(c.tab.Root), P4: 1, Comment: c.tab.Name}
			if ix := c.countIndex(); ix != nil {
				open.P2, open.P4 = int(ix.Root), c.indexKeyInfo(ix)
			}
			c.emit(open)
			c.readsDB = true
			c.assignAggRegs(a)
			c.emit(vdbe.Op{Opcode: vdbe.OpCount, P1: cur, P2: a.funcReg(0)})
			c.emit(vdbe.Op{Opcode: vdbe.OpClose, P1: cur})
		} else if !c.oneGroup(q, a, req) {
			return false
		}
		// One row: no ORDER BY and no DISTINCT, whose indexes stay open.
		o.sort, o.dist = nil, nil
		if q.having != nil {
			c.ifFalse(q.having, addrEnd, vdbe.JumpIfNull)
		}
		c.innerLoop(o, addrEnd, addrEnd)
	}
	c.resolveLabel(addrEnd)
	return true
}

// assignAggRegs is assignAggregateRegisters.
func (c *compiler) assignAggRegs(a *aggInfo) {
	a.firstReg = c.nMem + 1
	c.nMem += len(a.cols) + len(a.funcs)
}

// simpleCount is isSimpleCount: SELECT count(*) FROM table.
func (c *compiler) simpleCount(q *query, a *aggInfo) bool {
	if c.tab == nil || c.tab.IsView || c.rest != nil || q.where != nil || q.having != nil || len(q.cols) != 1 || len(a.funcs) != 1 {
		return false
	}
	e := q.cols[0].Expr
	return e.Has(parse.FlagAgg) && e.AggInfo == a && !e.Has(parse.FlagDistinct) &&
		parse.EqualName(e.Text, "count") && len(e.List) == 0
}

// countIndex is the index whose entries sqlite3 counts for a simpleCount, the
// one with the shortest if they are shorter than the rows, or nil.
func (c *compiler) countIndex() *schema.Index {
	var best *schema.Index
	for _, ix := range c.tab.Indexes {
		if ix.Where != nil {
			continue
		}
		if w := indexWidth(c.tab, ix); w < tableWidth(c.tab) && (best == nil || w < indexWidth(c.tab, best)) {
			best = ix
		}
	}
	return best
}

// oneGroup codes the aggregates of a query without a GROUP BY
// (tag-select-0822): one loop over the rows, then the results.
func (c *compiler) oneGroup(q *query, a *aggInfo, req planReq) bool {
	// regAcc is set after the first row, whose columns are kept; min() and
	// max() choose the row themselves.
	regAcc := 0
	if a.nAccumulator > 0 {
		choose := false
		for _, f := range a.funcs {
			choose = choose || needsCollation(f.e)
		}
		if !choose {
			regAcc = c.newReg()
			c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 0, P2: regAcc})
		}
	} else if len(a.funcs) == 1 && a.funcs[0].dist != nil {
		for _, x := range a.funcs[0].e.List {
			req.distinct = append(req.distinct, orderTerm{e: x})
		}
	}
	c.assignAggRegs(a)
	c.resetAccumulator(a)
	w := c.beginWhere(q.where)
	if w == nil {
		return false
	}
	pl := c.plan(w, req)
	l := c.whereBegin(w, pl, whereFlags{}, 0)
	if l == nil {
		return false
	}
	c.updateAccumulator(a, regAcc, pl.distinct)
	if pl.distinct != 0 {
		c.fixDistinct(a.funcs[0].dist)
	}
	if regAcc != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 1, P2: regAcc})
	}
	if pl.ordered {
		c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: l.earlyOut()})
	}
	c.whereEnd(l)
	c.finalize(a)
	return true
}

// groupBy codes a GROUP BY (tag-select-0810): the rows in the order of the
// groups, from the loop itself or through a sorter, and a subroutine that
// outputs each group when the next one starts.
func (c *compiler) groupBy(q *query, o *selOut, a *aggInfo, req planReq, addrEnd int, distinctGroup bool) bool {
	n := len(q.group)
	if len(a.funcs) == 1 && a.funcs[0].dist != nil && len(a.funcs[0].e.List) > 0 {
		// Copies, which count as uses of the tables of a WITH in them.
		req.distinct = append(copyTerms(q.group), orderTerm{e: a.funcs[0].e.List[0].Copy()})
	}
	sorter := c.nTab
	c.nTab++
	ki := c.keyInfo(q.group)
	addrSorter := c.emit(vdbe.Op{Opcode: vdbe.OpSorterOpen, P1: sorter, P2: a.nSorting, P4: ki})

	useFlag, abortFlag, regOutput := c.newReg(), c.newReg(), c.newReg()
	outputRow := c.newLabel()
	regReset := c.newReg()
	reset := c.newLabel()
	// The keys of the current group, and those of the row read.
	aMem := c.nMem + 1
	bMem := aMem + n
	c.nMem += 2 * n
	c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 0, P2: abortFlag})
	c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: aMem, P3: aMem + n - 1})
	// sqlite3ExprNullRegisterRange.
	c.consts = append(c.consts, constExpr{e: &parse.Expr{Op: opNulls, Cursor: n}, reg: aMem})

	c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: regReset, P2: reset})
	w := c.beginWhere(q.where)
	if w == nil {
		return false
	}
	req.orderBy, req.mode = q.group, groupByMode
	if distinctGroup {
		req.mode = distinctByMode
	}
	pl := c.plan(w, req)
	l := c.whereBegin(w, pl, whereFlags{}, 0)
	if l == nil {
		return false
	}
	indexed := len(c.indexed) > 0
	if indexed {
		c.useIndexedInArgs(a)
	}
	c.assignAggRegs(a)
	useSorter := pl.nOBSat != n
	sortOut := 0
	if useSorter {
		// Each row goes to the sorter: the keys, then the other columns
		// read.
		nCol := a.nSorting
		base := c.nMem + 1
		c.nMem += nCol
		for i, t := range q.group {
			if in := c.codeTarget(t.e, base+i); in != base+i {
				c.emit(vdbe.Op{Opcode: vdbe.OpSCopy, P1: in, P2: base + i})
			}
		}
		a.direct = true
		for _, col := range a.cols {
			if col.sorterCol >= n {
				c.code(col.e, base+col.sorterCol)
			}
		}
		a.direct = false
		rec := c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: base, P2: nCol, P3: rec})
		c.emit(vdbe.Op{Opcode: vdbe.OpSorterInsert, P1: sorter, P2: rec})
		c.whereEnd(l)
		a.sortTab = c.nTab
		c.nTab++
		sortOut = c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpOpenPseudo, P1: a.sortTab, P2: sortOut, P3: nCol})
		c.emit(vdbe.Op{Opcode: vdbe.OpSorterSort, P1: sorter, P2: addrEnd})
		a.sorted = true
	}
	if indexed {
		a.convertIndexed()
	}
	if req.sortByGroup && (useSorter || pl.sorted) {
		// The groups come in the order of the ORDER BY.
		c.toNoop(o.sort.addrIndex)
		o.sort = nil
	}

	// The keys of the row, against those of the current group.
	top := c.addr()
	if useSorter {
		c.emit(vdbe.Op{Opcode: vdbe.OpSorterData, P1: sorter, P2: sortOut, P3: a.sortTab})
	}
	for j, t := range q.group {
		if useSorter {
			c.emit(vdbe.Op{Opcode: vdbe.OpColumn, P1: a.sortTab, P2: j, P3: bMem + j})
		} else {
			a.direct = true
			c.code(t.e, bMem+j)
		}
		if t.col > 0 {
			// The result column the term is a copy of reads the key.
			x := q.cols[t.col-1].Expr
			b := skipCollateAndLikely(x)
			for b.Op == opIfNullRow {
				x = b.Left
				b = skipCollateAndLikely(x)
			}
			if b.Op != opAggColumn && b.Op != opRegister {
				toRegister(x, aMem+j)
			}
		}
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpCompare, P1: aMem, P2: bMem, P3: n, P4: ki})
	jump := c.addr()
	c.emit(vdbe.Op{Opcode: vdbe.OpJump, P1: jump + 1, P3: jump + 1})

	// A new group: output the current one and start over.
	c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: regOutput, P2: outputRow})
	c.emit(vdbe.Op{Opcode: vdbe.OpMove, P1: bMem, P2: aMem, P3: n})
	c.emit(vdbe.Op{Opcode: vdbe.OpIfPos, P1: abortFlag, P2: addrEnd})
	c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: regReset, P2: reset})
	c.jumpHere(jump)
	c.updateAccumulator(a, useFlag, pl.distinct)
	c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 1, P2: useFlag})
	if useSorter {
		c.emit(vdbe.Op{Opcode: vdbe.OpSorterNext, P1: sorter, P2: top})
	} else {
		c.whereEnd(l)
		c.toNoop(addrSorter)
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: regOutput, P2: outputRow})
	c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: addrEnd})

	// The subroutine that outputs the current group.
	setAbort := c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 1, P2: abortFlag})
	c.emit(vdbe.Op{Opcode: vdbe.OpReturn, P1: regOutput})
	c.resolveLabel(outputRow)
	c.emit(vdbe.Op{Opcode: vdbe.OpIfPos, P1: useFlag, P2: c.addr() + 2})
	ret := c.emit(vdbe.Op{Opcode: vdbe.OpReturn, P1: regOutput})
	c.finalize(a)
	if q.having != nil {
		c.ifFalse(q.having, ret, vdbe.JumpIfNull)
	}
	c.innerLoop(o, ret, setAbort)
	c.emit(vdbe.Op{Opcode: vdbe.OpReturn, P1: regOutput})

	// The subroutine that resets the accumulator.
	c.resolveLabel(reset)
	c.resetAccumulator(a)
	c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 0, P2: useFlag})
	c.emit(vdbe.Op{Opcode: vdbe.OpReturn, P1: regReset})
	if req.distinct != nil && pl.distinct != 0 {
		c.fixDistinct(a.funcs[0].dist)
	}
	return true
}

// minMaxOrder is minMaxQuery: the ORDER BY whose first row has the result
// of the one aggregate f, a min() or max(); nil for another.
func (c *compiler) minMaxOrder(f *parse.Expr) []orderTerm {
	if len(f.List) != 1 {
		return nil
	}
	t := orderTerm{e: f.List[0]}
	switch parse.FoldName(f.Text) {
	case "min":
		if canBeNull(t.e) {
			t.flags = vdbe.OrderBigNull
		}
	case "max":
		t.flags = vdbe.OrderDesc
	default:
		return nil
	}
	t.e = t.e.Copy()
	return []orderTerm{t}
}

// havingToWhere is havingToWhere: the terms of the ANDs of e, the HAVING,
// that are the same for all rows of a group move to WHERE.
func (c *compiler) havingToWhere(q *query, e *parse.Expr) {
	if e.Op == parse.OpAnd {
		c.havingToWhere(q, e.Left)
		c.havingToWhere(q, e.Right)
		return
	}
	// A column or an aggregate of an outer query stays.
	if !c.constOrGroupBy(e, q.group) || e.AlwaysFalse() || e.AggInfo != nil {
		return
	}
	moved := *e
	*e = parse.Expr{Op: parse.OpInteger, Text: "1", Flags: parse.FlagIsTrue, Pos: moved.Pos, End: moved.End, Height: 1}
	q.where = c.and(q.where, &moved)
}

// and is sqlite3ExprAnd.
func (c *compiler) and(l, r *parse.Expr) *parse.Expr {
	switch {
	case l == nil:
		return r
	case (l.AlwaysFalse() || r.AlwaysFalse()) && (l.Flags|r.Flags)&parse.FlagsON == 0 && !hasFunc(l) && !hasFunc(r):
		return &parse.Expr{Op: parse.OpInteger, Text: "0", Flags: parse.FlagIsFalse, Height: 1}
	}
	return c.newNode(parse.Expr{Op: parse.OpAnd, Left: l, Right: r})
}

// constOrGroupBy is sqlite3ExprIsConstantOrGroupBy: e is made of constants
// and copies of GROUP BY terms that sort as BINARY.
func (c *compiler) constOrGroupBy(e *parse.Expr, group []orderTerm) bool {
	if e == nil {
		return true
	}
	for _, g := range group {
		if exprCompare(e, g.e) < 2 && c.collSeq(g.e).isBinary() {
			return true
		}
	}
	switch e.Op {
	case parse.OpSelect, parse.OpExists, opIfNullRow:
		return false
	case parse.OpColumn, opAggColumn:
		return e.Fixed != nil
	case parse.OpFunction:
		if !function.Constant(e.Text, len(e.List)) {
			return false
		}
	}
	if !c.constOrGroupBy(e.Left, group) || !c.constOrGroupBy(e.Right, group) {
		return false
	}
	for _, x := range e.List {
		if !c.constOrGroupBy(x, group) {
			return false
		}
	}
	return e.Query == nil
}

// resetAccumulator is resetAccumulator: NULL in the registers of the
// columns and aggregates, and an empty index for each DISTINCT.
func (c *compiler) resetAccumulator(a *aggInfo) {
	n := len(a.cols) + len(a.funcs)
	if n == 0 || c.err != nil {
		return
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: a.firstReg, P3: a.firstReg + n - 1})
	for _, f := range a.funcs {
		if f.dist == nil {
			continue
		}
		if len(f.e.List) != 1 {
			c.fail(errDistinctArgs)
			f.dist = nil
			continue
		}
		ki := c.keyInfo([]orderTerm{{e: f.e.List[0]}})
		f.dist.addr = c.emit(vdbe.Op{Opcode: vdbe.OpOpenEphemeral, P1: f.dist.cursor, P4: ki})
	}
}

// updateAccumulator is updateAccumulator: a step of each aggregate on the
// current row, then the columns, which are kept from the row min() or max()
// chose, or from the first one, after which regAcc is set.
func (c *compiler) updateAccumulator(a *aggInfo, regAcc, distinct int) {
	if c.err != nil {
		return
	}
	a.direct = true
	regHit := 0
	for i, f := range a.funcs {
		args := f.e.List
		base := 0
		if len(args) > 0 {
			base = c.nMem + 1
			c.nMem += len(args)
			for k, x := range args {
				if in := c.codeTarget(x, base+k); in != base+k {
					c.copyMerged(in, base+k)
				}
			}
		}
		next := 0
		if f.dist != nil && len(args) > 0 {
			next = c.newLabel()
			f.dist.kind = distinct
			c.codeDistinct(f.dist, next, args, base)
		}
		if needsCollation(f.e) {
			coll := c.funcCollation(args)
			if regHit == 0 && a.nAccumulator > 0 {
				regHit = c.newReg()
			}
			c.emit(vdbe.Op{Opcode: vdbe.OpCollSeq, P1: regHit, P4: coll})
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpAggStep, P2: base, P3: a.funcReg(i), P4: f.f, P5: uint16(len(args))})
		if next != 0 {
			c.resolveLabel(next)
		}
		if c.err != nil {
			return
		}
	}
	if regHit == 0 && a.nAccumulator > 0 {
		regHit = regAcc
	}
	hitTest := -1
	if regHit != 0 {
		hitTest = c.emit(vdbe.Op{Opcode: vdbe.OpIf, P1: regHit})
	}
	for i := range a.nAccumulator {
		c.code(a.cols[i].e, a.colReg(i))
		if c.err != nil {
			return
		}
	}
	a.direct = false
	if hitTest >= 0 {
		c.jumpHere(hitTest)
	}
}

// finalize is finalizeAggFunctions.
func (c *compiler) finalize(a *aggInfo) {
	for i, f := range a.funcs {
		if c.err != nil {
			return
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpAggFinal, P1: a.funcReg(i), P2: len(f.e.List), P4: f.f})
	}
}
