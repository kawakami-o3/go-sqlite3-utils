package vdbe

import (
	"errors"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/btree"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/pager"
)

// Conn is what the statements of a connection share: the part of sqlite3's
// connection object (struct sqlite3) that says how a transaction ends.
type Conn struct {
	Pager *pager.Pager
	// Peers are the cursors of every statement running (btree.Peers).
	Peers btree.Peers
	// ParseSchema reads the schema for OP_ParseSchema, and ResetSchema
	// forgets it (sqlite3ResetAllSchemasOfConnection).
	ParseSchema func() error
	ResetSchema func()
	// SchemaGen counts the times the schema was read
	// (Schema.iGeneration). A cookie that was rolled back can come again
	// with another schema.
	SchemaGen int

	// inTx is !sqlite3.autoCommit.
	inTx bool
	// savepoints are the names of the savepoints open, the oldest first.
	// The oldest is not counted in sqlite3.nSavepoint, nor known to the
	// pager, if it began the transaction (isTransactionSavepoint).
	savepoints  []string
	txSavepoint bool
	nStatement  int
	// schemaChanged is DBFLAG_SchemaChange: the transaction changed the
	// schema. corrupt is SQLITE_CorruptRdOnly: it found the file corrupt,
	// and can write no more.
	schemaChanged, corrupt bool
	// changes, totalChanges and lastRowid are what changes(),
	// total_changes() and last_insert_rowid() return (sqlite3.nChange,
	// nTotalChange and lastRowid).
	changes, totalChanges, lastRowid int64
}

// Running is what sqlite3 knows of the statements running on a connection
// besides one: whether there is any (db->nVdbeActive), one that opened a
// transaction (db->nVdbeRead), and one that may write (db->nVdbeWrite).
type Running struct {
	Any, Reader, Writer bool
}

// The P1 of OP_Savepoint.
const (
	SavepointBegin = iota
	SavepointRelease
	SavepointRollback
)

// errAbortRollback is SQLITE_ABORT_ROLLBACK: a rollback took away what the
// statement was reading.
var errAbortRollback = errors.New("abort due to ROLLBACK")

func (c *Conn) nSavepoint() int {
	if c.txSavepoint {
		return len(c.savepoints) - 1
	}
	return len(c.savepoints)
}

// halting is a statement that ends.
type halting struct {
	reader, readOnly, stmtJournal bool
	// wrote is whether it began to write.
	wrote bool
	// iStatement is Vdbe.iStatement: the number of its savepoint, from 1,
	// or 0.
	iStatement int
	others     Running
	// countChanges is Vdbe.changeCntOn: at its end the statement sets
	// Conn.changes to nChange, the rows it changed.
	countChanges bool
	nChange      int64
}

// halt is sqlite3VdbeHalt, after the cursors are closed: it ends the
// statement, which failed with err unless that is nil, and the transaction
// if it was the statement's own. It returns the error of the statement.
// With busy, the statement only read and a transaction left open could not
// be committed: it has not ended, and can be halted again.
func (c *Conn) halt(h *halting, err error) (_ error, busy bool) {
	if !h.reader {
		return err, false
	}
	const release, rollback = 1, 2
	op := 0
	full := errors.Is(err, pager.ErrFull)
	switch {
	case full && h.stmtJournal:
		op = rollback
	case full || pager.IsIOError(err):
		c.rollbackAll(h, true, false)
		c.endTx()
	case err != nil && h.wrote && strings.HasPrefix(err.Error(), "unsupported:"):
		// Where this package stops and sqlite3 goes on, the file is left
		// as it was before the transaction; sqlite3's own rollback may
		// leave pages changed.
		c.rollbackAll(h, c.inTx, true)
		c.endTx()
	}
	if !c.inTx && !h.others.Writer {
		switch {
		case err == nil:
			if c.corrupt {
				err, c.corrupt = btree.ErrCorrupt, false
			} else {
				err = c.commit(h)
			}
			if errors.Is(err, pager.ErrBusy) && h.readOnly {
				return err, true
			}
			if err != nil {
				c.rollbackAll(h, false, false)
			} else {
				c.schemaChanged = false
			}
		case errors.Is(err, ErrSchema) && h.others.Any:
			h.nChange = 0
			// The transaction stays for the statement compiled again. If
			// that fails, it ends when a statement next halts.
		default:
			c.rollbackAll(h, false, false)
		}
		c.nStatement = 0
	} else if op == 0 {
		if op = release; err != nil {
			op = rollback
		}
	}
	if op != 0 && c.nStatement > 0 && h.iStatement > 0 {
		if cerr := c.closeStatement(h, op == rollback); cerr != nil {
			if err == nil || strings.Contains(err.Error(), " constraint failed") {
				err = cerr
			}
			c.rollbackAll(h, true, false)
			c.endTx()
		}
	}
	// A statement that is compiled again counts when it has run.
	if h.countChanges && !errors.Is(err, ErrSchema) {
		if op == rollback {
			h.nChange = 0
		}
		c.changes = h.nChange
		c.totalChanges += h.nChange
		h.nChange = 0
	}
	return err, false
}

