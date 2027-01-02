package compile

import (
	"errors"
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// One-pass modes of a WHERE loop (ONEPASS_OFF / _SINGLE / _MULTI).
const (
	onePassOff = iota
	onePassSingle
	onePassMulti
)

// whereInfo is what sqlite3WhereBegin leaves for the loop body and
// sqlite3WhereEnd (WhereInfo): the loops, from the outermost to the innermost,
// and the labels to leave them all (brk) and to go on to the next row (cont).
type whereInfo struct {
	levels    []*whereLevel
	brk, cont int
	// onePass is set when the loop opens the table for writing
	// (WHERE_ONEPASS_DESIRED): onePassSingle for a rowid lookup
	// (WHERE_ONEROW), else onePassMulti.
	onePass int
	w       *whereClause
	// bodyEnd is iEndWhere: the code of whereBegin ends there.
	bodyEnd int
	// deferred is WhereInfo.bDeferredSeek.
	deferred bool
	// orSub and rightJoin are those of whereFlags.
	orSub, rightJoin bool
	// untested is untestedTerms: a term of a branch of an OR loop reads a
	// table whose loop is inside of it.
	untested  bool
	queryLoop int // that of the compiler outside of the loops
}

// inner is the innermost loop.
func (wi *whereInfo) inner() *whereLevel { return wi.levels[len(wi.levels)-1] }

// earlyOut is sqlite3WhereMinMaxOptEarlyOut: where a min() or max() goes on when
// the first row has the result, or with IN the first of each value.
func (wi *whereInfo) earlyOut() int {
	for _, l := range slices.Backward(wi.levels) {
		if l.in != nil {
			return l.nxt
		}
	}
	return wi.brk
}

// whereLevel is a WhereLevel: one of the loops, its labels, and its Next.
type whereLevel struct {
	pathLoop
	// cont is the label that goes on to the next row (addrCont), and halt the one
	// to go to when the table has no row at all (addrHalt): the end of the
	// outermost loop, or of the innermost LEFT JOIN around. stop is the label at
	// the end of the loop (addrBrk), which the second pass of a LIKE range
	// follows. nxt is addrNxt: where to go on to the next value of the innermost
	// IN loop, stop without one.
	cont, halt, stop, nxt int
	// notReady are the tables whose loops are inside this one.
	notReady uint64
	// leftJoin is the register that is 1 once a LEFT JOIN has found a row for
	// those of the loops outside (iLeftJoin), or 0 for another loop, and first
	// where the code for such a row starts (addrFirst).
	leftJoin, first int
	// rj is for the loop of a RIGHT or FULL JOIN (pRJ), else nil.
	rj *rightJoin
	// The loop's end: Next or Prev on the table (P5 1) or the index, or for
	// an OR loop Return to the body's start.
	loopOp    vdbe.Opcode
	loopP1    int
	loopStart int
	loopP5    uint16
	// in are the IN loops around the seek, the outermost first.
	in []inLoop

	// The rest is for a loop on the index ix, whose cursor is idxCur; atIx is
	// its place in the table's list when the loop opened it for writing
	// (aiCurOnePass[1]), else -1.
	ix           *schema.Index
	idxCur, atIx int
	// The code that reads the row of the loop starts at body (addrBody).
	body int
	// filter is the register of the Bloom filter on the keys of ix (regFilter),
	// or 0.
	filter int
	// earlyOut is WHERE_IN_EARLYOUT: an IN loop on a column that is not the
	// first ends when no entry has the values of the columns before it.
	earlyOut bool
	// The two passes of a LIKE range (iLikeRepCntr and addrLikeRep): the
	// counter's register, its value on the pass over the BLOBs, and the
	// address the second pass starts from.
	likeReg, likeBlob, likeTop int
	// The two passes of WHERE_BIGNULL_SORT, one over the entries with a NULL
	// after the equalities and one over the others: the register that is 1 on
	// the first pass (regBignull), the label where a pass ends (addrBignull),
	// and the address of the seek the second pass starts from.
	nullReg, nullEnd, nullTop int
}

// rightJoin is a WhereRightJoin. The code inside the loop of a RIGHT JOIN is a
// subroutine, which the loop goes through for each row that matches. When all
// loops are done, one more goes over the table and calls it for the rows that
// matched nothing.
type rightJoin struct {
	regReturn, start int // the return register, and the first address (addrSubrtn)
	// match is the cursor of the index of the rowids that matched (iMatch), and
	// bloom the register of the Bloom filter on them (regBloom).
	match, bloom int
}

// inLoop is an InLoop: the values of an IN list. top is the address that
// reads a value, op the Next or Prev to the next one (Noop for a second use
// of the list's value). The nPrefix registers from base hold the values of
// the columns before.
type inLoop struct {
	cur, top      int
	op            vdbe.Opcode
	base, nPrefix int
}

// whereFlags are the wctrlFlags of sqlite3WhereBegin in scope.
type whereFlags struct {
	// desire is the one-pass loop asked for: onePassOff (none),
	// onePassSingle (WHERE_ONEPASS_DESIRED: only for a single-row lookup)
	// or onePassMulti (with WHERE_ONEPASS_MULTIROW: any loop).
	desire int
	// dupOK is WHERE_DUPLICATES_OK: an OR loop may visit a row twice.
	dupOK bool
	// orSub is WHERE_OR_SUBCLAUSE: one branch of an OR loop, with the
	// table open.
	orSub bool
	// covCur is the cursor (iAuxArg) for the index of a branch.
	covCur int
	// rightJoin is WHERE_RIGHT_JOIN: the loop over the rows without a match.
	rightJoin bool
}

// whereBegin codes the WHERE loops over the tables of w (if any) after its terms
// were analyzed and pl planned: the terms that read no table, the tables
// opened, and the loops pl chose, each with the terms that can be tested in it.
//
// A one-pass loop opens the table with OP_OpenWrite (P4 nColWrite),
// others with OP_OpenRead, and a loop on an index opens that the same way,
// without the table when the index has all columns read.
//
// It returns nil after an error in the terms that read no table (or before
// it, in a branch of an OR loop); an error in the loop itself does not stop
// the coding of its body.
func (c *compiler) whereBegin(w *whereClause, pl *wherePlan, f whereFlags, nColWrite int) *whereInfo {
	wi := &whereInfo{brk: c.newLabel(), w: w, orSub: f.orSub, rightJoin: f.rightJoin}
	wi.cont = wi.brk

	// The False-WHERE-Term-Bypass: terms that read no table are tested once,
	// but for those that may change from row to row (exprIsDeterministic) and
	// those of an ON clause where a RIGHT JOIN has rows without it.
	for i := range w.terms {
		t := &w.terms[i]
		if !t.virtual && !t.coded && t.prereqAll == 0 && (len(w.tabs) == 0 || !t.e.HasSubquery() && !callsVarying(t.e) &&
			!(t.e.Has(parse.FlagInnerON) && w.tabs[0].leftOfRight())) {
			c.ifFalse(t.e, wi.brk, vdbe.JumpIfNull)
			t.coded = true
		}
	}
	if c.err != nil {
		return nil
	}
	wi.queryLoop = c.queryLoop
	c.queryLoop += pl.nRowOut

	// Open the tables and indexes.
	for i, lp := range pl.loops {
		l := &whereLevel{pathLoop: lp, stop: c.newLabel(), atIx: -1}
		l.nxt = l.stop
		wi.levels = append(wi.levels, l)
		if l.halt = l.stop; i > 0 && !l.src.left() {
			l.halt = wi.levels[i-1].halt
			if wi.levels[i-1].rj != nil {
				l.halt = wi.levels[i-1].stop
			}
		}
		// An OR loop is one pass only when it may visit a row twice.
		switch {
		case l.flags&flagOneRow != 0 && f.desire != onePassOff:
			wi.onePass = onePassSingle
		case f.desire == onePassMulti && (l.kind != loopOr || f.dupOK):
			wi.onePass = onePassMulti
		}
		src := l.src
		c.readsDB = c.readsDB || src.tab.Name != ""
		switch {
		case src.sub != nil || src.recursive || (f.orSub || l.indexOnly(wi)) && !src.right() && !src.leftOfRight():
		case wi.onePass != onePassOff:
			c.emit(vdbe.Op{Opcode: vdbe.OpOpenWrite, P1: src.cur, P2: int(src.tab.Root), P4: nColWrite, Comment: src.tab.Name})
		default:
			c.emit(vdbe.Op{Opcode: vdbe.OpOpenRead, P1: src.cur, P2: int(src.tab.Root), P4: src.nColUsed, Comment: src.tab.Name})
			if i >= 2 && !src.leftOfRight() && l.halt == wi.levels[0].halt {
				c.emit(vdbe.Op{Opcode: vdbe.OpIfEmpty, P1: src.cur, P2: wi.brk})
			}
		}
		if l.kind == loopIndex {
			c.openLoopIndex(wi, l, f.covCur)
		}
		if src.right() {
			l.rj = &rightJoin{match: c.nTab, regReturn: c.newReg(), bloom: c.newReg()}
			c.nTab++
			c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: l.rj.regReturn})
			c.emit(vdbe.Op{Opcode: vdbe.OpOpenEphemeral, P1: l.rj.match, P2: 1,
				P4: &vdbe.KeyInfo{NKey: 1, Colls: []vdbe.Collation{vdbe.Binary}, Flags: []uint8{0}}})
			c.emit(vdbe.Op{Opcode: vdbe.OpBlob, P1: 65536, P2: l.rj.bloom})
			l.flags &^= flagCovering
		}
	}

	notReady := ^pl.omitted
	for _, l := range wi.levels {
		if s := l.src.fill; s != nil {
			once := -1
			if !l.src.subCorrelated {
				once = c.emit(vdbe.Op{Opcode: vdbe.OpOnce})
			}
			c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: s.regReturn, P2: s.iAddr, Comment: "materialize " + l.src.tabName})
			if once >= 0 {
				c.jumpHere(once)
			}
		}
		if l.kind == loopAuto {
			c.autoIndex(w, l, notReady)
		}
		notReady &^= l.self
		l.notReady = notReady
		l.body = c.addr()
		l.cont = c.newLabel()
		wi.cont = l.cont
		c.codeLoop(w, wi, l, f.dupOK)
		c.impliedTerms(w, l)
		c.recordMatch(w, l)
	}
	wi.bodyEnd = c.addr()
	return wi
}

