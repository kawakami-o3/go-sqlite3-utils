package parse

import (
	"fmt"
	"strings"
)

// Stmt is a parsed SQL statement.
type Stmt interface{ stmt() }

// Explain is `EXPLAIN stmt`.
type Explain struct{ Stmt Stmt }

// Select is `SELECT result-columns [FROM table] [WHERE expr] [GROUP BY
// terms] [HAVING expr] [ORDER BY terms] [LIMIT ...]`.
type Select struct {
	// Distinct is SELECT DISTINCT (SF_Distinct).
	Distinct bool
	Columns  []ResultColumn
	From     *TableRef // nil without FROM
	Where    *Expr
	GroupBy  []*Expr
	Having   *Expr
	OrderBy  []OrderTerm
	// Limit is the OpLimit node of LIMIT (Left) and OFFSET (Right, or
	// nil), or nil.
	Limit *Expr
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

// CreateIndex is the part of `CREATE INDEX` needed to tell which queries
// could use the index.
type CreateIndex struct {
	Table   string
	Columns []string // indexed columns, in order
	// Opaque is set for an index sqlite3 may use in ways not described by
	// Columns: one on expressions or a partial index.
	Opaque bool
}

func (*Explain) stmt() {}
func (*Select) stmt()  {}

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
	// heightErr is the first expression found too tall, reported (as
	// sqlite3 does) unless a syntax error comes at the token where it was
	// found, heightPos.
	heightErr error
	heightPos int
	synPos    int // the token of the last syntax error

	// loading is set while reading the schema (see ParseCreateTable);
	// cat, if set, answers the semantic checks of CREATE TABLE.
	loading bool
	cat     Catalog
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
	if p.heightErr != nil {
		// sqlite3 notices the height when it reduces the expression, on
		// the token after it; only a syntax error on that same token is
		// reported instead, and parsing stops at the next one.
		if err == nil || !(isSyntaxError(err) && p.synPos == p.heightPos) {
			return nil, p.heightErr
		}
	}
	return s, err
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
	case t.Keyword("SELECT"):
		return p.selectStmt()
	case t.Keyword("CREATE"):
		return p.createTable()
	case t.Keyword("INSERT") || t.Keyword("REPLACE"):
		return p.insertStmt()
	case t.Keyword("DELETE"):
		return p.deleteStmt()
	case t.Keyword("UPDATE"):
		return p.updateStmt()
	case t.Kind == EOF:
		return nil, p.errorf("empty statement")
	case t.Kind != Ident || keywords[UpperName(t.Text)] == 0:
		// Only a keyword can start a statement.
		return nil, p.syntaxError()
	default:
		return nil, fmt.Errorf("unsupported: statement starting with %s", t)
	}
}

