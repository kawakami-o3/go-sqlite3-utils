package parse

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Stmt is a parsed SQL statement.
type Stmt interface{ stmt() }

// Explain is `EXPLAIN stmt`.
type Explain struct{ Stmt Stmt }

// Select is `SELECT result-columns [FROM table] [WHERE expr] [GROUP BY
// terms] [HAVING expr] [ORDER BY terms] [LIMIT ...]`, or a row of VALUES. A
// compound SELECT is its last one, with the ORDER BY and LIMIT of all of it.
type Select struct {
	// Prior is the SELECT to the left of the operator Op ("UNION ALL"), which
	// may be a compound too, or nil.
	Prior *Select
	Op    string
	// Values is set for VALUES (SF_Values).
	Values bool
	// Distinct is SELECT DISTINCT (SF_Distinct), All SELECT ALL (SF_All).
	Distinct, All bool
	Columns       []ResultColumn
	From          *TableRef // nil without FROM
	Where         *Expr
	GroupBy       []*Expr
	Having        *Expr
	OrderBy       []OrderTerm
	// Limit is the OpLimit node of LIMIT (Left) and OFFSET (Right, or
	// nil), or nil.
	Limit *Expr
	// ID is sqlite3's selId: the SELECTs of a statement are numbered as the
	// parser finishes them. NumSelects, shared by them, counts them.
	ID         int
	NumSelects *int
}

// number gives s its ID.
func (p *parser) number(s *Select) *Select {
	p.nSelect++
	s.ID, s.NumSelects = p.nSelect, &p.nSelect
	return s
}

// EachExpr calls f for the expressions of the SELECT, not those in FROM, in
// the order of sqlite3WalkSelectExpr.
func (s *Select) EachExpr(f func(e *Expr)) {
	each := func(e *Expr) {
		if e != nil {
			f(e)
		}
	}
	for _, rc := range s.Columns {
		each(rc.Expr)
	}
	each(s.Where)
	for _, e := range s.GroupBy {
		each(e)
	}
	each(s.Having)
	for _, t := range s.OrderBy {
		each(t.Expr)
	}
	each(s.Limit)
}

// EachSelect calls f for s and the SELECTs in it, in the order of
// sqlite3WalkSelect.
func (s *Select) EachSelect(f func(s *Select)) {
	f(s)
	s.EachExpr(func(e *Expr) {
		e.EachSubquery(func(e *Expr) { e.Query.(*Select).EachSelect(f) })
	})
	if s.From != nil && s.From.Sub != nil {
		s.From.Sub.EachSelect(f)
	}
	if s.Prior != nil {
		s.Prior.EachSelect(f)
	}
}

// height is sqlite3SelectExprHeight.
func (s *Select) height() int {
	h := 0
	for _, rc := range s.Columns {
		if rc.Star {
			h = max(h, 1) // TK_ASTERISK
			if rc.Table != "" {
				h = 2 // under TK_DOT
			}
		}
	}
	s.EachExpr(func(e *Expr) { h = max(h, e.Height) })
	if s.Prior != nil {
		h = max(h, s.Prior.height())
	}
	return h
}

// CopyQuery implements Query.
func (s *Select) CopyQuery() Query {
	c := *s
	c.Columns = slices.Clone(s.Columns)
	for i := range c.Columns {
		c.Columns[i].Expr = c.Columns[i].Expr.Copy()
	}
	if s.From != nil {
		from := *s.From
		if from.Sub != nil {
			from.Sub = from.Sub.CopyQuery().(*Select)
		}
		c.From = &from
	}
	c.Where, c.Having, c.Limit = s.Where.Copy(), s.Having.Copy(), s.Limit.Copy()
	c.GroupBy = slices.Clone(s.GroupBy)
	for i, e := range c.GroupBy {
		c.GroupBy[i] = e.Copy()
	}
	c.OrderBy = slices.Clone(s.OrderBy)
	for i := range c.OrderBy {
		c.OrderBy[i].Expr = c.OrderBy[i].Expr.Copy()
	}
	if s.Prior != nil {
		c.Prior = s.Prior.CopyQuery().(*Select)
	}
	return &c
}

