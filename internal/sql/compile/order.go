package compile

import (
	"fmt"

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
	if lim.Height > maxExprDepth {
		return errTooDeep
	}
	return (&resolver{c: c, noTable: true}).resolve(lim)
}

// resolveOrderBy is resolveOrderGroupBy and sqlite3ResolveOrderGroupBy for
// an ORDER BY: each term is an AS name, a column number or an expression,
// and a term that is a copy of a result column becomes that column's
// expression.
func (c *compiler) resolveOrderBy(items []parse.OrderTerm, cols []parse.ResultColumn) ([]orderTerm, error) {
	terms := make([]orderTerm, len(items))
	for i, it := range items {
		t := &terms[i]
		t.e = it.Expr
		if it.Desc {
			t.flags |= vdbe.OrderDesc
		}
		if it.BigNull {
			t.flags |= vdbe.OrderBigNull
		}
		e2 := skipCollate(t.e)
		// resolveAsName: an unqualified name matching an AS name.
		if e2.Op == parse.OpID && e2.Table == "" && e2.Schema == "" {
			for j, rc := range cols {
				if rc.Alias != "" && parse.EqualName(rc.Alias, e2.Column) {
					t.col = j + 1
					break
				}
			}
			if t.col > 0 {
				continue
			}
		}
		if v, ok := exprIsInteger(e2); ok {
			if v < 1 || v > 0xffff {
				return nil, outOfRange(i+1, len(cols))
			}
			t.col = int(v)
			continue
		}
		if t.e.Height > maxExprDepth {
			return nil, errTooDeep
		}
		if err := (&resolver{c: c, results: cols}).resolve(t.e); err != nil {
			return nil, err
		}
		for j, rc := range cols {
			if exprCompare(t.e, rc.Expr) == 0 {
				t.col = j + 1
			}
		}
	}
	if len(terms) > maxColumns {
		return nil, fmt.Errorf("too many terms in ORDER BY clause")
	}
	for i := range terms {
		t := &terms[i]
		if t.col == 0 {
			continue
		}
		if t.col > len(cols) {
			return nil, outOfRange(i+1, len(cols))
		}
		// resolveAlias: a copy of the result column, under the term's
		// outer COLLATE.
		dup := cols[t.col-1].Expr.Copy()
		if t.e.Op == parse.OpCollate {
			dup = &parse.Expr{Op: parse.OpCollate, Text: t.e.Text, Left: dup, Pos: t.e.Pos, End: t.e.End}
		}
		t.e = dup
	}
	return terms, nil
}