// indexOnly is WHERE_IDX_ONLY: the index of l has every column.
func (l *whereLevel) indexOnly(wi *whereInfo) bool {
	return l.flags&flagCovering != 0 && wi.onePass == onePassOff
}

// covering reports whether the table of l is not read, as its index has every
// column. The body of a part of another loop reads the table.
func (wi *whereInfo) covering(l *whereLevel) bool {
	return l.indexOnly(wi) && !wi.orSub && !wi.rightJoin
}

// codeLoop is sqlite3WhereCodeOneLoopStart: the start of the loop l, and the
// terms that read no table inside of it.
func (c *compiler) codeLoop(w *whereClause, wi *whereInfo, l *whereLevel, dupOK bool) {
	cur := l.src.cur
	if l.src.left() && l.self > 1 {
		// The first table is that of a branch of an OR loop.
		l.leftJoin = c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 0, P2: l.leftJoin, Comment: "init LEFT JOIN match flag"})
		if l.src.co != nil {
			c.emit(vdbe.Op{Opcode: vdbe.OpNullRow, P1: cur, P2: 1}) // for OP_IfNullRow
		}
	}
	var orIx *schema.Index
	switch l.kind {
	case loopEq, loopIN:
		// A single-row lookup, of each value for an IN (wherecode.c
		// Case 2).
		r := c.codeEqualityTerm(w, l, 0, c.newReg())
		c.emit(vdbe.Op{Opcode: vdbe.OpSeekRowid, P1: cur, P2: l.nxt, P3: r})
	case loopIndex:
		c.indexLoop(w, wi, l)
	case loopOr:
		orIx = c.orLoop(w, wi, l, dupOK)
	case loopScan:
		if l.src.co != nil {
			l.loopOp, l.loopStart = vdbe.OpGoto, c.resumeSub(l.src.co, l.stop)
			l.loopP1, l.loopP5 = cur, 1
			break
		}
		if l.src.recursive {
			break // the one row
		}
		fallthrough
	default:
		c.rowidLoop(w, l)
	}
	// The other terms: first those that need only the index, before the
	// row of the table is sought, and last those with a correlated
	// subquery.
	for pass := 1; pass <= 3; pass++ {
		if pass == 1 && (l.ix == nil || wi.covering(l)) {
			continue
		}
		for i := range w.terms {
			t := &w.terms[i]
			if t.virtual || t.coded {
				continue
			}
			if t.prereqAll&l.notReady != 0 {
				wi.untested = true
				continue
			}
			if !w.ready(l, t) {
				continue
			}
			if pass == 1 && !coveredBy(t.e, cur, l.ix) || pass < 3 && t.varSelect {
				continue
			}
			skip := -1
			if t.likeCond && l.likeReg != 0 {
				op := vdbe.OpIf
				if l.likeBlob != 0 {
					op = vdbe.OpIfNot
				}
				skip = c.emit(vdbe.Op{Opcode: op, P1: l.likeReg})
			}
			c.ifFalse(t.e, l.cont, vdbe.JumpIfNull)
			if skip >= 0 {
				c.jumpHere(skip)
			}
			t.coded = true
		}
	}
	if orIx != nil {
		l.ix = orIx // for whereEnd
	}
}

