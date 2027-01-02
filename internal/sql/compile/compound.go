package compile

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// Compound SELECTs follow sqlite3's select.c (multiSelect,
// multiSelectByMerge, generateOutputSubroutine) and resolve.c
// (resolveCompoundOrderBy).

// unionAll is the operator that keeps duplicates.
const unionAll = "UNION ALL"

// orderedByCollate reports whether s is a compound SELECT that is merged and has
// a COLLATE in its ORDER BY, which convertCompoundSelectToSubquery makes a
// subquery. It does not do so for a view.
func orderedByCollate(s *parse.Select) bool {
	merged := false
	for p := s; p.Prior != nil; p = p.Prior {
		merged = merged || p.Op != unionAll
	}
	return merged && slices.ContainsFunc(s.OrderBy, func(t parse.OrderTerm) bool { return hasCollate(t.Expr) })
}

// selectAll is SELECT * from the compound SELECT s, with the ORDER BY and LIMIT
// of s. As in sqlite3, the GROUP BY of its last query moves out with them.
func selectAll(s *parse.Select) *parse.Select {
	outer, inner := *s, *s
	inner.GroupBy, inner.Having, inner.OrderBy, inner.Limit = nil, nil, nil, nil
	outer.With, outer.Prior, outer.Op, outer.Where = nil, nil, "", nil
	outer.Columns, outer.From = []parse.ResultColumn{{Star: true}}, []*parse.TableRef{{Sub: &inner}}
	return &outer
}

// resolveCompoundOrderBy finds the result column each ORDER BY term of the
// compound SELECT q stands for, in its first query that has one.
func (c *compiler) resolveCompoundOrderBy(q *query) error {
	items := q.sel.OrderBy
	if len(items) > maxColumns {
		return fmt.Errorf("too many terms in ORDER BY clause")
	}
	var arms []*query
	for p := q; p != nil; p = p.prior {
		arms = append(arms, p)
	}
	terms := make([]orderTerm, len(items))
	for _, arm := range slices.Backward(arms) {
		c.enter(arm)
		for i, it := range items {
			if terms[i].col > 0 {
				continue
			}
			col, err := c.orderColumn(skipCollateAndLikely(it.Expr), arm.cols, i+1)
			if err != nil {
				return err
			}
			if col > 0 {
				terms[i] = orderTerm{e: columnNumber(col), flags: orderFlags(it), col: col}
				if it.Expr.Op == parse.OpCollate {
					terms[i].e = withCollate(terms[i].e, it.Expr.Text)
				}
			}
		}
	}
	for i, t := range terms {
		if t.col == 0 {
			return fmt.Errorf("%s ORDER BY term does not match any column in the result set", ordinal(i+1))
		}
	}
	q.terms = terms
	return nil
}

// orderColumn is the one of cols, from 1, that e, the i-th ORDER BY term of a
// compound SELECT, stands for, or 0.
func (c *compiler) orderColumn(e *parse.Expr, cols []parse.ResultColumn, i int) (int, error) {
	if v, ok := exprIsInteger(e); ok {
		if v < 1 || v > int64(len(cols)) {
			return 0, outOfRange("ORDER", i, len(cols))
		}
		return int(v), nil
	}
	if col := asName(e, cols); col > 0 {
		return col, nil
	}
	// The names of the statement around the SELECT are not known here.
	outer := c.outer
	c.outer = nil
	defer func() { c.outer = outer }()
	e = e.Copy()
	if (&resolver{c: c, results: cols, allowAgg: true}).resolveChecked(e) != nil {
		return 0, nil
	}
	return 1 + slices.IndexFunc(cols, func(rc parse.ResultColumn) bool { return exprCompare(rc.Expr, e) < 2 }), nil
}

func columnNumber(col int) *parse.Expr {
	return &parse.Expr{Op: parse.OpInteger, Text: strconv.Itoa(col)}
}

