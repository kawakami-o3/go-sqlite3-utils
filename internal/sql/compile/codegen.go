package compile

import (
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/fp"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// Expression code generation follows sqlite3's expr.c: the functions below
// are sqlite3ExprCodeTarget, sqlite3ExprCodeTemp, sqlite3ExprCode,
// sqlite3ExprCodeRunJustOnce, sqlite3ExprIfTrue / sqlite3ExprIfFalse and
// their helpers, so that the same opcodes come out in the same order.

// constExpr is one entry of sqlite3's pParse->pConstExpr: an expression
// coded once after the main program, into reg.
type constExpr struct {
	e        *parse.Expr
	reg      int
	reusable bool
}

func (c *compiler) emit(op vdbe.Op) int {
	c.ops = append(c.ops, op)
	return len(c.ops) - 1
}

func (c *compiler) addr() int { return len(c.ops) }

func (c *compiler) newReg() int {
	c.nMem++
	return c.nMem
}

// Labels are negative jump targets, patched when the program is done.
func (c *compiler) newLabel() int {
	c.labels = append(c.labels, -1)
	return -len(c.labels)
}

func (c *compiler) resolveLabel(l int) { c.labels[-l-1] = c.addr() }

// jumpHere is sqlite3VdbeJumpHere: P2 of the instruction at addr becomes
// the next address.
func (c *compiler) jumpHere(addr int) { c.ops[addr].P2 = c.addr() }

// fail is sqlite3ErrorMsg: a later error replaces an earlier one. Coding goes
// on after an error, as in sqlite3, except where sqlite3 looks at
// pParse->nErr.
func (c *compiler) fail(err error) { c.err = err }

var compareOps = map[parse.Op]vdbe.Opcode{
	parse.OpEq: vdbe.OpEq, parse.OpNe: vdbe.OpNe, parse.OpLt: vdbe.OpLt,
	parse.OpLe: vdbe.OpLe, parse.OpGt: vdbe.OpGt, parse.OpGe: vdbe.OpGe,
}

// invertOp is the comparison that is true exactly when op is false.
var invertOp = map[parse.Op]parse.Op{
	parse.OpEq: parse.OpNe, parse.OpNe: parse.OpEq, parse.OpLt: parse.OpGe,
	parse.OpGe: parse.OpLt, parse.OpGt: parse.OpLe, parse.OpLe: parse.OpGt,
	parse.OpIsNull: parse.OpNotNull, parse.OpNotNull: parse.OpIsNull,
}

var arithOps = map[parse.Op]vdbe.Opcode{
	parse.OpPlus: vdbe.OpAdd, parse.OpMinus: vdbe.OpSubtract, parse.OpStar: vdbe.OpMultiply,
	parse.OpSlash: vdbe.OpDivide, parse.OpRem: vdbe.OpRemainder, parse.OpConcat: vdbe.OpConcat,
	parse.OpBitAnd: vdbe.OpBitAnd, parse.OpBitOr: vdbe.OpBitOr,
	parse.OpLShift: vdbe.OpShiftLeft, parse.OpRShift: vdbe.OpShiftRight,
}

// codeTarget is sqlite3ExprCodeTarget: code e, preferably into target,
// and return the register holding the result.
func (c *compiler) codeTarget(e *parse.Expr, target int) int {
	for {
		if c.codeIndexed(e, target) {
			return target
		}
		switch e.Op {
		case parse.OpCollate, parse.OpUPlus:
			if e.Op == parse.OpCollate && !hasCollate(e) {
				c.code(e.Left, target)
				c.emit(vdbe.Op{Opcode: vdbe.OpClrSubtype, P1: target})
				return target
			}
			e = e.Left
			continue
		}
		break
	}
	switch e.Op {
	case opAggColumn, opIndexColumn, parse.OpColumn:
		if e.Op != parse.OpColumn {
			if reg := c.codeAggColumn(e, target); reg != 0 {
				return reg
			}
		}
		if e.Fixed != nil {
			reg := c.codeTarget(e.Fixed, target)
			if aff := affinity(e); aff > byte(vdbe.AffBlob) {
				c.emit(vdbe.Op{Opcode: vdbe.OpAffinity, P1: reg, P2: 1, P4: string([]byte{aff})})
			}
			return reg
		}
		if c.regRow != 0 && e.Op == parse.OpColumn {
			reg := c.regRow + 1 + e.ColIdx
			if affinity(e) != byte(vdbe.AffReal) {
				return reg
			}
			c.emit(vdbe.Op{Opcode: vdbe.OpSCopy, P1: reg, P2: target})
			c.emit(vdbe.Op{Opcode: vdbe.OpRealAffinity, P1: target})
			return target
		}
		if reg := c.codePartial(e, target); reg != 0 {
			return reg
		}
		c.codeColumnOf(e, target)
	case parse.OpInteger:
		c.codeInteger(e, false, target)
	case parse.OpTrueFalse:
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: b2i(truthValue(e)), P2: target})
	case parse.OpFloat:
		c.codeReal(e.Text, false, target)
	case parse.OpString:
		c.emit(vdbe.Op{Opcode: vdbe.OpString8, P2: target, P4: e.Text})
	case parse.OpBlob:
		b, _ := hex.DecodeString(e.Text)
		c.emit(vdbe.Op{Opcode: vdbe.OpBlob, P1: len(b), P2: target, P4: b})
	case opRegister:
		return e.Cursor
	case opIfNullRow:
		if e.AggInfo != nil {
			if r := c.codeAggColumn(e, target); r != 0 {
				return r
			}
		}
		skip := c.emit(vdbe.Op{Opcode: vdbe.OpIfNullRow, P1: e.Cursor, P3: target})
		// The NULL would overwrite the register of a constant.
		ok := c.okConstFactor
		c.okConstFactor = false
		c.code(e.Left, target)
		c.okConstFactor = ok
		c.jumpHere(skip)
	case parse.OpCast:
		c.code(e.Left, target)
		c.emit(vdbe.Op{Opcode: vdbe.OpCast, P1: target, P2: int(affinityType(e.Text))})
	case parse.OpIs, parse.OpIsNot, parse.OpEq, parse.OpNe, parse.OpLt, parse.OpLe, parse.OpGt, parse.OpGe:
		op, p5 := e.Op, 0
		if op == parse.OpIs || op == parse.OpIsNot {
			op, p5 = map[bool]parse.Op{true: parse.OpEq, false: parse.OpNe}[op == parse.OpIs], vdbe.NullEq
		}
		if vectorSize(e.Left) > 1 {
			c.codeVectorCompare(e, target, op, p5)
			break
		}
		r1, r2, skip := c.codeOperands(e, p5 != vdbe.NullEq)
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 1, P2: target})
		c.codeCompare(e.Left, e.Right, op, r1, r2, c.addr()+2, p5, e.Has(parse.FlagCommuted))
		if p5 == vdbe.NullEq {
			c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 0, P2: target})
		} else {
			c.emit(vdbe.Op{Opcode: vdbe.OpZeroOrNull, P1: r1, P2: target, P3: r2})
			c.nullIfSkipped(skip, target)
		}
	case parse.OpAnd, parse.OpOr:
		return c.codeAndOr(e, target)
	case parse.OpPlus, parse.OpMinus, parse.OpStar, parse.OpSlash, parse.OpRem, parse.OpConcat,
		parse.OpBitAnd, parse.OpBitOr, parse.OpLShift, parse.OpRShift:
		r1, r2, skip := c.codeOperands(e, true)
		c.emit(vdbe.Op{Opcode: arithOps[e.Op], P1: r2, P2: r1, P3: target})
		c.nullIfSkipped(skip, target)
	case parse.OpUMinus:
		switch e.Left.Op {
		case parse.OpInteger:
			c.codeInteger(e.Left, true, target)
		case parse.OpFloat:
			c.codeReal(e.Left.Text, true, target)
		default:
			r1 := c.codeTemp(&parse.Expr{Op: parse.OpInteger, Text: "0"})
			r2 := c.codeTemp(e.Left)
			c.emit(vdbe.Op{Opcode: vdbe.OpSubtract, P1: r2, P2: r1, P3: target})
		}
	case parse.OpBitNot, parse.OpNot:
		r1 := c.codeTemp(e.Left)
		op := vdbe.OpNot
		if e.Op == parse.OpBitNot {
			op = vdbe.OpBitNot
		}
		c.emit(vdbe.Op{Opcode: op, P1: r1, P2: target})
	case parse.OpTruth:
		r1 := c.codeTemp(e.Left)
		isTrue := truthValue(e.Right)
		bNormal := !e.Not
		c.emit(vdbe.Op{Opcode: vdbe.OpIsTrue, P1: r1, P2: target, P3: b2i(!isTrue), P4: b2i(isTrue != bNormal)})
	case parse.OpIsNull, parse.OpNotNull:
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 1, P2: target})
		r1 := c.codeTemp(e.Left)
		op := vdbe.OpIsNull
		if e.Op == parse.OpNotNull {
			op = vdbe.OpNotNull
		}
		a := c.emit(vdbe.Op{Opcode: op, P1: r1})
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 0, P2: target})
		c.jumpHere(a)
	case opNulls:
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: target, P3: target + e.Cursor - 1})
	case parse.OpFunction:
		if e.Flags&parse.FlagAgg != 0 {
			// TK_AGG_FUNCTION.
			a, ok := e.AggInfo.(*aggInfo)
			if !ok {
				c.fail(fmt.Errorf("misuse of aggregate: %s()", e.Text))
				break
			}
			return a.funcReg(e.Agg)
		}
		if c.okConstFactor && exprConst(e, true) {
			return c.runJustOnce(e, -1)
		}
		if !c.checkFunction(e) {
			break
		}
		switch inlineFunc(parse.FoldName(e.Text)) {
		case inlineCoalesce:
			c.codeCoalesce(e.List, target)
			return target
		case inlineIif:
			return c.codeTarget(&parse.Expr{Op: parse.OpCase, List: e.List}, target)
		case inlineLikely:
			return c.codeTarget(e.List[0], target)
		}
		n := len(e.List)
		r1 := c.nMem + 1
		c.nMem += n
		// The registers of constants are not used again.
		if !slices.ContainsFunc(e.List[:min(n, 32)], func(a *parse.Expr) bool { return exprConst(a, false) }) {
			at := c.temps.get(n)
			defer c.temps.release(at, n)
		}
		for i, a := range e.List {
			if c.okConstFactor && exprConst(a, true) {
				c.runJustOnce(a, r1+i)
			} else if in := c.codeTarget(a, r1+i); in != r1+i {
				c.emit(vdbe.Op{Opcode: vdbe.OpSCopy, P1: in, P2: r1 + i})
			}
		}
		if needsCollation(e) {
			c.emit(vdbe.Op{Opcode: vdbe.OpCollSeq, P4: c.funcCollation(e.List)})
		}
		f := vdbe.FindFunc(parse.FoldName(e.Text), n)
		op := vdbe.OpFunction
		if e.Has(parse.FlagPure) {
			op = vdbe.OpPureFunc
		}
		c.emit(vdbe.Op{Opcode: op, P2: r1, P3: target, P4: f, P5: uint16(n)})
	case opCoalesce:
		c.codeCoalesce(e.List, target)
	case parse.OpBetween:
		c.codeBetween(e, target, nil, 0)
	case parse.OpIn:
		destIfFalse, destIfNull := c.newLabel(), c.newLabel()
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: target})
		c.codeIN(e, destIfFalse, destIfNull)
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 1, P2: target})
		c.resolveLabel(destIfFalse)
		c.emit(vdbe.Op{Opcode: vdbe.OpAddImm, P1: target})
		c.resolveLabel(destIfNull)
	case parse.OpCase:
		c.codeCase(e, target)
	case parse.OpVector:
		c.fail(errRowValue)
	case parse.OpSelect, parse.OpExists:
		if vectorSize(e) > 1 {
			c.failRow(e)
			break
		}
		return c.codeSubquery(e)
	case parse.OpSelectColumn:
		s, ok := e.Left.Subrtn.(*subRtn)
		if !ok || s.c != c || c.withinRJ > s.withinRJ {
			// In the subroutine of a RIGHT JOIN, what was computed before it is
			// not that of the rows without a match.
			c.codeSubquery(e.Left)
			if s, ok = e.Left.Subrtn.(*subRtn); !ok || s.c != c {
				break // after an error
			}
			s.withinRJ = c.withinRJ
		}
		n := vectorSize(e.Left)
		if s.reg == 0 && c.err != nil {
			n = 1 // sqlite3 makes a subquery with an error a TK_ERROR
		}
		if n != e.Cursor {
			c.fail(fmt.Errorf("%d columns assigned %d values", e.Cursor, n))
		}
		return s.reg + e.ColIdx
	default: // OpNull
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: target})
	}
	return target
}

