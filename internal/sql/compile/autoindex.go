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
// if there were one, could find the rows of src that t holds for, before the
// tables notReady are read.
func (w *whereClause) drivesIndex(src *source, t *term, notReady uint64) (col int, ok bool) {
	col, op := t.wo(notReady)
	if !src.accepts(t.e) || op&(woEq|woIs) == 0 || col < 0 || !t.ownCol(src.cur) || !indexAffinityOK(t.e, colAffinity(src.tab.Columns[col].Affinity)) {
		return col, false
	}
	// columnIsGoodIndexCandidate.
	return col, !slices.ContainsFunc(src.tab.Indexes, func(ix *schema.Index) bool { return len(ix.Cols) > 0 && ix.Cols[0] == col })
}

// autoIndex is constructAutomaticIndex: once, the rows of the table of l go
// into an ephemeral index with the columns that are read, for a subquery all
// of them. l is then a loop on that index, and no longer on a co-routine. The
// tables notReady are not read yet.
func (c *compiler) autoIndex(w *whereClause, l *whereLevel, notReady uint64) {
	src := l.src
	once := c.emit(vdbe.Op{Opcode: vdbe.OpOnce})
	t := src.tab
	ix := &schema.Index{Name: "auto-index"}
	add := func(col int, coll string) {
		ix.Cols, ix.Colls, ix.Desc = append(ix.Cols, col), append(ix.Colls, coll), append(ix.Desc, false)
	}
	lp := &wloop{kind: loopIndex, src: src, self: l.self, prereq: l.prereq, ix: ix, flags: flagEq | flagCovering}
	bit := func(col int) int { return min(col, bms-1) } // of a Bitmask
	keyed := map[int]bool{}
	var partial *parse.Expr // the rows left out are never looked for
	bloom := true
	for i := range w.terms {
		wt := &w.terms[i]
		if !wt.virtual && singleTable(wt.e, src, w.tabs) {
			partial = c.and(partial, wt.e.Copy())
		}
		col, ok := w.drivesIndex(src, wt, notReady)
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
	for col := range src.colsRead {
		used[bit(col)] = true
	}
	// Of a view or subquery all columns are, but not of a common table
	// expression, which is no view to sqlite3.
	for col := range t.Columns {
		if col < bms-1 && !keyed[col] && (src.sub != nil && src.cte == nil || used[col]) || col >= bms-1 && used[bms-1] {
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
		c.emit(vdbe.Op{Opcode: vdbe.OpExplain, P1: c.addr(), P4: fmt.Sprintf("BLOOM FILTER ON %s (%s)", src.tabName, strings.Join(names, " AND "))})
		l.filter = c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpBlob, P1: 10000, P2: l.filter})
	}
	base := c.nMem + 1
	c.nMem += n
	top, end, skip := 0, l.halt, c.newLabel()
	if src.co != nil {
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P2: base + n - 1})
		end = c.newLabel()
		top = c.resumeSub(src.co, end)
	} else {
		top = c.emit(vdbe.Op{Opcode: vdbe.OpRewind, P1: src.cur, P2: end})
	}
	if partial != nil {
		c.ifFalse(partial, skip, vdbe.JumpIfNull)
	}
	for i, col := range ix.Cols {
		op := c.addr()
		c.getColumn(t, src.cur, col, base+i)
		// Without OP_RealAffinity: the entry has the value as it is stored.
		for i := range c.ops[op+1:] {
			c.ops[op+1+i] = vdbe.Op{Opcode: vdbe.OpNoop}
		}
	}
	if src.co != nil {
		c.emit(vdbe.Op{Opcode: vdbe.OpSequence, P1: l.idxCur, P2: base + n - 1})
	} else {
		c.getColumn(t, src.cur, -1, base+n-1)
	}
	r := c.newReg()
	c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: base, P2: n, P3: r})
	if l.filter != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpFilterAdd, P1: l.filter, P3: base, P4: lp.nEq})
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpIdxInsert, P1: l.idxCur, P2: r, P3: base, P4: n, P5: vdbe.FlagUseSeek})
	c.resolveLabel(skip)
	if src.co != nil {
		c.columnsToCopies(src, top)
		c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: top})
		c.resolveLabel(end)
		src.co = nil
	} else {
		c.emit(vdbe.Op{Opcode: vdbe.OpNext, P1: src.cur, P2: top + 1, P5: 1})
		if src.left() {
			c.jumpHere(top)
		}
	}
	c.jumpHere(once)
	l.wloop = lp
}

// decides is sqlite3ExprIsSingleTableConstraint: e reads no table but s, which is
// not to the left of a RIGHT JOIN, calls no function whose value may change, and
// is not of an ON clause that only decides what matches: that of another LEFT
// JOIN, or of any join to the left of a RIGHT JOIN. srcs are the tables of the
// FROM clause.
func (s *source) decides(e *parse.Expr, srcs []*source) bool {
	if s.leftOfRight() || s.left() != e.Has(parse.FlagOuterON) || s.left() && e.Join != s.cur {
		return false
	}
	if e.Flags&parse.FlagsON != 0 && slices.ContainsFunc(srcs, func(o *source) bool { return o.cur == e.Join && o.leftOfRight() }) {
		return false
	}
	return tableConst(e, s.cur)
}

// singleTable is decides for an e without subqueries.
func singleTable(e *parse.Expr, src *source, srcs []*source) bool {
	return src.decides(e, srcs) && eachNode(e, false, func(e *parse.Expr) bool { return e.Query == nil })
}
