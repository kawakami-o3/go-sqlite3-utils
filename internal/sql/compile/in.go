package compile

import (
	"fmt"
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// opflagTypeofArg is OPFLAG_TYPEOFARG on OP_Column: only the type of the
// value is needed. This package reads the value all the same.
const opflagTypeofArg = 0x80

// inKind is where the right side of an IN is found (IN_INDEX_*).
type inKind int

const (
	inNoop      inKind = iota // nowhere: the values are compared one by one
	inEph                     // an ephemeral index made for it
	inRowid                   // the table: the values are its rowids
	inIndex                   // an index of the table
	inIndexDesc               // one whose first column is descending
)

// checkIN is sqlite3ExprCheckIN: both sides of the IN e are to have as many
// columns. An earlier error stays.
func (c *compiler) checkIN(e *parse.Expr) bool {
	q, ok := e.Query.(*query)
	if !ok || len(q.cols) == vectorSize(e.Left) {
		return true
	}
	if c.err == nil {
		c.fail(fmt.Errorf("sub-select returns %d columns - expected %d", len(q.cols), vectorSize(e.Left)))
	}
	return false
}

// inAffinity is exprINAffinity: the affinities the IN e compares with.
func inAffinity(e *parse.Expr) string {
	aff := make([]byte, vectorSize(e.Left))
	for i := range aff {
		aff[i] = affinity(vectorField(e.Left, i))
		if q, ok := e.Query.(*query); ok {
			aff[i] = compareAffinity(q.cols[i].Expr, aff[i])
		}
	}
	return string(aff)
}

// vectorField is sqlite3VectorFieldSubexpr: element i of e, which may be a
// row value.
func vectorField(e *parse.Expr, i int) *parse.Expr {
	switch {
	case vectorSize(e) == 1:
		return e
	case e.Op == opRegister:
		return vectorField(e.Left, i)
	case e.Op == parse.OpSelect:
		return e.Query.(*query).cols[i].Expr
	}
	return e.List[i]
}

// fieldExpr is sqlite3ExprForVectorField: an expression for element i of the
// row value e.
func fieldExpr(e *parse.Expr, i int) *parse.Expr {
	if e.Op == parse.OpSelect {
		return parse.SelectColumn(e, i, vectorSize(e))
	}
	return e.List[i].Copy()
}

// findInIndex is sqlite3FindInIndex: it opens a cursor on the values on the
// right of the IN e, or puts them in an ephemeral index. loop is for a loop
// over the values, which are to be unique, and not for a search among them.
// With nulls, hasNull is a register that is NULL if one of the values is, or
// 0 if none can be; for row values it says nothing. aiMap has the column of
// the cursor for each element of the left side.
func (c *compiler) findInIndex(e *parse.Expr, loop, nulls bool) (kind inKind, iTab, hasNull int, aiMap []int) {
	for i := range vectorSize(e.Left) {
		aiMap = append(aiMap, i)
	}
	iTab = c.nTab
	c.nTab++
	q, _ := e.Query.(*query)
	if q != nil {
		nulls = nulls && slices.ContainsFunc(q.cols, func(rc parse.ResultColumn) bool { return canBeNull(rc.Expr) })
		if kind, ix, m := c.inCandidate(e, q, loop); kind != inNoop {
			if m != nil {
				aiMap = m
			}
			c.readsDB = true
			once := c.emit(vdbe.Op{Opcode: vdbe.OpOnce})
			if kind == inRowid {
				c.emit(vdbe.Op{Opcode: vdbe.OpOpenRead, P1: iTab, P2: int(q.tab.Root), P4: len(q.tab.Columns), Comment: q.tab.Name})
			} else {
				c.emit(vdbe.Op{Opcode: vdbe.OpOpenRead, P1: iTab, P2: int(ix.Root), P4: c.indexKeyInfo(ix)})
				if nulls && len(aiMap) == 1 {
					hasNull = c.setHasNull(iTab, kind)
				}
			}
			c.jumpHere(once)
			return kind, iTab, hasNull, aiMap
		}
	} else if !loop {
		noop := len(e.List) <= 2
		for _, x := range e.List {
			noop = noop || !exprConst(x, false) // sqlite3InRhsIsConstant
		}
		if noop {
			c.nTab--
			return inNoop, -1, 0, aiMap
		}
	}
	queryLoop := c.queryLoop
	if loop {
		c.queryLoop = 0
	}
	if nulls {
		hasNull = c.newReg()
	}
	c.codeRhsOfIN(e, iTab, !loop || q != nil && q.clonedIn)
	if nulls {
		c.codeHasNull(iTab, inEph, hasNull)
	}
	c.queryLoop = queryLoop
	return inEph, iTab, hasNull, aiMap
}

func (c *compiler) setHasNull(iTab int, kind inKind) int {
	r := c.newReg()
	c.codeHasNull(iTab, kind, r)
	return r
}

// codeHasNull is sqlite3SetHasNullFlag: the smallest entry of the index iTab
// goes to reg, NULL if there is a NULL.
func (c *compiler) codeHasNull(iTab int, kind inKind, reg int) {
	first := vdbe.OpRewind
	if kind == inIndexDesc {
		first = vdbe.OpLast
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 0, P2: reg})
	a := c.emit(vdbe.Op{Opcode: first, P1: iTab})
	c.emit(vdbe.Op{Opcode: vdbe.OpColumn, P1: iTab, P2: 0, P3: reg, P5: opflagTypeofArg})
	c.jumpHere(a)
}