// codeColumn codes column i of the table (-1 for the rowid).
func (c *compiler) codeColumn(i, target int) { c.getColumn(c.tab, c.cur, i, target) }

// codeColumnOf codes the OpColumn e, of the table or of one of an outer query.
func (c *compiler) codeColumnOf(e *parse.Expr, target int) {
	c.getColumn(e.Tab.(*schema.Table), e.Cursor, e.ColIdx, target)
}

// getColumn is sqlite3ExprCodeGetColumnOfTable.
func (c *compiler) getColumn(tab *schema.Table, cur, i, target int) {
	if i < 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpRowid, P1: cur, P2: target})
		return
	}
	col := tab.Columns[i]
	op := vdbe.Op{Opcode: vdbe.OpColumn, P1: cur, P2: i, P3: target, Comment: col.Name}
	if col.HasDefault {
		// sqlite3 puts the default value in P4, for rows that predate the
		// column. Evaluating defaults is not implemented yet, so such rows
		// fail instead of reading as NULL.
		op.P4 = fmt.Errorf("unsupported: DEFAULT value of column %s for a row written before the column was added", col.Name)
	}
	c.emit(op)
	if colAffinity(col.Affinity) == byte(vdbe.AffReal) {
		c.emit(vdbe.Op{Opcode: vdbe.OpRealAffinity, P1: target})
	}
}

