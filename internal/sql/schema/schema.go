// Package schema reads table definitions from sqlite_schema.
//
// See https://www.sqlite.org/schematab.html and
// https://www.sqlite.org/datatype3.html#determination_of_column_affinity.
package schema

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/btree"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/fp"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/pager"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
)

// Affinity is a column's type affinity.
type Affinity int

const (
	Blob Affinity = iota
	Text
	Numeric
	Integer
	Real
	// NoAffinity is that of a column of a view or subquery that is an
	// expression without one (SQLITE_AFF_NONE).
	NoAffinity
	// FlexNum is that of a column of a compound SELECT with a CAST to a number
	// (SQLITE_AFF_FLEXNUM).
	FlexNum
)

// Trigger is what a trigger fires on: the statement (DELETE, INSERT or
// UPDATE; "" for every statement) and, for UPDATE OF, the columns.
type Trigger struct {
	Op      string
	Columns []string
}

// Fires reports whether the trigger fires on statement op, an UPDATE
// changing columns changes (sqlite3TriggersExist: the op, then
// checkColumnOverlap).
func (tr Trigger) Fires(op string, changes []string) bool {
	if tr.Op == "" {
		return true
	}
	if tr.Op != op {
		return false
	}
	if tr.Columns == nil {
		return true
	}
	for _, c := range changes {
		for _, k := range tr.Columns {
			if parse.EqualName(c, k) {
				return true
			}
		}
	}
	return false
}

// AffinityOf returns the affinity of a column with declared type typ,
// by the rules of datatype3.html section 3.1 (applied in order).
func AffinityOf(typ string) Affinity {
	t := parse.UpperName(typ)
	switch {
	case strings.Contains(t, "INT"):
		return Integer
	case strings.Contains(t, "CHAR"), strings.Contains(t, "CLOB"), strings.Contains(t, "TEXT"):
		return Text
	case t == "", strings.Contains(t, "BLOB"):
		return Blob
	case strings.Contains(t, "REAL"), strings.Contains(t, "FLOA"), strings.Contains(t, "DOUB"):
		return Real
	}
	return Numeric
}

// Column is one column of a table.
type Column struct {
	Name     string
	Type     string
	Affinity Affinity
	// HasDefault is set for a column with a DEFAULT other than NULL. Rows
	// written before the column was added by ALTER TABLE read as that default.
	HasDefault bool
	NotNull    bool   // has a NOT NULL constraint
	Collate    string // declared collating sequence, or "" for BINARY
	// Default is the DEFAULT expression (nil for none). DefaultUnusable
	// marks one the expression parser does not support.
	Default         *parse.Expr
	DefaultUnusable bool
}

// SizeEst is szEst: the estimated size of a value of the column, in units of
// an integer's (sqlite3AffinityType).
func (c Column) SizeEst() int {
	if c.Affinity != Text && c.Affinity != Blob || c.Type == "" {
		return 1
	}
	// The digits after the last CHAR, or after a BLOB( that decides the
	// affinity.
	typ, digits, sized := parse.UpperName(c.Type), "", false
	for i := range typ {
		switch rest := typ[i:]; {
		case strings.HasPrefix(rest, "CHAR"):
			digits, sized = rest[4:], true
		case strings.HasPrefix(rest, "BLOB(") && c.Affinity == Blob:
			digits, sized = rest[4:], true
		}
	}
	if !sized {
		return 16/4 + 1
	}
	v := 0
	if i := strings.IndexAny(digits, "0123456789"); i >= 0 {
		digits = digits[i:]
		n := len(digits) - len(strings.TrimLeft(digits, "0123456789"))
		// sqlite3GetInt32: 0 for a number out of range.
		if x, err := strconv.ParseInt(digits[:n], 10, 32); err == nil {
			v = int(x)
		}
	}
	return min(v/4+1, 255)
}

