package compile

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/schema"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// Header meta indexes for ReadCookie / SetCookie (BTREE_SCHEMA_VERSION ...).
const (
	metaSchemaVersion = 1
	metaFileFormat    = 2
	metaTextEncoding  = 5
)

// CreateTable compiles a CREATE TABLE or CREATE VIEW the parser has checked:
// the first half is sqlite3StartTable, the second sqlite3EndTable with its
// nested UPDATE of sqlite_schema, coded as the default build of 3.54.1 codes
// it.
func CreateTable(ct *parse.CreateTable, sch *schema.Schema) (*vdbe.Program, error) {
	c := &compiler{okConstFactor: true}
	initAddr := c.emit(vdbe.Op{Opcode: vdbe.OpInit})
	if err := cmp.Or(c.codeCoroutines(ct.Coroutines), c.fnRefusal); err != nil {
		return nil, err
	}
	if ct.Exists {
		return c.objectExists(initAddr, sch), nil
	}
	// sqlite3StartTable: sqlite3BeginWriteOperation(pParse, 1, iDb).
	c.multiWrite = true
	regRowid, regRoot, reg3 := c.newReg(), c.newReg(), c.newReg()
	c.emit(vdbe.Op{Opcode: vdbe.OpReadCookie, P2: reg3, P3: metaFileFormat})
	ifAddr := c.emit(vdbe.Op{Opcode: vdbe.OpIf, P1: reg3})
	c.emit(vdbe.Op{Opcode: vdbe.OpSetCookie, P2: metaFileFormat, P3: 4})
	c.emit(vdbe.Op{Opcode: vdbe.OpSetCookie, P2: metaTextEncoding, P3: 1})
	c.jumpHere(ifAddr)
	kind := "table"
	if ct.View {
		kind = "view"
		c.emit(vdbe.Op{Opcode: vdbe.OpInteger, P2: regRoot})
	} else {
		c.emit(vdbe.Op{Opcode: vdbe.OpCreateBtree, P2: regRoot, P3: 1})
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpOpenWrite, P2: 1, P4: 5})
	c.emit(vdbe.Op{Opcode: vdbe.OpNewRowid, P2: regRowid})
	c.emit(vdbe.Op{Opcode: vdbe.OpBlob, P1: 6, P2: reg3, P4: []byte{6, 0, 0, 0, 0, 0}})
	c.emit(vdbe.Op{Opcode: vdbe.OpInsert, P2: reg3, P3: regRowid, P5: 8})
	c.emit(vdbe.Op{Opcode: vdbe.OpClose})
	// sqlite3CreateIndex for each constraint that takes an index: its tree, and
	// INSERT INTO sqlite_schema VALUES('index', ..., NULL).
	cur := 1
	for i := range ct.Indexes {
		c.createIndexTree(cur, fmt.Sprintf("sqlite_autoindex_%s_%d", ct.Name, i+1), ct.Name, "")
		cur++
	}
	// sqlite3EndTable: UPDATE sqlite_schema SET type=kind, name=...,
	// tbl_name=..., rootpage=#root, sql=... WHERE rowid=#rowid.
	c.emit(vdbe.Op{Opcode: vdbe.OpClose})
	regRec, regKey := c.newReg(), c.newReg()
	c.emit(vdbe.Op{Opcode: vdbe.OpNull, P2: regRec, P3: regKey})
	c.emit(vdbe.Op{Opcode: vdbe.OpNoop, P1: cur + 1, P3: regRec})
	c.emit(vdbe.Op{Opcode: vdbe.OpOpenWrite, P1: cur, P2: 1, P4: 5})
	seek := c.emit(vdbe.Op{Opcode: vdbe.OpSeekRowid, P1: cur, P3: regRowid})
	c.emit(vdbe.Op{Opcode: vdbe.OpRowid, P1: cur, P2: regKey})
	c.jumpHere(seek)
	isNull := c.emit(vdbe.Op{Opcode: vdbe.OpIsNull, P1: regKey})
	base := c.nMem + 1
	c.nMem += 5
	c.emit(vdbe.Op{Opcode: vdbe.OpString8, P2: base, P4: kind})
	c.emit(vdbe.Op{Opcode: vdbe.OpString8, P2: base + 1, P4: ct.Name})
	c.emit(vdbe.Op{Opcode: vdbe.OpString8, P2: base + 2, P4: ct.Name})
	c.emit(vdbe.Op{Opcode: vdbe.OpCopy, P1: regRoot, P2: base + 3})
	c.emit(vdbe.Op{Opcode: vdbe.OpString8, P2: base + 4, P4: ct.SQL})
	c.emit(vdbe.Op{Opcode: vdbe.OpMakeRecord, P1: base, P2: 5, P3: regRec, P4: "BBBDB"})
	c.emit(vdbe.Op{Opcode: vdbe.OpInsert, P1: cur, P2: regRec, P3: regKey})
	c.jumpHere(isNull)
	c.changeSchema(sch, "tbl_name="+quoteSQL(ct.Name)+" AND type!='trigger'")
	c.endWrite(initAddr, sch)
	return c.program(max(cur+1, c.nTab)), nil
}

