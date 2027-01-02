package parse

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/function"
)

// This file parses the CREATE statements of sqlite_schema as sqlite3 does
// when it reads the schema (sqlite3InitCallback), with its checks.

// Reportable reports whether err, from one of the functions here, is an
// error sqlite3 reports as well: not the refusal of something this package
// does not support, nor the parser's stack limit, which is only estimated
// for the statements here.
func Reportable(err error) bool {
	m := err.Error()
	return !strings.HasPrefix(m, "unsupported:") && m != "Recursion limit"
}

// fail records err, an error of a semantic action or nil, and lets the parser
// go on: sqlite3 runs the action at the token after the phrase, and reports a
// syntax error at that token instead (see withHeight).
func (p *parser) fail(err error) {
	if err != nil && p.heightErr == nil {
		p.heightErr, p.heightPos = err, p.pos
	}
}

// failOver is fail for an error that takes the place of one found at the same
// token, as those of sqlite3 do where nothing checks for an earlier one.
func (p *parser) failOver(err error) {
	if err == nil {
		return
	}
	if p.heightPos == p.pos {
		p.heightErr = nil
	}
	p.fail(err)
}

// storedEnd checks that the statement ends here. The text after its ";" is
// not read (see StoredTail).
func (p *parser) storedEnd() error {
	if t := p.peek(); t.Kind != EOF && !t.Is(";") {
		return p.syntaxError()
	}
	return nil
}

// StoredTail reports whether sql has text after the ";" that ends its
// statement, be it only a space. sqlite3 stops reading there. The
// statements inside a trigger end with ";" too: that of the trigger comes
// after "; END".
func StoredTail(sql string, trigger bool) bool {
	toks, err := Lex(sql)
	if err != nil {
		return false
	}
	for i := 0; i < len(toks); i++ {
		if toks[i].Is(";") && (!trigger || i >= 2 && toks[i-1].Keyword("END") && toks[i-2].Is(";")) {
			return toks[i].End < len(sql)
		}
	}
	return false
}

// ObjectHead is the start of a CREATE statement.
type ObjectHead struct {
	Kind string // "table", "view", "index" or "trigger"
	Name string
	// NameToken is the name as written, with its quotes.
	NameToken string
	name      Token
	schema    Token // the schema before the name
	temp      bool  // CREATE TEMP
	// Qualified is set for a name with a schema, which the statements of
	// sqlite_schema never have.
	Qualified   bool
	IfNotExists bool
	Virtual     bool // CREATE VIRTUAL TABLE
	Unique      bool // CREATE UNIQUE INDEX
}

// ParseObjectHead reads a CREATE statement up to the name, and for a table
// checks what follows it.
func ParseObjectHead(sql string) (*ObjectHead, error) {
	p, err := newParser(sql)
	if err != nil {
		return nil, err
	}
	h, err := p.objectHead()
	if err != nil {
		return nil, err
	}
	// The name of a table is checked before the rest is parsed, but after
	// the token that follows it.
	if h.Virtual {
		if err := p.expectKeyword("USING"); err != nil {
			return nil, err
		}
		if _, err := p.nm(); err != nil {
			return nil, err
		}
	} else if h.Kind == "table" && !p.peek().Is("(") && !p.peek().Keyword("AS") {
		return nil, p.syntaxError()
	}
	return h, nil
}