// Table is a table definition.
type Table struct {
	Name    string
	Root    uint32
	Columns []Column
	// RowidAlias is the index of the INTEGER PRIMARY KEY column, which is
	// stored as NULL in the record and reads as the rowid; -1 if none.
	RowidAlias int
	// Indexes are the table's indexes, including those sqlite3 creates for
	// UNIQUE and PRIMARY KEY constraints, in the order of sqlite3's list
	// (Table.pIndex), in which it opens and updates them.
	Indexes []*Index
	// Unsupported, if set, is why this table cannot be read yet.
	Unsupported error

	// What INSERT does not support yet: CHECK constraints,
	// AUTOINCREMENT, STRICT, triggers on the table.
	HasCheck, Autoincrement, Strict, HasTriggers bool
	// Triggers are the table's triggers, by the statement they fire on.
	Triggers []Trigger
	// Conflict marks an ON CONFLICT clause other than ABORT on a column
	// or table constraint (NOT NULL ON CONFLICT IGNORE skips the row, an
	// INTEGER PRIMARY KEY ON CONFLICT REPLACE overwrites the other row).
	Conflict bool
	// IsView is set for a view, isVirtual for a virtual table.
	IsView    bool
	isVirtual bool
	// ViewSQL is the CREATE VIEW statement of a view.
	ViewSQL string
	// autoIndexes is the number of automatic indexes of the table, or -1
	// when not known; pkIndex is the number of that of the PRIMARY KEY of
	// a WITHOUT ROWID table, or 0.
	autoIndexes, pkIndex int
	autoDefs             []*Index // in the order of their numbers
	withoutRowid         bool
}

// Index is an index on a table.
type Index struct {
	Name    string
	Columns []string // indexed columns, in order ("" for an expression)
	// Opaque is set for one whose definition was not read. The fields below
	// do not describe it.
	Opaque bool
	// Where is the WHERE of a partial index as it was parsed, its names
	// not resolved, or nil.
	Where *parse.Expr
	Root  uint32
	// Cols are the numbers of the indexed columns, ExprCol for an
	// expression, Colls their collations and Desc whether each is in
	// descending order. The rowid follows them in an entry.
	Cols  []int
	Colls []string
	Desc  []bool
	// Exprs has the expressions of the index at the places of Cols, nil for
	// a column, as they were parsed like Where. It is nil without any.
	Exprs  []*parse.Expr
	Unique bool
	// PrimaryKey is set for the index of the PRIMARY KEY, replace for one
	// with ON CONFLICT REPLACE.
	PrimaryKey, replace bool
	// UniqNotNull is set when Cols alone identify an entry: the index is
	// unique and no column can be NULL.
	UniqNotNull bool
	// Covering is isCovering: a CREATE INDEX on every column of the table,
	// the rowid's aside.
	Covering bool
}

// ExprCol is the element of Index.Cols for an expression (XN_EXPR).
const ExprCol = -2

// Unread is set for an index that queries, UPDATE and DELETE do not support yet.
func (x *Index) Unread() bool { return x.Opaque || x.Exprs != nil }

// addIndex puts x at the head of the list of the table's indexes.
func (t *Table) addIndex(x *Index) {
	t.Indexes = slices.Insert(t.Indexes, 0, x)
	parse.ReplaceLast(t.Indexes, func(x *Index) bool { return x.replace })
}

// Schema holds the tables of a database.
type Schema struct {
	tables map[string]*Table // keyed by lower-cased name
	// objects maps the lower-cased name of every row of sqlite_schema to
	// its type ("table", "view", "index", "trigger").
	objects map[string]string
	// Cookie is the schema cookie (header offset 40).
	Cookie uint32
	// format4 is set for schema format 4, below which sqlite3CreateIndex
	// ignores DESC.
	format4 bool
}

// ObjectType returns the type of the schema object called name, or "".
func (s *Schema) ObjectType(name string) string { return s.objects[parse.FoldName(name)] }

// Analyzed reports whether ANALYZE has left statistics tables
// (sqlite_stat1 or sqlite_stat4), with which sqlite3's planner may choose
// an index for a constraint on any of its columns (a skip-scan), not only
// the first.
func (s *Schema) Analyzed() bool {
	_, ok1 := s.tables["sqlite_stat1"]
	_, ok4 := s.tables["sqlite_stat4"]
	return ok1 || ok4
}

// Table looks up a table by name, case-insensitively.
func (s *Schema) Table(name string) (*Table, bool) {
	t, ok := s.tables[parse.FoldName(name)]
	return t, ok
}

// schemaTable is sqlite_schema itself, stored at page 1.
var schemaTable = Table{
	Name: "sqlite_schema",
	Root: 1,
	Columns: []Column{
		{Name: "type", Type: "text", Affinity: Text},
		{Name: "name", Type: "text", Affinity: Text},
		{Name: "tbl_name", Type: "text", Affinity: Text},
		{Name: "rootpage", Type: "int", Affinity: Integer},
		{Name: "sql", Type: "text", Affinity: Text},
	},
	RowidAlias: -1,
}

