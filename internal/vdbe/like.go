package vdbe

import (
	"errors"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// This file holds the built-in functions like() and glob(): sqlite3's
// likeFunc and patternCompare (func.c).

// compareInfo is sqlite3's struct compareInfo.
type compareInfo struct {
	matchAll, matchOne, matchSet byte
	noCase                       bool
}

var (
	globInfo = compareInfo{'*', '?', '[', false}
	likeInfo = compareInfo{'%', '_', 0, true}
)

// Results of patternCompare.
const (
	match = iota
	noMatch
	noWildcardMatch
)

// likePatternLimit is SQLITE_MAX_LIKE_PATTERN_LENGTH.
const likePatternLimit = 50000

var utf8Trans1 = [64]byte{
	0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07,
	0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f,
	0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17,
	0x18, 0x19, 0x1a, 0x1b, 0x1c, 0x1d, 0x1e, 0x1f,
	0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07,
	0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f,
	0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07,
	0x00, 0x01, 0x02, 0x03, 0x00, 0x01, 0x00, 0x00,
}

// cstr is a NUL-terminated string: reading past the end yields 0, like
// the C code reading the terminator.
type cstr []byte

func (s cstr) at(i int) byte {
	if i < len(s) {
		return s[i]
	}
	return 0
}

// utf8Read is sqlite3Utf8Read: it reads one character at *i.
func (s cstr) utf8Read(i *int) uint32 {
	c := uint32(s.at(*i))
	if *i < len(s) {
		*i++
	}
	if c >= 0xc0 {
		c = uint32(utf8Trans1[c-0xc0])
		for s.at(*i)&0xc0 == 0x80 {
			c = c<<6 + uint32(0x3f&s.at(*i))
			*i++
		}
		if c < 0x80 || c&0xFFFFF800 == 0xD800 {
			c = 0xFFFD
		}
	}
	return c
}

func (s cstr) skipUTF8(i *int) {
	c := s.at(*i)
	*i++
	if c >= 0xc0 {
		for s.at(*i)&0xc0 == 0x80 {
			*i++
		}
	}
}

func utf8CharLen(s cstr) int {
	n := 0
	for i := 0; s.at(i) != 0; n++ {
		s.skipUTF8(&i)
	}
	return n
}

func toLower(c uint32) uint32 {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

func toUpper(c uint32) uint32 {
	if c >= 'a' && c <= 'z' {
		return c - ('a' - 'A')
	}
	return c
}

// patternCompare is sqlite3's patternCompare over NUL-terminated pattern
// p (from pi) and string s (from si).
func patternCompare(p cstr, pi int, s cstr, si int, info *compareInfo, matchOther uint32) int {
	matchOne := uint32(info.matchOne)
	matchAll := uint32(info.matchAll)
	escaped := -1 // one past the last escaped pattern char
	for {
		c := p.utf8Read(&pi)
		if c == 0 {
			break
		}
		if c == matchAll {
			for {
				c = p.utf8Read(&pi)
				if !(c == matchAll || c == matchOne && matchOne != 0) {
					break
				}
				if c == matchOne && s.utf8Read(&si) == 0 {
					return noWildcardMatch
				}
			}
			if c == 0 {
				return match
			} else if c == matchOther {
				if info.matchSet == 0 {
					c = p.utf8Read(&pi)
					if c == 0 {
						return noWildcardMatch
					}
				} else {
					for s.at(si) != 0 {
						if r := patternCompare(p, pi-1, s, si, info, matchOther); r != noMatch {
							return r
						}
						s.skipUTF8(&si)
					}
					return noWildcardMatch
				}
			}
			if c < 0x80 {
				stop1, stop2 := c, c
				if info.noCase {
					stop1, stop2 = toUpper(c), toLower(c)
				}
				for {
					for s.at(si) != 0 && uint32(s.at(si)) != stop1 && uint32(s.at(si)) != stop2 {
						si++
					}
					if s.at(si) == 0 {
						break
					}
					si++
					if r := patternCompare(p, pi, s, si, info, matchOther); r != noMatch {
						return r
					}
				}
			} else {
				for {
					c2 := s.utf8Read(&si)
					if c2 == 0 {
						break
					}
					if c2 != c {
						continue
					}
					if r := patternCompare(p, pi, s, si, info, matchOther); r != noMatch {
						return r
					}
				}
			}
			return noWildcardMatch
		}
		if c == matchOther {
			if info.matchSet == 0 {
				c = p.utf8Read(&pi)
				if c == 0 {
					return noMatch
				}
				escaped = pi
			} else {
				var prior uint32
				seen, invert := false, false
				c = s.utf8Read(&si)
				if c == 0 {
					return noMatch
				}
				c2 := p.utf8Read(&pi)
				if c2 == '^' {
					invert = true
					c2 = p.utf8Read(&pi)
				}
				if c2 == ']' {
					if c == ']' {
						seen = true
					}
					c2 = p.utf8Read(&pi)
				}
				for c2 != 0 && c2 != ']' {
					if c2 == '-' && p.at(pi) != ']' && p.at(pi) != 0 && prior > 0 {
						c2 = p.utf8Read(&pi)
						if c >= prior && c <= c2 {
							seen = true
						}
						prior = 0
					} else {
						if c == c2 {
							seen = true
						}
						prior = c2
					}
					c2 = p.utf8Read(&pi)
				}
				if c2 == 0 || seen == invert {
					return noMatch
				}
				continue
			}
		}
		c2 := s.utf8Read(&si)
		if c == c2 {
			continue
		}
		if info.noCase && toLower(c) == toLower(c2) && c < 0x80 && c2 < 0x80 {
			continue
		}
		if c == matchOne && pi != escaped && c2 != 0 {
			continue
		}
		return noMatch
	}
	if s.at(si) == 0 {
		return match
	}
	return noMatch
}

// valueText is sqlite3_value_text: the value as text, cut at the first
// NUL as the C string would be. ok is false for NULL.
func valueText(v record.Value) (cstr, bool) {
	var b []byte
	switch v.Type {
	case record.Null:
		return nil, false
	case record.Integer, record.Real:
		b = Stringify(v)
	default:
		b = v.Bytes
	}
	for i, c := range b {
		if c == 0 {
			return cstr(b[:i]), true
		}
	}
	return cstr(b), true
}

// valueBytes is sqlite3_value_bytes: the length of the value as text.
func valueBytes(v record.Value) int {
	switch v.Type {
	case record.Null:
		return 0
	case record.Integer, record.Real:
		return len(Stringify(v))
	}
	return len(v.Bytes)
}

func likeFunc(info compareInfo, args []record.Value) (record.Value, error) {
	if valueBytes(args[0]) > likePatternLimit {
		return null, errors.New("LIKE or GLOB pattern too complex")
	}
	var escape uint32
	if len(args) == 3 {
		esc, ok := valueText(args[2])
		if !ok {
			return null, nil
		}
		if utf8CharLen(esc) != 1 {
			return null, errors.New("ESCAPE expression must be a single character")
		}
		i := 0
		escape = esc.utf8Read(&i)
		if escape == uint32(info.matchAll) {
			info.matchAll = 0
		}
		if escape == uint32(info.matchOne) {
			info.matchOne = 0
		}
	} else {
		escape = uint32(info.matchSet)
	}
	pat, ok1 := valueText(args[0])
	str, ok2 := valueText(args[1])
	if !ok1 || !ok2 {
		return null, nil
	}
	return intVal(int64(b2i(patternCompare(pat, 0, str, 0, &info, escape) == match))), nil
}

// Like and Glob are the built-in like() and glob() functions.
var (
	Like = &Func{Name: "like", Call: func(args []record.Value) (record.Value, error) {
		return likeFunc(likeInfo, args)
	}}
	Glob = &Func{Name: "glob", Call: func(args []record.Value) (record.Value, error) {
		return likeFunc(globInfo, args)
	}}
)

// UTF8Read is sqlite3Utf8Read on the NUL-terminated string s at i: the
// character there and the index after it.
func UTF8Read(s []byte, i int) (r uint32, next int) {
	r = cstr(s).utf8Read(&i)
	return r, i
}
