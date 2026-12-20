package compile

import (
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/fp"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// WHERE handling for one table follows sqlite3's where.c / whereexpr.c /
// wherecode.c: the clause is split into AND terms, each term is analyzed
// (operands commuted so that a column is on the left, virtual terms added
// for BETWEEN), and plan.go chooses the loop from the rowid terms.

// term is a WhereTerm.
type term struct {
	e        *parse.Expr
	virtual  bool // added by analysis; coded only through its parent
	parent   int  // index of the parent term, or -1
	nChild   int  // children not yet disabled
	coded    bool // TERM_CODED
	usesTab  bool // prereqAll != 0
	rowidOp  parse.Op
	isRowidC bool // usable as a rowid constraint: rowid <op> <no table>

	// What exprAnalyze records for exprAnalyzeOrTerm, with the table being
	// the only cursor:
	leftCol bool // leftCursor is the table
	allowed bool // allowedOp(op) held when the term was analyzed
	single  bool // eOperator is one of WO_SINGLE
	eq      bool // eOperator is WO_EQ
	copied  bool // TERM_COPIED

	likeOpt bool // TERM_LIKEOPT: a range term of the LIKE optimization
	like    bool // TERM_LIKE: a LIKE (not GLOB) that has such terms

	// rowidIN marks x IN (list) with the rowid as x: a WO_IN term the
	// rowid loop may use.
	rowidIN bool
	// orWc is the OR clause of an OR term (u.pOrInfo->wc), and indexable
	// whether every alternative offers a table constraint (WO_OR).
	orWc      *whereClause
	indexable bool
	// andWc is the AND clause of an alternative of an OR clause that is
	// not a single comparison (WO_AND, u.pAndInfo->wc).
	andWc *whereClause
}

// whereClause is a WhereClause: the top-level AND clause (top), an OR
// alternative split on AND, or an OR term split on OR (or).
type whereClause struct {
	c     *compiler
	terms []term
	top   bool
	or    bool
	// outer is pOuter: the clause the OR term of this AND clause is in,
	// whose terms whereScanNext also visits.
	outer *whereClause
	// orSub marks the WHERE of one branch of an OR loop
	// (WHERE_OR_SUBCLAUSE), which whereShortCut does not plan.
	orSub bool
}

// woAll reports eOperator & WO_ALL != 0 for term i: a comparison with a
// column on the left (WO_SINGLE), an OR term (WO_OR, indexable or not), or
// an equivalence of two columns (WO_EQUIV, which the comparison itself
// gets when both sides read the table).
func (w *whereClause) woAll(i int) bool {
	t := &w.terms[i]
	return t.single || t.orWc != nil || (t.leftCol && w.isEquivalence(i))
}

// propagateConstants is sqlite3's propagateConstants (with constInsert,
// findConstInWhere and propagateConstantExprRewrite).
func (c *compiler) propagateConstants(where *parse.Expr) {
	type pair struct{ col, val *parse.Expr }
	for {
		var consts []pair
		hasAffBlob := false
		insert := func(col, val, eq *parse.Expr) {
			if col.Fixed != nil || affinity(val) != 0 {
				return
			}
			if !c.binaryCompareCollSeq(eq.Left, eq.Right).isBinary() {
				return
			}
			for _, p := range consts {
				if p.col.ColIdx == col.ColIdx {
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
			if e.Fixed != nil {
				return false
			}
			for _, p := range consts {
				if p.col == e || p.col.ColIdx != e.ColIdx {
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
				return // a fixed column: its constant has no columns
			}
			walk(e.Left)
			walk(e.Right)
			for _, x := range e.List {
				walk(x)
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
	if p := skipCollate(e); p.Op == op {
		w.split(p.Left)
		w.split(p.Right)
		return
	}
	// whereClauseInsert stores the term without a COLLATE on top.
	w.terms = append(w.terms, term{e: skipCollate(e), parent: -1})
}

// add inserts a virtual term; with parent >= 0 it is marked as that term's
// child (markTermAsChild).
func (w *whereClause) add(e *parse.Expr, parent int) int {
	w.terms = append(w.terms, term{e: skipCollate(e), virtual: true, parent: parent})
	if parent >= 0 {
		w.terms[parent].nChild++
	}
	return len(w.terms) - 1
}

func isRowidColumn(e *parse.Expr) bool {
	return e != nil && e.Op == parse.OpColumn && e.ColIdx < 0
}

// commute is exprCommute.
func (w *whereClause) commute(e *parse.Expr) {
	c := w.c
	if c.binaryCompareCollSeq(e.Left, e.Right) != c.binaryCompareCollSeq(e.Right, e.Left) {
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

// allowedOp is allowedOp, for the operators in scope.
func allowedOp(op parse.Op) bool {
	switch op {
	case parse.OpEq, parse.OpLt, parse.OpLe, parse.OpGt, parse.OpGe, parse.OpIs, parse.OpIsNull, parse.OpIn:
		return true
	}
	return false
}

// listUsesTable is usesTable for each expression of list
// (sqlite3WhereExprListUsage).
func listUsesTable(list []*parse.Expr) bool {
	for _, x := range list {
		if usesTable(x) {
			return true
		}
	}
	return false
}

// rowidIN reports whether e is an IN of the rowid by a list that does not
// read the table, which sqlite3 may plan as an IN loop of rowid seeks. A
// rowid that constant propagation fixed is a constant there.
func rowidIN(e *parse.Expr) bool {
	l := skipCollate(e.Left)
	return e.Op == parse.OpIn && isRowidColumn(l) && l.Fixed == nil && !listUsesTable(e.List)
}

// addVirtual adds a virtual term that only exprAnalyzeOrTerm looks at: one
// sqlite3 would use only with an index (the x>NULL term of x IS NOT NULL).
func (w *whereClause) addVirtual(parent int, leftCol bool) {
	w.terms = append(w.terms, term{virtual: true, parent: parent, allowed: true, leftCol: leftCol, single: leftCol})
}

// analyze is exprAnalyze for term i.
func (w *whereClause) analyze(i int) error {
restart:
	t := &w.terms[i]
	e := t.e
	t.usesTab = usesTable(e)
	t.leftCol, t.allowed, t.single, t.eq = false, allowedOp(e.Op), false, false
	t.rowidIN, t.orWc, t.indexable = false, nil, false
	switch e.Op {
	case parse.OpEq, parse.OpLt, parse.OpLe, parse.OpGt, parse.OpGe, parse.OpIs, parse.OpIsNull:
		left, right := skipCollate(e.Left), skipCollate(e.Right)
		prereqLeft := usesTable(e.Left)
		// Both sides reading the table leaves only WO_EQUIV in opMask, which
		// is not one of WO_SINGLE.
		opAll := !(prereqLeft && usesTable(e.Right))
		leftCol := left.Op == parse.OpColumn
		if leftCol {
			t.leftCol, t.single, t.eq = true, opAll, opAll && e.Op == parse.OpEq
			if left.ColIdx < 0 && e.Op != parse.OpIsNull {
				// whereScanNext skips an = or IS whose right side is the
				// rowid itself, even one constant propagation fixed
				// (rowid = rowid AND rowid = 1).
				self := (e.Op == parse.OpEq || e.Op == parse.OpIs) && e.Right != nil &&
					e.Right.Op == parse.OpColumn && e.Right.ColIdx < 0
				t.rowidOp, t.isRowidC = e.Op, !usesTable(e.Right) && !self
			}
		}
		if right != nil && right.Op == parse.OpColumn && right.Fixed == nil {
			n, dup := i, e
			if leftCol {
				dup = e.Copy()
				w.terms[i].copied = true
				n = w.add(dup, i)
			}
			w.commute(dup)
			nt := &w.terms[n]
			nt.usesTab = usesTable(dup)
			nt.leftCol, nt.allowed, nt.single, nt.eq = true, true, opAll, opAll && dup.Op == parse.OpEq
			nt.isRowidC, nt.rowidOp = false, 0
			if right.ColIdx < 0 {
				nt.rowidOp, nt.isRowidC = dup.Op, !prereqLeft
			}
		} else if e.Op == parse.OpIsNull && !canBeNull(left, w.c.tab) {
			*e = parse.Expr{Op: parse.OpTrueFalse, Text: "false", Flags: parse.FlagIsFalse, Pos: e.Pos, End: e.End}
			// eOperator 0: no longer a constraint on the column.
			t.usesTab, t.single, t.allowed, t.leftCol = false, false, false, false
		}
	case parse.OpIn:
		// exprAnalyze: a column on the left makes a WO_IN term, unless the
		// list reads the table too (opMask WO_EQUIV).
		if skipCollate(e.Left).Op == parse.OpColumn {
			t.leftCol, t.single = true, !(usesTable(e.Left) && listUsesTable(e.List))
		}
		t.rowidIN = rowidIN(e)
	case parse.OpNotNull:
		if l := e.Left; l.Op == parse.OpColumn && l.ColIdx >= 0 {
			w.terms[i].nChild++
			w.addVirtual(i, true)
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
			ne := &parse.Expr{Op: op, Left: e.Left.Copy(), Right: e.List[k].Copy()}
			if err := w.analyze(w.add(ne, i)); err != nil {
				return err
			}
		}
	case parse.OpOr:
		if hasCollate(e) {
			break
		}
		if alt := simplifiedAndOr(e); alt != e {
			t.e = skipCollate(alt)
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
	orWc := &whereClause{c: w.c, or: true, outer: w}
	orWc.split(w.terms[i].e)
	if err := orWc.analyzeAll(); err != nil {
		return err
	}
	indexable, chngToIN := true, true
	n := len(orWc.terms)
	// The terms of each alternative for whereNthSubterm: the alternative
	// itself, or the terms of its AND clause (WO_AND).
	subterms := make([][]term, n)
	for k := 0; k < n; k++ {
		subterms[k] = []term{orWc.terms[k]}
	}
	for k := 0; k < n && indexable; k++ {
		ot := orWc.terms[k]
		switch {
		case !ot.single:
			chngToIN = false
			andWc := &whereClause{c: w.c, outer: w}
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
			b := false
			for _, at := range andWc.terms {
				b = b || at.allowed && at.leftCol
			}
			indexable = b
		case ot.copied:
		default:
			if !ot.eq {
				chngToIN = false
			}
		}
	}
	// Case 2 for a two-way OR: whereCombineDisjuncts on each pair of
	// subterms.
	if indexable && n == 2 {
		for _, one := range subterms[0] {
			for _, two := range subterms[1] {
				if err := w.combineDisjuncts(one, two); err != nil {
					return err
				}
			}
		}
	}
	w.terms[i].orWc, w.terms[i].indexable = orWc, indexable
	if chngToIN {
		if in := w.orToIN(orWc); in != nil {
			if err := w.analyze(w.add(in, i)); err != nil {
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
	if one.e == nil || two.e == nil || !one.single || !two.single {
		return nil // TERM_VNULL, or not one of WO_EQ ... WO_GE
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
// own collation is not the comparison's.
func (w *whereClause) orToIN(orWc *whereClause) *parse.Expr {
	var first *parse.Expr
	var coll collation
	var list []*parse.Expr
	for _, ot := range orWc.terms {
		if ot.virtual {
			continue
		}
		e := ot.e
		l := skipCollate(e.Left)
		if first != nil && skipCollate(first.Left).ColIdx != l.ColIdx {
			return nil
		}
		if ar := affinity(e.Right); ar != 0 && ar != affinity(e.Left) {
			return nil
		}
		k := w.c.compareCollSeq(e)
		if first == nil {
			first, coll = e, k
		} else if !parse.EqualName(k.name, coll.name) {
			return nil
		}
		list = append(list, e.Right.Copy())
	}
	if first == nil {
		return nil
	}
	left := first.Left.Copy()
	if coll.name != "" && !parse.EqualName(w.c.collSeq(left).name, coll.name) {
		left = &parse.Expr{Op: parse.OpCollate, Text: coll.name, Left: left, Pos: left.Pos, End: left.End}
	}
	return &parse.Expr{Op: parse.OpIn, Left: left, List: list, Pos: first.Pos, End: first.End}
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
		l := &parse.Expr{Op: parse.OpCollate, Text: coll, Left: left.Copy()}
		ne := &parse.Expr{Op: b.op, Left: l, Right: &parse.Expr{Op: parse.OpString, Text: string(b.s)}}
		idx[n] = w.add(ne, parent)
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
// TERM_LIKECOND instead of TERM_CODED, and outside an index loop that
// still codes it: the range holds strings and BLOBs alike, which the LIKE
// tells apart.
func (w *whereClause) disable(i int) {
	for nLoop := 0; !w.terms[i].coded; nLoop++ {
		if nLoop > 0 && w.terms[i].like {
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

// rowidByEquivalence reports whether sqlite3 might constrain the rowid
// through a column equivalence (i = id): whereScanNext follows WO_EQUIV
// terms, so an = or IS (whereShortCut), a range, or an OR on a column
// equivalent to the rowid may become a rowid seek or range there, which
// is not implemented. Without a direct rowid equality, any such constraint
// is refused (some of them sqlite3 would not use: a refusal, not a wrong
// plan).
func (w *whereClause) rowidByEquivalence() bool {
	if w.or || w.c.tab == nil || (!w.orSub && w.shortCut() >= 0) {
		return false
	}
	// An equivalence inside an OR alternative ((i = id AND i = 3) OR
	// id = 5): the alternative's terms are scanned with it too.
	// Only within an AND alternative: alone, the comparison constrains
	// nothing else.
	var rowidEquiv func(e *parse.Expr, inAnd bool) bool
	rowidEquiv = func(e *parse.Expr, inAnd bool) bool {
		if e == nil {
			return false
		}
		if inAnd && (e.Op == parse.OpEq || e.Op == parse.OpIs) {
			l, r := skipCollate(e.Left), skipCollate(e.Right)
			if l.Op == parse.OpColumn && r.Op == parse.OpColumn && l.Fixed == nil && r.Fixed == nil &&
				(l.ColIdx < 0) != (r.ColIdx < 0) {
				return true
			}
		}
		inAnd = inAnd || e.Op == parse.OpAnd
		return rowidEquiv(e.Left, inAnd) || rowidEquiv(e.Right, inAnd)
	}
	for _, t := range w.terms {
		if t.e != nil && t.e.Op == parse.OpOr && rowidEquiv(t.e, false) {
			return true
		}
	}
	cls := map[int]bool{-1: true}
	for changed := true; changed; {
		changed = false
		for i := range w.terms {
			t := &w.terms[i]
			if t.e == nil || !t.leftCol || !w.isEquivalence(i) {
				continue
			}
			l, r := skipCollate(t.e.Left).ColIdx, skipCollate(t.e.Right).ColIdx
			if cls[l] != cls[r] {
				cls[l], cls[r], changed = true, true, true
			}
		}
	}
	if len(cls) == 1 {
		return false
	}
	var mentions func(e *parse.Expr) bool
	mentions = func(e *parse.Expr) bool {
		if e == nil {
			return false
		}
		if e.Op == parse.OpColumn && e.ColIdx >= 0 && cls[e.ColIdx] {
			return true
		}
		if mentions(e.Left) || mentions(e.Right) {
			return true
		}
		for _, x := range e.List {
			if mentions(x) {
				return true
			}
		}
		return false
	}
	for i := range w.terms {
		t := &w.terms[i]
		e := t.e
		if e == nil || w.isEquivalence(i) {
			continue
		}
		switch e.Op {
		case parse.OpEq, parse.OpIs, parse.OpLt, parse.OpLe, parse.OpGt, parse.OpGe:
			if l := skipCollate(e.Left); t.leftCol && l.Op == parse.OpColumn && l.ColIdx >= 0 && cls[l.ColIdx] && !usesTable(e.Right) {
				return true
			}
		case parse.OpOr:
			if mentions(e) {
				return true
			}
		}
	}
	return false
}
