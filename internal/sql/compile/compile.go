// Package compile generates VDBE programs from parsed statements, emitting
// the same opcodes in the same order as sqlite3 3.54.1.
package compile

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// Limits at sqlite3's default values: SQLITE_MAX_COLUMN and
// SQLITE_MAX_EXPR_DEPTH.
const (
	maxColumns   = 2000
	maxExprDepth = 1000
)

var errTooDeep = fmt.Errorf("Expression tree is too large (maximum depth %d)", maxExprDepth)

type compiler struct {
	// multiWrite is Parse.isMultiWrite: the statement may change more
	// than one row (sqlite3MultiWrite, or sqlite3BeginWriteOperation with
	// setStatement).
	multiWrite bool
	sch        *schema.Schema
	// scope is that of the SELECT being resolved or coded, query that SELECT
	// while it is coded, or nil, and outer the names of the statement around
	// it when it is a subquery in an expression, or nil.
	scope
	query *query
	outer *outerNames
	// While names are resolved, height is that of the expressions around
	// (Parse.nHeight), and prior the last error in them.
	height int
	prior  error
	// queryLoop estimates how often the code being generated runs
	// (Parse.nQueryLoop).
	queryLoop int
	readsDB   bool // the statement reads a table or view
	analyzed  bool // the database has ANALYZE statistics
	writes    bool // the statement writes the database (writeMask)

	ops           []vdbe.Op
	nMem          int
	labels        []int
	consts        []constExpr
	okConstFactor bool
	err           error
	// nTab is the number of cursors allocated (pParse->nTab).
	nTab int
	// unsupported is a refusal found while coding, returned once coding
	// has found no error.
	unsupported error
	// lateRefusal is the refusal of a statement whose coding goes on for
	// the errors sqlite3 reports: one on a table with indexes, coded as
	// for a table without them, or on a view with triggers; see settle.
	lateRefusal error
	// fnRefusal is the refusal of a statement that calls a function this
	// package cannot run; coding goes on for the errors, see settle.
	fnRefusal error
	// views are the views resolved so far, see newViewInfo.
	views map[*schema.Table]*viewInfo
	// numSelects is nSelect, and inSubs the subroutines of IN (SELECT ...)
	// coded, see findInSub.
	numSelects int
	inSubs     []*inSub
	// subRows are the estimated rows of the views and subqueries coded, by their
	// table, which the uses of a view share (nRowLogEst).
	subRows map[*schema.Table]int
	// withinRJ counts the subroutines of RIGHT JOINs around the code
	// (withinRJSubrtn), see whereLevel.rj.
	withinRJ int
	// rows are the co-routines of VALUES, by the SELECT of their first row.
	rows map[*parse.Select]rowSource
	// with are the WITH clauses whose names are visible, and inCTE is set in the
	// SELECT of one of their tables.
	with  *withScope
	inCTE bool
	// cursors are those of the FROM clauses, see assignCursors.
	cursors map[*parse.TableRef]int
	// selfRef is set while an expression in the definition of an index is
	// coded, and regRow is the register of the rowid of the row it is for,
	// with the columns after it, or 0 for the row of a cursor (iSelfTab).
	selfRef bool
	regRow  int
	temps   tempRange
	// partial are the columns that are constant by the WHERE of a partial index
	// (pIdxPartExpr).
	partial []partialColumn
	// indexed are the expressions that an index has the value of (pIdxEpr), and
	// exprsOf what indexExprs has resolved.
	indexed []indexedExpr
	exprsOf map[*schema.Index][]*parse.Expr
	// recursive is the table of each term of a FROM clause that reads the
	// recursive common table expression it is in.
	recursive map[*parse.TableRef]*schema.Table
}

// scope is the FROM clause of a SELECT: its first table, and the others.
type scope struct {
	source
	rest   []*source
	inView bool // the SELECT is part of a view (EP_FromDDL)
}

// Select compiles a SELECT. The layout follows sqlite3Select for a simple
// query, with sqlite3WhereBegin / sqlite3WhereEnd around the result row:
//
//	Init → [constant WHERE terms] → OpenRead → (Rewind | Seek…) → [WHERE terms]
//	→ [result columns] → ResultRow → [Next] → Halt → [Transaction]
//	→ [factored constants] → Goto 1
func Select(s *parse.Select, sch *schema.Schema) (*vdbe.Program, error) {
	coll, sole := soleUnknownCollation(s)
	c := &compiler{okConstFactor: true, analyzed: sch.Analyzed()}
	prog, err := c.selectStmt(s, sch)
	return c.settle(coll, sole, prog, err)
}

func (c *compiler) selectStmt(s *parse.Select, sch *schema.Schema) (*vdbe.Program, error) {
	initAddr := c.emit(vdbe.Op{Opcode: vdbe.OpInit})
	if err := c.codeCoroutines(s.Coroutines); err != nil {
		return nil, err
	}
	names, err := c.selectBody(s, sch, &selDest{})
	if err != nil {
		return nil, err
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpHalt})
	c.ops[initAddr].P2 = c.addr()
	if c.readsDB {
		c.emit(vdbe.Op{Opcode: vdbe.OpTransaction, P3: int(sch.Cookie), P4: 0, P5: 1})
	}
	if err := c.finishCoding(initAddr); err != nil {
		return nil, err
	}
	if c.unsupported != nil {
		return nil, c.unsupported
	}
	prog := c.program(max(c.nTab, 1))
	prog.Columns = names
	return prog, nil
}

