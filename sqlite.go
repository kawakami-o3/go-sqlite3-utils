package sqlite3utils

import (
	"errors"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/btree"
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
	pager *pager.Pager
	// schema is nil until it can be read: the file was locked when the
	// connection was opened, or a statement that changed it failed.
	schema *schema.Schema
	// db is what the statements share: whether a transaction is open, and
	// how it ends.
	db *vdbe.Conn
	// running is the statements running: added when a statement starts
	// (sqlite3Step, READY to RUN) and removed when it halts
	// (sqlite3VdbeHalt: it finished, failed, or was reset or closed while
	// running). Those that are readers (Vdbe.bIsReader) are what sqlite3
	// counts in db->nVdbeRead.
	running map[*Stmt]bool
}

// Open opens the database file at path, creating it if it does not exist.
// A file that cannot be written is opened read-only. A file another
// connection is writing can be opened, as with sqlite3_open: the statements
// prepared on it fail with "database is locked" until the write is done.
func Open(path string) (*Conn, error) {
	p, err := pager.Open(path)
	if err != nil {
		return nil, err
	}
	return open(p)
}

func open(p *pager.Pager) (*Conn, error) {
	s, err := schema.Load(p)
	if err != nil && !errors.Is(err, pager.ErrBusy) {
		p.Close()
		return nil, err
	}
	c := &Conn{pager: p, schema: s}
	c.db = &vdbe.Conn{Pager: p, Peers: c, ParseSchema: c.reloadSchema, ResetSchema: func() { c.schema = nil }}
	return c, nil
}

// Close closes the database. A transaction still open is rolled back.
func (c *Conn) Close() error { return c.pager.Close() }

// halted removes s from the statements running. An EXPLAIN has no program
// that halts, so what its end commits is committed here.
func (c *Conn) halted(s *Stmt) {
	if s.explain && c.running[s] {
		c.db.HaltExplain(s.prog, s.others())
	}
	delete(c.running, s)
}

// Prepare compiles the first SQL statement in sql.
func (c *Conn) Prepare(sql string) (*Stmt, error) {
	s, _, err := c.PrepareTail(sql)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return &Stmt{}, nil
	}
	return s, nil
}

// PrepareTail compiles the first SQL statement in sql and returns the text
// after it. The statement is nil when sql holds no statement before the
// tail (only spaces, comments or a ";").
func (c *Conn) PrepareTail(sql string) (*Stmt, string, error) {
	if parse.IsTransaction(sql) {
		st, tail, err := parse.ParseNext(sql, &schema.Schema{}, compile.CodeRow)
		if err != nil {
			return nil, tail, err
		}
		s := &Stmt{conn: c, sql: sql[:len(sql)-len(tail)]}
		return s, tail, s.compile(st)
	}
	// As sqlite3 checks the schema cookie when it prepares: a schema
	// another connection changed is read again first.
	if err := c.checkSchema(); err != nil {
		if errors.Is(err, pager.ErrBusy) {
			// sqlite3 reads the schema when the parser first needs it, so
			// a syntax error comes first.
			if st, tail, perr := parse.ParseNext(sql, &schema.Schema{}, compile.CodeRow); perr != nil || st == nil {
				return nil, tail, perr
			}
		}
		return nil, "", err
	}
	st, tail, err := parse.ParseNext(sql, c.schema, compile.CodeRow)
	if err != nil || st == nil {
		return nil, tail, err
	}
	s := &Stmt{conn: c, sql: sql[:len(sql)-len(tail)]}
	if err := s.compile(st); err != nil {
		return nil, tail, err
	}
	return s, tail, nil
}

// checkSchema reads the schema if it has not been read, and again if its
// cookie changed. While the file is locked it keeps the one it has: sqlite3
// does not look at the file here, and running the statement finds the lock.
func (c *Conn) checkSchema() error {
	if c.schema == nil {
		return c.reloadSchema()
	}
	if c.pager.InWrite() {
		return nil
	}
	cookie, err := c.pager.SchemaCookie()
	if err == nil && cookie != c.schema.Cookie {
		err = c.reloadSchema()
	}
	if errors.Is(err, pager.ErrBusy) {
		return nil
	}
	return err
}

