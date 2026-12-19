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
}

// whereBegin codes the WHERE loop over c.tab (if any) after the terms of w
// were analyzed: the terms that read no table, the table opened, the rowid
// lookup or range or full scan, and the other terms.
//
// desire is the one-pass loop asked for: onePassOff (none), onePassSingle
// (WHERE_ONEPASS_DESIRED: only for a single-row lookup) or onePassMulti
// (with WHERE_ONEPASS_MULTIROW: any loop). A one-pass loop opens the table
// with OP_OpenWrite (P4 nColWrite), others with OP_OpenRead (P4 nColRead).
func (c *compiler) whereBegin(w *whereClause, desire, nColRead, nColWrite int) *whereLoop {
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
		eq := w.firstRowid(parse.OpEq, parse.OpIs)
		if w.rowidByEquivalence() && c.unsupported == nil {
			c.unsupported = fmt.Errorf("unsupported: rowid constraint through a column equivalence")
		}
		switch {
		case eq >= 0 && desire != onePassOff:
			l.onePass = onePassSingle
		case eq < 0 && desire == onePassMulti:
			l.onePass = onePassMulti
		}
		if l.onePass != onePassOff {
			c.emit(vdbe.Op{Opcode: vdbe.OpOpenWrite, P1: cur, P2: int(c.tab.Root), P4: nColWrite, Comment: c.tab.Name})
		} else {
			c.emit(vdbe.Op{Opcode: vdbe.OpOpenRead, P1: cur, P2: int(c.tab.Root), P4: nColRead, Comment: c.tab.Name})
		}
		if eq >= 0 {
			// codeEqualityTerm, then a single-row lookup.
			reg := c.newReg()
			r := c.codeTarget(w.terms[eq].e.Right, reg)
			w.disable(eq)
			c.emit(vdbe.Op{Opcode: vdbe.OpSeekRowid, P1: cur, P2: cont, P3: r})
		} else {
			// A rowid range (wherecode.c Case 3) or a full scan (Case 6);
			// backwards, the bounds swap.
			start, end := w.rowidRange()
			if w.rev {
				start, end = end, start
			}
			if start >= 0 {
				x := w.terms[start].e
				r := c.codeTemp(x.Right)
				w.disable(start)
				c.emit(vdbe.Op{Opcode: moveOps[x.Op], P1: cur, P2: brk, P3: r})
			} else if w.rev {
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
				case strict && w.rev:
					testOp = vdbe.OpLe
				case strict:
					testOp = vdbe.OpGe
				case w.rev:
					testOp = vdbe.OpLt
				default:
					testOp = vdbe.OpGt
				}
				w.disable(end)
			}
			loopOp, loopStart = vdbe.OpNext, c.addr()
			if w.rev {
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
	c.resolveLabel(l.brk)
}