// finishCoding is the end of sqlite3FinishCoding: the factored constants,
// then the jump back to the start.
func (c *compiler) finishCoding(initAddr int) error {
	if c.err != nil {
		return c.err
	}
	c.okConstFactor = false
	for _, k := range c.consts {
		c.code(k.e, k.reg)
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: initAddr + 1})
	if c.err != nil {
		return c.err
	}
	// A refusal found while coding comes after the errors.
	return c.unsupported
}

// query is a SELECT: its FROM clause, and its clauses once expand has read
// them and resolveNames has resolved their names.
type query struct {
	sel *parse.Select
	// prior is the query to the left of sel.Op in a compound SELECT, or nil.
	// arm is SF_Compound: the query is one of a compound SELECT.
	prior *query
	arm   bool
	// iLimit and iOffset are the LIMIT counters that the arms of a compound
	// SELECT share, once the first one has set them, or 0.
	iLimit, iOffset int
	// fixed is the LIMIT of a recursive common table expression, which its last
	// query is planned with (SF_FixedLimit), or nil.
	fixed *parse.Expr
	scope
	nRow int // nSelectRow: estimated rows, once coded
	// correlated is SF_Correlated: the query reads one around it.
	correlated bool
	// onToWhere is SF_OnToWhere: where has the terms of an ON clause.
	onToWhere bool
	// id is selId, see findInSub. clonedIn is SF_ClonedRhsIn: the query is
	// that of an IN that is tested in a subquery of FROM too.
	id       int
	clonedIn bool
	// complex is SF_ComplexResult: a result column calls a function or has a
	// subquery.
	complex bool
	// pushed is SF_PushDown: the query around this one, in FROM, has added to
	// its WHERE or left out columns.
	pushed bool

	distinct bool
	limit    *parse.Expr
	cols     []parse.ResultColumn // with * expanded
	nested   []nestedColumn       // what cols are in a join in parentheses, or nil
	where    *parse.Expr
	terms    []orderTerm // ORDER BY, or nil
	group    []orderTerm // GROUP BY, or nil
	having   *parse.Expr
	resolved bool // SF_Resolved
	// converted is SF_Converted: q is the SELECT * of selectAll.
	converted bool
	// isAgg is SF_Aggregate: a GROUP BY, or an aggregate in the result.
	isAgg bool
	// needsOrder is SF_OrderByReqd: the result has an aggregate that may
	// depend on the order of the rows.
	needsOrder bool
	// minMaxAgg is SF_MinMaxAgg: the result has a min() or max().
	minMaxAgg bool
}

// eachExpr calls f for each expression of the query.
func (q *query) eachExpr(f func(e *parse.Expr)) {
	for _, rc := range q.cols {
		f(rc.Expr)
	}
	f(q.where)
	for _, t := range q.group {
		f(t.e)
	}
	f(q.having)
	for _, t := range q.terms {
		f(t.e)
	}
}

// eachQuery calls f for q, for the queries in its FROM and for those to the left
// of it in a compound SELECT, in the order of sqlite3WalkSelect. depth is that
// of q; those in FROM are a level below.
func (q *query) eachQuery(depth int, f func(q *query, depth int)) {
	for ; q != nil; q = q.prior {
		f(q, depth)
		for _, src := range q.sources() {
			src.sub.eachQuery(depth+1, f)
		}
	}
}

// first is the first query of the compound SELECT q, whose result columns give
// it its names.
func (q *query) first() *query {
	for q.prior != nil {
		q = q.prior
	}
	return q
}

// resolveSelect is sqlite3SelectPrep: the names of a SELECT, and of the views
// and subqueries it reads, are resolved. A FROM table already set in c.tab (a
// view's, see viewInfo) is used as it is.
func (c *compiler) resolveSelect(s *parse.Select, sch *schema.Schema) (*query, error) {
	c.sch = sch
	q, err := c.expand(s)
	if err = cmp.Or(err, c.prior); err != nil {
		return nil, err
	}
	if err := c.resolveNames(q); err != nil {
		return nil, err
	}
	c.addTypes(q)
	return q, c.err
}

// enter makes q the SELECT that is resolved or coded.
func (c *compiler) enter(q *query) { c.scope = q.scope }

// expand is expandOne for s and the SELECTs to the left of it.
func (c *compiler) expand(s *parse.Select) (*query, error) {
	converted := !c.inView && !c.inCTE && orderedByCollate(s)
	if converted {
		s = selectAll(s)
	}
	defer func(w *withScope) { c.with = w }(c.with)
	c.pushWith(s.With)
	last, err := c.expandOne(s)
	if err == nil {
		last.converted = converted
	}
	if err != nil || s.Prior == nil {
		return last, err
	}
	last.arm = true
	for q := last; q.sel.Prior != nil; q = q.prior {
		c.scope = scope{inView: last.inView}
		if q.prior, err = c.expandOne(q.sel.Prior); err != nil {
			return nil, err
		}
		q.prior.arm = true
	}
	return last, nil
}

