package compile

import (
	"fmt"
	"slices"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// drivesIndex is termCanDriveIndex: whether an index on the column returned,
// if there were one, could find the rows of c.tab that t holds for.
func (c *compiler) drivesIndex(t *term) (col int, ok bool) {
	col, op := c.woOf(t)
	if op&(woEq|woIs) == 0 || col < 0 || !t.ownCol(c.cur) || !c.indexAffinityOK(t.e, colAffinity(c.tab.Columns[col].Affinity)) {
		return col, false
	}
	// columnIsGoodIndexCandidate.
	return col, !slices.ContainsFunc(c.tab.Indexes, func(ix *schema.Index) bool { return len(ix.Cols) > 0 && ix.Cols[0] == col })
}

// autoIndex is constructAutomaticIndex: once, the rows of c.tab go into an
// ephemeral index with the columns that are read, for a co-routine all of them.
// l and the loop returned are on that index, and c.co is nil from then on.
func (c *compiler) autoIndex(w *whereClause, l *whereLoop) *wloop {
	once := c.emit(vdbe.Op{Opcode: vdbe.OpOnce})
	t := c.tab
	ix := &schema.Index{Name: "auto-index"}
	add := func(col int, coll string) {
		ix.Cols, ix.Colls, ix.Desc = append(ix.Cols, col), append(ix.Colls, coll), append(ix.Desc, false)
	}
	lp := &wloop{kind: loopIndex, ix: ix, flags: flagEq | flagCovering}
	bit := func(col int) int { return min(col, bms-1) } // of a Bitmask
	keyed := map[int]bool{}
	var partial *parse.Expr // the rows left out are never looked for
	bloom := true
	for i := range w.terms {
		wt := &w.terms[i]
		if !wt.virtual && singleTable(wt.e, c.cur) {
			partial = c.and(partial, wt.e.Copy())
		}
		col, ok := c.drivesIndex(wt)
		if !ok || keyed[bit(col)] {
			continue
		}
		keyed[bit(col)] = true
		coll := c.compareCollSeq(wt.e)
		bloom = bloom && coll.isBinary()
		if coll.name == "" {
			coll.name = "BINARY"
		}
		add(col, coll.name)
		lp.terms = append(lp.terms, lterm{wt, i})
	}
	lp.nEq = len(ix.Cols)
	used := map[int]bool{} // colUsed
	for col := range c.colsRead {
		used[bit(col)] = true
	}
	for col := range t.Columns {
		if col < bms-1 && !keyed[col] && (c.co != nil || used[col]) || col >= bms-1 && used[bms-1] {
			add(col, "BINARY")
		}
	}

	n := len(ix.Cols) + 1
	l.ix, l.idxCur = ix, c.nTab
	c.nTab++
	c.emit(vdbe.Op{Opcode: vdbe.OpOpenAutoindex, P1: l.idxCur, P2: n, P4: c.indexKeyInfo(ix), Comment: "for " + t.Name})
	if bloom {
		var names []string
		for _, col := range ix.Cols[:lp.nEq] {
			names = append(names, t.Columns[col].Name+"=?")
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpExplain, P1: c.addr(), P4: fmt.Sprintf("BLOOM FILTER ON %s (%s)", c.tabName, strings.Join(names, " AND "))})
		l.filter = c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpBlob, P1: 10000, P2: l.filter})
	}
	base := c.nMem + 1
	c.nMem += n
	top, end, skip := 0, l.brk, c.newLabel()
	if c.co != nil {
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P2: base + n - 1})
		end = c.newLabel()
		top = c.resumeSub(end)
	} else {
		top = c.emit(vdbe.Op{Opcode: vdbe.OpRewind, P1: c.cur, P2: end})
	}
	if partial != nil {
		c.ifFalse(partial, skip, vdbe.JumpIfNull)
	}
	for i, col := range ix.Cols {
		op := c.addr()
		c.codeColumn(col, base+i)
		// Without OP_RealAffinity: the entry has the value as it is stored.
		for i := range c.ops[op+1:] {
			c.ops[op+1+i] = vdbe.Op{Opcode: vdbe.OpNoop}
		}
	}
	if c.co != nil {
		c.emit(vdbe.Op{Opcode: vdbe.OpSequence, P1: l.idxCur, P2: base + n - 1})
	} else {
		c.codeColumn(-1, base+n-1)
	}
	r := c.newReg()
	c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: base, P2: n, P3: r})
	if l.filter != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpFilterAdd, P1: l.filter, P3: base, P4: lp.nEq})
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpIdxInsert, P1: l.idxCur, P2: r, P3: base, P4: n, P5: vdbe.FlagUseSeek})
	c.resolveLabel(skip)
	if c.co != nil {
		c.columnsToCopies(top)
		c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: top})
		c.resolveLabel(end)
		c.co, c.query.co = nil, nil
	} else {
		c.emit(vdbe.Op{Opcode: vdbe.OpNext, P1: c.cur, P2: top + 1, P5: 1})
	}
	c.jumpHere(once)
	return lp
}

// singleTable is sqlite3ExprIsSingleTableConstraint without subqueries: e reads
// no table but that of cursor cur, and calls no function whose value may change.
func singleTable(e *parse.Expr, cur int) bool {
	return tableConst(e, cur) && eachNode(e, false, func(e *parse.Expr) bool { return e.Query == nil })
}