// codeInteger is sqlite3's codeInteger.
func (c *compiler) codeInteger(e *parse.Expr, neg bool, target int) {
	if v, ok := parse.Int32Value(e.Text); ok {
		if neg {
			v = -v
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: int(v), P2: target})
		return
	}
	value, rc := decOrHexToI64(e.Text)
	if rc == 3 && !neg || rc == 2 || neg && value == math.MinInt64 {
		if len(e.Text) > 1 && e.Text[0] == '0' && (e.Text[1] == 'x' || e.Text[1] == 'X') {
			sign := ""
			if neg {
				sign = "-"
			}
			c.fail(fmt.Errorf("hex literal too big: %s%s", sign, e.Text))
			return
		}
		c.codeReal(e.Text, neg, target)
		return
	}
	if neg {
		if rc == 3 {
			value = math.MinInt64
		} else {
			value = -value
		}
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpInt64, P2: target, P4: value})
}

// decOrHexToI64 is sqlite3DecOrHexToI64 for an integer literal: rc is 0
// for a value that fits, 2 for overflow and 3 for 9223372036854775808.
func decOrHexToI64(s string) (int64, int) {
	if len(s) > 1 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X') {
		h := strings.TrimLeft(s[2:], "0")
		var u uint64
		for i := 0; i < len(h); i++ {
			d, _ := strconv.ParseUint(h[i:i+1], 16, 8)
			u = u*16 + d
		}
		if len(h) > 16 {
			return int64(u), 2
		}
		return int64(u), 0
	}
	u, err := strconv.ParseUint(s, 10, 64)
	switch {
	case err != nil || u > 1<<63:
		return 0, 2
	case u == 1<<63:
		return math.MaxInt64, 3
	}
	return int64(u), 0
}