// expandOne is selectExpander: it finds the FROM tables, after expanding a view's
// SELECT or a subquery, and replaces * in the result by the columns. Then it
// expands the subqueries in the expressions. An error in a * is left in c.prior:
// sqlite3 goes on, and another may replace it.
func (c *compiler) expandOne(s *parse.Select) (*query, error) {
	q := &query{sel: s, scope: c.scope, distinct: s.Distinct, limit: s.Limit, where: s.Where, having: s.Having}
	q.colsRead = map[int]bool{}
	if q.id = s.ID; q.inView || s.NumSelects == nil {
		// The SELECTs of a view, and one not parsed, get new numbers.
		c.numSelects++
		q.id = c.numSelects
	} else if c.numSelects == 0 {
		c.numSelects = *s.NumSelects
	}
	if q.tab != nil {
		q.cur = c.nTab
		c.nTab++
	} else {
		q.cur = -1
		c.assignCursors(s.From)
		for i, f := range s.From {
			src := &q.source
			if i > 0 {
				src = &source{colsRead: map[int]bool{}}
				q.rest = append(q.rest, src)
			}
			src.cur = c.cursors[f]
			src.join, src.using = f.Join, slices.Clone(f.Using)
			if err := c.fromTable(src, f, q.inView); err != nil {
				return nil, err
			}
		}
	}
	if c.prior != nil {
		return nil, c.prior
	}
	if err := c.processJoin(q); err != nil {
		return nil, err
	}
	s.Where = q.where
	c.enter(q)
	q.complex = slices.ContainsFunc(s.Columns, func(rc parse.ResultColumn) bool {
		return hasFunc(rc.Expr) || rc.Expr != nil && rc.Expr.Has(parse.FlagSubquery)
	})
	q.cols = c.expandColumns(q)
	// SQLITE_MAX_COLUMN, after * is expanded.
	if len(q.cols) > maxColumns {
		return nil, fmt.Errorf("too many columns in result set")
	}
	var err error
	s.EachExpr(func(e *parse.Expr) {
		e.EachSubquery(func(e *parse.Expr) {
			if err != nil {
				return
			}
			c.scope = scope{inView: q.inView}
			var sub *query
			if sub, err = c.expand(e.Query.(*parse.Select)); err == nil {
				e.Query = sub
			}
		})
	})
	return q, err
}

// fromTable finds the table, view or subquery f for src. inView is that of its
// query.
func (c *compiler) fromTable(src *source, f *parse.TableRef, inView bool) error {
	expandSub := func(s *parse.Select, inView bool) (err error) {
		c.scope = scope{inView: inView}
		src.sub, err = c.expand(s)
		return cmp.Or(err, c.prior)
	}
	if f.Sub != nil {
		if f.Coroutine {
			rows := c.rows[f.Sub]
			src.sub, src.co = rows.q, rows.co
		} else if err := expandSub(f.Sub, inView); err != nil {
			return err
		}
		names := viewColumnNames(src.sub.first().cols, src.sub.nested)
		// The name of the table is no schema's.
		src.tab, src.tabName = viewTable("", names), f.Alias
		if f.Alias == "" {
			switch sel := src.sub.sel; {
			case sel.Nested:
				src.tabName = fmt.Sprintf("(join-%d)", src.sub.id)
			case sel.MultiValue:
				src.tabName = "0-ROW VALUES CLAUSE"
			default:
				src.tabName = fmt.Sprintf("(subquery-%d)", src.sub.id)
			}
		}
		return nil
	}
	if t := c.recursive[f]; t != nil {
		src.tab, src.tabName, src.recursive = t, cmp.Or(f.Alias, f.Name), true
		return nil
	}
	if t, in := c.findCTE(f); t != nil {
		return c.fromCTE(src, f, t, in, inView)
	}
	// The temp schema exists in every connection, holding no tables
	// until one is created; it is not implemented.
	switch n := parse.FoldName(f.Name); {
	case n == "sqlite_temp_master" || n == "sqlite_temp_schema",
		parse.EqualName(f.Schema, "temp") && (n == "sqlite_master" || n == "sqlite_schema"):
		return fmt.Errorf("unsupported: the temp schema")
	}
	if f.Schema != "" && !parse.EqualName(f.Schema, "main") {
		return fmt.Errorf("no such table: %s.%s", f.Schema, f.Name)
	}
	t, ok := c.sch.Table(f.Name)
	if !ok {
		if f.Schema != "" {
			return fmt.Errorf("no such table: %s.%s", f.Schema, f.Name)
		}
		return fmt.Errorf("no such table: %s", f.Name)
	}
	src.tabName = cmp.Or(f.Alias, t.Name)
	if t.IsView {
		// The errors of the view's SELECT come first.
		if c.views == nil {
			c.views = map[*schema.Table]*viewInfo{}
		}
		if c.views[t] == nil && c.prior != nil {
			return c.prior
		}
		v, err := newViewInfo(t, c.sch, c.views)
		if err != nil {
			return err
		}
		if v == nil {
			return t.Unsupported
		}
		src.tab = v.tab
		// The names of a WITH around the view are not visible in it.
		defer func(w *withScope) { c.with = w }(c.with)
		c.with = nil
		// An error before it does not end the search for the other tables.
		if err := expandSub(v.parse(), true); c.prior == nil {
			return err
		}
		return nil
	}
	src.tab = t
	return t.Unsupported
}