// HaltExplain ends an EXPLAIN that was running. It never fails by itself.
func (c *Conn) HaltExplain(prog *Program, others Running) {
	_, _ = c.halt(&halting{reader: prog.Reader, readOnly: prog.ReadOnly, countChanges: prog.CountChanges, others: others}, nil)
}

// endTx goes back to autocommit (sqlite3CloseSavepoints with autoCommit=1).
func (c *Conn) endTx() {
	c.inTx = false
	c.closeSavepoints()
}

func (c *Conn) closeSavepoints() {
	c.savepoints, c.txSavepoint, c.nStatement = nil, false, 0
}

// commit is vdbeCommit.
func (c *Conn) commit(h *halting) error {
	if err := c.Pager.Commit(); err != nil {
		return err
	}
	c.endBtree(h)
	return nil
}

// endBtree is btreeEndTransaction: the read transaction ends too, unless
// another statement reads.
func (c *Conn) endBtree(h *halting) {
	if !h.others.Reader {
		c.Pager.EndRead()
	}
}

// rollbackAll is sqlite3RollbackAll, with SQLITE_ABORT_ROLLBACK (trip) or
// SQLITE_OK. With exact the file is left as it was.
func (c *Conn) rollbackAll(h *halting, trip, exact bool) {
	h.nChange = 0
	c.saveCursors(trip && c.schemaChanged)
	if exact {
		_ = c.Pager.Abandon()
	} else {
		// If it fails, the statement's own error is the one to report,
		// and the pager keeps the journal for the next transaction.
		_ = c.Pager.Rollback()
	}
	c.endBtree(h)
	if c.schemaChanged {
		c.resetSchema()
	}
	c.corrupt = false
}

// saveCursors is sqlite3BtreeTripAllCursors before a rollback: the cursors
// save their positions, or, with trip, cannot be used any more.
func (c *Conn) saveCursors(trip bool) {
	fault := errAbortRollback
	if !trip {
		if fault = btree.SaveAll(c.Peers, 0, nil); fault == nil {
			return
		}
	}
	c.Peers.EachCursor(func(cur *btree.Cursor) { cur.Fault(fault) })
}

func (c *Conn) resetSchema() {
	c.ResetSchema()
	c.schemaChanged = false
}

// closeStatement is sqlite3VdbeCloseStatement.
func (c *Conn) closeStatement(h *halting, rollback bool) error {
	i := h.iStatement - 1
	var err error
	if rollback {
		err = c.rollbackSavepoint(i)
	}
	if err == nil {
		err = c.Pager.ReleaseSavepoint(i)
	}
	c.nStatement--
	h.iStatement = 0
	return err
}

