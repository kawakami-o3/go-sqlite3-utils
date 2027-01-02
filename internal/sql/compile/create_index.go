package compile

import (
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// CreateIndex compiles a CREATE INDEX: sqlite3CreateIndex, with
// sqlite3RefillIndex to fill the index.
func CreateIndex(ci *parse.CreateIndex, sch *schema.Schema) (*vdbe.Program, error) {
	t, ix, err := sch.NewIndex(ci)
	if err != nil {
		return nil, err
	}
	coll, sole := soleUnknownCollation(ci)
	c := &compiler{scope: scope{source: source{tab: t}}, okConstFactor: true, nTab: 4}
	initAddr := c.emit(vdbe.Op{Opcode: vdbe.OpInit})
	if ix == nil {
		return c.objectExists(initAddr, sch), nil
	}
	c.multiWrite = true
	root := c.createIndexTree(0, ix.Name, t.Name, ci.SQL)

	// The entry of each row goes to the sorter.
	const iTab, iIdx, iSorter = 1, 2, 3
	ki := c.indexKeyInfo(ix)
	nKey := len(ix.Cols)
	c.emit(vdbe.Op{Opcode: vdbe.OpSorterOpen, P1: iSorter, P3: nKey, P4: ki})
	c.emit(vdbe.Op{Opcode: vdbe.OpOpenRead, P1: iTab, P2: int(t.Root), P4: len(t.Columns)})
	rewind := c.emit(vdbe.Op{Opcode: vdbe.OpRewind, P1: iTab})
	regRecord := c.newReg()
	skip := c.newLabel()
	if ix.Where != nil {
		c.indexWhere(t, ix, iTab, 0, skip)
	}
	base := c.nMem + 1
	c.nMem += nKey + 1
	for i, col := range append(ix.Cols[:nKey:nKey], -1) {
		if col == schema.ExprCol {
			c.indexField(t, ix, i, iTab, 0, base+i)
			continue
		}
		if col == t.RowidAlias {
			col = -1
		}
		op := c.addr()
		c.codeColumn(col, base+i)
		c.ops[op].P1 = iTab
		// Without OP_RealAffinity: the entry has the value as it is stored.
		for i := range c.ops[op+1:] {
			c.ops[op+1+i] = vdbe.Op{Opcode: vdbe.OpNoop}
		}
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: base, P2: nKey + 1, P3: regRecord})
	c.emit(vdbe.Op{Opcode: vdbe.OpSorterInsert, P1: iSorter, P2: regRecord})
	c.resolveLabel(skip)
	c.emit(vdbe.Op{Opcode: vdbe.OpNext, P1: iTab, P2: rewind + 1})
	c.jumpHere(rewind)

	// The sorted entries are appended to the index.
	c.emit(vdbe.Op{Opcode: vdbe.OpOpenWrite, P1: iIdx, P2: root, P4: ki, P5: vdbe.FlagBulk | vdbe.P2IsReg})
	sort := c.emit(vdbe.Op{Opcode: vdbe.OpSorterSort, P1: iSorter})
	top := c.addr()
	if ix.Unique {
		// An entry with the key of the one before it, in regRecord.
		first := c.emit(vdbe.Op{Opcode: vdbe.OpGoto})
		top = c.emit(vdbe.Op{Opcode: vdbe.OpSorterCompare, P1: iSorter, P2: first, P3: regRecord, P4: nKey})
		c.uniqueConstraint(t, ix)
		c.jumpHere(first)
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpSorterData, P1: iSorter, P2: regRecord, P3: iIdx})
	c.emit(vdbe.Op{Opcode: vdbe.OpSeekEnd, P1: iIdx})
	c.emit(vdbe.Op{Opcode: vdbe.OpIdxInsert, P1: iIdx, P2: regRecord, P4: 0, P5: vdbe.FlagUseSeek})
	c.emit(vdbe.Op{Opcode: vdbe.OpSorterNext, P1: iSorter, P2: top})
	c.jumpHere(sort)
	for _, cur := range []int{iTab, iIdx, iSorter} {
		c.emit(vdbe.Op{Opcode: vdbe.OpClose, P1: cur})
	}
	c.changeSchema(sch, "name="+quoteSQL(ix.Name)+" AND type='index'")
	c.emit(vdbe.Op{Opcode: vdbe.OpExpire, P2: 1})
	c.endWrite(initAddr, sch)
	if c.err != nil {
		return c.settle(coll, sole, nil, c.err)
	}
	return c.settle(coll, sole, c.program(c.nTab), c.unsupported)
}

// createIndexTree makes the tree of an index and its row of sqlite_schema,
// with the cursor cur: INSERT INTO sqlite_schema VALUES('index', name, table,
// #root, sql), where sql is "" for the NULL of a constraint. It returns the
// register of the root page.
func (c *compiler) createIndexTree(cur int, name, table, sql string) int {
	root := c.newReg()
	c.emit(vdbe.Op{Opcode: vdbe.OpNoop})
	c.emit(vdbe.Op{Opcode: vdbe.OpCreateBtree, P2: root, P3: 2})
	c.emit(vdbe.Op{Opcode: vdbe.OpOpenWrite, P1: cur, P2: 1, P4: 5})
	rowid := c.newReg()
	base := c.nMem + 1
	c.nMem += 5
	c.emit(vdbe.Op{Opcode: vdbe.OpString8, P2: base, P4: "index"})
	c.emit(vdbe.Op{Opcode: vdbe.OpString8, P2: base + 1, P4: name})
	c.emit(vdbe.Op{Opcode: vdbe.OpString8, P2: base + 2, P4: table})
	c.emit(vdbe.Op{Opcode: vdbe.OpSCopy, P1: root, P2: base + 3})
	if sql == "" {
		c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: base + 4})
	} else {
		c.emit(vdbe.Op{Opcode: vdbe.OpString8, P2: base + 4, P4: sql})
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpNewRowid, P1: cur, P2: rowid})
	rec := c.newReg()
	c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: base, P2: 5, P3: rec, P4: "BBBDB"})
	c.emit(vdbe.Op{Opcode: vdbe.OpInsert, P1: cur, P2: rec, P3: rowid, P5: vdbe.FlagAppend | vdbe.FlagUseSeek})
	return root
}
