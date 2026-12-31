package compile

import (
	"errors"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// opflagTypeofArg is OPFLAG_TYPEOFARG on OP_Column: only the type of the
// value is needed. This package reads the value all the same.
const opflagTypeofArg = 0x80

// codeIN is sqlite3ExprCodeIN for x IN (list): it jumps to destIfFalse
// when x is not in the list and to destIfNull when the result is NULL,
// and falls through when it is. The list is compared element by element
// (IN_INDEX_NOOP) when it has at most two elements or is not constant;
// otherwise it is put once in an ephemeral index (IN_INDEX_EPH).
func (c *compiler) codeIN(e *parse.Expr, destIfFalse, destIfNull int) {
	if e.Left.Op == parse.OpSelect && vectorSize(e.Left) > 1 {
		c.failRow(e.Left) // sqlite3ExprCheckIN
		return
	}
	if vectorSize(e.Left) > 1 {
		// sqlite3 makes the list a subquery (VALUES).
		c.codeVector(e.Left)
		for _, x := range e.List {
			c.codeVector(x)
		}
		for _, x := range e.Left.List {
			c.collSeq(x)
		}
		c.unsupported = errors.New("unsupported: row values in IN")
		return
	}
	left := e.Left
	// VdbeNoopComment "begin IN expr": an OP_Noop in a build with EXPLAIN
	// comments.
	c.emit(vdbe.Op{Opcode: vdbe.OpNoop})
	aff := affinity(left) // exprINAffinity of a list
	noop := len(e.List) <= 2
	for _, x := range e.List {
		noop = noop || !exprConst(x, false) // sqlite3InRhsIsConstant
	}
	rRhsHasNull := 0
	iTab := 0
	if !noop {
		iTab = c.nTab
		c.nTab++
		if destIfFalse != destIfNull {
			rRhsHasNull = c.newReg()
		}
		c.codeRhsOfIN(e, iTab)
		if rRhsHasNull != 0 {
			// sqlite3SetHasNullFlag: the smallest entry, NULL if there is
			// a NULL.
			c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 0, P2: rRhsHasNull})
			a := c.emit(vdbe.Op{Opcode: vdbe.OpRewind, P1: iTab})
			c.emit(vdbe.Op{Opcode: vdbe.OpColumn, P1: iTab, P2: 0, P3: rRhsHasNull, P5: opflagTypeofArg})
			c.jumpHere(a)
		}
	}
	// The left operand, without factoring out a constant.
	saved := c.okConstFactor
	c.okConstFactor = false
	rLhs := c.codeTemp(left)
	c.okConstFactor = saved

	if noop {
		coll := c.inCollation(left)
		labelOk := c.newLabel()
		regCkNull := 0
		if destIfNull != destIfFalse {
			regCkNull = c.newReg()
			c.emit(vdbe.Op{Opcode: vdbe.OpBitAnd, P1: rLhs, P2: rLhs, P3: regCkNull})
		}
		for i, x := range e.List {
			r2 := c.codeTemp(x)
			if regCkNull != 0 && canBeNull(x, c.tab) {
				c.emit(vdbe.Op{Opcode: vdbe.OpBitAnd, P1: regCkNull, P2: r2, P3: regCkNull})
			}
			if i < len(e.List)-1 || destIfNull != destIfFalse {
				op := vdbe.OpEq
				if rLhs == r2 {
					op = vdbe.OpNotNull
				}
				c.emit(vdbe.Op{Opcode: op, P1: rLhs, P2: labelOk, P3: r2, P4: coll, P5: uint16(aff)})
			} else {
				op := vdbe.OpNe
				if rLhs == r2 {
					op = vdbe.OpIsNull
				}
				c.emit(vdbe.Op{Opcode: op, P1: rLhs, P2: destIfFalse, P3: r2, P4: coll, P5: uint16(aff) | vdbe.JumpIfNull})
			}
		}
		if regCkNull != 0 {
			c.emit(vdbe.Op{Opcode: vdbe.OpIsNull, P1: regCkNull, P2: destIfNull})
			c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: destIfFalse})
		}
		c.resolveLabel(labelOk)
		return
	}

	// Step 2: a NULL left operand.
	if c.err != nil {
		return
	}
	destStep2, destStep6 := destIfFalse, 0
	if destIfNull != destIfFalse {
		destStep6 = c.newLabel()
		destStep2 = destStep6
	}
	if canBeNull(left, c.tab) {
		c.emit(vdbe.Op{Opcode: vdbe.OpIsNull, P1: rLhs, P2: destStep2})
	}
	// Step 3: the search.
	if destIfFalse == destIfNull {
		c.emit(vdbe.Op{Opcode: vdbe.OpNotFound, P1: iTab, P2: destIfFalse, P3: rLhs, P4: 1})
		return
	}
	addrTruthOp := c.emit(vdbe.Op{Opcode: vdbe.OpFound, P1: iTab, P3: rLhs, P4: 1})
	// Step 4: not found, and no NULL in the list: false.
	if rRhsHasNull != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpNotNull, P1: rRhsHasNull, P2: destIfFalse})
	}
	// Step 6: NULL if the first entry compares as NULL, else false.
	c.resolveLabel(destStep6)
	c.emit(vdbe.Op{Opcode: vdbe.OpRewind, P1: iTab, P2: destIfFalse})
	r3 := c.newReg()
	c.emit(vdbe.Op{Opcode: vdbe.OpColumn, P1: iTab, P2: 0, P3: r3})
	c.emit(vdbe.Op{Opcode: vdbe.OpNe, P1: rLhs, P2: destIfFalse, P3: r3, P4: c.inCollation(left)})
	c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: destIfNull})
	c.jumpHere(addrTruthOp)
}