// ready is whereExprIsReady: whether t may be tested before the outer join of the
// loop l, if it is part of one, knows that it has found a row. Only ON clauses
// are, of the tables whose loops are around.
func (w *whereClause) ready(l *whereLevel, t *term) bool {
	if !l.src.nullable() {
		return true
	}
	return t.e.Flags&parse.FlagsON != 0 && (!l.src.left() || t.e.Has(parse.FlagOuterON)) && w.mask(t.e.Join)&l.notReady == 0
}

// recordMatch records that the outer join of the loop l has found a row, and then
// tests the terms that are for its rows of NULLs too. The subroutine of a RIGHT
// JOIN starts with them.
func (c *compiler) recordMatch(w *whereClause, l *whereLevel) {
	if l.leftJoin == 0 && l.rj == nil {
		return
	}
	if l.rj != nil {
		rec := c.newReg()
		key := c.newReg()
		c.getColumn(l.src.tab, l.src.cur, -1, key)
		found := c.emit(vdbe.Op{Opcode: vdbe.OpFound, P1: l.rj.match, P3: key, P4: 1, Comment: "match against " + l.src.tab.Name})
		c.addMatch(l.rj, key, rec)
		c.jumpHere(found)
	}
	if l.leftJoin != 0 {
		l.first = c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 1, P2: l.leftJoin, Comment: "record LEFT JOIN hit"})
	}
	if l.rj != nil {
		l.rj.start = c.emit(vdbe.Op{Opcode: vdbe.OpBeginSubrtn, P2: l.rj.regReturn}) + 1
		c.withinRJ++
	}
	if l.src.leftOfRight() {
		return // the last RIGHT JOIN has them
	}
	for i := range w.terms[:w.nBase] {
		if t := &w.terms[i]; !t.virtual && !t.coded && t.prereqAll&l.notReady == 0 {
			c.ifFalse(t.e, l.cont, vdbe.JumpIfNull)
			t.coded = true
		}
	}
}

// addMatch records the rowid in register key among those that matched, by way of
// the register rec.
func (c *compiler) addMatch(rj *rightJoin, key, rec int) {
	c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: key, P2: 1, P3: rec})
	c.emit(vdbe.Op{Opcode: vdbe.OpIdxInsert, P1: rj.match, P2: rec, P3: key, P4: 1})
	c.emit(vdbe.Op{Opcode: vdbe.OpFilterAdd, P1: rj.bloom, P3: key, P4: 1})
}

// unmatchedRows is sqlite3WhereRightJoinLoop for level i of wi: a loop over the
// rows of its table that matched nothing, which calls the subroutine of the
// RIGHT JOIN with NULLs for the tables to the left.
func (c *compiler) unmatchedRows(w *whereClause, wi *whereInfo, i int) {
	l := wi.levels[i]
	tabs := l.self
	for _, l := range wi.levels[:i] {
		tabs |= l.self
		if co := l.src.co; co != nil { // VALUES
			c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: co.base, P3: co.base + len(l.src.tab.Columns) - 1})
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpNullRow, P1: l.src.cur})
		if l.ix != nil {
			c.emit(vdbe.Op{Opcode: vdbe.OpNullRow, P1: l.idxCur})
		}
	}
	// What the WHERE says of these tables. With a RIGHT JOIN further right, its
	// rows are yet to come.
	var where *parse.Expr
	for k := range w.terms {
		t := &w.terms[k]
		if l.src.leftOfRight() || (t.virtual || t.slice) && !t.rowVal {
			break
		}
		if t.prereqAll&^tabs == 0 && t.e.Flags&parse.FlagsON == 0 {
			where = c.and(where, t.e.Copy())
		}
	}
	if l.ix != nil {
		c.emit(vdbe.Op{Opcode: vdbe.OpNullRow, P1: l.idxCur})
	}
	if c.withinRJ >= 100 {
		c.fail(errors.New("too many RIGHT JOINs"))
		return
	}
	src := *l.src
	src.join = 0
	sub := &whereClause{c: c, tabs: []*source{&src}, top: true}
	if where != nil {
		sub.split(where)
		if err := sub.analyzeAll(); err != nil {
			c.fail(err)
		}
	}
	if c.err != nil {
		return
	}
	c.withinRJ++
	defer func() { c.withinRJ-- }()
	sl := c.whereBegin(sub, c.plan(sub, planReq{rightJoin: true}), whereFlags{rightJoin: true}, 0)
	if sl == nil {
		return
	}
	key := c.newReg()
	c.getColumn(src.tab, src.cur, -1, key)
	c.emit(vdbe.Op{Opcode: vdbe.OpFilter, P1: l.rj.bloom, P2: c.addr() + 2, P3: key, P4: 1})
	c.emit(vdbe.Op{Opcode: vdbe.OpFound, P1: l.rj.match, P2: sl.cont, P3: key, P4: 1})
	c.addMatch(l.rj, key, c.newReg())
	c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: l.rj.regReturn, P2: l.rj.start})
	c.whereEnd(sl)
}

