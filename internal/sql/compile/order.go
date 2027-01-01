package compile

import (
	"fmt"
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// ORDER BY and LIMIT follow sqlite3's select.c (sqlite3Select,
// selectInnerLoop, pushOntoSorter, generateSortTail,
// computeLimitRegisters), resolve.c (resolveOrderGroupBy) and where.c
// (wherePathSatisfiesOrderBy for one table).

// bms is BMS, the bits of a Bitmask: an ORDER BY of BMS terms or more is
// never satisfied by the loop.
const bms = 64

// orderTerm is an ORDER BY term after name resolution.
type orderTerm struct {
	e     *parse.Expr
	flags uint8 // vdbe.OrderDesc | vdbe.OrderBigNull
	// col is iOrderByCol: the result column (from 1) the term is a copy
	// of, or 0.
	col int
}

// resolveLimit resolves LIMIT and OFFSET, which may name nothing
// (resolveSelectStep passes an empty name context).
func (c *compiler) resolveLimit(lim *parse.Expr) error {
	if lim == nil {
		return nil
	}
	return (&resolver{c: c, noTable: true}).resolveChecked(lim)
}

// resolveOrderBy is resolveOrderGroupBy and sqlite3ResolveOrderGroupBy for
// an ORDER BY: each term is an AS name, a column number or an expression,
// and a term that is a copy of a result column becomes that column's
// expression.
func (c *compiler) resolveOrderBy(items []parse.OrderTerm, cols []parse.ResultColumn) ([]orderTerm, error) {
	return c.resolveOrderGroupBy(items, cols, "ORDER")
}

// resolveGroupBy is the same for a GROUP BY, which looks no AS name up
// first and may call no aggregate.
func (c *compiler) resolveGroupBy(exprs []*parse.Expr, cols []parse.ResultColumn) ([]orderTerm, error) {
	items := make([]parse.OrderTerm, len(exprs))
	for i, e := range exprs {
		items[i].Expr = e
	}
	terms, err := c.resolveOrderGroupBy(items, cols, "GROUP")
	if err != nil {
		return nil, err
	}
	for _, t := range terms {
		if t.e.Has(parse.FlagHasAgg) {
			return nil, fmt.Errorf("aggregate functions are not allowed in the GROUP BY clause")
		}
	}
	return terms, nil
}

func (c *compiler) resolveOrderGroupBy(items []parse.OrderTerm, cols []parse.ResultColumn, clause string) ([]orderTerm, error) {
	terms := make([]orderTerm, len(items))
	for i, it := range items {
		t := &terms[i]
		t.e = it.Expr
		t.flags = orderFlags(it)
		e2 := skipCollate(t.e)
		if clause == "ORDER" {
			if t.col = asName(e2, cols); t.col > 0 {
				continue
			}
		}
		if v, ok := exprIsInteger(e2); ok {
			if v < 1 || v > 0xffff {
				return nil, outOfRange(clause, i+1, len(cols))
			}
			t.col = int(v)
			continue
		}
		if err := (&resolver{c: c, results: cols, allowAgg: true}).resolveChecked(t.e); err != nil {
			return nil, err
		}
		for j, rc := range cols {
			if exprCompare(t.e, rc.Expr) == 0 {
				t.col = j + 1
			}
		}
	}
	if len(terms) > maxColumns {
		return nil, fmt.Errorf("too many terms in %s BY clause", clause)
	}
	for i := range terms {
		t := &terms[i]
		if t.col == 0 {
			continue
		}
		if t.col > len(cols) {
			return nil, outOfRange(clause, i+1, len(cols))
		}
		// resolveAlias: a copy of the result column, under the term's
		// outer COLLATE.
		dup := cols[t.col-1].Expr.Copy()
		if t.e.Op == parse.OpCollate {
			dup = withCollate(dup, t.e.Text)
		}
		t.e = dup
	}
	return terms, nil
}

// orderFlags are the flags of an ORDER BY term.
func orderFlags(t parse.OrderTerm) (flags uint8) {
	if t.Desc {
		flags |= vdbe.OrderDesc
	}
	if t.BigNull {
		flags |= vdbe.OrderBigNull
	}
	return flags
}

// asName is resolveAsName: the one of cols, from 1, whose AS name is the
// unqualified name e, or 0.
func asName(e *parse.Expr, cols []parse.ResultColumn) int {
	if e.Op != parse.OpID || e.Table != "" || e.Schema != "" {
		return 0
	}
	return 1 + slices.IndexFunc(cols, func(rc parse.ResultColumn) bool {
		return rc.Alias != "" && parse.EqualName(rc.Alias, e.Column)
	})
}

func outOfRange(clause string, i, n int) error {
	return fmt.Errorf("%s %s BY term out of range - should be between 1 and %d", ordinal(i), clause, n)
}

// ordinal is printf's %r (etORDINAL).
func ordinal(v int) string {
	x := v % 10
	if x >= 4 || (v/10)%10 == 1 {
		x = 0
	}
	return fmt.Sprintf("%d%s", v, []string{"th", "st", "nd", "rd"}[x])
}

// exprIsInteger is sqlite3ExprIsInteger without a parser: an integer
// literal that fits in 32 bits (EP_IntValue), under unary + and -.
func exprIsInteger(e *parse.Expr) (int64, bool) {
	sign := int64(1)
	for {
		switch e.Op {
		case parse.OpInteger:
			v, ok := parse.Int32Value(e.Text)
			return sign * int64(v), ok
		case parse.OpUPlus:
			e = e.Left
		case parse.OpUMinus:
			sign = -sign
			e = e.Left
		default:
			return 0, false
		}
	}
}

// intValue reports EP_IntValue: an integer literal that fits in 32 bits.
func intValue(e *parse.Expr) (int32, bool) {
	if e.Op != parse.OpInteger {
		return 0, false
	}
	return parse.Int32Value(e.Text)
}

// exprCompare is sqlite3ExprCompare with no parser and iTab -1: 0 when a
// and b are the same, 1 when they differ only by a COLLATE, 2 otherwise.
func exprCompare(a, b *parse.Expr) int {
	if a == nil || b == nil {
		if a == b {
			return 0
		}
		return 2
	}
	av, aInt := intValue(a)
	bv, bInt := intValue(b)
	if aInt || bInt {
		if aInt && bInt && av == bv {
			return 0
		}
		return 2
	}
	if a.Op != b.Op {
		if a.Op == parse.OpCollate && exprCompare(a.Left, b) < 2 {
			return 1
		}
		if b.Op == parse.OpCollate && exprCompare(a, b.Left) < 2 {
			return 1
		}
		return 2
	}
	if a.Query != nil || b.Query != nil {
		return 2
	}
	switch a.Op {
	case parse.OpFunction, parse.OpCollate:
		if !parse.EqualName(a.Text, b.Text) {
			return 2
		}
	case parse.OpNull:
		return 0
	case parse.OpColumn, opAggColumn:
	case parse.OpTrueFalse:
		// The token as written (TRUE, true, ...), or "false" for an
		// IS NULL that WHERE analysis made false.
		if trueFalseToken(a) != trueFalseToken(b) {
			return 2
		}
	default:
		if a.Text != b.Text {
			return 2
		}
	}
	if (a.Flags^b.Flags)&(parse.FlagCommuted|parse.FlagDistinct) != 0 {
		return 2
	}
	if a.Fixed == nil && b.Fixed == nil && exprCompare(a.Left, b.Left) != 0 {
		return 2
	}
	if exprCompare(a.Right, b.Right) != 0 {
		return 2
	}
	if len(a.List) != len(b.List) {
		return 2
	}
	for i := range a.List {
		if exprCompare(a.List[i], b.List[i]) != 0 {
			return 2
		}
	}
	if a.Op != parse.OpString && a.Op != parse.OpTrueFalse {
		if a.ColIdx != b.ColIdx || (a.Op == parse.OpTruth && a.Not != b.Not) {
			return 2
		}
		if (a.Op == parse.OpColumn || a.Op == opAggColumn) && a.Cursor != b.Cursor {
			return 2
		}
	}
	return 0
}

func trueFalseToken(e *parse.Expr) string {
	if e.Column != "" {
		return e.Column
	}
	return e.Text
}

// keyInfo is sqlite3KeyInfoFromExprList for the ORDER BY.
func (c *compiler) keyInfo(terms []orderTerm) *vdbe.KeyInfo {
	ki := &vdbe.KeyInfo{NKey: len(terms)}
	for _, t := range terms {
		coll, _ := lookupCollation(nnColl(c.collSeq(t.e)))
		ki.Colls = append(ki.Colls, coll)
		ki.Flags = append(ki.Flags, t.flags)
	}
	return ki
}

// nnColl is the name of sqlite3ExprNNCollSeq: BINARY when there is none.
func nnColl(k collation) string {
	if k.name == "" {
		return "BINARY"
	}
	return k.name
}

// eqTerm is what sqlite3WhereFindTerm finds for column col of the table
// (-1 for the rowid) with WO_EQ|WO_IS|WO_ISNULL and every other table not
// ready: a term col = X, col IS X or col IS NULL whose X reads no table,
// following equivalences (whereScanNext with WO_EQUIV terms). An = or IS
// term comes first; otherwise the first IS NULL; nil if none.
//
// With withIN (WO_IN too), col IN (list) counts as IS NULL does: the first
// of either is found.
func (w *whereClause) eqTerm(col int, withIN bool) *term {
	equiv := []tabCol{{w.c.cur, col}}
	var other *term
	for k := 0; k < len(equiv); k++ {
		for i := range w.terms {
			t := &w.terms[i]
			e := t.e
			if e == nil || !t.leftCol {
				continue
			}
			left := skipCollate(t.left())
			if !isColumn(left, equiv[k].cur, equiv[k].col) {
				continue
			}
			if w.isEquivalence(i) {
				right := skipCollate(e.Right)
				if x := (tabCol{right.Cursor, right.ColIdx}); len(equiv) < 11 && !slices.Contains(equiv, x) {
					equiv = append(equiv, x)
				}
			}
			switch e.Op {
			case parse.OpEq, parse.OpIs, parse.OpIsNull:
			case parse.OpIn:
				if withIN && other == nil && !w.c.rhsUsesTable(e) {
					other = t
				}
				continue
			default:
				continue
			}
			if e.Op != parse.OpIsNull && w.c.usesTable(e.Left) && w.c.usesTable(e.Right) {
				continue // eOperator holds only WO_EQUIV
			}
			if e.Op != parse.OpIsNull {
				if r := skipCollate(e.Right); isColumn(r, w.c.cur, col) {
					continue
				}
			}
			if w.c.usesTable(e.Right) {
				continue
			}
			if e.Op != parse.OpIsNull {
				return t
			}
			if other == nil {
				other = t
			}
		}
	}
	return other
}

// tabCol is a column (-1 for the rowid) of the table of a cursor.
type tabCol struct{ cur, col int }

// isEquivalence reports WO_EQUIV on term i.
func (w *whereClause) isEquivalence(i int) bool {
	return w.terms[i].equiv
}

// termIsEquivalence is termIsEquivalence for e, an = or IS whose sides
// are columns of the table.
func (c *compiler) termIsEquivalence(e *parse.Expr) bool {
	if e.Op != parse.OpEq && e.Op != parse.OpIs {
		return false
	}
	if hasCollate(e) {
		return false
	}
	aff1, aff2 := affinity(e.Left), affinity(e.Right)
	numeric := func(a byte) bool { return a >= byte(vdbe.AffNumeric) }
	if aff1 != aff2 && (!numeric(aff1) || !numeric(aff2)) {
		return false
	}
	return parse.EqualName(nnColl(c.collSeq(e.Left)), nnColl(c.collSeq(e.Right)))
}

// sortCtx is SortCtx.
type sortCtx struct {
	terms     []orderTerm
	cursor    int  // iECursor
	addrIndex int  // addrSortIndex: the OpenEphemeral, or -1
	useSorter bool // SORTFLAG_UseSorter
	labelDone int
	// nOBSat is the number of leading terms the loop delivers in order. The
	// rows are then sorted by the others in groups that have the same values
	// of these, and the code that outputs a group is a subroutine at bkOut
	// with its return address in register regReturn.
	nOBSat, bkOut, regReturn int
	// full is labelOBLopt: where to go on when a LIMIT's index is full and
	// the row is after all of it; 0 for the next row.
	full int
	// deferred is pDeferredRowLoad: the result columns are coded in
	// makeSorterRecord.
	deferred func()
}

// computeLimit is computeLimitRegisters: the LIMIT counter, and for OFFSET
// the OFFSET counter and the register after it (LIMIT+OFFSET).
func (c *compiler) computeLimit(lim *parse.Expr, iEnd int) (iLimit, iOffset int) {
	iLimit = c.newReg()
	if n, ok := exprIsInteger(lim.Left); ok {
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: int(n), P2: iLimit})
		if n == 0 {
			c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: iEnd})
		}
	} else {
		c.code(lim.Left, iLimit)
		c.emit(vdbe.Op{Opcode: vdbe.OpMustBeInt, P1: iLimit})
		c.emit(vdbe.Op{Opcode: vdbe.OpIfNot, P1: iLimit, P2: iEnd})
	}
	if lim.Right != nil {
		iOffset = c.newReg()
		c.newReg()
		c.code(lim.Right, iOffset)
		c.emit(vdbe.Op{Opcode: vdbe.OpMustBeInt, P1: iOffset})
		c.emit(vdbe.Op{Opcode: vdbe.OpOffsetLimit, P1: iLimit, P2: iOffset + 1, P3: iOffset})
	}
	return iLimit, iOffset
}