// Load reads the schema of the database behind p. As sqlite3InitOne, it
// opens a read transaction for the read unless one is open, and ends it
// after: page 1 is held meanwhile, and the scan of sqlite_schema takes and
// gives back its pages.
func Load(p *pager.Pager) (*Schema, error) {
	s := &Schema{tables: map[string]*Table{}, objects: map[string]string{}}
	st := schemaTable
	s.tables["sqlite_schema"] = &st
	s.tables["sqlite_master"] = &st
	// lockBtree takes page 1 even when the file is empty.
	if !p.InRead() {
		if err := p.BeginRead(); err != nil {
			return nil, err
		}
		defer p.EndRead()
	}
	if p.PageCount() == 0 {
		return s, nil
	}
	return load(p, s)
}

func load(p *pager.Pager, s *Schema) (*Schema, error) {
	h, err := p.Page(1)
	if err != nil {
		return nil, err
	}
	s.Cookie = binary.BigEndian.Uint32(h[40:])
	c := btree.OpenTable(p, 1, nil)
	defer c.Close()
	// What sqlite3InitCallback checks of each row (corruptSchema): the
	// first failure is kept and the rows are read on.
	var bad error
	mxPage := p.PageCount()
	ix := indexSet{byName: map[string]*indexRow{}, ofTable: map[string][]*indexRow{}}
	format4 := binary.BigEndian.Uint32(h[44:]) >= 4
	s.format4 = format4
	// The triggers made so far, by folded name.
	triggerNames := map[string]bool{}
	for err = c.First(); err == nil && !c.Eof(); err = c.Next() {
		var row [5]record.Value
		if row, err = readSchemaRow(c); err != nil {
			break
		}
		argv := make([]*string, 5)
		for k, v := range row {
			argv[k] = argText(v)
		}
		fail := func(extra string) {
			if bad == nil {
				bad = corruptSchema(argv[1], extra)
			}
		}
		if argv[1] != nil {
			s.objects[parse.FoldName(*argv[1])] = row[0].TextString()
		}
		sql := argv[4]
		switch {
		case argv[3] == nil:
			fail("")
			continue
		case sql != nil && len(*sql) >= 2 && lower((*sql)[0]) == 'c' && lower((*sql)[1]) == 'r':
		case argv[1] == nil || sql != nil && *sql != "":
			fail("")
			continue
		default:
			// An index made for a PRIMARY KEY or UNIQUE constraint when
			// its table's row was read: the row gives its root page.
			name := parse.FoldName(*argv[1])
			x, ok := ix.byName[name]
			if !ok {
				if !slices.ContainsFunc(ix.unknown, func(p string) bool { return strings.HasPrefix(name, p) }) {
					fail("orphan index")
				}
				continue
			}
			root, ok := getUInt32(*argv[3])
			x.root = root
			if x.def != nil {
				x.def.Root = root
			}
			if !ok || root < 2 || root > mxPage || ix.dupRoot(x) {
				fail("invalid rootpage")
			}
			continue
		}
		root, ok := getUInt32(*argv[3])
		if !ok || root > mxPage && mxPage > 0 {
			fail("invalid rootpage")
		}
		// The SQL is parsed as a CREATE statement. An object that fails is
		// not made.
		head, err := parse.ParseObjectHead(*sql)
		if err != nil {
			fail(err.Error())
			continue
		}
		checkName := func(name, tbl string) bool { // sqlite3CheckObjectName
			return sameName(argv[0], head.Kind) && sameName(argv[1], name) && sameName(argv[2], tbl)
		}
		var t *Table
		var view *parse.Select
		switch head.Kind {
		case "table", "view":
			if head.Kind == "view" {
				// The whole statement is parsed before its name is checked.
				if _, view, err = parse.ParseCreateView(*sql); err != nil && parse.Reportable(err) {
					fail(err.Error())
					continue
				}
			}
			name := head.Name
			if root == 1 {
				// The row of sqlite_schema itself.
				name = "sqlite_master"
			} else if head.Qualified {
				fail("corrupt database")
				continue
			}
			if !checkName(name, name) {
				fail("")
				continue
			}
			o, exists := s.tables[parse.FoldName(name)]
			if exists && !head.IfNotExists {
				kind := "table"
				if o.IsView {
					kind = "view"
				}
				fail(kind + " " + head.NameToken + " already exists")
				continue
			}
			if _, ok := ix.byName[parse.FoldName(name)]; ok && !exists {
				fail("there is already an index named " + name)
				continue
			}
			if head.Kind == "table" {
				ct, err := parse.ParseCreateTable(*sql, exists)
				if err != nil && parse.Reportable(err) {
					fail(err.Error())
					continue
				}
				if !exists {
					t = tableFromRow(*argv[1], root, ct, err, format4)
					t.isVirtual = head.Virtual
					ix.addAutomatic(t)
				}
			} else if !exists {
				if view != nil {
					if err := head.FixSelect(view); err != nil {
						fail(err.Error())
						continue
					}
				}
				if root != 0 {
					fail("")
					continue
				}
				name := *argv[1]
				t = &Table{Name: name, RowidAlias: -1, Unsupported: fmt.Errorf("unsupported: view %s", name), IsView: true,
					ViewSQL: *sql}
			}
		case "index":
			ci, err := parse.ParseCreateIndex(*sql)
			if err == nil {
				err = ci.CheckNulls()
			}
			if err != nil {
				fail(err.Error())
				continue
			}
			if head.Qualified {
				fail("corrupt database")
				continue
			}
			on, ok := s.tables[parse.FoldName(ci.Table)]
			switch {
			case !ok:
				fail("no such table: main." + ci.Table)
				continue
			case on.IsView:
				fail("views may not be indexed")
				continue
			case on.isVirtual:
				fail("virtual tables may not be indexed")
				continue
			case !checkName(head.Name, on.masterName()):
				fail("")
				continue
			}
			name := parse.FoldName(head.Name)
			if _, ok := ix.byName[name]; ok {
				if head.IfNotExists {
					fail("")
				} else {
					fail("index " + head.Name + " already exists")
				}
				continue
			}
			if on.Columns != nil {
				if err := ci.Check(on.masterName(), on.hasColumn, !on.withoutRowid); err != nil {
					fail(err.Error())
					continue
				}
			}
			if x := ix.add(name, parse.FoldName(on.Name), root); ix.dupRoot(x) {
				fail("invalid rootpage")
				continue
			}
			on.addIndex(newIndex(on, head.Name, ci, root, head.Unique, format4))
		case "trigger":
			ct, err := parse.ParseCreateTrigger(*sql)
			if err != nil {
				fail(err.Error())
				continue
			}
			if head.Qualified {
				fail("corrupt database")
				continue
			}
			on, ok := s.tables[parse.FoldName(ct.Table)]
			switch {
			case !ok:
				fail("no such table: main." + ct.Table)
				continue
			case on.isVirtual:
				fail("cannot create triggers on virtual tables")
				continue
			case !checkName(head.Name, on.masterName()):
				fail("")
				continue
			case triggerNames[parse.FoldName(head.Name)]:
				if head.IfNotExists {
					fail("")
				} else {
					fail("trigger " + head.NameToken + " already exists")
				}
				continue
			case len(on.Name) >= 7 && parse.EqualName(on.Name[:7], "sqlite_"):
				fail("cannot create trigger on system table")
				continue
			case on.IsView && ct.Time != "INSTEAD OF":
				fail("cannot create " + ct.Time + " trigger on view: " + ct.Table)
				continue
			case !on.IsView && ct.Time == "INSTEAD OF":
				fail("cannot create INSTEAD OF trigger on table: " + ct.Table)
				continue
			case ct.BodyErr != nil:
				fail(ct.BodyErr.Error())
				continue
			}
			triggerNames[parse.FoldName(head.Name)] = true
			on.HasTriggers = true
			on.Triggers = append(on.Triggers, Trigger{Op: ct.Op, Columns: ct.Columns})
		}
		if parse.StoredTail(*sql, head.Kind == "trigger") {
			fail("")
			continue
		}
		if t != nil {
			s.tables[parse.FoldName(t.Name)] = t
		}
	}
	if bad != nil {
		return nil, bad
	}
	if err != nil {
		return nil, err
	}
	return s, nil
}

