package parse

import (
	"errors"
	"fmt"
	"strings"
)

// CreateTable is a parsed CREATE TABLE or CREATE VIEW statement. That of a
// view has only its first fields and SQL.
type CreateTable struct {
	View bool   // CREATE VIEW
	Name string // the table name, unqualified and dequoted
	// IfNotExists is set for IF NOT EXISTS; Exists, when the parser was
	// given a Catalog, records that the name is taken, so the statement
	// does nothing.
	IfNotExists, Exists bool
	Columns             []ColumnDef
	PrimaryKey          []string   // columns of a table-constraint PRIMARY KEY
	Unique              [][]string // columns of each table-constraint UNIQUE
	// AutoIndexes is the number of indexes sqlite3 makes for the
	// constraints (sqlite_autoindex_NAME_1 and on), or -1 when a constraint
	// was not read; PKIndex is the number of that of the PRIMARY KEY, or 0.
	AutoIndexes, PKIndex int
	// Indexes are those indexes, in the order they were made, and IndexOrder
	// their order in sqlite3's list (Table.pIndex).
	Indexes      []AutoIndex
	IndexOrder   []int
	WithoutRowid bool
	Strict       bool
	HasCheck     bool // has a CHECK constraint
	// Conflict is set when a constraint has an ON CONFLICT clause other
	// than ABORT, the default, which changes how writes resolve it.
	Conflict      bool
	Autoincrement bool
	// SQL is the text sqlite3EndTable stores in sqlite_schema.
	SQL string
	// Coroutines are those of the SELECT of a view, see setCoroutines.
	Coroutines []*TableRef
}

// ColumnDef is one column definition.
type ColumnDef struct {
	Name       string
	Type       string // declared type as written (dequoted when one token)
	StdType    bool   // the type is one of ANY, BLOB, INT, INTEGER, REAL and TEXT
	PrimaryKey bool   // has a column-constraint PRIMARY KEY
	PKDesc     bool   // that PRIMARY KEY is DESC
	HasDefault bool   // has a DEFAULT other than DEFAULT NULL
	// Default is the DEFAULT expression, or nil. DefaultUnusable is set
	// instead when reading the schema met a DEFAULT (expr) the expression
	// parser does not support.
	Default         *Expr
	DefaultUnusable bool
	Generated       bool   // is a generated column (GENERATED ALWAYS AS / AS)
	NotNull         bool   // has a NOT NULL constraint
	Collate         string // collating sequence of a COLLATE constraint, or ""
	Unique          bool   // has a UNIQUE constraint
}

func (*CreateTable) stmt() {}

// Catalog answers the questions of the semantic checks sqlite3 makes while
// it parses CREATE TABLE (sqlite3StartTable and the functions after it).
type Catalog interface {
	// ObjectType returns the type of the schema object called name in the
	// main database ("table", "view", "index", "trigger"), or "".
	ObjectType(name string) string
}

// maxColumns is SQLITE_MAX_COLUMN.
const maxColumns = 2000

// ParseCreateTable parses the `sql` column of a table row in sqlite_schema.
// It makes the checks sqlite3 makes when it reads the schema (those of the
// name are the caller's), and records what it does not support instead of
// refusing it: a CHECK or generated-column expression the expression parser
// cannot read is skipped, and such a DEFAULT (expr) is marked unusable.
// exists tells that IF NOT EXISTS found the name taken: the text is then
// checked for syntax errors only.
func ParseCreateTable(sql string, exists bool) (*CreateTable, error) {
	p, err := newParser(sql)
	if err != nil {
		return nil, err
	}
	p.loading, p.exists = true, exists
	ct, err := p.createTable()
	if err == nil {
		err = p.storedEnd()
	}
	if err = p.withHeight(err); err != nil {
		return nil, err
	}
	return ct, nil
}