func (p *parser) objectHead() (*ObjectHead, error) {
	if err := p.expectKeyword("CREATE"); err != nil {
		return nil, err
	}
	h := &ObjectHead{}
	temp := p.acceptKeyword("TEMP") || p.acceptKeyword("TEMPORARY")
	h.temp = temp
	t := p.peek()
	switch {
	case t.Keyword("TABLE"), t.Keyword("VIEW"), t.Keyword("TRIGGER"), t.Keyword("INDEX") && !temp:
		p.pos++
		h.Kind = strings.ToLower(t.Text)
	case t.Keyword("UNIQUE") && !temp:
		p.pos++
		if err := p.expectKeyword("INDEX"); err != nil {
			return nil, err
		}
		h.Kind, h.Unique = "index", true
	case t.Keyword("VIRTUAL") && !temp:
		p.pos++
		if err := p.expectKeyword("TABLE"); err != nil {
			return nil, err
		}
		h.Kind, h.Virtual = "table", true
	default:
		return nil, p.syntaxError()
	}
	if p.acceptKeyword("IF") {
		if err := p.expectKeyword("NOT"); err != nil {
			return nil, err
		}
		if err := p.expectKeyword("EXISTS"); err != nil {
			return nil, err
		}
		h.IfNotExists = true
	}
	n, err := p.nm()
	if err != nil {
		return nil, err
	}
	if p.acceptPunct(".") {
		h.Qualified, h.schema = true, n
		if n, err = p.nm(); err != nil {
			return nil, err
		}
	}
	h.Name, h.NameToken, h.name = n.Text, p.sql[n.Pos:n.End], n
	return h, nil
}

// nm reads a name.
func (p *parser) nm() (Token, error) {
	if !p.isNm(p.pos) {
		return Token{}, p.syntaxError()
	}
	return p.next(), nil
}

// ParseCreateIndex parses a CREATE INDEX statement of sqlite_schema. Terms
// and a WHERE this package cannot read are skipped.
func ParseCreateIndex(sql string) (*CreateIndex, error) {
	p, err := newParser(sql)
	if err != nil {
		return nil, err
	}
	p.loading = true
	ci, err := p.createIndex()
	if err = p.withHeight(err); err != nil {
		return nil, err
	}
	return ci, nil
}

func (p *parser) createIndex() (*CreateIndex, error) {
	h, err := p.objectHead()
	if err != nil {
		return nil, err
	}
	if err := p.expectKeyword("ON"); err != nil {
		return nil, err
	}
	n, err := p.nm()
	if err != nil {
		return nil, err
	}
	ci := &CreateIndex{Name: h.Name, Schema: h.schema.Text, SchemaToken: p.sql[h.schema.Pos:h.schema.End],
		Unique: h.Unique, IfNotExists: h.IfNotExists, Table: n.Text}
	if !p.peek().Is("(") {
		return nil, p.syntaxError()
	}
	if ci.terms, err = p.sortlist(false, 10); err != nil {
		return nil, err
	}
	ci.Columns = ci.terms.names
	if p.acceptKeyword("WHERE") {
		ci.Where, err = p.sub(13, func() (*Expr, error) { return p.expr(precOr) })
		if err != nil {
			if !p.loading || Reportable(err) {
				return nil, err
			}
			ci.Where, ci.Opaque = nil, true
			return ci, nil
		}
	}
	// Up to the ";", or with the spaces and comments at the end.
	ci.SQL = "CREATE INDEX "
	if ci.Unique {
		ci.SQL = "CREATE UNIQUE INDEX "
	}
	ci.SQL += p.sql[h.name.Pos:p.peek().Pos]
	return ci, p.storedEnd()
}

// CheckNulls is sqlite3HasExplicitNulls, the first check of
// sqlite3CreateIndex.
func (ci *CreateIndex) CheckNulls() error { return ci.terms.checkNulls() }

func (sc *sortCols) checkNulls() error {
	if sc.nulls != "" {
		return fmt.Errorf("unsupported use of NULLS %s", sc.nulls)
	}
	return nil
}

// Check makes the checks of sqlite3CreateIndex of the names in the WHERE
// and the terms, hasColumn telling the columns of the table, and tells
// the terms that are columns from the others. rowid is set for a table with a rowid.
func (ci *CreateIndex) Check(table string, hasColumn func(string) bool, rowid bool) error {
	return ci.check(&selfResolver{table: table, hasColumn: hasColumn, rowid: rowid}, nil)
}