func (c *Conn) rollbackSavepoint(i int) error {
	if !c.Pager.InWrite() {
		return nil
	}
	if err := btree.SaveAll(c.Peers, 0, nil); err != nil {
		return err
	}
	return c.Pager.RollbackSavepoint(i)
}

// found notes an error that ended a statement (abort_due_to_error).
func (c *Conn) found(err error) {
	if c.inTx && isCorrupt(err) {
		c.corrupt = true
	}
}

// isCorrupt reports whether err is SQLITE_CORRUPT.
func isCorrupt(err error) bool {
	return strings.HasPrefix(err.Error(), btree.ErrCorrupt.Error()) || strings.HasPrefix(err.Error(), "malformed database schema")
}

// haltInside halts the statement from an instruction of its program. When
// the file is locked, it runs the instruction again at the next Step.
func (vm *VM) haltInside() (err error, busy bool) {
	vm.closeCursors()
	vm.h.others = vm.others()
	if err, busy = vm.db.halt(&vm.h, nil); busy {
		vm.waiting = true
		vm.pc--
		return err, true
	}
	vm.done = true
	return err, false
}

// autoCommit is OP_AutoCommit. It ends the program unless it returns an
// error with vm.done unset.
func (vm *VM) autoCommit(op *Op) error {
	c := vm.db
	on, rollback := op.P1 != 0, op.P2 != 0
	switch {
	case on != c.inTx:
		switch {
		case !on:
			return errors.New("cannot start a transaction within a transaction")
		case rollback:
			return errors.New("cannot rollback - no transaction is active")
		}
		return errors.New("cannot commit - no transaction is active")
	case rollback:
		vm.closeCursors()
		vm.h.others = vm.others()
		c.rollbackAll(&vm.h, true, false)
	case on && vm.others().Writer:
		return errors.New("cannot commit transaction - SQL statements in progress")
	}
	c.inTx = !on
	err, busy := vm.haltInside()
	if busy {
		c.inTx = on
		return err
	}
	c.closeSavepoints()
	return err
}

// savepoint is OP_Savepoint. The program goes on after it, unless it
// committed the transaction.
func (vm *VM) savepoint(op *Op) error {
	c := vm.db
	name := op.P4.(string)
	if op.P1 == SavepointBegin {
		if vm.others().Writer {
			return errors.New("cannot open savepoint - SQL statements in progress")
		}
		if !c.inTx {
			c.inTx, c.txSavepoint = true, true
		}
		c.savepoints = append(c.savepoints, name)
		return nil
	}
	at := len(c.savepoints) - 1
	for at >= 0 && !equalFold(c.savepoints[at], name) {
		at--
	}
	if at < 0 {
		return errors.New("no such savepoint: " + name)
	}
	if op.P1 == SavepointRelease {
		if vm.others().Writer {
			return errors.New("cannot release savepoint - SQL statements in progress")
		}
		if at == 0 && c.txSavepoint {
			c.inTx = false
			err, busy := vm.haltInside()
			if err != nil {
				// Unlike after COMMIT, the transaction goes on, even when
				// what it did has been rolled back.
				c.inTx = true
				if !busy {
					c.found(err)
				}
				return err
			}
			c.closeSavepoints()
			return nil
		}
	}
	i := at
	if c.txSavepoint {
		i--
	}
	if op.P1 == SavepointRelease {
		if err := c.Pager.ReleaseSavepoint(i); err != nil {
			return err
		}
		c.savepoints = c.savepoints[:at]
		return nil
	}
	changed := c.schemaChanged
	c.saveCursors(changed)
	if err := c.rollbackSavepoint(i); err != nil {
		return err
	}
	if changed {
		c.resetSchema()
		c.schemaChanged = true
	}
	c.savepoints = c.savepoints[:at+1]
	return nil
}

// equalFold is sqlite3StrICmp: only ASCII letters fold.
func equalFold(a, b string) bool {
	lower := func(c byte) byte {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		return c
	}
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		if lower(a[i]) != lower(b[i]) {
			return false
		}
	}
	return true
}
