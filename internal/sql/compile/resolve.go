package compile

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// Name resolution follows sqlite3's resolve.c (resolveExprStep and
// lookupName) for a SELECT and those around it.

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
	case schema.FlexNum:
		return byte(vdbe.AffFlexnum)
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

// nestedColumn is what a result column of a join in parentheses stands for:
// a column of one of its tables, by the names it has there (ENAME_TAB), or its
// rowid (ENAME_ROWID).
type nestedColumn struct {
	schema, table, column string
	rowid                 bool
	// using is set for the column of all tables joined with USING
	// (bUsingTerm), and hidden for one that * leaves out (COLFLAG_NOEXPAND).
	using, hidden bool
	used          bool // bUsed
}

// matches is sqlite3MatchEName: whether e may name the column.
func (n *nestedColumn) matches(e *parse.Expr) bool {
	return (e.Schema == "" || parse.EqualName(e.Schema, n.schema)) && (e.Table == "" || parse.EqualName(e.Table, n.table)) &&
		(n.rowid && isRowidName(e.Column) || parse.EqualName(n.column, e.Column))
}

// nested are the columns of s if it is a join in parentheses, or nil.
func (s *source) nested() []nestedColumn {
	if s.sub == nil {
		return nil
	}
	return s.sub.nested
}

// dropUnused leaves out the last columns of a join in parentheses that nothing
// reads, and makes the others NULL.
func (q *query) dropUnused() {
	n := len(q.cols)
	for n > 1 && !q.nested[n-1].used {
		n--
	}
	q.cols = q.cols[:n]
	for i, rc := range q.cols {
		if !q.nested[i].used {
			rc.Expr.Op = parse.OpNull
		}
	}
}

// expandColumns replaces * and t.* in the result of q by the columns of the
// tables. An error is left in c.prior.
func (c *compiler) expandColumns(q *query) []parse.ResultColumn {
	var out []parse.ResultColumn
	for _, rc := range q.sel.Columns {
		if !rc.Star {
			out = append(out, rc)
			continue
		}
		srcs, seen := q.sources(), false
		for i, src := range srcs {
			nested := src.nested()
			if nested == nil && rc.Table != "" && !parse.EqualName(rc.Table, src.tabName) {
				continue
			}
			if q.sel.Nested && i+1 < len(srcs) {
				for _, name := range srcs[i+1].using {
					out = append(out, parse.ResultColumn{Expr: &parse.Expr{Op: parse.OpID, Column: name, Height: 1}})
					q.nested = append(q.nested, nestedColumn{column: name, using: true})
				}
			}
			for j, col := range src.tab.Columns {
				hidden := false
				if nested != nil {
					n := nested[j]
					if hidden = n.hidden; n.rowid || rc.Table != "" && !parse.EqualName(rc.Table, n.table) || hidden && rc.Table == "" && !q.sel.Nested {
						continue
					}
				}
				seen = true
				if q.sel.Nested {
					n := nestedColumn{schema: "main", table: src.tabName, column: col.Name}
					if nested != nil {
						n = nested[j]
					} else if src.tab.Name == "" {
						n.schema = "*"
					}
					n.using, n.used = false, false
					n.hidden = hidden || src.usesColumn(col.Name) || i+1 < len(srcs) && srcs[i+1].usesColumn(col.Name)
					q.nested = append(q.nested, n)
					out = append(out, parse.ResultColumn{Expr: src.qualified(col.Name)})
					continue
				}
				if rc.Table == "" && src.usesColumn(col.Name) {
					continue // that of the table on the left
				}
				// selectExpander names each column (ENAME_NAME), so that ORDER BY
				// matches it as it matches an AS name.
				x := parse.ResultColumn{Alias: col.Name}
				if len(srcs) == 1 && nested == nil {
					x.Expr = src.columnExpr(j)
				} else {
					x.Expr = &parse.Expr{Op: parse.OpID, Column: col.Name, Height: 1}
					// For a column that the tables of a RIGHT JOIN share, the name
					// stands for all of them.
					inUsing := slices.ContainsFunc(srcs[i+1:], func(s *source) bool { return s.usesColumn(col.Name) })
					if len(srcs) > 1 && (src.join&parse.JoinLTORJ == 0 || rc.Table != "" || !inUsing) {
						x.Expr = src.qualified(col.Name)
					}
				}
				out = append(out, x)
			}
			if q.sel.Nested && !src.tab.IsView { // VisibleRowid
				// sqlite3RowidAlias.
				for _, name := range []string{"_ROWID_", "ROWID", "OID"} {
					if src.columnIndex(name) < 0 {
						q.nested = append(q.nested, nestedColumn{schema: "main", table: src.tabName, column: name, rowid: true})
						out = append(out, parse.ResultColumn{Expr: src.qualified(name)})
						break
					}
				}
			}
		}
		if !seen {
			c.prior = errors.New("no tables specified")
			if rc.Table != "" {
				c.prior = fmt.Errorf("no such table: %s", rc.Table)
			}
		}
	}
	return out
}