func outOfRange(i, n int) error {
	return fmt.Errorf("%s ORDER BY term out of range - should be between 1 and %d", ordinal(i), n)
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
	switch a.Op {
	case parse.OpFunction, parse.OpCollate:
		if !parse.EqualName(a.Text, b.Text) {
			return 2
		}
	case parse.OpNull:
		return 0
	case parse.OpColumn:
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
	if a.Flags&parse.FlagCommuted != b.Flags&parse.FlagCommuted {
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
		if a.Op == parse.OpColumn && a.Cursor != b.Cursor {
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

// keyInfo is sqlite3KeyInfoFromExprList for the ORDER BY. A collation that
// does not exist is reported, the last one replacing the others
// (sqlite3ErrorMsg overwrites).
func (c *compiler) keyInfo(terms []orderTerm) (*vdbe.KeyInfo, error) {
	ki := &vdbe.KeyInfo{NKey: len(terms)}
	saved := c.err
	var last error
	for _, t := range terms {
		c.err = nil
		k := c.collSeq(t.e)
		if c.err != nil {
			last = c.err
		}
		coll, _ := lookupCollation(nnColl(k))
		ki.Colls = append(ki.Colls, coll)
		ki.Flags = append(ki.Flags, t.flags)
	}
	c.err = saved
	return ki, last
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
func (w *whereClause) eqTerm(col int) *term {
	equiv := []int{col}
	var isNull *term
	for k := 0; k < len(equiv); k++ {
		for i := range w.terms {
			t := &w.terms[i]
			e := t.e
			if e == nil || !t.leftCol {
				continue
			}
			left := skipCollate(e.Left)
			if left.Op != parse.OpColumn || left.ColIdx != equiv[k] {
				continue
			}
			if w.isEquivalence(i) {
				right := skipCollate(e.Right)
				seen := false
				for _, x := range equiv {
					seen = seen || x == right.ColIdx
				}
				if !seen && len(equiv) < 11 {
					equiv = append(equiv, right.ColIdx)
				}
			}
			switch e.Op {
			case parse.OpEq, parse.OpIs, parse.OpIsNull:
			default:
				continue
			}
			if e.Op != parse.OpIsNull && usesTable(e.Left) && usesTable(e.Right) {
				continue // eOperator holds only WO_EQUIV
			}
			if e.Op != parse.OpIsNull {
				if r := skipCollate(e.Right); r.Op == parse.OpColumn && r.ColIdx == col {
					continue
				}
			}
			if usesTable(e.Right) {
				continue
			}
			if e.Op != parse.OpIsNull {
				return t
			}
			if isNull == nil {
				isNull = t
			}
		}
	}
	return isNull
}

// isEquivalence reports WO_EQUIV on term i: an = or IS between two columns
// of the table that termIsEquivalence accepts.
func (w *whereClause) isEquivalence(i int) bool {
	// exprAnalyze sets the flag on a term whose left and right are both
	// columns (the right one not fixed by constant propagation), the term
	// then copied with its operands commuted, and on the copy.
	orig := &w.terms[i]
	if p := orig.parent; orig.virtual && p >= 0 && w.terms[p].copied {
		orig = &w.terms[p]
	}
	e := orig.e
	if !orig.copied || (e.Op != parse.OpEq && e.Op != parse.OpIs) {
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
	return parse.EqualName(nnColl(w.c.collSeq(e.Left)), nnColl(w.c.collSeq(e.Right)))
}

// satisfiesOrderBy is nOBSat as sqlite3WhereBegin leaves it for the loop
// whereBegin codes, and whether the loop runs backwards (revMask).
func (c *compiler) satisfiesOrderBy(w *whereClause, terms []orderTerm) (int, bool) {
	n := len(terms)
	if n >= bms {
		return 0, false
	}
	if c.tab == nil || w.firstRowid(parse.OpEq, parse.OpIs) >= 0 {
		return n, false
	}
	sat := make([]bool, n)
	for i, t := range terms {
		x := skipCollate(t.e)
		if x.Op != parse.OpColumn {
			continue
		}
		wt := w.eqTerm(x.ColIdx)
		if wt == nil {
			continue
		}
		if (wt.e.Op == parse.OpEq || wt.e.Op == parse.OpIs) && x.ColIdx >= 0 {
			k2 := c.compareCollSeq(wt.e)
			if k2.name == "" || !parse.EqualName(nnColl(c.collSeq(t.e)), k2.name) {
				continue
			}
			if aff := affinity(wt.e.Right); aff != 0 && aff != affinity(wt.e.Left) {
				continue
			}
		}
		sat[i] = true
	}
	rev := false
	for i, t := range terms {
		if sat[i] {
			continue
		}
		// Only the first term not yet satisfied can match the rowid.
		if x := skipCollate(t.e); x.Op == parse.OpColumn && x.ColIdx < 0 {
			rev = t.flags&vdbe.OrderDesc != 0
			// The rowid orders the rows: the terms that read only the
			// table or nothing are satisfied too.
			for j, u := range terms {
				if usesTable(u.e) || exprConst(u.e, false) {
					sat[j] = true
				}
			}
		}
		break
	}
	k := 0
	for k < n && sat[k] {
		k++
	}
	if k < n {
		rev = false
	}
	return k, rev
}

// sortCtx is SortCtx.
type sortCtx struct {
	terms     []orderTerm
	cursor    int  // iECursor
	addrIndex int  // addrSortIndex: the OpenEphemeral, or -1
	useSorter bool // SORTFLAG_UseSorter
	labelDone int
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

// pushOntoSorter is pushOntoSorter with nOBSat 0: the ORDER BY key, the
// sequence number of a LIMIT's index, and the nData result registers from
// regData go into one record.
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
	iSkip := -1
	if iLimit > 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpIfNotZero, P1: iLimit, P2: c.addr() + 4})
		c.emit(vdbe.Op{Opcode: vdbe.OpLast, P1: s.cursor})
		iSkip = c.emit(vdbe.Op{Opcode: vdbe.OpIdxLE, P1: s.cursor, P3: regBase, P4: nExpr})
		c.emit(vdbe.Op{Opcode: vdbe.OpDelete, P1: s.cursor})
	}
	// makeSorterRecord.
	regRecord := c.newReg()
	if s.deferred != nil {
		s.deferred()
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: regBase, P2: nBase, P3: regRecord})
	op := vdbe.OpIdxInsert
	if s.useSorter {
		op = vdbe.OpSorterInsert
	}
	c.emit(vdbe.Op{Opcode: op, P1: s.cursor, P2: regRecord, P3: regBase, P4: nBase})
	if iSkip >= 0 {
		c.jumpHere(iSkip)
	}
}

// generateSortTail is generateSortTail for a ResultRow or a co-routine:
// the loop over the sorted records that loads the result columns into
// regRow and hands them on.
func (c *compiler) generateSortTail(s *sortCtx, obCol []int, regRow, yield, iLimit, iOffset int) {
	nColumn := len(obCol)
	nKey := len(s.terms)
	cont := c.newLabel()
	var addr, iSortTab, bSeq int
	if s.useSorter {
		regSortOut := c.newReg()
		iSortTab = c.nTab
		c.nTab++
		c.emit(vdbe.Op{Opcode: vdbe.OpOpenPseudo, P1: iSortTab, P2: regSortOut, P3: nKey + 1 + nColumn})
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
	if yield != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpYield, P1: yield})
	} else {
		c.emit(vdbe.Op{Opcode: vdbe.OpResultRow, P1: regRow, P2: nColumn})
	}
	c.resolveLabel(cont)
	if s.useSorter {
		c.emit(vdbe.Op{Opcode: vdbe.OpSorterNext, P1: s.cursor, P2: addr})
	} else {
		c.emit(vdbe.Op{Opcode: vdbe.OpNext, P1: s.cursor, P2: addr})
	}
	c.resolveLabel(s.labelDone)
}
