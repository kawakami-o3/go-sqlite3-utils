package compile

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
)

func errViewTriggers(verb string) error {
	return fmt.Errorf("unsupported: %s a view with triggers", verb)
}

// writeView is writeTable for view t. A view can be written to through the
// triggers that fire on the statement (sqlite3TriggersExist). Such a
// statement is refused, but sqlite3 may report an error in it first: the
// table returned has the view's columns, to look for that error.
func writeView(t *schema.Table, sch *schema.Schema, verb string, changes []string) (*schema.Table, error) {
	// sqlite3ViewGetColumnNames comes before sqlite3IsReadOnly.
	v, err := newViewInfo(t, sch, map[*schema.Table]*viewInfo{})
	if err != nil {
		return nil, err
	}
	op, _, _ := strings.Cut(verb, " ")
	fires, known := false, false
	for _, tr := range t.Triggers {
		if tr.Fires(op, changes) {
			fires = true
			// A trigger that could not be read may not fire in sqlite3.
			known = known || tr.Op != ""
		}
	}
	switch {
	case !fires:
		return nil, fmt.Errorf("cannot modify %s because it is a view", t.Name)
	case v == nil || !known:
		return nil, errViewTriggers(verb)
	}
	return v.tab, nil
}

// viewInfo is a view whose SELECT this package can resolve.
type viewInfo struct {
	tab *schema.Table // the view as a table: its name and columns
	sql string
	// nSel is the number of columns of its SELECT, which is another than
	// the table's if the view's column list does not match.
	nSel int
	list []string  // its column list, or nil
	from *viewInfo // the view its SELECT reads, or nil
}

// newViewInfo is sqlite3ViewGetColumnNames for view t. The error is that
// of resolving its SELECT, as sqlite3ResultSetOfSelect does. The result is
// nil when the columns are not known: the SELECT is of a form this package
// cannot resolve (sqlite3 may report an error in it). views holds the views
// resolved so far, with nil for those being resolved.
func newViewInfo(t *schema.Table, sch *schema.Schema, views map[*schema.Table]*viewInfo) (*viewInfo, error) {
	if v, ok := views[t]; v != nil {
		return v, nil
	} else if ok {
		return nil, fmt.Errorf("view %s is circularly defined", t.Name)
	}
	views[t] = nil
	v := &viewInfo{sql: t.ViewSQL}
	s := v.parse()
	if s == nil {
		return nil, nil
	}
	if s.With == nil && s.Prior == nil && len(s.From) == 1 && parse.EqualName(s.From[0].Schema, "main") {
		// selectExpander resolves a view in FROM first.
		if ft, ok := sch.Table(s.From[0].Name); ok && ft.IsView {
			from, err := newViewInfo(ft, sch, views)
			if from == nil || err != nil {
				return nil, err
			}
			v.from = from
		}
	}
	c := v.compiler(s)
	c.views = views
	q, err := c.resolveSelect(s, sch)
	if err != nil {
		if strings.HasPrefix(err.Error(), "unsupported:") {
			return nil, nil
		}
		return nil, err
	}
	cols := q.first().cols
	// sqlite3SubqueryColumnTypes looks up the collation of each column.
	for _, rc := range cols {
		c.collSeq(rc.Expr)
	}
	if c.err != nil {
		return nil, c.err
	}
	v.nSel = len(cols)
	if v.list != nil {
		cols = nil
		for _, n := range v.list {
			cols = append(cols, parse.ResultColumn{Alias: n})
		}
	}
	names := viewColumnNames(cols, nil)
	v.tab = viewTable(t.Name, names)
	c.setColumnTypes(v.tab, q)
	views[t] = v
	return v, nil
}

// viewTable is a view or subquery as a table with the columns names.
func viewTable(name string, names []string) *schema.Table {
	t := &schema.Table{Name: name, RowidAlias: -1, IsView: true}
	for _, n := range names {
		t.Columns = append(t.Columns, schema.Column{Name: n, Affinity: schema.NoAffinity})
	}
	return t
}

// errViewColumns is the error of reading view t, whose column list does not
// match its SELECT of n columns.
func errViewColumns(t *schema.Table, n int) error {
	return fmt.Errorf("expected %d columns for '%s' but got %d", len(t.Columns), t.Name, n)
}

// parse returns a new copy of the view's SELECT, or nil if this package
// cannot parse it. The tables of a view are in the view's schema.
func (v *viewInfo) parse() *parse.Select {
	list, s, err := parse.ParseCreateView(v.sql)
	if err != nil {
		return nil
	}
	v.list = list
	s.EachSelect(func(s *parse.Select) {
		for _, f := range s.From {
			if f.Sub == nil && f.Schema == "" {
				f.Schema, f.ViewSchema = "main", true
			}
		}
	})
	return s
}

// compiler returns a compiler for s, the view's SELECT, with the view it
// reads, if any, as its FROM table.
func (v *viewInfo) compiler(s *parse.Select) *compiler {
	c := &compiler{okConstFactor: true, scope: scope{inView: true}}
	if v.from != nil {
		c.tab, c.tabName = v.from.tab, cmp.Or(s.From[0].Alias, v.from.tab.Name)
	}
	return c
}