// withCollate is sqlite3ExprAddCollateString.
func withCollate(e *parse.Expr, name string) *parse.Expr {
	return &parse.Expr{Op: parse.OpCollate, Text: name, Left: e, Flags: parse.FlagCollate, Pos: e.Pos, End: e.End}
}

// multiSelectCollSeq is the collation of column i of a compound SELECT: that
// of the first query that has one.
func (c *compiler) multiSelectCollSeq(q *query, i int) collation {
	if q.prior != nil {
		if k := c.multiSelectCollSeq(q.prior, i); k.name != "" {
			return k
		}
	}
	return c.collSeq(q.cols[i].Expr)
}

// unionLimitOne is unionWithLimitOne: a UNION of which one row is wanted needs
// no check for duplicates.
func (q *query) unionLimitOne() bool {
	if q.sel.Op != "UNION" || q.limit == nil || q.limit.Right != nil {
		return false
	}
	n, ok := exprIsInteger(q.limit.Left)
	return ok && n == 1
}

// codeCompound is multiSelect.
func (c *compiler) codeCompound(q *query, to *selDest) error {
	c.openTable(to, len(q.cols))
	if q.sel.MultiValue {
		return c.codeMultiValue(q, to)
	}
	if setup := q.setup(); q.recursive() && setup != nil {
		return c.codeRecursive(q, setup, to)
	}
	if q.terms == nil && q.sel.Op != unionAll && !q.unionLimitOne() {
		q.terms = []orderTerm{{e: columnNumber(1), col: 1}}
	}
	if q.terms != nil {
		return c.codeMerge(q, to)
	}

	// The rows of the queries to the left of q, then those of q.
	//
	// sqlite3 works on a copy of the destination, and hands back all but where
	// a query that sorts its rows has left the value of a scalar subquery
	// (iSDParm): the value is then lost, as it is in sqlite3.
	dest := *to
	d := &dest
	defer func() { to.base, to.bloom = d.base, d.bloom }()
	prior := q.prior
	prior.iLimit, prior.iOffset = q.iLimit, q.iOffset
	prior.limit = q.limit.Copy()
	if err := c.codeQuery(prior, d); err != nil {
		return err
	}
	q.iLimit, q.iOffset = prior.iLimit, prior.iOffset
	addr := -1
	if q.iLimit != 0 {
		addr = c.emit(vdbe.Op{Opcode: vdbe.OpIfNot, P1: q.iLimit})
		if q.iOffset != 0 {
			c.emit(vdbe.Op{Opcode: vdbe.OpOffsetLimit, P1: q.iLimit, P2: q.iOffset + 1, P3: q.iOffset})
		}
	}
	q.prior = nil
	err := c.codeQuery(q, d)
	q.prior = prior
	if err != nil {
		return err
	}
	q.nRow = logEstAdd(q.nRow, prior.nRow)
	if n, ok := fixedLimit(q.limit); ok {
		q.nRow = min(q.nRow, n)
	}
	if addr >= 0 {
		c.jumpHere(addr)
	}
	return nil
}

// mergeKeyInfo is multiSelectByMergeKeyInfo: the key of the ORDER BY of a
// compound SELECT. A term without a COLLATE gets the collation of its column.
func (c *compiler) mergeKeyInfo(q *query) *vdbe.KeyInfo {
	for i, t := range q.terms {
		if !hasCollate(t.e) {
			q.terms[i].e = withCollate(t.e, nnColl(c.multiSelectCollSeq(q, t.col-1)))
		}
	}
	return c.keyInfo(q.terms)
}