// CheckNew is Check for a statement that makes the index. It also checks the
// collations, collate telling the one a column is declared with.
func (ci *CreateIndex) CheckNew(table string, hasColumn func(string) bool, collate func(string) string, rowid bool) error {
	if len(ci.terms.exprs) > maxColumns {
		return errors.New("too many columns in index")
	}
	return ci.check(&selfResolver{table: table, hasColumn: hasColumn, rowid: rowid, create: true}, collate)
}

func (ci *CreateIndex) check(r *selfResolver, collate func(string) string) error {
	r.in = inWhere
	r.resolve(ci.Where)
	r.rowid, r.in = false, inIndex
	ci.Exprs = make([]*Expr, len(ci.terms.exprs))
	for i, x := range ci.terms.exprs {
		r.resolve(stringToID(x))
		if r.err != nil {
			return r.err
		}
		ci.Opaque = ci.Opaque || x == nil
		term := x
		for term != nil && term.Op == OpCollate {
			term = term.Left
		}
		if term != nil && (term.Op != OpID && term.Op != OpString || !r.hasColumn(ci.Columns[i])) {
			ci.Exprs[i], ci.Columns[i] = x, ""
		}
		if collate == nil {
			continue
		}
		coll, _ := ci.Term(i)
		if coll == "" {
			coll = collate(ci.Columns[i])
		}
		if coll != "" && !knownCollation(coll) {
			return fmt.Errorf("no such collation sequence: %s", coll)
		}
	}
	return nil
}

// Term returns the COLLATE of term i, or "", and whether it is DESC.
func (ci *CreateIndex) Term(i int) (coll string, desc bool) {
	if x := ci.terms.exprs[i]; x != nil && x.Op == OpCollate {
		coll = x.Text
	}
	return coll, ci.terms.desc[i]
}

// CreateTrigger is a CREATE TRIGGER statement of sqlite_schema.
type CreateTrigger struct {
	Table string
	Time  string // "BEFORE", "AFTER" or "INSTEAD OF"
	// Op is the statement the trigger fires on (DELETE, INSERT or UPDATE)
	// and Columns the columns of UPDATE OF (nil without OF).
	Op      string
	Columns []string
	// BodyErr is an error found after BEGIN. sqlite3 checks the names of
	// the head before it. The statements themselves are not read.
	BodyErr error
}

// ParseCreateTrigger parses a CREATE TRIGGER statement of sqlite_schema.
func ParseCreateTrigger(sql string) (*CreateTrigger, error) {
	p, err := newParser(sql)
	if err != nil {
		return nil, err
	}
	ct, err := p.createTrigger()
	if err = p.withHeight(err); err != nil {
		return nil, err
	}
	return ct, nil
}

func (p *parser) createTrigger() (*CreateTrigger, error) {
	if _, err := p.objectHead(); err != nil {
		return nil, err
	}
	ct := &CreateTrigger{Time: "BEFORE"}
	switch {
	case p.acceptKeyword("BEFORE"):
	case p.acceptKeyword("AFTER"):
		ct.Time = "AFTER"
	case p.acceptKeyword("INSTEAD"):
		if err := p.expectKeyword("OF"); err != nil {
			return nil, err
		}
		ct.Time = "INSTEAD OF"
	}
	switch t := p.peek(); {
	case t.Keyword("DELETE"), t.Keyword("INSERT"), t.Keyword("UPDATE"):
		p.pos++
		ct.Op = UpperName(t.Text)
	default:
		return nil, p.syntaxError()
	}
	if ct.Op == "UPDATE" && p.acceptKeyword("OF") {
		for {
			n, err := p.nm()
			if err != nil {
				return nil, err
			}
			ct.Columns = append(ct.Columns, n.Text)
			if !p.acceptPunct(",") {
				break
			}
		}
	}
	if err := p.expectKeyword("ON"); err != nil {
		return nil, err
	}
	n, err := p.nm()
	if err != nil {
		return nil, err
	}
	if p.acceptPunct(".") { // the schema is ignored
		if n, err = p.nm(); err != nil {
			return nil, err
		}
	}
	ct.Table = n.Text
	if p.acceptKeyword("FOR") {
		if err := p.expectKeyword("EACH"); err != nil {
			return nil, err
		}
		if err := p.expectKeyword("ROW"); err != nil {
			return nil, err
		}
	}
	if p.acceptKeyword("WHEN") {
		start := p.pos
		if _, err := p.expr(precOr); err != nil {
			if Reportable(err) {
				return nil, err
			}
			p.pos = start
			for t := p.peek(); t.Kind != EOF && !t.Keyword("BEGIN"); t = p.peek() {
				p.pos++
			}
		}
	}
	if err := p.expectKeyword("BEGIN"); err != nil {
		return nil, err
	}
	ct.BodyErr = p.triggerBody()
	return ct, nil
}

