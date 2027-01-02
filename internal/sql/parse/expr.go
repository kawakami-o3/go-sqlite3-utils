package parse

import (
	"fmt"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/function"
)

// Op is the kind of an expression node. The names follow sqlite3's TK_*
// codes, since code generation follows sqlite3's per-node rules.
type Op int

const (
	OpInteger   Op = iota + 1 // Text: the literal (decimal or hex)
	OpFloat                   // Text: the literal
	OpString                  // Text: the string
	OpBlob                    // Text: the hex digits
	OpNull                    //
	OpID                      // Column (and Table, Schema): a possibly qualified name
	OpTrueFalse               // TRUE or FALSE, after name resolution; Text is "true" or "false"
	OpAnd
	OpOr
	OpNot
	OpEq
	OpNe
	OpLt
	OpLe
	OpGt
	OpGe
	OpIs
	OpIsNot
	OpIsNull
	OpNotNull
	OpBetween  // Left BETWEEN List[0] AND List[1]
	OpIn       // Left IN (List...), or Left IN (SELECT ...) with a Query
	OpCase     // CASE [Left] WHEN List[0] THEN List[1] ... [ELSE List[n-1]] END
	OpCast     // CAST(Left AS Text)
	OpCollate  // Left COLLATE Text
	OpFunction // Text(List...)
	OpPlus
	OpMinus
	OpStar
	OpSlash
	OpRem
	OpConcat
	OpBitAnd
	OpBitOr
	OpLShift
	OpRShift
	OpUMinus
	OpUPlus
	OpBitNot
	OpTruth  // IS [NOT] TRUE/FALSE, after name resolution (sqlite3's TK_TRUTH)
	OpColumn // a resolved column (set by name resolution)
	OpLimit  // LIMIT Left [OFFSET Right] (sqlite3's TK_LIMIT)
	OpVector // (List...): a row value, of two or more
	OpSelect // (SELECT ...): Query
	OpExists // EXISTS (SELECT ...): Query
	// OpSelectColumn is column ColIdx of the subquery Left, an OpSelect, in the
	// place of one of Cursor values (sqlite3's TK_SELECT_COLUMN). The columns
	// share Left, and so do their copies: the subquery runs for the first.
	OpSelectColumn
)

// Flags on expression nodes.
const (
	// FlagIsTrue / FlagIsFalse mark an integer literal from the parser that
	// is known non-zero / zero (sqlite3's EP_IsTrue / EP_IsFalse).
	FlagIsTrue = 1 << iota
	FlagIsFalse
	// FlagInfixFunc marks a LIKE / GLOB / -> / ->> written as an operator.
	FlagInfixFunc
	// FlagDistinct marks a function call with DISTINCT, FlagStar one with *.
	FlagDistinct
	FlagStar
	// FlagAgg marks a call that name resolution found to be of an
	// aggregate function (sqlite3's TK_AGG_FUNCTION).
	FlagAgg
	// FlagHasAgg marks an expression resolved as a whole that calls an
	// aggregate of its own query, maybe in a subquery (sqlite3's EP_Agg).
	FlagHasAgg
	// FlagParen marks an expression written inside parentheses.
	FlagParen
	// FlagQuoted marks an OpID whose column name was quoted ("x", [x],
	// `x` or 'x'); FlagDblQuoted one quoted with double quotes
	// (sqlite3's EP_Quoted / EP_DblQuoted).
	FlagQuoted
	FlagDblQuoted
	// FlagCommuted marks a comparison whose operands were swapped by WHERE
	// analysis while their collations differ (sqlite3's EP_Commuted).
	FlagCommuted
	// FlagCollate marks a COLLATE and the operators put over it (sqlite3's
	// EP_Collate). An operator does not get it when name resolution replaces
	// an operand by the expression of an alias. A COLLATE without it is one
	// that flattening put around the expression of a subquery's column: it
	// gives the collation, but is not an explicit COLLATE.
	FlagCollate
	// FlagSubquery marks a subquery and the operators the parser put over it
	// (sqlite3's EP_Subquery). An operator does not get it when name
	// resolution or flattening replaces an operand by one with a subquery.
	FlagSubquery
	// FlagOuterON marks the nodes of an ON clause of an outer join, and its
	// USING terms, and FlagInnerON those of another join (sqlite3's EP_OuterON
	// and EP_InnerON). Expr.Join is the cursor of the table on the right.
	FlagOuterON
	FlagInnerON
	// FlagCanBeNull marks a column of a table that an outer join may put a row
	// of NULLs in the place of, whatever its NOT NULL (sqlite3's EP_CanBeNull).
	FlagCanBeNull
	// FlagUnlikely marks a resolved call of likely(), unlikely() or
	// likelihood() (sqlite3's EP_Unlikely).
	FlagUnlikely
	// FlagPure marks a resolved call in the definition of an index, which
	// runs as OP_PureFunc.
	FlagPure
	// FlagSubtypeArg marks an argument of a function that reads its subtype
	// (sqlite3's EP_SubtArg).
	FlagSubtypeArg

	// FlagsON are the marks of an ON clause.
	FlagsON = FlagOuterON | FlagInnerON
	// FlagPropagate are the flags an operator takes from its operands
	// (EP_Propagate).
	FlagPropagate = FlagCollate | FlagSubquery
)

// Expr is an expression node.
type Expr struct {
	Op    Op
	Text  string
	Left  *Expr
	Right *Expr
	List  []*Expr
	Flags int

	// Name parts of an OpID.
	Schema, Table, Column string

	// Set by name resolution for OpColumn: the FROM item and column index
	// (-1 for the rowid).
	Cursor, ColIdx int
	Join           int // see FlagOuterON
	// Tab is the table of an OpColumn (y.pTab), a *schema.Table.
	Tab any
	// Aff is the affinity the compiler gave an OpInteger, or 0.
	Aff byte
	// Fixed is the constant an OpColumn was replaced with by WHERE constant
	// propagation (sqlite3's EP_FixedCol), or nil.
	Fixed *Expr
	// AggInfo is the table of aggregates of a query in which a column or a call
	// of an aggregate function has index Agg (sqlite3's pAggInfo and iAgg), or
	// nil.
	AggInfo any
	Agg     int
	// AggDepth is how many SELECTs out from the one it is in an aggregate
	// function call belongs to (sqlite3's op2).
	AggDepth int
	// Query is the SELECT of an OpSelect, OpExists or OpIn: a *Select, or what
	// the compiler made of it.
	Query Query
	// Subrtn is the subroutine the compiler coded for the list of an IN or
	// a subquery (sqlite3's EP_Subrtn and y.sub), or nil. A copy keeps it.
	Subrtn any
	// Truth fields of OpTruth: Right is the TRUE/FALSE, Not is IS NOT.
	Not bool

	// Pos and End delimit the expression in the SQL text.
	Pos, End int
	// Height is sqlite3's nHeight: one more than the tallest operand.
	Height int
}

