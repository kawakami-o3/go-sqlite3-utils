package compile

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// Query planning for the one table, after where.c: whereShortCut, the
// candidate loops of whereLoopAddBtree (the scans of the table and of its
// indexes, and the searches of whereLoopAddBtreeIndex) and whereLoopAddOr,
// kept as whereLoopInsert keeps them, and wherePathSolver choosing one. Costs
// are LogEst values (10 times the base-2 logarithm).
//
// A loop on an index is planned but not coded yet: a statement for which one
// is chosen is refused.

// logEst is sqlite3LogEst.
func logEst(x uint64) int {
	a := [8]int{0, 2, 3, 5, 6, 7, 8, 9}
	y := 40
	if x < 8 {
		if x < 2 {
			return 0
		}
		for x < 8 {
			y -= 10
			x <<= 1
		}
	} else {
		for x > 255 {
			y += 40
			x >>= 4
		}
		for x > 15 {
			y += 10
			x >>= 1
		}
	}
	return a[x&7] + y - 10
}

// logEstAdd is sqlite3LogEstAdd: the LogEst of the sum.
func logEstAdd(a, b int) int {
	x := [32]int{10, 10, 9, 9, 8, 8, 7, 7, 7, 6, 6, 6, 5, 5, 5, 4, 4, 4, 4, 3, 3, 3, 3, 3, 3, 2, 2, 2, 2, 2, 2, 2}
	if a < b {
		a, b = b, a
	}
	switch {
	case a > b+49:
		return a
	case a > b+31:
		return a + 1
	}
	return a + x[a-b]
}

// estLog is estLog: the LogEst of the logarithm of N rows.
func estLog(n int) int {
	if n <= 10 {
		return 0
	}
	return logEst(uint64(n)) - 33
}

// rowLogEst is the table's nRowLogEst without statistics (a million rows).
const rowLogEst = 200

// The loops whereLoopInsert takes are plannerLimit
// (SQLITE_QUERY_PLANNER_LIMIT) and plannerLimitIncr for each table.
const (
	plannerLimit     = 20000
	plannerLimitIncr = 1000
)

type loopKind int

const (
	loopScan  loopKind = iota // full scan
	loopEq                    // rowid = X or rowid IS X (WHERE_ONEROW)
	loopIN                    // rowid IN (list) (WHERE_COLUMN_IN)
	loopRange                 // rowid range (WHERE_COLUMN_RANGE)
	loopOr                    // one search per OR alternative (WHERE_MULTI_OR)
	loopIndex                 // a scan or search of an index (WHERE_INDEXED)
	loopAuto                  // a search of an automatic index (WHERE_AUTO_INDEX)
)

// loopFlags are the wsFlags that kind does not tell.
type loopFlags int

const (
	flagEq       loopFlags = 1 << iota // WHERE_COLUMN_EQ
	flagIn                             // WHERE_COLUMN_IN
	flagNull                           // WHERE_COLUMN_NULL
	flagBtm                            // WHERE_BTM_LIMIT
	flagTop                            // WHERE_TOP_LIMIT
	flagOneRow                         // WHERE_ONEROW
	flagCovering                       // WHERE_IDX_ONLY
	flagExprIdx                        // WHERE_EXPRIDX
)

// lterm is a term a loop uses (aLTerm): the term and its index in its own
// clause.
type lterm struct {
	t *term
	i int
}

// wloop is a WhereLoop.
type wloop struct {
	kind loopKind
	// src is the table the loop is on (iTab), self its mask (maskSelf), and
	// prereq the tables whose loops have to be around this one.
	src          *source
	self, prereq uint64
	// The terms of a loop that is not on an index.
	eq       lterm // the =, IS or IN term, or the OR term
	btm, top lterm // the range bounds; t is nil without one
	// ix is the index of a loopIndex, terms aLTerm and nEq how many of them
	// are on one column of the index each (=, IS, IN or IS NULL).
	ix    *schema.Index
	terms []lterm
	nEq   int
	// nBtm and nTop are how many columns of the index the bounds are on:
	// more than one for a row value.
	nBtm, nTop int
	flags      loopFlags
	sortIdx    int
	rSetup     int
	rRun       int
	nOut       int
	// transcons is WHERE_TRANSCONS: the equality was found through a
	// column equivalence.
	transcons bool
	// bigNull is WHERE_BIGNULL_SORT: matchOrder has matched the column after
	// the equalities with a term whose NULLs go to the other end, which
	// takes a scan of its own for them unless there is a range.
	bigNull bool
	// disabled is prereq = ALLBITS: whereInterstageHeuristic took the loop
	// out of the second solver pass.
	disabled bool
}

// constraint reports WHERE_CONSTRAINT (a WHERE_COLUMN_* flag).
func (l *wloop) constraint() bool {
	return l.flags&(flagEq|flagIn|flagNull|flagBtm|flagTop) != 0
}

// oneIfExists makes l one row at most if it is on the table of an EXISTS.
func (l *wloop) oneIfExists() {
	if l.src.exists {
		l.nOut = 0
	}
}

// pathLoop is a loop of a plan.
type pathLoop struct {
	*wloop
	rev bool // revMask: the loop runs backwards
	// seekEq is OPFLAG_SEEKEQ: the loop on an index reads only the entries
	// equal to its key.
	seekEq bool
}

// wherePlan is what sqlite3WhereBegin decides before it codes the loops.
type wherePlan struct {
	loops    []pathLoop // from the outermost to the innermost
	nRowOut  int        // estimated rows, times those of the loops around
	nOBSat   int        // ORDER BY terms the loops deliver in order
	distinct int        // WHERE_DISTINCT_*, for a DISTINCT
	// sorted is WhereInfo.sorted: with sortByGroup, the loops deliver the
	// rows in the order of the terms, their directions included.
	sorted bool
	// ordered is bOrderedInnerLoop of a min() or max() loop: the first row
	// has the result. inner is that of another loop: it has the rows of
	// each IN value in the order of the terms.
	ordered, inner bool
	// omitted are the tables of the joins that omitLoops left out.
	omitted uint64
}

// orderMode is how the ORDER BY of a plan may be satisfied, after the
// WHERE_GROUPBY, WHERE_DISTINCTBY and WHERE_ORDERBY_MIN / _MAX flags; 0 is
// an ORDER BY.
type orderMode int

const (
	groupByMode    orderMode = 1 << iota // terms in any order and direction
	distinctByMode                       // terms in any order
	minMaxMode                           // a term fixed by an IN the loop uses is satisfied
	innerMode                            // WHERE_ORDERBY_LIMIT: so it is, and only the last loop counts
)

// planReq is what the caller of sqlite3WhereBegin passes for planning.
type planReq struct {
	orderBy  []orderTerm
	distinct []orderTerm // the result columns, for a DISTINCT
	// mode is what orderBy is, and sortByGroup WHERE_SORTBYGROUP.
	mode        orderMode
	sortByGroup bool
	limit       *parse.Expr // LIMIT, for SF_FixedLimit
	nCols       int         // result columns, for the sorting cost
	// orSub is WHERE_OR_SUBCLAUSE: the clause is one branch of an OR
	// loop, planned without whereShortCut.
	orSub bool
	// rightJoin is WHERE_RIGHT_JOIN: the loop is that over the rows of a RIGHT
	// JOIN without a match.
	rightJoin bool
	// desire is the one-pass loop asked for (whereFlags.desire).
	desire int
	// results are the result columns of a query without aggregates
	// (pResultSet): a join that neither they nor the ORDER BY need is omitted.
	results []parse.ResultColumn
}

// orCost is a WhereOrCost: what it costs to find the rows of an alternative of
// an OR once the loops over the tables prereq are around it.
type orCost struct {
	prereq     uint64
	rRun, nOut int
}