// codeReal is sqlite3's codeReal.
func (c *compiler) codeReal(text string, neg bool, target int) {
	v, _, _ := fp.AtoF([]byte(text))
	if neg {
		v = -v
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpReal, P2: target, P4: v})
}

// codeTemp is sqlite3ExprCodeTemp.
func (c *compiler) codeTemp(e *parse.Expr) int {
	e = skipCollateAndLikely(e)
	if c.okConstFactor && e.Op != opRegister && exprConst(e, true) {
		return c.runJustOnce(e, -1)
	}
	return c.codeTarget(e, c.newReg())
}

// code is sqlite3ExprCode: the result always ends up in target.
func (c *compiler) code(e *parse.Expr, target int) {
	in := c.codeTarget(e, target)
	if in != target {
		op := vdbe.OpSCopy
		if x := skipCollateAndLikely(e); x.Op == opRegister || x.Has(parse.FlagSubquery) {
			op = vdbe.OpCopy
		}
		c.emit(vdbe.Op{Opcode: op, P1: in, P2: target})
	}
}

// runJustOnce is sqlite3ExprCodeRunJustOnce. regDest < 0 asks for a new
// register, and allows sharing it with an equal constant.
func (c *compiler) runJustOnce(e *parse.Expr, regDest int) int {
	if regDest < 0 {
		for _, k := range c.consts {
			if k.reusable && exprEqual(k.e, e) {
				return k.reg
			}
		}
	}
	e = e.Copy()
	if hasFunc(e) {
		a := c.emit(vdbe.Op{Opcode: vdbe.OpOnce})
		c.okConstFactor = false
		if regDest < 0 {
			regDest = c.newReg()
		}
		c.code(e, regDest)
		c.okConstFactor = true
		c.jumpHere(a)
		return regDest
	}
	k := constExpr{e: e, reusable: regDest < 0}
	if regDest < 0 {
		regDest = c.newReg()
	}
	k.reg = regDest
	c.consts = append(c.consts, k)
	return regDest
}