// Has reports whether all of flags are set.
func (e *Expr) Has(flags int) bool { return e.Flags&flags == flags }

// Query is the SELECT of a subquery in an expression.
type Query interface {
	// CopyQuery returns a deep copy.
	CopyQuery() Query
}

// Copy returns a deep copy of e.
func (e *Expr) Copy() *Expr {
	if e == nil {
		return nil
	}
	c := *e
	if e.Op != OpSelectColumn {
		c.Left = e.Left.Copy()
	}
	c.Right = e.Right.Copy()
	c.Fixed = e.Fixed.Copy()
	if e.List != nil {
		c.List = make([]*Expr, len(e.List))
		for i, x := range e.List {
			c.List[i] = x.Copy()
		}
	}
	if e.Query != nil {
		c.Query = e.Query.CopyQuery()
	}
	return &c
}

// hasQuery reports whether e itself is a subquery or an IN with one, as
// sqlite3 makes of a list of row values.
func (e *Expr) hasQuery() bool {
	return e.Query != nil || e.Op == OpIn && e.Left.Op == OpVector
}

// SelectColumn is column i of the subquery sel in the place of one of n values.
func SelectColumn(sel *Expr, i, n int) *Expr {
	return &Expr{Op: OpSelectColumn, Left: sel, ColIdx: i, Cursor: n, Pos: sel.Pos, End: sel.End, Height: 1}
}

// EachSubquery calls f with each subquery in e, but not with those inside of
// it.
func (e *Expr) EachSubquery(f func(e *Expr)) {
	if e == nil {
		return
	}
	e.Left.EachSubquery(f)
	e.Right.EachSubquery(f)
	if e.Query != nil {
		f(e)
	}
	for _, x := range e.List {
		x.EachSubquery(f)
	}
}

// HasSubquery reports whether there is a subquery in e.
func (e *Expr) HasSubquery() bool {
	found := false
	e.EachSubquery(func(*Expr) { found = true })
	return found
}

// ResultColumn is one item of a SELECT's result list.
type ResultColumn struct {
	Expr  *Expr  // nil for * and t.*
	Alias string // AS name
	Star  bool   // * or t.*
	Table string // t of t.*
	// Span is the text of the expression as written, used as the column
	// name when there is no alias.
	Span string
}

// int32Value reports the value of an integer literal that fits in 32 bits
// (sqlite3GetInt32 on the literal text).
func int32Value(text string) (int32, bool) {
	s := text
	if len(s) > 2 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X') {
		s = strings.TrimLeft(s[2:], "0")
		if len(s) > 8 {
			return 0, false
		}
		var u uint32
		for i := 0; i < len(s); i++ {
			u = u*16 + uint32(hexVal(s[i]))
		}
		if u&0x80000000 != 0 {
			return 0, false
		}
		return int32(u), true
	}
	s = strings.TrimLeft(s, "0")
	if len(s) > 10 {
		return 0, false
	}
	var v int64
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return 0, false
		}
		v = v*10 + int64(s[i]-'0')
	}
	if v > 2147483647 {
		return 0, false
	}
	return int32(v), true
}

func hexVal(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}

// intLiteral makes an OpInteger node. A literal that fits in 32 bits is
// marked as always true or false (sqlite3ExprAlloc).
func intLiteral(text string, pos, end int) *Expr {
	e := &Expr{Op: OpInteger, Text: text, Pos: pos, End: end}
	if v, ok := int32Value(text); ok {
		if v != 0 {
			e.Flags |= FlagIsTrue
		} else {
			e.Flags |= FlagIsFalse
		}
	}
	return e
}

// AlwaysTrue / AlwaysFalse are sqlite3's ExprAlwaysTrue / ExprAlwaysFalse: not
// for the ON clause of an outer join.
func (e *Expr) AlwaysTrue() bool  { return e.Flags&(FlagIsTrue|FlagOuterON) == FlagIsTrue }
func (e *Expr) AlwaysFalse() bool { return e.Flags&(FlagIsFalse|FlagOuterON) == FlagIsFalse }

// Binding powers, from sqlite3's parse.y precedence declarations.
const (
	precOr = iota + 1
	precAnd
	precNot
	precEq // IS MATCH LIKE BETWEEN IN ISNULL NOTNULL NE EQ
	precLt // GT LE LT GE
	precEscape
	precBit // & | << >>
	precPlus
	precStar
	precConcat
	precCollate
	precUnary
)

// Limits of sqlite3's parser, at their default values.
const (
	// maxExprDepth is SQLITE_MAX_EXPR_DEPTH, checked by
	// sqlite3ExprCheckHeight.
	maxExprDepth = 1000
	// maxFunctionArg is SQLITE_MAX_FUNCTION_ARG.
	maxFunctionArg = 1000
	// maxParserStack is SQLITE_MAX_PARSER_DEPTH: the most entries the LALR
	// parser's stack may hold.
	maxParserStack = 2500
)

// errTooDeep is sqlite3ExprCheckHeight's message.
var errTooDeep = fmt.Errorf("Expression tree is too large (maximum depth %d)", maxExprDepth)

// need reports sqlite3's "Recursion limit" when shifting a token would make
// the LALR parser's stack hold more than maxParserStack entries: p.stk
// entries below the construct being parsed and k of its own, the shifted
// token included. The recursive descent here keeps that count as it goes,
// using for each construct the entries sqlite3's grammar keeps on the
// stack (written next to each call), so that the same statements are
// refused; it also bounds the recursion.
func (p *parser) need(k int) error {
	if p.stk+k > maxParserStack {
		return fmt.Errorf("Recursion limit")
	}
	return nil
}

