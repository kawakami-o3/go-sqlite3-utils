package compile

import (
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// Transaction compiles a statement that begins or ends a transaction or a
// savepoint (sqlite3BeginTransaction, sqlite3EndTransaction and
// sqlite3Savepoint).
func Transaction(t *parse.Transaction, readOnly bool) *vdbe.Program {
	c := &compiler{}
	initAddr := c.emit(vdbe.Op{Opcode: vdbe.OpInit})
	switch t.Op {
	case parse.BeginImmediate, parse.BeginExclusive:
		lock := 1
		if t.Op == parse.BeginExclusive {
			lock = 2
		}
		main := lock
		if readOnly {
			main = 0
		}
		c.emit(vdbe.Op{Opcode: vdbe.OpTransaction, P2: main})
		c.emit(vdbe.Op{Opcode: vdbe.OpTransaction, P1: 1, P2: lock}) // the temp database
		c.emit(vdbe.Op{Opcode: vdbe.OpAutoCommit})
	case parse.Begin:
		c.emit(vdbe.Op{Opcode: vdbe.OpAutoCommit})
	case parse.Commit:
		c.emit(vdbe.Op{Opcode: vdbe.OpAutoCommit, P1: 1})
	case parse.Rollback:
		c.emit(vdbe.Op{Opcode: vdbe.OpAutoCommit, P1: 1, P2: 1})
	case parse.Savepoint:
		c.emit(vdbe.Op{Opcode: vdbe.OpSavepoint, P1: vdbe.SavepointBegin, P4: t.Name})
	case parse.Release:
		c.emit(vdbe.Op{Opcode: vdbe.OpSavepoint, P1: vdbe.SavepointRelease, P4: t.Name})
	case parse.RollbackTo:
		c.emit(vdbe.Op{Opcode: vdbe.OpSavepoint, P1: vdbe.SavepointRollback, P4: t.Name})
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpHalt})
	c.ops[initAddr].P2 = c.addr()
	c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: initAddr + 1})
	return c.program(0)
}
