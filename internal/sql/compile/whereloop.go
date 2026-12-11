package compile

import (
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
// were analyzed: the terms that read no table, the table opened with
// openOp (P4 nCol), the rowid lookup or range or full scan, and the other
// terms. With OP_OpenWrite the loop is a one-pass loop.
func (c *compiler) whereBegin(w *whereClause, openOp vdbe.Opcode, nCol int) *whereLoop {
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
		c.emit(vdbe.Op{Opcode: openOp, P1: cur, P2: int(c.tab.Root), P4: nCol, Comment: c.tab.Name})
		if openOp == vdbe.OpOpenWrite {
			l.onePass = onePassMulti
		}
		if eq := w.firstRowid(parse.OpEq, parse.OpIs); eq >= 0 {
			// codeEqualityTerm, then a single-row lookup.
			reg := c.newReg()
			r := c.codeTarget(w.terms[eq].e.Right, reg)
			w.disable(eq)
			c.emit(vdbe.Op{Opcode: vdbe.OpSeekRowid, P1: cur, P2: cont, P3: r})
			if l.onePass != onePassOff {
				l.onePass = onePassSingle
			}
		} else {
			btm, top := w.rowidRange()
			if btm >= 0 {
				x := w.terms[btm].e
				r := c.codeTemp(x.Right)
				w.disable(btm)
				op := vdbe.OpSeekGE
				if x.Op == parse.OpGt {
					op = vdbe.OpSeekGT
				}
				c.emit(vdbe.Op{Opcode: op, P1: cur, P2: brk, P3: r})
			} else {
				c.emit(vdbe.Op{Opcode: vdbe.OpRewind, P1: cur, P2: brk})
			}
			var testOp vdbe.Opcode
			endReg := 0
			if top >= 0 {
				x := w.terms[top].e
				endReg = c.newReg()
				c.code(x.Right, endReg)
				testOp = vdbe.OpGt
				if x.Op == parse.OpLt {
					testOp = vdbe.OpGe
				}
				w.disable(top)
			}
			loopOp, loopStart = vdbe.OpNext, c.addr()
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

// whereEnd is sqlite3WhereEnd: the continue label, Next, the break label.
func (c *compiler) whereEnd(l *whereLoop) {
	c.resolveLabel(l.cont)
	if l.loopOp != 0 {
		c.emit(vdbe.Op{Opcode: l.loopOp, P1: l.cur, P2: l.loopStart, P5: 1})
	}
	c.resolveLabel(l.brk)
}