// indexRow is an index made while reading the schema. Its root is 0 until
// the row that gives it is read.
type indexRow struct {
	table string // folded
	root  uint32
	def   *Index // of an automatic index, or nil
}

// indexSet holds the indexes made so far (sqlite3FindIndex), by folded name
// and by folded table name.
type indexSet struct {
	byName  map[string]*indexRow
	ofTable map[string][]*indexRow
	// unknown holds the prefix of the names of the automatic indexes of
	// each table whose constraints were not read.
	unknown []string
}

func (s *indexSet) add(name, table string, root uint32) *indexRow {
	x := &indexRow{table: table, root: root}
	s.byName[name] = x
	s.ofTable[table] = append(s.ofTable[table], x)
	return x
}

// addAutomatic adds the indexes of the constraints of t. That of the
// PRIMARY KEY of a WITHOUT ROWID table is the table itself.
func (s *indexSet) addAutomatic(t *Table) {
	prefix := parse.FoldName("sqlite_autoindex_" + t.Name + "_")
	if t.autoIndexes < 0 {
		s.unknown = append(s.unknown, prefix)
	}
	for k := 1; k <= t.autoIndexes; k++ {
		root := uint32(0)
		if k == t.pkIndex {
			root = t.Root
		}
		s.add(prefix+strconv.Itoa(k), parse.FoldName(t.Name), root).def = t.autoDefs[k-1]
	}
}