// inCandidate finds the table or the index that holds the values of q, the
// right side of the IN e, already: q is to be SELECT columns FROM table
// (isCandidateForInOpt). It returns inNoop if there is none. aiMap has the
// column of the index for each column of q.
func (c *compiler) inCandidate(e *parse.Expr, q *query, loop bool) (kind inKind, ix *schema.Index, aiMap []int) {
	if c.err != nil || q.correlated || q.prior != nil || q.isAgg || q.limit != nil || q.where != nil || q.tab == nil || q.rest != nil || q.sub != nil ||
		slices.ContainsFunc(q.cols, func(rc parse.ResultColumn) bool { return rc.Expr.Op != parse.OpColumn }) {
		return inNoop, nil, nil
	}
	n := len(q.cols)
	if n == 1 && q.cols[0].Expr.ColIdx < 0 {
		return inRowid, nil, nil
	}
	// The index has the values with the affinities of the columns.
	for i, rc := range q.cols {
		aff := affinity(rc.Expr)
		if cmp := compareAffinity(vectorField(e.Left, i), aff); cmp > byte(vdbe.AffText) && aff < byte(vdbe.AffNumeric) {
			return inNoop, nil, nil
		}
	}
	for _, ix := range q.tab.Indexes {
		if ix.Unread() {
			c.unsupported = fmt.Errorf("unsupported: IN with table %s, which has an index on expressions or with a WHERE that is not supported", q.tab.Name)
			return inNoop, nil, nil
		}
		if ix.Where != nil {
			continue
		}
		// The rowid is the last column.
		nKey := len(ix.Cols)
		if nKey+1 < n || nKey+1 >= bms-1 || loop && (nKey > n || nKey+1 > n && !ix.Unique) {
			continue
		}
		if aiMap := c.indexMap(e, q, ix); aiMap != nil {
			if ix.Desc[0] {
				return inIndexDesc, ix, aiMap
			}
			return inIndex, ix, aiMap
		}
	}
	return inNoop, nil, nil
}

// indexMap finds the columns of q, the right side of the IN e, among as many
// at the start of ix, compared as e does. It returns nil if they are not those.
func (c *compiler) indexMap(e *parse.Expr, q *query, ix *schema.Index) []int {
	n := len(q.cols)
	aiMap := make([]int, 0, n)
	for i, rc := range q.cols {
		coll := c.binaryCompareCollSeq(vectorField(e.Left, i), rc.Expr)
		at := -1
		for j := 0; j < n && at < 0; j++ {
			col, name := -1, "BINARY" // the rowid
			if j < len(ix.Cols) {
				col, name = ix.Cols[j], ix.Colls[j]
			}
			if col == rc.Expr.ColIdx && (coll.name == "" || parse.EqualName(coll.name, name)) {
				at = j
			}
		}
		if at < 0 || slices.Contains(aiMap, at) {
			return nil
		}
		aiMap = append(aiMap, at)
	}
	return aiMap
}

