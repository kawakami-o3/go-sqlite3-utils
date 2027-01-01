package compile

import (
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// One-pass modes of a WHERE loop (ONEPASS_OFF / _SINGLE / _MULTI).
const (
	onePassOff = iota
	onePassSingle
	onePassMulti
)

// whereLoop is what sqlite3WhereBegin leaves for the loop body and
// sqlite3WhereEnd: the table cursor, the labels to leave the loop (brk) and
// to go on to the next row (cont), and the loop's Next.
type whereLoop struct {
	cur, brk, cont int
	// stop is the label at the end of the loop (addrBrk), which the second
	// pass of a LIKE range follows; brk is after that (WhereInfo.iBreak). nxt
	// is addrNxt: where to go on to the next value of the innermost IN loop,
	// stop without one.
	stop, nxt int
	// The loop's end: Next or Prev on the table (P5 1) or the index, or for
	// an OR loop Return to the body's start.
	loopOp    vdbe.Opcode
	loopP1    int
	loopStart int
	loopP5    uint16
	// onePass is set when the loop opens the table for writing
	// (WHERE_ONEPASS_DESIRED): onePassSingle for a rowid lookup
	// (WHERE_ONEROW), else onePassMulti.
	onePass int
	// in are the IN loops around the seek, the outermost first.
	in []inLoop

	// The rest is for a loop on the index ix, whose cursor is idxCur; atIx is
	// its place in the table's list when the loop opened it for writing
	// (aiCurOnePass[1]), else -1.
	ix           *schema.Index
	idxCur, atIx int
	// The code of whereBegin for the loop is from body to bodyEnd.
	body, bodyEnd int
	// filter is the register of the Bloom filter on the keys of ix (regFilter),
	// or 0.
	filter int
	// earlyOut is WHERE_IN_EARLYOUT: an IN loop on a column that is not the
	// first ends when no entry has the values of the columns before it.
	earlyOut bool
	// deferred is WhereInfo.bDeferredSeek.
	deferred bool
	// orSub is whereFlags.orSub.
	orSub bool
	// The two passes of a LIKE range (iLikeRepCntr and addrLikeRep): the
	// counter's register, its value on the pass over the BLOBs, and the
	// address the second pass starts from.
	likeReg, likeBlob, likeTop int
	// The two passes of WHERE_BIGNULL_SORT, one over the entries with a NULL
	// after the equalities and one over the others: the register that is 1 on
	// the first pass (regBignull), the label where a pass ends (addrBignull),
	// and the address of the seek the second pass starts from.
	nullReg, nullEnd, nullTop int
	queryLoop                 int // that of the compiler outside of the loop
}

// inLoop is an InLoop: the values of an IN list. top is the address that
// reads a value, op the Next or Prev to the next one (Noop for a second use
// of the list's value). The nPrefix registers from base hold the values of
// the columns before.
type inLoop struct {
	cur, top      int
	op            vdbe.Opcode
	base, nPrefix int
}

// whereFlags are the wctrlFlags of sqlite3WhereBegin in scope.
type whereFlags struct {
	// desire is the one-pass loop asked for: onePassOff (none),
	// onePassSingle (WHERE_ONEPASS_DESIRED: only for a single-row lookup)
	// or onePassMulti (with WHERE_ONEPASS_MULTIROW: any loop).
	desire int
	// dupOK is WHERE_DUPLICATES_OK: an OR loop may visit a row twice.
	dupOK bool
	// orSub is WHERE_OR_SUBCLAUSE: one branch of an OR loop, with the
	// table open.
	orSub bool
	// covCur is the cursor (iAuxArg) for the index of a branch.
	covCur int
}

// whereBegin codes the WHERE loop over c.tab (if any) after the terms of w
// were analyzed and pl planned: the terms that read no table, the table
// opened, the loop pl chose, and the other terms.
//
// A one-pass loop opens the table with OP_OpenWrite (P4 nColWrite),
// others with OP_OpenRead (P4 nColRead), and a loop on an index opens that
// the same way, without the table when the index has all columns read.
//
// It returns nil after an error in the terms that read no table (or before
// it, in a branch of an OR loop); an error in the loop itself does not stop
// the coding of its body.
func (c *compiler) whereBegin(w *whereClause, pl *wherePlan, f whereFlags, nColRead, nColWrite int) *whereLoop {
	cur := c.cur
	l := &whereLoop{cur: cur, atIx: -1, orSub: f.orSub}
	desire := f.desire
	brk, cont := c.newLabel(), c.newLabel()
	l.brk, l.cont, l.stop = brk, cont, c.newLabel()
	l.nxt = l.stop

	// The False-WHERE-Term-Bypass: terms that read no table are tested once.
	nBase := len(w.terms)
	for i := 0; i < nBase; i++ {
		t := &w.terms[i]
		if !t.virtual && !t.usesTab && (c.tab == nil || !t.e.HasSubquery()) {
			c.ifFalse(t.e, brk, vdbe.JumpIfNull)
			t.coded = true
		}
	}
	if c.err != nil {
		return nil
	}
	l.queryLoop = c.queryLoop
	c.queryLoop += pl.nRowOut

	loopOp, loopStart := vdbe.Opcode(0), 0
	var orIx *schema.Index
	if c.tab != nil {
		lp := pl.loop
		// An OR loop is one pass only when it may visit a row twice.
		switch {
		case lp.flags&flagOneRow != 0 && desire != onePassOff:
			l.onePass = onePassSingle
		case desire == onePassMulti && (lp.kind != loopOr || f.dupOK):
			l.onePass = onePassMulti
		}
		covering := lp.flags&flagCovering != 0 && l.onePass == onePassOff && !f.orSub
		switch {
		case f.orSub || covering || c.co != nil:
		case l.onePass != onePassOff:
			c.emit(vdbe.Op{Opcode: vdbe.OpOpenWrite, P1: cur, P2: int(c.tab.Root), P4: nColWrite, Comment: c.tab.Name})
		default:
			c.emit(vdbe.Op{Opcode: vdbe.OpOpenRead, P1: cur, P2: int(c.tab.Root), P4: nColRead, Comment: c.tab.Name})
		}
		switch lp.kind {
		case loopIndex:
			c.openLoopIndex(l, pl, f.covCur)
		case loopAuto:
			lp = c.autoIndex(w, l)
			pl.loop, covering = lp, true
		}
		l.body = c.addr()
		switch lp.kind {
		case loopEq, loopIN:
			// A single-row lookup, of each value for an IN (wherecode.c
			// Case 2).
			r := c.codeEqualityTerm(w, l, lp, 0, pl.rev, c.newReg())
			c.emit(vdbe.Op{Opcode: vdbe.OpSeekRowid, P1: cur, P2: l.nxt, P3: r})
		case loopIndex:
			c.indexLoop(w, l, pl, covering)
		case loopOr:
			orIx = c.orLoop(w, lp.eq.i, f.dupOK, brk, l)
		case loopScan:
			if c.co != nil {
				loopOp, loopStart = vdbe.OpGoto, c.resumeSub(brk)
				break
			}
			fallthrough
		default:
			// A rowid range (wherecode.c Case 3) or a full scan (Case 6);
			// backwards, the bounds swap.
			start, end := -1, -1
			if lp.kind == loopRange {
				if lp.btm.t != nil {
					start = lp.btm.i
				}
				if lp.top.t != nil {
					end = lp.top.i
				}
			}
			if pl.rev {
				start, end = end, start
			}
			if start >= 0 {
				x := w.terms[start].e
				op, r := moveOps[x.Op], 0
				if vectorSize(x.Right) > 1 {
					// The row at the bound may be in the range by the
					// elements after the rowid: the term stays.
					r = c.newReg()
					c.codeFields(x.Right, r, 1)
					if op == vdbe.OpSeekGT {
						op = vdbe.OpSeekGE
					} else if op == vdbe.OpSeekLT {
						op = vdbe.OpSeekLE
					}
				} else {
					r = c.codeTemp(x.Right)
					w.disable(start)
				}
				c.emit(vdbe.Op{Opcode: op, P1: cur, P2: brk, P3: r})
			} else if pl.rev {
				c.emit(vdbe.Op{Opcode: vdbe.OpLast, P1: cur, P2: brk})
			} else {
				c.emit(vdbe.Op{Opcode: vdbe.OpRewind, P1: cur, P2: brk})
			}
			var testOp vdbe.Opcode
			endReg := 0
			if end >= 0 {
				x := w.terms[end].e
				endReg = c.newReg()
				strict := x.Op == parse.OpLt || x.Op == parse.OpGt
				if vectorSize(x.Right) > 1 {
					c.codeFields(x.Right, endReg, 1)
					strict = false
				} else {
					c.code(x.Right, endReg)
					w.disable(end)
				}
				switch {
				case strict && pl.rev:
					testOp = vdbe.OpLe
				case strict:
					testOp = vdbe.OpGe
				case pl.rev:
					testOp = vdbe.OpLt
				default:
					testOp = vdbe.OpGt
				}
			}
			loopOp, loopStart = vdbe.OpNext, c.addr()
			if pl.rev {
				loopOp = vdbe.OpPrev
			}
			if testOp != 0 {
				r := c.newReg()
				c.emit(vdbe.Op{Opcode: vdbe.OpRowid, P1: cur, P2: r})
				c.emit(vdbe.Op{Opcode: testOp, P1: endReg, P2: brk, P3: r,
					P5: uint16(vdbe.AffNumeric) | vdbe.JumpIfNull})
			}
		}
		// The other terms: first those that need only the index, before the
		// row of the table is sought, and last those with a correlated
		// subquery.
		for pass := 1; pass <= 3; pass++ {
			if pass == 1 && (l.ix == nil || covering) {
				continue
			}
			for i := range w.terms {
				t := &w.terms[i]
				if t.virtual || t.coded || pass == 1 && !c.coveredBy(t.e, l.ix) || pass < 3 && t.varSelect {
					continue
				}
				skip := -1
				if t.likeCond && l.likeReg != 0 {
					op := vdbe.OpIf
					if l.likeBlob != 0 {
						op = vdbe.OpIfNot
					}
					skip = c.emit(vdbe.Op{Opcode: op, P1: l.likeReg})
				}
				c.ifFalse(t.e, cont, vdbe.JumpIfNull)
				if skip >= 0 {
					c.jumpHere(skip)
				}
				t.coded = true
			}
		}
	}
	l.bodyEnd = c.addr()
	if orIx != nil {
		l.ix = orIx // for whereEnd
	}
	if loopOp != 0 {
		l.loopOp, l.loopP1, l.loopStart, l.loopP5 = loopOp, cur, loopStart, 1
	}
	return l
}

// orLoop is wherecode.c Case 5 for the OR term i of w: each branch of the
// OR (its alternative, with the other terms of w that a loop may use) is a
// WHERE of its own (WHERE_OR_SUBCLAUSE), whose rows call the loop body as
// a subroutine. Unless dupOK, a RowSet keeps a row found by an earlier
// branch from being visited again. The loop ends with the Return that
// whereEnd codes.
//
// The branches on an index share a cursor. If they all are on the same index,
// orLoop returns it (pCoveringIdx): the body can read its columns from there.
func (c *compiler) orLoop(w *whereClause, i int, dupOK bool, brk int, l *whereLoop) *schema.Index {
	cur := c.cur
	orWc := w.terms[i].orWc
	var cov *schema.Index
	covCur := c.nTab // iCovCur
	c.nTab++
	regReturn := c.newReg()
	regRowset, regRowid := 0, 0
	if !dupOK {
		regRowset = c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: regRowset})
		regRowid = c.newReg()
	}
	iRetInit := c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 0, P2: regReturn})

	// The other terms a loop may use, copied once for all branches
	// (pAndExpr).
	var and *parse.Expr
	if len(w.terms) > 1 {
		for k := range w.terms {
			t := &w.terms[k]
			if k == i || t.virtual || t.coded || t.slice || !w.woAll(k) || t.e.Has(parse.FlagSubquery) {
				continue
			}
			x := t.e.Copy()
			if and == nil {
				and = x
			} else {
				and = &parse.Expr{Op: parse.OpAnd, Left: and, Right: x}
			}
		}
	}

	iLoopBody := c.newLabel()
	for k := range orWc.terms {
		ot := &orWc.terms[k]
		if !ot.ownCol(cur) && ot.andWc == nil {
			continue
		}
		e := ot.e.Copy()
		if and != nil {
			e = &parse.Expr{Op: parse.OpAnd, Left: e, Right: and}
		}
		sub := &whereClause{c: c, top: true}
		sub.split(e)
		if err := sub.analyzeAll(); err != nil {
			c.fail(err)
			return nil
		}
		if c.err != nil {
			continue // the next branch is still analyzed
		}
		pl := c.plan(sub, planReq{orSub: true})
		sl := c.whereBegin(sub, pl, whereFlags{orSub: true, covCur: covCur}, 0, 0)
		if sl == nil {
			continue
		}
		jmp1 := -1
		if !dupOK {
			iSet := k
			if k == len(orWc.terms)-1 {
				iSet = -1
			}
			c.emit(vdbe.Op{Opcode: vdbe.OpRowid, P1: cur, P2: regRowid})
			jmp1 = c.emit(vdbe.Op{Opcode: vdbe.OpRowSetTest, P1: regRowset, P3: regRowid, P4: iSet})
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: regReturn, P2: iLoopBody})
		if jmp1 >= 0 {
			c.jumpHere(jmp1)
		}
		if ix := pl.loop.ix; k == 0 || ix == cov {
			cov = ix // nil for a branch on the rowid
		} else {
			cov = nil
		}
		l.deferred = l.deferred || sl.deferred
		c.whereEnd(sl)
	}
	c.ops[iRetInit].P1 = c.addr()
	c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: brk})
	c.resolveLabel(iLoopBody)
	l.loopOp, l.loopP1, l.loopStart = vdbe.OpReturn, regReturn, c.addr()
	w.disable(i)
	l.idxCur = covCur
	return cov
}