// node sets the height of e (exprSetHeight: one more than its tallest
// operand) and, if check is set, applies sqlite3ExprCheckHeight. As in
// sqlite3, an over-tall node is reported only when the parser moves on
// past the token that follows it (see Parse).
func (p *parser) node(e *Expr, check bool) *Expr {
	h := 0
	for _, x := range append([]*Expr{e.Left, e.Right}, e.List...) {
		if x == nil {
			continue
		}
		h = max(h, x.Height)
		if e.Op != OpCollate {
			e.Flags |= x.Flags & FlagPropagate
		}
	}
	if s, ok := e.Query.(*Select); ok {
		h = max(h, s.height())
	}
	e.Height = h + 1
	if check && e.Height > maxExprDepth && p.heightErr == nil {
		p.heightErr, p.heightPos = errTooDeep, p.pos
	}
	return e
}

func (p *parser) prev() Token { return p.toks[p.pos-1] }

// sub parses with n more stack entries below.
func (p *parser) sub(n int, f func() (*Expr, error)) (*Expr, error) {
	p.stk += n
	defer func() { p.stk -= n }()
	return f()
}

// expr parses an expression whose operators bind at least as tightly as
// minPrec.
func (p *parser) expr(minPrec int) (*Expr, error) { return p.exprUntil(minPrec, false) }

// exprUntil is expr; with stopAnd it also stops at an AND of its own level
// (not one inside an operand). That is the extent of BETWEEN's lower bound:
// sqlite3's grammar shifts every operator into it until the AND that
// between_op expects, but an AND met inside an OR's right operand binds
// there, so "x BETWEEN 0 OR 1 AND 2" is left without its AND.
func (p *parser) exprUntil(minPrec int, stopAnd bool) (*Expr, error) {
	left, err := p.unary()
	if err != nil {
		return nil, err
	}
	for {
		t := p.peek()
		op, prec := binaryOp(t)
		if prec != 0 {
			if prec < minPrec || (stopAnd && op == OpAnd) {
				return left, nil
			}
			if err := p.need(2); err != nil { // expr OP
				return nil, err
			}
			p.pos++
			right, err := p.sub(2, func() (*Expr, error) { return p.expr(prec + 1) })
			if err != nil {
				return nil, err
			}
			switch op {
			case OpAnd:
				left = p.exprAnd(left, right)
			case OpFunction:
				left = p.node(&Expr{Op: op, Text: t.Text, List: []*Expr{left, right}, Flags: FlagInfixFunc, Pos: left.Pos, End: right.End}, true)
			default:
				left = p.node(&Expr{Op: op, Left: left, Right: right, Pos: left.Pos, End: right.End}, true)
			}
			continue
		}
		if t.Keyword("COLLATE") {
			if precCollate < minPrec {
				return left, nil
			}
			if err := p.need(2); err != nil { // expr COLLATE
				return nil, err
			}
			p.pos++
			n := p.peek()
			if !p.isIds(p.pos) {
				return nil, p.syntaxError()
			}
			if err := p.need(3); err != nil { // expr COLLATE ids
				return nil, err
			}
			p.pos++
			left = p.node(&Expr{Op: OpCollate, Text: n.Text, Left: left, Flags: FlagCollate, Pos: left.Pos, End: n.End}, true)
			continue
		}
		if precEq < minPrec {
			return left, nil
		}
		next, ok, err := p.postfix(left)
		if err != nil {
			return nil, err
		}
		if !ok {
			return left, nil
		}
		left = next
	}
}

func binaryOp(t Token) (Op, int) {
	if t.Kind == Ident {
		switch UpperName(t.Text) {
		case "OR":
			return OpOr, precOr
		case "AND":
			return OpAnd, precAnd
		}
		return 0, 0
	}
	if t.Kind != Punct {
		return 0, 0
	}
	switch t.Text {
	case "=", "==":
		return OpEq, precEq
	case "!=", "<>":
		return OpNe, precEq
	case "<":
		return OpLt, precLt
	case "<=":
		return OpLe, precLt
	case ">":
		return OpGt, precLt
	case ">=":
		return OpGe, precLt
	case "&":
		return OpBitAnd, precBit
	case "|":
		return OpBitOr, precBit
	case "<<":
		return OpLShift, precBit
	case ">>":
		return OpRShift, precBit
	case "+":
		return OpPlus, precPlus
	case "-":
		return OpMinus, precPlus
	case "*":
		return OpStar, precStar
	case "/":
		return OpSlash, precStar
	case "%":
		return OpRem, precStar
	case "||":
		return OpConcat, precConcat
	case "->", "->>":
		return OpFunction, precConcat
	}
	return 0, 0
}

// exprAnd is sqlite3ExprAnd: an AND with an always-false side and no
// function call on either side is replaced by the integer 0.
func (p *parser) exprAnd(l, r *Expr) *Expr {
	if (l.AlwaysFalse() || r.AlwaysFalse()) && !l.hasFunc() && !r.hasFunc() {
		return p.node(&Expr{Op: OpInteger, Text: "0", Flags: FlagIsFalse, Pos: l.Pos, End: r.End}, false)
	}
	return p.node(&Expr{Op: OpAnd, Left: l, Right: r, Pos: l.Pos, End: r.End}, true)
}

// isNullExpr is sqlite3PExprIsNull: IS NULL / NOT NULL of a literal (under
// any unary + and -) is the integer 0 or 1.
func (p *parser) isNullExpr(op Op, left *Expr, end int) *Expr {
	x := left
	for x.Op == OpUPlus || x.Op == OpUMinus {
		x = x.Left
	}
	switch x.Op {
	case OpInteger, OpString, OpFloat, OpBlob:
		if op == OpNotNull {
			return p.node(&Expr{Op: OpInteger, Text: "1", Flags: FlagIsTrue, Pos: left.Pos, End: end}, false)
		}
		return p.node(&Expr{Op: OpInteger, Text: "0", Flags: FlagIsFalse, Pos: left.Pos, End: end}, false)
	}
	return p.node(&Expr{Op: op, Left: left, Pos: left.Pos, End: end}, true)
}