// orSet is a WhereOrSet: the best costs, up to three (N_OR_COST).
type orSet []orCost

// insert is whereOrInsert.
func (s *orSet) insert(n orCost) {
	at := -1
	for i, x := range *s {
		if n.rRun <= x.rRun && n.prereq&x.prereq == n.prereq {
			at = i
			break
		}
		if x.rRun <= n.rRun && x.prereq&n.prereq == x.prereq {
			return
		}
	}
	if at < 0 {
		if len(*s) < 3 {
			*s = append(*s, n)
			return
		}
		at = 0
		for i, x := range *s {
			if (*s)[at].rRun > x.rRun {
				at = i
			}
		}
		if (*s)[at].rRun <= n.rRun {
			return
		}
	}
	n.nOut = min(n.nOut, (*s)[at].nOut)
	(*s)[at] = n
}

// planner is a WhereLoopBuilder with the parts of the WhereInfo it reads.
type planner struct {
	c         *compiler
	w         *whereClause // the top-level clause
	orderBy   []orderTerm  // pWInfo->pOrderBy (for a DISTINCT, maybe the result columns)
	mode      orderMode
	want      bool // WHERE_WANT_DISTINCT
	useLimit  bool // WHERE_USE_LIMIT
	iLimit    int
	nCols     int
	loops     []*wloop // pWInfo->pLoops, in list order
	orSet     *orSet   // pOrSet: in an OR alternative, only costs are kept
	limit     int      // iPlanLimit: how many loops insert may still take
	limitHit  bool
	noIndex   bool   // no index may be used
	orSub     bool   // WHERE_OR_SUBCLAUSE
	rightJoin bool   // WHERE_RIGHT_JOIN
	onePass   bool   // WHERE_ONEPASS_DESIRED
	query     *query // pSelect, or nil
	nRow      int    // how often the plan runs, up to maxOuterRows
	// lastSortIdx is the sortIdx of the last loop made. sqlite3 does not set
	// that of a loop on an automatic index, which has the one left from the
	// table before.
	lastSortIdx int
	// starDone and starUsed are bStarDone and bStarUsed, see maxPaths.
	starDone, starUsed bool
}

// tabs are the tables to loop over: for a branch of an OR loop, only the first
// one of the clause.
func (p *planner) tabs() []*source {
	if p.orSub {
		return p.w.tabs[:1]
	}
	return p.w.tabs
}

// indexes are those of src that may be used.
func (p *planner) indexes(src *source) []*schema.Index {
	if p.noIndex {
		return nil
	}
	return src.tab.Indexes
}

// rowEstimate is nRowLogEst of the table.
func (c *compiler) rowEstimate(s *source) int {
	if n, ok := c.subRows[s.tab]; ok {
		return n
	}
	return rowLogEst
}

// plan is the planning part of sqlite3WhereBegin for w over w.tabs.
//
// With statistics no index is considered: checkIndexes and writeIndexes
// have refused the statement if one could be.
func (c *compiler) plan(w *whereClause, r planReq) *wherePlan {
	pl := c.planLoops(w, r)
	// A min() may start among the NULLs (WHERE_ORDERBY_MIN).
	isMin := r.mode == minMaxMode && r.orderBy[0].flags&vdbe.OrderDesc == 0
	for i := range pl.loops {
		l := &pl.loops[i]
		l.seekEq = l.constraint() && l.flags&(flagBtm|flagTop) == 0 && !l.bigNull && !isMin && pl.distinct != distinctOrdered
	}
	if slices.ContainsFunc(pl.loops, func(l pathLoop) bool { return l.src.right() }) {
		// The rows without a match come last, in no order.
		pl.nOBSat, pl.ordered = 0, false
		if pl.distinct != 0 {
			pl.distinct = distinctUnordered
		}
	}
	return pl
}

// planLoops is plan without seekEq.
func (c *compiler) planLoops(w *whereClause, r planReq) *wherePlan {
	pl := &wherePlan{nRowOut: min(c.queryLoop, maxOuterRows)}
	orderBy := r.orderBy
	want := r.distinct != nil
	if len(orderBy) >= bms {
		// Too long to optimize: no ORDER BY, and no WHERE_WANT_DISTINCT.
		orderBy, want = nil, false
		if r.distinct != nil {
			pl.distinct = distinctUnordered
		}
	}
	if len(w.tabs) == 0 {
		pl.nOBSat = len(orderBy)
		if want {
			pl.nRowOut -= 30
			// No FROM: the one row is distinct. Without an ORDER BY the
			// result columns are passed as one (WHERE_DISTINCTBY), and
			// the plan without loops is ordered (isOrdered = nOrderBy),
			// which replaces UNIQUE with ORDERED.
			pl.distinct = distinctOrdered
			if len(orderBy) > 0 {
				pl.distinct = distinctUnique
			}
		}
		return pl
	}
	p := &planner{c: c, w: w, orderBy: orderBy, mode: r.mode, want: want, nCols: r.nCols,
		noIndex: c.analyzed || c.lateRefusal != nil, limit: plannerLimit, orSub: r.orSub, rightJoin: r.rightJoin, onePass: r.desire != onePassOff, nRow: pl.nRowOut}
	if !r.orSub && !r.rightJoin {
		p.query = c.query
	}
	if want {
		pl.distinct = distinctUnordered
		if p.distinctRedundant(r.distinct) {
			pl.distinct = distinctUnique
		} else if orderBy == nil {
			p.orderBy, p.mode = r.distinct, distinctByMode
		}
	}
	p.iLimit, p.useLimit = fixedLimit(r.limit)
	if l := p.shortCut(); l != nil {
		pl.loops, pl.nRowOut = []pathLoop{{wloop: l}}, l.nOut
		pl.nOBSat = len(orderBy)
		if want {
			pl.distinct = distinctUnique
		}
		return pl
	}
	p.addAll()
	if p.limitHit {
		c.setUnsupported(fmt.Errorf("unsupported: WHERE beyond the query planner limit"))
	}
	if c.analyzed {
		if len(w.tabs) > 1 {
			c.setUnsupported(errors.New("unsupported: joins with ANALYZE statistics"))
		}
		for _, l := range p.loops {
			if l.kind == loopIN || l.kind == loopOr {
				// sqlite_stat1 changes the table's row estimate.
				c.setUnsupported(fmt.Errorf("unsupported: rowid IN or OR with ANALYZE statistics"))
			}
		}
	}
	sol := p.solve(0)
	rev := uint64(0)
	if p.orderBy != nil {
		if p.mode&distinctByMode == 0 {
			// The first pass looks for an ordered inner loop too, which may
			// leave WHERE_BIGNULL_SORT on it.
			p.innerOrder(sol)
		}
		// whereInterstageHeuristic: of the tables that the outermost loops
		// search by an equality or IN, the loops without a constraint are left
		// out of the second pass.
		for _, best := range sol.loops {
			if best.flags&(flagEq|flagIn|flagNull) == 0 {
				break
			}
			for _, l := range p.loops {
				if l.src == best.src && !l.constraint() && l.kind != loopAuto {
					l.disabled = true
				}
			}
		}
		sol = p.solve(max(sol.nRow, 0) + 1)
		isOrdered := sol.ordered
		if p.want && p.mode&distinctByMode == 0 && pl.distinct == distinctUnordered {
			if n, _ := p.orderedBy(sol.loops, r.distinct, distinctByMode); n == len(r.distinct) {
				pl.distinct = distinctOrdered
			}
		}
		pl.nOBSat = max(isOrdered, 0)
		if p.mode&distinctByMode != 0 {
			if isOrdered == len(p.orderBy) {
				pl.distinct = distinctOrdered
			}
		} else {
			rev = sol.rev
			pl.ordered = p.mode&minMaxMode != 0 && isOrdered == 1
			if isOrdered <= 0 {
				if back, ok := p.innerOrder(sol); ok {
					pl.inner, rev = true, back
				}
			}
		}
		if r.sortByGroup && isOrdered == len(p.orderBy) {
			if n, back := p.orderedBy(sol.loops, p.orderBy, 0); n == len(p.orderBy) {
				pl.sorted, rev = true, back
			}
		}
	}
	pl.nRowOut = sol.nRow
	// The statistics of a table are not known here.
	if p.nRow >= 3 && c.analyzed && slices.ContainsFunc(p.loops, func(l *wloop) bool { return l.kind == loopAuto }) {
		c.setUnsupported(errors.New("unsupported: an automatic index with ANALYZE statistics"))
		for i, l := range sol.loops { // for the errors yet to be found
			sol.loops[i] = &wloop{kind: loopScan, src: l.src, self: l.self}
		}
	}
	for i, l := range sol.loops {
		pl.loops = append(pl.loops, pathLoop{wloop: l, rev: rev>>i&1 != 0})
	}
	if r.results != nil && len(r.orderBy) < bms {
		p.omitLoops(pl, r.results)
	}
	if want {
		pl.nRowOut -= 30
	}
	return pl
}