// qualified is the name of a column of s with those of its schema and table.
func (s *source) qualified(name string) *parse.Expr {
	e := &parse.Expr{Op: parse.OpID, Schema: "main", Table: s.tabName, Column: name, Height: 3}
	if s.nested() != nil {
		e.Schema, e.Height = "", 2
	} else if s.tab.Name == "" {
		e.Schema = "*"
	}
	return e
}

// bindColumn turns e into a reference to column i of the table (the
// INTEGER PRIMARY KEY column becomes the rowid, as in lookupName).
func (s *source) bindColumn(e *parse.Expr, i int) {
	e.Op = parse.OpColumn
	e.Cursor, e.Tab = s.cur, s.tab
	if i == s.tab.RowidAlias {
		i = -1
	}
	e.ColIdx = i
	if i < 0 {
		return
	}
	s.markRead(i)
}

// markRead sets the bit of column i in colUsed.
func (s *source) markRead(i int) {
	if s.colsRead == nil {
		s.colsRead = map[int]bool{}
	}
	s.colsRead[i] = true
	if n := s.nested(); n != nil {
		n[i].used = true
	}
}

// columnOf is the column that the OpColumn e reads, or nil for the rowid.
func columnOf(e *parse.Expr) *schema.Column {
	if e.ColIdx < 0 {
		return nil
	}
	return &e.Tab.(*schema.Table).Columns[e.ColIdx]
}

func columnName(rc parse.ResultColumn) string {
	if rc.Alias != "" {
		return rc.Alias
	}
	if e := rc.Expr; e.Op == parse.OpColumn {
		i, tab := e.ColIdx, e.Tab.(*schema.Table)
		if i < 0 {
			i = tab.RowidAlias
		}
		if i < 0 {
			return "rowid"
		}
		return tab.Columns[i].Name
	}
	return rc.Span
}

// outerNames are the names a subquery in an expression can see besides its
// own: those of the resolver r the expression belongs to, then next.
type outerNames struct {
	scope
	r    *resolver
	next *outerNames
	// nRef counts the names in subqueries found here or further out (nRef).
	nRef int
	// nested is above 0 while a subquery in FROM is resolved (nNestedSelect):
	// those names come right after its own, not after those of the SELECT
	// around it.
	nested int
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
	// hasAgg is set when an aggregate belongs to this query (NC_HasAgg), and
	// orderAgg when it depends on the order of the rows (NC_OrderAgg), and
	// minMaxAgg when it is min() or max() (NC_MinMaxAgg).
	hasAgg, orderAgg, minMaxAgg bool
	// laterRow is set for the rows after the first of a co-routine VALUES,
	// which sqlite3 codes without resolving them: likelihood() and the
	// sizes of row values are not checked.
	laterRow bool
	// self is set for an expression in the definition of an index (NC_SelfRef).
	self    bool
	results []parse.ResultColumn
	last    error // the last error reported (sqlite3ErrorMsg overwrites)
	unsup   error // an unsupported construct, which no later error replaces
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
	hadAgg := r.hasAgg
	r.last, r.unsup, r.hasAgg = prior, nil, false
	err := r.walk(e)
	if r.hasAgg {
		e.Flags |= parse.FlagHasAgg
	}
	r.hasAgg = r.hasAgg || hadAgg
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
		right := skipCollateAndLikely(e.Right)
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
			inWhere = inWhere && o.r.inWhere
		}
		if inWhere && !canBeNull(e.Left) {
			v := "0"
			if e.Op == parse.OpNotNull {
				v = "1"
			}
			*e = parse.Expr{Op: parse.OpInteger, Text: v, Flags: e.Flags & parse.FlagsON, Join: e.Join, Pos: e.Pos, End: e.End}
			for i, o := 0, r.c.outer; o != nil && i < len(nRef); i, o = i+1, o.next {
				o.nRef = nRef[i]
			}
		}
		return nil
	case parse.OpFunction:
		// IS resolves a name on its right twice: an alias may have made it an
		// aggregate.
		if !e.Has(parse.FlagAgg) {
			return r.function(e)
		}
	case parse.OpSelect, parse.OpExists:
		return r.subquery(e)
	case parse.OpIn:
		if e.Query != nil {
			if err := r.subquery(e); err != nil {
				return err
			}
		}
	}
	op := e.Op
	if r.laterRow {
		op = 0 // found while coding
	}
	switch n := vectorSize(e.Left); op {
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
	return nil
}

