package parse

import (
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/function"
)

// Insert is `INSERT INTO [schema.]table [(columns)] source`.
type Insert struct {
	With    *With    // the WITH clause before the statement, or nil
	Schema  string   // the schema as written, or ""
	Table   string   // the table name
	Columns []string // the column list, or nil
	// The source: VALUES, a SELECT, or DEFAULT VALUES (both nil).
	Values []*Expr // one row
	Select *Select // a SELECT or several rows
	// Coroutines are those of the statement, see setCoroutines.
	Coroutines []*TableRef
}

func (*Insert) stmt() {}

// insertStmt parses an INSERT statement.
func (p *parser) insertStmt() (Stmt, error) {
	if p.peek().Keyword("REPLACE") {
		return nil, unsupportedf("REPLACE")
	}
	p.pos++ // INSERT
	if p.peek().Keyword("OR") {
		return nil, unsupportedf("INSERT OR")
	}
	if !p.acceptKeyword("INTO") {
		return nil, p.syntaxError()
	}
	if !p.isNm(p.pos) {
		return nil, p.syntaxError()
	}
	ins := &Insert{Table: p.next().Text}
	if p.acceptPunct(".") {
		if !p.isNm(p.pos) {
			return nil, p.syntaxError()
		}
		ins.Schema, ins.Table = ins.Table, p.next().Text
	}
	if p.peek().Keyword("AS") {
		return nil, unsupportedf("INSERT with an alias")
	}
	if p.peek().Is("(") {
		var err error
		if ins.Columns, err = p.idList(); err != nil {
			return nil, err
		}
	}
	switch {
	case p.peek().Keyword("DEFAULT"):
		p.pos++
		if !p.acceptKeyword("VALUES") {
			return nil, p.syntaxError()
		}
	case p.atSelect():
		// with insert_cmd INTO xfullname idlist_opt stay on the stack
		// below the select.
		p.stk += stkInsertSelect
		s, err := p.selectStmt()
		p.stk -= stkInsertSelect
		if err != nil {
			return nil, err
		}
		if ins.Select = s.(*Select); ins.Select.Values && ins.Select.Prior == nil {
			// As in sqlite3, the row does not see a WITH between it and INTO.
			ins.Values, ins.Select = exprsOf(ins.Select.Columns), nil
		}
	default:
		return nil, p.syntaxError()
	}
	if t := p.peek(); t.Keyword("ON") || t.Keyword("RETURNING") {
		return nil, unsupportedf("%s", strings.ToUpper(t.Text))
	}
	return ins, nil
}

// parseConstant is sqlite3ExprListIsConstant before name resolution: no
// names but TRUE and FALSE, no functions but constant ones, nor with noIs
// any IS or IS NOT.
func parseConstant(row []*Expr, noIs bool) bool {
	var ok func(e *Expr) bool
	ok = func(e *Expr) bool {
		if e == nil {
			return true
		}
		switch e.Op {
		case OpSelect, OpExists:
			return false
		case OpIn:
			if e.hasQuery() {
				return false
			}
		case OpID:
			return constantOrFunction(e)
		case OpIs, OpIsNot:
			if noIs {
				return false
			}
		case OpFunction:
			// exprNodeIsConstantFunction.
			if !function.Constant(e.Text, len(e.List)) {
				return false
			}
		}
		if !ok(e.Left) || !ok(e.Right) {
			return false
		}
		for _, x := range e.List {
			if !ok(x) {
				return false
			}
		}
		return true
	}
	for _, e := range row {
		if !ok(e) {
			return false
		}
	}
	return true
}

// noAffinity is exprListIsNoAffinity for a constant row: no CAST at the
// top of an expression (or under COLLATE).
func noAffinity(row []*Expr) bool {
	if !parseConstant(row, false) {
		return false
	}
	for _, e := range row {
		for e.Op == OpCollate {
			e = e.Left
		}
		if e.Op == OpCast {
			return false
		}
	}
	return true
}

// ParseNext parses the first statement of sql and returns it with the
// text after it (sqlite3_prepare's tail). A statement that is only ";"
// returns a nil Stmt. cat, if not nil, answers the semantic checks of
// CREATE TABLE, and coder, if not nil, codes the rows of VALUES.
func ParseNext(sql string, cat Catalog, coder RowCoder) (Stmt, string, error) {
	p, err := newParser(sql)
	if err != nil {
		return nil, "", err
	}
	p.cat, p.coder = cat, coder
	switch t := p.peek(); {
	case t.Kind == EOF:
		return nil, "", nil
	case t.Is(";"):
		return nil, sql[t.End:], nil
	}
	s, err := p.parseOne()
	if err == nil {
		if t := p.peek(); t.Kind != EOF && !t.Is(";") {
			err = p.syntaxError()
		}
	}
	if err = p.withHeight(err); err != nil {
		return nil, "", err
	}
	if t := p.peek(); t.Is(";") {
		return s, sql[t.End:], nil
	}
	return s, "", nil
}

// idList parses LP idlist RP, at its "(".
func (p *parser) idList() ([]string, error) {
	p.pos++
	var names []string
	for {
		if !p.isNm(p.pos) {
			return nil, p.syntaxError()
		}
		names = append(names, p.next().Text)
		if p.acceptPunct(")") {
			return names, nil
		}
		if !p.acceptPunct(",") {
			return nil, p.syntaxError()
		}
	}
}
