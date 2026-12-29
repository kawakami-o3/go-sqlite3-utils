// Package vdbe is the virtual machine that runs compiled SQL.
//
// Opcode names and the meaning of P1..P5 follow SQLite.
// See https://www.sqlite.org/opcode.html.
package vdbe

import (
	"errors"
	"fmt"
	"strings"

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
	OpInteger
	OpInt64
	OpReal
	OpString8
	OpBlob
	OpNull
	OpAdd
	OpSubtract
	OpMultiply
	OpDivide
	OpRemainder
	OpConcat
	OpBitAnd
	OpBitOr
	OpShiftLeft
	OpShiftRight
	OpBitNot
	OpNot
	OpAnd
	OpOr
	OpEq
	OpNe
	OpLt
	OpLe
	OpGt
	OpGe
	OpZeroOrNull
	OpIsNull
	OpNotNull
	OpIsTrue
	OpIf
	OpIfNot
	OpCast
	OpFunction
	OpSeekRowid
	OpSeekGE
	OpSeekGT
	OpOnce
	OpCopy
	OpSCopy
	OpAffinity
	OpOpenWrite
	OpNewRowid
	OpInsert
	OpMakeRecord
	OpSoftNull
	OpMustBeInt
	OpHaltIfNull
	OpNotExists
	OpInitCoroutine
	OpYield
	OpEndCoroutine
	OpReadCookie
	OpSetCookie
	OpCreateBtree
	OpClose
	OpParseSchema
	OpJournalMode
	OpNoop
	OpDelete
	OpClear
	OpOpenEphemeral
	OpSorterOpen
	OpSorterInsert
	OpSorterSort
	OpSorterData
	OpSorterNext
	OpOpenPseudo
	OpIdxInsert
	OpIdxLE
	OpFound
	OpNotFound
	OpNullRow
	OpBeginSubrtn
	OpReturn
	OpLast
	OpPrev
	OpSort
	OpSequence
	OpIfNotZero
	OpOffsetLimit
	OpIfPos
	OpDecrJumpZero
	OpAddImm
	OpMove
	OpSeekLT
	OpSeekLE
	OpGosub
	OpRowSetTest
	OpOpenDup
	OpAggStep
	OpAggFinal
	OpCollSeq
	OpCount
	OpCompare
	OpJump
)