// triggerBody finds the end of the statements of a trigger, the END after
// a ";".
func (p *parser) triggerBody() error {
	t := p.peek()
	if !slices.ContainsFunc([]string{"SELECT", "VALUES", "WITH", "INSERT", "REPLACE", "UPDATE", "DELETE"}, t.Keyword) {
		return p.syntaxError()
	}
	for {
		switch t := p.peek(); {
		case t.Kind == EOF || t.Kind == Illegal:
			return p.syntaxError()
		case t.Is(";") && p.toks[p.pos+1].Keyword("END"):
			p.pos += 2
			return p.storedEnd()
		}
		p.pos++
	}
}

// ParseCreateView parses a CREATE VIEW statement of sqlite_schema and
// returns its column list (nil without one) and SELECT.
func ParseCreateView(sql string) (names []string, sel *Select, err error) {
	p, err := newParser(sql)
	if err != nil {
		return nil, nil, err
	}
	p.loading = true
	_, names, sel, err = p.createView()
	if err = p.withHeight(err); err != nil {
		return nil, nil, err
	}
	return names, sel, nil
}

// createView parses a CREATE VIEW to its end, and makes the check that comes
// first there.
func (p *parser) createView() (h *ObjectHead, names []string, sel *Select, err error) {
	if h, err = p.objectHead(); err != nil {
		return nil, nil, nil, err
	}
	p.vars = &variables{names: map[string]bool{}}
	if p.peek().Is("(") {
		if names, err = p.eidlist(); err != nil {
			return nil, nil, nil, err
		}
	}
	if err := p.expectKeyword("AS"); err != nil {
		return nil, nil, nil, err
	}
	if !p.atSelect() {
		return nil, nil, nil, p.syntaxError()
	}
	s, err := p.selectStmt()
	if err != nil {
		return nil, nil, nil, err
	}
	if p.vars.n > 0 {
		p.failOver(errors.New("parameters are not allowed in views"))
	}
	return h, names, s.(*Select), p.storedEnd()
}

// createViewStmt is sqlite3CreateView, all of whose checks come at the end of
// the statement. It does not look at what the SELECT names.
func (p *parser) createViewStmt() (Stmt, error) {
	stk := p.stk
	p.stk += 8 // createkw temp VIEW ifnotexists nm dbnm eidlist_opt AS
	h, _, sel, err := p.createView()
	p.stk = stk
	if err != nil {
		return nil, err
	}
	st := &ctState{ct: &CreateTable{View: true, Name: h.Name, IfNotExists: h.IfNotExists}, live: true}
	if err := p.startTable(st, h.temp, h.schema, h.name); err != nil {
		if !Reportable(err) {
			return nil, err
		}
		if p.vars.n == 0 {
			p.failOver(err)
		}
	}
	if st.live {
		p.fail(h.FixSelect(sel))
	}
	// Up to the ";", or with the comments at the end. sqlite3EndTable takes a
	// ";" that ends a comment for that of the statement.
	sql := strings.TrimRight(p.sql[h.name.Pos:p.peek().Pos], " \t\n\v\f\r")
	st.ct.SQL = "CREATE VIEW " + strings.TrimSuffix(sql, ";")
	return st.ct, nil
}

