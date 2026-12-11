package parse

import (
	"fmt"
	"strings"
)

// Update is `UPDATE [schema.]table [AS alias] SET col = expr, ... [WHERE
// expr]`.
type Update struct {
	Table TableRef
	Set   []SetItem
	Where *Expr
}

// SetItem is one `col = expr` of a SET list.
type SetItem struct {
	Column string
	Expr   *Expr
}

func (*Update) stmt() {}

// Stack entries below the expressions of an UPDATE (cmd ::= with UPDATE
// orconf xfullname indexed_opt SET setlist from where_opt_ret): the first
// SET expression has with, UPDATE, orconf, xfullname, indexed_opt, SET,
// nm and EQ above the bottom entry; a later one has setlist COMMA nm EQ in
// place of nm EQ; the WHERE has setlist, from and WHERE after SET.
const (
	stkUpdateSet1  = 9
	stkUpdateSetN  = 11
	stkUpdateWhere = 10
)

// maxSetList is SQLITE_MAX_COLUMN, checked by sqlite3ExprListCheckLength.
const maxSetList = 2000

// updateStmt parses an UPDATE statement. ORDER BY and LIMIT are not in the
// default build's grammar.
func (p *parser) updateStmt() (Stmt, error) {
	p.pos++ // UPDATE
	if p.peek().Keyword("OR") {
		// orconf ::= OR resolvetype.
		p.pos++
		switch t := p.peek(); {
		case t.Keyword("ROLLBACK"), t.Keyword("ABORT"), t.Keyword("FAIL"), t.Keyword("IGNORE"), t.Keyword("REPLACE"):
			return nil, unsupportedf("UPDATE OR")
		}
		return nil, p.syntaxError()
	}
	ref, err := p.xfullname()
	if err != nil {
		return nil, err
	}
	u := &Update{Table: ref}
	if !p.acceptKeyword("SET") {
		return nil, p.syntaxError()
	}
	for {
		if p.peek().Kind == Punct && p.peek().Text == "(" {
			return nil, unsupportedf("row values in SET")
		}
		if !p.isNm(p.pos) {
			return nil, p.syntaxError()
		}
		col := p.next().Text
		// The tokenizer makes TK_EQ of both = and ==.
		if !p.acceptPunct("=") && !p.acceptPunct("==") {
			return nil, p.syntaxError()
		}
		stk := stkUpdateSet1
		if len(u.Set) > 0 {
			stk = stkUpdateSetN
		}
		p.stk += stk
		e, err := p.expr(precOr)
		p.stk -= stk
		if err != nil {
			return nil, err
		}
		u.Set = append(u.Set, SetItem{Column: col, Expr: e})
		if !p.acceptPunct(",") {
			break
		}
	}
	if p.peek().Keyword("FROM") {
		return nil, unsupportedf("UPDATE ... FROM")
	}
	if p.acceptKeyword("WHERE") {
		p.stk += stkUpdateWhere
		w, err := p.expr(precOr)
		p.stk -= stkUpdateWhere
		if err != nil {
			return nil, err
		}
		u.Where = w
	}
	if len(u.Set) > maxSetList {
		return nil, fmt.Errorf("too many columns in set list")
	}
	if t := p.peek(); t.Keyword("RETURNING") {
		return nil, unsupportedf("%s", strings.ToUpper(t.Text))
	}
	return u, nil
}