// rightFirst is exprEvalRhsFirst: only the left operand of e has a subquery,
// so the right one, which may make it unnecessary, is computed first.
func rightFirst(e *parse.Expr) bool {
	return e.Left.Has(parse.FlagSubquery) && !e.Right.Has(parse.FlagSubquery)
}

// codeOperands codes the operands of a binary operator and returns their
// registers. With nulls, a NULL operand makes the result NULL: then it is
// exprComputeOperands, where skip is the address of a jump over an operand
// with a subquery for a NULL in the other one, or -1.
func (c *compiler) codeOperands(e *parse.Expr, nulls bool) (r1, r2, skip int) {
	skip = -1
	nulls = nulls && e.Has(parse.FlagSubquery)
	if nulls && rightFirst(e) && canBeNull(e.Right) {
		r2 = c.codeTemp(e.Right)
		skip = c.emit(vdbe.Op{Opcode: vdbe.OpIsNull, P1: r2})
		return c.codeTemp(e.Left), r2, skip
	}
	r1 = c.codeTemp(e.Left)
	if nulls && e.Right.Has(parse.FlagSubquery) && canBeNull(e.Left) {
		skip = c.emit(vdbe.Op{Opcode: vdbe.OpIsNull, P1: r1})
	}
	return r1, c.codeTemp(e.Right), skip
}

// nullIfSkipped makes target NULL for the jump skip of codeOperands.
func (c *compiler) nullIfSkipped(skip, target int) {
	if skip >= 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: c.addr() + 2})
		c.jumpHere(skip)
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: target})
	}
}

// codeAndOr is exprCodeTargetAndOr.
func (c *compiler) codeAndOr(e *parse.Expr, target int) int {
	if alt := simplifiedAndOr(e); alt != e {
		r1 := c.codeTarget(alt, target)
		c.emit(vdbe.Op{Opcode: vdbe.OpAnd, P1: r1, P2: r1, P3: target})
		return target
	}
	op, skipOp := vdbe.OpAnd, vdbe.OpIfNot
	if e.Op == parse.OpOr {
		op, skipOp = vdbe.OpOr, vdbe.OpIf
	}
	first, second := operandOrder(e)
	// When the first operand decides the result, a subquery in the second is
	// not run.
	r1 := c.codeTarget(first, target)
	skip := -1
	if second.Has(parse.FlagSubquery) {
		skip = c.emit(vdbe.Op{Opcode: skipOp, P1: r1})
	}
	r2 := c.codeTemp(second)
	c.emit(vdbe.Op{Opcode: op, P1: r2, P2: r1, P3: target})
	if skip >= 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: c.addr() + 2})
		c.jumpHere(skip)
		c.emit(vdbe.Op{Opcode: vdbe.OpOr, P1: r1, P2: r1, P3: target})
	}
	return target
}

// operandOrder is the operands of an AND or OR in the order they are computed.
func operandOrder(e *parse.Expr) (first, second *parse.Expr) {
	if rightFirst(e) {
		return e.Right, e.Left
	}
	return e.Left, e.Right
}