// subquery resolves the names of the SELECT of e.
func (r *resolver) subquery(e *parse.Expr) error {
	c := r.c
	saved, outer, prior := c.scope, c.outer, c.prior
	c.outer, c.prior = &outerNames{r: r}, r.last // LIMIT has no names
	if !r.noTable {
		c.outer = &outerNames{scope: saved, r: r, next: outer}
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
		if q.resolved {
			return nil
		}
		return c.resolveNames(q)
	}
	// An expression that is not of a SELECT: sqlite3SelectPrep.
	c.scope = scope{inView: c.inView}
	q, err := c.expand(e.Query.(*parse.Select))
	if err = cmp.Or(err, c.prior); err != nil {
		return err
	}
	e.Query = q
	if err := c.resolveNames(q); err != nil {
		return err
	}
	c.addTypes(q)
	return c.err
}

// hasTable reports whether e may be a column of the table.
func (s *source) hasTable(e *parse.Expr) bool {
	// A subquery in FROM (a table without a name) is in no schema.
	schema := "main"
	if s.tab.Name == "" {
		schema = "*"
	}
	return (e.Schema == "" || parse.EqualName(e.Schema, schema)) && (e.Table == "" || parse.EqualName(e.Table, s.tabName))
}

// columnMatch is what the tables of a FROM clause have for a name.
type columnMatch struct {
	n   int     // cnt: how many have it
	src *source // the one that counts, or without any one that could have it as its rowid
	col int     // the column, -1 for the rowid
	// full are the columns of the same name in the other tables of a FULL JOIN
	// that has it in its USING (pFJMatch).
	full []*parse.Expr
}

// column finds the column that e names.
func (s *scope) column(e *parse.Expr) columnMatch {
	var m columnMatch
	nRowid := 0
	// found counts column i of src, unless a table on the left has it too.
	found := func(src *source, i int, again bool) bool {
		if m.n > 0 {
			switch {
			case !src.usesColumn(e.Column) || again: // ambiguous
			case src.join&parse.JoinRight == 0:
				return false
			case src.join&parse.JoinLeft == 0:
				m.n, m.full = 0, nil
			default:
				m.full = append(m.full, m.shared())
			}
		}
		m.n++
		m.src, m.col = src, i
		return true
	}
	for _, src := range s.sources() {
		if nested := src.nested(); nested != nil {
			// The names inside the parentheses come before the one they have as
			// a whole.
			hit := false
			for i := range nested {
				n := &nested[i]
				switch {
				case !n.matches(e):
					continue
				case !n.rowid:
					if !found(src, i, m.src == src) {
						continue
					}
					hit = true
				case m.n > 0:
					continue
				default:
					nRowid++
					m.src, m.col = src, i
				}
				n.used = true
				if n.using {
					break
				}
			}
			if hit || e.Table == "" {
				continue
			}
		}
		if !src.hasTable(e) {
			continue
		}
		if i := src.columnIndex(e.Column); i >= 0 && !found(src, i, false) {
			continue
		}
		if m.n == 0 && !src.tab.IsView { // VisibleRowid
			nRowid++
			m.src = src
		}
	}
	if m.n == 0 && isRowidName(e.Column) {
		m.n = nRowid
		if m.src != nil && m.src.nested() == nil {
			m.col = -1
		}
	}
	return m
}

// shared is the column found as one of those of a FULL JOIN (extendFJMatch). Like
// sqlite3, it is not counted as read: a column of a join in parentheses that
// nothing else reads is NULL (disableUnused).
func (m columnMatch) shared() *parse.Expr {
	e := &parse.Expr{Op: parse.OpColumn, Cursor: m.src.cur, Tab: m.src.tab, ColIdx: m.col, Flags: parse.FlagCanBeNull, Height: 1}
	if m.col == m.src.tab.RowidAlias {
		e.ColIdx = -1
	}
	return e
}