// reducedIN is removeUnindexableInClauseTerms: for the IN e of row values, one
// with only the elements that the terms use, in their order. Another IN is
// returned as it is.
func (c *compiler) reducedIN(terms []lterm, e *parse.Expr) *parse.Expr {
	if vectorSize(e.Left) == 1 {
		return e
	}
	x := *e
	q := e.Query.CopyQuery().(*query)
	x.Query = q
	all := map[*query][]parse.ResultColumn{}
	for p := q; p != nil; p = p.prior { // rows of VALUES
		all[p], p.cols = p.cols, nil
	}
	cols := all[q]
	var left []*parse.Expr
	moved := make([]int, len(cols)+1) // the number of each column now, from 1
	for _, t := range terms {
		if t.t.e != e {
			continue
		}
		i := t.t.field - 1
		if i != len(left) {
			x.Subrtn = nil
		}
		left = append(left, e.Left.List[i])
		for p, cols := range all {
			p.cols = append(p.cols, cols[i])
		}
		moved[i+1] = len(left)
	}
	if x.Left = left[0]; len(left) > 1 {
		v := *e.Left
		v.List = left
		x.Left = &v
	}
	for _, terms := range [][]orderTerm{q.terms, q.group} {
		for i := range terms {
			terms[i].col = moved[terms[i].col]
		}
	}
	c.numSelects++
	q.id = c.numSelects
	return &x
}

// codeIN is sqlite3ExprCodeIN: it jumps to destIfFalse when the left side of
// e is not among the values on the right and to destIfNull when the result is
// NULL, and falls through when it is.
func (c *compiler) codeIN(e *parse.Expr, destIfFalse, destIfNull int) {
	if !c.checkIN(e) {
		return
	}
	left := e.Left
	n := vectorSize(left)
	if e.Query == nil && n > 1 {
		// sqlite3ExprCheckIN. The parser makes a list of row values a
		// subquery.
		c.failRow(left)
		return
	}
	// VdbeNoopComment "begin IN expr": an OP_Noop in a build with EXPLAIN
	// comments.
	c.emit(vdbe.Op{Opcode: vdbe.OpNoop})
	aff := inAffinity(e)
	kind, iTab, rRhsHasNull, aiMap := c.findInIndex(e, false, destIfFalse != destIfNull)
	coll := func(i int) vdbe.Collation {
		x := vectorField(left, i)
		if q, ok := e.Query.(*query); ok {
			return c.compareCollation(c.binaryCompareCollSeq(x, q.cols[i].Expr))
		}
		return c.compareCollation(c.collSeq(x))
	}
	// The left operand, without factoring out a constant.
	saved := c.okConstFactor
	c.okConstFactor = false
	rLhs := c.codeVector(left)
	c.okConstFactor = saved

	if kind == inNoop {
		c.codeINCompare(e, rLhs, coll(0), aff[0], destIfFalse, destIfNull)
		return
	}

	if n > 1 {
		c.emit(vdbe.Op{Opcode: vdbe.OpAffinity, P1: rLhs, P2: n, P4: aff})
		if !slices.IsSorted(aiMap) {
			// In the order of the index.
			orig := rLhs
			rLhs = c.nMem + 1
			c.nMem += n
			for i, j := range aiMap {
				c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: orig + i, P2: rLhs + j})
			}
		}
	} else if a := aff[0]; kind != inRowid && a >= byte(vdbe.AffText) && a != affinity(left) {
		r := c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: rLhs, P2: r})
		rLhs = r
		c.emit(vdbe.Op{Opcode: vdbe.OpAffinity, P1: rLhs, P2: 1, P4: aff})
	}
	// Step 2: a NULL in the left operand.
	if c.err != nil {
		return
	}
	destStep2, destStep6 := destIfFalse, 0
	if destIfNull != destIfFalse {
		destStep6 = c.newLabel()
		destStep2 = destStep6
	}
	for i, j := range aiMap {
		if canBeNull(vectorField(left, i)) {
			c.emit(vdbe.Op{Opcode: vdbe.OpIsNull, P1: rLhs + j, P2: destStep2})
		}
	}
	// Step 3: the search.
	addrTruthOp := 0
	if kind == inRowid {
		c.emit(vdbe.Op{Opcode: vdbe.OpSeekRowid, P1: iTab, P2: destIfFalse, P3: rLhs})
		addrTruthOp = c.emit(vdbe.Op{Opcode: vdbe.OpGoto})
	} else if destIfFalse == destIfNull {
		if s, ok := e.Subrtn.(*inSub); ok && s.c == c && s.bloom != 0 {
			c.emit(vdbe.Op{Opcode: vdbe.OpFilter, P1: s.bloom, P2: destIfFalse, P3: rLhs, P4: n})
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpNotFound, P1: iTab, P2: destIfFalse, P3: rLhs, P4: n})
		return
	} else {
		addrTruthOp = c.emit(vdbe.Op{Opcode: vdbe.OpFound, P1: iTab, P3: rLhs, P4: n})
	}
	// Step 4: not found, and no NULL in the list: false.
	if rRhsHasNull != 0 && n == 1 {
		c.emit(vdbe.Op{Opcode: vdbe.OpNotNull, P1: rRhsHasNull, P2: destIfFalse})
	}
	// Step 5.
	if destIfFalse == destIfNull {
		c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: destIfFalse})
	}
	// Step 6: NULL if an entry compares as NULL, else false. The first entry
	// is enough for a single value.
	if destStep6 != 0 {
		c.resolveLabel(destStep6)
	}
	first := vdbe.OpRewind
	if kind == inIndexDesc {
		first = vdbe.OpLast
	}
	top := c.emit(vdbe.Op{Opcode: first, P1: iTab, P2: destIfFalse})
	notNull := destIfFalse
	if n > 1 {
		notNull = c.newLabel()
	}
	for i, j := range aiMap {
		r3 := c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpColumn, P1: iTab, P2: j, P3: r3})
		c.emit(vdbe.Op{Opcode: vdbe.OpNe, P1: rLhs + j, P2: notNull, P3: r3, P4: coll(i)})
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: destIfNull})
	if n > 1 {
		c.resolveLabel(notNull)
		c.emit(vdbe.Op{Opcode: vdbe.OpNext, P1: iTab, P2: top + 1})
		c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: destIfFalse})
	}
	c.jumpHere(addrTruthOp)
}

