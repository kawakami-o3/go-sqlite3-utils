// Package fp converts between float64 and decimal text the way sqlite3
// 3.54.1 does.
//
// sqlite3 does not use correctly rounded conversions. Text to REAL keeps only
// about 19 significant digits, and REAL to text ("%!.17g") rounds to 17 digits
// and then shortens the result when a shorter form reads back to the same
// value. Go's strconv gives different text for many values (1.0/3 is
// "0.33333333333333332" in sqlite3), so this package does the same arithmetic
// as sqlite3: a 64-bit decimal mantissa multiplied by a 96-bit approximation
// of a power of ten (sqlite3FpDecode, sqlite3Fp2Convert10, sqlite3Fp10Convert2
// and sqlite3AtoF in util.c). The power-of-ten tables are computed with
// math/big from their definition rather than copied.
package fp

import (
	"bytes"
	"math"
	"math/big"
	"math/bits"
	"slices"
)

// Range of decimal exponents handled by the conversions.
const (
	pow10First = -348
	pow10Last  = 347
)

// Power-of-ten tables, as in sqlite3's powerOfTen():
//
//   - base[p] is 10^p for 0 <= p <= 26, shifted so that its top bit is bit 63.
//     These are exact.
//   - scale[g], scaleLo[g] are the top 96 bits of 10^(27*(g-13)), shifted the
//     same way and rounded to nearest. Index 13 holds 10^-1 instead of 10^0,
//     truncated rather than rounded, as sqlite3 does.
var (
	base    [27]uint64
	scale   [26]uint64
	scaleLo [26]uint32
)

func init() {
	ten := big.NewInt(10)
	for p := range base {
		v := new(big.Int).Exp(ten, big.NewInt(int64(p)), nil)
		base[p] = top64(v)
	}
	for g := range scale {
		if g == 13 {
			// 10^-1 << 67, truncated: 0xcccc...cccc.
			hi, lo := top96(new(big.Rat).SetFrac64(1, 10), false)
			scale[g], scaleLo[g] = hi, lo
			continue
		}
		e := int64(27 * (g - 13))
		r := new(big.Rat)
		if e >= 0 {
			r.SetInt(new(big.Int).Exp(ten, big.NewInt(e), nil))
		} else {
			r.SetFrac(big.NewInt(1), new(big.Int).Exp(ten, big.NewInt(-e), nil))
		}
		scale[g], scaleLo[g] = top96(r, true)
	}
}

// top64 returns the 64 most significant bits of v, which must fit in them
// exactly after shifting (used for the exact small powers of ten).
func top64(v *big.Int) uint64 {
	n := v.BitLen()
	if n <= 64 {
		return new(big.Int).Lsh(v, uint(64-n)).Uint64()
	}
	return new(big.Int).Rsh(v, uint(n-64)).Uint64()
}

// top96 returns the 96 most significant bits of the positive rational r as a
// 64-bit high part and a 32-bit low part, rounded to nearest (ties up) or
// truncated.
func top96(r *big.Rat, round bool) (uint64, uint32) {
	// Find k such that 2^95 <= r*2^k < 2^96.
	num, den := new(big.Int).Set(r.Num()), new(big.Int).Set(r.Denom())
	k := 95 - (num.BitLen() - den.BitLen())
	scaled := func(k int) (*big.Int, *big.Int) {
		n, d := new(big.Int).Set(num), new(big.Int).Set(den)
		if k >= 0 {
			n.Lsh(n, uint(k))
		} else {
			d.Lsh(d, uint(-k))
		}
		q, m := new(big.Int).QuoRem(n, d, new(big.Int))
		return q, m.Lsh(m, 1).Sub(m, d) // m becomes 2*rem - den
	}
	q, cmp := scaled(k)
	if q.BitLen() > 96 {
		k--
		q, cmp = scaled(k)
	} else if q.BitLen() < 96 {
		k++
		q, cmp = scaled(k)
	}
	if round && cmp.Sign() >= 0 {
		q.Add(q, big.NewInt(1))
		if q.BitLen() > 96 {
			q.Rsh(q, 1)
		}
	}
	lo := new(big.Int).And(q, big.NewInt(0xffffffff)).Uint64()
	hi := new(big.Int).Rsh(q, 32).Uint64()
	return hi, uint32(lo)
}