// codeCompare is sqlite3's codeCompare: in1 holds the left operand, in2
// the right one.
func (c *compiler) codeCompare(l, r *parse.Expr, op parse.Op, in1, in2, dest, jumpIfNull int, commuted bool) {
	if c.err != nil {
		return // without looking up the collation
	}
	var k collation
	if commuted {
		k = c.binaryCompareCollSeq(r, l)
	} else {
		k = c.binaryCompareCollSeq(l, r)
	}
	p5 := uint16(compareAffinity(l, affinity(r))) | uint16(jumpIfNull)
	var coll vdbe.Collation
	if k.name != "" {
		var err error
		if coll, err = lookupCollation(k.name); err != nil {
			c.fail(err)
		}
	}
	c.emit(vdbe.Op{Opcode: compareOps[op], P1: in2, P2: dest, P3: in1, P4: coll, P5: p5})
}

// codeVectorCompare is sqlite3's codeVectorCompare: the comparison e of two
// row values, as op and p5 (NullEq for IS and IS NOT), into dest.
func (c *compiler) codeVectorCompare(e *parse.Expr, dest int, op parse.Op, p5 int) {
	if c.err != nil {
		return
	}
	n := vectorSize(e.Left)
	if n != vectorSize(e.Right) {
		c.fail(errRowValue)
		return
	}
	opx := op // of all elements but the last
	switch op {
	case parse.OpLe:
		opx = parse.OpLt
	case parse.OpGe:
		opx = parse.OpGt
	case parse.OpNe:
		opx = parse.OpEq
	}
	done := c.newLabel()
	regLeft, regRight := 0, 0
	if e.Left.Op == parse.OpSelect {
		regLeft = c.codeSubquery(e.Left)
	}
	if e.Right.Op == parse.OpSelect {
		regRight = c.codeSubquery(e.Right)
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 1, P2: dest})
	for i := 0; ; i++ {
		l, r1 := c.vectorRegister(e.Left, i, regLeft)
		r, r2 := c.vectorRegister(e.Right, i, regRight)
		addrCmp := c.addr()
		c.codeCompare(l, r, opx, r1, r2, done, p5, e.Has(parse.FlagCommuted))
		if (opx == parse.OpLt || opx == parse.OpGt) && i < n-1 {
			addrCmp = c.emit(vdbe.Op{Opcode: vdbe.OpElseEq})
		}
		if p5 == vdbe.NullEq {
			c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 0, P2: dest})
		} else {
			c.emit(vdbe.Op{Opcode: vdbe.OpZeroOrNull, P1: r1, P2: dest, P3: r2})
		}
		if i == n-1 {
			break
		}
		if opx == parse.OpEq {
			c.emit(vdbe.Op{Opcode: vdbe.OpNotNull, P1: dest, P2: done})
		} else {
			c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: done})
			if i == n-2 {
				opx = op
			}
		}
		c.jumpHere(addrCmp)
	}
	c.resolveLabel(done)
	if op == parse.OpNe {
		c.emit(vdbe.Op{Opcode: vdbe.OpNot, P1: dest, P2: dest})
	}
}

// vectorRegister is exprVectorRegister: element i of the row value e, and
// the register that holds it. regSelect is the first register of e if it is a
// subquery, whose columns give the comparison no collation.
func (c *compiler) vectorRegister(e *parse.Expr, i, regSelect int) (*parse.Expr, int) {
	switch e.Op {
	case opRegister:
		return vectorField(e, i), e.Cursor + i
	case parse.OpSelect:
		return fieldExpr(e, i), regSelect + i
	}
	return e.List[i], c.codeTemp(e.List[i])
}

// codeVector is exprCodeVector: code e, which may be a row value, and return
// the first of the registers that hold it.
func (c *compiler) codeVector(e *parse.Expr) int {
	n := vectorSize(e)
	if n == 1 {
		return c.codeTemp(e)
	}
	if e.Op == parse.OpSelect {
		return c.codeSubquery(e)
	}
	reg := c.nMem + 1
	c.nMem += n
	for i, x := range e.List {
		// sqlite3ExprCodeFactorable
		if c.okConstFactor && exprConst(x, true) {
			c.runJustOnce(x, reg+i)
		} else {
			c.code(x.Copy(), reg+i)
		}
	}
	return reg
}