// codeMerge is multiSelectByMerge: the queries on both sides of the operator
// are co-routines that give their rows in the order of q.terms, and the rows
// are merged.
func (c *compiler) codeMerge(q *query, d *selDest) error {
	op, n := q.sel.Op, len(q.cols)
	both := op == unionAll || op == "UNION" // rows come from either side
	end, compare := c.newLabel(), c.newLabel()

	// Without duplicates, every column takes part in the order.
	if op != unionAll {
		for col := 1; col <= n; col++ {
			if !slices.ContainsFunc(q.terms, func(t orderTerm) bool { return t.col == col }) {
				q.terms = append(q.terms, orderTerm{e: columnNumber(col), col: col})
			}
		}
	}
	permute, moved := make([]int, len(q.terms)), false
	for i, t := range q.terms {
		permute[i] = t.col - 1
		moved = moved || permute[i] != i
	}
	keyMerge := c.mergeKeyInfo(q)

	// regPrev is set once the n registers after it hold a row that was put out.
	regPrev := 0
	var keyDup *vdbe.KeyInfo
	if op != unionAll {
		regPrev = c.nMem + 1
		c.nMem += n + 1
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P2: regPrev})
		keyDup = &vdbe.KeyInfo{NKey: n, Flags: make([]uint8, n)}
		for i := range n {
			coll, _ := lookupCollation(nnColl(c.multiSelectCollSeq(q, i)))
			keyDup.Colls = append(keyDup.Colls, coll)
		}
	}

	// From four queries on with the same operator, half of them go to the
	// right.
	split := q
	if both {
		count := 1
		for p := q; p.prior != nil && p.sel.Op == op; p = p.prior {
			count++
		}
		for i := 2; count > 3 && i < count; i += 2 {
			split = split.prior
		}
	}
	prior := split.prior
	split.prior = nil
	defer func() { split.prior, prior.terms = prior, nil }()
	prior.terms, q.terms = resultTerms(q.terms, prior.cols), resultTerms(q.terms, q.cols)

	// When neither side needs more rows than the whole, both count them.
	each := op == unionAll || q.unionLimitOne()
	if q.iLimit == 0 && q.limit != nil {
		q.iLimit, q.iOffset = c.computeLimit(q.limit, end)
	}
	iLimit, iOffset := q.iLimit, q.iOffset
	limitA, limitB := 0, 0
	if iLimit != 0 && each {
		limitA, limitB = c.newReg(), c.newReg()
		from := iLimit
		if iOffset != 0 {
			from = iOffset + 1
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: from, P2: limitA})
		c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: limitA, P2: limitB})
	}
	q.limit = nil
	if c.err != nil {
		return c.err
	}

	nextA, nextB, outA, outB := c.newReg(), c.newReg(), c.newReg(), c.newReg()
	side := func(q *query, yield, limit int) (*selDest, int, error) {
		in := &selDest{kind: destCoroutine, parm: yield}
		init := c.emit(vdbe.Op{Opcode: vdbe.OpInitCoroutine, P1: yield, P3: c.addr() + 1})
		q.iLimit, q.iOffset = limit, 0
		err := c.codeQuery(q, in)
		c.emit(vdbe.Op{Opcode: vdbe.OpEndCoroutine, P1: yield})
		return in, init, err
	}
	inA, init, err := side(prior, nextA, limitA)
	if err != nil {
		return err
	}
	c.jumpHere(init)
	inB, init, err := side(q, nextB, limitB)
	q.iLimit, q.iOffset = iLimit, iOffset
	if err != nil {
		return err
	}

	gosub := func(ret, addr int) int { return c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: ret, P2: addr}) }
	yield := func(reg, done int) int { return c.emit(vdbe.Op{Opcode: vdbe.OpYield, P1: reg, P2: done}) }
	jump := func(to int) { c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: to}) }

	// The standard build of sqlite3 has a Noop, with a comment, before each
	// subroutine.
	noop := func() { c.emit(vdbe.Op{Opcode: vdbe.OpNoop}) }

	noop()
	addrOutA, addrOutB := c.outputSubroutine(q, inA, d, outA, regPrev, keyDup, end), 0
	if both {
		noop()
		addrOutB = c.outputSubroutine(q, inB, d, outB, regPrev, keyDup, end)
	}
	// One side has no more rows.
	eofA, eofAnoB := end, end
	if both {
		noop()
		eofA = gosub(outB, addrOutB)
		eofAnoB = yield(nextB, end)
		jump(eofA)
		q.nRow = logEstAdd(q.nRow, prior.nRow)
	}
	eofB := eofA
	if op == "INTERSECT" {
		q.nRow = min(q.nRow, prior.nRow)
	} else {
		noop()
		eofB = gosub(outA, addrOutA)
		yield(nextA, end)
		jump(eofB)
	}
	// The row of A is smaller, the same, or greater.
	less := gosub(outA, addrOutA)
	yield(nextA, eofA)
	jump(compare)
	same := less + 1
	switch op {
	case unionAll:
		same = less
	case "INTERSECT":
		less, same = less+1, less
	}
	greater := c.addr()
	if both {
		gosub(outB, addrOutB)
		yield(nextB, eofB)
		jump(compare)
	} else {
		greater++ // the next row of B, below
	}

	c.jumpHere(init)
	yield(nextA, eofAnoB)
	yield(nextB, eofB)
	cmp := vdbe.Op{Opcode: vdbe.OpCompare, P1: inA.base, P2: inB.base, P3: len(q.terms), P4: keyMerge}
	if moved {
		c.emit(vdbe.Op{Opcode: vdbe.OpPermutation, P4: permute})
		cmp.P5 = vdbe.Permute
	}
	c.resolveLabel(compare)
	c.emit(cmp)
	c.emit(vdbe.Op{Opcode: vdbe.OpJump, P1: less, P2: same, P3: greater})
	c.resolveLabel(end)
	return c.err
}