// mul128 returns the high and low 64 bits of a*b.
func mul128(a, b uint64) (hi, lo uint64) { return bits.Mul64(a, b) }

// mul160 multiplies the 96-bit A = a<<32 + aLo by b. It returns the top 64
// bits of the 160-bit product and the 32 bits below them, ignoring carries
// from the lowest 32 bits as sqlite3Multiply160 does on 64-bit hosts.
func mul160(a uint64, aLo uint32, b uint64) (uint64, uint32) {
	hi, lo := bits.Mul64(a, b)
	h2, l2 := bits.Mul64(uint64(aLo), b)
	add := h2<<32 | l2>>32
	var c uint64
	lo, c = bits.Add64(lo, add, 0)
	hi += c
	return hi, uint32(lo >> 32)
}

// powerOfTen returns the top 64 bits of 10^p and the next 32 bits.
func powerOfTen(p int) (uint64, uint32) {
	var g, n int
	switch {
	case p < 0:
		if p == -1 {
			return scale[13], scaleLo[13]
		}
		g, n = p/27, p%27
		if n != 0 {
			g--
			n += 27
		}
	case p < 27:
		return base[p], 0
	default:
		g, n = p/27, p%27
	}
	s := scale[g+13]
	if n == 0 {
		return s, scaleLo[g+13]
	}
	x, lo := mul160(s, scaleLo[g+13], base[n])
	if x&(1<<63) == 0 {
		x = x<<1 | uint64(lo>>31)&1
		lo = lo<<1 | 1
	}
	return x, lo
}

// pwr10to2 is floor(log2(10^p)); pwr2to10 is floor(log10(2^p)).
func pwr10to2(p int) int { return (p * 108853) >> 15 }
func pwr2to10(p int) int { return (p * 78913) >> 18 }

// fp2Convert10 takes r = m*2^e, with the top bit of m set, and returns d and
// p with r ≈ d*10^p, where d has at least n significant digits.
func fp2Convert10(m uint64, e, n int) (uint64, int) {
	p := n - 1 - pwr2to10(e+63)
	pw, _ := powerOfTen(p)
	h, _ := mul128(m, pw)
	var d uint64
	if n == 18 {
		h >>= uint(-(e + pwr10to2(p) + 2))
		d = (h + ((h << 1) & 2)) >> 1
	} else {
		d = h >> uint(-(e + pwr10to2(p) + 1))
	}
	return d, -p
}

