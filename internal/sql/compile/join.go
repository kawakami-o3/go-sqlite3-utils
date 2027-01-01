package compile

import (
	"errors"
	"fmt"
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
)

var (
	errJoin          = errors.New("unsupported: joins")
	errTooManyTables = fmt.Errorf("at most %d tables in a join", bms)
)

// opCoalesce is the coalesce() of List, the columns of that name in several
// tables, that sqlite3 makes for a USING where there is a RIGHT or FULL JOIN.
const opCoalesce parse.Op = -3

// source is one table of a FROM clause (SrcItem).
type source struct {
	tab     *schema.Table // the table, or nil; for a view or subquery, its columns
	tabName string        // the name that qualifies its columns (alias or name)
	// cur is the cursor of tab, and co the co-routine that makes its rows, or
	// nil for a table that is read.
	cur int
	co  *coroutine
	// colsRead are the columns of tab the names resolved so far read, the
	// rowid aside (colUsed).
	colsRead map[int]bool
	// nColUsed is the P4 of OpenRead (colUsed).
	nColUsed int
	sub      *query // the SELECT of a view or subquery, or nil
	// fill is the subroutine that puts the rows of sub in the ephemeral table
	// of cur, or nil.
	fill *subRtn
	// subCorrelated is fg.isCorrelated: sub reads a query around this one.
	subCorrelated bool
	// join is how the table is joined to those to the left of it, and using
	// the columns of its USING, or of its NATURAL JOIN.
	join  parse.JoinType
	using []string
	// exists is fg.fromExists: the table was that of an EXISTS, see existsToJoin.
	exists bool
}

// sources are the tables of the FROM clause, from left to right.
func (s *scope) sources() []*source {
	if s.tab == nil {
		return nil
	}
	return append([]*source{&s.source}, s.rest...)
}

// plainJoin reports whether q can be coded: it is no RIGHT or FULL JOIN.
func (q *query) plainJoin() bool {
	return !slices.ContainsFunc(q.sources(), func(s *source) bool { return s.join&parse.JoinRight != 0 })
}

// left reports whether s is on the right of a LEFT JOIN.
func (s *source) left() bool { return s.join&parse.JoinLeft != 0 }

// outer reports whether s is on the right of an outer join.
func (s *source) outer() bool { return s.join&parse.JoinOuter != 0 }

// accepts is constraintCompatibleWithOuterJoin: whether the term e may choose
// the rows of s. For the table of a LEFT JOIN, only its ON clause does.
func (s *source) accepts(e *parse.Expr) bool {
	return !s.left() || e.Has(parse.FlagOuterON) && e.Join == s.cur
}

// reduceJoin is the outer join strength reduction (tag-select-0220): a LEFT
// JOIN whose row of NULLs the WHERE never lets through is an inner join.
func (q *query) reduceJoin(s *source) {
	if s.left() && impliesNonNullRow(q.where, s.cur) {
		s.join &^= parse.JoinLeft | parse.JoinOuter
		unsetJoinExpr(q.where, s.cur)
	}
}

// impliesNonNullRow is sqlite3ExprImpliesNonNullRow: e is true only if a column
// of the table of cursor cur is not NULL.
func impliesNonNullRow(e *parse.Expr, cur int) bool {
	e = skipCollate(e)
	if e == nil {
		return false
	}
	if e.Op == parse.OpNotNull {
		e = e.Left
	} else {
		for ; e.Op == parse.OpAnd; e = e.Right {
			if impliesNonNullRow(e.Left, cur) {
				return true
			}
		}
	}
	return needsRow(e, cur)
}

// needsRow is impliesNotNullRow: e is NULL if the columns of the table of cursor
// cur are.
func needsRow(e *parse.Expr, cur int) bool {
	if e == nil || e.Has(parse.FlagOuterON) {
		return false
	}
	switch e.Op {
	case parse.OpIsNot, parse.OpIsNull, parse.OpNotNull, parse.OpIs, parse.OpVector, parse.OpFunction, parse.OpTruth, parse.OpCase:
		return false
	case parse.OpColumn:
		return e.Cursor == cur
	case parse.OpAnd, parse.OpOr:
		return needsRow(e.Left, cur) && needsRow(e.Right, cur)
	case parse.OpIn:
		return e.Query == nil && needsRow(e.Left, cur)
	case parse.OpBetween:
		return needsRow(e.Left, cur) || needsRow(e.List[0], cur) && needsRow(e.List[1], cur)
	}
	return needsRow(e.Left, cur) || needsRow(e.Right, cur)
}

// unsetJoinExpr is unsetJoinExpr: the ON clause of the table of cursor cur is
// that of an inner join, and the columns of the table are NULL only if they
// have a NULL. With cur -1, e is no longer part of any ON clause. Like sqlite3,
// it does not look into lists but for arguments.
func unsetJoinExpr(e *parse.Expr, cur int) {
	for ; e != nil; e = e.Right {
		if cur < 0 {
			e.Flags &^= parse.FlagsON
		} else if e.Has(parse.FlagOuterON) && e.Join == cur {
			e.Flags = e.Flags&^parse.FlagsON | parse.FlagInnerON
		}
		if e.Op == parse.OpColumn && e.Cursor == cur {
			e.Flags &^= parse.FlagCanBeNull
		}
		if e.Op == parse.OpFunction {
			for _, x := range e.List {
				unsetJoinExpr(x, cur)
			}
		}
		unsetJoinExpr(e.Left, cur)
	}
}