// omitLoops is whereOmitNoopJoin: it leaves out the loop of a LEFT JOIN that
// changes no result, because nothing but its ON clause reads the table, and it
// has one row at most or the rows are made DISTINCT.
func (p *planner) omitLoops(pl *wherePlan, results []parse.ResultColumn) {
	w := p.w
	var used uint64
	for _, rc := range results {
		used |= w.usage(rc.Expr)
	}
	for _, t := range p.orderBy {
		used |= w.usage(t.e)
	}
	for i := len(pl.loops) - 1; i >= 1; i-- {
		l := pl.loops[i]
		if !l.src.left() || l.src.right() || !p.want && l.flags&flagOneRow == 0 || used&l.self != 0 ||
			slices.ContainsFunc(w.terms, func(t term) bool { return t.prereqAll&l.self != 0 && !l.src.accepts(t.e) }) {
			continue
		}
		for k := range w.terms {
			if t := &w.terms[k]; t.prereqAll&l.self != 0 {
				t.coded, t.prereqAll = true, 0
			}
		}
		pl.loops = slices.Delete(pl.loops, i, i+1)
		pl.omitted |= l.self
	}
}

// maxOuterRows is the most that the loops around a query count in its plan:
// 28 rows.
const maxOuterRows = 48

// fixedLimit is the part of computeLimitRegisters for a LIMIT that is a
// positive integer: SF_FixedLimit, and nSelectRow is its LogEst.
func fixedLimit(limit *parse.Expr) (int, bool) {
	if limit == nil {
		return 0, false
	}
	n, ok := exprIsInteger(limit.Left)
	if !ok || n <= 0 || logEst(uint64(n)) >= 320 {
		return 0, false
	}
	return logEst(uint64(n)), true
}

// setUnsupported keeps the first refusal.
func (c *compiler) setUnsupported(err error) {
	if c.unsupported == nil {
		c.unsupported = err
	}
}

// distinctRedundant is isDistinctRedundant, for a query on one table: the
// rowid is among the result columns, or every column of a unique index is one
// that cannot be NULL or is fixed by the WHERE.
func (p *planner) distinctRedundant(dterms []orderTerm) bool {
	if len(p.w.tabs) != 1 {
		return false
	}
	src := p.w.tabs[0]
	for _, t := range dterms {
		if isTableColumn(skipCollateAndLikely(t.e), src.cur, -1) {
			return true
		}
	}
	for _, ix := range p.indexes(src) {
		if !ix.Unique || ix.Where != nil {
			continue
		}
		redundant := true
		for j, col := range ix.Cols {
			if len(p.w.scanIndex(src, ix, j, woEq, ^uint64(0))) > 0 {
				continue
			}
			// findIndexCol.
			found := slices.ContainsFunc(dterms, func(t orderTerm) bool {
				return isTableColumn(skipCollateAndLikely(t.e), src.cur, col) && parse.EqualName(nnColl(p.c.collSeq(t.e)), ix.Colls[j])
			})
			if !found || !src.notNull(ix, j) {
				redundant = false
				break
			}
		}
		if redundant {
			return true
		}
	}
	return false
}

// notNull is indexColumnNotNull for column j of ix, or of the rowid when ix
// is nil.
func (s *source) notNull(ix *schema.Index, j int) bool {
	return ix == nil || j == len(ix.Cols) || ix.Cols[j] >= 0 && s.tab.Columns[ix.Cols[j]].NotNull
}

// shortCut is whereShortCut, for a query on one table: a lookup of the first
// rowid = X or rowid IS X whose X reads no table, or else of the first unique
// index with every column equal to such an X; nil without one.
func (p *planner) shortCut() *wloop {
	if p.orSub || len(p.w.tabs) != 1 {
		return nil
	}
	src := p.w.tabs[0]
	if hits := p.w.scanRowid(src, woEq|woIs, ^uint64(0)); len(hits) > 0 {
		h := hits[0]
		lt := lterm{&p.w.terms[h.i], h.i}
		return &wloop{kind: loopEq, src: src, self: 1, eq: lt, terms: []lterm{lt}, nEq: 1, flags: flagEq | flagOneRow, rRun: 33, nOut: 1, transcons: h.equiv}
	}
	for _, ix := range p.indexes(src) {
		if !ix.Unique || ix.Where != nil || len(ix.Cols) > 3 { // aLTermSpace
			continue
		}
		mask := woEq
		if ix.UniqNotNull {
			mask |= woIs
		}
		l := &wloop{kind: loopIndex, src: src, self: 1, ix: ix, nEq: len(ix.Cols), flags: flagEq | flagOneRow, rRun: 39, nOut: 1}
		for j := range ix.Cols {
			hits := p.w.scanIndex(src, ix, j, mask, ^uint64(0))
			if len(hits) == 0 {
				break
			}
			l.terms = append(l.terms, lterm{&p.w.terms[hits[0].i], hits[0].i})
			l.transcons = hits[0].equiv
		}
		if len(l.terms) == len(ix.Cols) {
			l.flags |= p.covers(src, ix, true)
			return l
		}
	}
	return nil
}

// insert is whereLoopInsert.
func (p *planner) insert(l *wloop) {
	if p.limit == 0 {
		p.limitHit = true
		return
	}
	p.limit--
	p.adjustCost(l)
	if p.orSet != nil {
		if len(l.terms) > 0 {
			p.orSet.insert(orCost{l.prereq, l.rRun, l.nOut})
		}
		return
	}
	i := p.findLesser(0, l)
	switch {
	case i < 0:
		return
	case i == len(p.loops):
		p.loops = append(p.loops, l)
		return
	}
	// Delete the later loops the new one is better than, up to one that is
	// as good.
	for k := i + 1; ; {
		k = p.findLesser(k, l)
		if k < 0 || k == len(p.loops) {
			break
		}
		p.loops = slices.Delete(p.loops, k, k+1)
	}
	p.loops[i] = l
}

// findLesser is whereLoopFindLesser from loop i on: the loop that l is to
// replace, len(p.loops) if none, or -1 if one is as good as l.
func (p *planner) findLesser(i int, l *wloop) int {
	for ; i < len(p.loops); i++ {
		x := p.loops[i]
		if x.src != l.src || x.sortIdx != l.sortIdx {
			continue
		}
		if x.kind == loopAuto && l.kind == loopIndex && l.flags&flagEq != 0 && x.prereq&l.prereq == l.prereq {
			return i
		}
		if x.prereq&l.prereq == x.prereq && x.rSetup <= l.rSetup && x.rRun <= l.rRun && x.nOut <= l.nOut {
			return -1
		}
		if x.prereq&l.prereq == l.prereq && x.rRun >= l.rRun && x.nOut >= l.nOut {
			return i
		}
	}
	return i
}