// objectExists is the program of a CREATE ... IF NOT EXISTS whose name is
// taken: sqlite3CodeVerifySchema and sqlite3ForceNotReadOnly.
func (c *compiler) objectExists(initAddr int, sch *schema.Schema) *vdbe.Program {
	c.emit(vdbe.Op{Opcode: vdbe.OpJournalMode, P2: c.newReg(), P3: -1})
	c.emit(vdbe.Op{Opcode: vdbe.OpHalt})
	c.ops[initAddr].P2 = c.addr()
	c.emit(vdbe.Op{Opcode: vdbe.OpTransaction, P3: int(sch.Cookie), P4: 0, P5: 1})
	c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: initAddr + 1})
	return c.program(1)
}

// changeSchema is sqlite3ChangeCookie and sqlite3VdbeAddParseSchemaOp.
func (c *compiler) changeSchema(sch *schema.Schema, where string) {
	c.emit(vdbe.Op{Opcode: vdbe.OpSetCookie, P2: metaSchemaVersion, P3: int(sch.Cookie + 1)})
	c.emit(vdbe.Op{Opcode: vdbe.OpParseSchema, P4: where})
}

// endWrite ends a program that writes with the code sqlite3FinishCoding adds.
func (c *compiler) endWrite(initAddr int, sch *schema.Schema) {
	c.emit(vdbe.Op{Opcode: vdbe.OpHalt})
	c.ops[initAddr].P2 = c.addr()
	c.emit(vdbe.Op{Opcode: vdbe.OpTransaction, P2: 1, P3: int(sch.Cookie), P4: 0, P5: 1})
	c.okConstFactor = false
	for _, k := range c.consts {
		c.code(k.e, k.reg)
	}
	c.emit(vdbe.Op{Opcode: vdbe.OpGoto, P2: initAddr + 1})
}

func quoteSQL(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// program finishes the compiled program: labels resolved.
func (c *compiler) program(nCursors int) *vdbe.Program {
	for i := range c.ops {
		if p2 := c.ops[i].P2; p2 < 0 && isJump(c.ops[i].Opcode) {
			c.ops[i].P2 = c.labels[-p2-1]
		}
	}
	prog := &vdbe.Program{Ops: c.ops, NumRegs: c.nMem, NumCursors: nCursors, ReadOnly: true}
	prog.UsesStmtJournal = c.multiWrite && vdbe.MayAbort(c.ops)
	for i := range c.ops {
		switch c.ops[i].Opcode {
		case vdbe.OpJournalMode: // resolveP2Values
			prog.Reader, prog.ReadOnly = true, false
		case vdbe.OpAutoCommit, vdbe.OpSavepoint:
			prog.Reader = true
		case vdbe.OpTransaction:
			prog.Reader = true
			if c.ops[i].P2 != 0 {
				prog.ReadOnly = false
			}
			if c.ops[i].P5 == 0 {
				break // of BEGIN
			}
			// The comment sqlite3FinishCoding gives it (build.c 219).
			j := 0
			if prog.UsesStmtJournal {
				j = 1
			}
			c.ops[i].Comment = fmt.Sprintf("usesStmtJournal=%d", j)
		}
	}
	return prog
}