// FixSelect is sqlite3FixSelect for the view h with the SELECT sel: it may
// read the main database only.
func (h *ObjectHead) FixSelect(sel *Select) error {
	var err error
	sel.EachSelect(func(s *Select) {
		for _, f := range s.From {
			if err == nil && f.Schema != "" && !EqualName(f.Schema, "main") {
				err = fmt.Errorf("view %s cannot reference objects in database %s", h.NameToken, f.Schema)
			}
		}
	})
	return err
}

// variables is what sqlite3ExprAssignVarNumber keeps of the bound parameters
// of a statement.
type variables struct {
	n     int // Parse.nVar
	names map[string]bool
}

// assign gives a number to the parameter v.
func (vs *variables) assign(v string) error {
	const limit = 32766 // SQLITE_MAX_VARIABLE_NUMBER
	switch {
	case v == "?":
		vs.n++
	case v[0] == '?':
		i, err := strconv.Atoi(v[1:])
		if err != nil || i < 1 || i > limit {
			return fmt.Errorf("variable number must be between ?1 and ?%d", limit)
		}
		vs.n = max(vs.n, i)
	case !vs.names[v]:
		vs.names[v] = true
		vs.n++
	}
	if vs.n > limit {
		return errors.New("too many SQL variables")
	}
	return nil
}

// AutoIndex is an index made for a PRIMARY KEY or UNIQUE constraint.
type AutoIndex struct {
	Cols    []int    // the key columns
	Colls   []string // their collations
	Desc    []bool   // whether each is DESC
	OnError string   // the ON CONFLICT, or ""
	// UniqNotNull is Index.uniqNotNull: no key column can be NULL, as far
	// as was known when the index was made.
	UniqNotNull bool
}

// ReplaceLast reorders a table's list of indexes after one was added, as
// the end of sqlite3CreateIndex: those with ON CONFLICT REPLACE come last.
func ReplaceLast[T any](list []T, replace func(T) bool) {
	i := slices.IndexFunc(list, replace)
	for ; i >= 0 && i+1 < len(list) && !replace(list[i+1]); i++ {
		list[i], list[i+1] = list[i+1], list[i]
	}
}

var (
	errGeneratedKey = errors.New("generated columns cannot be part of the PRIMARY KEY")
	errKeyExpr      = errors.New("expressions prohibited in PRIMARY KEY and UNIQUE constraints")
)

func (st *ctState) hasColumn(name string) bool { return st.cols[FoldName(name)] }

func (st *ctState) columnIndex(name string) int {
	return slices.IndexFunc(st.ct.Columns, func(c ColumnDef) bool { return EqualName(c.Name, name) })
}

// addPrimaryKey is sqlite3AddPrimaryKey. key is nil for a constraint of the
// last column, which desc is for.
func (p *parser) addPrimaryKey(st *ctState, key *sortCols, onError string, autoinc, desc bool) error {
	if !st.live {
		return nil
	}
	if st.hasPK {
		return fmt.Errorf("table \"%s\" has more than one primary key", st.ct.Name)
	}
	st.hasPK = true
	if autoinc {
		st.ct.Autoincrement = true
	}
	iCol, nTerm := len(st.ct.Columns)-1, 1
	if key != nil {
		iCol, nTerm = -1, len(key.names)
		if slices.Contains(key.exprs, nil) {
			st.indexUnknown = true
			return nil
		}
	}
	var err error
	mark := func(c int) {
		st.pkCol[c] = true
		if st.ct.Columns[c].Generated {
			err = errGeneratedKey
		}
	}
	if key == nil {
		mark(iCol)
	} else {
		for _, name := range key.names {
			if c := st.columnIndex(name); name != "" && c >= 0 {
				iCol = c
				mark(c)
			}
		}
	}
	switch {
	case nTerm == 1 && iCol >= 0 && st.colType[iCol] && !desc:
		st.iPKey, st.keyConf = iCol, onError
		if key != nil {
			if e := key.checkNulls(); e != nil {
				err = e
			}
		}
	case autoinc:
		err = errors.New("AUTOINCREMENT is only allowed on an INTEGER PRIMARY KEY")
	case err == nil:
		// sqlite3CreateIndex does nothing after an error.
		err = p.addAutoIndex(st, key, onError, true, desc)
	}
	return err
}