// postfix parses an operator of the IS / LIKE / BETWEEN / IN level after
// left. ok is false when the next token is not such an operator. The
// stack entries counted are those after left's own.
func (p *parser) postfix(left *Expr) (*Expr, bool, error) {
	t := p.peek()
	switch {
	case t.Keyword("ISNULL"), t.Keyword("NOTNULL"):
		if err := p.need(2); err != nil { // expr ISNULL
			return nil, false, err
		}
		p.pos++
		op := OpIsNull
		if t.Keyword("NOTNULL") {
			op = OpNotNull
		}
		return p.isNullExpr(op, left, t.End), true, nil
	case t.Keyword("IS"):
		// expr IS [NOT] [DISTINCT FROM] expr
		if err := p.need(2); err != nil {
			return nil, false, err
		}
		p.pos++
		n := 2
		op := OpIs
		if p.peek().Keyword("NOT") {
			if err := p.need(n + 1); err != nil {
				return nil, false, err
			}
			p.pos++
			n++
			op = OpIsNot
		}
		if p.peek().Keyword("DISTINCT") {
			if err := p.need(n + 1); err != nil {
				return nil, false, err
			}
			p.pos++
			n++
			if !p.peek().Keyword("FROM") {
				return nil, false, p.syntaxError()
			}
			if err := p.need(n + 1); err != nil {
				return nil, false, err
			}
			p.pos++
			n++
			if op == OpIs {
				op = OpIsNot
			} else {
				op = OpIs
			}
		}
		right, err := p.sub(n, func() (*Expr, error) { return p.expr(precEq + 1) })
		if err != nil {
			return nil, false, err
		}
		if right.Op == OpNull {
			// sqlite3PExprIs
			k := OpIsNull
			if op == OpIsNot {
				k = OpNotNull
			}
			return p.isNullExpr(k, left, right.End), true, nil
		}
		return p.node(&Expr{Op: op, Left: left, Right: right, Pos: left.Pos, End: right.End}, true), true, nil
	}
	not := false
	if t.Keyword("NOT") {
		// After an expression NOT can only begin NOT NULL, NOT LIKE,
		// NOT BETWEEN or NOT IN: sqlite3 shifts it, so what follows it
		// is where a syntax error is reported.
		if err := p.need(2); err != nil { // expr NOT
			return nil, false, err
		}
		p.pos++
		n := p.peek()
		switch {
		case n.Keyword("NULL"):
			if err := p.need(3); err != nil { // expr NOT NULL
				return nil, false, err
			}
			p.pos++
			return p.isNullExpr(OpNotNull, left, n.End), true, nil
		case n.Keyword("LIKE"), n.Keyword("GLOB"), n.Keyword("MATCH"), n.Keyword("REGEXP"),
			n.Keyword("BETWEEN"), n.Keyword("IN"):
			not = true
			t = n
		default:
			return nil, false, p.syntaxError()
		}
	}
	// The operator token: expr LIKE_KW, or expr NOT LIKE_KW (reduced to one
	// entry, likeop or between_op, right after).
	opEntries := 2
	if not {
		opEntries = 3
	}
	switch {
	case t.Keyword("LIKE"), t.Keyword("GLOB"), t.Keyword("MATCH"), t.Keyword("REGEXP"):
		if err := p.need(opEntries); err != nil {
			return nil, false, err
		}
		p.pos++
		if t.Keyword("MATCH") || t.Keyword("REGEXP") {
			return nil, false, fmt.Errorf("unsupported: %s operator", strings.ToUpper(t.Text))
		}
		// expr likeop expr [ESCAPE expr]
		right, err := p.sub(2, func() (*Expr, error) { return p.expr(precEq + 1) })
		if err != nil {
			return nil, false, err
		}
		args := []*Expr{right, left}
		end := right.End
		if p.peek().Keyword("ESCAPE") {
			if err := p.need(4); err != nil {
				return nil, false, err
			}
			p.pos++
			// The rule takes LIKE_KW's precedence, so the escape operand
			// extends over every operator binding tighter than =.
			esc, err := p.sub(4, func() (*Expr, error) { return p.expr(precEq + 1) })
			if err != nil {
				return nil, false, err
			}
			args = append(args, esc)
			end = esc.End
		}
		// The function is named as the operator was written, as in
		// sqlite3's error messages.
		e := p.node(&Expr{Op: OpFunction, Text: t.Text, List: args, Flags: FlagInfixFunc, Pos: left.Pos, End: end}, true)
		if not {
			e = p.node(&Expr{Op: OpNot, Left: e, Flags: FlagInfixFunc, Pos: left.Pos, End: end}, true)
		}
		return e, true, nil
	case t.Keyword("BETWEEN"):
		if err := p.need(opEntries); err != nil {
			return nil, false, err
		}
		p.pos++
		// expr between_op expr AND expr
		lo, err := p.sub(2, func() (*Expr, error) { return p.exprUntil(precOr, true) })
		if err != nil {
			return nil, false, err
		}
		if !p.peek().Keyword("AND") {
			return nil, false, p.syntaxError()
		}
		if err := p.need(4); err != nil {
			return nil, false, err
		}
		p.pos++
		hi, err := p.sub(4, func() (*Expr, error) { return p.expr(precEq + 1) })
		if err != nil {
			return nil, false, err
		}
		e := p.node(&Expr{Op: OpBetween, Left: left, List: []*Expr{lo, hi}, Pos: left.Pos, End: hi.End}, true)
		if not {
			e = p.node(&Expr{Op: OpNot, Left: e, Pos: left.Pos, End: hi.End}, true)
		}
		return e, true, nil
	case t.Keyword("IN"):
		e, err := p.in(left, not, opEntries)
		return e, err == nil, err
	}
	return nil, false, nil
}

