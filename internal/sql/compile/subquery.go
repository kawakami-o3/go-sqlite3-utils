package compile

import (
	"errors"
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
	// The functions whose result has a subtype, which OP_ClrSubtype would
	// remove here, are not run by this package.
	c.emit(vdbe.Op{Opcode: vdbe.OpReturn, P1: s.regReturn, P2: s.iAddr, P3: 1})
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
		q.limit.Left = c.newNode(parse.Expr{Op: parse.OpNe, Left: q.limit.Left, Right: zero})
	}
}

// refuseExistsJoin refuses a query with a term of its WHERE that existsToJoin
// makes a join.
func (c *compiler) refuseExistsJoin(where *parse.Expr) {
	switch {
	case where == nil || where.Flags&parse.FlagsON != 0:
	case where.Op == parse.OpAnd:
		c.refuseExistsJoin(where.Left)
		c.refuseExistsJoin(where.Right)
	case where.Op == parse.OpExists:
		if q := where.Query.(*query); q.tab != nil && q.rest == nil && q.prior == nil && q.sub == nil && !q.isAgg && q.limit == nil {
			c.unsupported = errors.New("unsupported: EXISTS as a term of WHERE")
		}
	}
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
	}
	c.rest = slices.Clone(q.rest)
	for i, src := range c.rest {
		n := *src
		n.colsRead = maps.Clone(src.colsRead)
		if src.sub != nil {
			n.sub = src.sub.CopyQuery().(*query)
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
