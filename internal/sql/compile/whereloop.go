package compile

import (
	"fmt"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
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
	// The loop's end: Next or Prev on the table (P5 1), or for an OR loop
	// Return to the body's start.
	loopOp    vdbe.Opcode
	loopP1    int
	loopStart int
	loopP5    uint16
	// onePass is set when the loop opens the table for writing
	// (WHERE_ONEPASS_DESIRED): onePassSingle for a rowid lookup
	// (WHERE_ONEROW), else onePassMulti.
	onePass int
	// The IN loop around the rowid lookup: its cursor, Next or Prev, and
	// the address it goes back to.
	inCur int
	inOp  vdbe.Opcode
	inTop int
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
}

// whereBegin codes the WHERE loop over c.tab (if any) after the terms of w
// were analyzed and pl planned: the terms that read no table, the table
// opened, the loop pl chose, and the other terms.
//
// A one-pass loop opens the table with OP_OpenWrite (P4 nColWrite),
// others with OP_OpenRead (P4 nColRead).
//
// It returns nil after an error in the terms that read no table (or before
// it, in a branch of an OR loop); an error in the loop itself does not stop
// the coding of its body.
func (c *compiler) whereBegin(w *whereClause, pl *wherePlan, f whereFlags, nColRead, nColWrite int) *whereLoop {
	const cur = 0
	l := &whereLoop{cur: cur}
	desire := f.desire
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
	if c.err != nil {
		return nil
	}

	loopOp, loopStart := vdbe.Opcode(0), 0
	if c.tab != nil {
		lp := pl.loop
		// An OR loop is one pass only when it may visit a row twice.
		switch {
		case lp.kind == loopEq && desire != onePassOff:
			l.onePass = onePassSingle
		case lp.kind != loopEq && desire == onePassMulti && (lp.kind != loopOr || f.dupOK):
			l.onePass = onePassMulti
		}
		switch {
		case f.orSub:
		case l.onePass != onePassOff:
			c.emit(vdbe.Op{Opcode: vdbe.OpOpenWrite, P1: cur, P2: int(c.tab.Root), P4: nColWrite, Comment: c.tab.Name})
		default:
			c.emit(vdbe.Op{Opcode: vdbe.OpOpenRead, P1: cur, P2: int(c.tab.Root), P4: nColRead, Comment: c.tab.Name})
		}
		switch lp.kind {
		case loopEq:
			// codeEqualityTerm, then a single-row lookup.
			reg := c.newReg()
			r := c.codeTarget(lp.eq.t.e.Right, reg)
			// A term found through an equivalence stays when it is
			// itself one (WHERE_TRANSCONS).
			if !lp.transcons || !w.isEquivalence(lp.eq.i) {
				w.disable(lp.eq.i)
			}
			c.emit(vdbe.Op{Opcode: vdbe.OpSeekRowid, P1: cur, P2: cont, P3: r})
		case loopIN:
			// codeEqualityTerm with an IN: the values from an ephemeral
			// index, each one a rowid lookup (wherecode.c Case 2).
			reg := c.newReg()
			iTab := c.nTab
			c.nTab++
			c.codeRhsOfIN(lp.eq.t.e, iTab)
			first, next := vdbe.OpRewind, vdbe.OpNext
			if pl.rev {
				first, next = vdbe.OpLast, vdbe.OpPrev
			}
			c.emit(vdbe.Op{Opcode: first, P1: iTab, P2: brk})
			top := c.emit(vdbe.Op{Opcode: vdbe.OpColumn, P1: iTab, P2: 0, P3: reg})
			c.emit(vdbe.Op{Opcode: vdbe.OpIsNull, P1: reg, P2: cont})
			w.disable(lp.eq.i)
			c.emit(vdbe.Op{Opcode: vdbe.OpSeekRowid, P1: cur, P2: cont, P3: reg})
			l.inCur, l.inOp, l.inTop = iTab, next, top
		case loopOr:
			c.orLoop(w, lp.eq.i, f.dupOK, brk, l)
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
				r := c.codeTemp(x.Right)
				w.disable(start)
				c.emit(vdbe.Op{Opcode: moveOps[x.Op], P1: cur, P2: brk, P3: r})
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
				c.code(x.Right, endReg)
				strict := x.Op == parse.OpLt || x.Op == parse.OpGt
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
				w.disable(end)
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
		for i := range w.terms {
			t := &w.terms[i]
			if t.virtual || t.coded {
				continue
			}
			c.ifFalse(t.e, cont, vdbe.JumpIfNull)
			t.coded = true
		}
	}
	l.brk, l.cont = brk, cont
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
func (c *compiler) orLoop(w *whereClause, i int, dupOK bool, brk int, l *whereLoop) {
	const cur = 0
	orWc := w.terms[i].orWc
	c.nTab++ // iCovCur: the covering index an index loop could share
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
			if k == i || t.virtual || t.coded || !w.woAll(k) {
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
		if !ot.leftCol && ot.andWc == nil {
			continue
		}
		if ot.e == nil {
			// A virtual term without an expression (x>NULL of x IS NOT
			// NULL) never offers a rowid constraint.
			c.setUnsupported(fmt.Errorf("unsupported: an OR branch without an expression"))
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
			return
		}
		if c.err != nil {
			continue // the next branch is still analyzed
		}
		sl := c.whereBegin(sub, c.plan(sub, planReq{orSub: true}), whereFlags{orSub: true}, 0, 0)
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
		c.whereEnd(sl)
	}
	c.ops[iRetInit].P1 = c.addr()
	c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: brk})
	c.resolveLabel(iLoopBody)
	l.loopOp, l.loopP1, l.loopStart = vdbe.OpReturn, regReturn, c.addr()
	w.disable(i)
}

// moveOps is aMoveOp of wherecode.c: the seek for the first row of a
// rowid range whose start bound has the operator.
var moveOps = map[parse.Op]vdbe.Opcode{
	parse.OpGt: vdbe.OpSeekGT, parse.OpLe: vdbe.OpSeekLE,
	parse.OpLt: vdbe.OpSeekLT, parse.OpGe: vdbe.OpSeekGE,
}

// whereEnd is sqlite3WhereEnd: the continue label, Next (or the OR
// loop's Return), the break label.
func (c *compiler) whereEnd(l *whereLoop) {
	c.resolveLabel(l.cont)
	if l.loopOp != 0 {
		c.emit(vdbe.Op{Opcode: l.loopOp, P1: l.loopP1, P2: l.loopStart, P5: l.loopP5})
	}
	if l.inOp != 0 {
		c.emit(vdbe.Op{Opcode: l.inOp, P1: l.inCur, P2: l.inTop})
	}
	c.resolveLabel(l.brk)
}
