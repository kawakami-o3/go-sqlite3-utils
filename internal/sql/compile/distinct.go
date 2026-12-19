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

// distinctKind is the WHERE_DISTINCT_* value sqlite3WhereBegin leaves for
// a DISTINCT over the result columns dterms, with nOrderBy ORDER BY terms.
func (c *compiler) distinctKind(w *whereClause, dterms []orderTerm, nOrderBy int) int {
	if nOrderBy >= bms {
		// An ORDER BY too long to optimize clears WHERE_WANT_DISTINCT.
		return distinctUnordered
	}
	if c.tab == nil {
		// No FROM: the one row is distinct. Without an ORDER BY the
		// result columns are passed as one (WHERE_DISTINCTBY), and the
		// plan without loops is ordered (isOrdered = nOrderBy), which
		// replaces UNIQUE with ORDERED.
		if nOrderBy > 0 {
			return distinctUnique
		}
		return distinctOrdered
	}
	// isDistinctRedundant: the rowid among the result columns. (A UNIQUE
	// index the query might use is refused by checkIndexes.)
	for _, t := range dterms {
		if x := skipCollate(t.e); x.Op == parse.OpColumn && x.ColIdx < 0 {
			return distinctUnique
		}
	}
	// whereShortCut: an equality on the rowid.
	if w.firstRowid(parse.OpEq, parse.OpIs) >= 0 {
		return distinctUnique
	}
	// wherePathSatisfiesOrderBy with the result columns as the ORDER BY
	// (WHERE_DISTINCTBY): with one table and no index, the columns fixed by
	// WHERE equalities. The rowid, which may match any term under
	// DISTINCTBY, is not among them here.
	if n, _ := c.satisfiesOrderBy(w, dterms); n == len(dterms) {
		return distinctOrdered
	}
	return distinctUnordered
}

// codeDistinct is codeDistinct followed by fixDistinctOpenEph: the code
// that jumps to repeat when the n result registers from reg hold a row
// already seen, and the matching change to the DISTINCT index's
// OpenEphemeral.
func (c *compiler) codeDistinct(d *distinctCtx, repeat int, cols []parse.ResultColumn, reg int) {
	n := len(cols)
	switch d.kind {
	case distinctOrdered:
		// Compare with the previous row, NULLs equal.
		regPrev := c.nMem + 1
		c.nMem += n
		jump := c.addr() + n
		for i, rc := range cols {
			op := vdbe.Op{Opcode: vdbe.OpNe, P1: reg + i, P2: jump, P3: regPrev + i, P5: vdbe.NullEq}
			if i == n-1 {
				op.Opcode, op.P2 = vdbe.OpEq, repeat
			}
			if k := c.collSeq(rc.Expr); k.name != "" {
				op.P4, _ = lookupCollation(k.name)
			}
			c.emit(op)
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: reg, P2: regPrev, P3: n - 1})
		// The index is not needed; the previous row starts as a NULL
		// marked MEM_Cleared, so that even an all-NULL first row differs.
		op := &c.ops[d.addr]
		op.Opcode, op.P1, op.P2 = vdbe.OpNull, 1, regPrev
	case distinctUnique:
		// sqlite3VdbeChangeToNoop keeps P1 to P3.
		op := &c.ops[d.addr]
		op.Opcode, op.P4, op.P5 = vdbe.OpNoop, nil, 0
	default:
		r := c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpFound, P1: d.cursor, P2: repeat, P3: reg, P4: n})
		c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: reg, P2: n, P3: r})
		c.emit(vdbe.Op{Opcode: vdbe.OpIdxInsert, P1: d.cursor, P2: r, P3: reg, P4: n})
	}
}
