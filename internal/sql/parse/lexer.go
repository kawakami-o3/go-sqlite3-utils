// Package parse turns SQL text into an AST.
//
// For now it understands `[EXPLAIN] SELECT * FROM name` and the column
// definitions of `CREATE TABLE`.
package parse

import (
	"fmt"
	"strings"
)

// Kind is the kind of a token.
type Kind int

const (
	EOF    Kind = iota
	Ident       // bare word: identifier or keyword
	Quoted      // quoted identifier: "x", [x] or `x`
	String      // 'x'
	Number
	Punct // any other single character, e.g. ( ) , ; * .
)

// Token is one lexical token. Text holds the identifier or string with quotes
// removed; for Punct it is the character itself.
type Token struct {
	Kind Kind
	Text string
	Pos  int
}

// Keyword reports whether t is the bare word kw (case-insensitive).
func (t Token) Keyword(kw string) bool {
	return t.Kind == Ident && strings.EqualFold(t.Text, kw)
}

// Name reports whether t can be used as a name (identifier, quoted
// identifier or string; SQLite accepts 'x' as a name in many places).
func (t Token) Name() bool {
	return t.Kind == Ident || t.Kind == Quoted || t.Kind == String
}

func (t Token) String() string {
	if t.Kind == EOF {
		return "end of input"
	}
	return fmt.Sprintf("%q", t.Text)
}

func isIdentStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

func isIdentChar(c byte) bool {
	return isIdentStart(c) || c >= '0' && c <= '9' || c == '$'
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// Lex splits sql into tokens, dropping whitespace and comments.
func Lex(sql string) ([]Token, error) {
	var toks []Token
	i := 0
	for i < len(sql) {
		c := sql[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			i++
		case c == '-' && i+1 < len(sql) && sql[i+1] == '-':
			for i < len(sql) && sql[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(sql) && sql[i+1] == '*':
			end := strings.Index(sql[i+2:], "*/")
			if end < 0 {
				i = len(sql)
			} else {
				i += 2 + end + 2
			}
		case isIdentStart(c):
			start := i
			for i < len(sql) && isIdentChar(sql[i]) {
				i++
			}
			toks = append(toks, Token{Ident, sql[start:i], start})
		case isDigit(c) || c == '.' && i+1 < len(sql) && isDigit(sql[i+1]):
			start := i
			for i < len(sql) && (isIdentChar(sql[i]) || sql[i] == '.' ||
				(sql[i] == '+' || sql[i] == '-') && (sql[i-1] == 'e' || sql[i-1] == 'E')) {
				i++
			}
			toks = append(toks, Token{Number, sql[start:i], start})
		case c == '"' || c == '\'' || c == '`':
			text, n, err := lexQuoted(sql[i:], c)
			if err != nil {
				return nil, fmt.Errorf("%w at offset %d", err, i)
			}
			kind := Quoted
			if c == '\'' {
				kind = String
			}
			toks = append(toks, Token{kind, text, i})
			i += n
		case c == '[':
			end := strings.IndexByte(sql[i:], ']')
			if end < 0 {
				return nil, fmt.Errorf("unterminated [ at offset %d", i)
			}
			toks = append(toks, Token{Quoted, sql[i+1 : i+end], i})
			i += end + 1
		default:
			toks = append(toks, Token{Punct, sql[i : i+1], i})
			i++
		}
	}
	toks = append(toks, Token{EOF, "", len(sql)})
	return toks, nil
}

// lexQuoted reads a token quoted with q, where a doubled q stands for itself.
// It returns the unquoted text and the length consumed.
func lexQuoted(s string, q byte) (string, int, error) {
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		if s[i] != q {
			b.WriteByte(s[i])
			continue
		}
		if i+1 < len(s) && s[i+1] == q {
			b.WriteByte(q)
			i++
			continue
		}
		return b.String(), i + 1, nil
	}
	return "", 0, fmt.Errorf("unterminated %c", q)
}