// adjustCost is whereLoopAdjustCost: of two index loops, the one whose terms
// include the other's is to cost less.
func (p *planner) adjustCost(l *wloop) {
	if l.kind != loopIndex {
		return
	}
	for _, x := range p.loops {
		if x.src != l.src || x.kind != loopIndex {
			continue
		}
		if cheaperProperSubset(x, l) {
			l.rRun, l.nOut = min(x.rRun, l.rRun), min(x.nOut-1, l.nOut)
		} else if cheaperProperSubset(l, x) {
			l.rRun, l.nOut = max(x.rRun, l.rRun), max(x.nOut+1, l.nOut)
		}
	}
}

// cheaperProperSubset is whereLoopCheaperProperSubset.
func cheaperProperSubset(x, y *wloop) bool {
	if x.rRun > y.rRun && x.nOut > y.nOut {
		return false
	}
	if x.nEq < y.nEq && x.ix == y.ix {
		return true
	}
	if len(x.terms) >= len(y.terms) {
		return false
	}
	for _, a := range x.terms {
		if !slices.ContainsFunc(y.terms, func(b lterm) bool { return a.t == b.t }) {
			return false
		}
	}
	return x.flags&flagCovering == 0 || y.flags&flagCovering != 0
}

// sortIdx is iSortIdx of the loops on index i of the list (0 for the rowid,
// with ix nil): i+1 when indexMightHelpWithOrderBy.
func (p *planner) sortIdx(src *source, i int, ix *schema.Index) int {
	for _, t := range p.orderBy {
		x := skipCollateAndLikely(t.e)
		if (x.Op == parse.OpColumn || x.Op == opAggColumn) && x.Cursor == src.cur && (x.ColIdx < 0 || ix != nil && slices.Contains(ix.Cols, x.ColIdx)) {
			return i + 1
		}
		if ix != nil && slices.ContainsFunc(p.c.exprs(src, ix), func(y *parse.Expr) bool { return isIndexed(x, y, src.cur) }) {
			return i + 1
		}
	}
	return 0
}

// tableWidth is szTabRow, and indexWidth szIdxRow.
func tableWidth(t *schema.Table) int {
	n := 0
	for _, col := range t.Columns {
		n += col.SizeEst()
	}
	if t.RowidAlias < 0 {
		n++
	}
	return logEst(uint64(n * 4))
}

func indexWidth(t *schema.Table, ix *schema.Index) int {
	n := 1 // the rowid
	for _, i := range ix.Cols {
		if i == schema.ExprCol {
			n++
		} else {
			n += t.Columns[i].SizeEst()
		}
	}
	return logEst(uint64(n * 4))
}

// rowEst is aiRowLogEst without statistics (sqlite3DefaultRowEst), or of the
// rowid when ix is nil: element j is the rows with equal values in the first
// j columns.
func rowEst(ix *schema.Index) []int {
	if ix == nil {
		return []int{rowLogEst, 0}
	}
	est := make([]int, len(ix.Cols)+2)
	est[0] = rowLogEst
	if ix.Where != nil {
		est[0] -= 10 // half of them
	}
	for j := 1; j <= len(ix.Cols); j++ {
		est[j] = 23
		if few := []int{33, 32, 30, 28, 26}; j <= len(few) {
			est[j] = few[j-1]
		}
	}
	if ix.Unique {
		est[len(ix.Cols)] = 0
	}
	return est
}

// eachColumn calls f for each column in e of the table of cursor cur, the rowid
// aside, those in the subqueries of e too if nested is set.
func eachColumn(e *parse.Expr, cur int, nested bool, f func(col int)) {
	eachNode(e, nested, func(e *parse.Expr) bool {
		if (e.Op == parse.OpColumn || e.Op == opAggColumn) && e.Cursor == cur && e.ColIdx >= 0 {
			f(e.ColIdx)
		}
		return true
	})
}

// covers is flagCovering if ix has every column the statement reads, flagExprIdx if
// it seems to as some are in its expressions, or 0. The columns from 63 on share a
// bit of colUsed: sqlite3 tells them apart only with the SELECT at hand, as it does
// for the expressions, and not in whereShortCut.
func (p *planner) covers(src *source, ix *schema.Index, shortCut bool) loopFlags {
	if ix.Covering {
		return flagCovering
	}
	beyond := func(col int) bool { return col >= bms-1 }
	constant := map[int]bool{} // not read
	if ix.Where != nil {
		if cond, err := p.c.indexCondition(src.tab, ix, src.cur); err == nil {
			p.c.partialColumns(src.tab, cond, func(col int, _ *parse.Expr) { constant[col] = true })
		}
	}
	covered, last := true, false
	for col := range src.colsRead {
		covered = covered && (beyond(col) || constant[col] || slices.Contains(ix.Cols, col))
		last = last || beyond(col)
	}
	if covered && !last {
		return flagCovering
	}
	exprs := p.c.exprs(src, ix)
	if shortCut || p.query == nil || exprs == nil && !(covered && slices.ContainsFunc(ix.Cols, beyond)) {
		return 0
	}
	return p.coversQuery(src, ix, exprs)
}

// addAll is whereLoopAddAll: the loops on each table.
func (p *planner) addAll() {
	var prior, prereq uint64 // mPrior, mPrereq
	crossed := false         // hasRightCrossJoin
	afterRight := false      // bFirstPastRJ
	for i, src := range p.tabs() {
		p.limit += plannerLimitIncr
		if afterRight || src.join&(parse.JoinOuter|parse.JoinCross|parse.JoinLTORJ) != 0 {
			// The table stays to the right of those before, and so do all
			// those after a CROSS JOIN or around a RIGHT JOIN.
			prereq |= prior
			crossed = crossed || src.join&(parse.JoinCross|parse.JoinLTORJ) != 0
			afterRight = src.right()
		} else if src.exists {
			// It stays to the right of the tables its terms read.
			for k := range p.w.terms[:p.w.nBase] {
				if t := &p.w.terms[k]; t.prereqAll&(1<<i) != 0 {
					prereq |= t.prereqAll & (1<<i - 1)
				}
			}
		} else if !crossed {
			prereq = 0
		}
		base := wloop{src: src, self: 1 << i, prereq: prereq}
		prior |= base.self
		p.addBtree(p.w, base)
		p.addOr(p.w, base)
	}
}

// addBtree is whereLoopAddBtree on the clause wc, for the table of base: the
// automatic indexes, the full scan and the searches by rowid, then for each
// index its scan and its searches.
func (p *planner) addBtree(wc *whereClause, base wloop) {
	src, rows := base.src, p.c.rowEstimate(base.src)
	if p.orSet == nil && !p.orSub && !p.rightJoin {
		p.addAutoIndexes(wc, base)
	}
	sortIdx := p.sortIdx(src, 0, nil)
	p.lastSortIdx = sortIdx
	scan := base
	scan.kind, scan.sortIdx, scan.rRun, scan.nOut = loopScan, sortIdx, rows+16, rows
	p.outputAdjust(wc, &scan)
	scan.oneIfExists()
	p.insert(&scan)
	search := base
	search.sortIdx, search.nOut = sortIdx, rows
	p.addSearches(wc, nil, search, 0)
	for i, ix := range p.indexes(src) {
		if ix.Where != nil && !p.usable(wc, src, ix) {
			continue
		}
		rows := rowEst(ix)[0]
		sortIdx := p.sortIdx(src, i+1, ix)
		p.lastSortIdx = sortIdx
		base := base
		base.kind, base.ix, base.nOut = loopIndex, ix, rows
		base.flags = p.covers(src, ix, false)
		covering := base.flags != 0
		width, tabWidth := indexWidth(src.tab, ix), tableWidth(src.tab)
		if sortIdx != 0 || ix.Where != nil || covering && width < tabWidth && !p.onePass {
			base.sortIdx = sortIdx
			l := base
			l.rRun = rows + 1 + 15*width/tabWidth
			if !covering {
				l.rRun = logEstAdd(l.rRun, p.lookups(src, ix))
			}
			p.outputAdjust(wc, &l)
			l.oneIfExists()
			// The rows without a match would find the cursor of the index
			// elsewhere.
			if !src.right() || ix.Exprs == nil {
				p.insert(&l)
			}
		}
		p.addSearches(wc, ix, base, 0)
	}
}