// resultTerms is sqlite3ResolveOrderGroupBy for the terms of a merge: they
// become the expressions of cols, with the COLLATE they have.
func resultTerms(terms []orderTerm, cols []parse.ResultColumn) []orderTerm {
	terms = slices.Clone(terms)
	for i, t := range terms {
		terms[i].e = cols[t.col-1].Expr.Copy()
		if t.e.Op == parse.OpCollate {
			terms[i].e = withCollate(terms[i].e, t.e.Text)
		}
	}
	return terms
}

// outputSubroutine is generateOutputSubroutine: the subroutine, which returns
// to the address in ret, that hands the row of the co-routine in on to d,
// unless it is the one before, in the registers after regPrev.
func (c *compiler) outputSubroutine(q *query, in, d *selDest, ret, regPrev int, keyDup *vdbe.KeyInfo, brk int) int {
	addr, cont, n := c.addr(), c.newLabel(), len(q.cols)
	if regPrev != 0 {
		first := c.emit(vdbe.Op{Opcode: vdbe.OpIfNot, P1: regPrev})
		c.emit(vdbe.Op{Opcode: vdbe.OpCompare, P1: in.base, P2: regPrev + 1, P3: n, P4: keyDup})
		next := c.addr() + 1
		c.emit(vdbe.Op{Opcode: vdbe.OpJump, P1: next, P2: cont, P3: next})
		c.jumpHere(first)
		c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: in.base, P2: regPrev + 1, P3: n - 1})
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 1, P2: regPrev})
	}
	c.codeOffset(q.iOffset, cont)
	switch d.kind {
	case destMem:
		c.emit(vdbe.Op{Opcode: vdbe.OpMove, P1: in.base, P2: d.parm, P3: n})
	case destCoroutine:
		if d.base == 0 {
			d.base = c.nMem + 1
			c.nMem += n
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpMove, P1: in.base, P2: d.base, P3: n})
		c.codeRow(d, n)
	default:
		row := *d
		row.base, row.unique = in.base, true
		c.codeRow(&row, n)
	}
	if q.iLimit != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpDecrJumpZero, P1: q.iLimit, P2: brk})
	}
	c.resolveLabel(cont)
	c.emit(vdbe.Op{Opcode: vdbe.OpReturn, P1: ret})
	return addr
}
