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
	loopOp         vdbe.Opcode
	loopStart      int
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

// whereBegin codes the WHERE loop over c.tab (if any) after the terms of w
// were analyzed and pl planned: the terms that read no table, the table
// opened, the loop pl chose, and the other terms.
//
// desire is the one-pass loop asked for: onePassOff (none), onePassSingle
// (WHERE_ONEPASS_DESIRED: only for a single-row lookup) or onePassMulti
// (with WHERE_ONEPASS_MULTIROW: any loop). A one-pass loop opens the table
// with OP_OpenWrite (P4 nColWrite), others with OP_OpenRead (P4 nColRead).
func (c *compiler) whereBegin(w *whereClause, pl *wherePlan, desire, nColRead, nColWrite int) *whereLoop {
	const cur = 0
	l := &whereLoop{cur: cur}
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
		lp := pl.loop
		if w.rowidByEquivalence() {
			c.setUnsupported(fmt.Errorf("unsupported: rowid constraint through a column equivalence"))
		}
		switch {
		case lp.kind == loopEq && desire != onePassOff:
			l.onePass = onePassSingle
		case lp.kind != loopEq && desire == onePassMulti:
			l.onePass = onePassMulti
		}
		if l.onePass != onePassOff {
			c.emit(vdbe.Op{Opcode: vdbe.OpOpenWrite, P1: cur, P2: int(c.tab.Root), P4: nColWrite, Comment: c.tab.Name})
		} else {
			c.emit(vdbe.Op{Opcode: vdbe.OpOpenRead, P1: cur, P2: int(c.tab.Root), P4: nColRead, Comment: c.tab.Name})
		}
		switch lp.kind {
		case loopEq:
			// codeEqualityTerm, then a single-row lookup.
			reg := c.newReg()
			r := c.codeTarget(lp.eq.t.e.Right, reg)
			w.disable(lp.eq.i)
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
		default:
			// A rowid range (wherecode.c Case 3) or a full scan (Case 6);
			// backwards, the bounds swap. An OR loop is not implemented:
			// the statement is refused, and a scan stands in for it.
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
	l.brk, l.cont, l.loopOp, l.loopStart = brk, cont, loopOp, loopStart
	return l
}

// moveOps is aMoveOp of wherecode.c: the seek for the first row of a
// rowid range whose start bound has the operator.
var moveOps = map[parse.Op]vdbe.Opcode{
	parse.OpGt: vdbe.OpSeekGT, parse.OpLe: vdbe.OpSeekLE,
	parse.OpLt: vdbe.OpSeekLT, parse.OpGe: vdbe.OpSeekGE,
}

// whereEnd is sqlite3WhereEnd: the continue label, Next, the break label.
func (c *compiler) whereEnd(l *whereLoop) {
	c.resolveLabel(l.cont)
	if l.loopOp != 0 {
		c.emit(vdbe.Op{Opcode: l.loopOp, P1: l.cur, P2: l.loopStart, P5: 1})
	}
	if l.inOp != 0 {
		c.emit(vdbe.Op{Opcode: l.inOp, P1: l.inCur, P2: l.inTop})
	}
	c.resolveLabel(l.brk)
}
