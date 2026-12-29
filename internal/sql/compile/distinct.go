package compile

import (
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// The WHERE_DISTINCT_* values sqlite3WhereIsDistinct returns.
const (
	distinctUnique    = 1 // the rows cannot repeat: no code
	distinctOrdered   = 2 // equal rows come together: compare with the last
	distinctUnordered = 3 // look each row up in the DISTINCT index
)

// btreeUnordered is BTREE_UNORDERED, the P5 of the DISTINCT index's
// OpenEphemeral.
const btreeUnordered = 8

// distinctCtx is DistinctCtx.
type distinctCtx struct {
	cursor int // tabTnct
	addr   int // addrTnct: the OpenEphemeral
	kind   int // eTnctType
	// regPrev holds the previous row (distinctOrdered).
	regPrev int
}

// sameAsOrderBy reports the condition of tag-select-0500, under which
// sqlite3Select turns a DISTINCT into a GROUP BY: as many ORDER BY terms
// as result columns (sqlite3CopySortOrder then gives each result column
// its term's DESC flag), and sqlite3ExprListCompare finding the lists
// equal, sort flags included, so that a NULLS FIRST/LAST against the
// direction's default (KEYINFO_ORDER_BIGNULL) makes them differ.
func sameAsOrderBy(cols []parse.ResultColumn, terms []orderTerm) bool {
	if terms == nil || len(cols) != len(terms) {
		return false
	}
	for i, t := range terms {
		if t.flags&vdbe.OrderBigNull != 0 || exprCompare(cols[i].Expr, t.e) != 0 {
			return false
		}
	}
	return true
}

// codeDistinct is codeDistinct: the code that jumps to repeat when the
// registers from reg, of the values of cols, hold a row already seen.
func (c *compiler) codeDistinct(d *distinctCtx, repeat int, cols []*parse.Expr, reg int) {
	n := len(cols)
	switch d.kind {
	case distinctOrdered:
		// Compare with the previous row, NULLs equal.
		regPrev := c.nMem + 1
		d.regPrev = regPrev
		c.nMem += n
		jump := c.addr() + n
		for i, e := range cols {
			op := vdbe.Op{Opcode: vdbe.OpNe, P1: reg + i, P2: jump, P3: regPrev + i, P5: vdbe.NullEq}
			if i == n-1 {
				op.Opcode, op.P2 = vdbe.OpEq, repeat
			}
			if k := c.collSeq(e); k.name != "" {
				op.P4, _ = lookupCollation(k.name)
			}
			c.emit(op)
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: reg, P2: regPrev, P3: n - 1})
	case distinctUnique:
	default:
		r := c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpFound, P1: d.cursor, P2: repeat, P3: reg, P4: n})
		c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: reg, P2: n, P3: r})
		c.emit(vdbe.Op{Opcode: vdbe.OpIdxInsert, P1: d.cursor, P2: r, P3: reg, P4: n})
	}
}

// fixDistinct is fixDistinctOpenEph: the change to the OpenEphemeral of
// the DISTINCT index that goes with codeDistinct.
func (c *compiler) fixDistinct(d *distinctCtx) {
	if c.err != nil {
		return
	}
	op := &c.ops[d.addr]
	switch d.kind {
	case distinctOrdered:
		// The index is not needed; the previous row starts as a NULL
		// marked MEM_Cleared, so that even an all-NULL first row differs.
		op.Opcode, op.P1, op.P2 = vdbe.OpNull, 1, d.regPrev
	case distinctUnique:
		c.toNoop(d.addr)
	}
}

// toNoop is sqlite3VdbeChangeToNoop, which keeps P1 to P3.
func (c *compiler) toNoop(addr int) {
	op := &c.ops[addr]
	op.Opcode, op.P4, op.P5 = vdbe.OpNoop, nil, 0
}