// in parses the forms of expr in_op (parse.y), from the IN keyword: with a
// list, a SELECT, or the name of a table on the right.
func (p *parser) in(left *Expr, not bool, opEntries int) (*Expr, error) {
	if err := p.need(opEntries); err != nil { // expr in_op
		return nil, err
	}
	p.pos++
	if !p.peek().Is("(") {
		if !p.isNm(p.pos) {
			return nil, p.syntaxError()
		}
		sel, err := p.inTable()
		if err != nil {
			return nil, err
		}
		return p.inSelect(left, sel, not), nil
	}
	if err := p.need(3); err != nil { // expr in_op LP
		return nil, err
	}
	p.pos++
	if p.atSelect() {
		var sel *Select
		// The numbers of selectStmt count the bottom entry, here the LP.
		_, err := p.sub(2, func() (_ *Expr, err error) {
			sel, err = p.parenSelect()
			return nil, err
		})
		if err != nil {
			return nil, err
		}
		return p.inSelect(left, sel, not), nil
	}
	var list []*Expr
	if p.peek().Is(")") {
		if err := p.need(4); err != nil { // expr in_op LP exprlist
			return nil, err
		}
	} else {
		for {
			// The first element sits on expr in_op LP, the others on
			// expr in_op LP nexprlist COMMA.
			n := 3
			if len(list) > 0 {
				n = 5
			}
			x, err := p.sub(n, func() (*Expr, error) { return p.expr(precOr) })
			if err != nil {
				return nil, err
			}
			list = append(list, x)
			if p.peek().Is(")") {
				break
			}
			if !p.peek().Is(",") {
				return nil, p.syntaxError()
			}
			if err := p.need(5); err != nil {
				return nil, err
			}
			p.pos++
		}
	}
	if err := p.need(5); err != nil { // expr in_op LP exprlist RP
		return nil, err
	}
	p.pos++
	end := p.prev().End
	var e *Expr
	switch {
	case len(list) == 1 && list[0].Op == OpSelect: // expr IN (SELECT ...)
		return p.inSelect(left, list[0].Query.(*Select), not), nil
	case len(list) == 0:
		// expr IN () is false, and expr NOT IN () true; the left operand
		// stays, ANDed or ORed, if it has a function, which may be an
		// aggregate.
		b := &Expr{Op: OpTrueFalse, Text: "false", Flags: FlagIsFalse, Pos: left.Pos, End: end}
		if not {
			b.Text, b.Flags = "true", FlagIsTrue
		}
		e = p.node(b, false)
		if left.hasFunc() {
			op := OpAnd
			if not {
				op = OpOr
			}
			e = p.node(&Expr{Op: op, Left: e, Right: left, Pos: left.Pos, End: end}, true)
		}
		// sqlite3 builds the result in place of IN, without NOT.
		return e, nil
	case len(list) == 1 && parseConst(list[0]) && list[0].Op != OpCollate && left.Op != OpVector:
		// expr IN (constant) is expr == +constant.
		r := p.node(&Expr{Op: OpUPlus, Left: list[0], Pos: list[0].Pos, End: list[0].End}, true)
		e = p.node(&Expr{Op: OpEq, Left: left, Right: r, Pos: left.Pos, End: end}, true)
	default:
		if left.Op == OpVector {
			// sqlite3ExprListToValues.
			for _, x := range list {
				n, s := 1, ""
				if x.Op == OpVector {
					n, s = len(x.List), "s"
				}
				if n != len(left.List) {
					return nil, fmt.Errorf("IN(...) element has %d term%s - expected %d", n, s, len(left.List))
				}
			}
			var sel *Select
			for _, x := range list {
				row := &Select{Values: true, Prior: sel}
				if sel != nil {
					row.Op = "UNION ALL"
				}
				for _, x := range x.List {
					row.Columns = append(row.Columns, ResultColumn{Expr: x})
				}
				sel = p.number(row)
			}
			sel.MultiValue = sel.Prior != nil
			return p.inSelect(left, sel, not), nil
		}
		e = p.node(&Expr{Op: OpIn, Left: left, List: list, Pos: left.Pos, End: end}, true)
	}
	if not {
		e = p.node(&Expr{Op: OpNot, Left: e, Pos: left.Pos, End: end}, true)
	}
	return e, nil
}

// inTable parses nm dbnm paren_exprlist, a table on the right of IN, which
// stands for SELECT * FROM it.
func (p *parser) inTable() (*Select, error) {
	if err := p.need(3); err != nil { // expr in_op nm
		return nil, err
	}
	ref := &TableRef{Name: p.peek().Text}
	p.pos++
	if p.peek().Is(".") {
		if err := p.need(5); err != nil { // expr in_op nm DOT nm
			return nil, err
		}
		p.pos++
		if !p.isNm(p.pos) {
			return nil, p.syntaxError()
		}
		ref.Schema, ref.Name = ref.Name, p.peek().Text
		p.pos++
	}
	if p.peek().Is("(") {
		if err := p.need(6); err != nil { // expr in_op nm dbnm LP exprlist
			return nil, err
		}
		p.pos++
		if !p.acceptPunct(")") {
			return nil, fmt.Errorf("unsupported: table-valued functions")
		}
	}
	return p.number(&Select{Columns: []ResultColumn{{Star: true}}, From: []*TableRef{ref}}), nil
}

// inSelect makes left [NOT] IN (sel).
func (p *parser) inSelect(left *Expr, sel *Select, not bool) *Expr {
	end := p.prev().End
	e := p.node(&Expr{Op: OpIn, Left: left, Query: sel, Flags: FlagSubquery, Pos: left.Pos, End: end}, true)
	if not {
		e = p.node(&Expr{Op: OpNot, Left: e, Pos: left.Pos, End: end}, true)
	}
	return e
}

// parseConst is sqlite3ExprIsConstant as the parser calls it
// (exprNodeIsConstant with eCode 1 and pParse): no column or name, and
// only constant functions, with constant arguments. An unqualified, unquoted TRUE or FALSE it walks
// over becomes OpTrueFalse in place (sqlite3ExprIdToTrueFalse); the walk
// is in preorder and stops at the first node that is not constant.
func parseConst(e *Expr) bool {
	ok := true
	var walk func(e *Expr) bool // false: stop
	walk = func(e *Expr) bool {
		if e == nil {
			return true
		}
		switch e.Op {
		case OpSelect, OpExists:
			ok = false
			return false
		case OpFunction:
			for _, a := range e.List {
				if !walk(a) {
					return false
				}
			}
			if function.Constant(e.Text, len(e.List)) {
				return true
			}
			ok = false
			return false
		case OpID:
			ok = trueFalse(e)
			return ok
		case OpColumn:
			ok = false
			return false
		}
		if !walk(e.Left) || !walk(e.Right) {
			return false
		}
		for _, x := range e.List {
			if !walk(x) {
				return false
			}
		}
		if e.hasQuery() { // of an IN
			ok = false
		}
		return ok
	}
	walk(e)
	return ok
}