// addAutoIndex is sqlite3CreateIndex for a constraint: it makes an index
// unless there is one of the same columns and collations. key is nil for a
// constraint of the last column, which desc is for.
func (p *parser) addAutoIndex(st *ctState, key *sortCols, onError string, pk, desc bool) error {
	ix := AutoIndex{OnError: onError, UniqNotNull: true}
	add := func(c int, coll string, desc bool) {
		if coll == "" {
			coll = st.ct.Columns[c].Collate
		}
		if coll == "" {
			coll = "BINARY"
		}
		ix.Cols, ix.Colls, ix.Desc = append(ix.Cols, c), append(ix.Colls, coll), append(ix.Desc, desc)
		if c != st.iPKey && !st.ct.Columns[c].NotNull {
			ix.UniqNotNull = false
		}
	}
	if key == nil {
		add(len(st.ct.Columns)-1, "", desc)
	} else {
		if err := key.checkNulls(); err != nil {
			return err
		}
		if len(key.exprs) > maxColumns {
			return errors.New("too many columns in index")
		}
		r := &selfResolver{table: st.ct.Name, hasColumn: st.hasColumn, in: inIndex, create: !p.loading, explain: p.toks[0].Keyword("EXPLAIN")}
		for i, x := range key.exprs {
			if x == nil {
				st.indexUnknown = true
				return nil
			}
			r.resolve(stringToID(x))
			if r.err != nil {
				return r.err
			}
			c := -1
			if key.names[i] != "" {
				c = st.columnIndex(key.names[i])
			}
			if c < 0 {
				return errKeyExpr
			}
			coll := ""
			if x.Op == OpCollate {
				coll = x.Text
			}
			if coll != "" && !p.loading && !knownCollation(coll) {
				return fmt.Errorf("no such collation sequence: %s", coll)
			}
			add(c, coll, key.desc[i])
		}
	}
	defer func() {
		ReplaceLast(st.indexOrder, func(i int) bool { return st.indexes[i].OnError == "REPLACE" })
	}()
	for i := range st.indexes {
		o := &st.indexes[i]
		if !slices.Equal(o.Cols, ix.Cols) || !slices.EqualFunc(o.Colls, ix.Colls, EqualName) {
			continue
		}
		if o.OnError != ix.OnError {
			if o.OnError != "" && ix.OnError != "" {
				return errors.New("conflicting ON CONFLICT clauses specified")
			}
			if o.OnError == "" {
				o.OnError = ix.OnError
			}
		}
		if pk {
			st.ct.PKIndex = i + 1
		}
		return nil
	}
	st.indexes = append(st.indexes, ix)
	st.indexOrder = slices.Insert(st.indexOrder, 0, len(st.indexes)-1)
	if pk {
		st.ct.PKIndex = len(st.indexes)
	}
	return nil
}

