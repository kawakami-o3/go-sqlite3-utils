package parse

import (
	"fmt"
	"slices"
)

// JoinType is how a table of a FROM clause is joined to those to the left of
// it (sqlite3's JT_* flags).
type JoinType int

const (
	JoinInner JoinType = 1 << iota
	JoinCross
	JoinNatural
	JoinLeft
	JoinRight
	JoinOuter
	// JoinLTORJ marks the tables to the left of a RIGHT or FULL JOIN.
	JoinLTORJ
)

// TableRef is a table of a FROM clause.
type TableRef struct {
	Schema, Name, Alias string
	Sub                 *Select // a subquery, in place of a name, or nil
	// Join is 0 for the first table. On is its ON clause, and Using the columns
	// of its USING; both are nil without one.
	Join  JoinType
	On    *Expr
	Using []string
	// Coroutine is set for rows of VALUES that are coded ahead of the
	// statement: Sub is the first one, and Rows are the others.
	Coroutine bool
	Rows      [][]*Expr
}

// maxFrom is SQLITE_MAX_SRCLIST.
const maxFrom = 200

// from parses what follows FROM.
func (p *parser) from() ([]*TableRef, error) {
	list, err := p.tables(stkFromParen)
	markLeftOfRight(list)
	return list, err
}

// markLeftOfRight is the JoinLTORJ of sqlite3SrcListShiftJoinType.
func markLeftOfRight(list []*TableRef) {
	right := false
	for _, t := range slices.Backward(list) {
		if right {
			t.Join |= JoinLTORJ
		}
		right = right || t.Join&JoinRight != 0
	}
}

// tables parses a seltablist. stk counts the stack entries up to and with a "("
// in the place of its first table.
func (p *parser) tables(stk int) ([]*TableRef, error) {
	var list []*TableRef
	for {
		join := JoinType(0)
		if list != nil {
			switch t := p.peek(); {
			case t.Is(",") || t.Keyword("JOIN"):
				p.pos++
				join = JoinInner
			case p.class(p.pos) == kwJoin:
				var err error
				if join, err = p.joinType(); err != nil {
					return nil, err
				}
			default:
				return list, nil
			}
		}
		items, err := p.fromItem(stk, list == nil)
		if err != nil {
			return nil, err
		}
		if list != nil {
			items[0].Join = join
		}
		if list = append(list, items...); len(list) > maxFrom {
			p.fail(fmt.Errorf("too many FROM clause terms, max: %d", maxFrom))
		}
	}
}

// joinType parses JOIN_KW nm nm JOIN (sqlite3JoinType).
func (p *parser) joinType() (JoinType, error) {
	var join JoinType
	words, known := "", true
	for i := 0; i == 0 || i < 3 && p.isNm(p.pos); i++ {
		t := p.next()
		word := p.sql[t.Pos:t.End]
		if i > 0 {
			words += " "
		}
		words += word
		switch UpperName(word) {
		case "NATURAL":
			join |= JoinNatural
		case "LEFT":
			join |= JoinLeft | JoinOuter
		case "OUTER":
			join |= JoinOuter
		case "RIGHT":
			join |= JoinRight | JoinOuter
		case "FULL":
			join |= JoinLeft | JoinRight | JoinOuter
		case "INNER":
			join |= JoinInner
		case "CROSS":
			join |= JoinInner | JoinCross
		default:
			known = false
		}
	}
	if !p.acceptKeyword("JOIN") {
		return 0, p.syntaxError()
	}
	if !known || join&(JoinInner|JoinOuter) == JoinInner|JoinOuter || join&(JoinOuter|JoinLeft|JoinRight) == JoinOuter {
		p.fail(fmt.Errorf("unknown join type: %s", words))
	}
	return join, nil
}

// fromItem parses a table, or a SELECT or a seltablist in parentheses, with its
// alias and its ON or USING. The result has several tables only for a
// seltablist at the start of another.
func (p *parser) fromItem(stk int, first bool) ([]*TableRef, error) {
	ref := &TableRef{}
	var inner []*TableRef
	nStk := 3 // nm dbnm as
	t := p.peek()
	if p.acceptPunct("(") {
		nStk = 4 // LP select RP as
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
			inner, err = p.tables(stk + 2)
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
	alias := ""
	if p.acceptKeyword("AS") {
		n := p.peek()
		if !p.isNm(p.pos) {
			return nil, p.syntaxError()
		}
		p.pos++
		alias = n.Text
	} else if n := p.peek(); p.isIds(p.pos) {
		p.pos++
		alias = n.Text
	}
	if n := p.peek(); n.Keyword("INDEXED") || n.Keyword("NOT") {
		if t.Is("(") {
			return nil, p.syntaxError()
		}
		return nil, fmt.Errorf("unsupported: INDEXED BY")
	}
	on, using, err := p.onUsing(stk + nStk)
	if err != nil {
		return nil, err
	}
	if first && (on != nil || using != nil) {
		clause := "USING"
		if on != nil {
			clause = "ON"
		}
		p.fail(fmt.Errorf("a JOIN clause is required before %s", clause))
	}
	switch {
	case first && inner != nil && alias == "":
		return inner, nil
	case len(inner) == 1:
		// The alias inside the parentheses is lost.
		ref = inner[0]
	case inner != nil:
		markLeftOfRight(inner)
		ref.Sub = p.number(&Select{Columns: []ResultColumn{{Star: true}}, From: inner, Nested: true})
	}
	ref.Alias, ref.On, ref.Using = alias, on, using
	return []*TableRef{ref}, nil
}

// onUsing parses on_using. stk counts the stack entries below it.
func (p *parser) onUsing(stk int) (on *Expr, using []string, err error) {
	if p.acceptKeyword("ON") {
		on, err = p.sub(stk+1, func() (*Expr, error) { return p.expr(precOr) })
		return on, nil, err
	}
	if !p.acceptKeyword("USING") {
		return nil, nil, nil
	}
	if !p.acceptPunct("(") {
		return nil, nil, p.syntaxError()
	}
	for {
		if !p.isNm(p.pos) {
			return nil, nil, p.syntaxError()
		}
		if err := p.need(stk + min(3+2*len(using), 5)); err != nil { // USING LP idlist COMMA nm
			return nil, nil, err
		}
		using = append(using, p.next().Text)
		if err := p.need(stk + 4); err != nil { // USING LP idlist RP
			return nil, nil, err
		}
		if p.acceptPunct(")") {
			return nil, using, nil
		}
		if !p.acceptPunct(",") {
			return nil, nil, p.syntaxError()
		}
	}
}