// resolveNames is resolveSelectStep: resolveOne for q and the queries to the
// left of it.
func (c *compiler) resolveNames(q *query) error {
	for p, next := q, (*query)(nil); p != nil; p, next = p.prior, p {
		if err := c.resolveOne(p); err != nil {
			return err
		}
		if next != nil && len(p.cols) != len(next.cols) {
			if next.sel.Values {
				return parse.ErrValuesTerms
			}
			return fmt.Errorf("SELECTs to the left and right of %s do not have the same number of result columns", next.sel.Op)
		}
		if p.onToWhere {
			if err := checkOn(p); err != nil {
				return err
			}
		}
	}
	if q.prior != nil && q.sel.OrderBy != nil {
		return c.resolveCompoundOrderBy(q)
	}
	return nil
}

// resolveOne resolves the names of q alone: LIMIT and OFFSET, the FROM subqueries, the
// result columns, HAVING and WHERE, which may refer to their aliases, then
// ORDER BY and GROUP BY.
func (c *compiler) resolveOne(q *query) error {
	q.resolved = true
	c.enter(q)
	if err := c.resolveLimit(q.limit); err != nil {
		return err
	}
	for _, src := range q.sources() {
		if src.sub == nil {
			continue
		}
		nRef := c.outer.refs()
		if c.outer != nil {
			c.outer.nested++
		}
		if q.converted {
			src.sub.sel.OrderBy = q.sel.OrderBy
		}
		if err := c.resolveNames(src.sub); err != nil {
			return err
		}
		if q.converted {
			// The terms are column numbers now.
			q.sel.OrderBy = slices.Clone(q.sel.OrderBy)
			for i, t := range src.sub.terms {
				q.sel.OrderBy[i].Expr = t.e
			}
			src.sub.terms, src.sub.sel.OrderBy = nil, nil
		}
		if c.outer != nil {
			c.outer.nested--
		}
		src.subCorrelated = c.outer.refs() > nRef
	}
	c.enter(q)
	// sqlite3ResolveExprNames and sqlite3ResolveExprListNames check each
	// expression's height first (it matters for a CAST, whose height the
	// parser does not check).
	res := &resolver{c: c, allowAgg: true}
	for _, rc := range q.cols {
		if err := res.resolveChecked(rc.Expr); err != nil {
			return err
		}
	}
	q.isAgg = q.sel.GroupBy != nil || res.hasAgg
	q.needsOrder, q.minMaxAgg = res.orderAgg, res.minMaxAgg
	if q.having != nil && !q.isAgg {
		return fmt.Errorf("HAVING clause on a non-aggregate query")
	}
	for _, e := range []*parse.Expr{q.having, q.where} {
		if e == nil {
			continue
		}
		r := &resolver{c: c, inWhere: e == q.where, results: q.cols, allowAgg: q.isAgg}
		if err := r.resolveChecked(e); err != nil {
			return err
		}
	}
	var err error
	// The ORDER BY of a compound SELECT is not that of its last one.
	if len(q.sel.OrderBy) > 0 && q.prior == nil {
		if q.terms, err = c.resolveOrderBy(q.sel.OrderBy, q.cols); err != nil {
			return err
		}
	}
	if len(q.sel.GroupBy) > 0 {
		if q.group, err = c.resolveGroupBy(q.sel.GroupBy, q.cols); err != nil {
			return err
		}
	}
	return nil
}

// selectBody codes a SELECT from after Init to the end of its loop and
// returns the result column names. The rows go to d.
func (c *compiler) selectBody(s *parse.Select, sch *schema.Schema, d *selDest) ([]string, error) {
	q, err := c.resolveSelect(s, sch)
	if err != nil {
		return nil, err
	}
	// sqlite3GenerateColumnNames.
	var names []string
	for i, rc := range q.first().cols {
		names = append(names, cmp.Or(columnName(rc), fmt.Sprintf("column%d", i+1)))
	}
	if err := c.codeQuery(q, d); err != nil {
		return nil, err
	}
	return names, c.err
}