var opNames = [...]string{
	OpInit:          "Init",
	OpGoto:          "Goto",
	OpHalt:          "Halt",
	OpTransaction:   "Transaction",
	OpOpenRead:      "OpenRead",
	OpRewind:        "Rewind",
	OpNext:          "Next",
	OpRowid:         "Rowid",
	OpColumn:        "Column",
	OpRealAffinity:  "RealAffinity",
	OpResultRow:     "ResultRow",
	OpInteger:       "Integer",
	OpInt64:         "Int64",
	OpReal:          "Real",
	OpString8:       "String8",
	OpBlob:          "Blob",
	OpNull:          "Null",
	OpAdd:           "Add",
	OpSubtract:      "Subtract",
	OpMultiply:      "Multiply",
	OpDivide:        "Divide",
	OpRemainder:     "Remainder",
	OpConcat:        "Concat",
	OpBitAnd:        "BitAnd",
	OpBitOr:         "BitOr",
	OpShiftLeft:     "ShiftLeft",
	OpShiftRight:    "ShiftRight",
	OpBitNot:        "BitNot",
	OpNot:           "Not",
	OpAnd:           "And",
	OpOr:            "Or",
	OpEq:            "Eq",
	OpNe:            "Ne",
	OpLt:            "Lt",
	OpLe:            "Le",
	OpGt:            "Gt",
	OpGe:            "Ge",
	OpZeroOrNull:    "ZeroOrNull",
	OpIsNull:        "IsNull",
	OpNotNull:       "NotNull",
	OpIsTrue:        "IsTrue",
	OpIf:            "If",
	OpIfNot:         "IfNot",
	OpCast:          "Cast",
	OpFunction:      "Function",
	OpSeekRowid:     "SeekRowid",
	OpSeekGE:        "SeekGE",
	OpSeekGT:        "SeekGT",
	OpOnce:          "Once",
	OpCopy:          "Copy",
	OpSCopy:         "SCopy",
	OpAffinity:      "Affinity",
	OpOpenWrite:     "OpenWrite",
	OpNewRowid:      "NewRowid",
	OpInsert:        "Insert",
	OpMakeRecord:    "MakeRecord",
	OpSoftNull:      "SoftNull",
	OpMustBeInt:     "MustBeInt",
	OpHaltIfNull:    "HaltIfNull",
	OpNotExists:     "NotExists",
	OpInitCoroutine: "InitCoroutine",
	OpYield:         "Yield",
	OpEndCoroutine:  "EndCoroutine",
	OpReadCookie:    "ReadCookie",
	OpSetCookie:     "SetCookie",
	OpCreateBtree:   "CreateBtree",
	OpClose:         "Close",
	OpParseSchema:   "ParseSchema",
	OpJournalMode:   "JournalMode",
	OpNoop:          "Noop",
	OpDelete:        "Delete",
	OpClear:         "Clear",
	OpOpenEphemeral: "OpenEphemeral",
	OpSorterOpen:    "SorterOpen",
	OpSorterInsert:  "SorterInsert",
	OpSorterSort:    "SorterSort",
	OpSorterData:    "SorterData",
	OpSorterNext:    "SorterNext",
	OpOpenPseudo:    "OpenPseudo",
	OpIdxInsert:     "IdxInsert",
	OpIdxLE:         "IdxLE",
	OpFound:         "Found",
	OpNotFound:      "NotFound",
	OpNullRow:       "NullRow",
	OpBeginSubrtn:   "BeginSubrtn",
	OpReturn:        "Return",
	OpLast:          "Last",
	OpPrev:          "Prev",
	OpSort:          "Sort",
	OpSequence:      "Sequence",
	OpIfNotZero:     "IfNotZero",
	OpOffsetLimit:   "OffsetLimit",
	OpIfPos:         "IfPos",
	OpDecrJumpZero:  "DecrJumpZero",
	OpAddImm:        "AddImm",
	OpMove:          "Move",
	OpSeekLT:        "SeekLT",
	OpSeekLE:        "SeekLE",
	OpGosub:         "Gosub",
	OpRowSetTest:    "RowSetTest",
	OpOpenDup:       "OpenDup",
	OpAggStep:       "AggStep",
	OpAggFinal:      "AggFinal",
	OpCollSeq:       "CollSeq",
	OpCount:         "Count",
	OpCompare:       "Compare",
	OpJump:          "Jump",
}

func (o Opcode) String() string {
	if int(o) < len(opNames) {
		return opNames[o]
	}
	return fmt.Sprintf("Opcode(%d)", o)
}

// Op is one instruction. P4 depends on the opcode: an int, an int64 (Int64),
// a float64 (Real), a string (String8), a []byte (Blob), a Collation
// (comparisons, CollSeq), a *Func (Function), an *Aggregate (AggStep,
// AggFinal), a *KeyInfo (sorters, indexes, Compare), or for Column an error to return when
// the record has no field for the column.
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
	// UsesStmtJournal is sqlite3's Vdbe.usesStmtJournal (isMultiWrite &&
	// mayAbort): the statement may fail after changing some rows, so
	// sqlite3 runs it under a statement journal when another statement
	// is reading. Reader and ReadOnly are Vdbe.bIsReader and
	// Vdbe.readOnly as resolveP2Values sets them: a program that opens a
	// transaction counts in db->nVdbeRead while it runs, and one that may
	// write (OP_Transaction with P2, OP_JournalMode) in db->nVdbeWrite.
	UsesStmtJournal bool
	Reader          bool
	ReadOnly        bool
}

// MayAbort reports whether ops can stop with an error partway, by the rule
// of sqlite3VdbeAssertMayAbort, which asserts it equal to Parse.mayAbort:
// a function call, OP_ParseSchema, a Halt or HaltIfNull that aborts with
// an error (P2 OE_Abort), or an OP_MustBeInt that fails (P2 0). Its
// exceptions, where mayAbort is set without any of these (OP_Clear, an
// index OP_CreateBtree, foreign keys, CREATE TABLE AS), do not reach a
// program whose isMultiWrite is set here.
func MayAbort(ops []Op) bool {
	const oeAbort = 2
	for _, op := range ops {
		switch op.Opcode {
		case OpFunction, OpParseSchema:
			return true
		case OpHalt, OpHaltIfNull:
			if op.P1 != 0 && op.P2 == oeAbort {
				return true
			}
		case OpMustBeInt:
			if op.P2 == 0 {
				return true
			}
		}
	}
	return false
}