// ctState is the CREATE TABLE being parsed (sqlite3's pParse->pNewTable).
type ctState struct {
	ct *CreateTable
	// live is false when the semantic actions do nothing: after IF NOT
	// EXISTS found the name taken.
	live    bool
	hasPK   bool
	cols    map[string]bool // lower-cased column names
	colType []bool          // per column: the type is exactly INTEGER (COLTYPE_INTEGER)

	// What the checks of the constraints need: the column of the
	// rowid (-1 for none) and its ON CONFLICT, the indexes of the
	// constraints (indexUnknown when one was not read), and the CHECK
	// expressions; gen has the expression of each generated column.
	iPKey        int
	keyConf      string
	indexes      []AutoIndex
	indexOrder   []int
	indexUnknown bool
	checks       []*Expr
	gen          map[int]*Expr
	// pkCol marks the columns of the PRIMARY KEY; hasDefault is set when
	// the last column has a DEFAULT or a generated-column expression.
	pkCol      map[int]bool
	hasDefault bool
}

func unsupportedf(format string, args ...any) error {
	return fmt.Errorf("unsupported: "+format, args...)
}

// createTable parses create_table create_table_args.
func (p *parser) createTable() (*CreateTable, error) {
	p.pos++ // CREATE
	temp := false
	if p.peek().Keyword("TEMP") || p.peek().Keyword("TEMPORARY") {
		p.pos++
		temp = true
	}
	if p.peek().Keyword("VIRTUAL") && !temp {
		return nil, unsupportedf("virtual tables")
	}
	if !p.peek().Keyword("TABLE") {
		t := p.peek()
		if t.Keyword("TRIGGER") {
			return nil, unsupportedf("CREATE TRIGGER")
		}
		return nil, p.syntaxError()
	}
	p.pos++
	ct := &CreateTable{}
	if p.peek().Keyword("IF") {
		p.pos++
		if !p.peek().Keyword("NOT") {
			return nil, p.syntaxError()
		}
		p.pos++
		if !p.peek().Keyword("EXISTS") {
			return nil, p.syntaxError()
		}
		p.pos++
		ct.IfNotExists = true
	}
	if !p.isNm(p.pos) {
		return nil, p.syntaxError()
	}
	name1 := p.next()
	nameTok, schemaTok := name1, Token{}
	if p.peek().Is(".") {
		p.pos++
		if !p.isNm(p.pos) {
			return nil, p.syntaxError()
		}
		schemaTok, nameTok = name1, p.next()
	}
	ct.Name = nameTok.Text
	st := &ctState{ct: ct, live: !p.exists, cols: map[string]bool{}, iPKey: -1, gen: map[int]*Expr{}, pkCol: map[int]bool{}}
	if err := p.startTable(st, temp, schemaTok, nameTok); err != nil {
		if !Reportable(err) {
			return nil, err
		}
		p.fail(err)
	}
	if p.peek().Keyword("AS") {
		if st.live && p.loading {
			// sqlite3EndTable: never stored. The caller has the message.
			p.pos++
			if p.atSelect() {
				if _, err := p.selectStmt(); err != nil && Reportable(err) {
					return nil, err
				}
			}
			if err := p.storedEnd(); err != nil {
				return nil, err
			}
			return nil, errors.New("")
		}
		return nil, unsupportedf("CREATE TABLE ... AS SELECT")
	}
	if !p.peek().Is("(") {
		return nil, p.syntaxError()
	}
	p.pos++
	// columnlist: at least one column, then columns after commas until a
	// table constraint starts the conslist.
	for {
		if err := p.columnDef(st); err != nil {
			return nil, err
		}
		if p.peek().Is(")") {
			break
		}
		if !p.peek().Is(",") {
			return nil, p.syntaxError()
		}
		p.pos++
		if p.tconsStart() {
			if err := p.conslist(st); err != nil {
				return nil, err
			}
			break
		}
	}
	if !p.peek().Is(")") {
		return nil, p.syntaxError()
	}
	end := p.next()
	// table_option_set: it may start with a comma.
	last := end
	if comma := p.acceptPunct(","); comma || p.isNm(p.pos) || p.peek().Keyword("WITHOUT") {
		for {
			t := p.peek()
			if t.Keyword("WITHOUT") {
				p.pos++
				if !p.isNm(p.pos) {
					return nil, p.syntaxError()
				}
				n := p.next()
				if EqualName(p.sql[n.Pos:n.End], "rowid") {
					ct.WithoutRowid = true
				} else {
					p.fail(fmt.Errorf("unknown table option: %s", p.sql[n.Pos:n.End]))
				}
				last = n
			} else if p.isNm(p.pos) {
				n := p.next()
				if EqualName(p.sql[n.Pos:n.End], "strict") {
					ct.Strict = true
				} else {
					p.fail(fmt.Errorf("unknown table option: %s", p.sql[n.Pos:n.End]))
				}
				last = n
			} else {
				return nil, p.syntaxError()
			}
			if !p.peek().Is(",") {
				break
			}
			p.pos++
		}
	}
	// sqlite3EndTable.
	if st.live {
		p.failOver(p.endTable(st))
	}
	if err := p.storedEnd(); err != nil {
		return nil, err
	}
	if st.live && !p.loading {
		switch {
		case p.conflict:
			return nil, unsupportedf("ON CONFLICT clauses")
		case ct.HasCheck:
			return nil, unsupportedf("CHECK constraints")
		case len(st.gen) > 0:
			return nil, unsupportedf("generated columns")
		case ct.Autoincrement:
			return nil, unsupportedf("AUTOINCREMENT")
		case ct.Strict:
			return nil, unsupportedf("STRICT tables")
		case ct.WithoutRowid:
			return nil, unsupportedf("WITHOUT ROWID tables")
		}
	}
	_ = last
	ct.SQL = "CREATE TABLE " + p.sql[nameTok.Pos:end.End]
	if last != end {
		ct.SQL = "CREATE TABLE " + p.sql[nameTok.Pos:last.End]
	}
	ct.Conflict = p.conflict
	return ct, nil
}