// codeQuery is the rest of sqlite3Select, for a SELECT whose names are
// resolved.
func (c *compiler) codeQuery(q *query, d *selDest) error {
	if d.kind == destExists || d.distinct() {
		q.terms, q.distinct = nil, false // IgnorableDistinct
	}
	if q.prior != nil {
		return c.codeCompound(q, d)
	}
	if err := c.flatten(q); err != nil {
		return err
	}
	if q.prior != nil {
		return c.codeCompound(q, d) // flatten made it one
	}
	if d.kind == destExists || d.kind >= destFifo {
		q.terms = nil // IgnorableOrderby
	}
	c.existsToJoin(q, q.where)
	for _, src := range q.sources() {
		if err := c.checkIndexes(q, src, q.distinct); err != nil {
			return err
		}
	}
	if q.where != nil && q.where.Op == parse.OpAnd {
		c.propagateConstants(q)
	}
	c.countOfView(q)
	for _, src := range q.sources() {
		src.nColUsed = colUsed(q, src.cur)
	}
	for i, src := range q.sources() {
		if src.sub != nil && src.co == nil {
			if err := c.codeSub(q, i); err != nil {
				return err
			}
		}
	}
	c.enter(q)
	c.query = q

	o := &selOut{cols: q.cols, dest: d}
	// A DISTINCT whose result columns are the ORDER BY terms becomes a
	// GROUP BY (tag-select-0500).
	distinct, distinctGroup := q.distinct, false
	if distinct && !q.isAgg && sameAsOrderBy(q.cols, q.terms) {
		distinct, distinctGroup = false, true
		for i, rc := range q.cols {
			q.group = append(q.group, orderTerm{e: rc.Expr.Copy(), col: i + 1})
		}
		q.isAgg = true
	}

	// The sorting index (tag-select-0600), the LIMIT counters, and the
	// sorter in place of the index without a LIMIT.
	if q.terms != nil {
		ki := c.keyInfo(q.terms)
		o.sort = &sortCtx{terms: q.terms, cursor: c.nTab}
		c.nTab++
		o.sort.addrIndex = c.emit(vdbe.Op{Opcode: vdbe.OpOpenEphemeral, P1: o.sort.cursor,
			P2: len(q.terms) + 1 + len(q.cols), P4: ki})
	}
	isTable := d.open
	c.openTable(d, len(q.cols))
	if isTable && q.nested != nil {
		q.dropUnused()
		o.cols = q.cols
	}
	iEnd := c.newLabel()
	q.nRow = 320
	limit := q.limit
	if q.iLimit != 0 {
		limit = nil // no SF_FixedLimit
	}
	if limit != nil {
		q.iLimit, q.iOffset = c.computeLimit(limit, iEnd)
	}
	if q.fixed != nil {
		limit = q.fixed
	}
	if n, ok := fixedLimit(limit); ok {
		q.nRow = n
	}
	o.iLimit, o.iOffset = q.iLimit, q.iOffset
	if o.sort != nil && o.iLimit == 0 {
		c.ops[o.sort.addrIndex].Opcode = vdbe.OpSorterOpen
		o.sort.useSorter = true
	}

	// The DISTINCT index (tag-select-0680).
	var dterms []orderTerm
	if distinct {
		for _, rc := range q.cols {
			dterms = append(dterms, orderTerm{e: rc.Expr})
		}
		if len(dterms) == len(q.terms) {
			// sqlite3CopySortOrder, tried for DISTINCT as GROUP BY, stays.
			for i, t := range q.terms {
				dterms[i].flags = t.flags & vdbe.OrderDesc
			}
		}
		o.dist = &distinctCtx{cursor: c.nTab, kind: distinctUnordered}
		c.nTab++
		o.dist.addr = c.emit(vdbe.Op{Opcode: vdbe.OpOpenEphemeral, P1: o.dist.cursor, P4: c.keyInfo(dterms), P5: btreeUnordered})
	}

	var ok bool
	if q.isAgg {
		q.nRow = min(q.nRow, 66)
		if q.group == nil {
			q.nRow = 0
		}
		ok = c.aggregate(q, o, distinctGroup)
	} else {
		ok = c.plainSelect(q, o, limit, dterms)
	}
	if !ok {
		return c.err
	}
	if o.sort != nil {
		c.generateSortTail(o.sort, o)
	}
	c.resolveLabel(iEnd)
	return c.err
}

// beginWhere is the first part of sqlite3WhereBegin: the clause split and
// analyzed. It returns nil if the statement has an error so far, with
// which sqlite3WhereBegin gives up.
func (c *compiler) beginWhere(where *parse.Expr) *whereClause {
	w := c.newWhere()
	if len(w.tabs) > bms {
		c.fail(errTooManyTables)
		return nil
	}
	if where != nil {
		w.split(where)
		if err := w.analyzeAll(); err != nil {
			c.fail(err)
		}
	}
	if c.err != nil {
		return nil
	}
	return w
}