// compile makes the program of a parsed statement.
func (s *Stmt) compile(st parse.Stmt) error {
	c := s.conn
	explain := false
	if e, ok := st.(*parse.Explain); ok {
		explain, st = true, e.Stmt
	}
	var prog *vdbe.Program
	var err error
	switch x := st.(type) {
	case *parse.Select:
		prog, err = compile.Select(x, c.schema)
	case *parse.CreateTable:
		prog, err = compile.CreateTable(x, c.schema)
	case *parse.CreateIndex:
		prog, err = compile.CreateIndex(x, c.schema)
	case *parse.Insert:
		prog, err = compile.Insert(x, c.schema)
	case *parse.Delete:
		prog, err = compile.Delete(x, c.schema)
	case *parse.Transaction:
		prog = compile.Transaction(x, c.pager.ReadOnly())
	case *parse.Update:
		prog, err = compile.Update(x, c.schema)
	default:
		return errors.New("unsupported statement")
	}
	if err != nil {
		if explain && (strings.HasPrefix(err.Error(), "no such function: ") || strings.HasPrefix(err.Error(), "unknown function: ")) {
			// The shell is built to accept it in an EXPLAIN
			// (SQLITE_ENABLE_UNKNOWN_SQL_FUNCTION).
			return errors.New("unsupported: EXPLAIN with an unknown function")
		}
		return err
	}
	if explain {
		s.prog = prog
		s.explain, s.reader, s.writer = true, prog.Reader, !prog.ReadOnly
		s.columns, s.list, s.pos, s.vm = vdbe.ExplainColumns, vdbe.Explain(prog), 0, nil
		return nil
	}
	vm := vdbe.New(prog, c.db)
	vm.Others = s.others
	s.reader, s.writer = prog.Reader, !prog.ReadOnly
	s.columns, s.vm = prog.Columns, vm
	return nil
}

// reprepare is sqlite3Reprepare: after SQLITE_SCHEMA, the statement is
// compiled again against the schema as it now is.
func (s *Stmt) reprepare() error {
	s.vm.Close()
	c := s.conn
	cookie, err := c.pager.SchemaCookie()
	if err == nil && (c.schema == nil || cookie != c.schema.Cookie) {
		err = c.reloadSchema()
	}
	if err != nil {
		return err
	}
	st, _, err := parse.ParseNext(s.sql, s.conn.schema, compile.CodeRow)
	if err != nil {
		return err
	}
	return s.compile(st)
}

// reloadSchema reads the schema again (OP_ParseSchema).
func (c *Conn) reloadSchema() error {
	s, err := schema.Load(c.pager)
	if err != nil {
		return err
	}
	c.schema = s
	c.db.SchemaGen++
	return nil
}

// Exec runs every statement in sql in turn, discarding result rows. It
// stops at the first error, as sqlite3_exec does; the statements before it
// keep their effect.
func (c *Conn) Exec(sql string) error {
	for sql != "" {
		s, tail, err := c.PrepareTail(sql)
		if err != nil {
			return err
		}
		sql = tail
		if s == nil {
			continue
		}
		for {
			ok, err := s.Step()
			if err != nil {
				s.Close()
				return err
			}
			if !ok {
				break
			}
		}
		s.Close()
	}
	return nil
}

// The states of a statement, as sqlite3's Vdbe.eVdbeState.
const (
	stateReady = iota // prepared or reset, not started
	stateRun          // started, not halted
	stateHalt         // finished or failed
)

// Stmt is a prepared statement.
type Stmt struct {
	conn    *Conn
	explain bool // whether the statement is EXPLAIN
	// reader is Vdbe.bIsReader, writer !Vdbe.readOnly: see vdbe.Program.
	reader, writer bool
	state          int
	// err is the error the last Step returned, which Reset returns.
	err error
	// closed is whether Close was called; a closed statement does not run.
	closed  bool
	sql     string // the text of the statement, to compile it again
	columns []string
	vm      *vdbe.VM
	prog    *vdbe.Program // of an EXPLAIN
	// For EXPLAIN: the rows to return, and the next one.
	list [][]Value
	pos  int
	cur  []Value
}