// trueFalse is sqlite3ExprIdToTrueFalse: it makes an unqualified, unquoted name
// TRUE or FALSE an OpTrueFalse in place, and reports whether e was one.
func trueFalse(e *Expr) bool {
	if e.Op != OpID || e.Table != "" || e.Schema != "" || e.Flags&FlagQuoted != 0 {
		return false
	}
	switch FoldName(e.Column) {
	case "true":
		*e = Expr{Op: OpTrueFalse, Text: "true", Column: e.Column, Flags: FlagIsTrue, Pos: e.Pos, End: e.End, Height: e.Height}
	case "false":
		*e = Expr{Op: OpTrueFalse, Text: "false", Column: e.Column, Flags: FlagIsFalse, Pos: e.Pos, End: e.End, Height: e.Height}
	default:
		return false
	}
	return true
}

// unary parses a prefix operator or a primary expression.
func (p *parser) unary() (*Expr, error) {
	t := p.peek()
	isOp := t.Kind == Punct && (t.Text == "-" || t.Text == "+" || t.Text == "~")
	if !t.Keyword("NOT") && !isOp {
		return p.primary()
	}
	if err := p.need(1); err != nil { // OP
		return nil, err
	}
	p.pos++
	prec := precUnary
	if !isOp {
		prec = precNot
	}
	x, err := p.sub(1, func() (*Expr, error) { return p.expr(prec) })
	if err != nil {
		return nil, err
	}
	op := OpNot
	switch t.Text {
	case "-":
		op = OpUMinus
	case "+":
		op = OpUPlus
	case "~":
		op = OpBitNot
	}
	// Grammar rule "expr ::= PLUS|MINUS expr": a unary + operand is
	// rewritten in place instead of nested.
	if (op == OpUMinus || op == OpUPlus) && x.Op == OpUPlus {
		x.Op = op
		x.Pos = t.Pos
		return x, nil
	}
	return p.node(&Expr{Op: op, Left: x, Pos: t.Pos, End: x.End}, true), nil
}

func (p *parser) syntaxError() error {
	t := p.peek()
	p.synPos = p.pos
	switch t.Kind {
	case EOF:
		return errIncomplete
	case Illegal:
		return fmt.Errorf("unrecognized token: \"%s\"", t.Text)
	}
	return fmt.Errorf("near \"%s\": syntax error", p.sql[t.Pos:t.End])
}

var errIncomplete = fmt.Errorf("incomplete input")

// leaf consumes a token that forms an expression by itself.
func (p *parser) leaf(e *Expr) (*Expr, error) {
	if err := p.need(1); err != nil {
		return nil, err
	}
	p.pos++
	return p.node(e, false), nil
}

func (p *parser) primary() (*Expr, error) {
	t := p.peek()
	switch t.Kind {
	case Integer:
		return p.leaf(intLiteral(t.Text, t.Pos, t.End))
	case Float:
		return p.leaf(&Expr{Op: OpFloat, Text: t.Text, Pos: t.Pos, End: t.End})
	case QNumber:
		e, err := dequoteNumber(t)
		if err != nil {
			return nil, err
		}
		return p.leaf(e)
	case String:
		if n := p.toks[p.pos+1]; n.Kind == Punct && n.Text == "." {
			return p.columnRef() // nm DOT nm, with nm a string
		}
		return p.leaf(&Expr{Op: OpString, Text: t.Text, Pos: t.Pos, End: t.End})
	case BlobLit:
		return p.leaf(&Expr{Op: OpBlob, Text: t.Text, Pos: t.Pos, End: t.End})
	case Variable:
		if p.vars == nil {
			return nil, fmt.Errorf("unsupported: bound parameters")
		}
		x, err := p.leaf(&Expr{Op: OpNull, Pos: t.Pos, End: t.End})
		p.fail(p.vars.assign(p.sql[t.Pos:t.End]))
		return x, err
	case Punct:
		if t.Text != "(" {
			return nil, p.syntaxError()
		}
		if err := p.need(1); err != nil { // LP
			return nil, err
		}
		p.pos++
		if p.atSelect() {
			// The numbers of selectStmt count the bottom entry, here the LP.
			return p.subquery(OpSelect, t.Pos)
		}
		x, err := p.sub(1, func() (*Expr, error) { return p.expr(precOr) })
		if err != nil {
			return nil, err
		}
		if p.peek().Is(",") {
			return p.vector(t.Pos, x)
		}
		if !p.peek().Is(")") {
			return nil, p.syntaxError()
		}
		if err := p.need(3); err != nil { // LP expr RP
			return nil, err
		}
		p.pos++
		x.Flags |= FlagParen
		x.Pos, x.End = t.Pos, p.prev().End
		return x, nil
	case Quoted:
		if p.toks[p.pos+1].Is("(") {
			return p.function()
		}
		return p.columnRef()
	case Ident:
		kw := UpperName(t.Text)
		lp := p.toks[p.pos+1].Is("(")
		// Keywords with an action of their own where an expression starts.
		switch kw {
		case "NULL":
			return p.leaf(&Expr{Op: OpNull, Pos: t.Pos, End: t.End})
		case "CAST":
			return p.cast()
		case "CASE":
			return p.caseExpr()
		case "EXISTS":
			p.pos++
			if err := p.need(2); err != nil { // EXISTS LP
				return nil, err
			}
			if !p.acceptPunct("(") || !p.atSelect() {
				return nil, p.syntaxError()
			}
			return p.sub(1, func() (*Expr, error) { return p.subquery(OpExists, t.Pos) })
		case "CURRENT_TIME", "CURRENT_DATE", "CURRENT_TIMESTAMP":
			// A term by itself: what follows it cannot be ( or .
			if n := p.toks[p.pos+1]; n.Is("(") || n.Is(".") {
				p.pos++
				return nil, p.syntaxError()
			}
			// sqlite3 builds a call of the function of that name.
			return p.leaf(&Expr{Op: OpFunction, Text: t.Text, Pos: t.Pos, End: t.End})
		case "RAISE":
			if lp {
				return nil, fmt.Errorf("unsupported: RAISE")
			}
			p.pos++
			return nil, p.syntaxError()
		}
		if c := p.class(p.pos); c == kwReserved {
			return nil, p.syntaxError()
		}
		if lp {
			return p.function()
		}
		return p.columnRef()
	}
	return nil, p.syntaxError()
}

