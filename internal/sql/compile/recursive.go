package compile

import (
	"errors"
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// recursive is SF_Recursive: q reads the common table expression it is part of.
func (q *query) recursive() bool {
	return slices.ContainsFunc(q.sources(), func(s *source) bool { return s.recursive })
}

// setup is the part of the compound SELECT q to the left of its recursive
// queries, or nil if it has been taken off.
func (q *query) setup() *query {
	for q != nil && q.recursive() {
		q = q.prior
	}
	return q
}

// codeRecursive is generateWithRecursiveQuery, for the recursive common table
// expression q. The rows of setup go into a queue. Each row taken from it goes to
// d, and then the recursive queries run with their table on that row, and add
// rows to the queue. With UNION, a row that was in the queue before is not added.
// An ORDER BY says which row is taken next.
func (c *compiler) codeRecursive(q, setup *query, d *selDest) error {
	n := len(q.cols)
	brk := c.newLabel()
	iLimit, iOffset := 0, 0
	if q.limit != nil {
		iLimit, iOffset = c.computeLimit(q.limit, brk)
		q.fixed, q.limit = q.limit, nil
	}
	current := 0
	for _, src := range q.sources() {
		if src.recursive {
			current = src.cur
		}
	}
	queue := &selDest{kind: destFifo, parm: c.nTab}
	c.nTab++
	row := c.newReg()
	c.emit(vdbe.Op{Opcode: vdbe.OpOpenPseudo, P1: current, P2: row, P3: n})
	open := vdbe.Op{Opcode: vdbe.OpOpenEphemeral, P1: queue.parm, P2: n, Comment: "Queue table"}
	if q.terms != nil {
		queue.kind, queue.order = destQueue, q.terms
		open.P2, open.P4 = len(q.terms)+2, c.mergeKeyInfo(q)
		q.terms = nil
		defer func() { q.terms = queue.order }()
	}
	c.emit(open)
	if q.sel.Op == "UNION" {
		if queue.kind = destDistFifo; queue.order != nil {
			queue.kind = destDistQueue
		}
		c.nTab++
		ki := &vdbe.KeyInfo{NKey: n, Flags: make([]uint8, n)}
		for i := range n {
			coll, _ := lookupCollation(nnColl(c.multiSelectCollSeq(q, i)))
			ki.Colls = append(ki.Colls, coll)
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpOpenEphemeral, P1: queue.parm + 1, P2: n, P4: ki})
	}
	first := q
	for p := q; p != setup; p = p.prior {
		if p.isAgg {
			return errors.New("recursive aggregate queries not supported")
		}
		sel := *p.sel // shared by the copies of p
		sel.Op = unionAll
		p.sel, first = &sel, p
	}

	if err := c.codeQuery(setup, queue); err != nil {
		return err
	}
	top := c.emit(vdbe.Op{Opcode: vdbe.OpRewind, P1: queue.parm, P2: brk})
	c.emit(vdbe.Op{Opcode: vdbe.OpNullRow, P1: current})
	if queue.order != nil {
		c.emit(vdbe.Op{Opcode: vdbe.OpColumn, P1: queue.parm, P2: len(queue.order) + 1, P3: row})
	} else {
		c.emit(vdbe.Op{Opcode: vdbe.OpRowData, P1: queue.parm, P2: row})
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpDelete, P1: queue.parm})
	cont := c.newLabel()
	c.codeOffset(iOffset, cont)
	if d.base == 0 {
		d.base = c.nMem + 1
		c.nMem += n
	}
	for i := range n {
		c.emit(vdbe.Op{Opcode: vdbe.OpColumn, P1: current, P2: i, P3: d.base + i})
	}
	c.codeRow(d, n)
	if iLimit != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpDecrJumpZero, P1: iLimit, P2: brk})
	}
	c.resolveLabel(cont)

	first.prior = nil
	err := c.codeQuery(q, queue)
	first.prior = setup
	q.limit, q.fixed = q.fixed, nil
	if err != nil {
		return err
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: top})
	c.resolveLabel(brk)
	return c.err
}

// queueRow puts the row of n columns in d.base in the queue d. Its key is the
// columns of the ORDER BY and a number that keeps equal rows in the order they
// came; the record of the row follows.
func (c *compiler) queueRow(d *selDest, n int) {
	nKey := len(d.order)
	r, key := c.newReg(), c.nMem+1
	c.nMem += nKey + 2
	row, found := key+nKey+1, -1
	if d.kind == destDistQueue && !d.unique {
		found = c.emit(vdbe.Op{Opcode: vdbe.OpFound, P1: d.parm + 1, P3: d.base, P4: n})
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: d.base, P2: n, P3: row})
	if d.kind == destDistQueue {
		c.emit(vdbe.Op{Opcode: vdbe.OpIdxInsert, P1: d.parm + 1, P2: row, P3: d.base, P4: n})
	}
	for i, t := range d.order {
		c.emit(vdbe.Op{Opcode: vdbe.OpSCopy, P1: d.base + t.col - 1, P2: key + i})
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpSequence, P1: d.parm, P2: key + nKey})
	c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: key, P2: nKey + 2, P3: r})
	c.emit(vdbe.Op{Opcode: vdbe.OpIdxInsert, P1: d.parm, P2: r, P3: key, P4: nKey + 2})
	if found >= 0 {
		c.jumpHere(found)
	}
}
