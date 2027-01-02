package vdbe

import (
	"bytes"
	"math"
	"slices"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/btree"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// The opcodes on an index of the database file, which OP_OpenRead and
// OP_OpenWrite with a KeyInfo open. Ephemeral indexes, held in memory, are in
// sort.go.

// diskEntry is a record of an index, which may be corrupt: what sqlite3 reads
// past its end is what follows it on the page.
type diskEntry []byte

// at returns up to n bytes from offset i, zeros after the page.
func (e diskEntry) at(i, n uint64) []byte {
	if room := uint64(cap(e)); i+n > room {
		return append(append([]byte(nil), e[:room][min(i, room):]...), make([]byte, n)...)[:n]
	}
	return e[: i+n : i+n][i:]
}

// varint reads the varint at offset i.
func (e diskEntry) varint(i uint64) (uint64, uint64) {
	v, n := record.Varint(e.at(i, 9))
	return v, uint64(n)
}

// maxFastFields is the most fields of an index whose entries
// sqlite3VdbeFindCompare compares by the first field alone when it can.
const maxFastFields = 13

// compareEntry compares the first len(vals) fields of the record e with
// vals: the function sqlite3VdbeFindCompare chooses, with default_rc 0. The
// error is that of a corrupt record.
func compareEntry(e diskEntry, vals []record.Value, ki *KeyInfo) (int, error) {
	if len(ki.Colls) > maxFastFields {
		return compareFrom(e, vals, ki, false)
	}
	less, greater := -1, 1
	if ki.Flags[0] != 0 {
		less, greater = 1, -1
	}
	switch v := vals[0]; {
	case v.Type == record.Integer: // vdbeRecordCompareInt
		t := uint64(e.at(1, 1)[0])
		if t == 0 || t == 7 || t > 9 {
			return compareFrom(e, vals, ki, false)
		}
		n, _ := record.SerialSize(t)
		lhs := record.Field(t, e.at(uint64(e.at(0, 1)[0]&0x3f), uint64(n))).Int
		switch {
		case v.Int > lhs:
			return less, nil
		case v.Int < lhs:
			return greater, nil
		}
	case v.Type == record.Text && ki.Colls[0] == nil: // vdbeRecordCompareString
		t, _ := e.varint(1)
		t = uint64(uint32(t))
		if int32(t) < 12 {
			return less, nil
		}
		if t&1 == 0 {
			return greater, nil
		}
		szHdr, n := uint64(e.at(0, 1)[0]), (t-12)/2
		if szHdr+n > uint64(len(e)) {
			return 0, record.ErrCorrupt
		}
		if rc := bytes.Compare(e[szHdr:szHdr+n], v.Bytes); rc < 0 {
			return less, nil
		} else if rc > 0 {
			return greater, nil
		}
	default:
		return compareFrom(e, vals, ki, false)
	}
	if len(vals) == 1 {
		return 0, nil
	}
	return compareFrom(e, vals, ki, true)
}

// compareFrom is sqlite3VdbeRecordCompareWithSkip: skip is set when the
// first fields are known to be equal.
func compareFrom(e diskEntry, vals []record.Value, ki *KeyInfo, skip bool) (int, error) {
	size := uint64(len(e))
	szHdr, at := e.varint(0)
	i, body := 0, szHdr
	if skip {
		t, n := e.varint(1)
		szHdr = uint64(e.at(0, 1)[0])
		i, at, body = 1, 1+n, szHdr+serialLen(t)
	}
	if body > size {
		return 0, record.ErrCorrupt
	}
	for {
		t, n := e.varint(at)
		if v := vals[i]; v.Type != record.Text && v.Type != record.Blob {
			t = uint64(e.at(at, 1)[0])
			n = uint64(record.VarintLen(t))
		}
		rc, err := compareField(e, body, t, vals[i], ki.Colls[i])
		if err != nil {
			return 0, err
		}
		if rc != 0 {
			if flags := ki.Flags[i]; flags != 0 {
				eitherNull := t == 0 || vals[i].Type == record.Null
				if flags&OrderBigNull == 0 || (flags&OrderDesc != 0) != eitherNull {
					rc = -rc
				}
			}
			return rc, nil
		}
		if i++; i == len(vals) {
			return 0, nil
		}
		if body += serialLen(t); body > size {
			return 0, nil
		}
		if at += n; at >= szHdr {
			return 0, record.ErrCorrupt
		}
	}
}

// serialLen is sqlite3VdbeSerialTypeLen: 0 for the reserved types.
func serialLen(t uint64) uint64 {
	n, err := record.SerialSize(t)
	if err != nil {
		return 0
	}
	return uint64(n)
}

// compareField compares the field of serial type t at offset body of e with
// v. The reserved type 10 compares as a NULL, and 11 as greater than any
// number and less than any text.
func compareField(e diskEntry, body, t uint64, v record.Value, coll Collation) (int, error) {
	switch {
	case t == 10:
		return Compare(record.Value{}, v, coll), nil
	case v.Type == record.Text || v.Type == record.Blob:
		if odd := v.Type == record.Text; t < 12 || t&1 == 0 == odd {
			// Of another type: a BLOB is greater than a text.
			if odd && t >= 12 {
				return 1, nil
			}
			return -1, nil
		}
		n := (t - 12) / 2
		if body+n > uint64(len(e)) {
			return 0, record.ErrCorrupt
		}
		return Compare(record.Field(t, e[body:body+n]), v, coll), nil
	case t > 10:
		return 1, nil
	}
	f := record.Field(t, e.at(body, serialLen(t)))
	if f.Type == record.Real && math.IsNaN(f.Float) {
		f = record.Value{}
	}
	return Compare(f, v, coll), nil
}

// keyCompare returns the comparison of the entries of an index with vals.
func keyCompare(ki *KeyInfo, vals []record.Value) btree.KeyCompare {
	return func(entry []byte) (int, error) { return compareEntry(entry, vals, ki) }
}

func (c *cursor) key(vals []record.Value) btree.KeyCompare { return keyCompare(c.ki, vals) }

// entryCompare returns the comparison of the entries of an index with the
// one given, as btreeMoveto unpacks it.
func entryCompare(ki *KeyInfo) func(entry []byte) btree.KeyCompare {
	return func(entry []byte) btree.KeyCompare {
		vals, err := record.Decode(entry)
		if err != nil || len(vals) == 0 || len(vals) > len(ki.Colls) {
			return func([]byte) (int, error) { return 0, record.ErrCorrupt }
		}
		return keyCompare(ki, vals)
	}
}

// seekIndex is OP_SeekLT, SeekLE, SeekGE and SeekGT on an index: it moves to
// the first entry (the last, for LT and LE) whose first P4 fields compare so
// with the registers from P3, and jumps to P2 if there is none.
func (vm *VM) seekIndex(c *cursor, op *Op) error {
	c.invalidate()
	// default_rc: what an entry with equal fields counts as.
	equal := 1
	if op.Opcode == OpSeekGT || op.Opcode == OpSeekLE {
		equal = -1
	}
	if x := c.index; x != nil { // an automatic index: only OP_SeekGE
		key := vm.regs[op.P3 : op.P3+op.P4.(int)]
		x.b, x.i = x.search(func(vals []record.Value) bool { return recordCompare(vals, key, x.ki, len(key), 0) >= 0 })
		if x.eof() {
			vm.pc = op.P2
		}
		return nil
	}
	eqSeen := false
	cmp := c.key(vm.regs[op.P3 : op.P3+op.P4.(int)])
	res, err := c.bt.IndexMoveto(func(entry []byte) (int, error) {
		rc, err := cmp(entry)
		if rc == 0 && err == nil {
			rc, eqSeen = equal, true
		}
		return rc, err
	})
	if err != nil {
		return err
	}
	if c.seekEq && !eqSeen {
		vm.pc = op.P2
		return nil
	}
	if op.Opcode == OpSeekGE || op.Opcode == OpSeekGT {
		if res < 0 {
			err = c.bt.Next()
		}
	} else if res > 0 {
		err = c.bt.Prev()
	}
	if err != nil {
		return err
	}
	if c.bt.Eof() {
		vm.pc = op.P2
	} else if c.seekEq {
		vm.pc++ // the OP_IdxGT or OP_IdxLT that follows
	}
	return nil
}

// compareIndex is the comparison of OP_IdxLE, IdxGT, IdxLT and IdxGE: that of
// the current entry with the P4 registers from P3, negated for LE and LT, and
// positive when the opcode jumps.
func (vm *VM) compareIndex(op *Op) (int, error) {
	c := vm.cursors[op.P1]
	n := op.P4.(int)
	key := vm.regs[op.P3 : op.P3+n]
	res, corrupt := 0, false
	if c.index != nil {
		res = recordCompare(c.index.cur().vals, key, c.index.ki, n, 0)
	} else {
		size, err := c.bt.PayloadSize()
		if err != nil {
			return 0, err
		}
		if size == 0 || size > math.MaxInt32 {
			return 0, record.ErrCorrupt
		}
		entry, err := c.bt.Entry(size)
		if err != nil {
			return 0, err
		}
		// sqlite3 does not look at errCode here: a corrupt entry has 0.
		res, err = compareFrom(entry, key, c.ki, false)
		corrupt = err != nil
	}
	if res == 0 && !corrupt && (op.Opcode == OpIdxLE || op.Opcode == OpIdxGT) {
		res = -1 // default_rc
	}
	if op.Opcode == OpIdxLE || op.Opcode == OpIdxLT {
		return -res, nil
	}
	return res + 1, nil
}

// finishMoveto is sqlite3VdbeFinishMoveto: the table's cursor seeks the row
// OP_DeferredSeek named. An index without that row is corrupt.
func (c *cursor) finishMoveto() error {
	c.invalidate()
	found, err := c.bt.SeekRowid(c.target)
	if err == nil && !found {
		err = record.ErrCorrupt
	}
	return err
}

// idxInsert is OP_IdxInsert: the record of register P2, whose first P4
// fields are in the registers from P3.
func (vm *VM) idxInsert(op *Op) error {
	c := vm.cursors[op.P1]
	c.invalidate()
	seek := 0
	if op.P5&FlagUseSeek != 0 {
		seek = c.seekResult
	}
	return c.bt.InsertKey(vm.regs[op.P2].Bytes, c.key(vm.regs[op.P3:op.P3+op.P4.(int)]), seek)
}

// stepIndex runs the opcodes that only an index of the file has. ok is
// false for an opcode it does not handle.
func (vm *VM) stepIndex(op *Op) (ok bool, err error) {
	switch op.Opcode {
	case OpNoConflict:
		// Jump when no entry has the P4 registers from P3 as its first
		// fields, or when one of them is NULL, which conflicts with nothing.
		c := vm.cursors[op.P1]
		c.invalidate()
		vals := vm.regs[op.P3 : op.P3+op.P4.(int)]
		if c.seekResult, err = c.bt.IndexMoveto(c.key(vals)); err != nil {
			return true, err
		}
		jump := c.seekResult != 0
		for _, v := range vals {
			jump = jump || v.Type == record.Null
		}
		if jump {
			vm.pc = op.P2
		}
	case OpIdxRowid, OpDeferredSeek:
		c := vm.cursors[op.P1]
		if err := c.moveto(); err != nil {
			return true, err
		}
		if c.nullRow {
			vm.regs[op.P2] = null
			break
		}
		r, err := c.idxRowid()
		if err != nil {
			return true, err
		}
		if op.Opcode == OpIdxRowid {
			vm.regs[op.P2] = intVal(r)
			break
		}
		// The table's cursor P3 seeks the row only when a column of it is
		// read (moveto).
		tab := vm.cursors[op.P3]
		tab.invalidate()
		tab.deferred, tab.target = true, r
		tab.altMap, _ = op.P4.([]int)
		tab.alt = c
	case OpFinishSeek:
		if c := vm.cursors[op.P1]; c.deferred {
			return true, c.finishMoveto()
		}
	case OpIdxGT, OpIdxLT, OpIdxGE, OpIdxLE:
		res, err := vm.compareIndex(op)
		if err != nil {
			return true, err
		}
		if res > 0 {
			vm.pc = op.P2
		}
	case OpSeekHit:
		c := vm.cursors[op.P1]
		c.seekHit = min(max(c.seekHit, op.P2), op.P3)
	case OpIfNoHope:
		// Jump when no entry has the P4 registers from P3 as its first
		// fields, unless one is known to.
		c := vm.cursors[op.P1]
		n := op.P4.(int)
		if c.seekHit >= n {
			break
		}
		c.invalidate()
		if c.seekResult, err = c.bt.IndexMoveto(c.key(vm.regs[op.P3 : op.P3+n])); err != nil {
			return true, err
		}
		if c.seekResult != 0 {
			c.nullRow = true
			vm.pc = op.P2
			break
		}
		c.seekHit = n
	case OpIdxDelete:
		// The entry with the P5 registers from P2 as its first fields. One
		// that is not there means a corrupt index (SQLITE_CORRUPT_INDEX).
		// An entry that is the record in register P3 stays, and P3 becomes
		// NULL. P4 are the fields that are expressions.
		c := vm.cursors[op.P1]
		c.invalidate()
		key := vm.regs[op.P2 : op.P2+int(op.P5)]
		res, err := c.bt.IndexMoveto(c.key(key))
		if err != nil {
			return true, err
		}
		if res != 0 {
			exprs, _ := op.P4.([]int)
			if found, err := c.findKey(key, exprs); err != nil {
				return true, err
			} else if !found {
				return true, record.ErrCorrupt
			}
		}
		c.seekResult = 0
		if op.P3 != 0 {
			if same, err := c.isEntry(vm.regs[op.P3]); err != nil {
				return true, err
			} else if same {
				vm.regs[op.P3] = record.Value{}
				break
			}
		}
		return true, c.bt.Delete(false)
	case OpIntCopy:
		vm.regs[op.P2] = intVal(vm.regs[op.P1].Int)
	default:
		return false, nil
	}
	return true, nil
}

// findKey is sqlite3VdbeFindIndexKey: the value of an expression may not be what it
// was when the entry was made, so it looks for an entry with the same other fields
// as key, first near the cursor and then in all of the index. exprs are the fields
// that are expressions; without any, no other entry will do.
func (c *cursor) findKey(key []record.Value, exprs []int) (bool, error) {
	if len(exprs) == 0 {
		return false, nil
	}
	const near = 10 // BTREE_FDK_RANGE
	steps := 2 * near
	for i := 0; i < near && !c.bt.Eof(); i++ {
		if err := c.bt.Prev(); err != nil {
			return false, err
		}
		if c.bt.Eof() {
			if err := c.bt.First(); err != nil {
				return false, err
			}
			steps = -1
			break
		}
	}
	for !c.bt.Eof() {
		for i := 0; i != steps && !c.bt.Eof(); i++ {
			if same, err := c.matches(key, exprs); same || err != nil {
				return same, err
			}
			if err := c.bt.Next(); err != nil {
				return false, err
			}
		}
		if steps < 0 {
			break
		}
		steps = -1
		if err := c.bt.First(); err != nil {
			return false, err
		}
	}
	return false, nil
}

// matches is vdbeIsMatchingIndexKey: whether the entry the cursor is on has the
// values key but for the fields exprs.
func (c *cursor) matches(key []record.Value, exprs []int) (bool, error) {
	n, err := c.bt.PayloadSize()
	if err != nil {
		return false, err
	}
	entry, err := c.bt.Entry(n)
	if err != nil {
		return false, err
	}
	vals, err := record.Decode(entry)
	if err != nil {
		return false, err
	}
	for i, v := range key {
		if i >= len(vals) {
			return false, record.ErrCorrupt
		}
		if !(i < 64 && slices.Contains(exprs, i)) && Compare(vals[i], v, c.ki.Colls[i]) != 0 {
			return false, nil
		}
	}
	return true, nil
}

// isEntry is vdbeIndexKeyCompare: whether the entry the cursor is on is rec.
func (c *cursor) isEntry(rec record.Value) (bool, error) {
	n, err := c.bt.PayloadSize()
	if err != nil || rec.Type != record.Blob || n != uint64(len(rec.Bytes)) {
		return false, err
	}
	entry, err := c.bt.Entry(n)
	return err == nil && bytes.Equal(entry, rec.Bytes), err
}

// idxRowid is sqlite3VdbeIdxRowid: the rowid is the last field of the
// entry the cursor is on.
func (c *cursor) idxRowid() (int64, error) {
	if c.index != nil {
		vals := c.index.cur().vals
		return vals[len(vals)-1].Int, nil
	}
	n, err := c.bt.PayloadSize()
	if err != nil {
		return 0, err
	}
	entry, err := c.bt.Entry(n)
	if err != nil {
		return 0, err
	}
	szHdr, k := record.Varint(entry)
	if k == 0 || szHdr < 3 || szHdr > n {
		return 0, record.ErrCorrupt
	}
	t, k := record.Varint(entry[szHdr-1:])
	if k == 0 || t < 1 || t > 9 || t == 7 {
		return 0, record.ErrCorrupt
	}
	size, _ := record.SerialSize(t)
	if n < szHdr+uint64(size) {
		return 0, record.ErrCorrupt
	}
	return record.Field(t, entry[n-uint64(size):]).Int, nil
}
