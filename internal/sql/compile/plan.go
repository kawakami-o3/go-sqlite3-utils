package compile

import (
	"fmt"
	"slices"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// Query planning for the one table, after where.c: whereShortCut, the
// candidate loops of whereLoopAddBtree (the full scan and the loops on the
// rowid of whereLoopAddBtreeIndex) and whereLoopAddOr, kept as
// whereLoopInsert keeps them, and wherePathSolver choosing one. Costs are
// LogEst values (10 times the base-2 logarithm).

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

// plannerLimit is SQLITE_QUERY_PLANNER_LIMIT plus one
// SQLITE_QUERY_PLANNER_LIMIT_INCR: the loops whereLoopInsert takes.
const plannerLimit = 20000 + 1000

type loopKind int

const (
	loopScan  loopKind = iota // full scan
	loopEq                    // rowid = X or rowid IS X (WHERE_ONEROW)
	loopIN                    // rowid IN (list) (WHERE_COLUMN_IN)
	loopRange                 // rowid range (WHERE_COLUMN_RANGE)
	loopOr                    // one search per OR alternative (WHERE_MULTI_OR)
)

// lterm is a term a loop uses (aLTerm): the term and its index in its own
// clause.
type lterm struct {
	t *term
	i int
}

// wloop is a WhereLoop.
type wloop struct {
	kind     loopKind
	eq       lterm // the =, IS or IN term, or the OR term
	btm, top lterm // the range bounds; t is nil without one
	sortIdx  int
	rRun     int
	nOut     int
	// transcons is WHERE_TRANSCONS: the equality was found through a
	// column equivalence.
	transcons bool
	// disabled is prereq = ALLBITS: whereInterstageHeuristic took the loop
	// out of the second solver pass.
	disabled bool
}

// lterms is aLTerm.
func (l *wloop) lterms() []lterm {
	var r []lterm
	for _, x := range []lterm{l.eq, l.btm, l.top} {
		if x.t != nil {
			r = append(r, x)
		}
	}
	return r
}

// constraint reports WHERE_CONSTRAINT (a WHERE_COLUMN_* flag).
func (l *wloop) constraint() bool {
	return l.kind == loopEq || l.kind == loopIN || l.kind == loopRange
}

// wherePlan is what sqlite3WhereBegin decides before it codes the loop.
type wherePlan struct {
	loop     *wloop // nil without a table
	nOBSat   int    // ORDER BY terms the loop delivers in order
	rev      bool   // revMask: the loop runs backwards
	distinct int    // WHERE_DISTINCT_*, for a DISTINCT
	// sorted is WhereInfo.sorted: with sortByGroup, the loop delivers the
	// rows in the order of the terms, their directions included.
	sorted bool
	// ordered is bOrderedInnerLoop of a min() or max() loop: the first row
	// has the result.
	ordered bool
}

// orderMode is how the ORDER BY of a plan may be satisfied, after the
// WHERE_GROUPBY, WHERE_DISTINCTBY and WHERE_ORDERBY_MIN / _MAX flags; 0 is
// an ORDER BY.
type orderMode int

const (
	groupByMode    orderMode = 1 << iota // terms in any order and direction
	distinctByMode                       // terms in any order
	minMaxMode                           // a rowid IN the loop uses satisfies the rowid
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
}

// orCost is a WhereOrSet of one table: at most one entry.
type orCost struct {
	n          int
	rRun, nOut int
}

// insert is whereOrInsert.
func (s *orCost) insert(rRun, nOut int) {
	switch {
	case s.n == 0:
		s.n, s.rRun, s.nOut = 1, rRun, nOut
	case rRun <= s.rRun:
		s.rRun = rRun
		if s.nOut > nOut {
			s.nOut = nOut
		}
	}
}

// planner is a WhereLoopBuilder with the parts of the WhereInfo it reads.
type planner struct {
	c        *compiler
	w        *whereClause // the top-level clause
	orderBy  []orderTerm  // pWInfo->pOrderBy (for a DISTINCT, maybe the result columns)
	mode     orderMode
	want     bool // WHERE_WANT_DISTINCT
	useLimit bool // WHERE_USE_LIMIT
	iLimit   int
	nCols    int
	loops    []*wloop // pWInfo->pLoops, in list order
	orSet    *orCost  // pOrSet: in an OR alternative, only costs are kept
	nInsert  int
}

// plan is the planning part of sqlite3WhereBegin for w over c.tab.
func (c *compiler) plan(w *whereClause, r planReq) *wherePlan {
	pl := &wherePlan{}
	orderBy := r.orderBy
	want := r.distinct != nil
	if len(orderBy) >= bms {
		// Too long to optimize: no ORDER BY, and no WHERE_WANT_DISTINCT.
		orderBy, want = nil, false
		if r.distinct != nil {
			pl.distinct = distinctUnordered
		}
	}
	if c.tab == nil {
		pl.nOBSat = len(orderBy)
		if want {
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
	p := &planner{c: c, w: w, orderBy: orderBy, mode: r.mode, want: want, nCols: r.nCols}
	if want {
		pl.distinct = distinctUnordered
		if distinctRedundant(r.distinct) {
			pl.distinct = distinctUnique
		} else if orderBy == nil {
			p.orderBy, p.mode = r.distinct, distinctByMode
		}
	}
	if r.limit != nil {
		// computeLimitRegisters: a LIMIT that is a positive integer sets
		// SF_FixedLimit, and nSelectRow to its LogEst.
		if n, ok := exprIsInteger(r.limit.Left); ok && n > 0 && 320 > logEst(uint64(n)) {
			p.useLimit, p.iLimit = true, logEst(uint64(n))
		}
	}
	if h, ok := w.shortCut(); ok && !r.orSub {
		pl.loop = &wloop{kind: loopEq, eq: lterm{&w.terms[h.i], h.i}, rRun: 33, nOut: 1, transcons: h.equiv}
		pl.nOBSat = len(orderBy)
		if want {
			pl.distinct = distinctUnique
		}
		return pl
	}
	p.addBtree(w)
	p.addOr(w)
	if p.nInsert > plannerLimit {
		c.setUnsupported(fmt.Errorf("unsupported: WHERE beyond the query planner limit"))
	}
	if c.analyzed {
		for _, l := range p.loops {
			if l.kind == loopIN || l.kind == loopOr {
				// sqlite_stat1 changes the table's row estimate.
				c.setUnsupported(fmt.Errorf("unsupported: rowid IN or OR with ANALYZE statistics"))
			}
		}
	}
	best, isOrdered, rev := p.solve(0)
	if p.orderBy != nil {
		// whereInterstageHeuristic: after an equality or IN loop, the
		// loops without a constraint are left out of the second pass.
		if best.kind == loopEq || best.kind == loopIN {
			for _, l := range p.loops {
				if !l.constraint() {
					l.disabled = true
				}
			}
		}
		nRowEst := best.nOut + 1
		if best.nOut < 0 {
			nRowEst = 1
		}
		best, isOrdered, rev = p.solve(nRowEst)
		if p.want && p.mode&distinctByMode == 0 && pl.distinct == distinctUnordered {
			if n, _ := p.orderedBy(best, r.distinct, distinctByMode); n == len(r.distinct) {
				pl.distinct = distinctOrdered
			}
		}
		pl.nOBSat = max(isOrdered, 0)
		if p.mode&distinctByMode != 0 {
			if isOrdered == len(p.orderBy) {
				pl.distinct = distinctOrdered
			}
		} else {
			pl.rev = rev
			pl.ordered = p.mode&minMaxMode != 0 && isOrdered == 1
		}
		if r.sortByGroup && isOrdered == len(p.orderBy) {
			if n, rev := p.orderedBy(best, p.orderBy, 0); n == len(p.orderBy) {
				pl.sorted, pl.rev = true, rev
			}
		}
	}
	pl.loop = best
	return pl
}

// setUnsupported keeps the first refusal.
func (c *compiler) setUnsupported(err error) {
	if c.unsupported == nil {
		c.unsupported = err
	}
}

// distinctRedundant is isDistinctRedundant for the one table: the rowid
// among the result columns. (A UNIQUE index the query might use is
// refused by checkIndexes.)
func distinctRedundant(dterms []orderTerm) bool {
	for _, t := range dterms {
		if x := skipCollate(t.e); x.Op == parse.OpColumn && x.ColIdx < 0 {
			return true
		}
	}
	return false
}

// shortCut is the term whereShortCut takes: the first rowid = X or rowid
// IS X whose X reads no table, following equivalences.
func (w *whereClause) shortCut() (scanHit, bool) {
	if hits := w.scanRowid(woEq | woIs); len(hits) > 0 {
		return hits[0], true
	}
	return scanHit{}, false
}

// insert is whereLoopInsert with whereLoopFindLesser.
func (p *planner) insert(l *wloop) {
	p.nInsert++
	if p.orSet != nil {
		if l.kind != loopScan {
			p.orSet.insert(l.rRun, l.nOut)
		}
		return
	}
	for i, x := range p.loops {
		if x.sortIdx != l.sortIdx {
			continue
		}
		if x.rRun <= l.rRun && x.nOut <= l.nOut {
			return
		}
		if x.rRun >= l.rRun && x.nOut >= l.nOut {
			p.loops[i] = l
			// Delete the later loops the new one is better than, up to
			// one that is as good.
			rest := p.loops[:i+1]
			k := i + 1
			for ; k < len(p.loops); k++ {
				y := p.loops[k]
				if y.sortIdx == l.sortIdx {
					if y.rRun <= l.rRun && y.nOut <= l.nOut {
						break
					}
					if y.rRun >= l.rRun && y.nOut >= l.nOut {
						continue
					}
				}
				rest = append(rest, y)
			}
			p.loops = append(rest, p.loops[k:]...)
			return
		}
	}
	p.loops = append(p.loops, l)
}

// sortIdx is iSortIdx of the loops on the table: 1 when
// indexMightHelpWithOrderBy holds for the rowid.
func (p *planner) sortIdx() int {
	for _, t := range p.orderBy {
		if x := skipCollate(t.e); x.Op == parse.OpColumn && x.ColIdx < 0 {
			return 1
		}
	}
	return 0
}

// addBtree is whereLoopAddBtree for the table without an index on the
// clause wc: the full scan, then the loops on the rowid.
func (p *planner) addBtree(wc *whereClause) {
	sortIdx := p.sortIdx()
	l := &wloop{kind: loopScan, sortIdx: sortIdx, rRun: rowLogEst + 16, nOut: rowLogEst}
	p.outputAdjust(wc, l)
	p.insert(l)
	p.addRowid(wc, sortIdx, lterm{})
}

// Operator classes of rowid terms (WO_*).
const (
	woEq = 1 << iota
	woIs
	woIn
	woGt
	woGe
	woLt
	woLe
)

// woOf is the column on the left of a term and its WO_* class among those
// of a rowid loop, 0 when a rowid loop cannot use it: not a comparison of
// the column (or only WO_EQUIV), an IS NULL (the rowid is never NULL), or
// a right side that reads the table (prereqRight).
func woOf(t *term) (int, int) {
	e := t.e
	if e == nil || !t.leftCol || !t.single {
		return 0, 0
	}
	left := skipCollate(e.Left)
	col := left.ColIdx
	if e.Op == parse.OpIn {
		if listUsesTable(e.List) {
			return col, 0
		}
		return col, woIn
	}
	if usesTable(e.Right) {
		return col, 0
	}
	switch e.Op {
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
	}
	return col, 0
}

// scanHit is a term whereScanNext returns for the rowid: the term, its
// index in its clause, its WO_* class, and whether it was reached through
// a column equivalence (iEquiv > 1).
type scanHit struct {
	wc    *whereClause
	i     int
	op    int
	equiv bool
}

// scanRowid is whereScanInit and whereScanNext for the rowid with the
// operators mask, over w and the clauses outside it, leaving out the terms
// whose right side reads the table: the terms on the rowid, then those on
// each column found equal to it (an = or IS with WO_EQUIV on a column
// already in the list), up to ten columns.
func (w *whereClause) scanRowid(mask int) []scanHit {
	equiv := []int{-1}
	var hits []scanHit
	for k := 0; k < len(equiv); k++ {
		for x := w; x != nil; x = x.outer {
			for i := range x.terms {
				t := &x.terms[i]
				if t.e == nil || !t.leftCol || skipCollate(t.e.Left).ColIdx != equiv[k] {
					continue
				}
				if t.equiv && len(equiv) < 11 {
					if r := skipCollate(t.e.Right); r.Op == parse.OpColumn && r.Fixed == nil && !slices.Contains(equiv, r.ColIdx) {
						equiv = append(equiv, r.ColIdx)
					}
				}
				_, op := woOf(t)
				if op&mask == 0 {
					continue
				}
				// An = or IS whose right side is the rowid itself, even one
				// constant propagation fixed (rowid = rowid AND rowid = 1).
				if op&(woEq|woIs) != 0 && t.e.Right.Op == parse.OpColumn && t.e.Right.ColIdx == equiv[0] {
					continue
				}
				hits = append(hits, scanHit{x, i, op, k > 0})
			}
		}
	}
	return hits
}

// addRowid is whereLoopAddBtreeIndex on the rowid: each term of wc and the
// clauses outside it (whereScanNext) gives a loop; a lower bound btm
// already taken limits it to the upper bounds.
func (p *planner) addRowid(wc *whereClause, sortIdx int, btm lterm) {
	mask := woEq | woIs | woIn | woGt | woGe | woLt | woLe
	if btm.t != nil {
		mask = woLt | woLe
	}
	rLogSize := estLog(rowLogEst)
	for _, h := range wc.scanRowid(mask) {
		x, i, op := h.wc, h.i, h.op
		t := &x.terms[i]
		if t.likeOpt && op == woLt {
			continue // the upper bound of a LIKE range comes with its lower
		}
		l := &wloop{sortIdx: sortIdx}
		nIn := 0
		switch op {
		case woEq, woIs, woIn:
			l.kind, l.eq = loopEq, lterm{t, i}
			if op == woIn {
				l.kind = loopIN
				nIn = logEst(uint64(len(t.e.List)))
			} else {
				l.transcons = h.equiv
			}
			// The rows of one rowid: rSize + (0 - rSize).
			l.nOut = 0
		case woGt, woGe:
			l.kind, l.btm = loopRange, lterm{t, i}
			if t.likeOpt {
				l.top = lterm{&x.terms[i+1], i + 1}
			}
			l.nOut = rangeOut(true, l.top.t != nil)
		default:
			l.kind, l.btm, l.top = loopRange, btm, lterm{t, i}
			l.nOut = rangeOut(btm.t != nil, true)
		}
		l.rRun = logEstAdd(rLogSize, l.nOut+16) + nIn
		l.nOut += nIn
		p.outputAdjust(wc, l)
		p.insert(l)
		if l.kind == loopRange && l.top.t == nil {
			p.addRowid(wc, sortIdx, l.btm)
		}
	}
}

// rangeOut is the nOut of a rowid range (whereRangeScanEst without
// statistics).
func rangeOut(btm, top bool) int {
	nOut, nNew := rowLogEst, rowLogEst
	if btm {
		nNew -= 20
		nOut--
	}
	if top {
		nNew -= 20
		nOut--
	}
	if btm && top {
		nNew -= 20
	}
	if nNew < 10 {
		nNew = 10
	}
	return min(nOut, nNew)
}

// outputAdjust is whereLoopOutputAdjust: with an ORDER BY, each term of wc
// the loop does not use lowers nOut, and an equality caps it.
func (p *planner) outputAdjust(wc *whereClause, l *wloop) {
	if p.orderBy == nil {
		return
	}
	iReduce := 0
	lts := l.lterms()
	for i := range wc.terms {
		t := &wc.terms[i]
		if t.virtual || t.e == nil || !t.usesTab {
			continue
		}
		used := false
		for _, x := range lts {
			// sqlite3 compares the parent by its index in wc.
			if x.t == t || x.t.parent >= 0 && x.t.parent == i {
				used = true
			}
		}
		if used {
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
	if l.nOut > rowLogEst-iReduce {
		l.nOut = rowLogEst - iReduce
	}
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

// addOr is whereLoopAddOr: for each indexable OR term of wc, the cheapest
// loop of each alternative, summed.
func (p *planner) addOr(wc *whereClause) {
	for i := range wc.terms {
		t := &wc.terms[i]
		if t.orWc == nil || !t.indexable {
			continue
		}
		var sum orCost
		once := true
		for k := range t.orWc.terms {
			ot := &t.orWc.terms[k]
			var sub *whereClause
			switch {
			case ot.andWc != nil:
				sub = ot.andWc
			case ot.leftCol:
				sub = &whereClause{c: wc.c, terms: t.orWc.terms[k : k+1 : k+1], outer: wc}
			default:
				continue
			}
			var cur orCost
			saved := p.orSet
			p.orSet = &cur
			p.addBtree(sub)
			p.addOr(sub)
			p.orSet = saved
			if cur.n == 0 {
				sum.n = 0
				break
			}
			if once {
				sum, once = cur, false
			} else {
				sum = orCost{n: 1, rRun: logEstAdd(sum.rRun, cur.rRun), nOut: logEstAdd(sum.nOut, cur.nOut)}
			}
		}
		if sum.n > 0 {
			p.insert(&wloop{kind: loopOr, eq: lterm{t, i}, rRun: sum.rRun + 1, nOut: sum.nOut})
		}
	}
}

// solve is wherePathSolver for one table: the loop of least cost, the
// ORDER BY terms it delivers in order (-1 undecided), and whether it runs
// backwards. With nRowEst 0 the ORDER BY is ignored.
func (p *planner) solve(nRowEst int) (*wloop, int, bool) {
	nOrderBy := 0
	if p.orderBy != nil && nRowEst != 0 {
		nOrderBy = len(p.orderBy)
	}
	sortCost := map[int]int{}
	var best *wloop
	bOrdered, bRev := 0, false
	var bCost, bRow, bUnsort int
	for _, l := range p.loops {
		if l.disabled {
			continue
		}
		rUnsort := logEstAdd(l.rRun, 0)
		nOut := l.nOut
		isOrdered, rev := 0, false
		if nOrderBy > 0 {
			isOrdered, rev = p.orderedBy(l, p.orderBy, p.mode)
		}
		var rCost int
		if isOrdered >= 0 && isOrdered < nOrderBy {
			if _, ok := sortCost[isOrdered]; !ok {
				sortCost[isOrdered] = p.sortingCost(nRowEst, nOrderBy, isOrdered)
			}
			rCost = logEstAdd(rUnsort, sortCost[isOrdered]) + 3
		} else {
			rCost = rUnsort
			rUnsort -= 2
		}
		if best != nil && (bCost < rCost || bCost == rCost && (bRow < nOut || bRow == nOut && bUnsort <= rUnsort)) {
			continue
		}
		best, bOrdered, bRev = l, isOrdered, rev
		bCost, bRow, bUnsort = rCost, nOut, rUnsort
	}
	return best, bOrdered, bRev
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

// orderedBy is wherePathSatisfiesOrderBy for the path of the one loop l
// and the terms, under mode: the number of terms satisfied when all are or
// when the loop's order is not distinct, the leading terms satisfied
// otherwise, -1 when undecided; and whether the loop runs backwards.
func (p *planner) orderedBy(l *wloop, terms []orderTerm, mode orderMode) (int, bool) {
	c, w := p.c, p.w
	n := len(terms)
	if n > bms-1 {
		return 0, false
	}
	sat := make([]bool, n)
	// The terms a WHERE equality fixes.
	for i, t := range terms {
		x := skipCollate(t.e)
		if x.Op != parse.OpColumn {
			continue
		}
		wt := w.eqTerm(x.ColIdx, mode&minMaxMode != 0)
		if wt == nil || wt.e.Op == parse.OpIn && wt != l.eq.t {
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
	orderDistinct, rev := true, false
	switch l.kind {
	case loopOr:
		return 0, false
	case loopEq:
	default:
		// The rowid orders the rows; an IN loop seeks them in order.
		match := -1
		for i, t := range terms {
			if sat[i] {
				continue
			}
			if x := skipCollate(t.e); x.Op == parse.OpColumn && x.ColIdx < 0 {
				match = i
				break
			}
			if mode&(groupByMode|distinctByMode) == 0 {
				break
			}
		}
		if match >= 0 && l.kind == loopIN && terms[match].flags&vdbe.OrderBigNull != 0 {
			match = -1
		}
		if match >= 0 {
			rev = mode&groupByMode == 0 && terms[match].flags&vdbe.OrderDesc != 0
			sat[match] = true
		} else {
			orderDistinct = false
		}
	}
	if orderDistinct {
		// The terms that read only the table or nothing.
		for j, u := range terms {
			if !sat[j] && (usesTable(u.e) || exprConst(u.e, false)) {
				sat[j] = true
			}
		}
	}
	all := true
	for _, s := range sat {
		all = all && s
	}
	if all {
		return n, rev
	}
	if !orderDistinct {
		k := 0
		for k < n && sat[k] {
			k++
		}
		return k, rev
	}
	return -1, rev
}