// dupRoot is sqlite3IndexHasDuplicateRootPage.
func (s *indexSet) dupRoot(x *indexRow) bool {
	return slices.ContainsFunc(s.ofTable[x.table], func(o *indexRow) bool { return o != x && o.root == x.root })
}

// masterName is the name sqlite3 has for t.
func (t *Table) masterName() string {
	if t.Root == 1 {
		return "sqlite_master"
	}
	return t.Name
}

func (t *Table) hasColumn(name string) bool {
	return slices.ContainsFunc(t.Columns, func(c Column) bool { return parse.EqualName(c.Name, name) })
}

// readSchemaRow reads the five columns of the row of sqlite_schema at c as
// OP_Column does; a missing column is NULL.
func readSchemaRow(c *btree.Cursor) ([5]record.Value, error) {
	var row [5]record.Value
	r, err := c.Record()
	if err != nil {
		return row, err
	}
	for k := range row {
		v, ok, err := r.Column(k)
		if err != nil {
			return row, err
		}
		if ok {
			row[k] = v
		}
	}
	return row, nil
}

// argText is the text sqlite3_exec passes for v: nil for NULL, an integer
// or a real as sqlite3 turns it into text, and a string or BLOB up to its
// first NUL.
func argText(v record.Value) *string {
	var s string
	switch v.Type {
	case record.Null:
		return nil
	case record.Integer:
		s = strconv.FormatInt(v.Int, 10)
	case record.Real:
		s = fp.Format(v.Float)
	default:
		b := v.Bytes
		if i := bytes.IndexByte(b, 0); i >= 0 {
			b = b[:i]
		}
		s = string(b)
	}
	return &s
}

// corruptSchema is the error of corruptSchema for an object named name.
func corruptSchema(name *string, extra string) error {
	obj := "?"
	if name != nil {
		obj = *name
	}
	msg := "malformed database schema (" + obj + ")"
	if extra != "" {
		msg += " - " + extra
	}
	return errors.New(msg)
}

// getUInt32 is sqlite3GetUInt32: decimal digits only, at most 4294967295.
func getUInt32(z string) (uint32, bool) {
	var v uint64
	i := 0
	for ; i < len(z) && z[i] >= '0' && z[i] <= '9'; i++ {
		v = v*10 + uint64(z[i]-'0')
		if v > math.MaxUint32 {
			return 0, false
		}
	}
	if i == 0 || i != len(z) {
		return 0, false
	}
	return uint32(v), true
}

// sameName is sqlite3_stricmp(a, b) == 0 for a column that may be NULL.
func sameName(a *string, b string) bool {
	return a != nil && parse.EqualName(*a, b)
}

func lower(b byte) byte {
	if 'A' <= b && b <= 'Z' {
		return b + 'a' - 'A'
	}
	return b
}

