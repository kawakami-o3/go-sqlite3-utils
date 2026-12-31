package compile

import (
	"errors"
	"fmt"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// Name resolution follows sqlite3's resolve.c (resolveExprStep and
// lookupName) for a SELECT with at most one table and those around it.

// colAffinity maps a schema affinity to sqlite3's SQLITE_AFF_* code.
func colAffinity(a schema.Affinity) byte {
	switch a {
	case schema.Text:
		return byte(vdbe.AffText)
	case schema.Numeric:
		return byte(vdbe.AffNumeric)
	case schema.Integer:
		return byte(vdbe.AffInteger)
	case schema.Real:
		return byte(vdbe.AffReal)
	case schema.NoAffinity:
		return byte(vdbe.AffNone)
	}
	return byte(vdbe.AffBlob)
}

// affinityType is sqlite3AffinityType: the affinity of a type name, as used
// by CAST.
func affinityType(typ string) byte {
	var h uint32
	aff := byte(vdbe.AffNumeric)
	for i := 0; i < len(typ); i++ {
		c := typ[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		h = h<<8 + uint32(c)
		switch {
		case h == 'c'<<24|'h'<<16|'a'<<8|'r', h == 'c'<<24|'l'<<16|'o'<<8|'b',
			h == 't'<<24|'e'<<16|'x'<<8|'t':
			aff = byte(vdbe.AffText)
		case h == 'b'<<24|'l'<<16|'o'<<8|'b' && (aff == byte(vdbe.AffNumeric) || aff == byte(vdbe.AffReal)):
			aff = byte(vdbe.AffBlob)
		case (h == 'r'<<24|'e'<<16|'a'<<8|'l' || h == 'f'<<24|'l'<<16|'o'<<8|'a' ||
			h == 'd'<<24|'o'<<16|'u'<<8|'b') && aff == byte(vdbe.AffNumeric):
			aff = byte(vdbe.AffReal)
		case h&0x00FFFFFF == 'i'<<16|'n'<<8|'t':
			return byte(vdbe.AffInteger)
		}
	}
	return aff
}

func isRowidName(name string) bool {
	return parse.EqualName(name, "rowid") || parse.EqualName(name, "oid") ||
		parse.EqualName(name, "_rowid_")
}

// expandColumns replaces * and t.* by the table's columns and returns the
// result column names (sqlite3GenerateColumnNames with short_column_names).
func (c *compiler) expandColumns(cols []parse.ResultColumn) ([]parse.ResultColumn, error) {
	var out []parse.ResultColumn
	for _, rc := range cols {
		if !rc.Star {
			out = append(out, rc)
			continue
		}
		if c.tab == nil {
			return nil, fmt.Errorf("no tables specified")
		}
		if rc.Table != "" && !parse.EqualName(rc.Table, c.tabName) {
			return nil, fmt.Errorf("no such table: %s", rc.Table)
		}
		// selectExpander names each column (ENAME_NAME), so that ORDER BY
		// matches it as it matches an AS name.
		for i, col := range c.tab.Columns {
			e := &parse.Expr{Op: parse.OpID, Column: col.Name, Height: 1}
			c.bindColumn(e, i)
			out = append(out, parse.ResultColumn{Expr: e, Alias: col.Name})
		}
	}
	return out, nil
}

// bindColumn turns e into a reference to column i of the table (the
// INTEGER PRIMARY KEY column becomes the rowid, as in lookupName).
func (s *scope) bindColumn(e *parse.Expr, i int) {
	e.Op = parse.OpColumn
	e.Cursor, e.Tab = s.cur, s.tab
	if i == s.tab.RowidAlias {
		i = -1
	}
	e.ColIdx = i
	if i < 0 {
		return
	}
	if s.colsRead == nil {
		s.colsRead = map[int]bool{}
	}
	s.colsRead[i] = true
}

// columnOf is the column that the OpColumn e reads, or nil for the rowid.
func columnOf(e *parse.Expr) *schema.Column {
	if e.ColIdx < 0 {
		return nil
	}
	return &e.Tab.(*schema.Table).Columns[e.ColIdx]
}

func (c *compiler) columnName(rc parse.ResultColumn) string {
	if rc.Alias != "" {
		return rc.Alias
	}
	if e := rc.Expr; e.Op == parse.OpColumn {
		i := e.ColIdx
		if i < 0 {
			i = c.tab.RowidAlias
		}
		if i < 0 {
			return "rowid"
		}
		return c.tab.Columns[i].Name
	}
	return rc.Span
}

// outerNames are the names a subquery in an expression can see besides its
// own: those of the resolver the expression belongs to, then next. inWhere is
// NC_Where, and allowAgg NC_AllowAgg.
type outerNames struct {
	scope
	results           []parse.ResultColumn
	inWhere, allowAgg bool
	next              *outerNames
	// nRef counts the names in subqueries found here or further out (nRef).
	nRef int
}

// refs is o.nRef, 0 without a query around.
func (o *outerNames) refs() int {
	if o == nil {
		return 0
	}
	return o.nRef
}

// resolver walks one expression tree. inWhere enables the WHERE-only NOT
// NULL strength reduction; results, when set, are the result columns whose
// aliases a name may refer to (WHERE and ORDER BY, sqlite3's NC_UEList);
// noTable resolves without the FROM table (LIMIT and OFFSET).
type resolver struct {
	c       *compiler
	inWhere bool
	noTable bool
	// allowAgg is whether an aggregate function may be called (NC_AllowAgg).
	allowAgg bool
	// laterRow is set for the rows after the first of a co-routine VALUES,
	// which sqlite3 codes without resolving them: likelihood() is not
	// checked.
	laterRow bool
	results  []parse.ResultColumn
	last     error // the last error reported (sqlite3ErrorMsg overwrites)
	unsup    error // an unsupported construct, which no later error replaces
}

// resolve is sqlite3ResolveExprNames for one expression.
func (r *resolver) resolve(e *parse.Expr) error { return r.resolveAfter(e, nil) }

// resolveChecked is resolve with the check of the height, for an expression of
// a SELECT, which may be part of another expression.
func (r *resolver) resolveChecked(e *parse.Expr) error {
	h := e.Height
	r.c.height += h
	defer func() { r.c.height -= h }()
	if r.c.height > maxExprDepth {
		return errTooDeep
	}
	return r.resolveAfter(e, r.c.prior)
}

// resolveAfter is resolve when the statement already has the error prior
// (or nil): the walk stops where it would at an error of its own, and the
// result is prior unless a later error replaces it.
func (r *resolver) resolveAfter(e *parse.Expr, prior error) error {
	r.last, r.unsup = prior, nil
	err := r.walk(e)
	switch {
	case r.unsup != nil:
		return r.unsup
	case err != nil:
		return err
	}
	return r.last
}

// walk is sqlite3WalkExpr with resolveExprStep. A non-nil result is
// WRC_Abort. Most nodes abort once any error has been reported, before
// their operands are walked. The function and ISNULL / NOTNULL nodes walk
// their operands themselves and return WRC_Prune, so an error inside them
// does not stop the walk of their siblings, and a later error replaces its
// message: SELECT like(zz) reports "no such column: zz", and
// (i IS NULL) + id reports id. The arguments themselves stop at the first
// error (glob(zz, 1, yy) reports zz).
func (r *resolver) walk(e *parse.Expr) error {
	if e == nil {
		return nil
	}
	switch e.Op {
	case parse.OpID:
		if err := r.lookup(e); err != nil {
			r.last = err
			return err
		}
		return nil
	case parse.OpIs, parse.OpIsNot:
		right := skipCollate(e.Right)
		// A qualified name is a TK_DOT, which is not looked at first.
		if right.Op == parse.OpID && right.Table == "" || right.Op == parse.OpTrueFalse {
			if err := r.walk(right); err != nil {
				return err
			}
			if right.Op == parse.OpTrueFalse {
				e.Not = e.Op == parse.OpIsNot
				e.Op = parse.OpTruth
				return r.walk(e.Left)
			}
		}
	case parse.OpIsNull, parse.OpNotNull:
		var nRef [7]int
		for i, o := 0, r.c.outer; o != nil && i < len(nRef); i, o = i+1, o.next {
			nRef[i] = o.nRef
		}
		if r.walk(e.Left) != nil {
			return nil
		}
		inWhere := r.inWhere
		for o := r.c.outer; o != nil; o = o.next {
			inWhere = inWhere && o.inWhere
		}
		if inWhere && !canBeNull(e.Left) {
			v := "0"
			if e.Op == parse.OpNotNull {
				v = "1"
			}
			*e = parse.Expr{Op: parse.OpInteger, Text: v, Pos: e.Pos, End: e.End}
			for i, o := 0, r.c.outer; o != nil && i < len(nRef); i, o = i+1, o.next {
				o.nRef = nRef[i]
			}
		}
		return nil
	case parse.OpFunction:
		return r.function(e)
	case parse.OpSelect, parse.OpExists:
		return r.subquery(e)
	}
	switch n := vectorSize(e.Left); e.Op {
	case parse.OpEq, parse.OpNe, parse.OpLt, parse.OpLe, parse.OpGt, parse.OpGe, parse.OpIs, parse.OpIsNot:
		if vectorSize(e.Right) != n {
			r.last = errRowValue
		}
	case parse.OpBetween:
		if vectorSize(e.List[0]) != n || vectorSize(e.List[1]) != n {
			r.last = errRowValue
		}
	}
	if r.last != nil {
		return r.last
	}
	if err := r.walk(e.Left); err != nil {
		return err
	}
	if err := r.walk(e.Right); err != nil {
		return err
	}
	for _, x := range e.List {
		if err := r.walk(x); err != nil {
			return err
		}
	}
	if comparesRowSubquery(e) {
		r.unsup = errors.New("unsupported: a subquery as a row value")
		return r.unsup
	}
	return nil
}

// comparesRowSubquery reports whether e compares row values, one of which is
// a subquery.
func comparesRowSubquery(e *parse.Expr) bool {
	n := vectorSize(e.Left)
	if n == 1 || e.Op == parse.OpIn {
		return false
	}
	same, sub := false, e.Left.Op == parse.OpSelect
	for _, x := range append([]*parse.Expr{e.Right}, e.List...) {
		if vectorSize(x) == n {
			same, sub = true, sub || x.Op == parse.OpSelect
		}
	}
	return same && sub
}

// subquery resolves the names of the SELECT of e.
func (r *resolver) subquery(e *parse.Expr) error {
	c := r.c
	if c.writes && c.fnRefusal == nil {
		c.fnRefusal = errors.New("unsupported: a subquery in INSERT, UPDATE or DELETE")
	}
	saved, outer, prior := c.scope, c.outer, c.prior
	c.outer, c.prior = &outerNames{}, r.last // LIMIT has no names
	if !r.noTable {
		c.outer = &outerNames{scope: saved, results: r.results, inWhere: r.inWhere, allowAgg: r.allowAgg, next: outer}
	}
	err := c.resolveSubquery(e)
	if q, ok := e.Query.(*query); ok && c.outer.nRef > 0 {
		q.correlated = true
	}
	c.scope, c.outer, c.prior = saved, outer, prior
	if err != nil {
		r.last = err
		if strings.HasPrefix(err.Error(), "unsupported:") {
			r.unsup = err
		}
	}
	return r.last
}

func (c *compiler) resolveSubquery(e *parse.Expr) error {
	if q, ok := e.Query.(*query); ok {
		return c.resolveNames(q)
	}
	// An expression that is not of a SELECT: sqlite3SelectPrep.
	c.scope = scope{inView: c.inView}
	q, err := c.expand(e.Query.(*parse.Select))
	if err != nil {
		return err
	}
	e.Query = q
	if err := c.resolveNames(q); err != nil {
		return err
	}
	c.addTypes(q)
	return c.err
}

// column finds the column of the table that e names, -1 for the rowid.
func (s *scope) column(e *parse.Expr) (int, bool) {
	// A subquery in FROM (a table without a name) is in no schema.
	if s.tab == nil || e.Schema != "" && (!parse.EqualName(e.Schema, "main") || s.tab.Name == "") ||
		e.Table != "" && !parse.EqualName(e.Table, s.tabName) {
		return 0, false
	}
	for i, col := range s.tab.Columns {
		if parse.EqualName(col.Name, e.Column) {
			return i, true
		}
	}
	// VisibleRowid: a view has no rowid to read.
	return -1, isRowidName(e.Column) && !s.tab.IsView
}

// findAlias finds the result column that the unqualified name e is an alias of.
func findAlias(results []parse.ResultColumn, e *parse.Expr) *parse.ResultColumn {
	for i := range results {
		if rc := &results[i]; e.Table == "" && rc.Alias != "" && parse.EqualName(rc.Alias, e.Column) {
			return rc
		}
	}
	return nil
}

// errOuterAgg refuses a subquery with an aggregate of the query around it, or
// with a column of one that has aggregates.
var errOuterAgg = errors.New("unsupported: a subquery that reads an outer query with aggregates")

// resolveAlias turns e into a copy of the result column rc.
func resolveAlias(e *parse.Expr, rc *parse.ResultColumn, allowAgg bool) error {
	if !allowAgg && hasAgg(rc.Expr) {
		return fmt.Errorf("misuse of aliased aggregate %s", rc.Alias)
	}
	if vectorSize(rc.Expr) > 1 {
		return errRowValue
	}
	pos, end := e.Pos, e.End
	*e = *rc.Expr.Copy()
	e.Pos, e.End = pos, end
	return nil
}

// aggOfOuter reports whether the aggregate e belongs to a query around this
// one: it reads columns of those, but none of this one (the
// sqlite3ReferencesSrcList loop of resolveExprStep).
func (c *compiler) aggOfOuter(e *parse.Expr) bool {
	if c.tab != nil && readsCursor(e, c.cur) {
		return false
	}
	for o := c.outer; o != nil; o = o.next {
		if o.tab != nil && readsCursor(e, o.cur) {
			return true
		}
	}
	return false
}

// lookup is lookupName.
func (r *resolver) lookup(e *parse.Expr) error {
	c := r.c
	if i, ok := c.column(e); ok && !r.noTable {
		c.bindColumn(e, i)
		return nil
	}
	if rc := findAlias(r.results, e); rc != nil {
		return resolveAlias(e, rc, r.allowAgg)
	}
	for o := c.outer; o != nil && !r.noTable; o = o.next {
		i, ok := o.column(e)
		rc := findAlias(o.results, e)
		if !ok && rc == nil {
			continue
		}
		if c.writes {
			r.unsup = errors.New("unsupported: a subquery in INSERT, UPDATE or DELETE")
			return r.unsup
		}
		for p := c.outer; p != o.next; p = p.next {
			p.nRef++
		}
		if ok {
			o.bindColumn(e, i)
			return nil
		}
		if err := resolveAlias(e, rc, o.allowAgg); err != nil {
			return err
		}
		if hasAgg(e) {
			r.unsup = errOuterAgg
			return r.unsup
		}
		return nil
	}
	if e.Table == "" {
		if e.Flags&parse.FlagQuoted == 0 {
			switch parse.FoldName(e.Column) {
			case "true":
				*e = parse.Expr{Op: parse.OpTrueFalse, Text: "true", Column: e.Column, Flags: parse.FlagIsTrue, Pos: e.Pos, End: e.End}
				return nil
			case "false":
				*e = parse.Expr{Op: parse.OpTrueFalse, Text: "false", Column: e.Column, Flags: parse.FlagIsFalse, Pos: e.Pos, End: e.End}
				return nil
			}
		}
	}
	switch {
	case e.Schema != "":
		return fmt.Errorf("no such column: %s.%s.%s", e.Schema, e.Table, e.Column)
	case e.Table != "":
		return fmt.Errorf("no such column: %s.%s", e.Table, e.Column)
	case e.Flags&parse.FlagDblQuoted != 0:
		return fmt.Errorf("no such column: \"%s\" - should this be a string literal in single-quotes?", e.Column)
	}
	return fmt.Errorf("no such column: %s", e.Column)
}