// endTable makes the checks of sqlite3EndTable. Some of them go on
// after an error, and the last error is the one reported.
func (p *parser) endTable(st *ctState) error {
	ct := st.ct
	if ct.Strict {
		for _, c := range ct.Columns {
			switch {
			case c.StdType:
			case c.Type == "":
				return fmt.Errorf("missing datatype for %s.%s", ct.Name, c.Name)
			default:
				return fmt.Errorf("unknown datatype for %s.%s: \"%s\"", ct.Name, c.Name, c.Type)
			}
		}
		for i := range ct.Columns {
			if st.pkCol[i] && i != st.iPKey {
				ct.Columns[i].NotNull = true
			}
		}
	}
	r := &selfResolver{table: ct.Name, hasColumn: st.hasColumn, rowid: !ct.WithoutRowid, in: inCheck, create: !p.loading, explain: p.toks[0].Keyword("EXPLAIN")}
	if ct.WithoutRowid {
		if ct.Autoincrement {
			return errors.New("AUTOINCREMENT not allowed on WITHOUT ROWID tables")
		}
		if !st.hasPK {
			return fmt.Errorf("PRIMARY KEY missing on table %s", ct.Name)
		}
		if st.iPKey >= 0 && p.heightErr == nil {
			// convertToWithoutRowidTable makes the index of the key now, unless
			// an earlier error stops sqlite3CreateIndex.
			c := ct.Columns[st.iPKey].Name
			key := &sortCols{names: []string{c}, exprs: []*Expr{{Op: OpID, Column: c}}, desc: []bool{false}}
			r.err = p.addAutoIndex(st, key, st.keyConf, true, false)
		}
	}
	for _, x := range st.checks {
		r.resolve(x)
		if r.err != nil {
			break
		}
	}
	r.rowid, r.in = false, inGenerated
	for i, c := range ct.Columns {
		if !c.Generated {
			continue
		}
		x := st.gen[i]
		if x != nil && x.Op == OpID && x.Table == "" {
			// A column alone is wrapped in a unary +.
			x = &Expr{Op: OpUPlus, Left: x}
		}
		r.resolve(x)
	}
	if len(st.gen) == len(ct.Columns) {
		return errors.New("must have at least one non-generated column")
	}
	ct.AutoIndexes, ct.Indexes, ct.IndexOrder = len(st.indexes), st.indexes, st.indexOrder
	if st.indexUnknown {
		ct.AutoIndexes = -1
	}
	return r.err
}

// stringToID is sqlite3StringToId: a string as an index term is a name.
func stringToID(x *Expr) *Expr {
	switch {
	case x == nil:
	case x.Op == OpString:
		return &Expr{Op: OpID, Column: x.Text, Flags: FlagQuoted}
	case x.Op == OpCollate && x.Left.Op == OpString:
		return &Expr{Op: OpCollate, Text: x.Text, Left: stringToID(x.Left), Flags: x.Flags}
	}
	return x
}

// Where an expression over the columns of one table is, as sqlite3 names it
// in errors.
const (
	inIndex     = "index expressions"
	inWhere     = "partial index WHERE clauses"
	inGenerated = "generated columns"
	inCheck     = "CHECK constraints"
)

// ErrRowValue is for a row value where one value, or one of another size, goes.
var ErrRowValue = errors.New("row value misused")

// selfResolver finds the errors in the names of an expression over the
// columns of one table (sqlite3ResolveSelfReference). It stops at a
// function it does not know enough of, as if there were no error in it or
// after it.
type selfResolver struct {
	table     string
	hasColumn func(string) bool
	rowid     bool   // the names of the rowid are known
	in        string // one of the constants above
	create    bool   // for a statement, not for the schema: fewer names are let through
	explain   bool   // for EXPLAIN, where the sqlite3 CLI lets unknown functions through
	err       error  // the last error found
}

// resolve resolves x, nil for an expression that was not read.
func (r *selfResolver) resolve(x *Expr) {
	if x != nil {
		r.walk(x)
	}
}

// walk is resolveExprStep. After an error, earlier or in x, it goes no
// deeper than the operators that resolve their operands themselves. stop is
// set when the walk ends; sure is false when that is for something not
// known.
func (r *selfResolver) walk(x *Expr) (stop, sure bool) {
	switch x.Op {
	case OpID:
		return r.name(x), true
	case OpSelect, OpExists, OpIn:
		if !x.hasQuery() {
			break
		}
		r.err = fmt.Errorf("subqueries prohibited in %s", r.in)
	case OpIsNull, OpNotNull:
		// An error in the operand does not end the walk.
		_, sure := r.walk(x.Left)
		return !sure, sure
	case OpFunction:
		sure := r.function(x)
		return !sure, sure
	case OpIs, OpIsNot:
		right := x.Right
		for right.Op == OpCollate {
			right = right.Left
		}
		if right.Op == OpID && right.Table == "" && r.name(right) {
			return true, true
		}
	}
	size := func(x *Expr) int {
		if x.Op == OpVector {
			return len(x.List)
		}
		return 1
	}
	switch x.Op {
	case OpEq, OpNe, OpLt, OpLe, OpGt, OpGe, OpIs, OpIsNot:
		if size(x.Left) != size(x.Right) {
			r.err = ErrRowValue
		}
	case OpBetween:
		if n := size(x.Left); n != size(x.List[0]) || n != size(x.List[1]) {
			r.err = ErrRowValue
		}
	}
	if r.err != nil {
		return true, true
	}
	return r.walkList(append([]*Expr{x.Left, x.Right}, x.List...))
}