// moveOps is aMoveOp of wherecode.c: the seek for the first row of a
// rowid range whose start bound has the operator.
var moveOps = map[parse.Op]vdbe.Opcode{
	parse.OpGt: vdbe.OpSeekGT, parse.OpLe: vdbe.OpSeekLE,
	parse.OpLt: vdbe.OpSeekLT, parse.OpGe: vdbe.OpSeekGE,
}

// openLoopIndex opens the index of the loop pl: for writing in a one-pass
// loop, on the cursor the statement writes the index with; in a branch of an
// OR, on the cursor covCur, which may be open.
func (c *compiler) openLoopIndex(l *whereLoop, pl *wherePlan, covCur int) {
	l.ix = pl.loop.ix
	op := vdbe.Op{Opcode: vdbe.OpOpenRead, P2: int(l.ix.Root), P4: c.indexKeyInfo(l.ix)}
	if l.onePass != onePassOff {
		l.atIx = slices.Index(c.tab.Indexes, l.ix)
		op.Opcode, op.P1 = vdbe.OpOpenWrite, l.cur+1+l.atIx
	} else if l.orSub {
		op.Opcode, op.P1 = vdbe.OpReopenIdx, covCur
	} else {
		op.P1 = c.nTab
		c.nTab++
	}
	if pl.seekEq {
		op.P5 = vdbe.FlagSeekEq
	}
	l.idxCur = op.P1
	c.emit(op)
}