// bind makes e the column found. It reports false for an ambiguous name.
func (m columnMatch) bind(e *parse.Expr) bool {
	switch {
	case m.n == 1:
		m.src.bindColumn(e, m.col)
		if m.src.left() || m.src.leftOfRight() {
			e.Flags |= parse.FlagCanBeNull
		}
	case m.full != nil && len(m.full) == m.n-1:
		*e = parse.Expr{Op: opCoalesce, List: append(m.full, m.shared()), Flags: e.Flags, Join: e.Join,
			Pos: e.Pos, End: e.End, Height: e.Height}
	default:
		if m.col >= 0 {
			m.src.markRead(m.col)
		}
		return false
	}
	return true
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

// resolveAlias turns e into a copy of the result column rc, of the query n
// levels out.
func resolveAlias(e *parse.Expr, rc *parse.ResultColumn, allowAgg bool, n int) error {
	if !allowAgg && rc.Expr.Has(parse.FlagHasAgg) {
		return fmt.Errorf("misuse of aliased aggregate %s", rc.Alias)
	}
	if vectorSize(rc.Expr) > 1 {
		return errRowValue
	}
	pos, end := e.Pos, e.End
	*e = *rc.Expr.Copy()
	e.Pos, e.End = pos, end
	// incrAggFunctionDepth.
	eachAgg(e, func(f *parse.Expr) { f.AggDepth += n })
	return nil
}

// lookup is lookupName.
func (r *resolver) lookup(e *parse.Expr) error {
	c := r.c
	var m columnMatch
	if !r.noTable {
		m = c.column(e)
	}
	if m.n > 0 {
		if !m.bind(e) {
			return errColumn("ambiguous column name", e)
		}
		return nil
	}
	if rc := findAlias(r.results, e); rc != nil {
		return resolveAlias(e, rc, r.allowAgg, 0)
	}
	level := 0
	for o := c.outer; o != nil && !r.noTable; o = o.next {
		level++
		m := o.column(e)
		rc := findAlias(o.r.results, e)
		if m.n == 0 && rc == nil {
			continue
		}
		if m.n > 0 && !m.bind(e) {
			return errColumn("ambiguous column name", e)
		}
		for p := c.outer; p != o.next; p = p.next {
			p.nRef++
		}
		if m.n > 0 {
			return nil
		}
		return resolveAlias(e, rc, o.r.allowAgg, level)
	}
	if e.Table == "" {
		if e.Flags&parse.FlagQuoted == 0 {
			switch parse.FoldName(e.Column) {
			case "true":
				*e = parse.Expr{Op: parse.OpTrueFalse, Text: "true", Column: e.Column, Flags: parse.FlagIsTrue | e.Flags&parse.FlagsON, Join: e.Join, Pos: e.Pos, End: e.End}
				return nil
			case "false":
				*e = parse.Expr{Op: parse.OpTrueFalse, Text: "false", Column: e.Column, Flags: parse.FlagIsFalse | e.Flags&parse.FlagsON, Join: e.Join, Pos: e.Pos, End: e.End}
				return nil
			}
		}
	}
	if m.src != nil {
		// The table could have had it as its rowid, and its first column counts
		// as read. This matters where the error does not (see orderColumn).
		m.src.markRead(0)
	}
	if e.Table == "" && e.Flags&parse.FlagDblQuoted != 0 {
		if r.self {
			*e = parse.Expr{Op: parse.OpString, Text: e.Column, Flags: e.Flags, Pos: e.Pos, End: e.End, Height: e.Height}
			return nil
		}
		return fmt.Errorf("no such column: \"%s\" - should this be a string literal in single-quotes?", e.Column)
	}
	return errColumn("no such column", e)
}

// errColumn is the error msg for the name e.
func errColumn(msg string, e *parse.Expr) error {
	switch {
	case e.Schema != "":
		return fmt.Errorf("%s: %s.%s.%s", msg, e.Schema, e.Table, e.Column)
	case e.Table != "":
		return fmt.Errorf("%s: %s.%s", msg, e.Table, e.Column)
	}
	return fmt.Errorf("%s: %s", msg, e.Column)
}