// OrderTerm is a term of ORDER BY: the expression and its sort flags.
type OrderTerm struct {
	Expr *Expr
	Desc bool
	// BigNull is sqlite3's KEYINFO_ORDER_BIGNULL: NULLS written the other
	// way from the default of the direction (ASC NULLS LAST, DESC NULLS
	// FIRST).
	BigNull bool
}

// CreateIndex is a CREATE INDEX statement.
type CreateIndex struct {
	Name string
	// Schema is the schema written before the name, or "", and SchemaToken
	// the same with its quotes.
	Schema, SchemaToken string
	Unique, IfNotExists bool
	SQL                 string // the text for sqlite_schema
	Table               string
	Columns             []string // indexed columns, in order ("" for an expression)
	// Opaque is set for an index sqlite3 may use in ways not described by
	// Columns: one on expressions or a partial index.
	Opaque bool

	terms sortCols
	where *Expr
}

func (*Explain) stmt()     {}
func (*Select) stmt()      {}
func (*CreateIndex) stmt() {}

type parser struct {
	sql string
	// conflict is set by onconfSyntax for a clause other than ON CONFLICT
	// ABORT.
	conflict bool
	toks     []Token
	pos      int

	// stk counts the entries sqlite3's LALR parser would hold on its stack
	// below the construct being parsed (see need).
	stk int
	// heightErr is the first expression found too tall, or the first error
	// recorded by fail, reported (as sqlite3 does) unless a syntax error
	// comes at the token where it was found, heightPos.
	heightErr error
	heightPos int
	synPos    int // the token of the last syntax error

	// loading is set while reading the schema (see ParseCreateTable);
	// cat, if set, answers the semantic checks of CREATE TABLE.
	loading bool
	cat     Catalog
	// exists is set while reading the schema for a CREATE TABLE IF NOT
	// EXISTS that does nothing.
	exists bool
	// vars counts the bound parameters of a CREATE VIEW, the only statement
	// where they are read.
	vars *variables
	// nSelect counts the SELECTs and VALUES read.
	nSelect int
}

func (p *parser) peek() Token { return p.toks[p.pos] }

func (p *parser) next() Token {
	t := p.toks[p.pos]
	if t.Kind != EOF {
		p.pos++
	}
	return t
}

// errorf reports a syntax error at the next token. sqlite3 says only where
// the error is, so the detail is not part of the message.
func (p *parser) errorf(format string, args ...any) error {
	_ = fmt.Sprintf(format, args...)
	return p.syntaxError()
}

func (p *parser) acceptKeyword(kw string) bool {
	if p.peek().Keyword(kw) {
		p.pos++
		return true
	}
	return false
}

func (p *parser) expectKeyword(kw string) error {
	if !p.acceptKeyword(kw) {
		return p.errorf("expected %s", kw)
	}
	return nil
}

func (p *parser) acceptPunct(s string) bool {
	if t := p.peek(); t.Kind == Punct && t.Text == s {
		p.pos++
		return true
	}
	return false
}

func (p *parser) expectPunct(s string) error {
	if !p.acceptPunct(s) {
		return p.errorf("expected %q", s)
	}
	return nil
}

func (p *parser) name() (string, error) {
	t := p.peek()
	if !t.Name() {
		return "", p.errorf("expected a name")
	}
	p.pos++
	return t.Text, nil
}

// qualifiedName reads `name` or `schema.name` and returns the last part.
func (p *parser) qualifiedName() (string, error) {
	n, err := p.name()
	if err != nil {
		return "", err
	}
	if p.acceptPunct(".") {
		return p.name()
	}
	return n, nil
}

