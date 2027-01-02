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
	OpPureFunc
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
	OpExplain
	OpDelete
	OpClear
	OpOpenEphemeral
	OpOpenAutoindex
	OpSorterOpen
	OpSorterInsert
	OpSorterSort
	OpSorterData
	OpSorterNext
	OpSorterCompare
	OpSeekEnd
	OpClrSubtype
	OpExpire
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
	OpRowSetAdd
	OpFilterAdd
	OpFilter
	OpRowSetRead
	OpOpenDup
	OpRowData
	OpAggStep
	OpAggFinal
	OpCollSeq
	OpCount
	OpCompare
	OpJump
	OpAutoCommit
	OpSavepoint
	OpNoConflict
	OpIdxRowid
	OpIdxDelete
	OpIntCopy
	OpIdxGT
	OpIdxLT
	OpIdxGE
	OpDeferredSeek
	OpFinishSeek
	OpSeekHit
	OpIfNoHope
	OpSequenceTest
	OpResetSorter
	OpReopenIdx
	OpElseEq
	OpPermutation
	OpIfEmpty
	OpIfNullRow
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
	OpPureFunc:      "PureFunc",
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
	OpExplain:       "Explain",
	OpDelete:        "Delete",
	OpClear:         "Clear",
	OpOpenEphemeral: "OpenEphemeral",
	OpOpenAutoindex: "OpenAutoindex",
	OpSorterOpen:    "SorterOpen",
	OpSorterInsert:  "SorterInsert",
	OpSorterSort:    "SorterSort",
	OpSorterData:    "SorterData",
	OpSorterNext:    "SorterNext",
	OpSorterCompare: "SorterCompare",
	OpSeekEnd:       "SeekEnd",
	OpClrSubtype:    "ClrSubtype",
	OpExpire:        "Expire",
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
	OpRowSetAdd:     "RowSetAdd",
	OpFilterAdd:     "FilterAdd",
	OpFilter:        "Filter",
	OpRowSetRead:    "RowSetRead",
	OpOpenDup:       "OpenDup",
	OpRowData:       "RowData",
	OpAggStep:       "AggStep",
	OpAggFinal:      "AggFinal",
	OpCollSeq:       "CollSeq",
	OpCount:         "Count",
	OpCompare:       "Compare",
	OpJump:          "Jump",
	OpAutoCommit:    "AutoCommit",
	OpSavepoint:     "Savepoint",
	OpNoConflict:    "NoConflict",
	OpIdxRowid:      "IdxRowid",
	OpIdxDelete:     "IdxDelete",
	OpIntCopy:       "IntCopy",
	OpIdxGT:         "IdxGT",
	OpIdxLT:         "IdxLT",
	OpIdxGE:         "IdxGE",
	OpDeferredSeek:  "DeferredSeek",
	OpFinishSeek:    "FinishSeek",
	OpSeekHit:       "SeekHit",
	OpIfNoHope:      "IfNoHope",
	OpSequenceTest:  "SequenceTest",
	OpResetSorter:   "ResetSorter",
	OpReopenIdx:     "ReopenIdx",
	OpElseEq:        "ElseEq",
	OpPermutation:   "Permutation",
	OpIfEmpty:       "IfEmpty",
	OpIfNullRow:     "IfNullRow",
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
	// CountChanges is Vdbe.changeCntOn: changes() is of this statement once
	// it has run.
	CountChanges bool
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
		case OpFunction, OpPureFunc, OpParseSchema:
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

// CopyClrSubtype in P5 of OP_Copy clears the subtype of the copy.
const CopyClrSubtype = 2

