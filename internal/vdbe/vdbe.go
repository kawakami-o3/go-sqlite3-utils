// Package vdbe is the virtual machine that runs compiled SQL.
//
// Opcode names and the meaning of P1..P5 follow SQLite.
// See https://www.sqlite.org/opcode.html.
package vdbe

import (
	"errors"
	"fmt"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/btree"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/pager"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// Opcode is a VDBE instruction.
type Opcode uint8

const (
	OpInit Opcode = iota
	OpGoto
	OpHalt
	OpTransaction
	OpOpenRead
	OpRewind
	OpNext
	OpRowid
	OpColumn
	OpRealAffinity
	OpResultRow
)

var opNames = [...]string{
	OpInit:         "Init",
	OpGoto:         "Goto",
	OpHalt:         "Halt",
	OpTransaction:  "Transaction",
	OpOpenRead:     "OpenRead",
	OpRewind:       "Rewind",
	OpNext:         "Next",
	OpRowid:        "Rowid",
	OpColumn:       "Column",
	OpRealAffinity: "RealAffinity",
	OpResultRow:    "ResultRow",
}

func (o Opcode) String() string {
	if int(o) < len(opNames) {
		return opNames[o]
	}
	return fmt.Sprintf("Opcode(%d)", o)
}

// Op is one instruction. P4 is nil, an int, or (for Column) an error to
// return when the record has no field for the column.
type Op struct {
	Opcode     Opcode
	P1, P2, P3 int
	P4         any
	P5         uint16
	Comment    string
}

// Program is a compiled statement.
type Program struct {
	Ops        []Op
	NumRegs    int // registers are numbered 1..NumRegs
	NumCursors int
	Columns    []string // result column names
}

// cursor is an open B-tree cursor with the decoded record of its row cached.
type cursor struct {
	bt      *btree.Cursor
	row     []record.Value
	decoded bool
}

func (c *cursor) invalidate() { c.row, c.decoded = nil, false }

// VM runs a Program.
type VM struct {
	prog    *Program
	pager   *pager.Pager
	pc      int
	regs    []record.Value
	cursors []*cursor
	result  []record.Value
	done    bool
}

// New prepares prog to run against the database behind p.
func New(prog *Program, p *pager.Pager) *VM {
	return &VM{
		prog:    prog,
		pager:   p,
		regs:    make([]record.Value, prog.NumRegs+1),
		cursors: make([]*cursor, prog.NumCursors),
	}
}

// Row returns the current result row. It is valid until the next Step.
func (vm *VM) Row() []record.Value { return vm.result }

// Step runs until the next result row (true) or the end of the program (false).
func (vm *VM) Step() (bool, error) {
	if vm.done {
		return false, nil
	}
	ops := vm.prog.Ops
	for vm.pc < len(ops) {
		op := &ops[vm.pc]
		vm.pc++
		switch op.Opcode {
		case OpInit, OpGoto:
			vm.pc = op.P2
		case OpHalt:
			vm.done = true
			return false, nil
		case OpTransaction:
			// Read-only access to a file nobody else writes: nothing to do yet.
		case OpOpenRead:
			bt, err := btree.OpenTable(vm.pager, uint32(op.P2))
			if err != nil {
				return false, err
			}
			vm.cursors[op.P1] = &cursor{bt: bt}
		case OpRewind:
			c := vm.cursors[op.P1]
			if err := c.bt.First(); err != nil {
				return false, err
			}
			c.invalidate()
			if c.bt.Eof() {
				vm.pc = op.P2
			}
		case OpNext:
			c := vm.cursors[op.P1]
			if err := c.bt.Next(); err != nil {
				return false, err
			}
			c.invalidate()
			if !c.bt.Eof() {
				vm.pc = op.P2
			}
		case OpRowid:
			r, err := vm.cursors[op.P1].bt.Rowid()
			if err != nil {
				return false, err
			}
			vm.regs[op.P2] = record.IntValue(r)
		case OpColumn:
			c := vm.cursors[op.P1]
			if !c.decoded {
				payload, err := c.bt.Payload()
				if err != nil {
					return false, err
				}
				if c.row, err = record.Decode(payload); err != nil {
					return false, err
				}
				c.decoded = true
			}
			// A record may have fewer fields than the table has columns
			// (rows written before ALTER TABLE ADD COLUMN): the rest are NULL.
			switch {
			case op.P2 < len(c.row):
				vm.regs[op.P3] = c.row[op.P2]
			case op.P4 != nil:
				if err, ok := op.P4.(error); ok {
					return false, err
				}
				fallthrough
			default:
				vm.regs[op.P3] = record.Value{}
			}
		case OpRealAffinity:
			if r := &vm.regs[op.P1]; r.Type == record.Integer {
				*r = record.RealValue(float64(r.Int))
			}
		case OpResultRow:
			vm.result = vm.regs[op.P1 : op.P1+op.P2]
			return true, nil
		default:
			return false, fmt.Errorf("vdbe: unknown opcode %v at %d", op.Opcode, vm.pc-1)
		}
	}
	return false, errors.New("vdbe: ran past the end of the program")
}

// ExplainColumns are the result columns of EXPLAIN.
var ExplainColumns = []string{"addr", "opcode", "p1", "p2", "p3", "p4", "p5", "comment"}

// Explain returns the rows of EXPLAIN for prog, one per instruction.
func Explain(prog *Program) [][]record.Value {
	rows := make([][]record.Value, len(prog.Ops))
	for i, op := range prog.Ops {
		p4 := record.Value{}
		if n, ok := op.P4.(int); ok {
			p4 = record.TextValue(fmt.Sprint(n))
		}
		comment := record.Value{}
		if op.Comment != "" {
			comment = record.TextValue(op.Comment)
		}
		rows[i] = []record.Value{
			record.IntValue(int64(i)),
			record.TextValue(op.Opcode.String()),
			record.IntValue(int64(op.P1)),
			record.IntValue(int64(op.P2)),
			record.IntValue(int64(op.P3)),
			p4,
			record.IntValue(int64(op.P5)),
			comment,
		}
	}
	return rows
}
