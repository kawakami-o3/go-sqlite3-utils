package parse

import "errors"

// ErrValuesTerms is sqlite3SelectWrongNumTermsError for VALUES.
var ErrValuesTerms = errors.New("all VALUES must have the same number of terms")

// A VALUES of several rows is one of two things (sqlite3MultiValues). The
// rows after the first that are constant make a co-routine with the one before
// them, and the VALUES is a SELECT * FROM it. Any other row is a term of a
// UNION ALL, and so is every row after a WITH. A VALUES may have both.
//
// sqlite3 codes the co-routines while it parses, ahead of the rest of the
// statement and even if that drops the expression they are in.

// RowCoder codes a constant row of a co-routine, as the parser of sqlite3 does,
// for the error in it. first is set for the first row, which is coded as a
// SELECT.
type RowCoder func(row []*Expr, first bool) error

// setCoroutines hands the statement s the co-routines that the parser has found
// in it.
func setCoroutines(s Stmt, refs []*TableRef) {
	switch s := s.(type) {
	case *Select:
		s.Coroutines = refs
	case *Insert:
		s.Coroutines = refs
	case *Update:
		s.Coroutines = refs
	case *Delete:
		s.Coroutines = refs
	case *CreateTable:
		s.Coroutines = refs
	}
}

// values parses VALUES and its rows, from after the keyword.
func (p *parser) values() (*Select, error) {
	sel := &Select{Values: true}
	var err error
	if sel.Columns, err = p.valuesRow(3); err != nil {
		return nil, err
	}
	p.number(sel)
	for p.acceptPunct(",") {
		row, err := p.valuesRow(4)
		if err != nil {
			return nil, err
		}
		sel = p.addRow(sel, row)
	}
	return sel, nil
}

// valuesRow parses LP nexprlist RP, a row of VALUES. The parser's stack has stk
// entries up to the LP: the bottom one, and VALUES LP or mvalues COMMA LP.
func (p *parser) valuesRow(stk int) ([]ResultColumn, error) {
	if !p.acceptPunct("(") {
		return nil, p.syntaxError()
	}
	var row []ResultColumn
	for {
		if len(row) == 1 {
			stk += 2 // nexprlist COMMA
		}
		e, err := p.sub(stk, func() (*Expr, error) { return p.expr(precOr) })
		if err != nil {
			return nil, err
		}
		row = append(row, ResultColumn{Expr: e})
		if p.acceptPunct(")") {
			return row, nil
		}
		if !p.acceptPunct(",") {
			return nil, p.syntaxError()
		}
	}
}

// addRow is sqlite3MultiValues: the VALUES sel with another row.
func (p *parser) addRow(sel *Select, cols []ResultColumn) *Select {
	row := exprsOf(cols)
	started := sel.From != nil
	if p.hasWith || p.loading || !parseConstant(row, true) || !started && !noAffinity(exprsOf(sel.Columns)) {
		s := &Select{Values: true, Columns: cols, Prior: sel, Op: "UNION ALL"}
		s.MultiValue = !started && (sel.Prior == nil || sel.MultiValue)
		sel.MultiValue = false
		return p.number(s)
	}
	if !started {
		first := sel
		sel = &Select{Columns: []ResultColumn{{Star: true}}, From: []*TableRef{{Sub: first, Coroutine: true}},
			Prior: first.Prior, Op: first.Op, Values: first.Prior != nil}
		first.Prior, first.Op = nil, ""
		p.number(sel)
		p.coroutines = append(p.coroutines, sel.From[0])
		p.codeRow(exprsOf(first.Columns), true)
	}
	from := sel.From[0]
	if len(row) != len(from.Sub.Columns) {
		p.fail(ErrValuesTerms)
		return sel
	}
	p.codeRow(row, false)
	from.Rows = append(from.Rows, row)
	return sel
}

// codeRow reports the error that coding the row makes: none for literals.
func (p *parser) codeRow(row []*Expr, first bool) {
	if p.coder == nil || p.heightErr != nil {
		return
	}
	for _, e := range row {
		if e.Left != nil || e.Right != nil || e.List != nil {
			p.fail(p.coder(row, first))
			return
		}
	}
}

func exprsOf(cols []ResultColumn) []*Expr {
	row := make([]*Expr, len(cols))
	for i, rc := range cols {
		row[i] = rc.Expr
	}
	return row
}