// codeRhsOfIN is sqlite3CodeRhsOfIN for a list: a subroutine, run once, that
// fills the ephemeral index iTab with the list's values under the left
// operand's affinity and collation. A list that is not constant is no
// subroutine, and is read each time.
//
// An expression coded before (EP_Subrtn), or copied from one, calls that
// subroutine and opens a second cursor on its index: the branches of an OR
// loop share the terms pushed into them, and an OR in a branch copies them.
func (c *compiler) codeRhsOfIN(e *parse.Expr, iTab int) {
	if s, ok := e.Subrtn.(*inSub); ok && s.c == c {
		addrOnce := c.emit(vdbe.Op{Opcode: vdbe.OpOnce})
		c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: s.regReturn, P2: s.iAddr})
		c.emit(vdbe.Op{Opcode: vdbe.OpOpenDup, P1: iTab, P2: s.iTab})
		c.jumpHere(addrOnce)
		return
	}
	regReturn := c.newReg()
	iAddr := c.emit(vdbe.Op{Opcode: vdbe.OpBeginSubrtn, P2: regReturn}) + 1
	e.Subrtn = &inSub{c: c, regReturn: regReturn, iAddr: iAddr, iTab: iTab}
	addrOnce := c.emit(vdbe.Op{Opcode: vdbe.OpOnce})
	coll, err := lookupCollation(nnColl(c.collSeq(e.Left)))
	if err != nil {
		c.fail(err)
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpOpenEphemeral, P1: iTab, P2: 1,
		P4: &vdbe.KeyInfo{NKey: 1, Colls: []vdbe.Collation{coll}, Flags: []uint8{0}}})
	aff := affinity(e.Left)
	switch {
	case aff <= byte(vdbe.AffNone):
		aff = byte(vdbe.AffBlob)
	case aff == byte(vdbe.AffReal):
		aff = byte(vdbe.AffNumeric)
	}
	r1, r2 := c.newReg(), c.newReg()
	for _, x := range e.List {
		if addrOnce >= 0 && !exprConst(x, false) {
			c.toNoop(addrOnce - 1)
			c.toNoop(addrOnce)
			e.Subrtn = nil
			addrOnce = -1
		}
		c.code(x, r1)
		c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: r1, P2: 1, P3: r2, P4: string([]byte{aff})})
		c.emit(vdbe.Op{Opcode: vdbe.OpIdxInsert, P1: iTab, P2: r2, P3: r1, P4: 1})
	}
	if addrOnce < 0 {
		return
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpNullRow, P1: iTab})
	c.jumpHere(addrOnce)
	c.emit(vdbe.Op{Opcode: vdbe.OpReturn, P1: regReturn, P2: iAddr, P3: 1})
}

// inSub is the subroutine of an IN list: its return register, its first
// address (after OP_BeginSubrtn), and the ephemeral index it fills, in the
// statement of c.
type inSub struct {
	c                      *compiler
	regReturn, iAddr, iTab int
}

// inCollation is the collation sqlite3ExprCodeIN compares with: the left
// operand's (sqlite3ExprCollSeq), none meaning BINARY.
func (c *compiler) inCollation(left *parse.Expr) vdbe.Collation {
	k := c.collSeq(left)
	if k.name == "" {
		return nil
	}
	coll, err := lookupCollation(k.name)
	if err != nil {
		c.fail(err)
	}
	return coll
}
