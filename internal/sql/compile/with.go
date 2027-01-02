package compile

import (
	"cmp"
	"errors"
	"fmt"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
)

// maxCursors is SQLITE_LIMIT_EXPR_DEPTH, with which sqlite3 bounds the cursors
// of a statement that reads common table expressions: each one read twice
// doubles those of the ones it reads.
const maxCursors = 1000

// withScope is a WITH clause whose names are visible, and the ones around it.
type withScope struct {
	tables []*cte
	outer  *withScope
}

// cte is a common table expression while a statement is compiled (Cte, CteUse).
type cte struct {
	*parse.CommonTable
	// nameErr is the error that its name is while its SELECT is expanded
	// (zCteErr), or "".
	nameErr string
	// nUse is how many FROM clauses read it, with the copies made of them.
	nUse int
	// fill is the subroutine that puts its rows in the ephemeral table of cur,
	// or nil before there is one.
	fill *subRtn
	cur  int
}

// shared reports whether the SELECT of t stays as it is written, for all that
// read t.
func (t *cte) shared() bool {
	return t.Materialize == parse.MaterializeYes || t.nUse > 1
}

// pushWith makes the names of w visible.
func (c *compiler) pushWith(w *parse.With) {
	if w == nil {
		return
	}
	s := &withScope{outer: c.with}
	for _, t := range w.Tables {
		s.tables = append(s.tables, &cte{CommonTable: t})
	}
	c.with = s
}

// findCTE is searchWith: the common table expression that f names, and the WITH
// clause it is in, or nil. As in sqlite3, it finds none after an error.
func (c *compiler) findCTE(f *parse.TableRef) (*cte, *withScope) {
	if f.Schema != "" && !f.ViewSchema || c.prior != nil {
		return nil, nil
	}
	for s := c.with; s != nil; s = s.outer {
		for _, t := range s.tables {
			if parse.EqualName(t.Name, f.Name) {
				return t, s
			}
		}
	}
	return nil, nil
}

// fromCTE is resolveFromTermToCte: the term f of a FROM clause names t, of the
// WITH clause in. src becomes a subquery, of a copy of the SELECT of t.
func (c *compiler) fromCTE(src *source, f *parse.TableRef, t *cte, in *withScope, inView bool) error {
	if t.nameErr != "" {
		return fmt.Errorf("%s: %s", t.nameErr, t.Name)
	}
	t.nUse++
	src.cte = t
	s := t.Select.CopyQuery().(*parse.Select)
	setup, self, err := t.recursion(s)
	if err != nil {
		return err
	}
	if self != nil {
		for _, f := range self {
			if c.cursors == nil {
				c.cursors = map[*parse.TableRef]int{}
			}
			c.cursors[f] = c.nTab // one for all
		}
		c.nTab++
	}
	if c.nTab >= maxCursors {
		return errors.New("VIEWs and/or subqueries nested too deep")
	}

	defer func(with *withScope, inCTE bool) { t.nameErr, c.with, c.inCTE = "", with, inCTE }(c.with, c.inCTE)
	t.nameErr, c.with, c.inCTE = "circular reference", in, true
	c.pushWith(s.With)
	s.With = nil
	c.scope = scope{inView: inView}
	if src.sub, err = c.expand(setup); err != nil {
		return err
	}

	// An error left in c.prior does not end the search for the other tables.
	cols := src.sub.first().cols
	if t.Columns != nil {
		if len(cols) > 0 && len(cols) != len(t.Columns) {
			return fmt.Errorf("table %s has %d values for %d columns", t.Name, len(cols), len(t.Columns))
		}
		cols = nil
		for _, n := range t.Columns {
			cols = append(cols, parse.ResultColumn{Alias: n})
		}
	}
	// Like that of a subquery, the table is in no schema.
	src.tab, src.tabName = viewTable("", viewColumnNames(cols, nil)), cmp.Or(f.Alias, t.Name)
	if self == nil {
		return nil
	}

	// The queries that read t, now that its columns are known. sqlite3 goes on
	// after an error in them too.
	t.nameErr = "multiple recursive references"
	if c.recursive == nil {
		c.recursive = map[*parse.TableRef]*schema.Table{}
	}
	for _, f := range self {
		c.recursive[f] = src.tab
	}
	src.sub.arm = true
	to := &src.sub
	for p := s; p != setup; p = p.Prior {
		c.scope = scope{inView: inView}
		q, err := c.expandOne(p)
		if err != nil && strings.HasPrefix(err.Error(), "unsupported:") {
			return err
		} else if err != nil {
			c.prior = err
			return nil
		}
		q.arm, q.prior = true, *to
		*to, to = q, &q.prior
	}
	return nil
}

// recursion splits s, the SELECT of t: self are the terms of the FROM of its last
// queries that read t, which makes it recursive, and setup is what is to the left
// of those queries. If it is not recursive, setup is s.
func (t *cte) recursion(s *parse.Select) (setup *parse.Select, self []*parse.TableRef, err error) {
	setup = s
	if s.Op != unionAll && s.Op != "UNION" {
		return setup, nil, nil
	}
	for ; setup.Op == s.Op; setup = setup.Prior {
		n := len(self)
		for _, f := range setup.From {
			if f.Sub == nil && (f.Schema == "" || f.ViewSchema) && parse.EqualName(f.Name, t.Name) {
				self = append(self, f)
			}
		}
		if len(self) > n+1 {
			return nil, nil, fmt.Errorf("multiple references to recursive table: %s", t.Name)
		}
		if len(self) == n {
			break
		}
	}
	return setup, self, nil
}

// copied counts a use of the common table expression of s, a copy of a source
// (sqlite3SrcListDup).
func (s *source) copied() {
	if s.cte != nil {
		s.cte.nUse++
	}
}

// assignCursors is sqlite3SrcListAssignCursors: the tables of a FROM clause get
// their cursors, and so do those of the subqueries in it.
func (c *compiler) assignCursors(from []*parse.TableRef) {
	if c.cursors == nil {
		c.cursors = map[*parse.TableRef]int{}
	}
	for _, f := range from {
		if _, ok := c.cursors[f]; ok {
			continue
		}
		c.cursors[f] = c.nTab
		c.nTab++
		if f.Sub != nil {
			c.assignCursors(f.Sub.From)
		}
	}
}