func (r *selfResolver) walkList(list []*Expr) (stop, sure bool) {
	for _, x := range list {
		if x == nil {
			continue
		}
		if stop, sure := r.walk(x); stop {
			return stop, sure
		}
	}
	return false, true
}

// name resolves a name (lookupName) and reports whether there is none.
func (r *selfResolver) name(x *Expr) (bad bool) {
	known := r.hasColumn(x.Column) || r.rowid && isRowidName(x.Column)
	if x.Table == "" {
		if !known && r.create && x.Flags&FlagDblQuoted != 0 {
			r.err = fmt.Errorf("no such column: \"%s\" - should this be a string literal in single-quotes?", x.Column)
			return true
		}
		if known || x.Flags&FlagDblQuoted != 0 ||
			x.Flags&FlagQuoted == 0 && (EqualName(x.Column, "true") || EqualName(x.Column, "false")) {
			return false
		}
		r.err = fmt.Errorf("no such column: %s", x.Column)
		return true
	}
	if r.in == inIndex || r.in == inGenerated {
		r.err = fmt.Errorf("the \".\" operator prohibited in %s", r.in)
	}
	if known && EqualName(x.Table, r.table) && (x.Schema == "" || EqualName(x.Schema, "main")) {
		return false
	}
	full := x.Table + "." + x.Column
	if x.Schema != "" {
		full = x.Schema + "." + full
	}
	r.err = fmt.Errorf("no such column: %s", full)
	return true
}

// function resolves a call. It reports whether the errors of the call are
// known. A function that does not exist is no error in the schema.
func (r *selfResolver) function(x *Expr) (sure bool) {
	n := len(x.List)
	def, ok, exists := function.Find(x.Text, n)
	switch {
	case ok && (def.Kind == function.Aggregate || def.Kind == function.Window):
		kind := "aggregate"
		if def.Kind == function.Window {
			kind = "window"
		}
		r.err = fmt.Errorf("misuse of %s function %s()", kind, x.Text)
	case ok && def.Kind != function.Scalar:
		return false
	case ok && EqualName(x.Text, "likelihood") && !IsProbability(x.List[1]):
		r.err = errors.New("second argument to likelihood() must be a constant between 0.0 and 1.0")
	case ok && r.in != inCheck && !function.Deterministic(x.Text, n):
		r.err = fmt.Errorf("non-deterministic functions prohibited in %s", r.in)
	case !ok && exists:
		r.err = fmt.Errorf("wrong number of arguments to function %s()", x.Text)
	case !ok && r.explain:
		r.err = unsupportedf("EXPLAIN with an unknown function")
	case !ok && r.create:
		r.err = fmt.Errorf("no such function: %s", x.Text)
	}
	// An error in the arguments does not end the walk.
	_, sure = r.walkList(x.List)
	return sure
}

// IsProbability is whether exprProbability takes e: a literal with a
// decimal point or an exponent, up to 1.0.
func IsProbability(e *Expr) bool {
	if e.Op != OpFloat {
		return false
	}
	v, err := strconv.ParseFloat(e.Text, 64)
	return err == nil && v <= 1
}

// isRowidName is sqlite3IsRowid.
func isRowidName(name string) bool {
	return EqualName(name, "_rowid_") || EqualName(name, "rowid") || EqualName(name, "oid")
}