// startTable makes the checks of sqlite3StartTable.
func (p *parser) startTable(st *ctState, temp bool, schemaTok, nameTok Token) error {
	if !st.live || p.loading {
		return nil
	}
	if schemaTok.Kind != EOF {
		switch FoldName(schemaTok.Text) {
		case "main":
			if temp {
				return errors.New("temporary table name must be unqualified")
			}
		case "temp":
			temp = true
		default:
			return fmt.Errorf("unknown database %s", p.sql[schemaTok.Pos:schemaTok.End])
		}
	}
	name := nameTok.Text
	if InternalName(name) {
		return fmt.Errorf("object name reserved for internal use: %s", name)
	}
	if temp {
		return unsupportedf("TEMP tables and views")
	}
	if p.cat == nil {
		return nil
	}
	switch typ := p.cat.ObjectType(name); typ {
	case "table", "view":
		if !st.ct.IfNotExists {
			return fmt.Errorf("%s %s already exists", typ, p.sql[nameTok.Pos:nameTok.End])
		}
		st.ct.Exists = true
		st.live = false
	case "index":
		return fmt.Errorf("there is already an index named %s", name)
	}
	return nil
}

// InternalName reports whether name is reserved for sqlite3.
func InternalName(name string) bool { return len(name) >= 7 && EqualName(name[:7], "sqlite_") }

// tconsStart reports whether the next token begins a table constraint.
func (p *parser) tconsStart() bool {
	t := p.peek()
	for _, kw := range []string{"CONSTRAINT", "PRIMARY", "UNIQUE", "CHECK", "FOREIGN"} {
		if t.Keyword(kw) {
			return true
		}
	}
	return false
}

