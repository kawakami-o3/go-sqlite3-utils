package vdbe

import "math"

// This file computes powers and logarithms with twice the digits of a double
// and then rounds them, which gives what the C libraries give but for a few
// values. math.Pow and its like are off by more than the last digit for some:
// math.Pow(0.9999999, 1e5) has 12 right digits.

// dd is the sum of two doubles, of which lo is below the last digit of hi.
type dd struct{ hi, lo float64 }

var (
	ln2  = dd{0.6931471805599453, 2.3190468138462996e-17}
	ln10 = dd{2.302585092994046, -2.1707562233822494e-16}
)

func twoSum(a, b float64) dd {
	s := a + b
	t := s - a
	return dd{s, (a - (s - t)) + (b - t)}
}

func (a dd) add(b dd) dd {
	s := twoSum(a.hi, b.hi)
	return twoSum(s.hi, s.lo+a.lo+b.lo)
}

func (a dd) mul(b dd) dd {
	p := float64(a.hi * b.hi) // rounded, where the compiler would use an FMA
	e := math.FMA(a.hi, b.hi, -p)
	return twoSum(p, e+(a.hi*b.lo+a.lo*b.hi))
}

func (a dd) div(b dd) dd {
	q := a.hi / b.hi
	r := a.add(b.mul(dd{hi: -q}))
	return twoSum(q, r.hi/b.hi)
}

// logDD is the natural logarithm of x, which is above 0 and finite.
func logDD(x float64) dd {
	m, e := math.Frexp(x)
	if m < math.Sqrt2/2 {
		m *= 2
		e--
	}
	// log(m) is 2 atanh(s), and |s| < 0.172.
	s := dd{hi: m - 1}.div(twoSum(m, 1))
	z := s.mul(s)
	var sum dd
	for k := 16; k >= 0; k-- {
		sum = sum.mul(z).add(dd{hi: 1}.div(dd{hi: float64(2*k + 1)}))
	}
	return s.mul(sum).mul(dd{hi: 2}).add(ln2.mul(dd{hi: float64(e)}))
}

// expDD is e to the power x.
func expDD(x dd) float64 {
	switch {
	case x.hi > 1000:
		return math.Inf(1)
	case x.hi < -1000:
		return 0
	}
	n := math.Round(x.hi / ln2.hi)
	r := x.add(ln2.mul(dd{hi: -n}))
	sum := dd{hi: 1}
	for k := 20; k >= 1; k-- {
		sum = sum.mul(r).div(dd{hi: float64(k)}).add(dd{hi: 1})
	}
	return math.Ldexp(sum.hi, int(n))
}

func exp(x float64) float64 {
	if math.IsNaN(x) {
		return x
	}
	return expDD(dd{hi: x})
}

// logFuncOf returns the logarithm to the base whose natural logarithm is b.
func logFuncOf(b dd) func(float64) float64 {
	return func(x float64) float64 {
		if math.IsInf(x, 1) {
			return x
		}
		return logDD(x).div(b).hi
	}
}

var ln, log2, log10 = logFuncOf(dd{hi: 1}), logFuncOf(ln2), logFuncOf(ln10)

func pow(x, y float64) float64 {
	special := math.Pow(x, y)
	if x == 0 || math.IsInf(x, 0) || math.IsInf(y, 0) || math.IsNaN(special) {
		return special
	}
	l := logDD(math.Abs(x))
	r := exp(l.hi * y)
	if math.Abs(l.hi*y) < 1000 {
		r = expDD(l.mul(dd{hi: y}))
	}
	if x < 0 && math.Mod(y, 2) != 0 {
		return -r
	}
	return r
}

// sinh and cosh are half of e to the power |x| for a large x, where that
// power may be too large although its half is not.
func sinh(x float64) float64 {
	if math.Abs(x) > 21 {
		return math.Copysign(expDD(twoSum(math.Abs(x), -ln2.hi)), x)
	}
	return math.Sinh(x)
}

func cosh(x float64) float64 {
	if math.Abs(x) > 21 {
		return expDD(twoSum(math.Abs(x), -ln2.hi))
	}
	return math.Cosh(x)
}

// asin and acos do not lose the digits of 1-x near 1, as those of math do.
func asin(x float64) float64 { return math.Atan2(x, math.Sqrt((1-x)*(1+x))) }
func acos(x float64) float64 { return 2 * math.Atan2(math.Sqrt(1-x), math.Sqrt(1+x)) }
