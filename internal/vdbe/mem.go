package vdbe

import (
	"bytes"
	"math"
	"strconv"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/fp"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// This file holds the value semantics of the VM: conversions between types,
// arithmetic and comparison. Each function names the sqlite3 routine whose
// behavior it reproduces (vdbe.c, vdbemem.c, util.c).

// Affinity is a type affinity, encoded as in sqlite3 (SQLITE_AFF_*) so that
// it can be stored in P5 of comparison opcodes and in P2 of Cast.
type Affinity byte

const (
	AffNone    Affinity = 0x40 // SQLITE_AFF_NONE
	AffBlob    Affinity = 'A'
	AffText    Affinity = 'B'
	AffNumeric Affinity = 'C'
	AffInteger Affinity = 'D'
	AffReal    Affinity = 'E'
	AffFlexnum Affinity = 'F'
)

// Comparison flags in P5 (SQLITE_JUMPIFNULL, SQLITE_NULLEQ, SQLITE_AFF_MASK).
const (
	AffMask    = 0x47
	JumpIfNull = 0x10
	NullEq     = 0x80
	// Permute (OPFLAG_PERMUTE) makes Compare take the fields of the
	// Permutation before it.
	Permute = 0x01
)

var (
	null = record.Value{Type: record.Null}
)

func intVal(i int64) record.Value     { return record.IntValue(i) }
func realVal(f float64) record.Value  { return record.RealValue(f) }
func textVal(b []byte) record.Value   { return record.Value{Type: record.Text, Bytes: b} }
func isNumber(v record.Value) bool    { return v.Type == record.Integer || v.Type == record.Real }
func isStrOrBlob(v record.Value) bool { return v.Type == record.Text || v.Type == record.Blob }

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r'
}

// atoi64 is sqlite3Atoi64 for UTF-8 text. rc is 0 for a well-formed integer,
// 1 for trailing non-space text, 2 for overflow, 3 for 9223372036854775808,
// and -1 for no digits.
func atoi64(z []byte) (int64, int) {
	i := 0
	for i < len(z) && isSpace(z[i]) {
		i++
	}
	neg := false
	if i < len(z) {
		if z[i] == '-' {
			neg = true
			i++
		} else if z[i] == '+' {
			i++
		}
	}
	start := i
	for i < len(z) && z[i] == '0' {
		i++
	}
	var u uint64
	nd := 0
	for i+nd < len(z) && z[i+nd] >= '0' && z[i+nd] <= '9' {
		u = u*10 + uint64(z[i+nd]-'0')
		nd++
	}
	var v int64
	switch {
	case u > math.MaxInt64:
		if neg {
			v = math.MinInt64
		} else {
			v = math.MaxInt64
		}
	case neg:
		v = -int64(u)
	default:
		v = int64(u)
	}
	rc := 0
	if nd == 0 && start == i {
		rc = -1
	} else if i+nd < len(z) {
		for _, c := range z[i+nd:] {
			if !isSpace(c) {
				rc = 1
				break
			}
		}
	}
	if nd < 19 {
		return v, rc
	}
	cmp := 1
	if nd == 19 {
		cmp = bytes.Compare(z[i:i+19], []byte("9223372036854775808"))
	}
	if cmp < 0 {
		return v, rc
	}
	if neg {
		v = math.MinInt64
	} else {
		v = math.MaxInt64
	}
	if cmp > 0 {
		return v, 2
	}
	if neg {
		return v, rc
	}
	return v, 3
}

// atof is sqlite3MemRealValueRC: sqlite3AtoF on the text up to its first NUL.
// rc > 0 means the whole text is a number; rc's low bits are fp's state bits
// (HasPoint means not an integer).
func atof(z []byte) (float64, int) {
	if i := bytes.IndexByte(z, 0); i >= 0 {
		z = z[:i]
	}
	r, state, ok := fp.AtoF(z)
	if ok {
		return r, state
	}
	if state == 0 {
		return r, 0
	}
	return r, -16 | state // negative, but keeping the state bits
}

// realToI64 is sqlite3RealToI64.
func realToI64(r float64) int64 {
	if r < -9223372036854774784.0 {
		return math.MinInt64
	}
	if r > 9223372036854774784.0 {
		return math.MaxInt64
	}
	if math.IsNaN(r) {
		return 0
	}
	return int64(r)
}

// realSameAsInt is sqlite3RealSameAsInt.
func realSameAsInt(r float64, i int64) bool {
	return r == 0 || (math.Float64bits(r) == math.Float64bits(float64(i)) &&
		i >= -2251799813685248 && i < 2251799813685248)
}