// atSelect reports whether a SELECT, VALUES or WITH starts at the next token.
func (p *parser) atSelect() bool {
	t := p.peek()
	return t.Keyword("SELECT") || t.Keyword("VALUES") || t.Keyword("WITH")
}

// subquery parses select RP for a subquery op that starts at pos.
func (p *parser) subquery(op Op, pos int) (*Expr, error) {
	sel, err := p.parenSelect()
	if err != nil {
		return nil, err
	}
	e := &Expr{Op: op, Query: sel, Flags: FlagSubquery, Pos: pos, End: p.prev().End}
	return p.node(e, true), nil
}

// parenSelect parses select RP.
func (p *parser) parenSelect() (*Select, error) {
	s, err := p.selectStmt()
	if err != nil {
		return nil, err
	}
	if !p.acceptPunct(")") {
		return nil, p.syntaxError()
	}
	return s.(*Select), nil
}

// vector parses the rest of LP nexprlist COMMA expr RP, a row value, from
// the comma after its first element.
func (p *parser) vector(pos int, first *Expr) (*Expr, error) {
	list, flags := []*Expr{first}, first.Flags
	for p.peek().Is(",") {
		if err := p.need(3); err != nil { // LP nexprlist COMMA
			return nil, err
		}
		p.pos++
		x, err := p.sub(3, func() (*Expr, error) { return p.expr(precOr) })
		if err != nil {
			return nil, err
		}
		list, flags = append(list, x), flags|x.Flags
	}
	if !p.peek().Is(")") {
		return nil, p.syntaxError()
	}
	if err := p.need(5); err != nil { // LP nexprlist COMMA expr RP
		return nil, err
	}
	p.pos++
	// sqlite3 does not count the height of the elements.
	return &Expr{Op: OpVector, List: list, Flags: flags & FlagPropagate, Pos: pos, End: p.prev().End, Height: 1}, nil
}

// dequoteNumber is sqlite3DequoteNumber: removes digit separators, which
// must sit between two digits.
func dequoteNumber(t Token) (*Expr, error) {
	s := t.Text
	hex := len(s) > 1 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X')
	ok := isDigit
	if hex {
		ok = isXDigit
	}
	var b strings.Builder
	float := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '_' {
			b.WriteByte(c)
			if !hex && (c == 'e' || c == 'E' || c == '.') {
				float = true
			}
			continue
		}
		if i == 0 || i+1 >= len(s) || !ok(s[i-1]) || !ok(s[i+1]) {
			return nil, fmt.Errorf("unrecognized token: \"%s\"", s)
		}
	}
	if float {
		return &Expr{Op: OpFloat, Text: b.String(), Pos: t.Pos, End: t.End}, nil
	}
	// No always-true/false mark: sqlite3DequoteNumber sets only EP_IntValue.
	return &Expr{Op: OpInteger, Text: b.String(), Pos: t.Pos, End: t.End}, nil
}

// columnRef parses idj, nm DOT nm or nm DOT nm DOT nm.
func (p *parser) columnRef() (*Expr, error) {
	if err := p.need(1); err != nil {
		return nil, err
	}
	t := p.next()
	parts := []string{t.Text}
	last := t
	end := t.End
	for len(parts) < 3 && p.peek().Is(".") {
		if err := p.need(2 * len(parts)); err != nil { // nm DOT
			return nil, err
		}
		p.pos++
		n := p.peek()
		if !p.isNm(p.pos) {
			return nil, p.syntaxError()
		}
		if err := p.need(2*len(parts) + 1); err != nil { // nm DOT nm
			return nil, err
		}
		p.pos++
		parts = append(parts, n.Text)
		last = n
		end = n.End
	}
	e := &Expr{Op: OpID, Pos: t.Pos, End: end}
	if q := p.sql[last.Pos]; q == '"' || q == '\'' || q == '[' || q == '`' {
		e.Flags |= FlagQuoted
		if q == '"' {
			e.Flags |= FlagDblQuoted
		}
	}
	switch len(parts) {
	case 1:
		e.Column = parts[0]
	case 2:
		e.Table, e.Column = parts[0], parts[1]
	default:
		e.Schema, e.Table, e.Column = parts[0], parts[1], parts[2]
	}
	// sqlite3 builds TK_DOT nodes for the parts, one level each.
	e.Height = len(parts)
	return e, nil
}

// function parses idj LP distinct exprlist RP or idj LP STAR RP.
func (p *parser) function() (*Expr, error) {
	if err := p.need(1); err != nil {
		return nil, err
	}
	t := p.next()
	if err := p.need(2); err != nil { // idj LP
		return nil, err
	}
	p.pos++
	name, flags := t.Text, 0
	if err := p.need(3); err != nil { // idj LP distinct, idj LP STAR
		return nil, err
	}
	star := p.acceptPunct("*")
	if star {
		flags |= FlagStar
		if !p.peek().Is(")") {
			return nil, p.syntaxError()
		}
	} else if p.acceptKeyword("DISTINCT") {
		flags |= FlagDistinct
	} else {
		p.acceptKeyword("ALL")
	}
	var args []*Expr
	if p.peek().Is(")") {
		if err := p.need(4); err != nil { // idj LP distinct exprlist
			return nil, err
		}
	} else {
		for {
			// The first argument sits on idj LP distinct, the others on
			// idj LP distinct nexprlist COMMA.
			n := 3
			if len(args) > 0 {
				n = 5
			}
			a, err := p.sub(n, func() (*Expr, error) { return p.expr(precOr) })
			if err != nil {
				return nil, err
			}
			args = append(args, a)
			if p.peek().Is(")") {
				break
			}
			if !p.peek().Is(",") {
				if p.peek().Keyword("ORDER") {
					return nil, fmt.Errorf("unsupported: function %s", strings.ToLower(name))
				}
				return nil, p.syntaxError()
			}
			if err := p.need(5); err != nil {
				return nil, err
			}
			p.pos++
		}
	}
	n := 5 // idj LP distinct exprlist RP
	if star {
		n = 4
	}
	if err := p.need(n); err != nil {
		return nil, err
	}
	p.pos++
	if len(args) > maxFunctionArg {
		return nil, fmt.Errorf("too many arguments on function %s", p.sql[t.Pos:t.End])
	}
	if p.class(p.pos) == kwReserved && (p.peek().Keyword("FILTER") || p.peek().Keyword("OVER")) {
		return nil, fmt.Errorf("unsupported: window functions")
	}
	return p.node(&Expr{Op: OpFunction, Text: name, List: args, Flags: flags, Pos: t.Pos, End: p.prev().End}, true), nil
}

