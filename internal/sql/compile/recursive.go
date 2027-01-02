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
func (c *compiler) codeRecursive(q, setup *query, d *selDest) error {
	n := len(q.cols)
	brk := c.newLabel()
	iLimit, iOffset := 0, 0
	if q.limit != nil {
		iLimit, iOffset = c.computeLimit(q.limit, brk)
		q.fixed, q.limit = q.limit, nil
	}
	if q.terms != nil {
		c.setUnsupported(errors.New("unsupported: ORDER BY in a recursive common table expression"))
		q.terms = nil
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
	c.emit(vdbe.Op{Opcode: vdbe.OpOpenEphemeral, P1: queue.parm, P2: n, Comment: "Queue table"})
	if q.sel.Op == "UNION" {
		queue.kind = destDistFifo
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
	c.emit(vdbe.Op{Opcode: vdbe.OpRowData, P1: queue.parm, P2: row})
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