// addAutoIndexes adds the loops on an automatic index of the table of base. One
// can only be chosen for a query that runs more than once, but it takes a place
// in the list of loops that a later one may take over.
func (p *planner) addAutoIndexes(wc *whereClause, base wloop) {
	src, rows := base.src, p.c.rowEstimate(base.src)
	if src.subCorrelated || src.right() || src.recursive {
		return
	}
	rLogSize := estLog(rows)
	setup := 28
	if src.sub != nil {
		setup = -25
	}
	for i := range wc.terms {
		wt := &wc.terms[i]
		if _, ok := wc.drivesIndex(src, wt, base.self); !ok {
			continue
		}
		const nOut = 43 // 20 rows
		p.insert(&wloop{kind: loopAuto, src: src, self: base.self, prereq: base.prereq | wt.prereqRight, sortIdx: p.lastSortIdx,
			terms: []lterm{{wt, i}}, nEq: 1,
			rSetup: max(rLogSize+rows+setup, 0), rRun: logEstAdd(rLogSize, nOut), nOut: nOut})
	}
}

// lookups is the cost of finding in the table the rows of a scan of ix: the
// leading terms of the WHERE that the index can decide leave fewer.
func (p *planner) lookups(src *source, ix *schema.Index) int {
	n := rowEst(ix)[0] + 16
	for i := range p.w.terms {
		t := &p.w.terms[i]
		if !coveredBy(t.e, src.cur, ix) {
			break
		}
		if t.truthProb <= 0 {
			n += t.truthProb
			continue
		}
		n--
		if _, op := t.wo(0); op&(woEq|woIs) != 0 {
			n -= 19
		}
	}
	return n
}

// Operator classes of terms (WO_*).
const (
	woEq = 1 << iota
	woIs
	woIn
	woGt
	woGe
	woLt
	woLe
	woNull
)

// wo is the column on the left of a term (at) and its WO_* class, 0 when a loop
// cannot use it: not a comparison of a column (or only WO_EQUIV), or a
// right side that reads one of the tables notReady (prereqRight).
func (t *term) wo(notReady uint64) (int, int) {
	e := t.e
	if !t.leftCol || !t.single {
		return 0, 0
	}
	col := t.at.col
	if t.prereqRight&notReady != 0 {
		return col, 0
	}
	switch e.Op {
	case parse.OpIn:
		return col, woIn
	case parse.OpEq:
		return col, woEq
	case parse.OpIs:
		return col, woIs
	case parse.OpGt:
		return col, woGt
	case parse.OpGe:
		return col, woGe
	case parse.OpLt:
		return col, woLt
	case parse.OpLe:
		return col, woLe
	case parse.OpIsNull:
		return col, woNull
	}
	return col, 0
}

// scanHit is a term whereScanNext returns: the term, its index in its
// clause, its WO_* class, and whether it was reached through a column
// equivalence (iEquiv > 1).
type scanHit struct {
	wc    *whereClause
	i     int
	op    int
	equiv bool
}

// scanRowid is scan for the rowid.
func (w *whereClause) scanRowid(src *source, mask int, notReady uint64) []scanHit {
	return w.scan(src.cur, -1, mask, notReady, nil, nil)
}

// scanIndex is scan for column j of ix, or for the rowid with ix nil: only
// the terms that compare with the affinity and collation of the index.
func (w *whereClause) scanIndex(src *source, ix *schema.Index, j, mask int, notReady uint64) []scanHit {
	if ix == nil || j == len(ix.Cols) || ix.Cols[j] == src.tab.RowidAlias {
		return w.scanRowid(src, mask, notReady)
	}
	var x *parse.Expr
	var aff byte
	if ix.Cols[j] == schema.ExprCol {
		x = w.c.exprs(src, ix)[j]
		aff = affinity(x)
	} else {
		aff = colAffinity(src.tab.Columns[ix.Cols[j]].Affinity)
	}
	return w.scan(src.cur, ix.Cols[j], mask, notReady, x, func(e *parse.Expr) bool {
		return indexAffinityOK(e, aff) && parse.EqualName(nnColl(w.c.compareCollSeq(e)), ix.Colls[j])
	})
}

// indexAffinityOK is sqlite3IndexAffinityOk: the comparison e can use an
// index on a column of affinity aff.
func indexAffinityOK(e *parse.Expr, aff byte) bool {
	cmp := affinity(e.Left) // comparisonAffinity
	if e.Right != nil {
		cmp = compareAffinity(e.Right, cmp)
	} else if q, ok := e.Query.(*query); ok {
		cmp = compareAffinity(q.cols[0].Expr, cmp)
	}
	switch {
	case cmp < byte(vdbe.AffText):
		return true
	case cmp == byte(vdbe.AffText):
		return aff == byte(vdbe.AffText)
	}
	return aff >= byte(vdbe.AffNumeric)
}

// scan is whereScanInit and whereScanNext for the column col, -1 for the
// rowid, or for the expression x of an index (schema.ExprCol), of the table of
// cursor cur with the operators mask, over w and the
// clauses outside it, leaving out the terms whose right side reads one of the
// tables notReady: the terms on the column,
// then those on each column found equal to it (an = or IS with WO_EQUIV on a
// column already in the list), up to ten columns. fits, if any, is to accept
// a term other than an IS NULL.
func (w *whereClause) scan(cur, col, mask int, notReady uint64, x *parse.Expr, fits func(e *parse.Expr) bool) []scanHit {
	equiv := []tabCol{{cur, col}}
	var hits []scanHit
	for k := 0; k < len(equiv); k++ {
		for wc := w; wc != nil; wc = wc.outer {
			for i := range wc.terms {
				t := &wc.terms[i]
				if !t.leftCol || t.at != equiv[k] || col == schema.ExprCol && k == 0 && !isIndexed(t.e.Left, x, cur) {
					continue
				}
				if t.equiv && len(equiv) < 11 {
					if r := skipCollateAndLikely(t.e.Right); r.Op == parse.OpColumn && r.Fixed == nil && !slices.Contains(equiv, tabCol{r.Cursor, r.ColIdx}) {
						equiv = append(equiv, tabCol{r.Cursor, r.ColIdx})
					}
				}
				_, op := t.wo(notReady)
				if k > 0 && t.e.Has(parse.FlagOuterON) {
					continue
				}
				if op&mask == 0 || fits != nil && op != woNull && !fits(t.comparison()) {
					continue
				}
				// An = or IS whose right side is the column itself, even one
				// constant propagation fixed (rowid = rowid AND rowid = 1).
				if op&(woEq|woIs) != 0 && isColumn(t.e.Right, cur, col) {
					continue
				}
				hits = append(hits, scanHit{wc, i, op, k > 0})
			}
		}
	}
	return hits
}