// Step advances to the next result row. It returns false when there are no
// more rows.
//
// A statement stepped again after it finished or failed is reset and runs
// again, as sqlite3_step does (the automatic reset of sqlite3Step): a
// write is made again, and a query returns its rows from the first. An
// EXPLAIN never halts (sqlite3VdbeList): past its last row it returns
// false until it is reset, and it counts as running until then.
//
// A statement that finds the file locked as it begins fails with "database
// is locked" but has not ended: it counts as running until it is stepped
// again, which tries again, or reset or closed. So does a COMMIT that finds
// another connection reading the file: the transaction stays open.
func (s *Stmt) Step() (bool, error) {
	if s.conn == nil {
		return false, nil // an empty statement
	}
	if s.closed {
		// SQLITE_MISUSE: sqlite3 has freed a finalized statement.
		return false, errors.New("bad parameter or other API misuse")
	}
	if s.state == stateHalt {
		s.reset()
	}
	if s.state == stateReady {
		if s.conn.running == nil {
			s.conn.running = map[*Stmt]bool{}
		}
		s.conn.running[s] = true
		s.state = stateRun
	}
	ok, err := s.step()
	s.err = err
	if waiting := s.vm != nil && s.vm.Waiting(); (!ok || err != nil) && !s.explain && !waiting {
		s.state = stateHalt
		s.conn.halted(s)
	}
	return ok, err
}

// Reset is sqlite3_reset: the statement goes back to the start, and stops
// running if it was. It returns the error of the last Step, if that Step
// failed.
func (s *Stmt) Reset() error {
	if s.conn == nil || s.closed {
		return nil
	}
	err := s.err
	s.reset()
	return err
}

// reset is sqlite3VdbeReset: a running statement halts (and is no longer
// counted), and the program is ready to run from its start.
func (s *Stmt) reset() {
	if s.vm != nil {
		s.vm.Reset()
	}
	if s.state == stateRun {
		s.conn.halted(s)
	}
	s.pos, s.cur, s.err, s.state = 0, nil, nil, stateReady
}

// others describes the other statements running on the connection.
func (s *Stmt) others() (r vdbe.Running) {
	for o := range s.conn.running {
		if o != s {
			r.Any = true
			r.Reader = r.Reader || o.reader
			r.Writer = r.Writer || o.writer
		}
	}
	return r
}

// EachCursor calls f with each cursor of the statements running on the
// connection (btree.Peers): a write saves those on the table it writes,
// and checks the pages the others hold. A halted statement's cursors are
// closed in sqlite3 (closeAllCursors), so they are left out.
func (c *Conn) EachCursor(f func(*btree.Cursor)) {
	for s := range c.running {
		if s.vm != nil {
			s.vm.EachCursor(f)
		}
	}
}

func (s *Stmt) step() (bool, error) {
	if s.vm == nil {
		if s.pos >= len(s.list) {
			s.cur = nil
			return false, nil
		}
		s.cur = s.list[s.pos]
		s.pos++
		return true, nil
	}
	ok, err := s.vm.Step()
	// SQLITE_MAX_SCHEMA_RETRY.
	for retry := 0; errors.Is(err, vdbe.ErrSchema) && retry < 50; retry++ {
		if err = s.reprepare(); err != nil {
			return false, err
		}
		if s.vm == nil {
			return s.step()
		}
		ok, err = s.vm.Step()
	}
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

// Close releases the statement. A statement that has not run to its end
// has its changes discarded.
func (s *Stmt) Close() error {
	if s.vm != nil {
		s.vm.Close()
	}
	if s.conn != nil {
		s.closed = true
		s.conn.halted(s)
	}
	return nil
}
