package compile

import (
	"cmp"
	"errors"
	"fmt"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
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
	// expanding is set while its SELECT is expanded, where its name is an error
	// (zCteErr).
	expanding bool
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
	if t.expanding {
		return fmt.Errorf("circular reference: %s", t.Name)
	}
	t.nUse++
	src.cte = t
	s := t.Select.CopyQuery().(*parse.Select)
	if recursive, err := t.recursive(s); err != nil {
		return err
	} else if recursive {
		return errors.New("unsupported: recursive common table expression")
	}
	if c.nTab >= maxCursors {
		return errors.New("VIEWs and/or subqueries nested too deep")
	}

	with, inCTE := c.with, c.inCTE
	t.expanding, c.with, c.inCTE = true, in, true
	c.scope = scope{inView: inView}
	var err error
	src.sub, err = c.expand(s)
	t.expanding, c.with, c.inCTE = false, with, inCTE
	if err != nil {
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
	return nil
}

// recursive reports whether s, the SELECT of t, reads t in the FROM of its last
// queries, which makes it recursive.
func (t *cte) recursive(s *parse.Select) (bool, error) {
	if s.Op != unionAll && s.Op != "UNION" {
		return false, nil
	}
	recursive := false
	for p := s; p.Op == s.Op; p = p.Prior {
		n := 0
		for _, f := range p.From {
			if f.Sub == nil && (f.Schema == "" || f.ViewSchema) && parse.EqualName(f.Name, t.Name) {
				n++
			}
		}
		if n > 1 {
			return false, fmt.Errorf("multiple references to recursive table: %s", t.Name)
		}
		if n == 0 {
			break
		}
		recursive = true
	}
	return recursive, nil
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