// codeOffset is codeOffset.
func (c *compiler) codeOffset(iOffset, cont int) {
	if iOffset > 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpIfPos, P1: iOffset, P2: cont, P3: 1})
	}
}

// pushOntoSorter is pushOntoSorter: the ORDER BY key without the terms the
// loop satisfies, the sequence number of a LIMIT's index, and the nData result
// registers from regData go into one record.
func (c *compiler) pushOntoSorter(s *sortCtx, regData, regOrigData, nData, nPrefixReg, iLimit, iOffset int) {
	bSeq := 0
	if !s.useSorter {
		bSeq = 1
	}
	nExpr := len(s.terms)
	nBase := nExpr + bSeq + nData
	var regBase int
	if nPrefixReg > 0 {
		regBase = regData - nPrefixReg
	} else {
		regBase = c.nMem + 1
		c.nMem += nBase
	}
	if iOffset > 0 {
		iLimit = iOffset + 1
	}
	s.labelDone = c.newLabel()
	// sqlite3ExprCodeExprList with SQLITE_ECEL_DUP, and SQLITE_ECEL_REF
	// when regOrigData is set (with DISTINCT: no result column was
	// omitted, so a term that copies one copies its register).
	for i, t := range s.terms {
		if regOrigData > 0 && t.col > 0 {
			c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: regOrigData + t.col - 1, P2: regBase + i})
			continue
		}
		if in := c.codeTarget(t.e, regBase+i); in != regBase+i {
			c.copyMerged(in, regBase+i)
		}
	}
	if bSeq != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpSequence, P1: s.cursor, P2: regBase + nExpr})
	}
	if nPrefixReg == 0 && nData > 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpMove, P1: regData, P2: regBase + nExpr + bSeq, P3: nData})
	}
	makeRecord := func() int { // makeSorterRecord
		r := c.newReg()
		if s.deferred != nil {
			s.deferred()
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: regBase + s.nOBSat, P2: nBase - s.nOBSat, P3: r})
		return r
	}
	regRecord := 0
	if s.nOBSat > 0 {
		// A row that starts a new group: output the last one.
		regRecord = makeRecord()
		prev := c.nMem + 1
		c.nMem += s.nOBSat
		var first int
		if bSeq != 0 {
			first = c.emit(vdbe.Op{Opcode: vdbe.OpIfNot, P1: regBase + nExpr})
		} else {
			first = c.emit(vdbe.Op{Opcode: vdbe.OpSequenceTest, P1: s.cursor})
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpCompare, P1: prev, P2: regBase, P3: s.nOBSat, P4: c.keyInfo(s.terms[:s.nOBSat])})
		open := &c.ops[s.addrIndex]
		open.P2, open.P4 = nExpr-s.nOBSat+bSeq+nData, c.keyInfo(s.terms[s.nOBSat:])
		jump := c.addr()
		c.emit(vdbe.Op{Opcode: vdbe.OpJump, P1: jump + 1, P3: jump + 1})
		s.bkOut, s.regReturn = c.newLabel(), c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: s.regReturn, P2: s.bkOut})
		c.emit(vdbe.Op{Opcode: vdbe.OpResetSorter, P1: s.cursor})
		if iLimit > 0 {
			c.emit(vdbe.Op{Opcode: vdbe.OpIfNot, P1: iLimit, P2: s.labelDone})
		}
		c.jumpHere(first)
		c.emit(vdbe.Op{Opcode: vdbe.OpMove, P1: regBase, P2: prev, P3: s.nOBSat})
		c.jumpHere(jump)
	}
	iSkip := -1
	if iLimit > 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpIfNotZero, P1: iLimit, P2: c.addr() + 4})
		c.emit(vdbe.Op{Opcode: vdbe.OpLast, P1: s.cursor})
		iSkip = c.emit(vdbe.Op{Opcode: vdbe.OpIdxLE, P1: s.cursor, P2: s.full, P3: regBase + s.nOBSat, P4: nExpr - s.nOBSat})
		c.emit(vdbe.Op{Opcode: vdbe.OpDelete, P1: s.cursor})
	}
	if regRecord == 0 {
		regRecord = makeRecord()
	}
	op := vdbe.OpIdxInsert
	if s.useSorter {
		op = vdbe.OpSorterInsert
	}
	c.emit(vdbe.Op{Opcode: op, P1: s.cursor, P2: regRecord, P3: regBase + s.nOBSat, P4: nBase - s.nOBSat})
	if iSkip >= 0 && s.full == 0 {
		c.jumpHere(iSkip)
	}
}