// impliedTerms tests what follows from a.x = b.y and b.y = 5 before the loop
// over b: in that over a, a.x = 5.
func (c *compiler) impliedTerms(w *whereClause, l *whereLevel) {
	if l.src.nullable() {
		return
	}
	for i := range w.terms[:w.nBase] {
		t := &w.terms[i]
		if t.virtual || t.coded || !t.single || !t.equiv || !t.ownCol(l.src.cur) {
			continue
		}
		if t.at.col == schema.ExprCol {
			continue // sqlite3WhereFindTerm finds none without an index
		}
		alt := w.findTerm(l.src.cur, t.at.col, woEq|woIs|woIn, l.notReady|l.self)
		if alt == nil {
			continue
		}
		if q, ok := alt.e.Query.(*query); alt.coded || alt.e.Has(parse.FlagCollate) || ok && len(q.cols) > 1 {
			continue
		}
		e := *alt.e
		e.Left = t.e.Left
		c.ifFalse(&e, l.cont, vdbe.JumpIfNull)
		alt.coded = true
	}
}

// rowidLoop is a loop over a range of rowids (wherecode.c Case 3) or a full scan
// (Case 6); backwards, the bounds swap.
func (c *compiler) rowidLoop(w *whereClause, l *whereLevel) {
	cur := l.src.cur
	start, end := -1, -1
	if l.kind == loopRange {
		if l.btm.t != nil {
			start = l.btm.i
		}
		if l.top.t != nil {
			end = l.top.i
		}
	}
	if l.rev {
		start, end = end, start
	}
	if start >= 0 {
		x := w.terms[start].e
		op, r := moveOps[x.Op], 0
		if vectorSize(x.Right) > 1 {
			// The row at the bound may be in the range by the
			// elements after the rowid: the term stays.
			r = c.newReg()
			c.codeFields(x.Right, r, 1)
			if op == vdbe.OpSeekGT {
				op = vdbe.OpSeekGE
			} else if op == vdbe.OpSeekLT {
				op = vdbe.OpSeekLE
			}
		} else {
			r = c.codeTemp(x.Right)
			w.disable(l, start)
		}
		c.emit(vdbe.Op{Opcode: op, P1: cur, P2: l.stop, P3: r})
	} else if l.rev {
		c.emit(vdbe.Op{Opcode: vdbe.OpLast, P1: cur, P2: l.halt})
	} else {
		c.emit(vdbe.Op{Opcode: vdbe.OpRewind, P1: cur, P2: l.halt})
	}
	var testOp vdbe.Opcode
	endReg := 0
	if end >= 0 {
		x := w.terms[end].e
		endReg = c.newReg()
		strict := x.Op == parse.OpLt || x.Op == parse.OpGt
		if vectorSize(x.Right) > 1 {
			c.codeFields(x.Right, endReg, 1)
			strict = false
		} else {
			c.code(x.Right, endReg)
			w.disable(l, end)
		}
		switch {
		case strict && l.rev:
			testOp = vdbe.OpLe
		case strict:
			testOp = vdbe.OpGe
		case l.rev:
			testOp = vdbe.OpLt
		default:
			testOp = vdbe.OpGt
		}
	}
	l.loopOp, l.loopP1, l.loopStart, l.loopP5 = vdbe.OpNext, cur, c.addr(), 1
	if l.rev {
		l.loopOp = vdbe.OpPrev
	}
	if testOp != 0 {
		r := c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpRowid, P1: cur, P2: r})
		c.emit(vdbe.Op{Opcode: testOp, P1: endReg, P2: l.stop, P3: r,
			P5: uint16(vdbe.AffNumeric) | vdbe.JumpIfNull})
	}
}