// coveredBy is sqlite3ExprCoveredByIndex: e reads no column that is not in ix.
func (c *compiler) coveredBy(e *parse.Expr, ix *schema.Index) bool {
	covered := true
	eachColumn(e, c.cur, false, func(col int) { covered = covered && slices.Contains(ix.Cols, col) })
	return covered
}

// codeEqualityTerm is codeEqualityTerm for the term iEq of lp, whose value
// goes to the register returned, target if possible.
func (c *compiler) codeEqualityTerm(w *whereClause, l *whereLoop, lp *wloop, iEq int, rev bool, target int) int {
	lt := lp.terms[iEq]
	reg := target
	switch e := lt.t.e; e.Op {
	case parse.OpEq, parse.OpIs:
		reg = c.codeTarget(e.Right, target)
	case parse.OpIsNull:
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: target})
	default:
		c.codeINTerm(l, lp, iEq, rev, target)
	}
	// A term found through an equivalence stays when it is itself one
	// (WHERE_TRANSCONS).
	if !lp.transcons || !w.isEquivalence(lt.i) {
		w.disable(lt.i)
	}
	return reg
}

// codeINTerm is codeINTerm: a loop over the values on the right of the IN of
// term iEq of lp, from where findInIndex finds them. The term may be that of
// later columns of the index too.
func (c *compiler) codeINTerm(l *whereLoop, lp *wloop, iEq int, rev bool, target int) {
	e := lp.terms[iEq].t.e
	for _, x := range lp.terms[:iEq] {
		if x.t.e == e {
			return
		}
	}
	if lp.ix != nil && iEq < len(lp.ix.Cols) && lp.ix.Desc[iEq] {
		rev = !rev
	}
	kind, iTab, _, aiMap := c.findInIndex(c.reducedIN(lp.terms[iEq:], e), true, false)
	if kind == inIndexDesc {
		rev = !rev
	}
	first, next := vdbe.OpRewind, vdbe.OpNext
	if rev {
		first, next = vdbe.OpLast, vdbe.OpPrev
	}
	c.emit(vdbe.Op{Opcode: first, P1: iTab})
	if l.in == nil {
		l.nxt = c.newLabel()
	}
	for i := iEq; i < len(lp.terms); i++ {
		if lp.terms[i].t.e != e {
			continue
		}
		reg := target + i - iEq
		in := inLoop{cur: iTab, op: vdbe.OpNoop}
		if kind == inRowid {
			in.top = c.emit(vdbe.Op{Opcode: vdbe.OpRowid, P1: iTab, P2: reg})
		} else {
			in.top = c.emit(vdbe.Op{Opcode: vdbe.OpColumn, P1: iTab, P2: aiMap[0], P3: reg})
			if len(aiMap) > 1 {
				aiMap = aiMap[1:]
			}
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpIsNull, P1: reg})
		if i == iEq {
			in.op, in.base, in.nPrefix = next, target-i, i
		}
		l.in = append(l.in, in)
	}
	if iEq > 0 {
		l.earlyOut = true
		c.emit(vdbe.Op{Opcode: vdbe.OpSeekHit, P1: l.idxCur, P3: iEq})
	}
}