// columnDef parses columnname carglist.
func (p *parser) columnDef(st *ctState) error {
	if !p.isNm(p.pos) {
		return p.syntaxError()
	}
	nameTok := p.next()
	col := ColumnDef{Name: nameTok.Text}
	typ, std, err := p.typeToken()
	if err != nil {
		return err
	}
	col.Type, col.StdType = typ, std
	// sqlite3AddColumn.
	ct := st.ct
	if st.live {
		if len(ct.Columns)+1 > maxColumns {
			p.fail(fmt.Errorf("too many columns on %s", ct.Name))
		}
		if st.cols[FoldName(col.Name)] {
			p.fail(fmt.Errorf("duplicate column name: %s", col.Name))
		}
	}
	st.cols[FoldName(col.Name)] = true
	st.hasDefault = false
	ct.Columns = append(ct.Columns, col)
	st.colType = append(st.colType, std && EqualName(typ, "INTEGER"))
	for {
		done, err := p.ccons(st)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
}

// typeToken parses typetoken and returns the declared type as
// sqlite3AddColumn keeps it, and whether it is a standard one.
func (p *parser) typeToken() (typ string, std bool, err error) {
	start := p.pos
	for p.isIds(p.pos) {
		p.pos++
	}
	if p.pos == start {
		return "", false, nil
	}
	first, last := p.toks[start], p.toks[p.pos-1]
	if p.peek().Is("(") {
		p.pos++
		for i := 0; ; i++ {
			if t := p.peek(); t.Is("+") || t.Is("-") {
				p.pos++
			}
			if t := p.peek(); t.Kind != Integer && t.Kind != Float {
				return "", false, p.syntaxError()
			}
			p.pos++
			if p.peek().Is(")") {
				break
			}
			if !p.peek().Is(",") || i > 0 {
				return "", false, p.syntaxError()
			}
			p.pos++
		}
		last = p.next()
	}
	typ = p.sql[first.Pos:last.End]
	// sqlite3AddColumn drops a trailing "GENERATED ALWAYS" (or "ALWAYS"),
	// which the grammar reads into the type of a generated column.
	if len(typ) >= 16 && EqualName(typ[len(typ)-6:], "always") {
		typ = strings.TrimRight(typ[:len(typ)-6], " \t\n\f\r")
		if len(typ) >= 9 && EqualName(typ[len(typ)-9:], "generated") {
			typ = strings.TrimRight(typ[:len(typ)-9], " \t\n\f\r")
		}
	}
	typ, std = dequoteType(typ)
	return typ, std, nil
}

// dequoteType removes the quotes of a type as sqlite3AddColumn does. When
// the first token has quotes they are taken for those of the whole type:
// sqlite3DequoteToken drops the first and last bytes if there is no other
// quote between them, and then sqlite3Dequote keeps the text up to the
// closing quote. The standard types are looked for between the two.
func dequoteType(typ string) (_ string, std bool) {
	quote := func(c byte) bool { return c == '"' || c == '\'' || c == '[' || c == '`' }
	if n := len(typ); n >= 3 && quote(typ[0]) && strings.IndexAny(typ[1:n-1], "\"'[`") < 0 {
		typ = typ[1 : n-1]
	}
	switch UpperName(typ) {
	case "ANY", "BLOB", "INT", "INTEGER", "REAL", "TEXT":
		return typ, true
	case "":
		return typ, false
	}
	if !quote(typ[0]) {
		return typ, false
	}
	q := typ[0]
	if q == '[' {
		q = ']'
	}
	var b strings.Builder
	for i := 1; i < len(typ); i++ {
		if typ[i] == q {
			if i+1 == len(typ) || typ[i+1] != q {
				break
			}
			i++
		}
		b.WriteByte(typ[i])
	}
	return b.String(), false
}

// ccons parses one column constraint. done is set when the next token
// ends the column definition (, or )).
func (p *parser) ccons(st *ctState) (done bool, err error) {
	ct := st.ct
	col := &ct.Columns[len(ct.Columns)-1]
	t := p.peek()
	switch {
	case t.Is(",") || t.Is(")"):
		return true, nil
	case t.Keyword("CONSTRAINT"):
		p.pos++
		if !p.isNm(p.pos) {
			return false, p.syntaxError()
		}
		p.pos++
	case t.Keyword("DEFAULT"):
		p.pos++
		return false, p.defaultValue(st, col)
	case t.Keyword("NULL"):
		// ccons ::= NULL onconf has no action: the clause changes nothing.
		p.pos++
		saw := p.conflict
		_, err := p.onconfSyntax()
		p.conflict = saw
		return false, err
	case t.Keyword("NOT"):
		p.pos++
		if p.peek().Keyword("NULL") {
			p.pos++
			if _, err := p.onconfSyntax(); err != nil {
				return false, err
			}
			col.NotNull = true
			// sqlite3AddNotNull corrects the indexes already made.
			for i := range st.indexes {
				if ix := &st.indexes[i]; ix.Cols[0] == len(ct.Columns)-1 {
					ix.UniqNotNull = true
				}
			}
			return false, nil
		}
		if p.peek().Keyword("DEFERRABLE") {
			p.pos++
			return false, p.initiallyOpt()
		}
		return false, p.syntaxError()
	case t.Keyword("PRIMARY"):
		p.pos++
		if !p.peek().Keyword("KEY") {
			return false, p.syntaxError()
		}
		p.pos++
		desc := false
		if p.peek().Keyword("ASC") {
			p.pos++
		} else if p.peek().Keyword("DESC") {
			p.pos++
			desc = true
		}
		conflict, err := p.onconfSyntax()
		if err != nil {
			return false, err
		}
		autoinc := p.acceptKeyword("AUTOINCREMENT")
		col.PrimaryKey, col.PKDesc = true, desc
		p.fail(p.addPrimaryKey(st, nil, conflict, autoinc, desc))
	case t.Keyword("UNIQUE"):
		p.pos++
		conflict, err := p.onconfSyntax()
		if err != nil {
			return false, err
		}
		col.Unique = true
		if st.live {
			p.fail(p.addAutoIndex(st, nil, conflict, false, false))
		}
	case t.Keyword("CHECK"):
		p.pos++
		x, err := p.parenExpr()
		if err != nil {
			return false, err
		}
		ct.HasCheck = true
		st.checks = append(st.checks, x)
	case t.Keyword("REFERENCES"):
		p.pos++
		to, toCols, err := p.references()
		if err != nil {
			return false, err
		}
		if st.live && toCols > 1 {
			p.fail(fmt.Errorf("foreign key on %s should reference only one column of table %s", col.Name, to))
		}
	case t.Keyword("DEFERRABLE"):
		p.pos++
		return false, p.initiallyOpt()
	case t.Keyword("COLLATE"):
		p.pos++
		if !p.isIds(p.pos) {
			return false, p.syntaxError()
		}
		n := p.next()
		if st.live && !p.loading && !knownCollation(n.Text) {
			p.fail(fmt.Errorf("no such collation sequence: %s", n.Text))
			return false, nil
		}
		col.Collate = n.Text
		// sqlite3AddCollateType corrects the indexes already made.
		for _, ix := range st.indexes {
			if ix.Cols[0] == len(ct.Columns)-1 {
				ix.Colls[0] = n.Text
			}
		}
	case t.Keyword("GENERATED") || t.Keyword("AS"):
		p.pos++
		if t.Keyword("GENERATED") {
			if !p.peek().Keyword("ALWAYS") {
				return false, p.syntaxError()
			}
			p.pos++
			if !p.peek().Keyword("AS") {
				return false, p.syntaxError()
			}
			p.pos++
		}
		x, err := p.sub(2, p.parenExpr)
		if err != nil {
			return false, err
		}
		badType := false
		if p.peek().Kind != String && p.isIds(p.pos) {
			n := p.next()
			typ := p.sql[n.Pos:n.End]
			badType = !EqualName(typ, "stored") && !EqualName(typ, "virtual")
		}
		if st.live {
			// sqlite3AddGenerated.
			if st.hasDefault || badType {
				p.fail(fmt.Errorf("error in generated column \"%s\"", col.Name))
				return false, nil
			}
			if st.pkCol[len(ct.Columns)-1] {
				p.fail(errGeneratedKey)
				return false, nil
			}
			st.gen[len(ct.Columns)-1], st.hasDefault = x, true
		}
		col.Generated = true
	default:
		return false, p.syntaxError()
	}
	return false, nil
}

// knownCollation reports whether sqlite3LocateCollSeq finds name among the
// built-in collating sequences.
func knownCollation(name string) bool {
	switch UpperName(name) {
	case "BINARY", "NOCASE", "RTRIM":
		return true
	}
	return false
}

// defaultValue parses the rest of a DEFAULT constraint and makes the check
// of sqlite3AddDefaultValue.
func (p *parser) defaultValue(st *ctState, col *ColumnDef) error {
	var e *Expr
	t := p.peek()
	switch {
	case t.Is("("):
		start := p.pos
		x, err := p.parenExprValue()
		if err != nil {
			if !p.loading || Reportable(err) {
				return err
			}
			// The schema must stay readable: skip the expression.
			p.pos = start
			if err := p.skipParens(); err != nil {
				return err
			}
			col.HasDefault, col.DefaultUnusable = true, true
			st.hasDefault = true
			return nil
		}
		e = x
	case t.Is("+") || t.Is("-"):
		p.pos++
		x, err := p.term()
		if err != nil {
			return err
		}
		e = x
		if t.Is("-") {
			e = p.node(&Expr{Op: OpUMinus, Left: x, Pos: t.Pos, End: x.End}, false)
		}
	case termToken(t):
		x, err := p.term()
		if err != nil {
			return err
		}
		e = x
	case t.Kind == Quoted || t.Kind == Ident && (p.class(p.pos) == notKeyword || p.class(p.pos) == kwFallback || p.class(p.pos) == kwIndexed):
		// DEFAULT id: the identifier as a string, or TRUE / FALSE.
		p.pos++
		e = &Expr{Op: OpString, Text: t.Text, Pos: t.Pos, End: t.End, Height: 1}
		if t.Kind == Ident && (EqualName(t.Text, "true") || EqualName(t.Text, "false")) {
			e = &Expr{Op: OpID, Column: t.Text, Pos: t.Pos, End: t.End, Height: 1}
		}
	default:
		return p.syntaxError()
	}
	if st.live && !constantOrFunction(e) {
		p.fail(fmt.Errorf("default value of column [%s] is not constant", col.Name))
		return nil
	}
	if st.live && col.Generated {
		p.fail(errors.New("cannot use DEFAULT on a generated column"))
		return nil
	}
	st.hasDefault = true
	namesToTrueFalse(e)
	col.Default = e
	col.HasDefault = e.Op != OpNull
	return nil
}

func isCtime(t Token) bool {
	return t.Keyword("CURRENT_TIME") || t.Keyword("CURRENT_DATE") || t.Keyword("CURRENT_TIMESTAMP")
}

// termToken reports whether t begins a term: a literal or NULL.
func termToken(t Token) bool {
	switch t.Kind {
	case Integer, Float, QNumber, String, BlobLit:
		return true
	}
	return t.Keyword("NULL") || isCtime(t)
}

// term parses NULL, a literal or CURRENT_TIME / _DATE / _TIMESTAMP.
func (p *parser) term() (*Expr, error) {
	if !termToken(p.peek()) {
		return nil, p.syntaxError()
	}
	return p.primary()
}

// constantOrFunction is sqlite3ExprIsConstantOrFunction outside schema
// loading: no column references (TRUE and FALSE are constants), functions
// allowed.
func constantOrFunction(e *Expr) bool {
	if e == nil {
		return true
	}
	if e.Op == OpID {
		return e.Table == "" && e.Schema == "" && e.Flags&FlagQuoted == 0 &&
			(EqualName(e.Column, "true") || EqualName(e.Column, "false"))
	}
	if e.hasQuery() || !constantOrFunction(e.Left) || !constantOrFunction(e.Right) {
		return false
	}
	for _, x := range e.List {
		if !constantOrFunction(x) {
			return false
		}
	}
	return true
}

// namesToTrueFalse applies trueFalse to the names in e, which has no columns.
func namesToTrueFalse(e *Expr) {
	if e == nil {
		return
	}
	trueFalse(e)
	namesToTrueFalse(e.Left)
	namesToTrueFalse(e.Right)
	for _, x := range e.List {
		namesToTrueFalse(x)
	}
}

// parenExprValue parses LP expr RP and returns the expression.
func (p *parser) parenExprValue() (*Expr, error) {
	p.pos++ // (
	x, err := p.sub(7, func() (*Expr, error) { return p.expr(precOr) })
	if err != nil {
		return nil, err
	}
	if !p.peek().Is(")") {
		return nil, p.syntaxError()
	}
	p.pos++
	return x, nil
}

// parenExpr parses LP expr RP for CHECK and generated columns. While reading
// the schema, an expression the parser does not support is skipped, and nil
// is returned for it.
func (p *parser) parenExpr() (*Expr, error) {
	if !p.peek().Is("(") {
		return nil, p.syntaxError()
	}
	start := p.pos
	x, err := p.parenExprValue()
	if err != nil && p.loading && !Reportable(err) {
		p.pos = start
		return nil, p.skipParens()
	}
	return x, err
}

// onconfSyntax parses an optional ON CONFLICT resolvetype and returns the
// type, or "" without one (OE_Default).
func (p *parser) onconfSyntax() (string, error) {
	if !p.peek().Keyword("ON") {
		return "", nil
	}
	p.pos++
	if !p.peek().Keyword("CONFLICT") {
		return "", p.syntaxError()
	}
	p.pos++
	t := p.peek()
	for _, kw := range []string{"ROLLBACK", "ABORT", "FAIL", "IGNORE", "REPLACE"} {
		if t.Keyword(kw) {
			if kw != "ABORT" {
				p.conflict = true
			}
			p.pos++
			return kw, nil
		}
	}
	return "", p.syntaxError()
}

// initiallyOpt parses init_deferred_pred_opt.
func (p *parser) initiallyOpt() error {
	if !p.peek().Keyword("INITIALLY") {
		return nil
	}
	p.pos++
	if p.peek().Keyword("DEFERRED") || p.peek().Keyword("IMMEDIATE") {
		p.pos++
		return nil
	}
	return p.syntaxError()
}

// references parses nm eidlist_opt refargs after REFERENCES and returns
// the referenced table as written and the number of columns listed.
func (p *parser) references() (string, int, error) {
	if !p.isNm(p.pos) {
		return "", 0, p.syntaxError()
	}
	to := p.next()
	n := 0
	if p.peek().Is("(") {
		cols, err := p.eidlist()
		if err != nil {
			return "", 0, err
		}
		n = len(cols)
	}
	// refargs
	for {
		switch t := p.peek(); {
		case t.Keyword("MATCH"):
			p.pos++
			if !p.isNm(p.pos) {
				return "", 0, p.syntaxError()
			}
			p.pos++
		case t.Keyword("ON") && !p.toks[p.pos+1].Keyword("CONFLICT"):
			p.pos++
			if t := p.peek(); !(t.Keyword("INSERT") || t.Keyword("DELETE") || t.Keyword("UPDATE")) {
				return "", 0, p.syntaxError()
			}
			p.pos++
			switch t := p.peek(); {
			case t.Keyword("SET"):
				p.pos++
				if !(p.peek().Keyword("NULL") || p.peek().Keyword("DEFAULT")) {
					return "", 0, p.syntaxError()
				}
				p.pos++
			case t.Keyword("CASCADE"), t.Keyword("RESTRICT"):
				p.pos++
			case t.Keyword("NO"):
				p.pos++
				if !p.peek().Keyword("ACTION") {
					return "", 0, p.syntaxError()
				}
				p.pos++
			default:
				return "", 0, p.syntaxError()
			}
		default:
			return p.sql[to.Pos:to.End], n, nil
		}
	}
}

// eidlist parses LP nm collate sortorder, ... RP and returns the names.
func (p *parser) eidlist() ([]string, error) {
	p.pos++ // (
	var names []string
	for {
		if !p.isNm(p.pos) {
			return nil, p.syntaxError()
		}
		n, end := p.next(), p.pos
		names = append(names, n.Text)
		if p.acceptKeyword("COLLATE") {
			if !p.isIds(p.pos) {
				return nil, p.syntaxError()
			}
			p.pos++
		}
		if !p.acceptKeyword("ASC") {
			p.acceptKeyword("DESC")
		}
		if p.pos > end && !p.loading { // parserAddExprIdListTerm
			p.fail(fmt.Errorf("syntax error after column name \"%s\"", p.sql[n.Pos:n.End]))
		}
		if p.acceptPunct(")") {
			return names, nil
		}
		if !p.acceptPunct(",") {
			return nil, p.syntaxError()
		}
	}
}

// conslist parses the table constraints, separated by optional commas.
func (p *parser) conslist(st *ctState) error {
	for {
		if err := p.tcons(st); err != nil {
			return err
		}
		if p.peek().Is(")") {
			return nil
		}
		p.acceptPunct(",")
		if !p.tconsStart() {
			return p.syntaxError()
		}
	}
}

// tcons parses one table constraint.
func (p *parser) tcons(st *ctState) error {
	ct := st.ct
	t := p.next()
	switch {
	case t.Keyword("CONSTRAINT"):
		if !p.isNm(p.pos) {
			return p.syntaxError()
		}
		p.pos++
		return nil
	case t.Keyword("PRIMARY"):
		if !p.peek().Keyword("KEY") {
			return p.syntaxError()
		}
		p.pos++
		if !p.peek().Is("(") {
			return p.syntaxError()
		}
		cols, err := p.sortlist(true, 8)
		if err != nil {
			return err
		}
		conflict, err := p.onconfSyntax()
		if err != nil {
			return err
		}
		ct.PrimaryKey = cols.names
		p.fail(p.addPrimaryKey(st, &cols, conflict, cols.autoinc, false))
	case t.Keyword("UNIQUE"):
		if !p.peek().Is("(") {
			return p.syntaxError()
		}
		cols, err := p.sortlist(false, 7)
		if err != nil {
			return err
		}
		conflict, err := p.onconfSyntax()
		if err != nil {
			return err
		}
		ct.Unique = append(ct.Unique, cols.names)
		if st.live {
			p.fail(p.addAutoIndex(st, &cols, conflict, false, false))
		}
	case t.Keyword("CHECK"):
		x, err := p.parenExpr()
		if err != nil {
			return err
		}
		if _, err := p.onconfSyntax(); err != nil {
			return err
		}
		ct.HasCheck = true
		st.checks = append(st.checks, x)
	case t.Keyword("FOREIGN"):
		if !p.peek().Keyword("KEY") {
			return p.syntaxError()
		}
		p.pos++
		if !p.peek().Is("(") {
			return p.syntaxError()
		}
		from, err := p.eidlist()
		if err != nil {
			return err
		}
		if !p.peek().Keyword("REFERENCES") {
			return p.syntaxError()
		}
		p.pos++
		_, toCols, err := p.references()
		if err != nil {
			return err
		}
		// defer_subclause_opt
		if p.acceptKeyword("NOT") {
			if err := p.expectKeyword("DEFERRABLE"); err != nil {
				return err
			}
			if err := p.initiallyOpt(); err != nil {
				return err
			}
		} else if p.acceptKeyword("DEFERRABLE") {
			if err := p.initiallyOpt(); err != nil {
				return err
			}
		}
		if st.live {
			if toCols > 0 && toCols != len(from) {
				p.fail(errors.New("number of columns in foreign key does not match the number of columns in the referenced table"))
				return nil
			}
			for _, f := range from {
				if !st.cols[FoldName(f)] {
					p.fail(fmt.Errorf("unknown column \"%s\" in foreign key definition", f))
					return nil
				}
			}
		}
	default:
		p.pos--
		return p.syntaxError()
	}
	return nil
}

type sortCols struct {
	names   []string // the column names ("" for an expression)
	exprs   []*Expr  // the terms (nil for one that was not read)
	desc    []bool   // whether each is DESC
	nulls   string   // the first NULLS written, "FIRST" or "LAST", or ""
	autoinc bool
}

// sortlist parses LP sortlist [autoinc] RP of a table-constraint PRIMARY
// KEY or UNIQUE, or of a CREATE INDEX. stk is the number of stack entries below
// the first term.
func (p *parser) sortlist(pk bool, stk int) (sortCols, error) {
	p.pos++ // (
	var sc sortCols
	for {
		start := p.pos
		x, err := p.sub(stk, func() (*Expr, error) { return p.expr(precOr) })
		if err != nil {
			if !p.loading || Reportable(err) {
				return sc, err
			}
			// Skip an expression the parser cannot read.
			p.pos = start
			for d := 0; ; p.pos++ {
				t := p.peek()
				if t.Kind == EOF {
					return sc, p.syntaxError()
				}
				if d == 0 && (t.Is(",") || t.Is(")")) {
					break
				}
				if t.Is("(") {
					d++
				} else if t.Is(")") {
					d--
				}
			}
			x = nil
		}
		sc.exprs = append(sc.exprs, x)
		name := ""
		for x != nil && x.Op == OpCollate {
			x = x.Left
		}
		if x != nil && (x.Op == OpID && x.Table == "" || x.Op == OpString) {
			name = x.Column
			if x.Op == OpString {
				name = x.Text
			}
		}
		sc.names = append(sc.names, name)
		sc.desc = append(sc.desc, !p.acceptKeyword("ASC") && p.acceptKeyword("DESC"))
		if p.acceptKeyword("NULLS") {
			t := p.peek()
			if !p.acceptKeyword("FIRST") && !p.acceptKeyword("LAST") {
				return sc, p.syntaxError()
			}
			if sc.nulls == "" {
				sc.nulls = UpperName(t.Text)
			}
		}
		if p.acceptPunct(",") {
			if len(sc.exprs) == 1 {
				stk += 2 // sortlist COMMA
			}
			continue
		}
		if pk && p.acceptKeyword("AUTOINCREMENT") {
			sc.autoinc = true
		}
		if !p.acceptPunct(")") {
			return sc, p.syntaxError()
		}
		return sc, nil
	}
}
