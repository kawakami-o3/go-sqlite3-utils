package parse

import (
	"fmt"
	"strings"
)

// Stmt is a parsed SQL statement.
type Stmt interface{ stmt() }

// Explain is `EXPLAIN stmt`.
type Explain struct{ Stmt Stmt }

// Select is `SELECT result-columns [FROM table] [WHERE expr]`.
type Select struct {
	Columns []ResultColumn
	From    *TableRef // nil without FROM
	Where   *Expr
}

// CreateTable is the part of `CREATE TABLE` needed to read a table.
type CreateTable struct {
	Name         string
	Columns      []ColumnDef
	PrimaryKey   []string   // columns of a table-constraint PRIMARY KEY
	Unique       [][]string // columns of each table-constraint UNIQUE
	WithoutRowid bool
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

// ColumnDef is one column definition.
type ColumnDef struct {
	Name       string
	Type       string // declared type: its words joined by spaces, plus any (size) as written
	PrimaryKey bool   // has a column-constraint PRIMARY KEY
	PKDesc     bool   // that PRIMARY KEY is DESC
	HasDefault bool   // has a DEFAULT other than DEFAULT NULL
	Generated  bool   // is a generated column (GENERATED ALWAYS AS / AS)
	NotNull    bool   // has a NOT NULL constraint
	Collate    string // collating sequence of a COLLATE constraint, or ""
	Unique     bool   // has a UNIQUE constraint
}

func (*Explain) stmt()     {}
func (*Select) stmt()      {}
func (*CreateTable) stmt() {}

type parser struct {
	sql  string
	toks []Token
	pos  int

	// stk counts the entries sqlite3's LALR parser would hold on its stack
	// below the construct being parsed (see need).
	stk int
	// heightErr is the first expression found too tall, reported (as
	// sqlite3 does) unless a syntax error comes at the token where it was
	// found, heightPos.
	heightErr error
	heightPos int
	synPos    int // the token of the last syntax error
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
)

func (p *parser) parse() (Stmt, error) {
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
	if err := p.end(); err != nil {
		return nil, err
	}
	return s, nil
}

func (p *parser) statement() (Stmt, error) {
	switch t := p.peek(); {
	case t.Keyword("SELECT"):
		return p.selectStmt()
	case t.Keyword("CREATE"):
		return p.createTable()
	case t.Kind == EOF:
		return nil, p.errorf("empty statement")
	default:
		return nil, fmt.Errorf("unsupported: statement starting with %s", t)
	}
}

func (p *parser) selectStmt() (Stmt, error) {
	p.pos++ // SELECT
	if p.peek().Keyword("DISTINCT") {
		return nil, fmt.Errorf("unsupported: DISTINCT")
	}
	p.acceptKeyword("ALL")
	sel := &Select{}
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
	t := p.peek()
	for _, kw := range []string{"GROUP", "HAVING", "WINDOW", "ORDER", "LIMIT", "UNION", "INTERSECT", "EXCEPT"} {
		if t.Keyword(kw) && (kw != "WINDOW" || p.class(p.pos) == kwReserved) {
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
	if p.isNm(p.pos) && !ownAction[strings.ToUpper(t.Text)] && p.pos+2 < len(p.toks) {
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

// ParseCreateTable parses the `sql` column of a table row in sqlite_schema.
func ParseCreateTable(sql string) (*CreateTable, error) {
	p, err := newParser(sql)
	if err != nil {
		return nil, err
	}
	ct, err := p.createTable()
	if err != nil {
		return nil, err
	}
	if err := p.end(); err != nil {
		return nil, err
	}
	return ct, nil
}

// columnConstraintStart lists the words that end a column's type name.
var columnConstraintStart = map[string]bool{
	"CONSTRAINT": true, "PRIMARY": true, "NOT": true, "NULL": true,
	"UNIQUE": true, "CHECK": true, "DEFAULT": true, "COLLATE": true,
	"REFERENCES": true, "GENERATED": true, "AS": true,
}

// tableConstraintStart lists the words that begin a table constraint.
var tableConstraintStart = map[string]bool{
	"CONSTRAINT": true, "PRIMARY": true, "UNIQUE": true, "CHECK": true, "FOREIGN": true,
}

func (p *parser) createTable() (*CreateTable, error) {
	if err := p.expectKeyword("CREATE"); err != nil {
		return nil, err
	}
	if !p.acceptKeyword("TEMP") {
		p.acceptKeyword("TEMPORARY")
	}
	if p.peek().Keyword("VIRTUAL") {
		return nil, fmt.Errorf("unsupported: virtual tables")
	}
	if err := p.expectKeyword("TABLE"); err != nil {
		return nil, fmt.Errorf("unsupported: only CREATE TABLE is supported")
	}
	if p.acceptKeyword("IF") {
		if err := p.expectKeyword("NOT"); err != nil {
			return nil, err
		}
		if err := p.expectKeyword("EXISTS"); err != nil {
			return nil, err
		}
	}
	name, err := p.qualifiedName()
	if err != nil {
		return nil, err
	}
	ct := &CreateTable{Name: name}
	if p.peek().Keyword("AS") {
		return nil, fmt.Errorf("unsupported: CREATE TABLE ... AS SELECT")
	}
	if err := p.expectPunct("("); err != nil {
		return nil, err
	}
	for {
		t := p.peek()
		if t.Kind == Ident && tableConstraintStart[strings.ToUpper(t.Text)] {
			if err := p.tableConstraint(ct); err != nil {
				return nil, err
			}
		} else {
			col, err := p.columnDef()
			if err != nil {
				return nil, err
			}
			ct.Columns = append(ct.Columns, col)
		}
		if p.acceptPunct(")") {
			break
		}
		if err := p.expectPunct(","); err != nil {
			return nil, err
		}
	}
	// Table options: WITHOUT ROWID, STRICT, separated by commas.
	for {
		if p.acceptKeyword("WITHOUT") {
			if err := p.expectKeyword("ROWID"); err != nil {
				return nil, err
			}
			ct.WithoutRowid = true
		} else if !p.acceptKeyword("STRICT") {
			break
		}
		if !p.acceptPunct(",") {
			break
		}
	}
	return ct, nil
}

func (p *parser) columnDef() (ColumnDef, error) {
	name, err := p.name()
	if err != nil {
		return ColumnDef{}, err
	}
	col := ColumnDef{Name: name}
	// Type name: words up to a constraint, optionally followed by (n) or (n, m).
	var words []string
	for {
		t := p.peek()
		if !(t.Kind == Ident || t.Kind == Quoted) || t.Kind == Ident && columnConstraintStart[strings.ToUpper(t.Text)] {
			break
		}
		words = append(words, t.Text)
		p.pos++
	}
	col.Type = strings.Join(words, " ")
	if len(words) > 0 && p.peek().Kind == Punct && p.peek().Text == "(" {
		start := p.peek().Pos
		if err := p.skipParens(); err != nil {
			return ColumnDef{}, err
		}
		col.Type += p.sql[start : p.toks[p.pos-1].Pos+1]
	}
	// Constraints: skip everything up to the next top-level , or ),
	// noting PRIMARY KEY [ASC|DESC].
	for {
		t := p.peek()
		switch {
		case t.Kind == EOF:
			return ColumnDef{}, p.errorf("unterminated column definition")
		case t.Kind == Punct && (t.Text == "," || t.Text == ")"):
			return col, nil
		case t.Kind == Punct && t.Text == "(":
			if err := p.skipParens(); err != nil {
				return ColumnDef{}, err
			}
		case t.Keyword("PRIMARY"):
			p.pos++
			if err := p.expectKeyword("KEY"); err != nil {
				return ColumnDef{}, err
			}
			col.PrimaryKey = true
			if p.acceptKeyword("DESC") {
				col.PKDesc = true
			}
		case t.Keyword("DEFAULT"):
			p.pos++
			if !p.acceptKeyword("NULL") {
				col.HasDefault = true
			}
		case t.Keyword("GENERATED") || t.Keyword("AS"):
			p.pos++
			col.Generated = true
		case t.Keyword("NOT") && p.toks[p.pos+1].Keyword("NULL"):
			p.pos += 2
			col.NotNull = true
		case t.Keyword("COLLATE"):
			p.pos++
			n, err := p.name()
			if err != nil {
				return ColumnDef{}, err
			}
			col.Collate = n
		case t.Keyword("UNIQUE"):
			p.pos++
			col.Unique = true
		default:
			p.pos++
		}
	}
}

func (p *parser) tableConstraint(ct *CreateTable) error {
	if p.acceptKeyword("CONSTRAINT") {
		if _, err := p.name(); err != nil {
			return err
		}
	}
	var cols *[]string
	if p.acceptKeyword("PRIMARY") {
		if err := p.expectKeyword("KEY"); err != nil {
			return err
		}
		cols = &ct.PrimaryKey
	} else if p.acceptKeyword("UNIQUE") {
		ct.Unique = append(ct.Unique, nil)
		cols = &ct.Unique[len(ct.Unique)-1]
	}
	if cols != nil {
		if err := p.expectPunct("("); err != nil {
			return err
		}
		for {
			n, err := p.name()
			if err != nil {
				return err
			}
			*cols = append(*cols, n)
			// Skip COLLATE x, ASC, DESC up to the next , or ).
			for t := p.peek(); !(t.Kind == Punct && (t.Text == "," || t.Text == ")")) && t.Kind != EOF; t = p.peek() {
				p.pos++
			}
			if p.acceptPunct(")") {
				break
			}
			if err := p.expectPunct(","); err != nil {
				return err
			}
		}
	}
	// Skip the rest of the constraint.
	for {
		t := p.peek()
		switch {
		case t.Kind == EOF:
			return p.errorf("unterminated table constraint")
		case t.Kind == Punct && (t.Text == "," || t.Text == ")"):
			return nil
		case t.Kind == Punct && t.Text == "(":
			if err := p.skipParens(); err != nil {
				return err
			}
		default:
			p.pos++
		}
	}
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