// codeINCompare compares the register rLhs with each value of the list of e
// (step 1 of sqlite3ExprCodeIN), and jumps as codeIN does.
func (c *compiler) codeINCompare(e *parse.Expr, rLhs int, coll vdbe.Collation, aff byte, destIfFalse, destIfNull int) {
	labelOk := c.newLabel()
	regCkNull := 0
	if destIfNull != destIfFalse {
		regCkNull = c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpBitAnd, P1: rLhs, P2: rLhs, P3: regCkNull})
	}
	for i, x := range e.List {
		r2 := c.codeTemp(x)
		if regCkNull != 0 && canBeNull(x) {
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
}

// codeRhsOfIN is sqlite3CodeRhsOfIN: a subroutine, run once, that fills the
// ephemeral index iTab with the values on the right of the IN e. A list that
// is not constant and a correlated SELECT are no subroutine, and are read each
// time, and so is one in the definition of an index. bloom is whether a SELECT
// may fill a Bloom filter too.
//
// An expression coded before (EP_Subrtn), or copied from one, calls that
// subroutine and opens a second cursor on its index: the branches of an OR
// loop share the terms pushed into them, and an OR in a branch copies them.
func (c *compiler) codeRhsOfIN(e *parse.Expr, iTab int, bloom bool) {
	q, _ := e.Query.(*query)
	aff := inAffinity(e)
	once := -1
	var sub *inSub
	if !c.selfRef && (q == nil || !q.correlated) {
		s, ok := e.Subrtn.(*inSub)
		if !ok || s.c != c {
			s = c.findInSub(q, aff)
		}
		if s != nil {
			e.Subrtn = s
			addrOnce := c.emit(vdbe.Op{Opcode: vdbe.OpOnce})
			c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: s.regReturn, P2: s.iAddr})
			c.emit(vdbe.Op{Opcode: vdbe.OpOpenDup, P1: iTab, P2: s.iTab})
			c.jumpHere(addrOnce)
			return
		}
		sub = &inSub{c: c, regReturn: c.newReg(), iTab: iTab, aff: aff}
		sub.iAddr = c.emit(vdbe.Op{Opcode: vdbe.OpBeginSubrtn, P2: sub.regReturn}) + 1
		if q != nil && !q.sel.All {
			sub.id = q.id
			c.inSubs = append(c.inSubs, sub)
		}
		e.Subrtn = sub
		once = c.emit(vdbe.Op{Opcode: vdbe.OpOnce})
	}
	n := len(aff)
	ki := &vdbe.KeyInfo{NKey: n, Flags: make([]uint8, n)}
	for i := range n {
		k := c.collSeq(vectorField(e.Left, i))
		if q != nil {
			k = c.binaryCompareCollSeq(vectorField(e.Left, i), q.cols[i].Expr)
			bloom = bloom && k.isBinary()
		}
		coll, err := lookupCollation(nnColl(k))
		if err != nil {
			c.fail(err)
		}
		ki.Colls = append(ki.Colls, coll)
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpOpenEphemeral, P1: iTab, P2: n, P4: ki})
	if q != nil {
		d := &selDest{kind: destSet, parm: iTab, aff: aff}
		blob := 0
		if bloom && once >= 0 {
			d.bloom = c.newReg()
			blob = c.emit(vdbe.Op{Opcode: vdbe.OpBlob, P1: 10000, P2: d.bloom, Comment: "Bloom filter"})
		}
		// A copy is coded: q is read again for the comparisons, and for
		// another use of the IN.
		if !c.codeNested(q.CopyQuery().(*query), d) {
			return
		}
		if blob != 0 {
			if sub.bloom = d.bloom; d.bloom == 0 {
				c.ops[blob].P1 = 10
			}
		}
	} else if !c.codeInList(e, iTab, once) {
		return
	}
	if sub == nil {
		return
	}
	sub.complete = true
	c.emit(vdbe.Op{Opcode: vdbe.OpNullRow, P1: iTab})
	c.jumpHere(once)
	c.emit(vdbe.Op{Opcode: vdbe.OpReturn, P1: sub.regReturn, P2: sub.iAddr, P3: 1})
	c.temps.n = 0
}