// codeFields is codeExprOrVector: the first n elements of e, which may be a
// row value, go to the registers from reg.
func (c *compiler) codeFields(e *parse.Expr, reg, n int) {
	switch {
	case vectorSize(e) == 1:
		c.code(e, reg)
	case e.Op == parse.OpSelect:
		c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: c.codeSubquery(e), P2: reg, P3: n - 1})
	default:
		for i, x := range e.List[:n] {
			c.code(x, reg+i)
		}
	}
}

// indexAffinity is sqlite3IndexAffinityStr.
func (c *compiler) indexAffinity(ix *schema.Index) []byte {
	var aff []byte
	for _, col := range ix.Cols {
		a := colAffinity(c.tab.Columns[col].Affinity)
		aff = append(aff, min(max(a, byte(vdbe.AffBlob)), byte(vdbe.AffNumeric)))
	}
	return append(aff, byte(vdbe.AffNumeric)) // the rowid
}

// keepsAffinity reports whether applying aff changes nothing in a comparison
// with e: its affinity takes none, or e has the type already
// (sqlite3ExprNeedsNoAffinityChange).
func keepsAffinity(e *parse.Expr, aff byte) bool {
	if compareAffinity(e, aff) == byte(vdbe.AffBlob) || aff == byte(vdbe.AffBlob) {
		return true
	}
	minus := false
	for e.Op == parse.OpUPlus || e.Op == parse.OpUMinus {
		minus = minus || e.Op == parse.OpUMinus
		e = e.Left
	}
	switch e.Op {
	case parse.OpInteger, parse.OpFloat:
		return aff >= byte(vdbe.AffNumeric)
	case parse.OpString:
		return !minus && aff == byte(vdbe.AffText)
	case parse.OpBlob:
		return !minus
	case parse.OpColumn:
		return aff >= byte(vdbe.AffNumeric) && e.ColIdx < 0
	}
	return false
}