// cursor is an open B-tree cursor with the decoded record of its row cached.
type cursor struct {
	bt     *btree.Cursor
	eph    *ephemeral // set for OP_OpenEphemeral of a rowid table, in place of bt
	index  *index     // set for OP_OpenEphemeral of an index
	sorter *sorter    // set for OP_SorterOpen
	// pseudo is the register holding the row of an OP_OpenPseudo cursor.
	pseudo int
	seq    int64 // the counter of OP_Sequence
	row    []record.Value
	// rec reads the record of a B-tree row field by field, in place of
	// row.
	rec     *record.Row
	decoded bool
	// nullRow is VdbeCursor.nullRow, for a B-tree cursor that could not
	// seek back to its row after another write moved it
	// (handleMovedCursor): its columns and rowid are NULL until it moves.
	nullRow bool
	// seekResult is VdbeCursor.seekResult: nonzero after OP_NotExists or
	// OP_SeekRowid did not find the row, for OP_Insert with
	// OPFLAG_USESEEKRESULT.
	seekResult int
}

func (c *cursor) invalidate() { c.row, c.rec, c.decoded, c.nullRow = nil, nil, false, false }

// moveto is sqlite3VdbeCursorMoveto for a B-tree cursor whose position a
// write saved (handleMovedCursor): it seeks its row again, and is a null
// row if the row is gone.
func (c *cursor) moveto() error {
	if c.bt == nil || !c.bt.Moved() {
		return nil
	}
	c.invalidate()
	same, err := c.bt.Restore()
	if err != nil {
		return err
	}
	c.nullRow = !same
	return nil
}

// VM runs a Program.
type VM struct {
	prog    *Program
	pager   *pager.Pager
	pc      int
	regs    []record.Value
	cursors []*cursor
	result  []record.Value
	done    bool
	waiting bool            // the last step found the file locked (Waiting)
	once    map[int]bool    // addresses of OP_Once already passed
	rowSets map[int]*rowSet // the RowSet objects of registers (OP_RowSetTest)
	aggs    map[int]any     // the aggregates' states of registers (OP_AggStep)
	compare int             // the result of the last OP_Compare
	// format4 is false once a cursor is opened for writing on a database
	// whose schema format is below 4 (minWriteFileFormat).
	format4 bool

	// ParseSchema, if set, reloads the schema for OP_ParseSchema.
	ParseSchema func() error
	// Others, if set, returns the other statements running on the
	// connection; otherwise there are none.
	Others func() Running
	// Peers, if set, are the cursors of every statement running on the
	// connection (btree.Peers); otherwise the program's own.
	Peers btree.Peers
}

// Running is what sqlite3 knows of the statements running on a connection
// besides one: whether there is any (db->nVdbeActive), one that opened a
// transaction (db->nVdbeRead), and one that may write (db->nVdbeWrite).
type Running struct {
	Any, Reader, Writer bool
}

func (vm *VM) others() Running {
	if vm.Others == nil {
		return Running{}
	}
	return vm.Others()
}

// endsTransaction is whether the transaction ends as the program halts
// (sqlite3VdbeHalt with db->autoCommit): not if another statement may
// write, and a program that opened none leaves it alone.
func (vm *VM) endsTransaction() bool {
	return vm.prog.Reader && !vm.others().Writer
}

// peers is what the program's writes check and save: Peers, or the VM.
func (vm *VM) peers() btree.Peers {
	if vm.Peers != nil {
		return vm.Peers
	}
	return vm
}

// New prepares prog to run against the database behind p.
func New(prog *Program, p *pager.Pager) *VM {
	return &VM{
		prog:    prog,
		pager:   p,
		regs:    make([]record.Value, prog.NumRegs+1),
		cursors: make([]*cursor, prog.NumCursors),
		format4: true,
	}
}

// EachCursor calls f with each open B-tree cursor of the program
// (btree.Peers): the pages they hold count as in use when a write checks
// for a corrupt freelist or overflow chain. A cursor closed (OP_Close) or
// replaced in its slot is gone from vm.cursors, and so from this list.
func (vm *VM) EachCursor(f func(*btree.Cursor)) {
	for _, c := range vm.cursors {
		if c != nil && c.bt != nil {
			f(c.bt)
		}
	}
}

// setCursor puts c in slot i, closing the cursor there
// (sqlite3VdbeFreeCursor in allocateCursor and OP_Close): a B-tree cursor
// gives back the pages it holds.
func (vm *VM) setCursor(i int, c *cursor) {
	if old := vm.cursors[i]; old != nil && old.bt != nil {
		old.bt.Close()
	}
	vm.cursors[i] = c
}

