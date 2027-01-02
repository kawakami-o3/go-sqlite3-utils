package compile

import (
	"slices"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/fp"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// WHERE handling follows sqlite3's where.c / whereexpr.c /
// wherecode.c: the clause is split into AND terms, each term is analyzed
// (operands commuted so that a column is on the left, virtual terms added
// for BETWEEN), and plan.go chooses the loop from the rowid terms.

// term is a WhereTerm.
type term struct {
	e       *parse.Expr
	virtual bool // added by analysis; coded only through its parent
	parent  int  // index of the parent term, or -1
	nChild  int  // children not yet disabled
	coded   bool // TERM_CODED
	slice   bool // TERM_SLICE: from an =, IS or IN of row values
	rowVal  bool // WO_ROWVAL: an = or IS of row values, with a term for each element
	field   int  // iField: of an IN of row values, the element (from 1) t is for, or 0
	// prereqRight and prereqAll are the tables that the right side and all of
	// e read, as bits of whereClause.mask.
	prereqRight, prereqAll uint64
	// varSelect is TERM_VARSELECT: e has a correlated subquery.
	varSelect bool
	// equiv is WO_EQUIV: an = or IS between two columns that
	// termIsEquivalence accepts, on the term and on its commuted copy.
	equiv bool

	// truthProb is the LogEst of the probability that likely(), unlikely() or
	// likelihood() gives the term, at most 0, or 1.
	truthProb int

	// What exprAnalyze records for exprAnalyzeOrTerm:
	leftCol bool // leftCursor is set: the left side is at, of any table
	at      tabCol
	allowed bool // allowedOp(op) held when the term was analyzed
	single  bool // eOperator is one of WO_SINGLE
	eq      bool // eOperator is WO_EQ
	copied  bool // TERM_COPIED

	vnull   bool // TERM_VNULL: the x > NULL of x IS NOT NULL
	likeOpt bool // TERM_LIKEOPT: a range term of the LIKE optimization
	like    bool // TERM_LIKE: a LIKE (not GLOB) that has such terms
	// likeCond is TERM_LIKECOND: the range of an index loop makes the LIKE
	// true for a string.
	likeCond bool

	// orWc is the OR clause of an OR term (u.pOrInfo->wc), and indexable the
	// tables that every alternative offers a constraint on (WO_OR).
	orWc      *whereClause
	indexable uint64
	// andWc is the AND clause of an alternative of an OR clause that is
	// not a single comparison (WO_AND, u.pAndInfo->wc).
	andWc *whereClause
}

// whereClause is a WhereClause: the top-level AND clause (top), an OR
// alternative split on AND, or an OR term split on OR (or).
type whereClause struct {
	c *compiler
	// tabs are the tables to loop over (WhereInfo.pTabList).
	tabs  []*source
	terms []term
	nBase int // the terms from here on are virtual
	top   bool
	or    bool
	// outer is pOuter: the clause the OR term of this AND clause is in,
	// whose terms whereScanNext also visits.
	outer *whereClause
}

// newWhere is an empty WHERE clause over the tables of the FROM clause.
func (c *compiler) newWhere() *whereClause {
	w := &whereClause{c: c, top: true, tabs: c.sources()}
	if len(w.tabs) > 0 {
		// c.scope is that of another SELECT while a subquery is coded.
		first := *w.tabs[0]
		w.tabs[0] = &first
	}
	return w
}

// mask is sqlite3WhereGetMask: the bit of the table of cursor cur, 0 if it is
// not one of w.tabs.
func (w *whereClause) mask(cur int) uint64 {
	for i, src := range w.tabs {
		if src.cur == cur {
			return 1 << i
		}
	}
	return 0
}

// usage is sqlite3WhereExprUsage: the tables that e reads (a fixed column
// reads only its constant).
func (w *whereClause) usage(e *parse.Expr) uint64 {
	var m uint64
	eachNode(e, true, w.addUsage(&m))
	return m
}

func (w *whereClause) addUsage(m *uint64) func(e *parse.Expr) bool {
	return func(e *parse.Expr) bool {
		if e.Op == parse.OpColumn && e.Fixed == nil || e.Op == opIfNullRow {
			*m |= w.mask(e.Cursor)
		}
		return true
	}
}

// leftMask is the mask of leftCursor: the table of what is on the left of t.
func (w *whereClause) leftMask(t *term) uint64 {
	if !t.leftCol {
		return 0
	}
	return w.mask(t.at.cur)
}

// woAll reports eOperator & WO_ALL != 0 for term i: a comparison with a
// column on the left (WO_SINGLE), an OR term (WO_OR, indexable or not), or
// an equivalence of two columns (WO_EQUIV, which the comparison itself
// gets when both sides read the table).
func (w *whereClause) woAll(i int) bool {
	t := &w.terms[i]
	return t.single || t.orWc != nil || (t.leftCol && t.equiv)
}

// ownCol reports whether what is on the left of t is of the table of
// cursor cur (leftCursor).
func (t *term) ownCol(cur int) bool {
	return t.leftCol && t.at.cur == cur
}

// left is the left side of t, or the element of it t is for.
func (t *term) left() *parse.Expr {
	if t.field > 0 {
		return t.e.Left.List[t.field-1]
	}
	return t.e.Left
}

// comparison is the comparison of t, whose affinity and collation an index is
// to have: for an element of an IN that with the column of the SELECT.
func (t *term) comparison() *parse.Expr {
	if t.field > 0 {
		return &parse.Expr{Op: parse.OpEq, Left: t.left(), Right: t.e.Query.(*query).cols[t.field-1].Expr}
	}
	return t.e
}

// propagateConstants is sqlite3's propagateConstants (with constInsert,
// findConstInWhere and propagateConstantExprRewrite).
func (c *compiler) propagateConstants(q *query) {
	where := q.where
	// Like an outer join, a RIGHT JOIN keeps rows for which the ON clauses to its
	// left do not hold (mExcludeOn).
	exclude := parse.FlagOuterON
	if q.leftOfRight() {
		exclude = parse.FlagsON
	}
	type pair struct{ col, val *parse.Expr }
	for {
		var consts []pair
		hasAffBlob := false
		insert := func(col, val, eq *parse.Expr) {
			if col.Fixed != nil || affinity(val) != 0 {
				return
			}
			if !c.binaryCompareCollSeq(eq.Left, eq.Right).isBinary() || canReturnSubtype(val) {
				return
			}
			for _, p := range consts {
				if isColumn(p.col, col.Cursor, col.ColIdx) {
					return
				}
			}
			if affinity(col) <= byte(vdbe.AffBlob) {
				hasAffBlob = true
			}
			consts = append(consts, pair{col, val})
		}
		var find func(e *parse.Expr)
		find = func(e *parse.Expr) {
			if e.Flags&exclude != 0 {
				return
			}
			if e.Op == parse.OpAnd {
				find(e.Right)
				find(e.Left)
				return
			}
			if e.Op != parse.OpEq {
				return
			}
			if e.Right.Op == parse.OpColumn && exprConst(e.Left, false) {
				insert(e.Right, e.Left, e)
			}
			if e.Left.Op == parse.OpColumn && exprConst(e.Right, false) {
				insert(e.Left, e.Right, e)
			}
		}
		find(where)
		if len(consts) == 0 {
			return
		}
		changes := 0
		// rewriteOne reports whether e is a column (so the walk stops there).
		rewriteOne := func(e *parse.Expr, ignoreAffBlob bool) bool {
			if e.Op != parse.OpColumn {
				return false
			}
			if e.Fixed != nil || e.Flags&exclude != 0 {
				return false
			}
			for _, p := range consts {
				if p.col == e || !isColumn(p.col, e.Cursor, e.ColIdx) {
					continue
				}
				if ignoreAffBlob && affinity(p.col) <= byte(vdbe.AffBlob) {
					break
				}
				changes++
				e.Fixed = p.val.Copy()
				break
			}
			return true
		}
		var walk func(e *parse.Expr)
		walk = func(e *parse.Expr) {
			if e == nil {
				return
			}
			if hasAffBlob {
				switch e.Op {
				case parse.OpEq, parse.OpGt, parse.OpLe, parse.OpLt, parse.OpGe, parse.OpIs:
					rewriteOne(e.Left, false)
					if affinity(e.Left) != byte(vdbe.AffText) {
						rewriteOne(e.Right, false)
					}
				}
			}
			if rewriteOne(e, hasAffBlob) {
				return
			}
			if e.Op == parse.OpColumn {
				return // the constant of a fixed column has no columns
			}
			walk(e.Left)
			walk(e.Right)
			for _, x := range e.List {
				walk(x)
			}
			if q, ok := e.Query.(*query); ok {
				q.eachQuery(0, func(q *query, _ int) { q.eachExpr(walk) })
			}
		}
		walk(where)
		if changes == 0 {
			return
		}
	}
}

// split is sqlite3WhereSplit, on OR for an OR clause and on AND otherwise.
func (w *whereClause) split(e *parse.Expr) {
	op := parse.OpAnd
	if w.or {
		op = parse.OpOr
	}
	if p := skipCollateAndLikely(e); p.Op == op {
		w.split(p.Left)
		w.split(p.Right)
		return
	}
	// whereClauseInsert stores the term without a COLLATE on top.
	w.terms = append(w.terms, term{e: skipCollateAndLikely(e), parent: -1, truthProb: truthProb(e)})
	w.nBase = len(w.terms)
}

// truthProb is the truthProb of a term for e, as written.
func truthProb(e *parse.Expr) int {
	if !e.Has(parse.FlagUnlikely) {
		return 1
	}
	p := 0.9375
	switch parse.FoldName(e.Text) {
	case "unlikely":
		p = 0.0625
	case "likelihood":
		p, _, _ = fp.AtoF([]byte(e.List[1].Text))
	}
	return logEst(uint64(p*(1<<27))) - logEst(1<<27)
}

// add inserts a virtual term; with parent >= 0 it is marked as that term's
// child (markTermAsChild).
func (w *whereClause) add(e *parse.Expr, parent int) int {
	w.terms = append(w.terms, term{e: skipCollateAndLikely(e), virtual: true, parent: parent, truthProb: truthProb(e)})
	if parent >= 0 {
		w.terms[len(w.terms)-1].truthProb = w.terms[parent].truthProb
		w.terms[parent].nChild++
	}
	return len(w.terms) - 1
}

// commute is exprCommute.
func (w *whereClause) commute(e *parse.Expr) {
	c := w.c
	if vectorSize(e.Left) > 1 || c.binaryCompareCollSeq(e.Left, e.Right) != c.binaryCompareCollSeq(e.Right, e.Left) {
		e.Flags ^= parse.FlagCommuted
	}
	e.Left, e.Right = e.Right, e.Left
	switch e.Op {
	case parse.OpGt:
		e.Op = parse.OpLt
	case parse.OpLt:
		e.Op = parse.OpGt
	case parse.OpGe:
		e.Op = parse.OpLe
	case parse.OpLe:
		e.Op = parse.OpGe
	}
}

// compared is exprMightBeIndexed for the operand e of op: the column it is, or
// schema.ExprCol for an expression that a table has an index on. Of a row value in
// an inequality the first element counts.
func (w *whereClause) compared(e *parse.Expr, op parse.Op) (tabCol, bool) {
	if e != nil && e.Op == parse.OpVector && (op == parse.OpLt || op == parse.OpLe || op == parse.OpGt || op == parse.OpGe) {
		e = e.List[0]
	}
	if e == nil {
		return tabCol{}, false
	}
	if e.Op == parse.OpColumn {
		return tabCol{e.Cursor, e.ColIdx}, true
	}
	for _, src := range w.tabs {
		for _, ix := range src.tab.Indexes {
			for _, x := range w.c.exprs(src, ix) {
				if isIndexed(e, x, src.cur) && !exprConst(x, false) {
					return tabCol{src.cur, schema.ExprCol}, true
				}
			}
		}
	}
	return tabCol{}, false
}

// allowedOp is allowedOp, for the operators in scope.
func allowedOp(op parse.Op) bool {
	switch op {
	case parse.OpEq, parse.OpLt, parse.OpLe, parse.OpGt, parse.OpGe, parse.OpIs, parse.OpIsNull, parse.OpIn:
		return true
	}
	return false
}

// inUsage is usage for the list or the SELECT of the IN e
// (sqlite3WhereExprListUsage, exprSelectUsage).
func (w *whereClause) inUsage(e *parse.Expr) uint64 {
	var m uint64
	if q, ok := e.Query.(*query); ok {
		q.eachNode(w.addUsage(&m))
	}
	for _, x := range e.List {
		m |= w.usage(x)
	}
	return m
}

// derived is transferJoinMarkings: ne, which follows from the term e, is of the
// same ON clause.
func derived(ne, e *parse.Expr) *parse.Expr {
	if on := e.Flags & parse.FlagsON; on != 0 {
		ne.Flags |= on
		ne.Join = e.Join
	}
	return ne
}

// analyze is exprAnalyze for term i. A term of the ON clause of an outer join
// counts as one that reads the table on the right, so that it is tested in that
// loop, and its right side as one that reads all those before (extraRight), so
// that it is no search of their rows.
func (w *whereClause) analyze(i int) error {
	var extraRight uint64
	defer func() { w.terms[i].prereqRight |= extraRight }()
restart:
	t := &w.terms[i]
	e := t.e
	t.prereqAll, t.prereqRight = w.usage(e), w.usage(e.Right)
	outerON := e.Has(parse.FlagOuterON)
	if outerON {
		x := w.mask(e.Join)
		t.prereqAll |= x
		extraRight = x - 1
	}
	prereqAll := t.prereqAll
	t.varSelect = !eachNode(e, true, func(x *parse.Expr) bool {
		q, ok := x.Query.(*query)
		// sqlite3 looks into an IN that is the term, not at it.
		return !ok || !q.correlated || x == e && e.Op == parse.OpIn
	})
	t.leftCol, t.allowed, t.single, t.eq = false, allowedOp(e.Op), false, false
	t.equiv, t.orWc, t.indexable = false, nil, 0
	switch e.Op {
	case parse.OpEq, parse.OpLt, parse.OpLe, parse.OpGt, parse.OpGe, parse.OpIs, parse.OpIsNull:
		left, right := skipCollate(e.Left), skipCollate(e.Right)
		prereqLeft := w.usage(e.Left)
		// Both sides reading a table leaves only WO_EQUIV in opMask, which
		// is not one of WO_SINGLE.
		opAll := prereqLeft&t.prereqRight == 0
		at, leftCol := w.compared(left, e.Op)
		if leftCol {
			t.leftCol, t.at, t.single, t.eq = true, at, opAll, opAll && e.Op == parse.OpEq
		}
		if at, ok := w.compared(right, e.Op); ok && right.Fixed == nil {
			n, dup := i, e
			equiv := false
			if leftCol {
				dup = e.Copy()
				w.terms[i].copied = true
				equiv = w.termIsEquivalence(e)
				w.terms[i].equiv = equiv
				n = w.add(dup, i)
			}
			w.commute(dup)
			nt := &w.terms[n]
			nt.prereqRight, nt.prereqAll = prereqLeft|extraRight, prereqAll
			nt.leftCol, nt.at, nt.allowed, nt.single, nt.eq = true, at, true, opAll, opAll && dup.Op == parse.OpEq
			nt.equiv = equiv
		} else if e.Op == parse.OpIsNull && !outerON && !canBeNull(left) {
			// Only the operator changes: a copy of the term, in a branch of
			// an OR loop, still reads the table by its left side.
			*e = parse.Expr{Op: parse.OpTrueFalse, Text: "false", Left: e.Left, Flags: parse.FlagIsFalse | e.Flags&parse.FlagsON, Join: e.Join, Pos: e.Pos, End: e.End}
			// eOperator 0: no longer a constraint on the column.
			t.prereqAll, t.single, t.allowed, t.leftCol = 0, false, false, false
		}
		if n := vectorSize(e.Left); n > 1 && n == vectorSize(e.Right) && (e.Op == parse.OpEq || e.Op == parse.OpIs) && !w.or &&
			(e.Left.Op != parse.OpSelect || e.Right.Op != parse.OpSelect) {
			// A term for each element takes the place of this one.
			for k := range n {
				x := derived(w.c.newNode(parse.Expr{Op: e.Op, Left: fieldExpr(e.Left, k), Right: fieldExpr(e.Right, k)}), e)
				w.terms = append(w.terms, term{e: x, parent: -1, slice: true, truthProb: 1})
				w.nBase = len(w.terms)
				if err := w.analyze(len(w.terms) - 1); err != nil {
					return err
				}
			}
			w.terms[i].coded, w.terms[i].virtual, w.terms[i].rowVal = true, true, true
		}
	case parse.OpIn:
		if !w.c.checkIN(e) {
			return nil // the other terms are still analyzed
		}
		t.prereqRight = w.inUsage(e)
		// exprAnalyze: what is on the left makes a WO_IN term, unless the
		// list reads the table too (opMask WO_EQUIV).
		left := skipCollate(e.Left)
		if t.field > 0 {
			left = left.List[t.field-1]
		}
		if at, ok := w.compared(left, e.Op); ok {
			t.leftCol, t.at, t.single = true, at, w.usage(e.Left)&t.prereqRight == 0
		}
		// A term for each element, all of the same expression. This one is
		// not tested if an index does it for all of them.
		q, ok := e.Query.(*query)
		if n := vectorSize(e.Left); ok && t.field == 0 && e.Left.Op == parse.OpVector && (q.prior == nil || q.sel.Values) && !q.minMaxAgg && !w.or && n <= 255 {
			for k := range n {
				nt := &w.terms[w.add(e, i)]
				nt.slice, nt.field = true, k+1
				if err := w.analyze(len(w.terms) - 1); err != nil {
					return err
				}
			}
		}
	case parse.OpNotNull:
		if l := e.Left; l.Op == parse.OpColumn && l.ColIdx >= 0 && !outerON {
			// x > NULL, for a search of an index on x.
			nt := &w.terms[w.add(&parse.Expr{Op: parse.OpGt, Left: l.Copy(), Right: &parse.Expr{Op: parse.OpNull}}, i)]
			nt.vnull, nt.leftCol, nt.at, nt.allowed, nt.single = true, true, tabCol{l.Cursor, l.ColIdx}, true, true
			nt.prereqAll = w.usage(l)
		}
	case parse.OpFunction:
		if !w.or {
			if err := w.likeTerms(i); err != nil {
				return err
			}
		}
	case parse.OpBetween:
		if w.or {
			break
		}
		for k, op := range []parse.Op{parse.OpGe, parse.OpLe} {
			ne := derived(w.c.newNode(parse.Expr{Op: op, Left: e.Left.Copy(), Right: e.List[k].Copy()}), e)
			if err := w.analyze(w.add(ne, i)); err != nil {
				return err
			}
		}
	case parse.OpOr:
		if hasCollate(e) {
			break
		}
		if alt := simplifiedAndOr(e); alt != e {
			t.e = skipCollateAndLikely(alt)
			goto restart
		}
		if err := w.orTerm(i); err != nil {
			return err
		}
	}
	return nil
}

// analyzeAll is sqlite3WhereExprAnalyze: the terms from the last to the
// first.
func (w *whereClause) analyzeAll() error {
	for i := len(w.terms) - 1; i >= 0; i-- {
		if err := w.analyze(i); err != nil {
			return err
		}
	}
	return nil
}

// orTerm is exprAnalyzeOrTerm for the OR term i. Its visible effect is on
// the expression tree: analyzing the alternatives commutes comparisons in
// place (a constant on the left goes to the right) and turns IS NULL of a
// column that cannot be NULL into false. Which alternatives are analyzed
// depends on the indexable mask, which drops to empty at the first
// alternative that offers no table constraint; the alternatives after it
// are left as written.
func (w *whereClause) orTerm(i int) error {
	orWc := &whereClause{c: w.c, tabs: w.tabs, or: true, outer: w}
	orWc.split(w.terms[i].e)
	if err := orWc.analyzeAll(); err != nil {
		return err
	}
	indexable, chngToIN := ^uint64(0), ^uint64(0)
	n := len(orWc.terms)
	// The terms of each alternative for whereNthSubterm: the alternative
	// itself, or the terms of its AND clause (WO_AND).
	subterms := make([][]term, n)
	for k := 0; k < n; k++ {
		subterms[k] = []term{orWc.terms[k]}
	}
	for k := 0; k < n && indexable != 0; k++ {
		ot := orWc.terms[k]
		switch {
		case !ot.single:
			chngToIN = 0
			andWc := &whereClause{c: w.c, tabs: w.tabs, outer: w}
			andWc.split(ot.e)
			if err := andWc.analyzeAll(); err != nil {
				return err
			}
			orWc.terms[k].andWc = andWc
			if ot.virtual {
				// A virtual term of an OR clause is the commuted copy of a
				// comparison of two columns, whose left side is a column:
				// its analysis has no effect on the tree, and it leaves
				// the mask as it is.
				continue
			}
			subterms[k] = andWc.terms
			b := uint64(0)
			for i := range andWc.terms {
				if at := &andWc.terms[i]; at.allowed {
					b |= w.leftMask(at)
				}
			}
			indexable &= b
		case ot.copied:
		default:
			// The commuted copy of a comparison counts for both sides.
			b := w.leftMask(&ot)
			if ot.virtual {
				b |= w.leftMask(&orWc.terms[ot.parent])
			}
			indexable &= b
			if !ot.eq {
				b = 0
			}
			chngToIN &= b
		}
	}
	// Case 2 for a two-way OR: whereCombineDisjuncts on each pair of
	// subterms.
	if indexable != 0 && n == 2 {
		for _, one := range subterms[0] {
			for _, two := range subterms[1] {
				if err := w.combineDisjuncts(one, two); err != nil {
					return err
				}
			}
		}
	}
	w.terms[i].orWc, w.terms[i].indexable = orWc, indexable
	if chngToIN != 0 {
		if in := w.orToIN(orWc, chngToIN); in != nil {
			if err := w.analyze(w.add(derived(in, w.terms[i].e), i)); err != nil {
				return err
			}
		}
	}
	return nil
}

// disjunctOps are the operators whereCombineDisjuncts combines, with
// their WO_* bits.
var disjunctOps = map[parse.Op]int{parse.OpEq: 1, parse.OpLt: 2, parse.OpLe: 4, parse.OpGt: 8, parse.OpGe: 16}

// combineDisjuncts is whereCombineDisjuncts: for subterms A op B and
// A op' B of a two-way OR whose operators are compatible (x<y OR x=y,
// x=y OR x=y), a virtual term A op B with the combined operator is
// added to w and analyzed.
func (w *whereClause) combineDisjuncts(one, two term) error {
	if one.vnull || two.vnull || !one.single || !two.single {
		return nil // TERM_VNULL, or not one of WO_EQ ... WO_GE
	}
	if one.equiv || two.equiv {
		return nil // WO_EQUIV is not one of the operators below
	}
	m1, ok1 := disjunctOps[one.e.Op]
	m2, ok2 := disjunctOps[two.e.Op]
	if !ok1 || !ok2 {
		return nil
	}
	const eq, lt, le, gt, ge = 1, 2, 4, 8, 16
	eOp := m1 | m2
	if eOp&(eq|lt|le) != eOp && eOp&(eq|gt|ge) != eOp {
		return nil
	}
	a, b := one.e, two.e
	if exprCompare(a.Left, b.Left) != 0 || exprCompare(a.Right, b.Right) != 0 {
		return nil
	}
	if a.Flags&parse.FlagCommuted != b.Flags&parse.FlagCommuted {
		return nil
	}
	if eOp&(eOp-1) != 0 {
		if eOp&(lt|le) != 0 {
			eOp = le
		} else {
			eOp = ge
		}
	}
	ne := a.Copy()
	for op, m := range disjunctOps {
		if m == eOp {
			ne.Op = op
		}
	}
	return w.analyze(w.add(ne, -1))
}

// orToIN is the IN term exprAnalyzeOrTerm makes of the OR clause, whose
// alternatives are all column = value, or nil: the same column on the left
// of every alternative, the affinities agreeing, and the same collating
// sequence for every comparison. The list holds copies of the right sides
// in order; the left side is a copy of the first, under a COLLATE when its
// own collation is not the comparison's. The column is one of the tables tabs.
func (w *whereClause) orToIN(orWc *whereClause, tabs uint64) *parse.Expr {
	var in []*parse.Expr // the alternatives with the column on the left
	var col *term        // the first of them
	// Both sides of the first alternative may be columns of tabs: the second
	// try is with the column of another table.
	for try := 0; try < 2 && in == nil; try++ {
		i := slices.IndexFunc(orWc.terms, func(t term) bool {
			return w.leftMask(&t)&tabs != 0 && (col == nil || !t.ownCol(col.at.cur))
		})
		if i < 0 {
			return nil
		}
		col = &orWc.terms[i]
		for _, t := range orWc.terms[i:] {
			if !t.ownCol(col.at.cur) {
				continue
			}
			if aff := affinity(t.e.Right); t.at != col.at || t.at.col == schema.ExprCol && exprCompare(t.e.Left, col.e.Left) != 0 || aff != 0 && aff != affinity(t.e.Left) {
				in = nil
				break
			}
			in = append(in, t.e)
		}
	}
	if in == nil {
		return nil
	}
	first, coll := in[0], w.c.compareCollSeq(in[0])
	var list []*parse.Expr
	for _, e := range in {
		if !parse.EqualName(w.c.compareCollSeq(e).name, coll.name) {
			return nil
		}
		list = append(list, e.Right.Copy())
	}
	left := first.Left.Copy()
	if coll.name != "" && !parse.EqualName(w.c.collSeq(left).name, coll.name) {
		left = &parse.Expr{Op: parse.OpCollate, Text: coll.name, Left: left, Flags: parse.FlagCollate, Pos: left.Pos, End: left.End}
	}
	return &parse.Expr{Op: parse.OpIn, Left: left, List: list, Flags: left.Flags & parse.FlagPropagate, Pos: first.Pos, End: first.End}
}

// compareCollSeq is sqlite3ExprCompareCollSeq.
func (c *compiler) compareCollSeq(e *parse.Expr) collation {
	if e.Flags&parse.FlagCommuted != 0 {
		return c.binaryCompareCollSeq(e.Right, e.Left)
	}
	return c.binaryCompareCollSeq(e.Left, e.Right)
}

// likeTerms is the LIKE optimization of exprAnalyze for term i, a LIKE or
// GLOB call with a constant prefix: the range terms
// left COLLATE BINARY|NOCASE >= prefix and left COLLATE ... < prefix+1.
// On the rowid they make a rowid range; on another column they matter only
// to exprAnalyzeOrTerm. When the pattern is the prefix followed by one
// wildcard the terms are the call's children, so coding both disables a
// GLOB; a LIKE is still tested (TERM_LIKECOND, see disable).
func (w *whereClause) likeTerms(i int) error {
	e := w.terms[i].e
	lo, complete, ok := likePrefix(e)
	if !ok || lo == "" {
		return nil
	}
	noCase := parse.EqualName(e.Text, "like")
	b1, b2 := []byte(lo), []byte(lo)
	if noCase {
		w.terms[i].like = true
		for k, ch := range b1 {
			b1[k] = upper(ch)
			b2[k] = lower(ch)
		}
	}
	// Increment the last character of the upper bound, carrying out of
	// UTF-8 continuation bytes.
	k := len(b2) - 1
	if noCase {
		if b2[k] == '@' {
			complete = false
		}
		b2[k] = lower(b2[k])
	}
	for b2[k] == 0xBF && k > 0 {
		b2[k] = 0x80
		k--
	}
	b2[k]++
	coll := "BINARY"
	if noCase {
		coll = "NOCASE"
	}
	parent := -1
	if complete {
		parent = i
	}
	left := e.List[1]
	var idx [2]int
	for n, b := range []struct {
		op parse.Op
		s  []byte
	}{{parse.OpGe, b1}, {parse.OpLt, b2}} {
		l := &parse.Expr{Op: parse.OpCollate, Text: coll, Left: left.Copy(), Flags: parse.FlagCollate}
		ne := &parse.Expr{Op: b.op, Flags: parse.FlagCollate, Left: l, Right: &parse.Expr{Op: parse.OpString, Text: string(b.s)}}
		idx[n] = w.add(derived(ne, e), parent)
		w.terms[idx[n]].likeOpt = true
	}
	for _, n := range idx {
		if err := w.analyze(n); err != nil {
			return err
		}
	}
	return nil
}

func upper(c byte) byte {
	if c >= 'a' && c <= 'z' {
		return c - 'a' + 'A'
	}
	return c
}

func lower(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c - 'A' + 'a'
	}
	return c
}