// plainSelect codes the loop of a query without aggregates and GROUP BY
// (tag-select-0700). It reports false if sqlite3 stops at an error.
func (c *compiler) plainSelect(q *query, o *selOut, limit *parse.Expr, dterms []orderTerm) bool {
	w := c.beginWhere(q.where)
	if w == nil {
		return false
	}
	pl := c.plan(w, planReq{orderBy: q.terms, limit: limit, nCols: len(q.cols), distinct: dterms, results: q.cols})
	if pl.nRowOut < q.nRow {
		if q.nRow = pl.nRowOut; o.dest.distinct() {
			q.nRow -= 30
		}
	}
	if o.dist != nil {
		o.dist.kind = pl.distinct
	}
	if o.sort != nil {
		if pl.nOBSat == len(q.terms) {
			c.toNoop(o.sort.addrIndex)
			o.sort = nil
		} else {
			o.sort.nOBSat = pl.nOBSat
		}
	}
	l := c.whereBegin(w, pl, whereFlags{}, 0)
	if l == nil {
		return false
	}
	if o.sort != nil && pl.inner && !l.inner().src.right() {
		o.sort.full = l.inner().nxt // sqlite3WhereOrderByLimitOptLabel
	}
	c.innerLoop(o, l.cont, l.brk)
	c.whereEnd(l)
	return true
}

// selOut is where the rows of a SELECT go: through DISTINCT, ORDER BY and
// LIMIT to dest.
type selOut struct {
	cols            []parse.ResultColumn
	sort            *sortCtx     // nil without an ORDER BY, or with one the loop satisfies
	dist            *distinctCtx // nil without a DISTINCT
	dest            *selDest
	iLimit, iOffset int
	// obCol is the ORDER BY term (from 1) that holds each result column in
	// the sorter, or 0.
	obCol []int
}

// selDest is SelectDest: where the rows of a SELECT go.
type selDest struct {
	kind destKind
	// parm is iSDParm: the register with the return address of the
	// co-routine, or the first one of the result of a subquery.
	parm int
	// base is iSdst: the first register of a row, allocated if 0.
	base int
	// aff are the affinities of the columns for destSet (zAffSdst), and bloom
	// the register of its Bloom filter, or 0.
	aff   string
	bloom int
	// open is set for a destTable whose table is yet to be opened
	// (SRT_EphemTab).
	open bool
	// unique is set for a distinct one whose rows are known to be new.
	unique bool
	// order is the ORDER BY of a destQueue or destDistQueue (pOrderBy).
	order []orderTerm
}

// distinct reports whether d keeps each row once.
func (d *selDest) distinct() bool { return d.kind == destDistFifo || d.kind == destDistQueue }

// openTable opens the table of n columns that d is, if it is not open yet.
func (c *compiler) openTable(d *selDest, n int) {
	if d.open {
		c.emit(vdbe.Op{Opcode: vdbe.OpOpenEphemeral, P1: d.parm, P2: n})
		d.open = false
	}
}

type destKind int

const (
	destOutput    destKind = iota // SRT_Output: a ResultRow
	destCoroutine                 // SRT_Coroutine
	destMem                       // SRT_Mem: the one row stays in the registers
	destExists                    // SRT_Exists: 1 in parm if there is a row
	destSet                       // SRT_Set: a key of the ephemeral index of cursor parm
	destTable                     // SRT_Table: a row of the ephemeral table of cursor parm
	destFifo                      // SRT_Fifo: as destTable, in any order
	destDistFifo                  // SRT_DistFifo: as destFifo, if the ephemeral index of cursor parm+1 has no such row
	destQueue                     // SRT_Queue: a row of the ephemeral index of cursor parm, by order
	destDistQueue                 // SRT_DistQueue: as destQueue, with the index of destDistFifo
)

// codeRow hands on the row of n columns in d.base.
func (c *compiler) codeRow(d *selDest, n int) {
	switch d.kind {
	case destOutput:
		c.emit(vdbe.Op{Opcode: vdbe.OpResultRow, P1: d.base, P2: n})
	case destCoroutine:
		c.emit(vdbe.Op{Opcode: vdbe.OpYield, P1: d.parm})
	case destExists:
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P1: 1, P2: d.parm})
	case destSet:
		r := c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: d.base, P2: n, P3: r, P4: d.aff})
		c.emit(vdbe.Op{Opcode: vdbe.OpIdxInsert, P1: d.parm, P2: r, P3: d.base, P4: n})
		if d.bloom != 0 {
			c.emit(vdbe.Op{Opcode: vdbe.OpFilterAdd, P1: d.bloom, P3: d.base, P4: n})
		}
	case destQueue, destDistQueue:
		c.queueRow(d, n)
	case destTable, destFifo, destDistFifo:
		r := c.newReg()
		c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: d.base, P2: n, P3: r})
		found := -1
		if d.kind == destDistFifo {
			if !d.unique {
				found = c.emit(vdbe.Op{Opcode: vdbe.OpFound, P1: d.parm + 1, P3: d.base, P4: n})
			}
			c.emit(vdbe.Op{Opcode: vdbe.OpIdxInsert, P1: d.parm + 1, P2: r, P3: d.base, P4: n})
		}
		c.insertRow(d, r)
		if found >= 0 {
			c.jumpHere(found)
		}
	case destMem:
		if d.base != d.parm {
			c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: d.base, P2: d.parm, P3: n - 1})
		}
	}
}