// codeBetween is exprCodeBetween: the left operand is computed once, and
// "x>=lo AND x<=hi" is coded with jump (IfTrue / IfFalse) or as a value.
func (c *compiler) codeBetween(e *parse.Expr, dest int, jump func(*parse.Expr, int, int), jumpIfNull int) {
	del := e.Left.Copy()
	and := &parse.Expr{Op: parse.OpAnd,
		Left:  &parse.Expr{Op: parse.OpGe, Left: del, Right: e.List[0]},
		Right: &parse.Expr{Op: parse.OpLe, Left: del, Right: e.List[1]},
	}
	toRegister(del, c.codeVector(del))
	if jump != nil {
		jump(and, dest, jumpIfNull)
	} else {
		c.codeTarget(and, dest)
	}
}

// codeCoalesce codes coalesce(list...).
func (c *compiler) codeCoalesce(list []*parse.Expr, target int) {
	end := c.newLabel()
	c.code(list[0], target)
	for _, x := range list[1:] {
		c.emit(vdbe.Op{Opcode: vdbe.OpNotNull, P1: target, P2: end})
		c.code(x, target)
	}
	c.resolveLabel(end)
}

// codeCase is the TK_CASE case of sqlite3ExprCodeTarget.
func (c *compiler) codeCase(e *parse.Expr, target int) {
	end := c.newLabel()
	var x *parse.Expr
	if e.Left != nil {
		x = e.Left.Copy()
		toRegister(x, c.codeVector(x))
	}
	n := len(e.List)
	for i := 0; i+1 < n; i += 2 {
		test := e.List[i]
		if x != nil {
			test = &parse.Expr{Op: parse.OpEq, Left: x, Right: e.List[i]}
		}
		next := c.newLabel()
		c.ifFalse(test, next, vdbe.JumpIfNull)
		c.code(e.List[i+1], target)
		c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: end})
		c.resolveLabel(next)
	}
	if n%2 == 1 {
		c.code(e.List[n-1], target)
	} else {
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: target})
	}
	c.resolveLabel(end)
}

// codeJumpCompare codes the comparison e, as op, for ifTrue and ifFalse.
func (c *compiler) codeJumpCompare(e *parse.Expr, op parse.Op, dest, jumpIfNull int) {
	r1, r2, skip := c.codeOperands(e, jumpIfNull != vdbe.NullEq)
	c.codeCompare(e.Left, e.Right, op, r1, r2, dest, jumpIfNull, e.Has(parse.FlagCommuted))
	switch {
	case skip < 0:
	case jumpIfNull != 0:
		c.ops[skip].P2 = dest
	default:
		c.jumpHere(skip)
	}
}

// ifTrue is sqlite3ExprIfTrue: jump to dest when e is true (and when it
// is NULL if jumpIfNull is set).
func (c *compiler) ifTrue(e *parse.Expr, dest, jumpIfNull int) {
	switch e.Op {
	case parse.OpAnd, parse.OpOr:
		if alt := simplifiedAndOr(e); alt != e {
			c.ifTrue(alt, dest, jumpIfNull)
		} else if first, second := operandOrder(e); e.Op == parse.OpAnd {
			d2 := c.newLabel()
			c.ifFalse(first, d2, jumpIfNull^vdbe.JumpIfNull)
			c.ifTrue(second, dest, jumpIfNull)
			c.resolveLabel(d2)
		} else {
			c.ifTrue(first, dest, jumpIfNull)
			c.ifTrue(second, dest, jumpIfNull)
		}
	case parse.OpNot:
		c.ifFalse(e.Left, dest, jumpIfNull)
	case parse.OpTruth:
		isTrue := truthValue(e.Right)
		j := 0
		if e.Not {
			j = vdbe.JumpIfNull
		}
		if isTrue != e.Not {
			c.ifTrue(e.Left, dest, j)
		} else {
			c.ifFalse(e.Left, dest, j)
		}
	case parse.OpIs, parse.OpIsNot, parse.OpEq, parse.OpNe, parse.OpLt, parse.OpLe, parse.OpGt, parse.OpGe:
		if vectorSize(e.Left) > 1 {
			c.emit(vdbe.Op{Opcode: vdbe.OpIf, P1: c.codeTemp(e), P2: dest, P3: b2i(jumpIfNull != 0)})
			break
		}
		op := e.Op
		switch op {
		case parse.OpIs:
			op, jumpIfNull = parse.OpEq, vdbe.NullEq
		case parse.OpIsNot:
			op, jumpIfNull = parse.OpNe, vdbe.NullEq
		}
		c.codeJumpCompare(e, op, dest, jumpIfNull)
	case parse.OpIsNull, parse.OpNotNull:
		r1 := c.codeTemp(e.Left)
		op := vdbe.OpIsNull
		if e.Op == parse.OpNotNull {
			op = vdbe.OpNotNull
		}
		c.emit(vdbe.Op{Opcode: op, P1: r1, P2: dest})
	case parse.OpBetween:
		c.codeBetween(e, dest, c.ifTrue, jumpIfNull)
	case parse.OpIn:
		destIfFalse := c.newLabel()
		destIfNull := destIfFalse
		if jumpIfNull != 0 {
			destIfNull = dest
		}
		c.codeIN(e, destIfFalse, destIfNull)
		c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: dest})
		c.resolveLabel(destIfFalse)
	default:
		switch {
		case e.AlwaysTrue():
			c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: dest})
		case e.AlwaysFalse():
		default:
			r1 := c.codeTemp(e)
			c.emit(vdbe.Op{Opcode: vdbe.OpIf, P1: r1, P2: dest, P3: b2i(jumpIfNull != 0)})
		}
	}
}