// likePrefix is isLikeOrGlob for the LIKE / GLOB call e: the pattern's
// constant prefix with escapes removed, and whether the pattern is that
// prefix followed by one many-character wildcard (complete).
func likePrefix(e *parse.Expr) (prefix string, complete, ok bool) {
	var wc [4]byte
	switch parse.FoldName(e.Text) {
	case "like":
		wc = [4]byte{'%', '_', 0, 0}
	case "glob":
		wc = [4]byte{'*', '?', '[', 0}
	default:
		return "", false, false
	}
	if len(e.List) < 2 {
		return "", false, false
	}
	if len(e.List) > 2 {
		esc := e.List[2]
		if esc.Op != parse.OpString {
			return "", false, false
		}
		z := cstring(esc.Text)
		if len(z) != 1 || z[0] == wc[0] || z[0] == wc[1] {
			return "", false, false
		}
		wc[3] = z[0]
	}
	pat := skipCollate(e.List[0])
	if pat.Op != parse.OpString {
		return "", false, false
	}
	z := []byte(cstring(pat.Text))
	at := func(i int) byte {
		if i < len(z) {
			return z[i]
		}
		return 0
	}
	cnt := 0
	var ch byte
	for {
		ch = at(cnt)
		if ch == 0 || ch == wc[0] || ch == wc[1] || ch == wc[2] {
			break
		}
		cnt++
		if ch == wc[3] && at(cnt) > 0 && at(cnt) < 0x80 {
			cnt++
		} else if ch >= 0x80 {
			r, next := vdbe.UTF8Read(z, cnt-1)
			if ch == 0xff || r == 0xfffd {
				cnt--
				break
			}
			cnt = next
		}
	}
	if !(cnt > 1 || cnt > 0 && z[0] != wc[3]) || z[cnt-1] == 255 {
		return "", false, false
	}
	complete = ch == wc[0] && at(cnt+1) == 0
	pre := make([]byte, 0, cnt)
	for k := 0; k < cnt; k++ {
		if z[k] == wc[3] {
			k++
		}
		if k >= cnt {
			pre = append(pre, 0) // the terminator, as sqlite3 copies it
			break
		}
		pre = append(pre, z[k])
	}
	// sqlite3AtoF reads up to the terminator.
	atoF := func(b []byte) bool {
		_, _, ok := fp.AtoF([]byte(cstring(string(b))))
		return ok
	}
	left := e.List[1]
	if left.Op != parse.OpColumn || affinity(left) != byte(vdbe.AffText) {
		isNum := atoF(pre)
		if !isNum {
			if len(pre) == 1 && pre[0] == '-' {
				isNum = true
			} else {
				pre[len(pre)-1]++
				isNum = atoF(pre)
				pre[len(pre)-1]--
			}
		}
		if isNum {
			return "", false, false
		}
	}
	return cstring(string(pre)), complete, true
}

// cstring is s up to its first NUL, as sqlite3 reads a token.
func cstring(s string) string {
	if i := strings.IndexByte(s, 0); i >= 0 {
		return s[:i]
	}
	return s
}

// disable is disableTerm. A LIKE reached through its range terms gets
// TERM_LIKECOND instead of TERM_CODED, and is still tested, in an index loop
// only on the pass over the BLOBs: a range holds strings and BLOBs alike, which
// the LIKE tells apart. A term that reads a table whose loop is inside that of l
// stays, and so does one that is not of the ON clause of a LEFT JOIN with the
// loop l: it is for the row of NULLs too.
func (w *whereClause) disable(l *whereLevel, i int) {
	for nLoop := 0; !w.terms[i].coded && w.terms[i].prereqAll&l.notReady == 0 &&
		(l.leftJoin == 0 || w.terms[i].e.Has(parse.FlagOuterON)); nLoop++ {
		if nLoop > 0 && w.terms[i].like {
			w.terms[i].likeCond = true
			return
		}
		w.terms[i].coded = true
		p := w.terms[i].parent
		if p < 0 {
			return
		}
		w.terms[p].nChild--
		if w.terms[p].nChild != 0 {
			return
		}
		i = p
	}
}
