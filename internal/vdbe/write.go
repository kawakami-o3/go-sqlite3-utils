package vdbe

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/btree"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// Halt P5 values for constraint errors (P5_ConstraintNotNull ...).
const (
	ConstraintNotNull = 1
	ConstraintUnique  = 2
)

// Error codes in P1 of Halt and HaltIfNull.
const (
	ErrConstraint        = 19
	ErrConstraintNotNull = 1299
	ErrConstraintPK      = 1555
	ErrConstraintUnique  = 2067
)

// Flags of OpenRead / OpenWrite P5 (OPFLAG_BULKCSR, OPFLAG_SEEKEQ,
// OPFLAG_P2ISREG).
const (
	FlagBulk   = 0x01 // entries are only appended, in order
	FlagSeekEq = 0x02 // each seek is for equal entries only
	P2IsReg    = 0x10
)

// Flags of Delete and Insert P2 / P5 (OPFLAG_NCHANGE, OPFLAG_SAVEPOSITION,
// OPFLAG_ISUPDATE).
const (
	FlagNChange      = 0x01
	FlagSavePosition = 0x02
	FlagIsUpdate     = 0x04 // OPFLAG_ISUPDATE, for the update hook
	FlagAppend       = 0x08 // OPFLAG_APPEND
	FlagUseSeek      = 0x10 // OPFLAG_USESEEKRESULT
	FlagLastRowid    = 0x20 // OPFLAG_LASTROWID
)

// ErrSchema is SQLITE_SCHEMA: the schema changed since the program was
// compiled. The statement is compiled again and rerun.
var ErrSchema = errors.New("database schema has changed")

// haltError is the error of OP_Halt / OP_HaltIfNull with a non-zero P1,
// worded as sqlite3VdbeHalt words it.
func haltError(op *Op) error {
	msg, _ := op.P4.(string)
	if op.P5 != 0 {
		kind := [...]string{"NOT NULL", "UNIQUE", "CHECK", "FOREIGN KEY"}[op.P5-1]
		if msg != "" {
			return fmt.Errorf("%s constraint failed: %s", kind, msg)
		}
		return fmt.Errorf("%s constraint failed", kind)
	}
	if msg == "" {
		return errors.New("constraint failed")
	}
	return errors.New(msg)
}

// errMismatch is SQLITE_MISMATCH.
var errMismatch = errors.New("datatype mismatch")

// header returns the meta value at index i of the database header
// (sqlite3BtreeGetMeta): offset 36 + 4*i of page 1.
func (vm *VM) meta(i int) (uint32, error) {
	if vm.pager.PageCount() == 0 {
		return 0, nil
	}
	h, err := vm.pager.Page(1)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint32(h[36+4*i:]), nil
}

// openCursor is OP_OpenRead and OP_OpenWrite.
func (vm *VM) openCursor(op *Op) error {
	root := op.P2
	if op.P5&P2IsReg != 0 {
		root = int(vm.regs[op.P2].Int)
	}
	vm.setCursor(op.P1, nil)
	if ki, ok := op.P4.(*KeyInfo); ok {
		vm.cursors[op.P1] = &cursor{bt: btree.OpenIndex(vm.pager, uint32(root), vm.db.Peers, entryCompare(ki)),
			root: root, ki: ki, nullRow: true, seekEq: op.P5&FlagSeekEq != 0}
		vm.cursors[op.P1].bt.Bulk = op.P5&FlagBulk != 0
	} else {
		vm.cursors[op.P1] = &cursor{bt: btree.OpenTable(vm.pager, uint32(root), vm.db.Peers), root: root, nullRow: true}
	}
	if op.Opcode == OpOpenWrite {
		// minWriteFileFormat: the schema format as the cursor opens.
		f, err := vm.meta(2)
		if err != nil {
			return err
		}
		if f == 0 {
			f = 1
		}
		if f < 4 {
			vm.format4 = false
		}
	}
	return nil
}