// applyAffinity is codeApplyAffinity: aff on the registers from base, but for
// those at both ends that take none.
func (c *compiler) applyAffinity(base int, aff []byte) {
	for len(aff) > 0 && aff[0] <= byte(vdbe.AffBlob) {
		base, aff = base+1, aff[1:]
	}
	for len(aff) > 1 && aff[len(aff)-1] <= byte(vdbe.AffBlob) {
		aff = aff[:len(aff)-1]
	}
	if len(aff) > 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpAffinity, P1: base, P2: len(aff), P4: string(aff)})
	}
}

// indexLoop is wherecode.c Case 4, a loop over the entries of an index: those
// whose first columns have the values of the =, IS, IN and IS NULL terms and
// whose next column is in a range. A NULL in a range is not one of its
// values. With a covering index the table is not read.
func (c *compiler) indexLoop(w *whereClause, l *whereLoop, pl *wherePlan, covering bool) {
	lp, ix, cur, rev := pl.loop, l.ix, l.idxCur, pl.rev
	nEq, nKey := lp.nEq, len(ix.Cols)
	desc := nEq < nKey && ix.Desc[nEq]
	start, end := lp.btm, lp.top
	nStart, nEnd := lp.nBtm, lp.nTop
	nRange := max(nStart, nEnd)
	if end.t != nil && end.t.likeOpt {
		// The entries in the range are strings, then BLOBs.
		l.likeReg, l.likeBlob = c.newReg(), b2i(rev != desc)
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 1, P2: l.likeReg, Comment: "LIKE loop counter"})
		l.likeTop = c.addr()
	}
	pastNull, stopAtNull := false, false
	if start.t == nil && end.t != nil && nEq < nKey {
		pastNull = !c.tab.Columns[ix.Cols[nEq]].NotNull
	}
	bigNull := lp.bigNull && nRange == 0
	if bigNull {
		nRange, pastNull = 1, true
		l.nullReg, l.nullEnd = c.newReg(), c.newLabel()
	}
	if nEq <= nKey && rev != desc {
		start, end = end, start
		nStart, nEnd = nEnd, nStart
		pastNull, stopAtNull = stopAtNull, pastNull
	}

	// codeAllEqualityTerms.
	base := c.nMem + 1
	c.nMem += nEq + nRange
	aff := c.indexAffinity(ix)
	for j := range nEq {
		if r := c.codeEqualityTerm(w, l, lp, j, rev, base+j); r != base+j {
			c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: r, P2: base + j})
		}
		switch e := lp.terms[j].t.e; e.Op {
		case parse.OpEq, parse.OpIs:
			if e.Op == parse.OpEq && canBeNull(e.Right) {
				c.emit(vdbe.Op{Opcode: vdbe.OpIsNull, P1: base + j, P2: l.stop})
			}
			if keepsAffinity(e.Right, aff[j]) {
				aff[j] = byte(vdbe.AffBlob)
			}
		case parse.OpIn:
			if e.Query != nil { // applied to the values already
				aff[j] = byte(vdbe.AffBlob)
			}
		}
	}
	// bound codes the values of a range's bound, on n columns, after those of
	// the equalities, and returns the affinities they take and whether the
	// bound is in the range. The term of a row value stays, to test the
	// elements that are not in the bound.
	bound := func(x lterm, n int) ([]byte, bool) {
		right := x.t.e.Right
		vector := vectorSize(right) > 1
		c.codeFields(right, base+nEq, n)
		if x.t.likeOpt { // whereLikeOptimizationStringFixup
			op := &c.ops[len(c.ops)-1]
			op.P3, op.P5 = l.likeReg, uint16(l.likeBlob)
		}
		if !x.t.vnull && canBeNull(right) {
			c.emit(vdbe.Op{Opcode: vdbe.OpIsNull, P1: base + nEq, P2: l.nxt})
		}
		a := slices.Clone(aff[nEq : nEq+n])
		for i := range a {
			if keepsAffinity(vectorField(right, i), a[i]) {
				a[i] = byte(vdbe.AffBlob)
			}
		}
		if !vector {
			w.disable(x.i)
		}
		return a, vector || x.t.e.Op == parse.OpLe || x.t.e.Op == parse.OpGe
	}

	// Seek the first entry.
	nxt := l.nxt
	if bigNull {
		nxt = l.nullEnd
	}
	n, startEq := nEq, true
	startAff := slices.Clone(aff[:nEq])
	switch {
	case start.t != nil:
		var a []byte
		a, startEq = bound(start, nStart)
		startAff = append(startAff, a...)
		n += nStart
	case pastNull:
		startEq = false
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: base + nEq})
		n++
	case bigNull:
		startAff = append(startAff, aff[nEq])
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: base + nEq})
		n++
	}
	c.applyAffinity(base, startAff)
	if bigNull {
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 1, P2: l.nullReg, Comment: "NULL-scan pass ctr"})
	}
	op := vdbe.Op{P1: cur, P2: nxt, P3: base, P4: n}
	switch {
	case n == 0 && rev:
		op.Opcode = vdbe.OpLast
	case n == 0:
		op.Opcode = vdbe.OpRewind
	case startEq && rev:
		op.Opcode = vdbe.OpSeekLE
	case startEq:
		op.Opcode = vdbe.OpSeekGE
	case rev:
		op.Opcode = vdbe.OpSeekLT
	default:
		op.Opcode = vdbe.OpSeekGT
	}
	if l.filter != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpFilter, P1: l.filter, P2: nxt, P3: base, P4: nEq})
	}
	c.emit(op)
	if bigNull {
		c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: c.addr() + 2})
		op.P4 = n - b2i(startEq)
		switch {
		case nEq > 0 && rev:
			op.Opcode = vdbe.OpSeekLE
		case nEq > 0:
			op.Opcode = vdbe.OpSeekGE
		case rev:
			op.Opcode = vdbe.OpLast
		default:
			op.Opcode = vdbe.OpRewind
		}
		l.nullTop = c.emit(op)
	}

	// The end of the range, tested at the top of the loop.
	n, endEq := nEq, true
	switch {
	case end.t != nil:
		var a []byte
		a, endEq = bound(end, nEnd)
		c.applyAffinity(base+nEq, a)
		n += nEnd
	case stopAtNull:
		if !bigNull {
			c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: base + nEq})
			endEq = false
		}
		n++
	}
	top := c.addr()
	atEnd := func(n int, orEqual bool) {
		op := vdbe.Op{Opcode: vdbe.OpIdxGE, P1: cur, P2: nxt, P3: base, P4: n}
		switch {
		case orEqual && rev:
			op.Opcode = vdbe.OpIdxLT
		case orEqual:
			op.Opcode = vdbe.OpIdxGT
		case rev:
			op.Opcode = vdbe.OpIdxLE
		}
		c.emit(op)
	}
	if n > 0 {
		if bigNull { // the second pass has its own test
			c.emit(vdbe.Op{Opcode: vdbe.OpIfNot, P1: l.nullReg, P2: c.addr() + 3})
		}
		atEnd(n, endEq)
	}
	if bigNull {
		c.emit(vdbe.Op{Opcode: vdbe.OpIf, P1: l.nullReg, P2: c.addr() + 2})
		atEnd(n+b2i(pastNull), pastNull)
	}
	if l.earlyOut {
		c.emit(vdbe.Op{Opcode: vdbe.OpSeekHit, P1: cur, P2: nEq, P3: nEq})
	}
	if !covering {
		l.deferred = true
		seek := vdbe.Op{Opcode: vdbe.OpDeferredSeek, P1: cur, P3: l.cur}
		if l.orSub && !c.writes {
			// The body serves all branches: only at run time is it known
			// which index has its columns.
			inIndex := make([]int, len(c.tab.Columns))
			for i, col := range ix.Cols {
				inIndex[col] = i + 1
			}
			seek.P4 = inIndex
		}
		c.emit(seek)
	}

	// whereLoopIsOneRow: each combination of IN values has one entry at most.
	oneRow := l.in != nil && !bigNull && ix.Unique && nEq == nKey
	for _, x := range lp.terms[:nEq] {
		oneRow = oneRow && x.t.e.Op != parse.OpIs && x.t.e.Op != parse.OpIsNull
	}
	if lp.flags&flagOneRow != 0 || oneRow {
		return
	}
	l.loopOp, l.loopP1, l.loopStart = vdbe.OpNext, cur, top
	if rev {
		l.loopOp = vdbe.OpPrev
	}
	if !lp.constraint() {
		l.loopP5 = 1
	}
}

