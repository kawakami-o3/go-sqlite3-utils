package vdbe

import (
	"math"
	"sort"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// Sort flags of a KeyInfo field (KEYINFO_ORDER_DESC, KEYINFO_ORDER_BIGNULL).
const (
	OrderDesc    = 0x01
	OrderBigNull = 0x02
)

// KeyInfo is the P4 of OP_SorterOpen, of an OP_OpenWrite on an index of the
// file and of an OP_OpenEphemeral that opens an index: how the first NKey
// fields of a record compare. Colls and Flags have an entry for each of them
// (a nil Collation compares as BINARY), and for an index of the file one more
// for the rowid; later fields compare as BINARY, ascending.
type KeyInfo struct {
	NKey  int
	Colls []Collation
	Flags []uint8
}

// recordCompare is sqlite3VdbeRecordCompareWithSkip: the first nField
// fields of a (a record) against b, under ki. A NULL is the smallest value
// unless the field has OrderBigNull; OrderDesc reverses the field. When
// the fields compared are equal it returns defaultRC.
func recordCompare(a, b []record.Value, ki *KeyInfo, nField, defaultRC int) int {
	for i := 0; i < nField; i++ {
		if i >= len(a) || i >= len(b) {
			break
		}
		var coll Collation
		var flags uint8
		if i < ki.NKey {
			coll, flags = ki.Colls[i], ki.Flags[i]
		}
		rc := Compare(a[i], b[i], coll)
		if rc == 0 {
			continue
		}
		if flags != 0 {
			eitherNull := a[i].Type == record.Null || b[i].Type == record.Null
			if flags&OrderBigNull == 0 || (flags&OrderDesc != 0) != eitherNull {
				rc = -rc
			}
		}
		return rc
	}
	return defaultRC
}

// entry is a record held by a sorter or an ephemeral index: its bytes and
// its decoded fields.
type entry struct {
	raw  []byte
	vals []record.Value
}

func newEntry(v record.Value) (entry, error) {
	raw := append([]byte(nil), v.Bytes...)
	vals, err := record.Decode(raw)
	return entry{raw: raw, vals: vals}, err
}

// sorter is the VdbeSorter of OP_SorterOpen. sqlite3 merges sorted runs
// (in memory, or spilled to temporary files that are not the database
// file); its merges take the earlier record of two with equal keys, so the
// order is a stable sort on the key fields.
type sorter struct {
	ki   *KeyInfo
	recs []entry
	idx  int
}

func (s *sorter) sort() {
	sort.SliceStable(s.recs, func(i, j int) bool {
		return recordCompare(s.recs[i].vals, s.recs[j].vals, s.ki, s.ki.NKey, 0) < 0
	})
	s.idx = 0
}

// index is the ephemeral index an OP_OpenEphemeral with a KeyInfo opens
// (the ORDER BY ... LIMIT priority queue, the DISTINCT set): records in
// key order. Like the rowid set of ephemeral.go it lives apart from the
// database file. The records are held in blocks of at most 2*blockSize,
// none empty, so that an insertion or a deletion moves the records of one
// block only.
type index struct {
	*indexData
	// The current record is blocks[b][i]; b is len(blocks) at EOF.
	b, i int
}

// indexData is the content of an index, which an OP_OpenDup cursor
// shares with the cursor it duplicates.
type indexData struct {
	ki     *KeyInfo
	blocks [][]entry
}

func newIndex(ki *KeyInfo) *index { return &index{indexData: &indexData{ki: ki}} }

// blockSize is half the size at which a block is split (a variable for
// the tests).
var blockSize = 256

// search returns the position of the first record for which pred holds,
// or EOF. pred must be monotonic over the records in order.
func (x *index) search(pred func(vals []record.Value) bool) (b, i int) {
	b = sort.Search(len(x.blocks), func(b int) bool {
		blk := x.blocks[b]
		return pred(blk[len(blk)-1].vals)
	})
	if b == len(x.blocks) {
		return b, 0
	}
	i = sort.Search(len(x.blocks[b]), func(i int) bool { return pred(x.blocks[b][i].vals) })
	return b, i
}

// insert is OP_IdxInsert: n fields compared as an index B-tree compares
// them (sqlite3VdbeRecordCompare with default_rc 0), the record taking
// the place of one equal to it. The cursor is left on it.
func (x *index) insert(e entry, n int) {
	if len(x.blocks) == 0 {
		x.blocks = [][]entry{{e}}
		x.b, x.i = 0, 0
		return
	}
	b, i := x.search(func(vals []record.Value) bool {
		return recordCompare(vals, e.vals, x.ki, n, 0) >= 0
	})
	if b < len(x.blocks) && recordCompare(x.blocks[b][i].vals, e.vals, x.ki, n, 0) == 0 {
		// The btree overwrites a record whose key compares equal.
		x.blocks[b][i] = e
		x.b, x.i = b, i
		return
	}
	if b == len(x.blocks) {
		b = len(x.blocks) - 1
		i = len(x.blocks[b])
	}
	blk := append(x.blocks[b], entry{})
	copy(blk[i+1:], blk[i:])
	blk[i] = e
	x.blocks[b] = blk
	if half := blockSize; len(blk) >= 2*half {
		// The first half is capped so that growing it copies it instead of
		// writing over the second.
		x.blocks = append(x.blocks, nil)
		copy(x.blocks[b+2:], x.blocks[b+1:])
		x.blocks[b], x.blocks[b+1] = blk[:half:half], blk[half:]
		if i >= half {
			b, i = b+1, i-half
		}
	}
	x.b, x.i = b, i
}

// found is OP_Found: whether the index holds a record whose first n
// fields equal key (sqlite3VdbeRecordCompare, default_rc 0).
func (x *index) found(key []record.Value, n int) bool {
	b, i := x.search(func(vals []record.Value) bool {
		return recordCompare(vals, key, x.ki, n, 0) >= 0
	})
	return b < len(x.blocks) && recordCompare(x.blocks[b][i].vals, key, x.ki, n, 0) == 0
}

func (x *index) eof() bool { return x.b >= len(x.blocks) }

// cur is the current record; the cursor must not be at EOF.
func (x *index) cur() entry { return x.blocks[x.b][x.i] }

// first moves to the first record (OP_Rewind), or EOF when there is none.
func (x *index) first() { x.b, x.i = 0, 0 }

// next moves to the record after the current one (OP_Next), or EOF.
func (x *index) next() {
	if x.eof() {
		return
	}
	if x.i++; x.i >= len(x.blocks[x.b]) {
		x.b, x.i = x.b+1, 0
	}
}

// prev moves to the record before the current one (OP_Prev), or EOF.
func (x *index) prev() {
	if x.eof() {
		return
	}
	switch {
	case x.i > 0:
		x.i--
	case x.b > 0:
		x.b--
		x.i = len(x.blocks[x.b]) - 1
	default:
		x.b, x.i = len(x.blocks), 0
	}
}

// last moves to the last record (OP_Last), or EOF when there is none.
func (x *index) last() {
	if len(x.blocks) == 0 {
		x.b, x.i = 0, 0
		return
	}
	x.b = len(x.blocks) - 1
	x.i = len(x.blocks[x.b]) - 1
}

// del is OP_Delete on the index: the current record goes, and the cursor
// is left on the one after it.
func (x *index) del() {
	blk := x.blocks[x.b]
	if x.i == 0 {
		blk[0] = entry{} // as from a queue
		blk = blk[1:]
	} else {
		blk = append(blk[:x.i], blk[x.i+1:]...)
	}
	if len(blk) == 0 {
		x.blocks = append(x.blocks[:x.b], x.blocks[x.b+1:]...)
		x.i = 0
		return
	}
	x.blocks[x.b] = blk
	if x.i >= len(blk) {
		x.b, x.i = x.b+1, 0
	}
}

// clear is OP_ResetSorter on the index: it is empty, and the cursor at EOF.
func (x *index) clear() {
	x.blocks = nil
	x.b, x.i = 0, 0
}

// decodeRow caches the fields of the row under c for OP_Column: the
// current record of an index, the record in the register of a pseudo
// cursor, or the B-tree row. An index at EOF has no row (nullRow): every
// column is NULL.
func (vm *VM) decodeRow(c *cursor) error {
	switch {
	case c.index != nil:
		c.row = nil
		if !c.index.eof() {
			c.row = c.index.cur().vals
		}
	case c.eph != nil:
		row := c.eph.rows[c.eph.idx]
		c.row, c.rec = nil, record.NewRow(row, row[0])
	case c.pseudo != 0:
		row, err := record.Decode(vm.regs[c.pseudo].Bytes)
		if err != nil {
			return err
		}
		c.row = row
	default:
		rec, err := c.bt.Record()
		if err != nil {
			return err
		}
		c.row, c.rec = nil, rec
	}
	c.decoded = true
	return nil
}

// stepSort runs the opcodes of ORDER BY and LIMIT: the sorter, the pseudo
// cursor, the ephemeral index, the LIMIT and OFFSET counters, and the
// backward moves of a table cursor. It reports false for other opcodes.
func (vm *VM) stepSort(op *Op) (bool, error) {
	switch op.Opcode {
	case OpSorterOpen:
		vm.setCursor(op.P1, &cursor{sorter: &sorter{ki: op.P4.(*KeyInfo)}})
	case OpSorterInsert:
		e, err := newEntry(vm.regs[op.P2])
		if err != nil {
			return true, err
		}
		s := vm.cursors[op.P1].sorter
		s.recs = append(s.recs, e)
	case OpSorterSort:
		s := vm.cursors[op.P1].sorter
		s.sort()
		if len(s.recs) == 0 {
			vm.pc = op.P2
		}
	case OpSorterData:
		s := vm.cursors[op.P1].sorter
		vm.regs[op.P2] = record.BlobValue(s.recs[s.idx].raw)
		vm.cursors[op.P3].invalidate()
	case OpSorterNext:
		s := vm.cursors[op.P1].sorter
		if s.idx++; s.idx < len(s.recs) {
			vm.pc = op.P2
		}
	case OpSorterCompare:
		// Jump unless the first P4 fields of the current record equal those
		// of the record in P3. A NULL equals nothing.
		s := vm.cursors[op.P1].sorter
		prev, err := record.Decode(vm.regs[op.P3].Bytes)
		if err != nil {
			return true, err
		}
		n, vals := op.P4.(int), s.recs[s.idx].vals
		jump := recordCompare(prev, vals, s.ki, n, 0) != 0
		for _, v := range vals[:n] {
			jump = jump || v.Type == record.Null
		}
		if jump {
			vm.pc = op.P2
		}
	case OpSeekEnd:
		c := vm.cursors[op.P1]
		c.invalidate()
		c.seekResult = -1
		return true, c.bt.SeekEnd()
	case OpOpenPseudo:
		vm.setCursor(op.P1, &cursor{pseudo: op.P2})
	case OpIdxInsert:
		if vm.cursors[op.P1].bt != nil {
			return true, vm.idxInsert(op)
		}
		e, err := newEntry(vm.regs[op.P2])
		if err != nil {
			return true, err
		}
		c := vm.cursors[op.P1]
		c.invalidate()
		c.index.insert(e, op.P4.(int))
	case OpFound, OpNotFound:
		// The P4 registers from P3 as a key: OpFound jumps when the index
		// holds a record equal to it (sqlite3VdbeRecordCompare, default_rc
		// 0), OpNotFound when it does not.
		c := vm.cursors[op.P1]
		n := op.P4.(int)
		key := vm.regs[op.P3 : op.P3+n]
		found := false
		if c.index != nil {
			found = c.index.found(key, n)
		} else {
			c.invalidate()
			res, err := c.bt.IndexMoveto(c.key(key))
			if err != nil {
				return true, err
			}
			found = res == 0
		}
		if found == (op.Opcode == OpFound) {
			vm.pc = op.P2
		}
	case OpLast:
		c := vm.cursors[op.P1]
		c.invalidate()
		empty := false
		if c.index != nil {
			c.index.last()
			empty = c.index.eof()
		} else if c.eph != nil {
			c.eph.last()
			empty = c.eph.eof()
		} else {
			if err := c.bt.Last(); err != nil {
				return true, err
			}
			empty = c.bt.Eof()
			c.nullRow = empty
		}
		if empty && op.P2 > 0 {
			vm.pc = op.P2
		}
	case OpPrev:
		c := vm.cursors[op.P1]
		c.invalidate()
		if c.index != nil {
			if c.index.prev(); !c.index.eof() {
				vm.pc = op.P2
			}
			break
		}
		if c.eph != nil {
			if c.eph.prev(); !c.eph.eof() {
				vm.pc = op.P2
			}
			break
		}
		if err := c.bt.Prev(); err != nil {
			return true, err
		}
		if c.nullRow = c.bt.Eof(); !c.nullRow {
			vm.pc = op.P2
		}
	case OpSeekLT, OpSeekLE:
		c := vm.cursors[op.P1]
		if c.ki != nil {
			return true, vm.seekIndex(c, op)
		}
		c.invalidate()
		key, orEqual, how := seekKeyBack(vm.regs[op.P3], op.Opcode == OpSeekLE)
		var err error
		switch how {
		case seekJump:
			vm.pc = op.P2
			return true, nil
		case seekLast:
			err = c.bt.Last()
		default:
			if orEqual {
				err = c.bt.SeekLE(key)
			} else {
				err = c.bt.SeekLT(key)
			}
		}
		if err != nil {
			return true, err
		}
		if c.bt.Eof() {
			vm.pc = op.P2
		}
	case OpSequence:
		c := vm.cursors[op.P1]
		vm.regs[op.P2] = intVal(c.seq)
		c.seq++
	case OpSequenceTest:
		c := vm.cursors[op.P1]
		if c.seq == 0 {
			vm.pc = op.P2
		}
		c.seq++
	case OpResetSorter:
		// The sequence number goes on: it tells the first row of all.
		c := vm.cursors[op.P1]
		if c.sorter != nil {
			c.sorter.recs = nil
			break
		}
		c.invalidate()
		c.index.clear()
	case OpIfNotZero:
		if r := &vm.regs[op.P1]; r.Int != 0 {
			if r.Int > 0 {
				r.Int--
			}
			vm.pc = op.P2
		}
	case OpOffsetLimit:
		// P2 = LIMIT + max(OFFSET, 0), or -1 (no limit) when LIMIT is not
		// positive or the sum overflows.
		x, off := vm.regs[op.P1].Int, max(vm.regs[op.P3].Int, 0)
		if x <= 0 || x > math.MaxInt64-off {
			x = -1
		} else {
			x += off
		}
		vm.regs[op.P2] = intVal(x)
	case OpIfPos:
		if r := &vm.regs[op.P1]; r.Int > 0 {
			r.Int -= int64(op.P3)
			vm.pc = op.P2
		}
	case OpDecrJumpZero:
		r := &vm.regs[op.P1]
		if r.Int > math.MinInt64 {
			r.Int--
		}
		if r.Int == 0 {
			vm.pc = op.P2
		}
	case OpAddImm:
		vm.regs[op.P1] = intVal(IntValue(vm.regs[op.P1]) + int64(op.P2))
	case OpMove:
		for i := 0; i < op.P3; i++ {
			vm.regs[op.P2+i] = vm.regs[op.P1+i]
			vm.regs[op.P1+i] = null
		}
	default:
		return false, nil
	}
	return true, nil
}

// How OP_SeekLT / OP_SeekLE goes on after converting its key.
const (
	seekKeyOK = iota
	seekJump  // no row can match: jump to P2
	seekLast  // every row matches (a key above all integers): the last row
)

// seekKeyBack converts the key of OP_SeekLT (orEqual false) or OP_SeekLE
// as OP_SeekGE's body does for a table: numeric affinity for text; NULL
// matches nothing; a value that stays non-numeric (text, blob) is larger
// than every rowid; a real moves to the integer next to it, turning < into
// <= or <= into < so that the same rows match.
func seekKeyBack(v record.Value, orEqual bool) (key int64, le bool, how int) {
	if v.Type == record.Text {
		v = applyNumericAffinity(v, false)
	}
	key = IntValue(v)
	switch v.Type {
	case record.Integer:
		return key, orEqual, seekKeyOK
	case record.Real:
		c := intFloatCompare(key, v.Float)
		if c > 0 && orEqual {
			orEqual = false
		} else if c < 0 && !orEqual {
			orEqual = true
		}
		return key, orEqual, seekKeyOK
	case record.Null:
		return 0, false, seekJump
	}
	return 0, false, seekLast
}