// orLoop is wherecode.c Case 5 for the OR term of l: each branch of the
// OR (its alternative, with the other terms of w that a loop may use) is a
// WHERE of its own (WHERE_OR_SUBCLAUSE), whose rows call the loop body as
// a subroutine. Unless dupOK, a RowSet keeps a row found by an earlier
// branch from being visited again. The loop ends with the Return that
// whereEnd codes.
//
// In a branch, the tables of the loops around l are like constants. Those of the
// loops inside l are not: if a branch has terms that read them, the OR term is
// still to be tested.
//
// The branches on an index share a cursor. If they all are on the same index,
// orLoop returns it (pCoveringIdx): the body can read its columns from there.
func (c *compiler) orLoop(w *whereClause, wi *whereInfo, l *whereLevel, dupOK bool) *schema.Index {
	i, cur := l.eq.i, l.src.cur
	orWc := w.terms[i].orWc
	var cov *schema.Index
	covCur := c.nTab // iCovCur
	c.nTab++
	regReturn := c.newReg()
	regRowset, regRowid := 0, 0
	if !dupOK {
		regRowset = c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: regRowset})
		regRowid = c.newReg()
	}
	iRetInit := c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 0, P2: regReturn})
	tabs, untested := w.tabs, false
	if len(wi.levels) > 1 || l.src.exists {
		// pOrTab. The loop of an EXISTS ends at the first row of any branch that
		// passes all tests, that of a branch does not.
		own := *l.src
		own.exists = false
		tabs = []*source{&own}
		for _, x := range wi.levels[slices.Index(wi.levels, l)+1:] {
			tabs = append(tabs, x.src)
		}
	}

	// The other terms a loop may use, copied once for all branches
	// (pAndExpr).
	var and *parse.Expr
	if len(w.terms) > 1 {
		for k := range w.terms {
			t := &w.terms[k]
			if k == i || t.virtual || t.coded || t.slice || !w.woAll(k) || t.e.Has(parse.FlagSubquery) || !w.ready(l, t) {
				continue
			}
			x := t.e.Copy()
			if and == nil {
				and = x
			} else {
				and = &parse.Expr{Op: parse.OpAnd, Left: and, Right: x}
			}
		}
	}

	iLoopBody := c.newLabel()
	for k := range orWc.terms {
		ot := &orWc.terms[k]
		if !ot.ownCol(cur) && ot.andWc == nil {
			continue
		}
		e := ot.e.Copy()
		if and != nil {
			e = &parse.Expr{Op: parse.OpAnd, Left: e, Right: and}
		}
		sub := &whereClause{c: c, tabs: tabs, top: true}
		sub.split(e)
		if err := sub.analyzeAll(); err != nil {
			c.fail(err)
			return nil
		}
		if c.err != nil {
			continue // the next branch is still analyzed
		}
		pl := c.plan(sub, planReq{orSub: true})
		sl := c.whereBegin(sub, pl, whereFlags{orSub: true, covCur: covCur}, 0)
		if sl == nil {
			continue
		}
		jmp1 := -1
		if !dupOK {
			iSet := k
			if k == len(orWc.terms)-1 {
				iSet = -1
			}
			c.emit(vdbe.Op{Opcode: vdbe.OpRowid, P1: cur, P2: regRowid})
			jmp1 = c.emit(vdbe.Op{Opcode: vdbe.OpRowSetTest, P1: regRowset, P3: regRowid, P4: iSet})
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: regReturn, P2: iLoopBody})
		if jmp1 >= 0 {
			c.jumpHere(jmp1)
		}
		if ix := pl.loops[0].ix; k == 0 || ix == cov {
			cov = ix // nil for a branch on the rowid
		} else {
			cov = nil
		}
		untested = untested || sl.untested
		wi.deferred = wi.deferred || sl.deferred
		c.whereEnd(sl)
	}
	c.ops[iRetInit].P1 = c.addr()
	c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: l.stop})
	c.resolveLabel(iLoopBody)
	l.loopOp, l.loopP1, l.loopStart = vdbe.OpReturn, regReturn, c.addr()
	if !untested {
		w.disable(l, i)
	}
	l.idxCur = covCur
	return cov
}

// moveOps is aMoveOp of wherecode.c: the seek for the first row of a
// rowid range whose start bound has the operator.
var moveOps = map[parse.Op]vdbe.Opcode{
	parse.OpGt: vdbe.OpSeekGT, parse.OpLe: vdbe.OpSeekLE,
	parse.OpLt: vdbe.OpSeekLT, parse.OpGe: vdbe.OpSeekGE,
}

// openLoopIndex opens the index of the loop l: for writing in a one-pass
// loop, on the cursor the statement writes the index with; in a branch of an
// OR, on the cursor covCur, which may be open.
func (c *compiler) openLoopIndex(wi *whereInfo, l *whereLevel, covCur int) {
	l.ix = l.wloop.ix
	op := vdbe.Op{Opcode: vdbe.OpOpenRead, P2: int(l.ix.Root), P4: c.indexKeyInfo(l.ix)}
	if wi.onePass != onePassOff {
		l.atIx = slices.Index(l.src.tab.Indexes, l.ix)
		op.Opcode, op.P1 = vdbe.OpOpenWrite, l.src.cur+1+l.atIx
	} else if wi.orSub {
		op.Opcode, op.P1 = vdbe.OpReopenIdx, covCur
	} else {
		op.P1 = c.nTab
		c.nTab++
	}
	if l.seekEq {
		op.P5 = vdbe.FlagSeekEq
	}
	l.idxCur = op.P1
	if wi.onePass == onePassOff && !wi.orSub {
		c.useIndexed(l)
		c.usePartial(l)
	}
	c.emit(op)
}

// coveredBy is sqlite3ExprCoveredByIndex: e reads no column of the table of
// cursor cur that is not in ix.
func coveredBy(e *parse.Expr, cur int, ix *schema.Index) bool {
	covered := true
	eachColumn(e, cur, false, func(col int) { covered = covered && slices.Contains(ix.Cols, col) })
	return covered
}

// codeEqualityTerm is codeEqualityTerm for the term iEq of l, whose value
// goes to the register returned, target if possible.
func (c *compiler) codeEqualityTerm(w *whereClause, l *whereLevel, iEq, target int) int {
	lt := l.terms[iEq]
	reg := target
	switch e := lt.t.e; e.Op {
	case parse.OpEq, parse.OpIs:
		reg = c.codeTarget(e.Right, target)
	case parse.OpIsNull:
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: target})
	default:
		c.codeINTerm(l, iEq, target)
	}
	// A term found through an equivalence stays when it is itself one
	// (WHERE_TRANSCONS).
	if !l.transcons || !w.isEquivalence(lt.i) {
		w.disable(l, lt.i)
	}
	return reg
}