// insertRow adds the record in register r to the table of d.
func (c *compiler) insertRow(d *selDest, r int) {
	id := c.newReg()
	c.emit(vdbe.Op{Opcode: vdbe.OpNewRowid, P1: d.parm, P2: id})
	c.emit(vdbe.Op{Opcode: vdbe.OpInsert, P1: d.parm, P2: r, P3: id, P5: vdbe.FlagAppend})
}

// innerLoop is selectInnerLoop: the code for one row of the result, which
// jumps to cont to go on to the next row and to brk to end the query.
func (c *compiler) innerLoop(o *selOut, cont, brk int) {
	sort, dist, cols := o.sort, o.dist, o.cols
	if sort == nil && dist == nil {
		c.codeOffset(o.iOffset, cont)
	}
	base := o.dest.base
	nPrefixReg := 0
	if base == 0 {
		if sort != nil {
			nPrefixReg = len(sort.terms)
			if !sort.useSorter {
				nPrefixReg++
			}
			c.nMem += nPrefixReg
		}
		base = c.nMem + 1
		c.nMem += len(cols)
	}
	o.dest.base = base
	// With a sort and no DISTINCT, a result column that an ORDER BY term in
	// the sorter key copies is not loaded (SQLITE_ECEL_OMITREF): the key
	// holds it. For a table, the sorter has its records.
	obCol, table := make([]int, len(cols)), o.dest.kind >= destTable
	o.obCol = obCol
	if sort != nil && dist == nil && !table {
		for i, t := range sort.terms[sort.nOBSat:] {
			if t.col > 0 {
				obCol[t.col-1] = i + 1
			}
		}
	}
	nData := 0
	for _, k := range obCol {
		if k == 0 {
			nData++
		}
	}
	loadRow := func() {
		k := 0
		for i, rc := range cols {
			if obCol[i] > 0 {
				continue
			}
			if in := c.codeTarget(rc.Expr, base+k); in != base+k {
				if o.dest.kind == destSet || table { // no SQLITE_ECEL_DUP
					c.emit(vdbe.Op{Opcode: vdbe.OpSCopy, P1: in, P2: base + k})
				} else {
					c.copyMerged(in, base+k)
				}
			}
			k++
		}
	}
	// With all result columns loaded, the ORDER BY terms that copy one copy its
	// register (SQLITE_ECEL_REF).
	regOrig := 0
	if o.dest.kind == destExists {
		// The values are not needed.
	} else if sort != nil && dist == nil && !table && o.iLimit != 0 && nPrefixReg > 0 {
		sort.deferred = loadRow
	} else {
		loadRow()
		if nData == len(cols) {
			regOrig = base
		}
	}
	if dist != nil {
		var exprs []*parse.Expr
		for _, rc := range cols {
			exprs = append(exprs, rc.Expr)
		}
		c.codeDistinct(dist, cont, exprs, base)
		c.fixDistinct(dist)
		if sort == nil {
			c.codeOffset(o.iOffset, cont)
		}
	}
	switch {
	case sort != nil && table:
		r := c.nMem + nPrefixReg + 1
		c.nMem = r
		c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: base, P2: len(cols), P3: r})
		c.pushOntoSorter(sort, r, base, 1, nPrefixReg, o.iLimit, o.iOffset)
	case sort != nil:
		c.pushOntoSorter(sort, base, regOrig, nData, nPrefixReg, o.iLimit, o.iOffset)
		if o.dest.kind == destMem {
			o.dest.parm = base
		}
		o.dest.bloom = 0 // the filter stays empty
	default:
		c.codeRow(o.dest, len(cols))
	}
	if sort == nil && o.iLimit != 0 {
		c.emit(vdbe.Op{Opcode: vdbe.OpDecrJumpZero, P1: o.iLimit, P2: brk})
	}
}

// colUsed is the P4 of OpenRead for the table of cursor cur, from its colUsed
// mask (set as names are resolved): one more than the highest column read, the
// rowid not counting.
func colUsed(q *query, cur int) int {
	n := 0
	q.eachExpr(func(e *parse.Expr) {
		eachColumn(e, cur, true, func(col int) { n = max(n, col+1) })
	})
	return n
}

