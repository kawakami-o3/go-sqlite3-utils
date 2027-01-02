package parse

import "strings"

// Delete is `DELETE FROM [schema.]table [AS alias] [WHERE expr]`.
type Delete struct {
	With  *With // or nil
	Table TableRef
	Where *Expr
	// Coroutines are those of the statement, see setCoroutines.
	Coroutines []*TableRef
}

func (*Delete) stmt() {}

// Stack entries below the WHERE expression of a DELETE: with, DELETE,
// FROM, xfullname, indexed_opt and WHERE above the bottom entry (cmd ::=
// with DELETE FROM xfullname indexed_opt where_opt_ret).
const stkDeleteWhere = 7

// deleteStmt parses a DELETE statement. xfullname takes an alias only
// after AS; ORDER BY and LIMIT are not in the default build's grammar.
func (p *parser) deleteStmt() (Stmt, error) {
	p.pos++ // DELETE
	if !p.acceptKeyword("FROM") {
		return nil, p.syntaxError()
	}
	ref, err := p.xfullname()
	if err != nil {
		return nil, err
	}
	d := &Delete{Table: ref}
	if p.acceptKeyword("WHERE") {
		p.stk += stkDeleteWhere
		w, err := p.expr(precOr)
		p.stk -= stkDeleteWhere
		if err != nil {
			return nil, err
		}
		d.Where = w
	}
	if t := p.peek(); t.Keyword("RETURNING") {
		return nil, unsupportedf("%s", strings.ToUpper(t.Text))
	}
	return d, nil
}

// xfullname parses `nm[.nm] [AS nm]` and then indexed_opt, which is
// refused. An alias needs AS.
func (p *parser) xfullname() (TableRef, error) {
	var ref TableRef
	if !p.isNm(p.pos) {
		return ref, p.syntaxError()
	}
	ref.Name = p.next().Text
	if p.acceptPunct(".") {
		if !p.isNm(p.pos) {
			return ref, p.syntaxError()
		}
		ref.Schema, ref.Name = ref.Name, p.next().Text
	}
	if p.acceptKeyword("AS") {
		if !p.isNm(p.pos) {
			return ref, p.syntaxError()
		}
		ref.Alias = p.next().Text
	}
	if p.peek().Keyword("NOT") {
		// NOT INDEXED: the grammar expects INDEXED after NOT, so anything
		// else is a syntax error at that token.
		p.pos++
		if !p.peek().Keyword("INDEXED") {
			return ref, p.syntaxError()
		}
		return ref, unsupportedf("INDEXED BY")
	}
	if p.peek().Keyword("INDEXED") {
		return ref, unsupportedf("INDEXED BY")
	}
	return ref, nil
}