// codeINTerm is codeINTerm: a loop over the values on the right of the IN of
// term iEq of l, from where findInIndex finds them. The term may be that of
// later columns of the index too.
func (c *compiler) codeINTerm(l *whereLevel, iEq, target int) {
	lp, rev := l.wloop, l.rev
	e := lp.terms[iEq].t.e
	for _, x := range lp.terms[:iEq] {
		if x.t.e == e {
			return
		}
	}
	if lp.ix != nil && iEq < len(lp.ix.Cols) && lp.ix.Desc[iEq] {
		rev = !rev
	}
	kind, iTab, _, aiMap := c.findInIndex(c.reducedIN(lp.terms[iEq:], e), true, false)
	if kind == inIndexDesc {
		rev = !rev
	}
	first, next := vdbe.OpRewind, vdbe.OpNext
	if rev {
		first, next = vdbe.OpLast, vdbe.OpPrev
	}
	c.emit(vdbe.Op{Opcode: first, P1: iTab})
	if l.in == nil {
		l.nxt = c.newLabel()
	}
	for i := iEq; i < len(lp.terms); i++ {
		if lp.terms[i].t.e != e {
			continue
		}
		reg := target + i - iEq
		in := inLoop{cur: iTab, op: vdbe.OpNoop}
		if kind == inRowid {
			in.top = c.emit(vdbe.Op{Opcode: vdbe.OpRowid, P1: iTab, P2: reg})
		} else {
			in.top = c.emit(vdbe.Op{Opcode: vdbe.OpColumn, P1: iTab, P2: aiMap[0], P3: reg})
			if len(aiMap) > 1 {
				aiMap = aiMap[1:]
			}
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpIsNull, P1: reg})
		if i == iEq {
			in.op, in.base, in.nPrefix = next, target-i, i
		}
		l.in = append(l.in, in)
	}
	if iEq > 0 {
		l.earlyOut = true
		c.emit(vdbe.Op{Opcode: vdbe.OpSeekHit, P1: l.idxCur, P3: iEq})
	}
}

// codeFields is codeExprOrVector: the first n elements of e, which may be a
// row value, go to the registers from reg.
func (c *compiler) codeFields(e *parse.Expr, reg, n int) {
	switch {
	case vectorSize(e) == 1:
		c.code(e, reg)
	case e.Op == parse.OpSelect:
		c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: c.codeSubquery(e), P2: reg, P3: n - 1})
	default:
		for i, x := range e.List[:n] {
			c.code(x, reg+i)
		}
	}
}

// indexAffinity is sqlite3IndexAffinityStr.
func (c *compiler) indexAffinity(src *source, ix *schema.Index) []byte {
	var aff []byte
	for i, col := range ix.Cols {
		var a byte
		if col == schema.ExprCol {
			a = affinity(c.exprs(src, ix)[i])
		} else {
			a = colAffinity(src.tab.Columns[col].Affinity)
		}
		aff = append(aff, min(max(a, byte(vdbe.AffBlob)), byte(vdbe.AffNumeric)))
	}
	return append(aff, byte(vdbe.AffNumeric)) // the rowid
}

// keepsAffinity reports whether applying aff changes nothing in a comparison
// with e: its affinity takes none, or e has the type already
// (sqlite3ExprNeedsNoAffinityChange).
func keepsAffinity(e *parse.Expr, aff byte) bool {
	if compareAffinity(e, aff) == byte(vdbe.AffBlob) || aff == byte(vdbe.AffBlob) {
		return true
	}
	minus := false
	for e.Op == parse.OpUPlus || e.Op == parse.OpUMinus {
		minus = minus || e.Op == parse.OpUMinus
		e = e.Left
	}
	switch e.Op {
	case parse.OpInteger, parse.OpFloat:
		return aff >= byte(vdbe.AffNumeric)
	case parse.OpString:
		return !minus && aff == byte(vdbe.AffText)
	case parse.OpBlob:
		return !minus
	case parse.OpColumn:
		return aff >= byte(vdbe.AffNumeric) && e.ColIdx < 0
	}
	return false
}

// applyAffinity is codeApplyAffinity: aff on the registers from base, but for
// those at both ends that take none.
func (c *compiler) applyAffinity(base int, aff []byte) {
	for len(aff) > 0 && aff[0] <= byte(vdbe.AffBlob) {
		base, aff = base+1, aff[1:]
	}
	for len(aff) > 1 && aff[len(aff)-1] <= byte(vdbe.AffBlob) {
		aff = aff[:len(aff)-1]
	}
	if len(aff) > 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpAffinity, P1: base, P2: len(aff), P4: string(aff)})
	}
}