// skipCollateAndLikely is sqlite3ExprSkipCollateAndLikely: e without the
// COLLATEs and the calls of likely(), unlikely() and likelihood() around it.
func skipCollateAndLikely(e *parse.Expr) *parse.Expr {
	for {
		e = skipCollate(e)
		if e == nil || e.Op != parse.OpFunction || len(e.List) == 0 {
			return e
		}
		switch parse.FoldName(e.Text) {
		case "likely", "unlikely", "likelihood":
			e = e.List[0]
		default:
			return e
		}
	}
}

// viewColumnNames names the columns of a view as sqlite3ColumnsFromExprList
// does: after four names that are taken, it tries random numbers. nested is set
// for a join in parentheses: a column whose name is taken by that of a USING is
// hidden, which may be one of another USING.
func viewColumnNames(cols []parse.ResultColumn, nested []nestedColumn) []string {
	var names []string
	taken := map[string]int{}
	for i, rc := range cols {
		if rc.Alias == "" {
			rc.Expr = skipCollateAndLikely(rc.Expr)
		}
		name := columnName(rc)
		if rc.Alias == "" && rc.Expr.Op == parse.OpID {
			name = rc.Expr.Column // the names are not resolved yet
		}
		if name == "" && rc.Alias == "" || parse.EqualName(name, "true") || parse.EqualName(name, "false") {
			name = fmt.Sprintf("column%d", i+1)
		}
		for cnt := uint32(1); ; cnt++ {
			k, ok := taken[parse.FoldName(name)]
			if !ok {
				break
			}
			if nested != nil && nested[k].using {
				nested[i].hidden = true
			}
			if cnt > 4 {
				cnt = rand.Uint32()
			}
			// Drop a ":digits" at the end.
			if j := strings.LastIndexByte(name, ':'); j >= 0 && strings.Trim(name[j+1:], "0123456789") == "" {
				name = name[:j]
			}
			name = fmt.Sprintf("%s:%d", name, cnt)
		}
		taken[parse.FoldName(name)] = i
		names = append(names, name)
	}
	return names
}

// materializeView makes the errors of sqlite3MaterializeView, which codes
// SELECT * FROM view WHERE where, and of resolving where again in the
// statement, which it leaves resolved. An alias of the view is known only
// to the statement.
func (c *compiler) materializeView(t *schema.Table, where *parse.Expr, sch *schema.Schema, verb string) error {
	// unknown is the result when which error the SELECT makes, if any, is
	// not known: that of resolving where again if it is the same after an
	// error or none.
	unknown := func() error {
		refusal := errViewTriggers(verb)
		r := &resolver{c: c}
		if where != nil {
			e1, e2 := r.resolveAfter(where.Copy(), nil), r.resolveAfter(where.Copy(), refusal)
			if e1 != nil && e1.Error() == e2.Error() {
				return e1
			}
		}
		return refusal
	}
	stored, _ := sch.Table(t.Name)
	v, err := newViewInfo(stored, sch, map[*schema.Table]*viewInfo{})
	if err != nil {
		return err
	}
	sel := &parse.Select{Columns: []parse.ResultColumn{{Star: true}}, Where: where.Copy()}
	// The unknown collations of the SELECT, before coding rewrites it.
	names := map[string]bool{}
	unknownCollations(reflect.ValueOf(sel), names)
	vc := &compiler{okConstFactor: true, sch: sch, with: c.with, scope: scope{source: source{tab: t, tabName: t.Name}}}
	if where != nil {
		// sqlite3SelectPrep resolves all names before anything is coded.
		err = (&resolver{c: vc, inWhere: true}).resolve(where.Copy())
	}
	if err == nil {
		// The SELECT of the view, and of each view it reads, is part of
		// what is coded, but for what the queries around it make sqlite3
		// drop: its WHERE under a false term (pushed down, sqlite3ExprAnd
		// leaves only that), and its ORDER BY under another (select.c
		// tag-select-0230).
		drops, ordered := hasFalseTerm(where), false
		for ; v != nil; v = v.from {
			s := v.parse()
			if len(v.tab.Columns) != v.nSel && err == nil {
				err = errViewColumns(v.tab, v.nSel)
			}
			unknownCollations(reflect.ValueOf(s), names)
			if err == nil && len(names) > 0 {
				if _, err = v.compiler(s).selectStmt(s, sch); err != nil && (drops || ordered) {
					return unknown()
				}
			}
			drops = drops || hasFalseTerm(s.Where)
			ordered = ordered || s.OrderBy != nil
		}
		if len(names) > 0 {
			if err == nil {
				_, err = vc.selectStmt(sel, sch)
			}
			if err != nil && !(len(names) == 1 && strings.HasPrefix(err.Error(), "no such collation sequence: ")) {
				return unknown()
			}
		}
	}
	if where == nil {
		return err
	}
	return (&resolver{c: c}).resolveAfter(where, err)
}

// hasFalseTerm reports whether a term of the ANDs of where is always false.
func hasFalseTerm(where *parse.Expr) bool {
	if where == nil {
		return false
	}
	if where.Op == parse.OpAnd {
		return hasFalseTerm(where.Left) || hasFalseTerm(where.Right)
	}
	return where.AlwaysFalse()
}
