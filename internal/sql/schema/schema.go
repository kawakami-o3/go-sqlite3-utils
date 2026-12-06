// Package schema reads table definitions from sqlite_schema.
//
// See https://www.sqlite.org/schematab.html and
// https://www.sqlite.org/datatype3.html#determination_of_column_affinity.
package schema

import (
	"fmt"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/btree"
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

// AffinityOf returns the affinity of a column with declared type typ,
// by the rules of datatype3.html section 3.1 (applied in order).
func AffinityOf(typ string) Affinity {
	t := strings.ToUpper(typ)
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
}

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
	t, ok := s.tables[strings.ToLower(name)]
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
	s := &Schema{tables: map[string]*Table{}}
	st := schemaTable
	s.tables["sqlite_schema"] = &st
	s.tables["sqlite_master"] = &st
	if p.PageCount() == 0 {
		return s, nil
	}
	c, err := btree.OpenTable(p, 1)
	if err != nil {
		return nil, err
	}
	var indexes []*parse.CreateIndex
	for err = c.First(); err == nil && !c.Eof(); err = c.Next() {
		payload, err := c.Payload()
		if err != nil {
			return nil, err
		}
		row, err := record.Decode(payload)
		if err != nil {
			return nil, err
		}
		if len(row) < 5 {
			continue
		}
		var t *Table
		switch row[0].TextString() {
		case "table":
			t = tableFromRow(row)
		case "view":
			name := row[1].TextString()
			t = &Table{Name: name, RowidAlias: -1, Unsupported: fmt.Errorf("unsupported: view %s", name)}
		case "index":
			// Automatic indexes (sql NULL) are taken from the table's
			// constraints instead.
			if row[4].Type == record.Null {
				continue
			}
			ci, err := parse.ParseCreateIndex(row[4].TextString())
			if err != nil {
				ci = &parse.CreateIndex{Table: row[2].TextString(), Opaque: true}
			}
			ci.Table = row[2].TextString()
			indexes = append(indexes, ci)
			continue
		default:
			continue
		}
		s.tables[strings.ToLower(t.Name)] = t
	}
	if err != nil {
		return nil, err
	}
	// Index rows may come before their table's row.
	for _, ci := range indexes {
		if t, ok := s.tables[strings.ToLower(ci.Table)]; ok {
			t.Indexes = append(t.Indexes, Index{Columns: ci.Columns, Opaque: ci.Opaque})
		}
	}
	return s, nil
}

func tableFromRow(row []record.Value) *Table {
	t := &Table{Name: row[1].TextString(), Root: uint32(row[3].Int), RowidAlias: -1}
	ct, err := parse.ParseCreateTable(row[4].TextString())
	if err != nil {
		t.Unsupported = fmt.Errorf("table %s: %w", t.Name, err)
		return t
	}
	if ct.WithoutRowid {
		t.Unsupported = fmt.Errorf("unsupported: WITHOUT ROWID table %s", t.Name)
		return t
	}
	for i, cd := range ct.Columns {
		if cd.Generated {
			// Virtual generated columns are not stored in the record, so
			// record fields no longer line up with columns.
			t.Unsupported = fmt.Errorf("unsupported: generated column %s in table %s", cd.Name, t.Name)
			return t
		}
		t.Columns = append(t.Columns, Column{Name: cd.Name, Type: cd.Type, Affinity: AffinityOf(cd.Type), HasDefault: cd.HasDefault, NotNull: cd.NotNull, Collate: cd.Collate})
		// A column-constraint INTEGER PRIMARY KEY is an alias for the rowid,
		// except INTEGER PRIMARY KEY DESC (a quirk kept for compatibility).
		if cd.PrimaryKey && !cd.PKDesc && strings.EqualFold(cd.Type, "INTEGER") {
			t.RowidAlias = i
		}
	}
	// A table-constraint PRIMARY KEY on a single INTEGER column is an alias
	// too, with or without DESC.
	if len(ct.PrimaryKey) == 1 {
		for i, col := range t.Columns {
			if strings.EqualFold(col.Name, ct.PrimaryKey[0]) && strings.EqualFold(col.Type, "INTEGER") {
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