// makeRecord is OP_MakeRecord. The registers of the values change to the
// affinities too, which OP_FilterAdd counts on.
func (vm *VM) makeRecord(op *Op) error {
	vals := make([]record.Value, op.P2)
	aff, _ := op.P4.(string)
	size := 0
	for i := range vals {
		v := vm.regs[op.P1+i]
		if i < len(aff) {
			v = ApplyAffinity(v, Affinity(aff[i]))
			// MEM_IntReal: an integer in a REAL column is stored as an
			// integer, unless it needs 8 bytes.
			if Affinity(aff[i]) == AffReal && v.Type == record.Integer {
				vm.regs[op.P1+i] = realVal(float64(v.Int))
				if _, n := record.SerialType(v, false); n == 8 {
					v = vm.regs[op.P1+i]
				}
			} else {
				vm.regs[op.P1+i] = v
			}
		}
		vals[i] = v
		size += len(v.Bytes)
	}
	if size > lengthLimit {
		return errTooBig
	}
	row := record.Encode(vals, vm.format4)
	if len(row) > lengthLimit {
		return errTooBig
	}
	vm.regs[op.P3] = record.BlobValue(row)
	return nil
}

// stepWrite runs the opcodes of writing statements. ok is false for an
// opcode it does not handle.
func (vm *VM) stepWrite(op *Op) (ok bool, err error) {
	switch op.Opcode {
	case OpOpenWrite:
		return true, vm.openCursor(op)
	case OpNewRowid:
		// sqlite3BtreeLast, then the rowid of the last row.
		c := vm.cursors[op.P1]
		if c.eph != nil {
			vm.regs[op.P2] = intVal(c.eph.newRowid())
			break
		}
		c.invalidate()
		if err := c.bt.Last(); err != nil {
			return true, err
		}
		var last int64
		if !c.bt.Eof() {
			r, err := c.bt.Rowid()
			if err != nil {
				return true, err
			}
			last = r
		}
		if last == math.MaxInt64 {
			return true, errors.New("unsupported: a new rowid when the largest is 9223372036854775807")
		}
		vm.regs[op.P2] = intVal(last + 1)
	case OpInsert:
		c := vm.cursors[op.P1]
		if c.eph != nil {
			c.eph.insert(vm.regs[op.P3].Int, vm.regs[op.P2].Bytes)
			break
		}
		c.invalidate()
		if op.P5&FlagNChange != 0 {
			vm.h.nChange++
		}
		if op.P5&FlagLastRowid != 0 {
			vm.db.lastRowid = vm.regs[op.P3].Int
		}
		fl := btree.InsertFlags{Append: op.P5&FlagAppend != 0, SavePosition: op.P5&FlagSavePosition != 0}
		if op.P5&FlagUseSeek != 0 {
			fl.SeekResult = c.seekResult
		}
		return true, c.bt.Insert(vm.regs[op.P3].Int, vm.regs[op.P2].Bytes, fl)
	case OpMakeRecord:
		return true, vm.makeRecord(op)
	case OpSoftNull:
		vm.regs[op.P1] = null
	case OpMustBeInt:
		v := vm.regs[op.P1]
		if v.Type != record.Integer {
			v = ApplyAffinity(v, AffNumeric)
			if v.Type != record.Integer {
				if op.P2 == 0 {
					return true, errMismatch
				}
				vm.pc = op.P2
				break
			}
			vm.regs[op.P1] = v
		}
	case OpHaltIfNull:
		if vm.regs[op.P3].Type == record.Null {
			return true, haltError(op)
		}
	case OpNotExists:
		c := vm.cursors[op.P1]
		c.invalidate()
		found, err := c.bt.SeekRowid(vm.regs[op.P3].Int)
		if err != nil {
			return true, err
		}
		c.seekResult = 0
		if !found {
			c.seekResult = 1
			vm.pc = op.P2
		}
	case OpInitCoroutine:
		vm.regs[op.P1] = intVal(int64(op.P3 - 1))
		if op.P2 != 0 {
			vm.pc = op.P2
		}
	case OpYield:
		dest := int(vm.regs[op.P1].Int)
		vm.regs[op.P1] = intVal(int64(vm.pc - 1))
		vm.pc = dest + 1
	case OpEndCoroutine:
		caller := &vm.prog.Ops[vm.regs[op.P1].Int]
		// Another OP_Yield ends here again.
		vm.regs[op.P1] = intVal(int64(vm.pc - 2))
		vm.pc = caller.P2
	case OpReadCookie:
		v, err := vm.meta(op.P3)
		if err != nil {
			return true, err
		}
		vm.regs[op.P2] = intVal(int64(v))
	case OpSetCookie:
		h, err := vm.pager.Writable(1)
		if err != nil {
			return true, err
		}
		binary.BigEndian.PutUint32(h[36+4*op.P2:], uint32(op.P3))
		if op.P2 == 1 { // BTREE_SCHEMA_VERSION
			vm.db.schemaChanged = true
		}
	case OpCreateBtree:
		root, err := btree.CreateTree(vm.pager, op.P3 == 2)
		if err != nil {
			return true, err
		}
		vm.regs[op.P2] = intVal(int64(root))
	case OpClose:
		vm.setCursor(op.P1, nil)
	case OpParseSchema:
		if err := vm.db.ParseSchema(); err != nil {
			vm.db.resetSchema()
			return true, err
		}
	case OpJournalMode:
		vm.regs[op.P2] = textVal([]byte("delete"))
	case OpDelete:
		// OP_Delete (102328): the row under the cursor; with
		// OPFLAG_SAVEPOSITION the next Next goes to the row after it.
		c := vm.cursors[op.P1]
		c.invalidate()
		c.seekResult = 0
		if c.index != nil {
			c.index.del()
			break
		}
		if c.eph != nil {
			c.eph.deleteFirst()
			break
		}
		if op.P2&FlagNChange != 0 {
			vm.h.nChange++
		}
		return true, c.bt.Delete(op.P5&FlagSavePosition != 0)
	case OpClear:
		// OP_Clear (103423). P3 > 0 would count the rows deleted in a
		// register too.
		n, err := btree.ClearTable(vm.pager, uint32(op.P1), vm.db.Peers)
		if op.P3 != 0 {
			vm.h.nChange += n
		}
		return true, err
	case OpOpenEphemeral, OpOpenAutoindex:
		// OP_OpenEphemeral: an index when P4 is a KeyInfo, else a rowid
		// table.
		if ki, ok := op.P4.(*KeyInfo); ok {
			vm.setCursor(op.P1, &cursor{index: newIndex(ki)})
			break
		}
		vm.setCursor(op.P1, &cursor{eph: &ephemeral{ephemeralData: &ephemeralData{}}})
	case OpOpenDup:
		// OP_OpenDup: a second cursor on the ephemeral table or index of P2,
		// on no row until it moves.
		orig := vm.cursors[op.P2]
		if orig.eph != nil {
			vm.setCursor(op.P1, &cursor{eph: &ephemeral{ephemeralData: orig.eph.ephemeralData}, nullRow: true})
			break
		}
		vm.setCursor(op.P1, &cursor{index: &index{indexData: orig.index.indexData}, nullRow: true})
	case OpRowData:
		// OP_RowData, for the rows of an ephemeral table.
		e := vm.cursors[op.P1].eph
		vm.regs[op.P2] = record.BlobValue(e.rows[e.idx])
	case OpNoop, OpExplain, OpExpire, OpClrSubtype:
		// Expire: the schema cookie has changed, so the other statements
		// are compiled again when they next start. ClrSubtype: no value has a
		// subtype.
	default:
		return false, nil
	}
	return true, nil
}
