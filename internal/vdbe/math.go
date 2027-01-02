package vdbe

import (
	"math"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// This file is the part of func.c under SQLITE_ENABLE_MATH_FUNCTIONS. sqlite3
// leaves the values to the C library, so their last digit depends on the
// system it runs on. Here it is that of Go.

var mathFuncs = []*Func{
	{Name: "acos", Call: math1Func(acos)},
	{Name: "acosh", Call: math1Func(math.Acosh)},
	{Name: "asin", Call: math1Func(math.Asin)},
	{Name: "asinh", Call: math1Func(math.Asinh)},
	{Name: "atan", Call: math1Func(math.Atan)},
	{Name: "atan2", Call: math2Func(math.Atan2)},
	{Name: "atanh", Call: math1Func(math.Atanh)},
	{Name: "ceil", Call: ceilingFunc(math.Ceil)},
	{Name: "ceiling", Call: ceilingFunc(math.Ceil)},
	{Name: "cos", Call: math1Func(math.Cos)},
	{Name: "cosh", Call: math1Func(cosh)},
	{Name: "degrees", Call: math1Func(func(x float64) float64 { return x * (180 / float64(math.Pi)) })},
	{Name: "exp", Call: math1Func(exp)},
	{Name: "floor", Call: ceilingFunc(math.Floor)},
	{Name: "ln", Call: logFunc(ln)},
	{Name: "log", Call: logFunc(log10)},
	{Name: "log10", Call: logFunc(log10)},
	{Name: "log2", Call: logFunc(log2)},
	{Name: "mod", Call: math2Func(math.Mod)},
	{Name: "pi", Call: func([]record.Value, Collation) (record.Value, error) { return realVal(math.Pi), nil }},
	{Name: "pow", Call: math2Func(pow)},
	{Name: "power", Call: math2Func(pow)},
	{Name: "radians", Call: math1Func(func(x float64) float64 { return x * (float64(math.Pi) / 180) })},
	{Name: "sin", Call: math1Func(math.Sin)},
	{Name: "sinh", Call: math1Func(sinh)},
	{Name: "sqrt", Call: math1Func(math.Sqrt)},
	{Name: "tan", Call: math1Func(math.Tan)},
	{Name: "tanh", Call: math1Func(math.Tanh)},
	{Name: "trunc", Call: ceilingFunc(math.Trunc)},
}

// resultDouble is sqlite3_result_double: NULL for a NaN.
func resultDouble(r float64) (record.Value, error) {
	if math.IsNaN(r) {
		return null, nil
	}
	return realVal(r), nil
}

// math1Func is a function of a number, NULL for anything else.
func math1Func(f func(float64) float64) func([]record.Value, Collation) (record.Value, error) {
	return func(args []record.Value, _ Collation) (record.Value, error) {
		v := valueNumeric(args[0])
		if !isNumber(v) {
			return null, nil
		}
		return resultDouble(f(RealValue(v)))
	}
}

func math2Func(f func(x, y float64) float64) func([]record.Value, Collation) (record.Value, error) {
	return func(args []record.Value, _ Collation) (record.Value, error) {
		x, y := valueNumeric(args[0]), valueNumeric(args[1])
		if !isNumber(x) || !isNumber(y) {
			return null, nil
		}
		return resultDouble(f(RealValue(x), RealValue(y)))
	}
}

// ceilingFunc rounds a number by f. An integer stays one.
func ceilingFunc(f func(float64) float64) func([]record.Value, Collation) (record.Value, error) {
	return func(args []record.Value, _ Collation) (record.Value, error) {
		v := valueNumeric(args[0])
		if v.Type == record.Integer {
			return v, nil
		}
		if v.Type != record.Real {
			return null, nil
		}
		return resultDouble(f(v.Float))
	}
}

// logFunc is a logarithm by f, or log(base, x) for two arguments.
func logFunc(f func(float64) float64) func([]record.Value, Collation) (record.Value, error) {
	return func(args []record.Value, _ Collation) (record.Value, error) {
		v := valueNumeric(args[0])
		x := RealValue(v)
		if !isNumber(v) || x <= 0 {
			return null, nil
		}
		if len(args) == 1 {
			return resultDouble(f(x))
		}
		base := ln(x)
		// sqlite3 looks at the type of the base again, not at that of x.
		if x = RealValue(args[1]); base <= 0 || x <= 0 {
			return null, nil
		}
		return resultDouble(ln(x) / base)
	}
}