// fp10Convert2 returns the float64 nearest (as sqlite3 computes it) to d*10^p.
func fp10Convert2(d uint64, p int) float64 {
	if p < pow10First {
		return 0
	}
	if p > pow10Last {
		return math.Inf(1)
	}
	b := 64 - bits.LeadingZeros64(d)
	lp := pwr10to2(p)
	e := 53 - b - lp
	if e > 1074 {
		if e >= 1130 {
			return 0
		}
		e = 1074
	}
	s := -(e - (64 - b) + lp + 3)
	pwr10h, pwr10l := powerOfTen(p)
	if pwr10l != 0 {
		pwr10h++
		pwr10l = ^pwr10l
	}
	x := d << uint(64-b)
	hi, lo := mul128(x, pwr10h)
	mid1 := uint32(lo >> 32)
	sticky := uint64(1)
	if hi&(uint64(1)<<uint(s)-1) == 0 {
		h2, _ := mul128(x, uint64(pwr10l)<<32)
		mid2 := uint32(h2 >> 32)
		if mid1-mid2 > 1 {
			sticky = 1
		} else {
			sticky = 0
		}
		if mid1 < mid2 {
			hi--
		}
	}
	u := hi>>uint(s) | sticky
	if u >= uint64(1)<<55-2 {
		u = u>>1 | u&1
		e--
	}
	m := (u + 1 + ((u >> 2) & 1)) >> 2
	if e <= -972 {
		return math.Inf(1)
	}
	if m&(1<<52) != 0 {
		m = m&^(1<<52) | uint64(1075-e)<<52
	}
	return math.Float64frombits(m)
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r'
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// Parse result bits, as returned by sqlite3AtoF.
const (
	// AnyPrefix is set if some prefix of the input is a number.
	AnyPrefix = 1
	// HasPoint is set if the input has a decimal point or an exponent.
	HasPoint = 2
	// ExactZero is set if the value is exactly zero.
	ExactZero = 4
	// ManyDigits is set if the input has more than about 19 significant
	// digits.
	ManyDigits = 8
)

// AtoF converts text to a float64 as sqlite3AtoF does. Leading and trailing
// whitespace is ignored. ok reports that the whole input is a number; state
// holds the AnyPrefix / HasPoint / ExactZero / ManyDigits bits. When ok is
// false and state&AnyPrefix is set, r is the value of the longest numeric
// prefix.
func AtoF(z []byte) (r float64, state int, ok bool) {
	at := func(i int) byte {
		if i < len(z) {
			return z[i]
		}
		return 0
	}
	i := 0
	neg := false
	var s uint64
	d := 0
	mState := 0
	const largest = math.MaxUint64

	for isSpace(at(i)) {
		i++
	}
	c := at(i)
	if c == '-' || c == '+' {
		if isDigit(at(i + 1)) {
			neg = c == '-'
			i++
			c = at(i)
		}
	}
	if isDigit(c) {
		mState = 1
		s = uint64(c - '0')
		i++
		for isDigit(at(i)) {
			s = s*10 + uint64(at(i)-'0')
			i++
			if s >= (largest-9)/10 {
				mState = 9
				for isDigit(at(i)) {
					i++
					d++
				}
				break
			}
		}
	} else if c == '-' {
		// "-" not followed by a digit: sqlite3 records the sign and falls
		// through with s == 0.
		neg = true
		i++
	} else if c == '+' {
		i++
	}

	if at(i) == '.' {
		i++
		if isDigit(at(i)) {
			mState |= 1
			for {
				if s < (largest-9)/10 {
					s = s*10 + uint64(at(i)-'0')
					d--
				} else {
					mState = 11
				}
				i++
				if !isDigit(at(i)) {
					break
				}
			}
		} else if mState == 0 {
			return 0, 0, false
		}
		mState |= 2
	} else if mState == 0 {
		return 0, 0, false
	}

	if at(i) == 'e' || at(i) == 'E' {
		i++
		esign := 1
		if at(i) == '-' {
			esign = -1
			i++
		} else if at(i) == '+' {
			i++
		}
		if isDigit(at(i)) {
			exp := int(at(i) - '0')
			i++
			mState |= 2
			for isDigit(at(i)) {
				if exp < 10000 {
					exp = exp*10 + int(at(i)-'0')
				} else {
					exp = 10000
				}
				i++
			}
			d += esign * exp
		} else {
			i--
		}
	}

	if s == 0 {
		r = 0
		mState |= 4
	} else {
		r = fp10Convert2(s, d)
	}
	if neg {
		r = -r
	}

	if at(i) == 0 {
		return r, mState, true
	}
	if isSpace(at(i)) {
		for isSpace(at(i)) {
			i++
		}
		if at(i) == 0 {
			return r, mState, true
		}
	}
	return r, mState, false
}

// decoded is a float64 as significant decimal digits, as in sqlite3's
// FpDecode: the value is 0.z * 10^iDP with the sign.
type decoded struct {
	neg     bool
	special int // 0, 1 for infinity, 2 for NaN
	z       []byte
	iDP     int
}

// decode is sqlite3FpDecode: for iRound > 0 it rounds to min(iRound, mxRound)
// significant digits, else to -iRound digits after the decimal point, or
// mxRound significant ones.
func decode(r float64, iRound, mxRound int) decoded {
	var p decoded
	if r < 0 {
		p.neg = true
		r = -r
	} else if r == 0 {
		return decoded{z: []byte("0"), iDP: 1}
	}
	v := math.Float64bits(r)
	e := int(v>>52) & 0x7ff
	if e == 0x7ff {
		p.special = 1
		if v&(1<<52-1) != 0 {
			p.special = 2
		}
		return p
	}
	v &= 1<<52 - 1
	if e == 0 {
		nn := bits.LeadingZeros64(v)
		v <<= uint(nn)
		e = -1074 - nn
	} else {
		v = v<<11 | 1<<63
		e -= 1086
	}
	nd := 18
	if iRound > 0 && iRound < 18 {
		nd = iRound + 1
	}
	v, exp := fp2Convert10(v, e, nd)

	// buf has one spare byte in front for a carry out of the top digit.
	buf := []byte{0}
	buf = append(buf, []byte(uitoa(v))...)
	z := buf[1:]
	n := len(z)
	p.iDP = n + exp
	if iRound <= 0 {
		iRound = p.iDP - iRound
		if iRound == 0 && z[0] >= '5' {
			// It rounds up to the digit before the first.
			iRound = 1
			z = append([]byte{'0'}, z...)
			n++
			p.iDP++
		}
	}
	if iRound > 0 && (iRound < n || n > mxRound) {
		if iRound > mxRound {
			iRound = mxRound
		}
		if iRound == 17 {
			// "%!.17g": use fewer digits if they read back to r.
			if z[15] == '9' && z[14] == '9' {
				jj := 14
				for jj > 0 && z[jj-1] == '9' {
					jj--
				}
				var v2 uint64
				if jj == 0 {
					v2 = 1
				} else {
					v2 = uint64(z[0] - '0')
					for kk := 1; kk < jj; kk++ {
						v2 = v2*10 + uint64(z[kk]-'0')
					}
					v2++
				}
				if r == fp10Convert2(v2, exp+n-jj) {
					iRound = jj + 1
				}
			} else if p.iDP >= n || (z[15] == '0' && z[14] == '0' && z[13] == '0') {
				jj := 13
				for z[jj-1] == '0' {
					jj--
				}
				v2 := uint64(z[0] - '0')
				for kk := 1; kk < jj; kk++ {
					v2 = v2*10 + uint64(z[kk]-'0')
				}
				if r == fp10Convert2(v2, exp+n-jj) {
					iRound = jj + 1
				}
			}
		}
		n = iRound
		if z[iRound] >= '5' {
			j := iRound - 1
			for {
				z[j]++
				if z[j] <= '9' {
					break
				}
				z[j] = '0'
				if j == 0 {
					z = buf
					z[0] = '1'
					n++
					p.iDP++
					break
				}
				j--
			}
		}
	}
	for z[n-1] == '0' {
		n--
	}
	p.z = z[:n]
	return p
}

func uitoa(v uint64) string {
	var b [20]byte
	i := len(b)
	for v >= 10 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	i--
	b[i] = byte('0' + v)
	return string(b[i:])
}

// Spec is a conversion of a floating-point value in a format of sqlite3's printf.
type Spec struct {
	Verb      byte // one of "eEfgG"
	Precision int
	Width     int
	Prefix    byte // '+' or ' ', written before a value that is not negative, or 0
	Left      bool // "-"
	Alternate bool // "#"
	Full      bool // "!": up to 20 digits, and no zeros at the end
	Zero      bool // "0"
	Thousands bool // ","
}

// Format renders r as sqlite3 does when converting a REAL to TEXT: printf
// "%!.17g" (vdbeMemRenderNum). Integral values keep a ".0"; large and small
// magnitudes use an exponent such as "1.0e+20".
func Format(r float64) string {
	return string(Append(nil, r, Spec{Verb: 'g', Precision: 17, Full: true}))
}

// Append appends r to out as sqlite3_str_vappendf does for %f, %e and %g.
func Append(out []byte, r float64, f Spec) []byte {
	generic, useExp := f.Verb == 'g' || f.Verb == 'G', f.Verb == 'e' || f.Verb == 'E'
	prec := f.Precision
	iRound := -prec
	switch {
	case generic:
		prec = max(prec, 1)
		iRound = prec
	case useExp:
		iRound = prec + 1
	}
	mxRound := 16
	if f.Full {
		mxRound = 20
	}
	s := decode(r, iRound, mxRound)
	start := len(out)
	if s.special != 0 {
		switch {
		case s.special == 2 && f.Zero:
			out = append(out, "null"...)
		case s.special == 2:
			out = append(out, "NaN"...)
		case f.Zero:
			s.z, s.iDP = []byte("9"), 1000
		case s.neg:
			out = append(out, "-Inf"...)
		case f.Prefix != 0:
			out = append(append(out, f.Prefix), "Inf"...)
		default:
			out = append(out, "Inf"...)
		}
		if len(out) > start {
			f.Zero = false
			return pad(out, start, 0, f)
		}
	}
	sign := 0
	switch {
	case s.neg && f.Alternate && f.Prefix == 0 && f.Verb == 'f' && s.iDP <= iRound:
		// "%#f" has no minus sign before a zero.
	case s.neg:
		out, sign = append(out, '-'), 1
	case f.Prefix != 0:
		out, sign = append(out, f.Prefix), 1
	}
	exp := s.iDP - 1
	trim := f.Full
	if generic {
		prec--
		trim = !f.Alternate
		if useExp = exp < -4 || exp > prec; !useExp {
			prec -= exp
		}
	}
	e2 := exp
	if useExp {
		e2 = 0
	}
	point := prec > 0 || f.Alternate || f.Full
	// The digits before the decimal point, and j of them are of s.z.
	j := 0
	if e2 < 0 {
		out = append(out, '0')
	}
	for ; e2 >= 0; e2-- {
		if j < len(s.z) {
			out = append(out, s.z[j])
			j++
		} else {
			out = append(out, '0')
		}
		if f.Thousands && e2%3 == 0 && e2 > 1 {
			out = append(out, ',')
		}
	}
	if point {
		out = append(out, '.')
	}
	if nn := min(-1-e2, prec); nn > 0 {
		out = appendN(out, '0', nn)
		prec -= nn
	}
	if nn := min(len(s.z)-j, prec); nn > 0 {
		out = append(out, s.z[j:j+nn]...)
		prec -= nn
	}
	if prec > 0 && !trim {
		out = appendN(out, '0', prec)
	}
	if trim && point {
		for out[len(out)-1] == '0' {
			out = out[:len(out)-1]
		}
		if out[len(out)-1] == '.' {
			if f.Full {
				out = append(out, '0')
			} else {
				out = out[:len(out)-1]
			}
		}
	}
	if useExp {
		e := byte('e')
		if f.Verb == 'E' || f.Verb == 'G' {
			e = 'E'
		}
		if exp < 0 {
			out = append(out, e, '-')
			exp = -exp
		} else {
			out = append(out, e, '+')
		}
		if exp >= 100 {
			out = append(out, byte('0'+exp/100))
			exp %= 100
		}
		out = append(out, byte('0'+exp/10), byte('0'+exp%10))
	}
	return pad(out, start, sign, f)
}

// pad makes what is in out from start on f.Width long. Zeros go after the
// sign, if it has one.
func pad(out []byte, start, sign int, f Spec) []byte {
	n := f.Width - (len(out) - start)
	switch {
	case n <= 0:
		return out
	case f.Left:
		return appendN(out, ' ', n)
	case f.Zero:
		return slices.Insert(out, start+sign, bytes.Repeat([]byte{'0'}, n)...)
	}
	return slices.Insert(out, start, bytes.Repeat([]byte{' '}, n)...)
}

func appendN(out []byte, c byte, n int) []byte {
	return append(out, bytes.Repeat([]byte{c}, n)...)
}