// end accepts optional semicolons followed by end of input.
func (p *parser) end() error {
	for p.acceptPunct(";") {
	}
	if p.peek().Kind != EOF {
		return p.errorf("unexpected trailing input")
	}
	return nil
}

func newParser(sql string) (*parser, error) {
	toks, err := Lex(sql)
	if err != nil {
		return nil, err
	}
	return &parser{sql: sql, toks: toks}, nil
}

// Parse parses one statement.
func Parse(sql string) (Stmt, error) {
	p, err := newParser(sql)
	if err != nil {
		return nil, err
	}
	s, err := p.parse()
	if err = p.withHeight(err); err != nil {
		return nil, err
	}
	return s, nil
}

// withHeight returns the error of a parse that ended with err: that of an
// expression too tall, if there was one. sqlite3 notices the height when it
// reduces the expression, on the token after it; only a syntax error on
// that same token is reported instead, and parsing stops at the next one.
func (p *parser) withHeight(err error) error {
	if p.heightErr != nil && !(err != nil && isSyntaxError(err) && p.synPos == p.heightPos) {
		return p.heightErr
	}
	return err
}

func isSyntaxError(err error) bool {
	m := err.Error()
	return err == errIncomplete || strings.HasPrefix(m, "near ") || strings.HasPrefix(m, "unrecognized token")
}

// Stack entries below a result column of a SELECT and below its WHERE
// expression, the same with EXPLAIN in front plus one.
const (
	stkResultColumn = 5
	stkWhere        = 6
	// GROUP BY: the first term, the later ones.
	stkGroupBy1 = 8
	stkGroupByN = 10
	stkHaving   = 8
	// ORDER BY: the first term, the later ones; LIMIT and OFFSET (or the
	// second expression of LIMIT x, y).
	stkOrderBy1 = 10
	stkOrderByN = 12
	stkLimit    = 10
	stkOffset   = 12
	// The entries of INSERT below its SELECT.
	stkInsertSelect = 5
	// A whole SELECT and the bottom entry; clauses left out count.
	stkSelect = 10
	// The entries of a SELECT up to the "(" after FROM.
	stkFromParen = 6
)

func (p *parser) parse() (Stmt, error) {
	s, err := p.parseOne()
	if err != nil {
		return nil, err
	}
	if err := p.end(); err != nil {
		return nil, err
	}
	return s, nil
}