// newIndex is the index on t of a CREATE INDEX (sqlite3CreateIndex).
func newIndex(t *Table, name string, ci *parse.CreateIndex, root uint32, unique, format4 bool) *Index {
	x := &Index{Name: name, Columns: ci.Columns, Opaque: ci.Opaque, Where: ci.Where, Root: root, Unique: unique, UniqNotNull: unique}
	if x.Opaque || t.Columns == nil {
		x.Opaque = true
		return x
	}
	for i, name := range ci.Columns {
		c := ExprCol
		coll, desc := ci.Term(i)
		if ci.Exprs[i] != nil {
			x.Exprs, x.UniqNotNull = ci.Exprs, false
		} else {
			c = slices.IndexFunc(t.Columns, func(c Column) bool { return parse.EqualName(c.Name, name) })
			if coll == "" {
				coll = t.Columns[c].Collate
			}
			if c != t.RowidAlias && !t.Columns[c].NotNull {
				x.UniqNotNull = false
			}
		}
		if coll == "" {
			coll = "BINARY"
		}
		x.Cols, x.Colls, x.Desc = append(x.Cols, c), append(x.Colls, coll), append(x.Desc, desc && format4)
	}
	x.Covering = true
	for i := range t.Columns {
		x.Covering = x.Covering && (i == t.RowidAlias || slices.Contains(x.Cols, i))
	}
	return x
}

// tableFromRow is the table called name of the parsed SQL ct, or, with
// err, one whose SQL this package cannot read.
func tableFromRow(name string, root uint32, ct *parse.CreateTable, err error, format4 bool) *Table {
	t := &Table{Name: name, Root: root, RowidAlias: -1, autoIndexes: -1}
	if err != nil {
		t.Unsupported = fmt.Errorf("table %s: %w", t.Name, err)
		return t
	}
	t.HasCheck, t.Autoincrement, t.Strict, t.Conflict = ct.HasCheck, ct.Autoincrement, ct.Strict, ct.Conflict
	// A table this package cannot read still gets its columns, so that
	// INSERT reports an unknown column name before refusing it.
	if ct.WithoutRowid {
		t.Unsupported = fmt.Errorf("unsupported: WITHOUT ROWID table %s", t.Name)
	}
	for i, cd := range ct.Columns {
		if cd.Generated && t.Unsupported == nil {
			// Virtual generated columns are not stored in the record, so
			// record fields no longer line up with columns.
			t.Unsupported = fmt.Errorf("unsupported: generated column %s in table %s", cd.Name, t.Name)
		}
		t.Columns = append(t.Columns, Column{Name: cd.Name, Type: cd.Type, Affinity: AffinityOf(cd.Type), HasDefault: cd.HasDefault, NotNull: cd.NotNull, Collate: cd.Collate, Default: cd.Default, DefaultUnusable: cd.DefaultUnusable})
		// A column-constraint INTEGER PRIMARY KEY is an alias for the rowid,
		// except INTEGER PRIMARY KEY DESC (a quirk kept for compatibility).
		if cd.PrimaryKey && !cd.PKDesc && cd.StdType && parse.EqualName(cd.Type, "INTEGER") {
			t.RowidAlias = i
		}
	}
	// A table-constraint PRIMARY KEY on a single INTEGER column is an alias
	// too, with or without DESC.
	if len(ct.PrimaryKey) == 1 {
		for i, cd := range ct.Columns {
			if parse.EqualName(cd.Name, ct.PrimaryKey[0]) && cd.StdType && parse.EqualName(cd.Type, "INTEGER") {
				t.RowidAlias = i
			}
		}
	}
	// The automatic indexes of UNIQUE and of a PRIMARY KEY that is not the
	// rowid.
	for i, ax := range ct.Indexes {
		x := &Index{Name: "sqlite_autoindex_" + t.Name + "_" + strconv.Itoa(i+1), Cols: ax.Cols, Colls: ax.Colls, Desc: ax.Desc, Unique: true, PrimaryKey: i+1 == ct.PKIndex,
			replace: ax.OnError == "REPLACE", UniqNotNull: ax.UniqNotNull}
		if !format4 {
			x.Desc = make([]bool, len(ax.Desc))
		}
		for _, c := range ax.Cols {
			x.Columns = append(x.Columns, t.Columns[c].Name)
		}
		t.autoDefs = append(t.autoDefs, x)
	}
	for _, i := range ct.IndexOrder {
		t.Indexes = append(t.Indexes, t.autoDefs[i])
	}
	if ct.AutoIndexes < 0 {
		t.Indexes = append(t.Indexes, &Index{Opaque: true})
	}
	t.autoIndexes = ct.AutoIndexes
	t.withoutRowid = ct.WithoutRowid
	if ct.WithoutRowid {
		t.pkIndex = ct.PKIndex
	}
	return t
}