// cursor is an open B-tree cursor with the decoded record of its row cached.
type cursor struct {
	bt     *btree.Cursor
	root   int        // the root page of bt
	ki     *KeyInfo   // set with bt for an index
	eph    *ephemeral // set for OP_OpenEphemeral of a table, in place of bt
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
	// nullRow is VdbeCursor.nullRow, for a B-tree cursor that was just opened,
	// went past the last row or could not seek back to its row after another
	// write moved it (handleMovedCursor): its columns and rowid are NULL until
	// it moves.
	nullRow bool
	// seekResult is VdbeCursor.seekResult: nonzero after OP_NotExists or
	// OP_SeekRowid did not find the row, or OP_NoConflict the entry, for
	// OP_Insert and OP_IdxInsert with OPFLAG_USESEEKRESULT.
	seekResult int
	// deferred is VdbeCursor.deferredMoveto: the cursor of a table is to
	// seek the row target when a column of it is read (OP_DeferredSeek).
	// While it has not, a column i with altMap[i] > 0 is read from the field
	// altMap[i]-1 of the index of alt (aAltMap and pAltCursor).
	deferred bool
	target   int64
	altMap   []int
	alt      *cursor
	// seekEq is OPFLAG_SEEKEQ of an index, and seekHit how many of its
	// first columns an entry is known to match (OP_SeekHit).
	seekEq  bool
	seekHit int
}

func (c *cursor) invalidate() {
	c.row, c.rec, c.decoded, c.nullRow, c.deferred = nil, nil, false, false, false
}

