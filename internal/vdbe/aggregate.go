package vdbe

import (
	"errors"
	"math"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// This file holds the aggregate functions and the opcodes of aggregate
// queries.

// Aggregate is a built-in aggregate function, the P4 of OP_AggStep and
// OP_AggFinal.
type Aggregate struct {
	Name string
	// step adds a row to the state, which is nil before the first one. It
	// returns the new state, and whether the row does not count for the
	// columns that go with a min() or max() (sqlite3SkipAccumulatorLoad).
	step func(state any, args []record.Value, coll Collation) (any, bool)
	// final is the result; the state is nil if step never made one.
	final func(state any) (record.Value, error)
}

var aggregates = map[string]*Aggregate{
	"count":        {step: countStep, final: countFinal},
	"sum":          {step: sumStep, final: sumFinal},
	"total":        {step: sumStep, final: totalFinal},
	"avg":          {step: sumStep, final: avgFinal},
	"min":          {step: minMaxStep(false), final: minMaxFinal},
	"max":          {step: minMaxStep(true), final: minMaxFinal},
	"group_concat": {step: groupConcatStep, final: groupConcatFinal},
	"string_agg":   {step: groupConcatStep, final: groupConcatFinal},
}

func init() {
	for name, f := range aggregates {
		f.Name = name
	}
}

// FindAggregate returns the aggregate function called name, in lower case,
// or nil.
func FindAggregate(name string) *Aggregate { return aggregates[name] }

func countStep(state any, args []record.Value, _ Collation) (any, bool) {
	n, _ := state.(int64)
	if len(args) == 0 || !args[0].IsNull() {
		n++
	}
	return n, false
}

func countFinal(state any) (record.Value, error) {
	n, _ := state.(int64)
	return intVal(n), nil
}

// sumCtx is SumCtx: the state of sum(), total() and avg().
type sumCtx struct {
	rSum, rErr float64 // the sum, and the error of the Kahan-Babuska-Neumaier summation
	iSum       int64
	cnt        int64
	approx     bool // a value was not an integer, or the integer sum overflowed
	ovrfl      bool
}

func (p *sumCtx) add(r float64) {
	s := p.rSum
	t := s + r
	if math.Abs(s) > math.Abs(r) {
		p.rErr += (s - t) + r
	} else {
		p.rErr += (r - t) + s
	}
	p.rSum = t
}

// bigInt is the size from which an integer is added in two parts, as a
// double may not hold it.
const bigInt = 1 << 52

func (p *sumCtx) addInt(i int64) {
	if i <= -bigInt || i >= bigInt {
		sm := i % 16384
		p.add(float64(i - sm))
		p.add(float64(sm))
	} else {
		p.add(float64(i))
	}
}

// toApprox goes from the integer sum to a real one.
func (p *sumCtx) toApprox() {
	p.approx = true
	p.rSum, p.rErr = float64(p.iSum), 0
	if p.iSum <= -bigInt || p.iSum >= bigInt {
		sm := p.iSum % 16384
		p.rSum, p.rErr = float64(p.iSum-sm), float64(sm)
	}
}

func (p *sumCtx) real() float64 {
	if !p.approx {
		return float64(p.iSum)
	}
	if math.IsInf(p.rErr, 0) || math.IsNaN(p.rErr) {
		return p.rSum
	}
	return p.rSum + p.rErr
}

func sumStep(state any, args []record.Value, _ Collation) (any, bool) {
	p, _ := state.(*sumCtx)
	if p == nil {
		p = &sumCtx{}
	}
	v := args[0]
	if v.Type == record.Text {
		v = applyNumericAffinity(v, false) // sqlite3_value_numeric_type
	}
	if v.IsNull() {
		return p, false
	}
	p.cnt++
	switch {
	case v.Type == record.Integer && !p.approx:
		sum, ok := addInt(p.iSum, v.Int)
		if ok {
			p.iSum = sum.Int
			break
		}
		p.ovrfl = true
		p.toApprox()
		p.addInt(v.Int)
	case v.Type == record.Integer:
		p.addInt(v.Int)
	default:
		if !p.approx {
			p.toApprox()
		}
		p.ovrfl = false
		p.add(RealValue(v))
	}
	return p, false
}

// realResult is sqlite3_result_double, where a NaN is NULL.
func realResult(r float64) record.Value {
	if math.IsNaN(r) {
		return null
	}
	return realVal(r)
}

func sumFinal(state any) (record.Value, error) {
	p, _ := state.(*sumCtx)
	switch {
	case p == nil || p.cnt == 0:
		return null, nil
	case !p.approx:
		return intVal(p.iSum), nil
	case p.ovrfl:
		return null, errors.New("integer overflow")
	}
	return realResult(p.real()), nil
}

func avgFinal(state any) (record.Value, error) {
	p, _ := state.(*sumCtx)
	if p == nil || p.cnt == 0 {
		return null, nil
	}
	return realResult(p.real() / float64(p.cnt)), nil
}

func totalFinal(state any) (record.Value, error) {
	p, _ := state.(*sumCtx)
	if p == nil {
		return realVal(0), nil
	}
	return realResult(p.real()), nil
}

// minMaxStep keeps the best value as the state.
func minMaxStep(isMax bool) func(any, []record.Value, Collation) (any, bool) {
	return func(state any, args []record.Value, coll Collation) (any, bool) {
		best, ok := state.(record.Value)
		v := args[0]
		switch {
		case v.IsNull():
			return state, ok
		case !ok:
			return v, false
		}
		if cmp := Compare(best, v, coll); isMax && cmp < 0 || !isMax && cmp > 0 {
			return v, false
		}
		return state, true
	}
}

func minMaxFinal(state any) (record.Value, error) {
	if v, ok := state.(record.Value); ok {
		return v, nil
	}
	return null, nil
}

// concatBytes is the text of a value as sqlite3_value_text and
// sqlite3_value_bytes give it.
func concatBytes(v record.Value) []byte {
	if isNumber(v) {
		return Stringify(v)
	}
	return v.Bytes
}

func groupConcatStep(state any, args []record.Value, _ Collation) (any, bool) {
	if args[0].IsNull() {
		return state, false
	}
	p, _ := state.(*[]byte)
	switch {
	case p == nil:
		p = new([]byte)
	case len(args) == 1:
		*p = append(*p, ',')
	default:
		*p = append(*p, concatBytes(args[1])...)
	}
	*p = append(*p, concatBytes(args[0])...)
	return p, false
}

func groupConcatFinal(state any) (record.Value, error) {
	p, _ := state.(*[]byte)
	if p == nil {
		return null, nil
	}
	return textVal(*p), nil
}

// stepAggregate runs the opcodes of aggregate queries. It reports false for
// other opcodes.
func (vm *VM) stepAggregate(op *Op) (bool, error) {
	switch op.Opcode {
	case OpCollSeq:
		if op.P1 != 0 {
			vm.regs[op.P1] = intVal(0)
		}
	case OpAggStep:
		// The register is NULL until the first step; then a BLOB marks
		// that vm.aggs holds its state.
		var state any
		if vm.regs[op.P3].Type == record.Blob {
			state = vm.aggs[op.P3]
		}
		state, skip := op.P4.(*Aggregate).step(state, vm.regs[op.P2:op.P2+int(op.P5)], vm.funcColl())
		if vm.aggs == nil {
			vm.aggs = map[int]any{}
		}
		vm.aggs[op.P3] = state
		vm.regs[op.P3] = record.BlobValue(nil)
		if prev := &vm.prog.Ops[vm.pc-2]; skip && prev.P1 != 0 {
			vm.regs[prev.P1] = intVal(1)
		}
	case OpAggFinal:
		var state any
		if vm.regs[op.P1].Type == record.Blob {
			state = vm.aggs[op.P1]
			delete(vm.aggs, op.P1)
		}
		v, err := op.P4.(*Aggregate).final(state)
		if err != nil {
			return true, err
		}
		vm.regs[op.P1] = v
	case OpCount:
		n, err := vm.cursors[op.P1].bt.Count()
		if err != nil {
			return true, err
		}
		vm.regs[op.P2] = intVal(n)
	case OpCompare:
		a, b := vm.regs[op.P1:], vm.regs[op.P2:]
		if op.P5&Permute != 0 {
			// The fields to compare are those of the OP_Permutation before.
			cols := vm.prog.Ops[vm.pc-2].P4.([]int)
			pa, pb := make([]record.Value, op.P3), make([]record.Value, op.P3)
			for i, col := range cols {
				pa[i], pb[i] = a[col], b[col]
			}
			a, b = pa, pb
		}
		vm.compare = recordCompare(a[:op.P3], b[:op.P3], op.P4.(*KeyInfo), op.P3, 0)
	case OpPermutation:
	case OpJump:
		switch {
		case vm.compare < 0:
			vm.pc = op.P1
		case vm.compare == 0:
			vm.pc = op.P2
		default:
			vm.pc = op.P3
		}
	default:
		return false, nil
	}
	return true, nil
}

// funcColl is sqlite3GetFuncCollSeq: the collation of the OP_CollSeq before
// the OP_Function or OP_AggStep that runs, or nil if there is none.
func (vm *VM) funcColl() Collation {
	if prev := &vm.prog.Ops[vm.pc-2]; prev.Opcode == OpCollSeq {
		return prev.P4.(Collation)
	}
	return nil
}