// closeCursors is closeAllCursors, as sqlite3VdbeHalt does before it
// commits or rolls back: in slot order.
func (vm *VM) closeCursors() {
	for i := range vm.cursors {
		vm.setCursor(i, nil)
	}
}

// Row returns the current result row. It is valid until the next Step.
func (vm *VM) Row() []record.Value { return vm.result }

// Step runs until the next result row (true) or the end of the program
// (false). An error ends the program and discards its changes, but for
// ErrSchema while other statements are running: sqlite3 then leaves the
// write transaction it began open, for the statement compiled again. If
// that fails, the transaction ends when a statement next halts.
//
// ErrBusy from the start of a transaction does not end the program: the
// next Step tries again (Waiting).
func (vm *VM) Step() (bool, error) {
	vm.waiting = false
	row, err := vm.step()
	if vm.waiting {
		return false, err
	}
	if err != nil {
		vm.done = true
		vm.closeCursors()
		if !vm.endsTransaction() || errors.Is(err, ErrSchema) && vm.others().Any {
			return row, err
		}
		// Where this package stops and sqlite3 goes on, the file is left
		// as it was; sqlite3's own rollback may leave pages changed.
		abandon := strings.HasPrefix(err.Error(), "unsupported:")
		// sqlite3BtreeRollback with SQLITE_OK saves every cursor, which
		// then seeks its row again in the content rolled back to.
		if vm.pager.InWrite() {
			if serr := btree.SaveAll(vm.peers(), 0, nil); serr != nil && !vm.pager.Failed() {
				err = errors.Join(err, serr)
			}
		}
		if abandon {
			if uerr := vm.pager.Abandon(); uerr != nil {
				err = errors.Join(err, uerr)
			}
		} else {
			// If it fails, the statement's own error is the one to report,
			// and the pager keeps the journal for the next transaction.
			_ = vm.pager.Rollback()
		}
	}
	return row, err
}

// Close ends the program. sqlite3 commits when it halts a statement reset
// partway; only a read can stop partway here, as no write returns rows, so
// that commits at most a transaction another statement left open (Step).
func (vm *VM) Close() {
	vm.closeCursors()
	if !vm.done && vm.pc > 0 && vm.endsTransaction() {
		if vm.waiting || vm.pager.Commit() != nil {
			_ = vm.pager.Rollback()
		}
	}
	vm.waiting = false
	vm.done = true
}

// Reset is sqlite3VdbeReset followed by the start of a new run: a program
// that has not halted is halted first (Close), then the registers, cursors
// (with their ephemeral indexes and sorters) and the rest of the state are
// as New made them.
func (vm *VM) Reset() {
	vm.Close()
	*vm = VM{
		prog:        vm.prog,
		pager:       vm.pager,
		regs:        make([]record.Value, vm.prog.NumRegs+1),
		cursors:     make([]*cursor, vm.prog.NumCursors),
		format4:     true,
		ParseSchema: vm.ParseSchema,
		Others:      vm.Others,
		Peers:       vm.Peers,
	}
}

// Waiting reports whether the last Step found the file locked as it began
// the transaction. The program has not ended then: it counts as running,
// and the next Step goes on from there.
func (vm *VM) Waiting() bool { return vm.waiting }

// wait makes OP_Transaction run again at the next Step if err is ErrBusy.
func (vm *VM) wait(err error) error {
	if errors.Is(err, pager.ErrBusy) {
		vm.waiting = true
		vm.pc--
	}
	return err
}