// generateSortTail is generateSortTail: the loop over the sorted records that
// loads the result columns and hands them on.
func (c *compiler) generateSortTail(s *sortCtx, o *selOut) {
	obCol, regRow, iLimit, iOffset := o.obCol, o.dest.base, o.iLimit, o.iOffset
	nColumn := len(obCol)
	nKey := len(s.terms) - s.nOBSat
	cont := c.newLabel()
	if s.nOBSat > 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: s.regReturn, P2: s.bkOut})
		c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: s.labelDone})
		c.resolveLabel(s.bkOut)
	}
	if o.dest.kind == destMem && iOffset > 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: regRow})
	}
	var addr, iSortTab, bSeq int
	if s.useSorter {
		regSortOut := c.newReg()
		iSortTab = c.nTab
		c.nTab++
		once := -1
		if s.nOBSat > 0 {
			once = c.emit(vdbe.Op{Opcode: vdbe.OpOnce})
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpOpenPseudo, P1: iSortTab, P2: regSortOut, P3: nKey + 1 + nColumn})
		if once >= 0 {
			c.jumpHere(once)
		}
		addr = 1 + c.emit(vdbe.Op{Opcode: vdbe.OpSorterSort, P1: s.cursor, P2: s.labelDone})
		c.emit(vdbe.Op{Opcode: vdbe.OpSorterData, P1: s.cursor, P2: regSortOut, P3: iSortTab})
	} else {
		addr = 1 + c.emit(vdbe.Op{Opcode: vdbe.OpSort, P1: s.cursor, P2: s.labelDone})
		c.codeOffset(iOffset, cont)
		iSortTab = s.cursor
		bSeq = 1
		if iOffset > 0 {
			c.emit(vdbe.Op{Opcode: vdbe.OpAddImm, P1: iLimit, P2: -1})
		}
	}
	iCol := nKey + bSeq - 1
	for _, k := range obCol {
		if k == 0 {
			iCol++
		}
	}
	for i := nColumn - 1; i >= 0; i-- {
		iRead := obCol[i] - 1
		if obCol[i] == 0 {
			iRead = iCol
			iCol--
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpColumn, P1: iSortTab, P2: iRead, P3: regRow + i})
	}
	c.codeRow(o.dest, nColumn)
	c.resolveLabel(cont)
	if s.useSorter {
		c.emit(vdbe.Op{Opcode: vdbe.OpSorterNext, P1: s.cursor, P2: addr})
	} else {
		c.emit(vdbe.Op{Opcode: vdbe.OpNext, P1: s.cursor, P2: addr})
	}
	if s.nOBSat > 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpReturn, P1: s.regReturn})
	}
	c.resolveLabel(s.labelDone)
}