// ifFalse is sqlite3ExprIfFalse: jump to dest when e is false (and when
// it is NULL if jumpIfNull is set).
func (c *compiler) ifFalse(e *parse.Expr, dest, jumpIfNull int) {
	switch e.Op {
	case parse.OpAnd, parse.OpOr:
		if alt := simplifiedAndOr(e); alt != e {
			c.ifFalse(alt, dest, jumpIfNull)
		} else if first, second := operandOrder(e); e.Op == parse.OpAnd {
			c.ifFalse(first, dest, jumpIfNull)
			c.ifFalse(second, dest, jumpIfNull)
		} else {
			d2 := c.newLabel()
			c.ifTrue(first, d2, jumpIfNull^vdbe.JumpIfNull)
			c.ifFalse(second, dest, jumpIfNull)
			c.resolveLabel(d2)
		}
	case parse.OpNot:
		c.ifTrue(e.Left, dest, jumpIfNull)
	case parse.OpTruth:
		isTrue := truthValue(e.Right)
		j := vdbe.JumpIfNull
		if e.Not {
			j = 0
		}
		if isTrue != e.Not {
			c.ifFalse(e.Left, dest, j)
		} else {
			c.ifTrue(e.Left, dest, j)
		}
	case parse.OpIs, parse.OpIsNot, parse.OpEq, parse.OpNe, parse.OpLt, parse.OpLe, parse.OpGt, parse.OpGe:
		if vectorSize(e.Left) > 1 {
			c.emit(vdbe.Op{Opcode: vdbe.OpIfNot, P1: c.codeTemp(e), P2: dest, P3: b2i(jumpIfNull != 0)})
			break
		}
		var op parse.Op
		switch e.Op {
		case parse.OpIs:
			op, jumpIfNull = parse.OpNe, vdbe.NullEq
		case parse.OpIsNot:
			op, jumpIfNull = parse.OpEq, vdbe.NullEq
		default:
			op = invertOp[e.Op]
		}
		c.codeJumpCompare(e, op, dest, jumpIfNull)
	case parse.OpIsNull, parse.OpNotNull:
		r1 := c.codeTemp(e.Left)
		op := vdbe.OpNotNull
		if e.Op == parse.OpNotNull {
			op = vdbe.OpIsNull
		}
		c.emit(vdbe.Op{Opcode: op, P1: r1, P2: dest})
	case parse.OpBetween:
		c.codeBetween(e, dest, c.ifFalse, jumpIfNull)
	case parse.OpIn:
		if jumpIfNull != 0 {
			c.codeIN(e, dest, dest)
		} else {
			destIfNull := c.newLabel()
			c.codeIN(e, dest, destIfNull)
			c.resolveLabel(destIfNull)
		}
	default:
		switch {
		case e.AlwaysFalse():
			c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: dest})
		case e.AlwaysTrue():
		default:
			r1 := c.codeTemp(e)
			c.emit(vdbe.Op{Opcode: vdbe.OpIfNot, P1: r1, P2: dest, P3: b2i(jumpIfNull != 0)})
		}
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
