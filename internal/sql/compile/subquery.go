package compile

import (
	"maps"
	"slices"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// A subquery in an expression, (SELECT ...) or EXISTS (SELECT ...), is a
// subroutine that leaves its value in a register. It runs once, unless it is
// correlated: it reads the query around it.

// subRtn is the subroutine of a subquery: its return register, its first
// address (after OP_BeginSubrtn), and the first register of its value, in the
// statement of c.
type subRtn struct {
	c                     *compiler
	regReturn, iAddr, reg int
	// withinRJ is that of the compiler where a column of the value was last
	// computed.
	withinRJ int
}

// codeSubquery is sqlite3CodeSubselect: it returns the first register of the
// value of e.
func (c *compiler) codeSubquery(e *parse.Expr) int {
	if c.err != nil {
		return 0
	}
	if s, ok := e.Subrtn.(*subRtn); ok && s.c == c {
		c.emit(vdbe.Op{Opcode: vdbe.OpGosub, P1: s.regReturn, P2: s.iAddr})
		return s.reg
	}
	q := e.Query.(*query)
	s := &subRtn{c: c, regReturn: c.newReg()}
	s.iAddr = c.emit(vdbe.Op{Opcode: vdbe.OpBeginSubrtn, P2: s.regReturn}) + 1
	e.Subrtn = s
	once := -1
	if !q.correlated {
		once = c.emit(vdbe.Op{Opcode: vdbe.OpOnce})
	}

	d := &selDest{kind: destExists, parm: c.nMem + 1}
	if e.Op == parse.OpExists {
		c.nMem++
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 0, P2: d.parm})
	} else {
		n := len(q.cols)
		c.nMem += n
		d.kind, d.base = destMem, d.parm
		if q.distinct && q.limit != nil && q.limit.Right != nil {
			// The rows go to other registers: if OFFSET skips all of them,
			// the value stays NULL.
			d.base = c.nMem + 1
			c.nMem += n
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: d.parm, P3: c.nMem})
	}
	c.limitToOne(q)

	if !c.codeNested(q, d) {
		return 0
	}
	s.reg = d.parm
	if once >= 0 {
		c.jumpHere(once)
	}
	if d.kind == destMem && canReturnSubtype(q.cols[0].Expr) {
		c.emit(vdbe.Op{Opcode: vdbe.OpClrSubtype, P1: d.parm})
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpReturn, P1: s.regReturn, P2: s.iAddr, P3: 1})
	c.temps.n = 0
	return s.reg
}

// codeNested is codeQuery for the query of an expression. It reports false after
// an error.
func (c *compiler) codeNested(q *query, d *selDest) bool {
	scope, query := c.scope, c.query
	err := c.codeQuery(q, d)
	c.scope, c.query = scope, query
	if err != nil {
		if strings.HasPrefix(err.Error(), "unsupported:") {
			c.unsupported = err
		} else {
			c.fail(err)
		}
	}
	return err == nil
}

// limitToOne makes the LIMIT of the subquery q at most 1.
func (c *compiler) limitToOne(q *query) {
	if q.limit == nil {
		one := &parse.Expr{Op: parse.OpInteger, Text: "1", Flags: parse.FlagIsTrue, Height: 1}
		q.limit = c.newNode(parse.Expr{Op: parse.OpLimit, Left: one})
		return
	}
	if v, ok := intValue(q.limit.Left); !ok || v != 0 && v != 1 {
		zero := &parse.Expr{Op: parse.OpInteger, Text: "0", Flags: parse.FlagIsFalse, Aff: byte(vdbe.AffNumeric), Height: 1}
		// A copy, which counts as a use of the tables of a WITH in it.
		q.limit.Left = c.newNode(parse.Expr{Op: parse.OpNe, Left: q.limit.Left.Copy(), Right: zero})
	}
}

// existsToJoin is existsToJoin: each EXISTS (SELECT ... FROM table ...) among the
// terms of where, a part of the WHERE of q, becomes one more table of the join,
// whose loop ends at the first row it finds.
func (c *compiler) existsToJoin(q *query, where *parse.Expr) {
	if c.err != nil || where == nil || where.Flags&parse.FlagsON != 0 || len(q.sources()) >= bms || q.limit != nil && q.limit.Right != nil {
		return
	}
	if where.Op == parse.OpAnd {
		c.existsToJoin(q, where.Left)
		c.existsToJoin(q, where.Right)
		return
	}
	if where.Op != parse.OpExists {
		return
	}
	sub := where.Query.(*query)
	if sub.tab == nil || sub.rest != nil || sub.sub != nil || sub.isAgg || sub.limit != nil || sub.prior != nil {
		return
	}
	// The EXISTS may be a copy of another one.
	c.renumber(sub, -1)
	// Not marked as true: sqlite3 codes the test of this 1.
	*where = parse.Expr{Op: parse.OpInteger, Text: "1", Pos: where.Pos, End: where.End}
	src := sub.source
	src.exists = true
	if q.tab == nil {
		q.source = src
	} else {
		q.rest = append(slices.Clip(q.rest), &src)
	}
	if sub.where != nil {
		q.where = c.newNode(parse.Expr{Op: parse.OpAnd, Left: q.where, Right: sub.where})
	}
	srcs := q.sources()
	q.recomputeColumns(srcs[len(srcs)-1])
}

// CopyQuery implements parse.Query.
func (q *query) CopyQuery() parse.Query {
	c := *q
	c.iLimit, c.iOffset = 0, 0
	c.colsRead = maps.Clone(q.colsRead)
	c.cols = slices.Clone(q.cols)
	for i := range c.cols {
		c.cols[i].Expr = c.cols[i].Expr.Copy()
	}
	c.where, c.having, c.limit = q.where.Copy(), q.having.Copy(), q.limit.Copy()
	c.terms, c.group = copyTerms(q.terms), copyTerms(q.group)
	if q.sub != nil {
		c.sub = q.sub.CopyQuery().(*query)
		c.source.copied()
	}
	c.rest = slices.Clone(q.rest)
	for i, src := range c.rest {
		n := *src
		n.colsRead = maps.Clone(src.colsRead)
		if src.sub != nil {
			n.sub = src.sub.CopyQuery().(*query)
			n.copied()
		}
		c.rest[i] = &n
	}
	if q.prior != nil {
		c.prior = q.prior.CopyQuery().(*query)
	}
	return &c
}

func copyTerms(terms []orderTerm) []orderTerm {
	terms = slices.Clone(terms)
	for i := range terms {
		terms[i].e = terms[i].e.Copy()
	}
	return terms
}