// checkIndexes refuses the query q, which reads src, if src has an index whose
// definition is not supported, and with statistics, whose costs plan does not
// know, if sqlite3 might use an index: a partial one or one on expressions, one
// that holds every column the query reads (a covering index scan), one with a
// column the WHERE clause mentions
// (maybe a skip-scan over the columns before it), or one with a column that
// orders the rows.
func (c *compiler) checkIndexes(q *query, src *source, distinct bool) error {
	if len(src.tab.Indexes) == 0 {
		return nil
	}
	for _, ix := range src.tab.Indexes {
		if _, err := c.indexExprs(src.tab, ix); ix.Opaque || err != nil {
			return fmt.Errorf("unsupported: query on table %s, which has an index on expressions or with a WHERE that is not supported", src.tab.Name)
		}
	}
	if !c.analyzed {
		return nil
	}
	if slices.ContainsFunc(src.tab.Indexes, func(ix *schema.Index) bool { return ix.Exprs != nil }) {
		return fmt.Errorf("unsupported: query on table %s, which has an index on expressions, with ANALYZE statistics", src.tab.Name)
	}
	used := map[string]bool{}
	var walk func(e *parse.Expr, inWhere bool)
	whereCols := map[string]bool{}
	walk = func(e *parse.Expr, inWhere bool) {
		eachNode(e, true, func(e *parse.Expr) bool {
			switch {
			case e.Op != parse.OpColumn || e.Cursor != src.cur:
			case e.ColIdx >= 0:
				n := parse.FoldName(src.tab.Columns[e.ColIdx].Name)
				used[n] = true
				if inWhere {
					whereCols[n] = true
				}
			case inWhere && src.tab.RowidAlias >= 0:
				// The rowid is the INTEGER PRIMARY KEY column, which an index
				// may name.
				whereCols[parse.FoldName(src.tab.Columns[src.tab.RowidAlias].Name)] = true
			}
			return true
		})
	}
	for _, rc := range q.cols {
		walk(rc.Expr, false)
	}
	walk(q.where, true)
	// Terms of HAVING may move to WHERE.
	walk(q.having, true)
	// The ORDER BY columns: read (for a covering index), and a column of
	// any index may let sqlite3 scan that index in order.
	orderCols := map[string]bool{}
	ordered := func(e *parse.Expr) {
		if x := skipCollateAndLikely(e); x.Op == parse.OpColumn && x.Cursor == src.cur && x.ColIdx >= 0 {
			orderCols[parse.FoldName(src.tab.Columns[x.ColIdx].Name)] = true
		}
	}
	for _, t := range slices.Concat(q.terms, q.group) {
		walk(t.e, false)
		ordered(t.e)
	}
	// So may the argument of min(), max() and a DISTINCT aggregate.
	q.eachExpr(func(e *parse.Expr) {
		eachNode(e, true, func(e *parse.Expr) bool {
			if e.Has(parse.FlagAgg) {
				for _, a := range e.List {
					ordered(a)
				}
			}
			return true
		})
	})
	// With DISTINCT, the result columns too: a UNIQUE index over them makes
	// the DISTINCT redundant (isDistinctRedundant), and an index on one may
	// be scanned in order for it (WHERE_DISTINCTBY).
	if distinct {
		for _, rc := range q.cols {
			ordered(rc.Expr)
		}
	}
	for _, ix := range src.tab.Indexes {
		in := map[string]bool{}
		for _, n := range ix.Columns {
			in[parse.FoldName(n)] = true
		}
		covering := true
		for n := range used {
			if !in[n] {
				covering = false
			}
		}
		mentioned := false
		for _, n := range ix.Columns {
			mentioned = mentioned || whereCols[parse.FoldName(n)]
		}
		ordered := false
		for _, n := range ix.Columns {
			ordered = ordered || orderCols[parse.FoldName(n)]
		}
		if covering || mentioned || ordered || ix.Where != nil {
			c.refuseAfterErrors(fmt.Errorf("unsupported: query on table %s that could use one of its indexes", src.tab.Name))
			return nil
		}
	}
	return nil
}

func isJump(op vdbe.Opcode) bool {
	switch op {
	case vdbe.OpGoto, vdbe.OpRewind, vdbe.OpNext, vdbe.OpEq, vdbe.OpNe, vdbe.OpLt,
		vdbe.OpLe, vdbe.OpGt, vdbe.OpGe, vdbe.OpIsNull, vdbe.OpNotNull, vdbe.OpIf,
		vdbe.OpIfNot, vdbe.OpSeekRowid, vdbe.OpSeekGE, vdbe.OpSeekGT, vdbe.OpOnce,
		vdbe.OpYield, vdbe.OpInitCoroutine, vdbe.OpNotExists, vdbe.OpMustBeInt,
		vdbe.OpSorterSort, vdbe.OpSorterNext, vdbe.OpSort, vdbe.OpLast, vdbe.OpPrev,
		vdbe.OpIdxLE, vdbe.OpIfNotZero, vdbe.OpIfPos, vdbe.OpDecrJumpZero,
		vdbe.OpSeekLT, vdbe.OpSeekLE, vdbe.OpFound, vdbe.OpNotFound, vdbe.OpGosub,
		vdbe.OpRowSetTest, vdbe.OpJump, vdbe.OpNoConflict,
		vdbe.OpIdxGT, vdbe.OpIdxLT, vdbe.OpIdxGE, vdbe.OpIfNoHope, vdbe.OpFilter, vdbe.OpIfEmpty, vdbe.OpIfNullRow:
		return true
	}
	return false
}

// copyMerged emits Copy in → to, extending the previous Copy when it
// copies the registers just before (sqlite3ExprCodeExprList with
// SQLITE_ECEL_DUP).
func (c *compiler) copyMerged(in, to int) {
	last := &c.ops[len(c.ops)-1]
	if last.Opcode == vdbe.OpCopy && last.P1+last.P3+1 == in && last.P2+last.P3+1 == to {
		last.P3++
		return
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: in, P2: to})
}
