// Package compile generates VDBE programs from parsed statements.
package compile

import (
	"fmt"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// Select compiles `SELECT * FROM table`. The layout follows what sqlite3
// generates for the same statement:
//
//	Init → OpenRead → Rewind → (Rowid | Column [RealAffinity])* → ResultRow
//	→ Next → Halt → Transaction → Goto 1
func Select(s *parse.Select, sch *schema.Schema) (*vdbe.Program, error) {
	t, ok := sch.Table(s.Table)
	if !ok {
		return nil, fmt.Errorf("no such table: %s", s.Table)
	}
	if t.Unsupported != nil {
		return nil, t.Unsupported
	}
	const cur = 0
	n := len(t.Columns)
	prog := &vdbe.Program{NumRegs: n, NumCursors: 1}
	emit := func(op vdbe.Op) int {
		prog.Ops = append(prog.Ops, op)
		return len(prog.Ops) - 1
	}

	initAddr := emit(vdbe.Op{Opcode: vdbe.OpInit})
	emit(vdbe.Op{Opcode: vdbe.OpOpenRead, P1: cur, P2: int(t.Root), P4: n, Comment: t.Name})
	rewind := emit(vdbe.Op{Opcode: vdbe.OpRewind, P1: cur})
	loop := len(prog.Ops)
	for i, col := range t.Columns {
		reg := 1 + i
		prog.Columns = append(prog.Columns, col.Name)
		if i == t.RowidAlias {
			emit(vdbe.Op{Opcode: vdbe.OpRowid, P1: cur, P2: reg})
			continue
		}
		op := vdbe.Op{Opcode: vdbe.OpColumn, P1: cur, P2: i, P3: reg, Comment: col.Name}
		if col.HasDefault {
			// sqlite3 puts the default value in P4, for rows that predate
			// the column. Evaluating defaults is not implemented yet, so
			// such rows fail instead of reading as NULL.
			op.P4 = fmt.Errorf("unsupported: DEFAULT value of column %s for a row written before the column was added", col.Name)
		}
		emit(op)
		if col.Affinity == schema.Real {
			// Integral REAL values may be stored as integers on disk.
			emit(vdbe.Op{Opcode: vdbe.OpRealAffinity, P1: reg})
		}
	}
	emit(vdbe.Op{Opcode: vdbe.OpResultRow, P1: 1, P2: n})
	emit(vdbe.Op{Opcode: vdbe.OpNext, P1: cur, P2: loop, P5: 1})
	halt := emit(vdbe.Op{Opcode: vdbe.OpHalt})
	prog.Ops[rewind].P2 = halt
	tx := emit(vdbe.Op{Opcode: vdbe.OpTransaction, P3: 1, P4: 0, P5: 1})
	prog.Ops[initAddr].P2 = tx
	emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: initAddr + 1})
	return prog, nil
}