// parseOne parses [EXPLAIN] statement.
func (p *parser) parseOne() (Stmt, error) {
	var s Stmt
	if p.acceptKeyword("EXPLAIN") {
		if p.peek().Keyword("QUERY") {
			return nil, fmt.Errorf("unsupported: EXPLAIN QUERY PLAN")
		}
		p.stk = 1
		inner, err := p.statement()
		if err != nil {
			return nil, err
		}
		s = &Explain{Stmt: inner}
	} else {
		var err error
		if s, err = p.statement(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (p *parser) statement() (Stmt, error) {
	switch t := p.peek(); {
	case t.Keyword("SELECT") || t.Keyword("VALUES"):
		return p.selectStmt()
	case t.Keyword("CREATE"):
		if n := p.toks[p.pos+1]; n.Keyword("INDEX") || n.Keyword("UNIQUE") {
			return p.createIndex()
		}
		if n := p.toks[p.pos+1]; n.Keyword("VIEW") || (n.Keyword("TEMP") || n.Keyword("TEMPORARY")) && p.toks[p.pos+2].Keyword("VIEW") {
			return p.createViewStmt()
		}
		return p.createTable()
	case t.Keyword("INSERT") || t.Keyword("REPLACE"):
		return p.insertStmt()
	case t.Keyword("DELETE"):
		return p.deleteStmt()
	case t.Keyword("UPDATE"):
		return p.updateStmt()
	case isTransaction(t):
		return p.transaction()
	case t.Kind == EOF:
		return nil, p.errorf("empty statement")
	case t.Kind != Ident || keywords[UpperName(t.Text)] == 0:
		// Only a keyword can start a statement.
		return nil, p.syntaxError()
	default:
		return nil, fmt.Errorf("unsupported: statement starting with %s", t)
	}
}

// maxCompound is SQLITE_MAX_COMPOUND_SELECT.
const maxCompound = 500

// compoundOp is the operator of a compound SELECT at the next token, or "".
func (p *parser) compoundOp() string {
	for _, kw := range []string{"UNION", "INTERSECT", "EXCEPT"} {
		if p.peek().Keyword(kw) {
			if kw == "UNION" && p.toks[p.pos+1].Keyword("ALL") {
				return "UNION ALL"
			}
			return kw
		}
	}
	return ""
}

// selectStmt parses a SELECT or VALUES, simple or compound.
func (p *parser) selectStmt() (Stmt, error) {
	sel, err := p.oneSelect()
	if err != nil {
		return nil, err
	}
	return p.compound(sel)
}

// compound parses the rest of a compound SELECT after its first one, sel.
func (p *parser) compound(sel *Select) (Stmt, error) {
	for op := p.compoundOp(); op != ""; op = p.compoundOp() {
		p.pos++
		if op == "UNION ALL" {
			p.pos++
		}
		p.stk += 2 // selectnowith multiselect_op
		right, err := p.oneSelect()
		p.stk -= 2
		if err != nil {
			return nil, err
		}
		right.Prior, right.Op = sel, op
		sel = right
	}
	// parserDoubleLinkSelect, which counts up to the misplaced clause.
	n := 1
	for s := sel; s.Prior != nil; s = s.Prior {
		n++
		clause := "LIMIT"
		if s.Prior.OrderBy != nil {
			clause = "ORDER BY"
		} else if s.Prior.Limit == nil {
			continue
		}
		p.fail(fmt.Errorf("%s clause should come after %s not before", clause, s.Op))
		break
	}
	if n > maxCompound && !sel.Values {
		p.failOver(errors.New("too many terms in compound SELECT"))
	}
	return sel, nil
}

// oneSelect parses a SELECT, or a VALUES with one row, that is not compound.
func (p *parser) oneSelect() (*Select, error) {
	if p.acceptKeyword("VALUES") {
		return p.valuesRow()
	}
	if !p.acceptKeyword("SELECT") {
		return nil, p.syntaxError()
	}
	sel := &Select{}
	if p.acceptKeyword("DISTINCT") {
		sel.Distinct = true
	} else {
		sel.All = p.acceptKeyword("ALL")
	}
	for {
		rc, err := p.resultColumn()
		if err != nil {
			return nil, err
		}
		sel.Columns = append(sel.Columns, rc)
		if !p.acceptPunct(",") {
			break
		}
	}
	if p.acceptKeyword("FROM") {
		ref, err := p.fromItem(stkFromParen)
		if err != nil {
			return nil, err
		}
		sel.From = ref
	}
	if p.acceptKeyword("WHERE") {
		p.stk += stkWhere
		w, err := p.expr(precOr)
		p.stk -= stkWhere
		if err != nil {
			return nil, err
		}
		sel.Where = w
	}
	if p.acceptKeyword("GROUP") {
		if err := p.expectKeyword("BY"); err != nil {
			return nil, err
		}
		for {
			stk := stkGroupBy1
			if len(sel.GroupBy) > 0 {
				stk = stkGroupByN
			}
			e, err := p.sub(stk, func() (*Expr, error) { return p.expr(precOr) })
			if err != nil {
				return nil, err
			}
			sel.GroupBy = append(sel.GroupBy, e)
			if !p.acceptPunct(",") {
				break
			}
		}
	}
	if p.acceptKeyword("HAVING") {
		e, err := p.sub(stkHaving, func() (*Expr, error) { return p.expr(precOr) })
		if err != nil {
			return nil, err
		}
		sel.Having = e
	}
	if p.peek().Keyword("WINDOW") && p.class(p.pos) == kwReserved {
		return nil, fmt.Errorf("unsupported: WINDOW")
	}
	if p.acceptKeyword("ORDER") {
		if err := p.expectKeyword("BY"); err != nil {
			return nil, err
		}
		for {
			stk := stkOrderBy1
			if len(sel.OrderBy) > 0 {
				stk = stkOrderByN
			}
			p.stk += stk
			e, err := p.expr(precOr)
			p.stk -= stk
			if err != nil {
				return nil, err
			}
			// sortorder, then nulls (sqlite3ExprListSetSortOrder).
			ot := OrderTerm{Expr: e}
			if !p.acceptKeyword("ASC") {
				ot.Desc = p.acceptKeyword("DESC")
			}
			if p.acceptKeyword("NULLS") {
				switch {
				case p.acceptKeyword("FIRST"):
					ot.BigNull = ot.Desc
				case p.acceptKeyword("LAST"):
					ot.BigNull = !ot.Desc
				default:
					return nil, p.syntaxError()
				}
			}
			sel.OrderBy = append(sel.OrderBy, ot)
			if !p.acceptPunct(",") {
				break
			}
		}
	}
	if p.acceptKeyword("LIMIT") {
		lim := &Expr{Op: OpLimit}
		p.stk += stkLimit
		e, err := p.expr(precOr)
		p.stk -= stkLimit
		if err != nil {
			return nil, err
		}
		lim.Left, lim.Pos, lim.End = e, e.Pos, e.End
		if comma := p.peek().Is(","); comma || p.acceptKeyword("OFFSET") {
			if comma {
				p.pos++
			}
			p.stk += stkOffset
			e2, err := p.expr(precOr)
			p.stk -= stkOffset
			if err != nil {
				return nil, err
			}
			// LIMIT x, y is LIMIT y OFFSET x.
			if comma {
				lim.Left, lim.Right = e2, e
			} else {
				lim.Right = e2
			}
			lim.End = e2.End
		}
		sel.Limit = p.node(lim, true)
	}
	if err := p.need(stkSelect); err != nil {
		return nil, err
	}
	return p.number(sel), nil
}

// valuesRow parses LP nexprlist RP, the row of a VALUES.
func (p *parser) valuesRow() (*Select, error) {
	if !p.acceptPunct("(") {
		return nil, p.syntaxError()
	}
	sel := &Select{Values: true}
	for {
		stk := 3 // VALUES LP and the bottom entry
		if len(sel.Columns) > 0 {
			stk = 5 // nexprlist COMMA
		}
		e, err := p.sub(stk, func() (*Expr, error) { return p.expr(precOr) })
		if err != nil {
			return nil, err
		}
		sel.Columns = append(sel.Columns, ResultColumn{Expr: e})
		if p.acceptPunct(")") {
			break
		}
		if !p.acceptPunct(",") {
			return nil, p.syntaxError()
		}
	}
	if p.peek().Is(",") {
		return nil, errors.New("unsupported: VALUES with several rows")
	}
	return p.number(sel), nil
}

// fromItem parses what follows FROM: a table, or a SELECT or another fromItem
// in parentheses. stk counts the stack entries up to and with a "(" here.
func (p *parser) fromItem(stk int) (*TableRef, error) {
	ref := &TableRef{}
	t := p.peek()
	if p.acceptPunct("(") {
		if err := p.need(stk + 1); err != nil {
			return nil, err
		}
		var err error
		switch t := p.peek(); {
		case t.Keyword("SELECT") || t.Keyword("VALUES"):
			var s Stmt
			p.stk += stk
			s, err = p.selectStmt()
			p.stk -= stk
			if err == nil {
				ref.Sub = s.(*Select)
			}
		case t.Keyword("WITH"):
			err = fmt.Errorf("unsupported: %s in FROM", UpperName(t.Text))
		default:
			// stl_prefix LP
			ref, err = p.fromItem(stk + 2)
		}
		if err != nil {
			return nil, err
		}
		if !p.acceptPunct(")") {
			return nil, p.syntaxError()
		}
	} else {
		if !p.isNm(p.pos) {
			return nil, p.syntaxError()
		}
		// The bottom entry, and nm dbnm as on_using in place of the "(".
		if err := p.need(stk + 4); err != nil {
			return nil, err
		}
		p.pos++
		ref.Name = t.Text
		if p.acceptPunct(".") {
			n := p.peek()
			if !p.isNm(p.pos) {
				return nil, p.syntaxError()
			}
			p.pos++
			ref.Schema, ref.Name = ref.Name, n.Text
		}
		if p.peek().Is("(") {
			return nil, fmt.Errorf("unsupported: table-valued functions")
		}
	}
	if p.acceptKeyword("AS") {
		n := p.peek()
		if !p.isNm(p.pos) {
			return nil, p.syntaxError()
		}
		p.pos++
		ref.Alias = n.Text
	} else if n := p.peek(); p.isIds(p.pos) {
		p.pos++
		ref.Alias = n.Text
	}
	if t := p.peek(); t.Is(",") || t.Keyword("JOIN") || p.class(p.pos) == kwJoin {
		return nil, fmt.Errorf("unsupported: joins")
	}
	if n := p.peek(); n.Keyword("INDEXED") || n.Keyword("NOT") {
		if t.Is("(") {
			return nil, p.syntaxError()
		}
		return nil, fmt.Errorf("unsupported: INDEXED BY")
	}
	if p.peek().Keyword("ON") || p.peek().Keyword("USING") {
		return nil, fmt.Errorf("unsupported: joins")
	}
	return ref, nil
}

var ownAction = map[string]bool{
	"CAST": true, "RAISE": true, "CURRENT_TIME": true, "CURRENT_DATE": true, "CURRENT_TIMESTAMP": true,
}

func (p *parser) resultColumn() (ResultColumn, error) {
	t := p.peek()
	if t.Kind == Punct && t.Text == "*" {
		p.pos++
		return ResultColumn{Star: true}, nil
	}
	// nm DOT STAR; CAST, RAISE and CURRENT_* have actions of their own
	// where a result column starts, so they do not fall back to a name.
	if p.isNm(p.pos) && !ownAction[UpperName(t.Text)] && p.pos+2 < len(p.toks) {
		if n, s := p.toks[p.pos+1], p.toks[p.pos+2]; n.Kind == Punct && n.Text == "." && s.Kind == Punct && s.Text == "*" {
			p.pos += 3
			return ResultColumn{Star: true, Table: t.Text}, nil
		}
	}
	p.stk += stkResultColumn
	e, err := p.expr(precOr)
	p.stk -= stkResultColumn
	if err != nil {
		return ResultColumn{}, err
	}
	rc := ResultColumn{Expr: e, Span: p.sql[e.Pos:e.End]}
	if p.acceptKeyword("AS") {
		n := p.peek()
		if !p.isNm(p.pos) {
			return ResultColumn{}, p.syntaxError()
		}
		p.pos++
		rc.Alias = n.Text
	} else if n := p.peek(); p.isIds(p.pos) {
		p.pos++
		rc.Alias = n.Text
	}
	return rc, nil
}

// skipParens skips a balanced (...) group starting at the current token.
func (p *parser) skipParens() error {
	depth := 0
	for {
		t := p.next()
		switch {
		case t.Kind == EOF:
			return p.errorf("unbalanced parentheses")
		case t.Kind == Punct && t.Text == "(":
			depth++
		case t.Kind == Punct && t.Text == ")":
			depth--
			if depth == 0 {
				return nil
			}
		}
	}
}