// whereEnd is sqlite3WhereEnd: the continue label, Next (or the OR
// loop's Return), the next value of each IN loop, the break label, and the
// second pass of a LIKE range. The body then reads the columns that an index
// has from it.
func (c *compiler) whereEnd(l *whereLoop) {
	c.queryLoop = l.queryLoop
	end := c.addr()
	c.resolveLabel(l.cont)
	if l.loopOp != 0 {
		c.emit(vdbe.Op{Opcode: l.loopOp, P1: l.loopP1, P2: l.loopStart, P5: l.loopP5})
	}
	if l.nullReg != 0 {
		c.resolveLabel(l.nullEnd)
		c.emit(vdbe.Op{Opcode: vdbe.OpDecrJumpZero, P1: l.nullReg, P2: l.nullTop})
	}
	if l.in != nil {
		c.resolveLabel(l.nxt)
	}
	for i := len(l.in) - 1; i >= 0; i-- {
		in := l.in[i]
		c.jumpHere(in.top + 1)
		if in.op != vdbe.OpNoop {
			if in.nPrefix > 0 && l.earlyOut {
				c.emit(vdbe.Op{Opcode: vdbe.OpIfNoHope, P1: l.idxCur, P2: c.addr() + 2, P3: in.base, P4: in.nPrefix})
				// A NULL skips it: the values before do not have their
				// affinity yet.
				c.jumpHere(in.top + 1)
			}
			c.emit(vdbe.Op{Opcode: in.op, P1: in.cur, P2: in.top})
		}
		c.jumpHere(in.top - 1)
	}
	c.resolveLabel(l.stop)
	if l.likeReg != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpDecrJumpZero, P1: l.likeReg, P2: l.likeTop})
	}
	c.resolveLabel(l.brk)
	if c.co != nil {
		c.columnsToCopies(l.body)
		return
	}
	if l.ix == nil {
		return
	}
	if l.onePass != onePassOff {
		// What follows writes the entry.
		end = l.bodyEnd
	}
	for i := l.body; i < end; i++ {
		op := &c.ops[i]
		if op.P1 != l.cur {
			continue
		}
		switch op.Opcode {
		case vdbe.OpColumn:
			if j := slices.Index(l.ix.Cols, op.P2); j >= 0 {
				op.P1, op.P2 = l.idxCur, j
			}
		case vdbe.OpRowid:
			op.Opcode, op.P1 = vdbe.OpIdxRowid, l.idxCur
		}
	}
}