// moveto is sqlite3VdbeCursorMoveto for a B-tree cursor with a deferred
// seek, which it makes, or whose position a write saved (handleMovedCursor):
// it seeks its row again, and is a null row if the row is gone or it was on none.
func (c *cursor) moveto() error {
	if c.deferred {
		return c.finishMoveto()
	}
	if c.bt == nil {
		return nil
	}
	if !c.bt.Moved() {
		// A seek that found no row leaves nullRow unset until something is read.
		c.nullRow = c.nullRow || c.bt.Eof()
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
	rowSets map[int]*rowSet // the RowSet objects of registers (OP_RowSetTest, OP_RowSetAdd)
	aggs    map[int]any     // the aggregates' states of registers (OP_AggStep)
	compare int             // iCompare: the result of the last comparison
	// format4 is false once a cursor is opened for writing on a database
	// whose schema format is below 4 (minWriteFileFormat).
	format4 bool
	// now is Vdbe.iCurrentTime: the time 'now' is in this Step, 0 until it is
	// asked for.
	now int64

	db *Conn
	h  halting
	// schemaGen is Conn.SchemaGen when the program was compiled.
	schemaGen int
	// Others, if set, returns the other statements running on the
	// connection; otherwise there are none.
	Others func() Running
}

func (vm *VM) others() Running {
	if vm.Others == nil {
		return Running{}
	}
	return vm.Others()
}

// New prepares prog, just compiled, to run on the connection db.
func New(prog *Program, db *Conn) *VM {
	return &VM{
		db:        db,
		h:         halting{reader: prog.Reader, readOnly: prog.ReadOnly, stmtJournal: prog.UsesStmtJournal, countChanges: prog.CountChanges},
		schemaGen: db.SchemaGen,
		prog:      prog,
		pager:     db.Pager,
		regs:      make([]record.Value, prog.NumRegs+1),
		cursors:   make([]*cursor, prog.NumCursors),
		format4:   true,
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
// (false). An error ends the program, and undoes what sqlite3 undoes: the
// statement's changes, or the whole transaction (Conn.halt).
//
// ErrBusy from the start of a transaction, or from its commit by COMMIT, does
// not end the program: the next Step tries again (Waiting).
func (vm *VM) Step() (bool, error) {
	vm.waiting = false
	row, err := vm.step()
	if err == nil || vm.waiting || vm.done {
		return row, err
	}
	vm.closeCursors()
	vm.done = true
	vm.h.others = vm.others()
	herr, _ := vm.db.halt(&vm.h, err)
	vm.db.found(err)
	return false, herr
}

// Close ends the program. sqlite3 commits when it halts a statement reset
// partway; only a read can stop partway here, as no write returns rows, so
// that commits at most what another statement left open (Conn.halt).
func (vm *VM) Close() {
	vm.closeCursors()
	if !vm.done && vm.pc > 0 {
		var err error
		if vm.waiting {
			err = pager.ErrBusy
		}
		vm.h.others = vm.others()
		_, _ = vm.db.halt(&vm.h, err)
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
	others, gen := vm.Others, vm.schemaGen
	*vm = *New(vm.prog, vm.db)
	vm.Others, vm.schemaGen = others, gen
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
	vm.now = 0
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
			err, _ := vm.haltInside()
			return false, err
		case OpAutoCommit:
			return false, vm.autoCommit(op)
		case OpSavepoint:
			if err := vm.savepoint(op); err != nil || vm.done {
				return false, err
			}
		case OpTransaction:
			// sqlite3BtreeBeginTrans: lockBtree takes the shared lock and
			// page 1. P1 1 is the temp database, which nothing uses yet.
			if op.P1 == 1 {
				break
			}
			if op.P2 != 0 && vm.db.corrupt {
				return false, btree.ErrCorrupt
			}
			reading := vm.pager.InRead()
			if err := vm.pager.BeginRead(); err != nil {
				return false, vm.wait(err)
			}
			if op.P2 != 0 {
				if err := vm.pager.BeginWrite(op.P2 > 1); err != nil {
					if !reading {
						vm.pager.EndRead() // unlockBtreeIfUnused
					}
					return false, vm.wait(err)
				}
				vm.h.wrote = true
				vm.pager.OpenSavepoint(vm.db.nSavepoint())
				if vm.prog.UsesStmtJournal && (vm.db.inTx || vm.others().Reader) {
					if vm.h.iStatement == 0 {
						vm.db.nStatement++
						vm.h.iStatement = vm.db.nSavepoint() + vm.db.nStatement
					}
					vm.pager.OpenSavepoint(vm.h.iStatement)
				}
			}
			// P5: check the schema cookie against P3, and the schema's
			// generation, against those the program was compiled with
			// (SQLITE_SCHEMA).
			if op.P5 != 0 {
				cookie, err := vm.pager.SchemaCookie()
				if err != nil {
					return false, err
				}
				if int(cookie) != op.P3 || vm.db.SchemaGen != vm.schemaGen {
					return false, ErrSchema
				}
			}
		case OpOpenRead:
			if err := vm.openCursor(op); err != nil {
				return false, err
			}
		case OpReopenIdx:
			if c := vm.cursors[op.P1]; c != nil && c.root == op.P2 {
				c.bt.Clear()
				c.seekEq = op.P5&FlagSeekEq != 0
				break
			}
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
				c.invalidate()
				if c.eph.first(); c.eph.eof() {
					vm.pc = op.P2
				}
				break
			}
			if err := c.bt.First(); err != nil {
				return false, err
			}
			c.invalidate()
			if c.nullRow = c.bt.Eof(); c.nullRow {
				vm.pc = op.P2
			}
		case OpIfEmpty:
			// The cursor was just opened: it is on no row yet.
			c := vm.cursors[op.P1]
			if err := c.bt.First(); err != nil {
				return false, err
			}
			c.invalidate()
			if c.nullRow = c.bt.Eof(); c.nullRow {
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
				c.invalidate()
				if c.eph.next(); !c.eph.eof() {
					vm.pc = op.P2
				}
				break
			}
			if err := c.bt.Next(); err != nil {
				return false, err
			}
			c.invalidate()
			if c.nullRow = c.bt.Eof(); !c.nullRow {
				vm.pc = op.P2
			}
		case OpRowid:
			if c := vm.cursors[op.P1]; c.eph != nil {
				vm.regs[op.P2] = record.IntValue(c.eph.rowid())
				break
			}
			c := vm.cursors[op.P1]
			if c.deferred {
				vm.regs[op.P2] = record.IntValue(c.target)
				break
			}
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
			c, col := vm.cursors[op.P1], op.P2
			if c.deferred && col < len(c.altMap) && c.altMap[col] > 0 {
				c, col = c.alt, c.altMap[col]-1
			}
			if err := c.moveto(); err != nil {
				return false, err
			}
			if c.nullRow && c.pseudo == 0 {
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
			ok := col < len(c.row)
			if ok {
				v = c.row[col]
			}
			if c.rec != nil {
				var err error
				if v, ok, err = c.rec.Column(col); err != nil {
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
			// The bounds of a LIKE range are BLOBs on one of its two passes,
			// told by the counter P3.
			if v := []byte(op.P4.(string)); op.P3 > 0 && vm.regs[op.P3].Int == int64(op.P5) {
				vm.regs[op.P2] = record.BlobValue(v)
			} else {
				vm.regs[op.P2] = textVal(v)
			}
		case OpBlob:
			b, ok := op.P4.([]byte)
			if !ok {
				b = make([]byte, op.P1)
			}
			vm.regs[op.P2] = record.BlobValue(b)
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
			rs := vm.rowSet(op.P1)
			iSet := op.P4.(int)
			v := IntValue(vm.regs[op.P3])
			if iSet != 0 && rs.test(iSet, v) {
				vm.pc = op.P2
				break
			}
			if iSet >= 0 {
				rs.insert(v)
			}
		case OpFilterAdd:
			// A Bloom filter: a bit for the hash of the registers.
			b, h := vm.regs[op.P1].Bytes, filterHash(vm.regs[op.P3:op.P3+op.P4.(int)])
			h %= uint64(len(b)) * 8
			b[h/8] |= 1 << (h & 7)
		case OpFilter:
			b, h := vm.regs[op.P1].Bytes, filterHash(vm.regs[op.P3:op.P3+op.P4.(int)])
			h %= uint64(len(b)) * 8
			if b[h/8]&(1<<(h&7)) == 0 {
				vm.pc = op.P2
			}
		case OpRowSetAdd:
			vm.rowSet(op.P1).insert(IntValue(vm.regs[op.P2]))
		case OpRowSetRead:
			v, ok := vm.rowSet(op.P1).next()
			if !ok {
				vm.regs[op.P1] = record.Value{}
				vm.pc = op.P2
				break
			}
			vm.regs[op.P3] = record.IntValue(v)
		case OpNullRow:
			// The cursor is on no row: its columns read as NULL until it
			// moves, and there is no next one. It may not be open yet. With P2,
			// it stands for a co-routine, which is on a row.
			c := vm.cursors[op.P1]
			if c == nil {
				c = &cursor{}
				vm.cursors[op.P1] = c
			}
			c.invalidate()
			c.nullRow = op.P2 == 0
			if c.bt != nil {
				c.bt.Clear()
			} else if c.eph != nil {
				c.eph.end()
			} else if c.index != nil {
				c.index.b, c.index.i = len(c.index.blocks), 0
			}
		case OpIfNullRow:
			if c := vm.cursors[op.P1]; c != nil && c.nullRow {
				vm.regs[op.P3] = null
				vm.pc = op.P2
			}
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
			v, err := concat(vm.regs[op.P2], vm.regs[op.P1])
			if err != nil {
				return false, err
			}
			vm.regs[op.P3] = v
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
				vm.compare = 1
				break
			}
			vm.compare = res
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
		case OpElseEq:
			if vm.compare == 0 {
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
		case OpFunction, OpPureFunc:
			f, args := op.P4.(*Func), vm.regs[op.P2:op.P2+int(op.P5)]
			var v record.Value
			var err error
			if f.VM != nil {
				v, err = f.VM(vm, args)
			} else {
				v, err = f.Call(args, vm.funcColl())
			}
			if err != nil {
				return false, err
			}
			if len(v.Bytes) > lengthLimit {
				return false, errTooBig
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
			if c.ki != nil || c.index != nil {
				if err := vm.seekIndex(c, op); err != nil {
					return false, err
				}
				break
			}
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
				if op.P5&CopyClrSubtype != 0 {
					vm.regs[op.P2+i].Subtype = 0
				}
			}
		case OpClrSubtype:
			vm.regs[op.P1].Subtype = 0
		case OpSCopy:
			vm.regs[op.P2] = vm.regs[op.P1]
		case OpAffinity:
			aff := op.P4.(string)
			for i := 0; i < op.P2; i++ {
				v := ApplyAffinity(vm.regs[op.P1+i], Affinity(aff[i]))
				if Affinity(aff[i]) == AffReal && v.Type == record.Integer {
					v = realVal(float64(v.Int))
				}
				vm.regs[op.P1+i] = v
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
			if ok, err := vm.stepIndex(op); ok {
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