// codeInList puts the values of the list of e in the ephemeral index iTab. It
// reports false if they are not constant: what makes them a subroutine from
// OP_Once at address once on is taken back.
func (c *compiler) codeInList(e *parse.Expr, iTab, once int) bool {
	aff := affinity(e.Left)
	switch {
	case aff <= byte(vdbe.AffNone):
		aff = byte(vdbe.AffBlob)
	case aff == byte(vdbe.AffReal):
		aff = byte(vdbe.AffNumeric)
	}
	constant := true
	r1, r2 := c.newReg(), c.newReg()
	for _, x := range e.List {
		if constant && !exprConst(x, false) {
			c.toNoop(once - 1)
			c.toNoop(once)
			e.Subrtn = nil
			constant = false
		}
		c.code(x, r1)
		c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: r1, P2: 1, P3: r2, P4: string([]byte{aff})})
		c.emit(vdbe.Op{Opcode: vdbe.OpIdxInsert, P1: iTab, P2: r2, P3: r1, P4: 1})
	}
	return constant
}

// inSub is the subroutine of the right side of an IN: its return register,
// its first address (after OP_BeginSubrtn), the ephemeral index it fills, and
// the register of its Bloom filter or 0, in the statement of c.
type inSub struct {
	c                             *compiler
	regReturn, iAddr, iTab, bloom int
	// Of a SELECT (SubrtnSig): its number, or 0, the affinities of the index,
	// and whether the coding is over.
	id       int
	aff      string
	complete bool
}

// findInSub is findCompatibleInRhsSubrtn: the subroutine coded for another
// copy of q, compared with the affinities aff, or nil. sqlite3 keeps three
// bits of the number of the last SELECT coded, and does not look if those of
// q differ (mSubrtnSig).
func (c *compiler) findInSub(q *query, aff string) *inSub {
	if q == nil || q.sel.All || len(c.inSubs) == 0 || (c.inSubs[len(c.inSubs)-1].id^q.id)&7 != 0 {
		return nil
	}
	for _, s := range c.inSubs {
		if s.complete && s.id == q.id && s.aff == aff {
			return s
		}
	}
	return nil
}

// compareCollation is the collation k for a comparison, none meaning BINARY.
func (c *compiler) compareCollation(k collation) vdbe.Collation {
	if k.name == "" {
		return nil
	}
	coll, err := lookupCollation(k.name)
	if err != nil {
		c.fail(err)
	}
	return coll
}