// addSearches is whereLoopAddBtreeIndex: base, a loop on ix (nil for the
// rowid), extended by each term on its next column, and each of those in
// turn. nInMul is the LogEst of the times the IN terms of base repeat it.
func (p *planner) addSearches(wc *whereClause, ix *schema.Index, base wloop, nInMul int) {
	src := base.src
	mask := woEq | woIs | woIn | woGt | woGe | woLt | woLe | woNull
	if base.flags&flagBtm != 0 {
		mask = woLt | woLe
	}
	nKey := 0
	if ix != nil {
		nKey = len(ix.Cols)
	}
	est := rowEst(ix)
	rLogSize := estLog(est[0])
	for _, h := range wc.scanIndex(base.src, ix, base.nEq, mask, base.self) {
		if p.limit == 0 && p.limitHit {
			return
		}
		t := &h.wc.terms[h.i]
		if !src.accepts(t.e) {
			continue
		}
		if (h.op == woNull || t.vnull) && src.notNull(ix, base.nEq) {
			continue
		}
		if t.likeOpt && h.op == woLt {
			continue // the upper bound of a LIKE range comes with its lower
		}
		lt := lterm{t, h.i}
		// The terms of an IN with a subquery are one loop, and each is used for
		// one column only. (That of a list may be used for the rowid twice.)
		sameIN, redundant := false, false
		for _, x := range base.terms {
			if t.e.Query != nil && x.t.e == t.e {
				sameIN, redundant = true, redundant || x.t.field == t.field
			}
		}
		if redundant {
			continue
		}
		l := base
		l.terms = append(slices.Clip(base.terms), lt)
		l.prereq = (base.prereq | t.prereqRight) &^ base.self
		nIn := 0
		switch h.op {
		case woIn:
			nIn = logEst(uint64(len(t.e.List)))
			if t.e.Query != nil {
				nIn = 46 // 25 rows
			}
			if sameIN {
				nIn = 0
			}
			l.flags |= flagIn
		case woEq, woIs:
			l.flags |= flagEq
			if base.nEq == nKey || nInMul == 0 && base.nEq == nKey-1 && ix.Cols[base.nEq] != schema.ExprCol && (ix.UniqNotNull || nKey == 1 && ix.Unique && h.op == woEq) {
				l.flags |= flagOneRow
			}
			l.transcons = base.transcons || h.equiv
		case woNull:
			l.flags |= flagNull
		case woGt, woGe:
			l.flags |= flagBtm
			l.btm, l.nBtm = lt, p.rangeVectorLen(src, ix, base.nEq, t.e)
			if t.likeOpt {
				l.top, l.nTop = lterm{&h.wc.terms[h.i+1], h.i + 1}, 1
				l.terms = append(l.terms, l.top)
				l.flags |= flagTop
			}
		default:
			l.flags |= flagTop
			l.top, l.nTop = lt, p.rangeVectorLen(src, ix, base.nEq, t.e)
		}
		isRange := l.flags&(flagBtm|flagTop) != 0
		if isRange {
			l.nOut = rangeOut(base.nOut, l.btm.t, l.top.t)
		} else {
			l.nEq++
			if t.truthProb <= 0 && ix != nil && l.nEq <= nKey && ix.Cols[l.nEq-1] != schema.ExprCol {
				l.nOut += t.truthProb - nIn
			} else {
				l.nOut += est[l.nEq] - est[l.nEq-1]
				if h.op == woNull {
					l.nOut += 10
				}
			}
		}
		if ix == nil {
			l.rRun = logEstAdd(rLogSize, l.nOut+16)
			switch {
			case isRange:
				l.kind = loopRange
			case h.op == woIn:
				l.kind, l.eq = loopIN, lt
			default:
				l.kind, l.eq = loopEq, lt
			}
		} else {
			l.rRun = logEstAdd(rLogSize, l.nOut+1+15*indexWidth(src.tab, ix)/tableWidth(src.tab))
			if l.flags&(flagCovering|flagExprIdx) == 0 {
				l.rRun = logEstAdd(l.rRun, l.nOut+16)
			}
		}
		next := l
		if isRange {
			next.nOut = base.nOut
		}
		l.rRun += nInMul + nIn
		l.nOut += nInMul + nIn
		p.outputAdjust(wc, &l)
		l.oneIfExists()
		p.insert(&l)
		if l.flags&flagTop == 0 && (ix == nil && isRange || ix != nil && l.nEq <= nKey) {
			p.addSearches(wc, ix, next, nInMul+nIn)
		}
	}
}

// rangeVectorLen is whereRangeVectorLen: how many columns of ix, from column
// nEq on, the inequality e is a bound on. The elements of a row value after
// the first are to be the next columns of the index, in the same direction,
// compared as the index compares them.
func (p *planner) rangeVectorLen(src *source, ix *schema.Index, nEq int, e *parse.Expr) int {
	n := vectorSize(e.Left)
	if ix == nil {
		return 1
	}
	// column is column j of the index, the rowid after the others. An INTEGER
	// PRIMARY KEY in the index is not the rowid here, as in sqlite3.
	column := func(j int) (col int, desc bool, coll string) {
		if j == len(ix.Cols) {
			return -1, false, "BINARY"
		}
		return ix.Cols[j], ix.Desc[j], ix.Colls[j]
	}
	_, desc, _ := column(nEq)
	for i := 1; i < n; i++ {
		if nEq+i > len(ix.Cols) {
			return i
		}
		col, d, coll := column(nEq + i)
		l, r := e.Left.List[i], vectorField(e.Right, i)
		if !isColumn(l, src.cur, col) || d != desc || compareAffinity(r, affinity(l)) != affinity(l) {
			return i
		}
		// A comparison of the rowid has no collation unless r has one.
		k := p.c.compareCollSeq(&parse.Expr{Left: l, Right: r, Flags: e.Flags})
		if !parse.EqualName(k.name, coll) {
			return i
		}
	}
	return n
}

// rangeOut is the nOut of a range with the bounds btm and top, nil for none,
// of nOut rows (whereRangeScanEst without statistics).
func rangeOut(nOut int, btm, top *term) int {
	nNew := nOut
	if btm != nil {
		if btm.truthProb <= 0 {
			nNew += btm.truthProb
		} else if !btm.vnull {
			nNew -= 20
		}
		nOut--
	}
	if top != nil {
		nNew += min(top.truthProb, 0)
		if top.truthProb > 0 {
			nNew -= 20
		}
		nOut--
	}
	if btm != nil && top != nil && btm.truthProb > 0 && top.truthProb > 0 {
		nNew -= 20
	}
	return min(nOut, max(nNew, 10))
}

// outputAdjust is whereLoopOutputAdjust: with an ORDER BY or a join, each term of wc
// the loop does not use lowers nOut, and an equality caps it.
func (p *planner) outputAdjust(wc *whereClause, l *wloop) {
	if p.orderBy == nil && len(wc.tabs) <= 1 {
		return
	}
	iReduce := 0
	for i := range wc.terms {
		t := &wc.terms[i]
		if t.virtual || t.prereqAll&l.self == 0 || t.prereqAll&^(l.self|l.prereq) != 0 {
			continue
		}
		used := false
		for _, x := range l.terms {
			// sqlite3 compares the parent by its index in wc.
			if x.t == t || x.t.parent >= 0 && x.t.parent == i {
				used = true
			}
		}
		if used {
			continue
		}
		if t.truthProb <= 0 {
			l.nOut += t.truthProb
			continue
		}
		l.nOut--
		e := t.e
		switch {
		case t.single && (e.Op == parse.OpEq || e.Op == parse.OpIs):
			k := 20
			if v, ok := exprIsInteger(e.Right); ok && v >= -1 && v <= 1 {
				k = 10
			}
			iReduce = max(iReduce, k)
		case e.Op == parse.OpFunction && e.Flags&parse.FlagInfixFunc != 0 && len(e.List) >= 2:
			name := strings.ToLower(e.Text)
			if name == "like" || name == "glob" || name == "match" || name == "regexp" {
				if sz := patternLength(e.List[0], name == "like"); sz > 0 {
					l.nOut -= sz * 2
				}
			}
		}
	}
	rows := p.c.rowEstimate(l.src)
	if l.ix != nil {
		rows = rowEst(l.ix)[0]
	}
	l.nOut = min(l.nOut, rows-iReduce)
}