// cast parses CAST LP expr AS typetoken RP.
func (p *parser) cast() (*Expr, error) {
	if err := p.need(1); err != nil {
		return nil, err
	}
	start := p.next()
	if !p.peek().Is("(") {
		return nil, p.syntaxError()
	}
	if err := p.need(2); err != nil {
		return nil, err
	}
	p.pos++
	x, err := p.sub(2, func() (*Expr, error) { return p.expr(precOr) })
	if err != nil {
		return nil, err
	}
	if !p.peek().Keyword("AS") {
		return nil, p.syntaxError()
	}
	if err := p.need(4); err != nil {
		return nil, err
	}
	p.pos++
	typ, err := p.typeName(4)
	if err != nil {
		return nil, err
	}
	if !p.peek().Is(")") {
		return nil, p.syntaxError()
	}
	if err := p.need(6); err != nil { // CAST LP expr AS typetoken RP
		return nil, err
	}
	p.pos++
	// sqlite3 does not check the height of a CAST when it builds it; the
	// check comes with name resolution.
	return p.node(&Expr{Op: OpCast, Text: typ, Left: x, Pos: start.Pos, End: p.prev().End}, false), nil
}

// typeName parses a typetoken after n stack entries: names (ids), then
// optionally (signed) or (signed, signed). It returns the names joined by
// spaces (only the affinity derived from them matters here).
func (p *parser) typeName(n int) (string, error) {
	var words []string
	for p.isIds(p.pos) {
		// typename ids, reduced to typename after each
		k := n + 1
		if len(words) > 0 {
			k = n + 2
		}
		if err := p.need(k); err != nil {
			return "", err
		}
		words = append(words, p.peek().Text)
		p.pos++
	}
	if len(words) == 0 {
		// An empty typetoken is reduced in its place.
		if err := p.need(n + 1); err != nil {
			return "", err
		}
		return "", nil
	}
	if !p.peek().Is("(") {
		return strings.Join(words, " "), nil
	}
	// typename LP signed [COMMA signed] RP
	k := n + 2
	if err := p.need(k); err != nil {
		return "", err
	}
	p.pos++
	for {
		// signed: [+|-] INTEGER|FLOAT
		if t := p.peek(); t.Is("+") || t.Is("-") {
			if err := p.need(k + 1); err != nil {
				return "", err
			}
			p.pos++
			if err := p.need(k + 2); err != nil {
				return "", err
			}
		} else if err := p.need(k + 1); err != nil {
			return "", err
		}
		if t := p.peek(); t.Kind != Integer && t.Kind != Float {
			return "", p.syntaxError()
		}
		p.pos++
		k++ // signed
		if p.peek().Is(")") {
			break
		}
		if !p.peek().Is(",") || k > n+3 {
			return "", p.syntaxError()
		}
		if err := p.need(k + 1); err != nil {
			return "", err
		}
		p.pos++
		k++
	}
	if err := p.need(k + 1); err != nil {
		return "", err
	}
	p.pos++
	return strings.Join(words, " "), nil
}

// caseExpr parses CASE case_operand case_exprlist case_else END.
func (p *parser) caseExpr() (*Expr, error) {
	if err := p.need(1); err != nil {
		return nil, err
	}
	start := p.next()
	e := &Expr{Op: OpCase, Pos: start.Pos}
	if !p.peek().Keyword("WHEN") {
		x, err := p.sub(1, func() (*Expr, error) { return p.expr(precOr) })
		if err != nil {
			return nil, err
		}
		e.Left = x
	} else if err := p.need(2); err != nil { // an empty case_operand
		return nil, err
	}
	// The first WHEN sits on CASE case_operand, later ones also on
	// case_exprlist.
	for p.peek().Keyword("WHEN") {
		n := 2
		if len(e.List) > 0 {
			n = 3
		}
		if err := p.need(n + 1); err != nil {
			return nil, err
		}
		p.pos++
		w, err := p.sub(n+1, func() (*Expr, error) { return p.expr(precOr) })
		if err != nil {
			return nil, err
		}
		if !p.peek().Keyword("THEN") {
			return nil, p.syntaxError()
		}
		if err := p.need(n + 3); err != nil {
			return nil, err
		}
		p.pos++
		th, err := p.sub(n+3, func() (*Expr, error) { return p.expr(precOr) })
		if err != nil {
			return nil, err
		}
		e.List = append(e.List, w, th)
	}
	if len(e.List) == 0 {
		return nil, p.syntaxError()
	}
	if err := p.need(4); err != nil { // CASE case_operand case_exprlist ELSE or case_else
		return nil, err
	}
	if p.peek().Keyword("ELSE") {
		p.pos++
		x, err := p.sub(4, func() (*Expr, error) { return p.expr(precOr) })
		if err != nil {
			return nil, err
		}
		e.List = append(e.List, x)
	}
	if !p.peek().Keyword("END") {
		return nil, p.syntaxError()
	}
	if err := p.need(5); err != nil {
		return nil, err
	}
	p.pos++
	e.End = p.prev().End
	return p.node(e, true), nil
}

// Int32Value reports the value of an integer literal that fits in 32 bits
// (sqlite3GetInt32), the literals sqlite3 marks with EP_IntValue.
func Int32Value(text string) (int32, bool) { return int32Value(text) }

// hasFunc reports sqlite3's EP_HasFunc: a function call in the tree.
func (e *Expr) hasFunc() bool {
	if e == nil {
		return false
	}
	if e.Op == OpFunction {
		return true
	}
	if e.Op == OpCollate {
		// sqlite3ExprAddCollateToken does not propagate EP_HasFunc.
		return false
	}
	if e.Left.hasFunc() || e.Right.hasFunc() {
		return true
	}
	for _, x := range e.List {
		if x.hasFunc() {
			return true
		}
	}
	return false
}