func (p *parser) selectStmt() (Stmt, error) {
	p.pos++ // SELECT
	sel := &Select{}
	if p.acceptKeyword("DISTINCT") {
		sel.Distinct = true
	} else {
		p.acceptKeyword("ALL")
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
		t := p.peek()
		if t.Is("(") {
			return nil, fmt.Errorf("unsupported: subqueries")
		}
		if !p.isNm(p.pos) {
			return nil, p.syntaxError()
		}
		p.pos++
		ref := &TableRef{Name: t.Text}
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
		if t := p.peek(); t.Keyword("INDEXED") || t.Keyword("NOT") {
			return nil, fmt.Errorf("unsupported: INDEXED BY")
		}
		if p.peek().Keyword("ON") || p.peek().Keyword("USING") {
			return nil, fmt.Errorf("unsupported: joins")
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
	t := p.peek()
	for _, kw := range []string{"UNION", "INTERSECT", "EXCEPT"} {
		if t.Keyword(kw) {
			return nil, fmt.Errorf("unsupported: %s", kw)
		}
	}
	return sel, nil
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

// ParseCreateIndex parses a `CREATE INDEX` statement as stored in
// sqlite_schema.
func ParseCreateIndex(sql string) (*CreateIndex, error) {
	p, err := newParser(sql)
	if err != nil {
		return nil, err
	}
	if err := p.expectKeyword("CREATE"); err != nil {
		return nil, err
	}
	p.acceptKeyword("UNIQUE")
	if err := p.expectKeyword("INDEX"); err != nil {
		return nil, err
	}
	if p.acceptKeyword("IF") {
		p.acceptKeyword("NOT")
		p.acceptKeyword("EXISTS")
	}
	if _, err := p.qualifiedName(); err != nil {
		return nil, err
	}
	if err := p.expectKeyword("ON"); err != nil {
		return nil, err
	}
	ci := &CreateIndex{}
	if ci.Table, err = p.name(); err != nil {
		return nil, err
	}
	if err := p.expectPunct("("); err != nil {
		return nil, err
	}
	for {
		// A plain column is a name followed by COLLATE x, ASC, DESC, a
		// comma or the closing parenthesis; anything else is an expression.
		t := p.peek()
		plain := t.Name()
		if plain {
			p.pos++
		}
		for d := 0; ; {
			t := p.peek()
			if t.Kind == EOF {
				return nil, p.errorf("unterminated index")
			}
			if d == 0 && t.Kind == Punct && (t.Text == "," || t.Text == ")") {
				break
			}
			switch {
			case t.Kind == Punct && t.Text == "(":
				d++
				plain = false
			case t.Kind == Punct && t.Text == ")":
				d--
			case t.Keyword("COLLATE"):
				p.pos++
			case t.Keyword("ASC") || t.Keyword("DESC"):
			default:
				plain = false
			}
			p.pos++
		}
		if plain {
			ci.Columns = append(ci.Columns, t.Text)
		} else {
			ci.Opaque = true
		}
		if p.acceptPunct(")") {
			break
		}
		if err := p.expectPunct(","); err != nil {
			return nil, err
		}
	}
	if p.peek().Kind != EOF {
		ci.Opaque = true // WHERE: a partial index
	}
	return ci, nil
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

// ParseCreateView parses a `CREATE VIEW` statement as stored in
// sqlite_schema and returns its column list (nil without one) and SELECT.
func ParseCreateView(sql string) (names []string, sel *Select, err error) {
	p, err := newParser(sql)
	if err != nil {
		return nil, nil, err
	}
	if err := p.expectKeyword("CREATE"); err != nil {
		return nil, nil, err
	}
	if !p.acceptKeyword("TEMP") {
		p.acceptKeyword("TEMPORARY")
	}
	if err := p.expectKeyword("VIEW"); err != nil {
		return nil, nil, err
	}
	if p.acceptKeyword("IF") {
		p.acceptKeyword("NOT")
		p.acceptKeyword("EXISTS")
	}
	if _, err := p.qualifiedName(); err != nil {
		return nil, nil, err
	}
	if p.acceptPunct("(") {
		for {
			// COLLATE, ASC and DESC are errors in CREATE VIEW, and let
			// through in a stored one.
			n := p.peek()
			if !p.isNm(p.pos) {
				return nil, nil, p.syntaxError()
			}
			p.pos++
			names = append(names, n.Text)
			if p.acceptPunct(")") {
				break
			}
			if !p.acceptPunct(",") {
				return nil, nil, unsupportedf("a view whose column list has more than names")
			}
		}
	}
	if err := p.expectKeyword("AS"); err != nil {
		return nil, nil, err
	}
	if !p.peek().Keyword("SELECT") {
		return nil, nil, unsupportedf("a view that is not a simple SELECT")
	}
	s, err := p.selectStmt()
	if err != nil {
		return nil, nil, err
	}
	if err := p.end(); err != nil {
		return nil, nil, err
	}
	if p.heightErr != nil {
		return nil, nil, p.heightErr
	}
	return names, s.(*Select), nil
}

// ParseTriggerEvent reads the head of a `CREATE TRIGGER` statement as
// stored in sqlite_schema: the statement the trigger fires on (DELETE,
// INSERT or UPDATE) and the columns of UPDATE OF (nil without OF).
func ParseTriggerEvent(sql string) (op string, cols []string, err error) {
	p, err := newParser(sql)
	if err != nil {
		return "", nil, err
	}
	if err := p.expectKeyword("CREATE"); err != nil {
		return "", nil, err
	}
	if !p.acceptKeyword("TEMP") {
		p.acceptKeyword("TEMPORARY")
	}
	if err := p.expectKeyword("TRIGGER"); err != nil {
		return "", nil, err
	}
	if p.acceptKeyword("IF") {
		if err := p.expectKeyword("NOT"); err != nil {
			return "", nil, err
		}
		if err := p.expectKeyword("EXISTS"); err != nil {
			return "", nil, err
		}
	}
	if _, err := p.qualifiedName(); err != nil {
		return "", nil, err
	}
	switch {
	case p.acceptKeyword("BEFORE"), p.acceptKeyword("AFTER"):
	case p.acceptKeyword("INSTEAD"):
		if err := p.expectKeyword("OF"); err != nil {
			return "", nil, err
		}
	}
	switch t := p.peek(); {
	case t.Keyword("DELETE"), t.Keyword("INSERT"):
		p.pos++
		op = UpperName(t.Text)
	case t.Keyword("UPDATE"):
		p.pos++
		op = "UPDATE"
		if p.acceptKeyword("OF") {
			for {
				c, err := p.name()
				if err != nil {
					return "", nil, err
				}
				cols = append(cols, c)
				if !p.acceptPunct(",") {
					break
				}
			}
		}
	default:
		return "", nil, p.syntaxError()
	}
	if err := p.expectKeyword("ON"); err != nil {
		return "", nil, err
	}
	return op, cols, nil
}

// ParseObjectHead reads the head of a CREATE statement as stored in
// sqlite_schema: the kind of object ("table", "view", "index" or
// "trigger"), its name and, for an index or a trigger, the name of its
// table (the name itself for a table or a view). A name qualified by a
// schema other than main is an error.
func ParseObjectHead(sql string) (kind, name, table string, err error) {
	p, err := newParser(sql)
	if err != nil {
		return "", "", "", err
	}
	if err := p.expectKeyword("CREATE"); err != nil {
		return "", "", "", err
	}
	if !p.acceptKeyword("TEMP") {
		p.acceptKeyword("TEMPORARY")
	}
	unique := p.acceptKeyword("UNIQUE")
	switch t := p.peek(); {
	case t.Keyword("TABLE") && !unique, t.Keyword("VIEW") && !unique, t.Keyword("INDEX"), t.Keyword("TRIGGER") && !unique:
		p.pos++
		kind = strings.ToLower(t.Text)
	default:
		return "", "", "", p.syntaxError()
	}
	if p.acceptKeyword("IF") {
		if err := p.expectKeyword("NOT"); err != nil {
			return "", "", "", err
		}
		if err := p.expectKeyword("EXISTS"); err != nil {
			return "", "", "", err
		}
	}
	qname := func() (string, error) {
		n, err := p.name()
		if err != nil {
			return "", err
		}
		if p.acceptPunct(".") {
			if !EqualName(n, "main") {
				return "", unsupportedf("schema %s", n)
			}
			return p.name()
		}
		return n, nil
	}
	if name, err = qname(); err != nil {
		return "", "", "", err
	}
	switch kind {
	case "table", "view":
		return kind, name, name, nil
	case "trigger":
		switch {
		case p.acceptKeyword("BEFORE"), p.acceptKeyword("AFTER"):
		case p.acceptKeyword("INSTEAD"):
			if err := p.expectKeyword("OF"); err != nil {
				return "", "", "", err
			}
		}
		switch {
		case p.acceptKeyword("DELETE"), p.acceptKeyword("INSERT"):
		case p.acceptKeyword("UPDATE"):
			if p.acceptKeyword("OF") {
				for {
					if _, err := p.name(); err != nil {
						return "", "", "", err
					}
					if !p.acceptPunct(",") {
						break
					}
				}
			}
		default:
			return "", "", "", p.syntaxError()
		}
	}
	if err := p.expectKeyword("ON"); err != nil {
		return "", "", "", err
	}
	if table, err = qname(); err != nil {
		return "", "", "", err
	}
	return kind, name, table, nil
}
