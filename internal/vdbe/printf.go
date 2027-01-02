package vdbe

import (
	"bytes"
	"strconv"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/fp"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// maxFloatPrecision is SQLITE_FP_PRECISION_LIMIT.
const maxFloatPrecision = 100000000

// formatter is the sqlite3_str and the PrintfArguments of printf().
type formatter struct {
	out  []byte
	args []record.Value
}

// next returns the next argument, NULL if there is none.
func (f *formatter) next() record.Value {
	if len(f.args) == 0 {
		return null
	}
	v := f.args[0]
	f.args = f.args[1:]
	return v
}

// nextText returns the next argument up to its first NUL, and whether it is
// not NULL.
func (f *formatter) nextText() (cstr, bool) {
	v := f.next()
	if v.IsNull() {
		return nil, false
	}
	b, _, _ := bytes.Cut(funcText(v), []byte{0})
	return b, true
}

// room reports whether n more bytes fit (sqlite3StrAccumEnlarge).
func (f *formatter) room(n int) bool { return len(f.out)+n < lengthLimit }

// conversion is what stands between the % and the verb in a format.
type conversion struct {
	left, alternate, alt2, zero, thousands bool
	prefix                                 byte // '+', ' ' or 0
	width                                  int
	precision                              int // -1 if there is none
}

// printfFunc is printf(format, ...): sqlite3_str_vappendf with the arguments
// of an SQL function. A conversion it does not know ends the text.
func printfFunc(args []record.Value, _ Collation) (record.Value, error) {
	if len(args) == 0 || args[0].IsNull() {
		return null, nil
	}
	b, _, _ := bytes.Cut(funcText(args[0]), []byte{0})
	format := cstr(b)
	f := &formatter{args: args[1:]}
	for i := 0; i < len(format); {
		n := bytes.IndexByte(format[i:], '%')
		if n < 0 {
			n = len(format) - i
		}
		if !f.room(n) {
			return null, errTooBig
		}
		f.out = append(f.out, format[i:i+n]...)
		if i += n; i == len(format) {
			break
		}
		if i++; i == len(format) {
			f.out = append(f.out, '%')
			break
		}
		c := f.parse(format, &i)
		verb := format.at(i)
		i++
		known, ok := f.convert(verb, c)
		if !ok {
			return null, errTooBig
		}
		if !known {
			break
		}
	}
	return textVal(f.out), nil
}

// parse reads the flags, the width and the precision of a conversion, and
// leaves *i at its verb.
func (f *formatter) parse(format cstr, i *int) conversion {
	c := conversion{precision: -1}
	number := func() int {
		var n uint32
		for ; '0' <= format.at(*i) && format.at(*i) <= '9'; *i++ {
			n = n*10 + uint32(format.at(*i)-'0')
		}
		return int(n & 0x7fffffff)
	}
	for ; ; *i++ {
		switch format.at(*i) {
		case '-':
			c.left = true
		case '+', ' ':
			c.prefix = format.at(*i)
		case '#':
			c.alternate = true
		case '!':
			c.alt2 = true
		case '0':
			c.zero = true
		case ',':
			c.thousands = true
		case 'l':
			if *i++; format.at(*i) == 'l' {
				*i++
			}
			return c
		case '1', '2', '3', '4', '5', '6', '7', '8', '9', '*':
			if format.at(*i) == '*' {
				*i++
				c.width = int(int32(IntValue(f.next())))
				if c.width < 0 {
					c.left = true
					if c.width = -c.width; c.width > 0x7fffffff {
						c.width = 0
					}
				}
			} else {
				c.width = number()
			}
			if next := format.at(*i); next != '.' && next != 'l' {
				return c
			}
			*i--
		case '.':
			if *i++; format.at(*i) == '*' {
				*i++
				c.precision = int(int32(IntValue(f.next())))
				if c.precision < 0 {
					if c.precision = -c.precision; c.precision > 0x7fffffff {
						c.precision = -1
					}
				}
			} else {
				c.precision = number()
			}
			if format.at(*i) != 'l' {
				return c
			}
			*i--
		default:
			return c
		}
	}
}

// convert writes the conversion of verb. known is whether there is one, and ok
// whether the text is not too long.
func (f *formatter) convert(verb byte, c conversion) (known, ok bool) {
	switch verb {
	case 'd', 'i', 'u', 'r', 'x', 'X', 'o', 'p':
		return true, f.integer(verb, c)
	case 'f', 'e', 'E', 'g', 'G':
		v := RealValue(f.next())
		if c.precision < 0 {
			c.precision = 6
		}
		c.precision = min(c.precision, maxFloatPrecision)
		if !f.room(c.precision + c.width + 10) {
			return true, false
		}
		f.out = fp.Append(f.out, v, fp.Spec{Verb: verb, Precision: c.precision, Width: c.width, Prefix: c.prefix,
			Left: c.left, Alternate: c.alternate, Full: c.alt2, Zero: c.zero, Thousands: c.thousands})
		return true, f.room(0)
	case 'n':
		return true, true
	case '%':
		return true, f.pad([]byte{'%'}, c)
	case 'c':
		return true, f.char(c)
	case 's', 'z':
		z, _ := f.nextText()
		switch {
		case c.precision >= 0 && c.alt2:
			n := 0
			for ; c.precision > 0 && n < len(z); c.precision-- {
				z.skipUTF8(&n)
			}
			z = z[:n]
		case c.precision >= 0:
			z = z[:min(c.precision, len(z))]
		}
		return true, f.pad(z, c)
	case 'q', 'Q', 'w':
		return true, f.quoted(verb, c)
	case 'j', 'J':
		return true, f.json(verb == 'J', c)
	}
	return false, true
}

// pad writes z in the width of c, which counts characters with "!".
func (f *formatter) pad(z []byte, c conversion) bool {
	n := c.width - len(z)
	if c.alt2 && c.width > 0 {
		n = c.width - len(z) + continuations(z)
	}
	n = max(n, 0)
	if !f.room(len(z) + n) {
		return false
	}
	if !c.left {
		f.fill(' ', n)
	}
	f.out = append(f.out, z...)
	if c.left {
		f.fill(' ', n)
	}
	return true
}

func (f *formatter) fill(c byte, n int) {
	for range n {
		f.out = append(f.out, c)
	}
}

// continuations counts the bytes of z that do not start a character.
func continuations(z []byte) (n int) {
	for _, c := range z {
		if c&0xc0 == 0x80 {
			n++
		}
	}
	return n
}

func (f *formatter) integer(verb byte, c conversion) bool {
	v := IntValue(f.next())
	u := uint64(v)
	signed := verb == 'd' || verb == 'i' || verb == 'r'
	switch {
	case !signed:
		c.prefix = 0
	case v < 0:
		u, c.prefix = -u, '-'
	}
	if c.zero {
		c.precision = max(c.precision, c.width-b2i(c.prefix != 0))
	}
	base := 10
	c.thousands = c.thousands && (verb == 'd' || verb == 'i' || verb == 'u')
	switch verb {
	case 'x', 'X', 'p':
		base = 16
	case 'o':
		base = 8
	}
	// The size of the buffer sqlite3 makes for it.
	size := c.precision + 10
	if c.thousands {
		size += c.precision / 3
	}
	if size > lengthLimit {
		return false
	}
	digits := strconv.AppendUint(nil, u, base)
	if verb == 'X' || verb == 'p' {
		digits = bytes.ToUpper(digits)
	}
	if verb == 'r' {
		suffix := "th"
		if u/10%10 != 1 && u%10 < 4 {
			suffix = []string{"th", "st", "nd", "rd"}[u%10]
		}
		digits = append(digits, suffix...)
	}
	var z []byte
	if c.alternate && u != 0 {
		switch verb {
		case 'x', 'p':
			z = append(z, "0x"...)
		case 'X':
			z = append(z, "0X"...)
		case 'o':
			z = append(z, '0')
		}
	}
	if c.prefix != 0 {
		z = append(z, c.prefix)
	}
	zeros := max(c.precision-len(digits), 0)
	for i, n := 0, zeros+len(digits); i < n; i++ {
		if c.thousands && i > 0 && (n-i)%3 == 0 {
			z = append(z, ',')
		}
		if i < zeros {
			z = append(z, '0')
		} else {
			z = append(z, digits[i-zeros])
		}
	}
	return f.pad(z, c)
}

// char is %c: the first character of the argument, as often as the precision
// says. That of NULL or an empty text is a NUL.
func (f *formatter) char(c conversion) bool {
	z, _ := f.nextText()
	ch := []byte{z.at(0)}
	if ch[0] >= 0xc0 {
		for i := 1; i < 4 && z.at(i)&0xc0 == 0x80; i++ {
			ch = append(ch, z[i])
		}
	}
	if c.precision > 1 {
		c.width -= c.precision - 1
		if c.width > 1 && !c.left {
			if !f.room(c.width - 1) {
				return false
			}
			f.fill(' ', c.width-1)
			c.width = 0
		}
		if !f.room(c.precision * len(ch)) {
			return false
		}
		f.out = append(f.out, bytes.Repeat(ch, c.precision-1)...)
	}
	c.alt2 = true
	return f.pad(ch, c)
}

// quoted is %q, %Q and %w: the quotes in the argument are doubled.
func (f *formatter) quoted(verb byte, c conversion) bool {
	z, ok := f.nextText()
	quote, open, end := byte('\''), "", ""
	switch {
	case verb == 'w':
		quote, c.alternate = '"', false
	case verb == 'Q' && ok:
		open, end = "'", "'"
	}
	switch {
	case !ok && verb == 'Q':
		z = cstr("NULL")
	case !ok:
		z = cstr("(NULL)")
	}
	if c.precision >= 0 {
		n := 0
		for ; c.precision > 0 && n < len(z); c.precision-- {
			if c.alt2 {
				z.skipUTF8(&n)
			} else {
				n++
			}
		}
		z = z[:n]
	}
	if c.alternate && verb == 'Q' {
		// As unistr(), only if there is a control character.
		if c.alternate = bytes.ContainsFunc(z, func(r rune) bool { return r < 0x20 }); c.alternate {
			open, end = "unistr('", "')"
		}
	}
	out := []byte(open)
	for _, b := range z {
		switch {
		case b == quote, b == '\\' && c.alternate:
			out = append(out, b, b)
		case b < 0x20 && c.alternate:
			out = append(out, '\\', 'u', '0', '0', '0'+b>>4, hexDigits[b&15])
		default:
			out = append(out, b)
		}
	}
	return f.pad(append(out, end...), c)
}

const hexDigits = "0123456789abcdef"

// json is %j, and %J with quotes: the argument as in a JSON string.
func (f *formatter) json(quotes bool, c conversion) bool {
	z, ok := f.nextText()
	var out []byte
	if ok {
		n := len(z)
		if c.precision >= 0 {
			n = c.precision
			if c.alt2 {
				// From characters to bytes.
				i := 0
				for ; i < n && i < len(z); i++ {
					if z[i]&0xc0 == 0x80 {
						n++
					}
				}
				if i == n {
					for z.at(n)&0xc0 == 0x80 {
						n++
					}
				}
			}
			n = min(n, len(z))
		}
		if quotes {
			out = append(out, '"')
		}
		for _, b := range z[:n] {
			switch {
			case b == '"' || b == '\\':
				out = append(out, '\\', b)
			case b >= 0x20:
				out = append(out, b)
			case 1<<b&0x3700 != 0:
				out = append(out, '\\', "btn?fr"[b-8])
			default:
				out = append(out, '\\', 'u', '0', '0', hexDigits[b>>4], hexDigits[b&15])
			}
		}
		if quotes {
			out = append(out, '"')
		}
	} else if quotes {
		out = []byte("null")
	}
	return f.pad(out, c)
}