// indexLoop is wherecode.c Case 4, a loop over the entries of an index: those
// whose first columns have the values of the =, IS, IN and IS NULL terms and
// whose next column is in a range. A NULL in a range is not one of its
// values. With a covering index the table is not read.
func (c *compiler) indexLoop(w *whereClause, wi *whereInfo, l *whereLevel) {
	lp, ix, cur, rev := l.wloop, l.ix, l.idxCur, l.rev
	nEq, nKey := lp.nEq, len(ix.Cols)
	desc := nEq < nKey && ix.Desc[nEq]
	start, end := lp.btm, lp.top
	nStart, nEnd := lp.nBtm, lp.nTop
	nRange := max(nStart, nEnd)
	if end.t != nil && end.t.likeOpt {
		// The entries in the range are strings, then BLOBs.
		l.likeReg, l.likeBlob = c.newReg(), b2i(rev != desc)
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 1, P2: l.likeReg, Comment: "LIKE loop counter"})
		l.likeTop = c.addr()
	}
	pastNull, stopAtNull := false, false
	if start.t == nil && end.t != nil && nEq < nKey {
		pastNull = !l.src.notNull(ix, nEq)
	}
	bigNull := lp.bigNull && nRange == 0
	if bigNull {
		nRange, pastNull = 1, true
		l.nullReg, l.nullEnd = c.newReg(), c.newLabel()
		if l.leftJoin != 0 {
			c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 0, P2: l.nullReg})
		}
	}
	if nEq <= nKey && rev != desc {
		start, end = end, start
		nStart, nEnd = nEnd, nStart
		pastNull, stopAtNull = stopAtNull, pastNull
	}

	// codeAllEqualityTerms.
	base := c.nMem + 1
	c.nMem += nEq + nRange
	aff := c.indexAffinity(l.src, ix)
	for j := range nEq {
		if r := c.codeEqualityTerm(w, l, j, base+j); r != base+j {
			c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: r, P2: base + j})
		}
		switch e := lp.terms[j].t.e; e.Op {
		case parse.OpEq, parse.OpIs:
			if e.Op == parse.OpEq && canBeNull(e.Right) {
				c.emit(vdbe.Op{Opcode: vdbe.OpIsNull, P1: base + j, P2: l.stop})
			}
			if keepsAffinity(e.Right, aff[j]) {
				aff[j] = byte(vdbe.AffBlob)
			}
		case parse.OpIn:
			if e.Query != nil { // applied to the values already
				aff[j] = byte(vdbe.AffBlob)
			}
		}
	}
	// bound codes the values of a range's bound, on n columns, after those of
	// the equalities, and returns the affinities they take and whether the
	// bound is in the range. The term of a row value stays, to test the
	// elements that are not in the bound.
	bound := func(x lterm, n int) ([]byte, bool) {
		right := x.t.e.Right
		vector := vectorSize(right) > 1
		c.codeFields(right, base+nEq, n)
		if x.t.likeOpt { // whereLikeOptimizationStringFixup
			op := &c.ops[len(c.ops)-1]
			op.P3, op.P5 = l.likeReg, uint16(l.likeBlob)
		}
		if !x.t.vnull && canBeNull(right) {
			c.emit(vdbe.Op{Opcode: vdbe.OpIsNull, P1: base + nEq, P2: l.nxt})
		}
		a := slices.Clone(aff[nEq : nEq+n])
		for i := range a {
			if keepsAffinity(vectorField(right, i), a[i]) {
				a[i] = byte(vdbe.AffBlob)
			}
		}
		if !vector {
			w.disable(l, x.i)
		}
		return a, vector || x.t.e.Op == parse.OpLe || x.t.e.Op == parse.OpGe
	}

	// Seek the first entry.
	nxt := l.nxt
	if bigNull {
		nxt = l.nullEnd
	}
	n, startEq := nEq, true
	startAff := slices.Clone(aff[:nEq])
	switch {
	case start.t != nil:
		var a []byte
		a, startEq = bound(start, nStart)
		startAff = append(startAff, a...)
		n += nStart
	case pastNull:
		startEq = false
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: base + nEq})
		n++
	case bigNull:
		startAff = append(startAff, aff[nEq])
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: base + nEq})
		n++
	}
	c.applyAffinity(base, startAff)
	if bigNull {
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 1, P2: l.nullReg, Comment: "NULL-scan pass ctr"})
	}
	op := vdbe.Op{P1: cur, P2: nxt, P3: base, P4: n}
	switch {
	case n == 0 && rev:
		op.Opcode = vdbe.OpLast
	case n == 0:
		op.Opcode = vdbe.OpRewind
	case startEq && rev:
		op.Opcode = vdbe.OpSeekLE
	case startEq:
		op.Opcode = vdbe.OpSeekGE
	case rev:
		op.Opcode = vdbe.OpSeekLT
	default:
		op.Opcode = vdbe.OpSeekGT
	}
	if l.filter != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpFilter, P1: l.filter, P2: nxt, P3: base, P4: nEq})
	}
	c.emit(op)
	if bigNull {
		c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: c.addr() + 2})
		op.P4 = n - b2i(startEq)
		switch {
		case nEq > 0 && rev:
			op.Opcode = vdbe.OpSeekLE
		case nEq > 0:
			op.Opcode = vdbe.OpSeekGE
		case rev:
			op.Opcode = vdbe.OpLast
		default:
			op.Opcode = vdbe.OpRewind
		}
		l.nullTop = c.emit(op)
	}

	// The end of the range, tested at the top of the loop.
	n, endEq := nEq, true
	switch {
	case end.t != nil:
		var a []byte
		a, endEq = bound(end, nEnd)
		c.applyAffinity(base+nEq, a)
		n += nEnd
	case stopAtNull:
		if !bigNull {
			c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: base + nEq})
			endEq = false
		}
		n++
	}
	top := c.addr()
	atEnd := func(n int, orEqual bool) {
		op := vdbe.Op{Opcode: vdbe.OpIdxGE, P1: cur, P2: nxt, P3: base, P4: n}
		switch {
		case orEqual && rev:
			op.Opcode = vdbe.OpIdxLT
		case orEqual:
			op.Opcode = vdbe.OpIdxGT
		case rev:
			op.Opcode = vdbe.OpIdxLE
		}
		c.emit(op)
	}
	if n > 0 {
		if bigNull { // the second pass has its own test
			c.emit(vdbe.Op{Opcode: vdbe.OpIfNot, P1: l.nullReg, P2: c.addr() + 3})
		}
		atEnd(n, endEq)
	}
	if bigNull {
		c.emit(vdbe.Op{Opcode: vdbe.OpIf, P1: l.nullReg, P2: c.addr() + 2})
		atEnd(n+b2i(pastNull), pastNull)
	}
	if l.earlyOut {
		c.emit(vdbe.Op{Opcode: vdbe.OpSeekHit, P1: cur, P2: nEq, P3: nEq})
	}
	if !wi.covering(l) {
		wi.deferred = true
		seek := vdbe.Op{Opcode: vdbe.OpDeferredSeek, P1: cur, P3: l.src.cur}
		if (wi.orSub || wi.rightJoin) && !c.writes {
			// The body serves all branches: only at run time is it known
			// which index has its columns.
			inIndex := make([]int, len(l.src.tab.Columns))
			for i, col := range ix.Cols {
				if col != schema.ExprCol {
					inIndex[col] = i + 1
				}
			}
			seek.P4 = inIndex
		}
		c.emit(seek)
	}

	// whereLoopIsOneRow: each combination of IN values has one entry at most.
	if ix.Where != nil && l.leftJoin == 0 && l.rj == nil {
		if cond, err := c.indexCondition(l.src.tab, ix, l.src.cur); err == nil {
			w.applyPartial(cond)
		}
	}
	oneRow := l.in != nil && !bigNull && ix.Unique && nEq == nKey
	for _, x := range lp.terms[:nEq] {
		oneRow = oneRow && x.t.e.Op != parse.OpIs && x.t.e.Op != parse.OpIsNull
	}
	if lp.flags&flagOneRow != 0 || oneRow {
		return
	}
	l.loopOp, l.loopP1, l.loopStart = vdbe.OpNext, cur, top
	if rev {
		l.loopOp = vdbe.OpPrev
	}
	if !lp.constraint() {
		l.loopP5 = 1
	}
}

