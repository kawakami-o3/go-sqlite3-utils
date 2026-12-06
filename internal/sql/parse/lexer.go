// Package parse turns SQL text into an AST.
package parse

import (
	"fmt"
	"strings"
)

// Kind is the kind of a token.
type Kind int

const (
	EOF      Kind = iota
	Ident         // bare word: identifier or keyword
	Quoted        // quoted identifier: "x", [x] or `x`
	String        // 'x'
	Integer       // decimal or hexadecimal integer literal
	Float         // literal with a decimal point or exponent
	QNumber       // numeric literal with digit separators ("1_000")
	BlobLit       // x'hex'
	Variable      // ?, ?N, :name, @name, $name
	Illegal       // text that is not a token (sqlite3's TK_ILLEGAL)
	Punct         // operator or punctuation; Text is the operator, e.g. "<=" or "||"
)

// Token is one lexical token. Text holds the identifier or string with quotes
// removed, the hex digits of a blob literal, or the operator itself. Pos and
// End delimit the token in the SQL text.
type Token struct {
	Kind     Kind
	Text     string
	Pos, End int
}

// Keyword reports whether t is the bare word kw (case-insensitive).
func (t Token) Keyword(kw string) bool {
	return t.Kind == Ident && strings.EqualFold(t.Text, kw)
}

// Is reports whether t is the punctuation s.
func (t Token) Is(s string) bool { return t.Kind == Punct && t.Text == s }

// Name reports whether t can be used as a name (identifier, quoted
// identifier or string; SQLite accepts 'x' as a name in many places).
func (t Token) Name() bool {
	return t.Kind == Ident || t.Kind == Quoted || t.Kind == String
}

// IsNumber reports whether t is a numeric literal.
func (t Token) IsNumber() bool {
	return t.Kind == Integer || t.Kind == Float || t.Kind == QNumber
}

func (t Token) String() string {
	if t.Kind == EOF {
		return "end of input"
	}
	return fmt.Sprintf("%q", t.Text)
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r'
}

// isIdChar is sqlite3's IdChar: letters, digits, '_', '$' and non-ASCII bytes.
func isIdChar(c byte) bool {
	return c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
		c >= '0' && c <= '9' || c >= 0x80
}

func isIdentStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isXDigit(c byte) bool {
	return isDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// Lex splits sql into tokens, dropping whitespace and comments, by the rules
// of sqlite3GetToken. Text that is not a token becomes an Illegal token,
// which the parser reports as `unrecognized token`.
func Lex(sql string) ([]Token, error) {
	var toks []Token
	at := func(i int) byte {
		if i < len(sql) {
			return sql[i]
		}
		return 0
	}
	i := 0
	for i < len(sql) {
		start := i
		c := sql[i]
		kind := Punct
		switch {
		case isSpace(c):
			for i < len(sql) && isSpace(sql[i]) {
				i++
			}
			continue
		case c == '-' && at(i+1) == '-':
			for i < len(sql) && sql[i] != '\n' {
				i++
			}
			continue
		case c == '/' && at(i+1) == '*' && at(i+2) != 0:
			// The comment ends at the first "*/" after "/*" (sqlite3 lets the
			// "*" of "/*" not count); an unterminated comment runs to the end.
			end := strings.Index(sql[i+2:], "*/")
			if end < 0 {
				i = len(sql)
			} else {
				i += 2 + end + 2
			}
			continue
		case c == '-' && at(i+1) == '>':
			i += 2
			if at(i) == '>' {
				i++
			}
		case c == '=' || c == '|':
			i++
			if at(i) == c {
				i++
			}
		case c == '<':
			i++
			if n := at(i); n == '=' || n == '>' || n == '<' {
				i++
			}
		case c == '>':
			i++
			if n := at(i); n == '=' || n == '>' {
				i++
			}
		case c == '!':
			i++
			if at(i) == '=' {
				i++
			} else {
				kind = Illegal
			}
		case c == '\'' || c == '"' || c == '`':
			j := i + 1
			var b strings.Builder
			closed := false
			for j < len(sql) {
				if sql[j] == c {
					if at(j+1) == c {
						b.WriteByte(c)
						j += 2
						continue
					}
					closed = true
					break
				}
				b.WriteByte(sql[j])
				j++
			}
			if !closed {
				i = len(sql)
				toks = append(toks, Token{Illegal, sql[start:], start, i})
				continue
			}
			i = j + 1
			kind = Quoted
			if c == '\'' {
				kind = String
			}
			toks = append(toks, Token{kind, b.String(), start, i})
			continue
		case c == '[':
			end := strings.IndexByte(sql[i:], ']')
			if end < 0 {
				i = len(sql)
				toks = append(toks, Token{Illegal, sql[start:], start, i})
				continue
			}
			i += end + 1
			toks = append(toks, Token{Quoted, sql[start+1 : i-1], start, i})
			continue
		case isDigit(c) || c == '.' && isDigit(at(i+1)):
			kind, i = lexNumber(sql, i)
		case c == '.':
			i++
		case (c == 'x' || c == 'X') && at(i+1) == '\'':
			j := i + 2
			for isXDigit(at(j)) {
				j++
			}
			if at(j) != '\'' || (j-i)%2 != 0 {
				kind = Illegal
				for j < len(sql) && sql[j] != '\'' {
					j++
				}
				if j < len(sql) {
					j++
				}
				i = j
				break
			}
			toks = append(toks, Token{BlobLit, sql[i+2 : j], start, j + 1})
			i = j + 1
			continue
		case isIdentStart(c):
			for i < len(sql) && isIdChar(sql[i]) {
				i++
			}
			kind = Ident
		case c == '?':
			i++
			for isDigit(at(i)) {
				i++
			}
			kind = Variable
		case c == ':' || c == '@' || c == '$' || c == '#':
			i++
			n := 0
			for i < len(sql) && isIdChar(sql[i]) {
				i++
				n++
			}
			kind = Variable
			if n == 0 {
				kind = Illegal
			}
		case strings.IndexByte("();+-*%,&~", c) >= 0 || c == '/':
			i++
		default:
			i++
			kind = Illegal
		}
		toks = append(toks, Token{kind, sql[start:i], start, i})
	}
	toks = append(toks, Token{EOF, "", len(sql), len(sql)})
	return toks, nil
}

// lexNumber reads a numeric literal starting at i. A literal directly
// followed by identifier characters is illegal ("1abc").
func lexNumber(sql string, i int) (Kind, int) {
	at := func(i int) byte {
		if i < len(sql) {
			return sql[i]
		}
		return 0
	}
	kind := Integer
	digits := func(i int, ok func(byte) bool) int {
		for {
			switch {
			case ok(at(i)):
			case at(i) == '_':
				kind = QNumber
			default:
				return i
			}
			i++
		}
	}
	if at(i) == '0' && (at(i+1) == 'x' || at(i+1) == 'X') && isXDigit(at(i+2)) {
		i = digits(i+3, isXDigit)
	} else {
		i = digits(i, isDigit)
		if at(i) == '.' {
			if kind == Integer {
				kind = Float
			}
			i = digits(i+1, isDigit)
		}
		if (at(i) == 'e' || at(i) == 'E') &&
			(isDigit(at(i+1)) || (at(i+1) == '+' || at(i+1) == '-') && isDigit(at(i+2))) {
			if kind == Integer {
				kind = Float
			}
			i = digits(i+2, isDigit)
		}
	}
	for i < len(sql) && isIdChar(sql[i]) {
		kind = Illegal
		i++
	}
	return kind, i
}