// IntValue is sqlite3VdbeIntValue.
func IntValue(v record.Value) int64 {
	switch v.Type {
	case record.Integer:
		return v.Int
	case record.Real:
		return realToI64(v.Float)
	case record.Text, record.Blob:
		i, _ := atoi64(v.Bytes)
		return i
	}
	return 0
}

// RealValue is sqlite3VdbeRealValue.
func RealValue(v record.Value) float64 {
	switch v.Type {
	case record.Real:
		return v.Float
	case record.Integer:
		return float64(v.Int)
	case record.Text, record.Blob:
		r, _ := atof(v.Bytes)
		return r
	}
	return 0
}

// boolValue is sqlite3VdbeBooleanValue: 1 or 0, or ifNull for NULL.
func boolValue(v record.Value, ifNull int) int {
	switch v.Type {
	case record.Integer:
		return b2i(v.Int != 0)
	case record.Null:
		return ifNull
	}
	return b2i(RealValue(v) != 0)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Stringify is sqlite3VdbeMemStringify for a number: integers in decimal,
// reals as printf "%!.17g".
func Stringify(v record.Value) []byte {
	if v.Type == record.Integer {
		return strconv.AppendInt(nil, v.Int, 10)
	}
	return []byte(fp.Format(v.Float))
}

// integerAffinity is sqlite3VdbeIntegerAffinity: a real that is exactly an
// integer (and not at the int64 limits) becomes that integer.
func integerAffinity(v record.Value) record.Value {
	ix := realToI64(v.Float)
	if v.Float == float64(ix) && ix > math.MinInt64 && ix < math.MaxInt64 {
		return intVal(ix)
	}
	return v
}

// applyNumericAffinity is the vdbe.c function of that name: text that is a
// well-formed number becomes INTEGER or REAL; other text is unchanged.
func applyNumericAffinity(v record.Value, tryForInt bool) record.Value {
	r, rc := atof(v.Bytes)
	if rc <= 0 {
		return v
	}
	if rc&fp.HasPoint == 0 {
		// alsoAnInt
		if ix := realToI64(r); realSameAsInt(r, ix) {
			return intVal(ix)
		}
		if i, rc := atoi64(v.Bytes); rc == 0 {
			return intVal(i)
		}
	}
	out := realVal(r)
	if tryForInt {
		out = integerAffinity(out)
	}
	return out
}

// ApplyAffinity is applyAffinity in vdbe.c.
func ApplyAffinity(v record.Value, aff Affinity) record.Value {
	switch {
	case aff >= AffNumeric:
		switch v.Type {
		case record.Text:
			return applyNumericAffinity(v, true)
		case record.Real:
			if aff <= AffReal {
				return integerAffinity(v)
			}
		}
	case aff == AffText:
		if isNumber(v) {
			return textVal(Stringify(v))
		}
	}
	return v
}

// numericType is numericType / computeNumericType in vdbe.c: the operand of
// arithmetic as an INTEGER or REAL, reading text and blobs by their prefix.
func numericType(v record.Value) record.Value {
	if v.Type != record.Text && v.Type != record.Blob {
		return v
	}
	r, rc := atof(v.Bytes)
	if rc <= 0 {
		if rc&fp.HasPoint == 0 {
			if ix, rc2 := atoi64(v.Bytes); rc2 <= 1 {
				return intVal(ix)
			}
		}
		return realVal(r)
	}
	if rc&fp.HasPoint == 0 {
		if ix, rc2 := atoi64(v.Bytes); rc2 == 0 {
			return intVal(ix)
		}
	}
	return realVal(r)
}

// Numerify is sqlite3VdbeMemNumerify (CAST AS NUMERIC).
func Numerify(v record.Value) record.Value {
	if v.Type != record.Text && v.Type != record.Blob {
		return v
	}
	r, rc := atof(v.Bytes)
	if rc&fp.HasPoint == 0 {
		if ix, rc2 := atoi64(v.Bytes); rc2 < 2 {
			return intVal(ix)
		}
	}
	if ix := realToI64(r); realSameAsInt(r, ix) {
		return intVal(ix)
	}
	return realVal(r)
}

// Cast is sqlite3VdbeMemCast.
func Cast(v record.Value, aff Affinity) record.Value {
	if v.Type == record.Null {
		return v
	}
	switch aff {
	case AffBlob:
		if v.Type == record.Blob {
			return v
		}
		if isNumber(v) {
			return record.BlobValue(Stringify(v))
		}
		return record.BlobValue(v.Bytes)
	case AffNumeric:
		return Numerify(v)
	case AffInteger:
		return intVal(IntValue(v))
	case AffReal:
		return realVal(RealValue(v))
	}
	if isNumber(v) {
		return textVal(Stringify(v))
	}
	return textVal(v.Bytes)
}

// arith is OP_Add, OP_Subtract, OP_Multiply, OP_Divide and OP_Remainder:
// the result is in2 OP in1 (P2 OP P1).
func arith(op Opcode, in1, in2 record.Value) record.Value {
	if in1.Type == record.Integer && in2.Type == record.Integer {
		if v, ok := intMath(op, in1.Int, in2.Int); ok {
			return v
		}
		return fpMath(op, in1, in2)
	}
	if in1.Type == record.Null || in2.Type == record.Null {
		return null
	}
	a, b := numericType(in1), numericType(in2)
	if a.Type == record.Integer && b.Type == record.Integer {
		if v, ok := intMath(op, a.Int, b.Int); ok {
			return v
		}
	}
	// fp_math reads the operands again with sqlite3VdbeRealValue /
	// sqlite3VdbeIntValue, not the values numericType computed: '-0' is
	// -0.0 here, and the % operands are integer prefixes ('1e3' is 1).
	return fpMath(op, in1, in2)
}

// intMath returns ok == false when the result overflows and must be
// computed in floating point.
func intMath(op Opcode, iA, iB int64) (record.Value, bool) {
	switch op {
	case OpAdd:
		return addInt(iB, iA)
	case OpSubtract:
		// sqlite3SubInt64
		if iA == math.MinInt64 {
			if iB >= 0 {
				return null, false
			}
			return intVal(iB - iA), true
		}
		return addInt(iB, -iA)
	case OpMultiply:
		if iA == 0 || iB == 0 {
			return intVal(0), true
		}
		r := iA * iB
		if r/iA != iB || (iA == -1 && iB == math.MinInt64) || (iB == -1 && iA == math.MinInt64) {
			return null, false
		}
		return intVal(r), true
	case OpDivide:
		if iA == 0 {
			return null, true
		}
		if iA == -1 && iB == math.MinInt64 {
			return null, false
		}
		return intVal(iB / iA), true
	default: // OpRemainder
		if iA == 0 {
			return null, true
		}
		if iA == -1 {
			iA = 1
		}
		return intVal(iB % iA), true
	}
}

// addInt is sqlite3AddInt64.
func addInt(a, b int64) (record.Value, bool) {
	r := a + b
	if (a >= 0) == (b >= 0) && (r >= 0) != (a >= 0) {
		return null, false
	}
	return intVal(r), true
}

func fpMath(op Opcode, in1, in2 record.Value) record.Value {
	rA, rB := RealValue(in1), RealValue(in2)
	switch op {
	case OpAdd:
		rB += rA
	case OpSubtract:
		rB -= rA
	case OpMultiply:
		rB *= rA
	case OpDivide:
		if rA == 0 {
			return null
		}
		rB /= rA
	default:
		iA, iB := IntValue(in1), IntValue(in2)
		if iA == 0 {
			return null
		}
		if iA == -1 {
			iA = 1
		}
		rB = float64(iB % iA)
	}
	if math.IsNaN(rB) {
		return null
	}
	return realVal(rB)
}

// bitOp is OP_BitAnd, OP_BitOr, OP_ShiftLeft and OP_ShiftRight: in2 OP in1.
func bitOp(op Opcode, in1, in2 record.Value) record.Value {
	if in1.Type == record.Null || in2.Type == record.Null {
		return null
	}
	iA := IntValue(in2)
	iB := IntValue(in1)
	switch {
	case op == OpBitAnd:
		iA &= iB
	case op == OpBitOr:
		iA |= iB
	case iB != 0:
		if iB < 0 {
			if op == OpShiftLeft {
				op = OpShiftRight
			} else {
				op = OpShiftLeft
			}
			if iB > -64 {
				iB = -iB
			} else {
				iB = 64
			}
		}
		if iB >= 64 {
			if iA >= 0 || op == OpShiftLeft {
				iA = 0
			} else {
				iA = -1
			}
		} else if op == OpShiftLeft {
			iA = int64(uint64(iA) << uint(iB))
		} else {
			iA >>= uint(iB) // arithmetic shift sign-extends, as sqlite3 does by hand
		}
	}
	return intVal(iA)
}

// concat returns in1 || in2 as text (OP_Concat computes P2 || P1).
func concat(in1, in2 record.Value) (record.Value, error) {
	if in1.Type == record.Null || in2.Type == record.Null {
		return null, nil
	}
	text := func(v record.Value) []byte {
		if isNumber(v) {
			return Stringify(v)
		}
		return v.Bytes
	}
	a, b := text(in1), text(in2)
	if len(a)+len(b) > lengthLimit {
		return null, errTooBig
	}
	out := make([]byte, 0, len(a)+len(b))
	out = append(append(out, a...), b...)
	return textVal(out), nil
}

// Collation compares two strings, like sqlite3's xCmp.
type Collation func(a, b []byte) int

// Built-in collating sequences.
var (
	Binary Collation = bytes.Compare
	NoCase Collation = func(a, b []byte) int {
		n := min(len(a), len(b))
		for i := range n {
			x, y := lower(a[i]), lower(b[i])
			if x != y {
				return int(x) - int(y)
			}
		}
		return len(a) - len(b)
	}
	RTrim Collation = func(a, b []byte) int {
		return bytes.Compare(bytes.TrimRight(a, " "), bytes.TrimRight(b, " "))
	}
)

func lower(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// intFloatCompare is sqlite3IntFloatCompare.
func intFloatCompare(i int64, r float64) int {
	if math.IsNaN(r) {
		return 1
	}
	if r < -9223372036854775808.0 {
		return 1
	}
	if r >= 9223372036854775808.0 {
		return -1
	}
	y := int64(r)
	if i < y {
		return -1
	}
	if i > y {
		return 1
	}
	if float64(i) < r {
		return -1
	}
	return b2i(float64(i) > r)
}

// Compare is sqlite3MemCompare: NULL < numbers < text < blob, text by
// coll (or as blobs when coll is nil).
func Compare(a, b record.Value, coll Collation) int {
	if a.Type == record.Null || b.Type == record.Null {
		return b2i(b.Type == record.Null) - b2i(a.Type == record.Null)
	}
	if isNumber(a) || isNumber(b) {
		switch {
		case a.Type == record.Integer && b.Type == record.Integer:
			return cmp64(a.Int, b.Int)
		case a.Type == record.Real && b.Type == record.Real:
			if a.Float < b.Float {
				return -1
			}
			return b2i(a.Float > b.Float)
		case a.Type == record.Integer:
			if b.Type == record.Real {
				return intFloatCompare(a.Int, b.Float)
			}
			return -1
		case a.Type == record.Real:
			if b.Type == record.Integer {
				return -intFloatCompare(b.Int, a.Float)
			}
			return -1
		}
		return 1
	}
	if a.Type == record.Text || b.Type == record.Text {
		if a.Type != record.Text {
			return 1
		}
		if b.Type != record.Text {
			return -1
		}
		if coll != nil {
			return coll(a.Bytes, b.Bytes)
		}
	}
	return bytes.Compare(a.Bytes, b.Bytes)
}

func cmp64(a, b int64) int {
	if a < b {
		return -1
	}
	return b2i(a > b)
}

// clearedNull is a NULL with sqlite3's MEM_Cleared flag (OP_Null with a
// P1), kept in the otherwise unused Int field of a NULL. Writing any other
// value to the register drops it; in a record or a result row it is a
// plain NULL.
var clearedNull = record.Value{Type: record.Null, Int: 1}

func isCleared(v record.Value) bool { return v.Type == record.Null && v.Int == 1 }

// compareOp is the comparison of OP_Eq .. OP_Ge between in3 (left, P3) and
// in1 (right, P1), with the affinity in p5 applied to copies first. null
// reports that a NULL operand made the result unknown (without NULLEQ).
func compareOp(in1, in3 record.Value, p5 uint16, coll Collation) (res int, null bool) {
	if in1.Type == record.Integer && in3.Type == record.Integer {
		return cmp64(in3.Int, in1.Int), false
	}
	if in1.Type == record.Null || in3.Type == record.Null {
		if p5&NullEq != 0 {
			if in1.Type == record.Null && in3.Type == record.Null && !isCleared(in3) {
				return 0, false
			}
			if in3.Type == record.Null {
				return -1, false
			}
			return 1, false
		}
		return 0, true
	}
	aff := Affinity(p5 & AffMask)
	switch {
	case aff >= AffNumeric:
		if in1.Type == record.Text || in3.Type == record.Text {
			if in1.Type == record.Text {
				in1 = applyNumericAffinity(in1, false)
			}
			if in3.Type == record.Text {
				in3 = applyNumericAffinity(in3, false)
			}
		}
	case aff == AffText:
		if in1.Type == record.Text || in3.Type == record.Text {
			if isNumber(in1) {
				in1 = textVal(Stringify(in1))
			}
			if isNumber(in3) {
				in3 = textVal(Stringify(in3))
			}
		}
	}
	return Compare(in3, in1, coll), false
}
