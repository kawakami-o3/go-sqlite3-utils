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

// Table is a table definition.
type Table struct {
	Name    string
	Root    uint32
	Columns []Column
	// RowidAlias is the index of the INTEGER PRIMARY KEY column, which is
	// stored as NULL in the record and reads as the rowid; -1 if none.
	RowidAlias int
	// Indexes are the table's indexes, including those sqlite3 creates for
	// UNIQUE and PRIMARY KEY constraints.
	Indexes []Index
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
	// IsView is set for a view.
	IsView bool
	// ViewSQL is the CREATE VIEW statement of a view.
	ViewSQL string
}

// Index is an index on a table, described as far as needed to tell which
// queries could use it.
type Index struct {
	Columns []string // indexed columns, in order
	Opaque  bool     // on expressions, or partial
}

// Schema holds the tables of a database.
type Schema struct {
	tables map[string]*Table // keyed by lower-cased name
	// objects maps the lower-cased name of every row of sqlite_schema to
	// its type ("table", "view", "index", "trigger").
	objects map[string]string
	// Cookie is the schema cookie (header offset 40).
	Cookie uint32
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

// Load reads the schema of the database behind p.
func Load(p *pager.Pager) (*Schema, error) {
	s := &Schema{tables: map[string]*Table{}, objects: map[string]string{}}
	st := schemaTable
	s.tables["sqlite_schema"] = &st
	s.tables["sqlite_master"] = &st
	if p.PageCount() == 0 {
		return s, nil
	}
	h, err := p.Page(1)
	if err != nil {
		return nil, err
	}
	s.Cookie = binary.BigEndian.Uint32(h[40:])
	triggers := map[string][]Trigger{}
	c, err := btree.OpenTable(p, 1, nil)
	if err != nil {
		return nil, err
	}
	var indexes []*parse.CreateIndex
	// What sqlite3InitCallback checks of each row (corruptSchema): the
	// first failure is kept and the rows are read on.
	var bad error
	indexNames := map[string]bool{}
	mxPage := p.PageCount()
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
			// An index made for a PRIMARY KEY or UNIQUE constraint. Those
			// are taken from the table's constraints; another name must
			// be an index made before.
			name := parse.FoldName(*argv[1])
			if !strings.HasPrefix(name, "sqlite_autoindex_") && !indexNames[name] {
				fail("orphan index")
			}
			continue
		}
		root, ok := getUInt32(*argv[3])
		if !ok || root > mxPage && mxPage > 0 {
			fail("invalid rootpage")
		}
		var t *Table
		switch row[0].TextString() {
		case "table":
			t = tableFromRow(row[:], root)
		case "view":
			name := row[1].TextString()
			t = &Table{Name: name, RowidAlias: -1, Unsupported: fmt.Errorf("unsupported: view %s", name), IsView: true,
				ViewSQL: row[4].TextString()}
		case "index":
			indexNames[parse.FoldName(row[1].TextString())] = true
			ci, err := parse.ParseCreateIndex(row[4].TextString())
			if err != nil {
				ci = &parse.CreateIndex{Table: row[2].TextString(), Opaque: true}
			}
			ci.Table = row[2].TextString()
			indexes = append(indexes, ci)
			continue
		case "trigger":
			// A trigger whose event cannot be read fires on every
			// statement (Op "").
			var tr Trigger
			if op, cols, err := parse.ParseTriggerEvent(row[4].TextString()); err == nil {
				tr = Trigger{Op: op, Columns: cols}
			}
			name := parse.FoldName(row[2].TextString())
			triggers[name] = append(triggers[name], tr)
			continue
		default:
			continue
		}
		s.tables[parse.FoldName(t.Name)] = t
	}
	if bad != nil {
		return nil, bad
	}
	if err != nil {
		return nil, err
	}
	for name, trs := range triggers {
		if t, ok := s.tables[name]; ok {
			t.HasTriggers = true
			t.Triggers = trs
		}
	}
	// Index rows may come before their table's row.
	for _, ci := range indexes {
		if t, ok := s.tables[parse.FoldName(ci.Table)]; ok {
			t.Indexes = append(t.Indexes, Index{Columns: ci.Columns, Opaque: ci.Opaque})
		}
	}
	return s, nil
}

// readSchemaRow reads the five columns of the row of sqlite_schema at c as
// OP_Column does; a missing column is NULL.
func readSchemaRow(c *btree.Cursor) ([5]record.Value, error) {
	var row [5]record.Value
	payload, err := c.Payload()
	if err != nil {
		return row, err
	}
	first, err := c.PayloadFirst()
	if err != nil {
		return row, err
	}
	r := record.NewRow(payload, first)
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

func lower(b byte) byte {
	if 'A' <= b && b <= 'Z' {
		return b + 'a' - 'A'
	}
	return b
}

func tableFromRow(row []record.Value, root uint32) *Table {
	t := &Table{Name: row[1].TextString(), Root: root, RowidAlias: -1}
	ct, err := parse.ParseCreateTable(row[4].TextString())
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
		if cd.PrimaryKey && !cd.PKDesc && parse.EqualName(cd.Type, "INTEGER") {
			t.RowidAlias = i
		}
	}
	// A table-constraint PRIMARY KEY on a single INTEGER column is an alias
	// too, with or without DESC.
	if len(ct.PrimaryKey) == 1 {
		for i, col := range t.Columns {
			if parse.EqualName(col.Name, ct.PrimaryKey[0]) && parse.EqualName(col.Type, "INTEGER") {
				t.RowidAlias = i
			}
		}
	}
	// The automatic indexes of UNIQUE and of a PRIMARY KEY that is not the
	// rowid. Duplicates do no harm here.
	for i, cd := range ct.Columns {
		if cd.Unique || cd.PrimaryKey && i != t.RowidAlias {
			t.Indexes = append(t.Indexes, Index{Columns: []string{cd.Name}})
		}
	}
	if len(ct.PrimaryKey) > 0 && !(len(ct.PrimaryKey) == 1 && t.RowidAlias >= 0) {
		t.Indexes = append(t.Indexes, Index{Columns: ct.PrimaryKey})
	}
	for _, u := range ct.Unique {
		t.Indexes = append(t.Indexes, Index{Columns: u})
	}
	return t
}
