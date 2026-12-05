package sqlite3utils

import (
	"github.com/kawakami-o3/go-sqlite3-utils/internal/pager"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/compile"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// Value is one SQL value. Only the field matching Type is meaningful:
// Int for Integer, Float for Real, Bytes for Text and Blob.
type Value = record.Value

// Type is the storage class of a Value.
type Type = record.Type

// Storage classes.
const (
	Null    = record.Null
	Integer = record.Integer
	Real    = record.Real
	Text    = record.Text
	Blob    = record.Blob
)

// Conn is an open database.
type Conn struct {
	pager  *pager.Pager
	schema *schema.Schema
}

// Open opens the database file at path for reading.
func Open(path string) (*Conn, error) {
	p, err := pager.Open(path)
	if err != nil {
		return nil, err
	}
	s, err := schema.Load(p)
	if err != nil {
		p.Close()
		return nil, err
	}
	return &Conn{pager: p, schema: s}, nil
}

// Close closes the database.
func (c *Conn) Close() error { return c.pager.Close() }

// Prepare compiles one SQL statement.
func (c *Conn) Prepare(sql string) (*Stmt, error) {
	st, err := parse.Parse(sql)
	if err != nil {
		return nil, err
	}
	explain := false
	if e, ok := st.(*parse.Explain); ok {
		explain, st = true, e.Stmt
	}
	var prog *vdbe.Program
	switch s := st.(type) {
	case *parse.Select:
		prog, err = compile.Select(s, c.schema)
	default:
		return nil, errUnsupported(st)
	}
	if err != nil {
		return nil, err
	}
	if explain {
		return &Stmt{columns: vdbe.ExplainColumns, rows: vdbe.Explain(prog)}, nil
	}
	return &Stmt{columns: prog.Columns, vm: vdbe.New(prog, c.pager)}, nil
}

type unsupportedError struct{ stmt parse.Stmt }

func (e unsupportedError) Error() string { return "unsupported statement" }

func errUnsupported(s parse.Stmt) error { return unsupportedError{s} }

// Stmt is a prepared statement.
type Stmt struct {
	columns []string
	vm      *vdbe.VM
	// For EXPLAIN: the rows to return, and the current one.
	rows [][]Value
	cur  []Value
}

// Step advances to the next result row. It returns false when there are no
// more rows.
func (s *Stmt) Step() (bool, error) {
	if s.vm == nil {
		if len(s.rows) == 0 {
			s.cur = nil
			return false, nil
		}
		s.cur, s.rows = s.rows[0], s.rows[1:]
		return true, nil
	}
	ok, err := s.vm.Step()
	if ok {
		s.cur = s.vm.Row()
	} else {
		s.cur = nil
	}
	return ok, err
}

// ColumnCount returns the number of result columns.
func (s *Stmt) ColumnCount() int { return len(s.columns) }

// ColumnName returns the name of result column i.
func (s *Stmt) ColumnName(i int) string { return s.columns[i] }

// Column returns column i of the current row. Text and Blob values are valid
// only until the next call to Step.
func (s *Stmt) Column(i int) Value { return s.cur[i] }

// Close releases the statement.
func (s *Stmt) Close() error { return nil }