// patternLength is estLikePatternLength: the most characters other than
// wildcards in a string of the pattern.
func patternLength(e *parse.Expr, like bool) int {
	sz := 0
	var walk func(e *parse.Expr)
	walk = func(e *parse.Expr) {
		if e == nil {
			return
		}
		if e.Op == parse.OpString {
			z := cstring(e.Text)
			n := 0
			for k := 0; k < len(z); k++ {
				ch := z[k]
				switch {
				case !like && ch == '[':
					if k+1 < len(z) {
						k++
					}
					// The ']' itself is counted, as in sqlite3.
					for k+1 < len(z) && z[k+1] != ']' {
						k++
					}
				case like && (ch == '%' || ch == '_'), !like && (ch == '*' || ch == '?'):
				default:
					n++
				}
			}
			sz = max(sz, n)
		}
		walk(e.Left)
		walk(e.Right)
		for _, x := range e.List {
			walk(x)
		}
	}
	walk(e)
	return sz
}

// addOr is whereLoopAddOr: for each OR term of wc that is indexable for the
// table of base, the cheapest loop of each alternative, summed.
func (p *planner) addOr(wc *whereClause, base wloop) {
	if base.src.right() {
		return
	}
	for i := range wc.terms {
		t := &wc.terms[i]
		if t.orWc == nil || t.indexable&base.self == 0 {
			continue
		}
		var sum orSet
		once := true
		for k := range t.orWc.terms {
			ot := &t.orWc.terms[k]
			var sub *whereClause
			switch {
			case ot.andWc != nil:
				sub = ot.andWc
			case ot.ownCol(base.src.cur):
				sub = &whereClause{c: wc.c, tabs: wc.tabs, terms: t.orWc.terms[k : k+1 : k+1], outer: wc}
			default:
				continue
			}
			var cur orSet
			saved := p.orSet
			p.orSet = &cur
			p.addBtree(sub, base)
			p.addOr(sub, base)
			p.orSet = saved
			if once && cur != nil {
				sum, once = cur, false
				continue
			}
			prev := sum
			sum = nil
			for _, a := range prev {
				for _, b := range cur {
					sum.insert(orCost{a.prereq | b.prereq, logEstAdd(a.rRun, b.rRun), logEstAdd(a.nOut, b.nOut)})
				}
			}
			if cur == nil {
				break
			}
		}
		p.lastSortIdx = 0
		for _, x := range sum {
			p.insert(&wloop{kind: loopOr, src: base.src, self: base.self, prereq: x.prereq,
				eq: lterm{t, i}, terms: []lterm{{t, i}}, rRun: x.rRun + 1, nOut: x.nOut})
		}
	}
}

// path is a WherePath: some of the loops, from the outermost to the innermost.
type path struct {
	loops     []*wloop
	mask, rev uint64 // maskLoop, revLoop
	nRow      int
	// cost includes that of sorting the rows, unsort does not.
	cost, unsort int
	// ordered is isOrdered: how many ORDER BY terms the rows come in the order
	// of, or -1 when a further loop is to tell.
	ordered int
}

// worse reports whether p is to give way to x, which has the same tables and
// ends with l.
func (p *path) worse(x *path, l *wloop) bool {
	if k := cmp.Or(cmp.Compare(x.cost, p.cost), cmp.Compare(x.nRow, p.nRow), cmp.Compare(x.unsort, p.unsort)); k != 0 {
		return k < 0
	}
	return narrower(l, p.loops[len(p.loops)-1])
}

// solve is wherePathSolver: the order of the tables, with a loop on each, of the
// least cost. It extends the best paths found so far by each loop that can
// follow. With nRowEst 0 the ORDER BY is ignored.
func (p *planner) solve(nRowEst int) *path {
	nOrderBy := 0
	if p.orderBy != nil && nRowEst != 0 {
		nOrderBy = len(p.orderBy)
	}
	sortCost := map[int]int{}
	nLoop := len(p.tabs())
	mxChoice := p.maxPaths()
	from := []*path{{nRow: p.nRow}}
	if nOrderBy > 0 {
		from[0].ordered = -1
	}
	for iLoop := range nLoop {
		var to []*path
		mxI, mxCost, mxUnsort := 0, 0, 0 // the worst of to
		for _, f := range from {
			for _, l := range p.loops {
				if l.disabled || l.prereq&^f.mask != 0 || l.self&f.mask != 0 || l.kind == loopAuto && f.nRow < 3 {
					continue
				}
				n := &path{mask: f.mask | l.self, nRow: f.nRow + l.nOut, ordered: f.ordered, rev: f.rev}
				n.unsort = l.rRun + f.nRow
				if l.rSetup != 0 {
					n.unsort = logEstAdd(l.rSetup, n.unsort)
				}
				n.unsort = logEstAdd(n.unsort, f.unsort)
				if n.ordered < 0 {
					n.ordered, n.rev = p.orderedBy(append(slices.Clip(f.loops), l), p.orderBy, p.mode)
				}
				if n.ordered >= 0 && n.ordered < nOrderBy {
					if _, ok := sortCost[n.ordered]; !ok {
						sortCost[n.ordered] = p.sortingCost(nRowEst, nOrderBy, n.ordered)
					}
					n.cost = logEstAdd(n.unsort, sortCost[n.ordered]) + 3
				} else {
					n.cost = n.unsort
					n.unsort -= 2
				}
				j := slices.IndexFunc(to, func(t *path) bool {
					return t.mask == n.mask && ((t.ordered < 0) == (n.ordered < 0) || iLoop == nLoop-1)
				})
				if j < 0 && len(to) >= mxChoice {
					if n.cost > mxCost || n.cost == mxCost && n.unsort >= mxUnsort {
						continue
					}
					j = mxI
				} else if j >= 0 && !to[j].worse(n, l) {
					continue
				}
				n.loops = append(slices.Clip(f.loops), l)
				if j < 0 {
					to = append(to, n)
				} else {
					to[j] = n
				}
				if len(to) >= mxChoice {
					// sqlite3 starts with the rows of the first one.
					mxI, mxCost, mxUnsort = 0, to[0].cost, to[0].nRow
					for i, t := range to[1:] {
						if t.cost > mxCost || t.cost == mxCost && t.unsort > mxUnsort {
							mxI, mxCost, mxUnsort = i+1, t.cost, t.unsort
						}
					}
				}
			}
		}
		from = to
	}
	return from[0]
}

// maxPaths is how many paths solve keeps, with computeMxChoice: a table that
// three or more others are joined to (the fact table of a star query) is to come
// before them, so a scan of one of those is made to cost more.
func (p *planner) maxPaths() int {
	tabs := p.tabs()
	switch n := len(tabs); {
	case n <= 1:
		return 1
	case n == 2:
		return 5
	case n == 3 || p.starDone:
		return p.mxChoice()
	}
	p.starDone = true
	const fixed = parse.JoinOuter | parse.JoinCross
	start := 0 // pStart
	selfJoin := uint64(0)
	for i, fact := range tabs {
		m := uint64(1) << i
		if fact.join&fixed != 0 {
			if i+3 > len(tabs) {
				break
			}
			for start < len(p.loops) && p.loops[start].self <= m {
				start++
			}
		}
		nDep, seen := 0, uint64(0)
		for _, l := range p.loops[start:] {
			if l.src.join&fixed != 0 {
				break
			}
			if l.prereq&m == 0 || l.self&(seen|selfJoin) != 0 {
				continue
			}
			if l.src.tab == fact.tab {
				selfJoin |= m
			} else {
				nDep++
				seen |= l.self
			}
		}
		if nDep <= 2 {
			continue
		}
		p.starUsed = true
		mxRun := math.MinInt16
		for _, l := range p.loops[start:] {
			if l.self == m {
				mxRun = max(mxRun, l.rRun)
			}
		}
		for _, l := range p.loops[start:] {
			if l.self&seen != 0 && len(l.terms) == 0 {
				l.rRun = max(l.rRun, mxRun+1)
			}
		}
	}
	return p.mxChoice()
}