func (vm *VM) step() (bool, error) {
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
			if op.P1 != 0 {
				return false, haltError(op)
			}
			vm.done = true
			vm.closeCursors()
			if !vm.endsTransaction() {
				return false, nil
			}
			return false, vm.pager.Commit()
		case OpTransaction:
			// sqlite3BtreeBeginTrans: lockBtree takes the shared lock and
			// page 1.
			reading := vm.pager.InRead()
			if err := vm.pager.BeginRead(); err != nil {
				return false, vm.wait(err)
			}
			if op.P2 != 0 {
				others := vm.others()
				if others.Writer {
					// Only an EXPLAIN of a write, or a write waiting for a
					// lock: a write returns no rows, so it never stops
					// partway. sqlite3 would leave this one uncommitted
					// until the other ends, and undo it if that fails.
					return false, errors.New("unsupported: writing while an EXPLAIN of a write, or a write that found the file locked, is running on the connection")
				}
				if err := vm.pager.BeginWrite(); err != nil {
					if !reading && errors.Is(err, pager.ErrBusy) {
						vm.pager.EndRead() // unlockBtreeIfUnused
					}
					return false, vm.wait(err)
				}
				if vm.prog.UsesStmtJournal && others.Reader {
					vm.pager.OpenSavepoint()
				}
			}
			// P5: check the schema cookie against P3, the one the
			// program was compiled with (SQLITE_SCHEMA).
			if op.P5 != 0 {
				cookie, err := vm.pager.SchemaCookie()
				if err != nil {
					return false, err
				}
				if int(cookie) != op.P3 {
					return false, ErrSchema
				}
			}
		case OpOpenRead:
			if err := vm.openCursor(op); err != nil {
				return false, err
			}
		case OpRewind, OpSort:
			c := vm.cursors[op.P1]
			if c.index != nil {
				c.index.first()
				c.invalidate()
				if c.index.eof() {
					vm.pc = op.P2
				}
				break
			}
			if c.eph != nil {
				if c.eph.first(); c.eph.eof() {
					vm.pc = op.P2
				}
				break
			}
			if err := c.bt.First(); err != nil {
				return false, err
			}
			c.invalidate()
			if c.bt.Eof() {
				vm.pc = op.P2
			}
		case OpNext:
			c := vm.cursors[op.P1]
			if c.index != nil {
				c.index.next()
				c.invalidate()
				if !c.index.eof() {
					vm.pc = op.P2
				}
				break
			}
			if c.eph != nil {
				if c.eph.next(); !c.eph.eof() {
					vm.pc = op.P2
				}
				break
			}
			if err := c.bt.Next(); err != nil {
				return false, err
			}
			c.invalidate()
			if !c.bt.Eof() {
				vm.pc = op.P2
			}
		case OpRowid:
			if c := vm.cursors[op.P1]; c.eph != nil {
				vm.regs[op.P2] = record.IntValue(c.eph.rowid())
				break
			}
			c := vm.cursors[op.P1]
			if err := c.moveto(); err != nil {
				return false, err
			}
			if c.nullRow {
				vm.regs[op.P2] = record.Value{}
				break
			}
			r, err := c.bt.Rowid()
			if err != nil {
				return false, err
			}
			vm.regs[op.P2] = record.IntValue(r)
		case OpColumn:
			c := vm.cursors[op.P1]
			if err := c.moveto(); err != nil {
				return false, err
			}
			if c.nullRow {
				vm.regs[op.P3] = record.Value{}
				break
			}
			if !c.decoded {
				if err := vm.decodeRow(c); err != nil {
					return false, err
				}
			}
			// A record may have fewer fields than the table has columns
			// (rows written before ALTER TABLE ADD COLUMN): the rest are NULL.
			var v record.Value
			ok := op.P2 < len(c.row)
			if ok {
				v = c.row[op.P2]
			}
			if c.rec != nil {
				var err error
				if v, ok, err = c.rec.Column(op.P2); err != nil {
					return false, err
				}
			}
			switch {
			case ok:
				vm.regs[op.P3] = v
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
		case OpInteger:
			vm.regs[op.P2] = intVal(int64(op.P1))
		case OpInt64:
			vm.regs[op.P2] = intVal(op.P4.(int64))
		case OpReal:
			vm.regs[op.P2] = realVal(op.P4.(float64))
		case OpString8:
			vm.regs[op.P2] = textVal([]byte(op.P4.(string)))
		case OpBlob:
			vm.regs[op.P2] = record.BlobValue(op.P4.([]byte))
		case OpBeginSubrtn:
			// The start of a subroutine: the return register is NULL when
			// it is entered by falling through (OP_BeginSubrtn is OP_Null).
			vm.regs[op.P2] = null
		case OpReturn:
			// To the instruction after the address in P1 (the Gosub that
			// set it); otherwise, the subroutine was entered by falling
			// through, and so is left.
			if r := vm.regs[op.P1]; r.Type == record.Integer {
				vm.pc = int(r.Int) + 1
			}
		case OpGosub:
			vm.regs[op.P1] = intVal(int64(vm.pc - 1))
			vm.pc = op.P2
		case OpRowSetTest:
			// A register that holds no RowSet gets an empty one (the BLOB
			// marks it, as MEM_Blob does in sqlite3).
			if vm.regs[op.P1].Type != record.Blob || vm.rowSets[op.P1] == nil {
				if vm.rowSets == nil {
					vm.rowSets = map[int]*rowSet{}
				}
				vm.rowSets[op.P1] = &rowSet{set: map[int64]int{}}
				vm.regs[op.P1] = record.BlobValue(nil)
			}
			rs := vm.rowSets[op.P1]
			iSet := op.P4.(int)
			v := IntValue(vm.regs[op.P3])
			if iSet != 0 && rs.test(iSet, v) {
				vm.pc = op.P2
				break
			}
			if iSet >= 0 {
				rs.insert(v)
			}
		case OpNullRow:
			// The cursor is on no row: its columns read as NULL until it
			// moves (OP_NullRow).
			c := vm.cursors[op.P1]
			c.invalidate()
			c.nullRow = true
		case OpNull:
			// A P1 marks the NULLs MEM_Cleared: they then differ from a
			// NULL under SQLITE_NULLEQ (the first row of an ordered
			// DISTINCT).
			v := null
			if op.P1 != 0 {
				v = clearedNull
			}
			for r := op.P2; r <= max(op.P2, op.P3); r++ {
				vm.regs[r] = v
			}
		case OpAdd, OpSubtract, OpMultiply, OpDivide, OpRemainder:
			vm.regs[op.P3] = arith(op.Opcode, vm.regs[op.P1], vm.regs[op.P2])
		case OpConcat:
			vm.regs[op.P3] = concat(vm.regs[op.P2], vm.regs[op.P1])
		case OpBitAnd, OpBitOr, OpShiftLeft, OpShiftRight:
			vm.regs[op.P3] = bitOp(op.Opcode, vm.regs[op.P1], vm.regs[op.P2])
		case OpBitNot:
			if v := vm.regs[op.P1]; v.Type == record.Null {
				vm.regs[op.P2] = null
			} else {
				vm.regs[op.P2] = intVal(^IntValue(v))
			}
		case OpNot:
			if v := vm.regs[op.P1]; v.Type == record.Null {
				vm.regs[op.P2] = null
			} else {
				vm.regs[op.P2] = intVal(int64(1 - boolValue(v, 0)))
			}
		case OpAnd, OpOr:
			v1, v2 := boolValue(vm.regs[op.P1], 2), boolValue(vm.regs[op.P2], 2)
			var r int
			if op.Opcode == OpAnd {
				r = int([]byte{0, 0, 0, 0, 1, 2, 0, 2, 2}[v1*3+v2])
			} else {
				r = int([]byte{0, 1, 2, 1, 1, 1, 2, 1, 2}[v1*3+v2])
			}
			if r == 2 {
				vm.regs[op.P3] = null
			} else {
				vm.regs[op.P3] = intVal(int64(r))
			}
		case OpEq, OpNe, OpLt, OpLe, OpGt, OpGe:
			coll, _ := op.P4.(Collation)
			res, isNull := compareOp(vm.regs[op.P1], vm.regs[op.P3], op.P5, coll)
			if isNull {
				if op.P5&JumpIfNull != 0 {
					vm.pc = op.P2
				}
				break
			}
			var jump bool
			switch op.Opcode {
			case OpEq:
				jump = res == 0
			case OpNe:
				jump = res != 0
			case OpLt:
				jump = res < 0
			case OpLe:
				jump = res <= 0
			case OpGt:
				jump = res > 0
			default:
				jump = res >= 0
			}
			if jump {
				vm.pc = op.P2
			}
		case OpZeroOrNull:
			if vm.regs[op.P1].Type == record.Null || vm.regs[op.P3].Type == record.Null {
				vm.regs[op.P2] = null
			} else {
				vm.regs[op.P2] = intVal(0)
			}
		case OpIsNull:
			if vm.regs[op.P1].Type == record.Null {
				vm.pc = op.P2
			}
		case OpNotNull:
			if vm.regs[op.P1].Type != record.Null {
				vm.pc = op.P2
			}
		case OpIsTrue:
			x, _ := op.P4.(int)
			vm.regs[op.P2] = intVal(int64(boolValue(vm.regs[op.P1], op.P3) ^ x))
		case OpIf:
			if boolValue(vm.regs[op.P1], op.P3) != 0 {
				vm.pc = op.P2
			}
		case OpIfNot:
			if boolValue(vm.regs[op.P1], 1-b2i(op.P3 != 0)) == 0 {
				vm.pc = op.P2
			}
		case OpCast:
			vm.regs[op.P1] = Cast(vm.regs[op.P1], Affinity(op.P2))
		case OpFunction:
			f := op.P4.(*Func)
			v, err := f.Call(vm.regs[op.P2 : op.P2+int(op.P5)])
			if err != nil {
				return false, err
			}
			vm.regs[op.P3] = v
		case OpSeekRowid:
			c := vm.cursors[op.P1]
			c.invalidate()
			key, ok := seekRowidKey(vm.regs[op.P3])
			if !ok {
				vm.pc = op.P2
				break
			}
			found, err := c.bt.SeekRowid(key)
			if err != nil {
				return false, err
			}
			c.seekResult = 0
			if !found {
				c.seekResult = 1
				vm.pc = op.P2
			}
		case OpSeekGE, OpSeekGT:
			c := vm.cursors[op.P1]
			c.invalidate()
			key, gt, ok := seekKey(vm.regs[op.P3], op.Opcode == OpSeekGT)
			if !ok {
				vm.pc = op.P2
				break
			}
			seek := c.bt.SeekGE
			if gt {
				seek = c.bt.SeekGT
			}
			if err := seek(key); err != nil {
				return false, err
			}
			if c.bt.Eof() {
				vm.pc = op.P2
			}
		case OpOnce:
			if vm.once == nil {
				vm.once = map[int]bool{}
			}
			if addr := vm.pc - 1; vm.once[addr] {
				vm.pc = op.P2
			} else {
				vm.once[addr] = true
			}
		case OpCopy:
			for i := 0; i <= op.P3; i++ {
				vm.regs[op.P2+i] = copyValue(vm.regs[op.P1+i])
			}
		case OpSCopy:
			vm.regs[op.P2] = vm.regs[op.P1]
		case OpAffinity:
			aff := op.P4.(string)
			for i := 0; i < op.P2; i++ {
				vm.regs[op.P1+i] = ApplyAffinity(vm.regs[op.P1+i], Affinity(aff[i]))
			}
		case OpResultRow:
			vm.result = vm.regs[op.P1 : op.P1+op.P2]
			return true, nil
		default:
			if ok, err := vm.stepSort(op); ok {
				if err != nil {
					return false, err
				}
				break
			}
			if ok, err := vm.stepAggregate(op); ok {
				if err != nil {
					return false, err
				}
				break
			}
			if ok, err := vm.stepWrite(op); ok {
				if err != nil {
					return false, err
				}
				break
			}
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

// copyValue returns v with its own copy of any bytes (OP_Copy makes a deep
// copy, unlike OP_SCopy).
func copyValue(v record.Value) record.Value {
	if v.Bytes != nil {
		v.Bytes = append([]byte(nil), v.Bytes...)
	}
	return v
}

// Func is a built-in SQL function called by OP_Function.
type Func struct {
	Name string
	Call func(args []record.Value) (record.Value, error)
}

// seekRowidKey is the key conversion of OP_SeekRowid: ok is false when the
// value cannot be a rowid, so no row matches.
func seekRowidKey(v record.Value) (int64, bool) {
	switch v.Type {
	case record.Integer:
		return v.Int, true
	case record.Text:
		v = applyNumericAffinity(v, true)
	}
	switch v.Type {
	case record.Integer:
		return v.Int, true
	case record.Real:
		if v.Float < -9223372036854775808.0 || v.Float > 9223372036854774784.0 {
			return 0, false
		}
		if ix := realToI64(v.Float); float64(ix) == v.Float {
			return ix, true
		}
	}
	return 0, false
}

// seekKey is the key conversion of OP_SeekGE / OP_SeekGT on a table: a real
// key is rounded to an integer and the comparison adjusted. ok is false when
// no row can match (NULL or non-numeric text).
func seekKey(v record.Value, gt bool) (key int64, isGT, ok bool) {
	if v.Type == record.Text {
		v = applyNumericAffinity(v, false)
	}
	key = IntValue(v)
	switch v.Type {
	case record.Integer:
		return key, gt, true
	case record.Real:
		c := intFloatCompare(key, v.Float)
		if c > 0 && gt {
			gt = false
		} else if c < 0 && !gt {
			gt = true
		}
		return key, gt, true
	}
	return 0, false, false
}
