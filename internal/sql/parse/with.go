package parse

import "fmt"

// With is a WITH clause: its common table expressions.
type With struct{ Tables []*CommonTable }

// CommonTable is a common table expression: name (columns) AS (select). Its
// SELECT is shared by the copies of the statement, and copied where it is read.
type CommonTable struct {
	Name string
	// Columns is the column list, or nil.
	Columns     []string
	Select      *Select
	Materialize Materialize
}

// Materialize is what a common table expression says about keeping its rows
// (M10d_Any, M10d_Yes, M10d_No).
type Materialize int

const (
	MaterializeAny Materialize = iota
	MaterializeYes             // AS MATERIALIZED
	MaterializeNo              // AS NOT MATERIALIZED
)

// with parses WITH [RECURSIVE] wqlist, and returns the number of entries it
// leaves on the parser's stack.
func (p *parser) with() (*With, int, error) {
	p.pos++
	stk := 2 // WITH wqlist
	if p.acceptKeyword("RECURSIVE") {
		stk++
	}
	w := &With{}
	for {
		n := stk + 3 // WITH withnm eidlist_opt wqas LP
		if len(w.Tables) > 0 {
			n += 2 // wqlist COMMA
		}
		p.stk += n
		t, err := p.commonTable()
		p.stk -= n
		if err != nil {
			return nil, 0, err
		}
		for _, o := range w.Tables {
			if EqualName(o.Name, t.Name) {
				p.fail(fmt.Errorf("duplicate WITH table name: %s", t.Name))
			}
		}
		w.Tables = append(w.Tables, t)
		if !p.acceptPunct(",") {
			return w, stk, nil
		}
	}
}

// commonTable parses wqitem.
func (p *parser) commonTable() (*CommonTable, error) {
	if !p.isNm(p.pos) {
		return nil, p.syntaxError()
	}
	t := &CommonTable{Name: p.next().Text}
	p.hasWith = true
	var err error
	if p.peek().Is("(") {
		if t.Columns, err = p.eidlist(); err != nil {
			return nil, err
		}
	}
	if err := p.expectKeyword("AS"); err != nil {
		return nil, err
	}
	if p.acceptKeyword("NOT") {
		t.Materialize = MaterializeNo
		if err := p.expectKeyword("MATERIALIZED"); err != nil {
			return nil, err
		}
	} else if p.acceptKeyword("MATERIALIZED") {
		t.Materialize = MaterializeYes
	}
	if !p.acceptPunct("(") || !p.atSelect() {
		return nil, p.syntaxError()
	}
	t.Select, err = p.parenSelect()
	return t, err
}

// withSelect parses the SELECT after the WITH clause w, which has left stk
// entries on the stack.
func (p *parser) withSelect(w *With, stk int) (Stmt, error) {
	p.stk += stk
	defer func() { p.stk -= stk }()
	s, err := p.selectNoWith()
	if err != nil {
		return nil, err
	}
	s.(*Select).With = w
	return s, nil
}
