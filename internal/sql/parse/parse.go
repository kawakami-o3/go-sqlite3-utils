package parse

import (
	"fmt"
	"strings"
)

// Stmt is a parsed SQL statement.
type Stmt interface{ stmt() }

// Explain is `EXPLAIN stmt`.
type Explain struct{ Stmt Stmt }

// Select is `SELECT * FROM Table`.
type Select struct{ Table string }

// CreateTable is the part of `CREATE TABLE` needed to read a table.
type CreateTable struct {
	Name         string
	Columns      []ColumnDef
	PrimaryKey   []string // columns of a table-constraint PRIMARY KEY
	WithoutRowid bool
}

// ColumnDef is one column definition.
type ColumnDef struct {
	Name       string
	Type       string // declared type: its words joined by spaces, plus any (size) as written
	PrimaryKey bool   // has a column-constraint PRIMARY KEY
	PKDesc     bool   // that PRIMARY KEY is DESC
	HasDefault bool   // has a DEFAULT other than DEFAULT NULL
	Generated  bool   // is a generated column (GENERATED ALWAYS AS / AS)
}

func (*Explain) stmt()     {}
func (*Select) stmt()      {}
func (*CreateTable) stmt() {}

type parser struct {
	sql  string
	toks []Token
	pos  int
}

func (p *parser) peek() Token { return p.toks[p.pos] }

func (p *parser) next() Token {
	t := p.toks[p.pos]
	if t.Kind != EOF {
		p.pos++
	}
	return t
}

func (p *parser) errorf(format string, args ...any) error {
	return fmt.Errorf("near %s: syntax error: %s", p.peek(), fmt.Sprintf(format, args...))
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
	var s Stmt
	if p.acceptKeyword("EXPLAIN") {
		if p.peek().Keyword("QUERY") {
			return nil, fmt.Errorf("unsupported: EXPLAIN QUERY PLAN")
		}
		inner, err := p.statement()
		if err != nil {
			return nil, err
		}
		s = &Explain{Stmt: inner}
	} else if s, err = p.statement(); err != nil {
		return nil, err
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
	if err := p.expectKeyword("SELECT"); err != nil {
		return nil, err
	}
	if err := p.expectPunct("*"); err != nil {
		return nil, fmt.Errorf("unsupported: only SELECT * FROM table is supported")
	}
	if err := p.expectKeyword("FROM"); err != nil {
		return nil, err
	}
	name, err := p.qualifiedName()
	if err != nil {
		return nil, err
	}
	if t := p.peek(); !(t.Kind == EOF || t.Kind == Punct && t.Text == ";") {
		return nil, fmt.Errorf("unsupported: only SELECT * FROM table is supported")
	}
	return &Select{Table: name}, nil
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
	if p.acceptKeyword("PRIMARY") {
		if err := p.expectKeyword("KEY"); err != nil {
			return err
		}
		if err := p.expectPunct("("); err != nil {
			return err
		}
		for {
			n, err := p.name()
			if err != nil {
				return err
			}
			ct.PrimaryKey = append(ct.PrimaryKey, n)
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