// whereEnd is sqlite3WhereEnd: the ends of the loops, from the innermost to the
// outermost. The body then reads the columns that an index has from it, and
// those of a co-routine from its registers. Last are the rows of a RIGHT JOIN
// without a match.
func (c *compiler) whereEnd(wi *whereInfo) {
	end := c.addr()
	for _, l := range slices.Backward(wi.levels) {
		c.endLoop(l)
	}
	if wi.onePass != onePassOff {
		// What follows writes the entry.
		end = wi.bodyEnd
	}
	nRJ := 0
	for i, l := range wi.levels {
		switch {
		case l.rj != nil:
			nRJ++
			c.unmatchedRows(wi.w, wi, i)
		case l.src.co != nil:
			c.columnsToCopies(l.src, l.body)
		case l.ix != nil:
			c.dropIndexed(l.idxCur)
			c.columnsToIndex(l, end)
		}
	}
	c.resolveLabel(wi.brk)
	c.queryLoop = wi.queryLoop
	c.withinRJ -= nRJ
}

// endLoop is the end of the loop l: the way out after the first row of an
// EXISTS, the continue label, Next (or the OR loop's Return), the next value of
// each IN loop, the break label, the second pass of a LIKE range, and the row of
// NULLs of a LEFT JOIN. In the subroutine of a RIGHT JOIN, the labels are where
// it returns when a row without a match called it.
func (c *compiler) endLoop(l *whereLevel) {
	if l.src.exists {
		c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: l.stop, Comment: "EXISTS break"})
	}
	c.resolveLabel(l.cont)
	if l.rj != nil {
		c.emit(vdbe.Op{Opcode: vdbe.OpReturn, P1: l.rj.regReturn, P2: l.rj.start, P3: 1})
	}
	if l.loopOp != 0 {
		c.emit(vdbe.Op{Opcode: l.loopOp, P1: l.loopP1, P2: l.loopStart, P5: l.loopP5})
	}
	if l.nullReg != 0 {
		c.resolveLabel(l.nullEnd)
		c.emit(vdbe.Op{Opcode: vdbe.OpDecrJumpZero, P1: l.nullReg, P2: l.nullTop})
	}
	if l.in != nil {
		c.resolveLabel(l.nxt)
	}
	for i := len(l.in) - 1; i >= 0; i-- {
		in := l.in[i]
		c.jumpHere(in.top + 1)
		if in.op != vdbe.OpNoop {
			if in.nPrefix > 0 && l.leftJoin != 0 {
				// The row of NULLs has gone through the loops inside.
				c.emit(vdbe.Op{Opcode: vdbe.OpIfNullRow, P1: in.cur, P2: c.addr() + 2 + b2i(l.earlyOut), P3: in.base})
			}
			if in.nPrefix > 0 && l.earlyOut {
				c.emit(vdbe.Op{Opcode: vdbe.OpIfNoHope, P1: l.idxCur, P2: c.addr() + 2, P3: in.base, P4: in.nPrefix})
				// A NULL skips it: the values before do not have their
				// affinity yet.
				c.jumpHere(in.top + 1)
			}
			c.emit(vdbe.Op{Opcode: in.op, P1: in.cur, P2: in.top})
		}
		c.jumpHere(in.top - 1)
	}
	c.resolveLabel(l.stop)
	if l.rj != nil {
		c.emit(vdbe.Op{Opcode: vdbe.OpReturn, P1: l.rj.regReturn, P3: 1})
	}
	if l.likeReg != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpDecrJumpZero, P1: l.likeReg, P2: l.likeTop})
	}
	if l.leftJoin != 0 {
		c.nullRow(l)
	}
}

// nullRow runs the code inside the LEFT JOIN of the loop l for a row of NULLs,
// if the join has found none.
func (c *compiler) nullRow(l *whereLevel) {
	found := c.emit(vdbe.Op{Opcode: vdbe.OpIfPos, P1: l.leftJoin})
	if l.flags&flagCovering == 0 {
		if co := l.src.co; co != nil {
			c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: co.base, P3: co.base + len(l.src.tab.Columns) - 1})
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpNullRow, P1: l.src.cur})
	}
	if l.ix != nil {
		if l.kind == loopOr {
			c.emit(vdbe.Op{Opcode: vdbe.OpReopenIdx, P1: l.idxCur, P2: int(l.ix.Root), P4: c.indexKeyInfo(l.ix)})
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpNullRow, P1: l.idxCur})
	}
	for _, in := range l.in {
		if in.op != vdbe.OpNoop {
			c.emit(vdbe.Op{Opcode: vdbe.OpNullRow, P1: in.cur})
		}
	}
	if l.loopOp == vdbe.OpReturn {
		c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: l.loopP1, P2: l.first})
	} else {
		c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: l.first})
	}
	c.jumpHere(found)
}

// columnsToIndex makes the code of the loop l up to address end read the
// columns that its index has from there.
func (c *compiler) columnsToIndex(l *whereLevel, end int) {
	for i := l.body; i < end; i++ {
		op := &c.ops[i]
		if op.P1 != l.src.cur {
			continue
		}
		switch op.Opcode {
		case vdbe.OpColumn:
			if j := slices.Index(l.ix.Cols, op.P2); j >= 0 {
				op.P1, op.P2 = l.idxCur, j
			}
		case vdbe.OpRowid:
			op.Opcode, op.P1 = vdbe.OpIdxRowid, l.idxCur
		case vdbe.OpIfNullRow:
			op.P1 = l.idxCur
		}
	}
}
