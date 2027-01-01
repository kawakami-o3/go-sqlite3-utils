package parse

import (
	"errors"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/function"
)

// Insert is `INSERT INTO [schema.]table [(columns)] source`.
type Insert struct {
	Schema  string   // the schema as written, or ""
	Table   string   // the table name
	Columns []string // the column list, or nil
	// The source: VALUES rows, a SELECT, or DEFAULT VALUES (all nil).
	Values [][]*Expr
	Select *Select
	// ValuesCoroutine is set when sqlite3MultiValues would code a
	// multi-row VALUES as a co-routine while parsing (every row constant,
	// the first one without affinity); otherwise it builds a compound
	// SELECT.
	ValuesCoroutine bool
	// ValuesMixed is set when only some of the rows would be a co-routine,
	// a term of the UNION ALL of the others.
	ValuesMixed bool
	// WrongTerms is set when the row after Values, of a co-routine, has
	// another number of terms (ErrValuesTerms). sqlite3 has coded Values by
	// then, whose errors come first, and parses no further.
	WrongTerms bool
}

func (*Insert) stmt() {}

// ErrValuesTerms is sqlite3SelectWrongNumTermsError for VALUES.
var ErrValuesTerms = errors.New("all VALUES must have the same number of terms")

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
	switch t := p.peek(); {
	case t.Keyword("DEFAULT"):
		p.pos++
		if !p.acceptKeyword("VALUES") {
			return nil, p.syntaxError()
		}
	case t.Keyword("VALUES"):
		if err := p.values(ins); err != nil {
			return nil, err
		}
		if p.compoundOp() == "" {
			break
		}
		if len(ins.Values) > 1 {
			return nil, unsupportedf("VALUES with several rows")
		}
		// The first SELECT of a compound one.
		first := &Select{Values: true, ID: p.nSelect, NumSelects: &p.nSelect}
		for _, e := range ins.Values[0] {
			first.Columns = append(first.Columns, ResultColumn{Expr: e})
		}
		ins.Values, ins.ValuesCoroutine = nil, false
		p.stk += stkInsertSelect
		s, err := p.compound(first)
		p.stk -= stkInsertSelect
		if err != nil {
			return nil, err
		}
		ins.Select = s.(*Select)
	case t.Keyword("SELECT"):
		// with insert_cmd INTO xfullname idlist_opt stay on the stack
		// below the select.
		p.stk += stkInsertSelect
		s, err := p.selectStmt()
		p.stk -= stkInsertSelect
		if err != nil {
			return nil, err
		}
		ins.Select = s.(*Select)
	case t.Keyword("WITH"):
		return nil, unsupportedf("WITH")
	default:
		return nil, p.syntaxError()
	}
	if t := p.peek(); t.Keyword("ON") || t.Keyword("RETURNING") {
		return nil, unsupportedf("%s", strings.ToUpper(t.Text))
	}
	return ins, nil
}

// values parses VALUES (exprs), ... and, for a multi-row list, makes the
// term-count check of sqlite3MultiValues as each row is read.
func (p *parser) values(ins *Insert) error {
	p.pos++ // VALUES
	ins.ValuesCoroutine = true
	run := false // the row before is of a co-routine
	for {
		if !p.acceptPunct("(") {
			return p.syntaxError()
		}
		var row []*Expr
		for {
			e, err := p.sub(8, func() (*Expr, error) { return p.expr(precOr) })
			if err != nil {
				return err
			}
			row = append(row, e)
			if p.acceptPunct(")") {
				break
			}
			if !p.acceptPunct(",") {
				return p.syntaxError()
			}
		}
		if len(ins.Values) == 0 {
			p.nSelect++
		}
		if n := len(ins.Values); n > 0 {
			before := run
			run = parseConstant(row, true) && (run || noAffinity(ins.Values[n-1]))
			if !run {
				ins.ValuesMixed = ins.ValuesMixed || before
				ins.ValuesCoroutine = false
			} else if ins.ValuesMixed = !ins.ValuesCoroutine; len(row) != len(ins.Values[n-1]) {
				// The parser takes the row once it has seen a token that may
				// follow it.
				if t := p.peek(); !(t.Is(",") || t.Is(";") || p.pos == len(p.toks)-1 || t.Keyword("ON") || t.Keyword("RETURNING") || p.compoundOp() != "") {
					return p.syntaxError()
				}
				ins.WrongTerms = true
				p.pos = len(p.toks) - 1
				return nil
			}
		}
		ins.Values = append(ins.Values, row)
		if !p.acceptPunct(",") {
			return nil
		}
	}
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
// CREATE TABLE.
func ParseNext(sql string, cat Catalog) (Stmt, string, error) {
	p, err := newParser(sql)
	if err != nil {
		return nil, "", err
	}
	p.cat = cat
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