// columnIndex is sqlite3ColumnIndex: the column called name, or -1.
func (s *source) columnIndex(name string) int {
	return slices.IndexFunc(s.tab.Columns, func(c schema.Column) bool { return parse.EqualName(c.Name, name) })
}

func (s *source) usesColumn(name string) bool {
	return slices.ContainsFunc(s.using, func(u string) bool { return parse.EqualName(u, name) })
}

// columnExpr is a reference to column i.
func (s *source) columnExpr(i int) *parse.Expr {
	e := &parse.Expr{Op: parse.OpID, Column: s.tab.Columns[i].Name, Height: 1}
	s.bindColumn(e, i)
	return e
}

// processJoin is sqlite3ProcessJoin: the ON and USING clauses of q become terms
// of its WHERE. An ambiguous name in USING is left in c.prior.
func (c *compiler) processJoin(q *query) error {
	srcs := q.sources()
	// findColumn is tableAndColumnIndex.
	findColumn := func(tabs []*source, name string) int {
		return slices.IndexFunc(tabs, func(s *source) bool { return s.columnIndex(name) >= 0 })
	}
	and := func(e *parse.Expr) {
		if q.where != nil {
			e = c.newNode(parse.Expr{Op: parse.OpAnd, Left: q.where, Right: e, Pos: q.where.Pos, End: e.End})
		}
		q.where = e
	}
	for i := 1; i < len(srcs); i++ {
		right, left, ref := srcs[i], srcs[:i], q.sel.From[i]
		flag := parse.FlagInnerON
		if right.join&parse.JoinOuter != 0 {
			flag = parse.FlagOuterON
		}
		if right.join&parse.JoinNatural != 0 {
			if ref.On != nil || ref.Using != nil {
				return errors.New("a NATURAL join may not have an ON or USING clause")
			}
			for _, col := range right.tab.Columns {
				if findColumn(left, col.Name) >= 0 {
					right.using = append(right.using, col.Name)
				}
			}
			if c.prior != nil {
				return c.prior
			}
		}
		for _, name := range right.using {
			rightCol, k := right.columnIndex(name), findColumn(left, name)
			if rightCol < 0 || k < 0 {
				return fmt.Errorf("cannot join using column %s - column not present in both tables", name)
			}
			e := left[k].columnExpr(left[k].columnIndex(name))
			if srcs[0].join&parse.JoinLTORJ != 0 && c.prior == nil {
				// Any of the tables on the left may have the row.
				list := []*parse.Expr{e}
				for {
					n := findColumn(left[k+1:], name)
					if n < 0 {
						break
					}
					if k += 1 + n; !left[k].usesColumn(name) {
						c.prior = fmt.Errorf("ambiguous reference to %s in USING()", name)
						break
					}
					list = append(list, left[k].columnExpr(left[k].columnIndex(name)))
				}
				if len(list) > 1 {
					e = &parse.Expr{Op: opCoalesce, List: list, Height: 2}
				}
			} else if right.left() {
				e.Flags |= parse.FlagCanBeNull
			}
			eq := c.newNode(parse.Expr{Op: parse.OpEq, Left: e, Right: right.columnExpr(rightCol)})
			eq.Flags |= flag
			eq.Join = right.cur
			and(eq)
		}
		if ref.On != nil {
			setJoinExpr(ref.On, right.cur, flag)
			and(ref.On)
			q.onToWhere = true
		}
	}
	return c.err
}

// setJoinExpr is sqlite3SetJoinExpr.
func setJoinExpr(e *parse.Expr, cur, flag int) {
	if e == nil {
		return
	}
	e.Flags |= flag
	e.Join = cur
	setJoinExpr(e.Left, cur, flag)
	setJoinExpr(e.Right, cur, flag)
	for _, x := range e.List {
		setJoinExpr(x, cur, flag)
	}
}

// onScope is CheckOnCtx: a FROM clause, and the table whose ON clause is
// checked, or nil.
type onScope struct {
	srcs  []*source
	on    *source
	outer *onScope
}

// checkOn is sqlite3SelectCheckOnClauses: with outer joins, an ON clause may
// not read a table to the right of its own.
func checkOn(q *query) error {
	s := &onScope{srcs: q.sources()}
	if !s.check(q.where) {
		return errors.New("ON clause references tables to its right")
	}
	return nil
}

func (s *onScope) index(cur int) int {
	return slices.IndexFunc(s.srcs, func(t *source) bool { return t.cur == cur })
}

// check reports whether the ON clauses in e are in order.
func (s *onScope) check(e *parse.Expr) bool {
	if e == nil {
		return true
	}
	if s.on == nil && (e.Has(parse.FlagOuterON) || e.Has(parse.FlagInnerON) && s.srcs[0].join&parse.JoinLTORJ != 0) {
		s.on = s.srcs[s.index(e.Join)]
		defer func() { s.on = nil }()
	}
	if e.Op == parse.OpColumn {
		for o := s; o != nil; o = o.outer {
			if i := o.index(e.Cursor); i >= 0 {
				return o.on == nil || i <= o.index(o.on.cur)
			}
		}
		return true
	}
	ok := s.check(e.Left) && s.check(e.Right) && !slices.ContainsFunc(e.List, func(x *parse.Expr) bool { return !s.check(x) })
	if q, isQuery := e.Query.(*query); ok && isQuery {
		q.eachQuery(0, func(q *query, _ int) {
			in := s
			if srcs := q.sources(); srcs != nil {
				in = &onScope{srcs: srcs, outer: s}
			}
			q.eachExpr(func(e *parse.Expr) { ok = ok && in.check(e) })
		})
	}
	return ok
}