func (p *planner) mxChoice() int {
	if p.starUsed {
		return 18
	}
	return 12
}

// narrower is !whereLoopIsNoBetter: the index of l has shorter entries than
// that of x.
func narrower(l, x *wloop) bool {
	return l.ix != nil && x.ix != nil && indexWidth(l.src.tab, l.ix) < indexWidth(x.src.tab, x.ix)
}

// sortingCost is whereSortingCost.
func (p *planner) sortingCost(nRow, nOrderBy, nSorted int) int {
	nCol := logEst(uint64((p.nCols + 59) / 30))
	cost := nRow + nCol
	if nSorted > 0 {
		cost += logEst(uint64((nOrderBy-nSorted)*100/nOrderBy)) - 66
	}
	if p.useLimit {
		cost += 10
		if nSorted != 0 {
			cost += 6
		}
		if p.iLimit < nRow {
			nRow = p.iLimit
		}
	} else if p.want && nRow > 10 {
		nRow -= 10
	}
	return cost + estLog(nRow)
}

// innerOrder reports whether the last loop of sol has its rows in the order of
// the ORDER BY for each row of the loops around it (bOrderedInnerLoop), and the
// loops that then run backwards.
func (p *planner) innerOrder(sol *path) (rev uint64, ok bool) {
	last := sol.loops[len(sol.loops)-1]
	if last.flags&flagOneRow != 0 || last.kind == loopIN {
		return 0, false
	}
	n, rev := p.orderedBy(sol.loops, p.orderBy, innerMode)
	return rev, n == len(p.orderBy)
}

// orderedBy is wherePathSatisfiesOrderBy for loops, from the outermost to the
// innermost, and the terms, under mode: the number of terms satisfied when all
// are or when the order of a loop is not distinct, the leading terms satisfied
// otherwise, -1 when undecided; and the loops that run backwards (revMask).
func (p *planner) orderedBy(loops []*wloop, terms []orderTerm, mode orderMode) (int, uint64) {
	c, w := p.c, p.w
	n := len(terms)
	if n > bms-1 {
		return 0, 0
	}
	ops := woEq | woIs | woNull
	if mode&(minMaxMode|innerMode) != 0 {
		ops |= woIn
	}
	sat := make([]bool, n)
	orderDistinct := true
	// ready are the tables of the loops around l, and distinctTabs those whose
	// rows the order tells apart (orderDistinctMask).
	var rev, ready, distinctTabs uint64
	for k, l := range loops {
		if !orderDistinct || !slices.Contains(sat, false) {
			break
		}
		if k > 0 {
			ready |= loops[k-1].self
		}
		if mode&innerMode != 0 && k < len(loops)-1 {
			continue
		}
		// The terms a WHERE equality fixes.
		for i, t := range terms {
			x := skipCollateAndLikely(t.e)
			if sat[i] || x.Op != parse.OpColumn && x.Op != opAggColumn || x.Cursor != l.src.cur {
				continue
			}
			wt := w.findTerm(l.src.cur, x.ColIdx, ops, ^ready)
			if wt == nil || wt.e.Op == parse.OpIn && !slices.ContainsFunc(l.terms, func(x lterm) bool { return x.t == wt }) {
				continue
			}
			if (wt.e.Op == parse.OpEq || wt.e.Op == parse.OpIs) && x.ColIdx >= 0 {
				k2 := c.compareCollSeq(wt.e)
				if k2.name == "" || !parse.EqualName(nnColl(c.collSeq(t.e)), k2.name) {
					continue
				}
				if aff := affinity(wt.e.Right); aff != 0 && aff != affinity(wt.e.Left) {
					continue
				}
			}
			sat[i] = true
		}
		if l.kind == loopOr || l.kind == loopAuto {
			return 0, rev
		}
		if l.flags&flagOneRow == 0 {
			var back bool
			orderDistinct, back = p.matchOrder(l, terms, mode, sat)
			rev |= uint64(b2i(back)) << k
		}
		if orderDistinct {
			// The terms that read only such tables, or nothing.
			distinctTabs |= l.self
			for j, u := range terms {
				if m := w.usage(u.e); !sat[j] && m&^distinctTabs == 0 && (m != 0 || exprConst(u.e, false)) {
					sat[j] = true
				}
			}
		}
	}
	if i := slices.Index(sat, false); i >= 0 {
		if orderDistinct {
			return -1, rev
		}
		return i, rev
	}
	return n, rev
}

// matchOrder is the part of wherePathSatisfiesOrderBy for the columns the
// rows of l come in the order of, those of the index and the rowid: it sets
// sat for the terms they satisfy, and returns isOrderDistinct and whether
// the loop runs backwards.
func (p *planner) matchOrder(l *wloop, terms []orderTerm, mode orderMode, sat []bool) (orderDistinct, rev bool) {
	src, ix, nKey := l.src, l.ix, 0
	orderDistinct = true
	if ix != nil {
		nKey = len(ix.Cols)
		orderDistinct = ix.Unique
	}
	if src.sub != nil {
		return false, src.matchSubOrder(terms, mode, sat)
	}
	revSet := false
	for j := 0; j <= nKey; j++ {
		once := true // bOnce: look for a term
		if j < l.nEq {
			switch _, op := l.terms[j].t.wo(l.self); {
			case op&(woNull|woIs) != 0:
				// The index may have several such rows.
				orderDistinct = false
				continue
			case op == woEq || op == woIn && mode&(minMaxMode|innerMode) != 0:
				continue
			}
			// An IN used for a later column too orders the rows by neither.
			for _, x := range l.terms[j+1 : l.nEq] {
				once = once && x.t.e != l.terms[j].t.e
			}
		}
		col, desc := -1, false
		if j < nKey {
			if desc = ix.Desc[j]; ix.Cols[j] != src.tab.RowidAlias {
				col = ix.Cols[j]
			}
		}
		var x *parse.Expr
		if col == schema.ExprCol {
			x = p.c.exprs(src, ix)[j]
		}
		if x != nil || col >= 0 && j >= l.nEq && !src.tab.Columns[col].NotNull {
			orderDistinct = false
		}
		match := -1
		for i, t := range terms {
			if sat[i] || !once {
				continue
			}
			e := skipCollateAndLikely(t.e)
			if (x == nil && isTableColumn(e, src.cur, col) || x != nil && isIndexed(e, x, src.cur)) &&
				(col == -1 || parse.EqualName(nnColl(p.c.collSeq(t.e)), ix.Colls[j])) {
				match = i
				break
			}
			if mode&(groupByMode|distinctByMode) == 0 {
				break
			}
		}
		if match >= 0 && mode&groupByMode == 0 {
			r := desc != (terms[match].flags&vdbe.OrderDesc != 0)
			if !revSet {
				rev, revSet = r, true
			} else if r != rev {
				match = -1
			}
		}
		if match >= 0 && terms[match].flags&vdbe.OrderBigNull != 0 {
			if j == l.nEq {
				l.bigNull = true
			} else {
				match = -1
			}
		}
		if match < 0 {
			if j == 0 || j < nKey {
				orderDistinct = false
			}
			break
		}
		sat[match] = true
		if col == -1 {
			// The rowid tells every row apart.
			return true, rev
		}
	}
	return orderDistinct, rev
}
