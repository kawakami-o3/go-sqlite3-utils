package parse

import "strings"

// TxOp is what a Transaction does.
type TxOp int

const (
	Begin TxOp = iota
	BeginImmediate
	BeginExclusive
	Commit
	Rollback
	// Those of a savepoint, with a name.
	Savepoint
	Release
	RollbackTo
)

// Transaction is BEGIN, COMMIT, END, ROLLBACK, SAVEPOINT or RELEASE.
type Transaction struct {
	Op   TxOp
	Name string
}

func (*Transaction) stmt() {}

// IsTransaction reports whether sql starts with a word that starts a
// Transaction, or with EXPLAIN and one: sqlite3 compiles these without
// reading the schema.
func IsTransaction(sql string) bool {
	t, rest := firstWord(sql)
	if t.Keyword("EXPLAIN") {
		t, _ = firstWord(rest)
	}
	return isTransaction(t)
}

// firstWord returns the word sql starts with, after spaces and comments, and
// what follows it. If there is none the token has no text.
func firstWord(sql string) (Token, string) {
	for sql != "" {
		switch {
		case isSpace(sql[0]):
			sql = sql[1:]
			continue
		case strings.HasPrefix(sql, "--"):
			_, sql, _ = strings.Cut(sql, "\n")
			continue
		case strings.HasPrefix(sql, "/*"):
			_, sql, _ = strings.Cut(sql[2:], "*/")
			continue
		}
		break
	}
	n := 0
	for n < len(sql) && isIdChar(sql[n]) {
		n++
	}
	return Token{Kind: Ident, Text: sql[:n]}, sql[n:]
}

func isTransaction(t Token) bool {
	for _, kw := range []string{"BEGIN", "COMMIT", "END", "ROLLBACK", "SAVEPOINT", "RELEASE"} {
		if t.Keyword(kw) {
			return true
		}
	}
	return false
}

func (p *parser) transaction() (Stmt, error) {
	s := &Transaction{}
	switch {
	case p.acceptKeyword("BEGIN"):
		switch {
		case p.acceptKeyword("IMMEDIATE"):
			s.Op = BeginImmediate
		case p.acceptKeyword("EXCLUSIVE"):
			s.Op = BeginExclusive
		default:
			p.acceptKeyword("DEFERRED")
		}
		p.transOpt()
		return s, nil
	case p.acceptKeyword("COMMIT"), p.acceptKeyword("END"):
		s.Op = Commit
		p.transOpt()
		return s, nil
	case p.acceptKeyword("ROLLBACK"):
		p.transOpt()
		if !p.acceptKeyword("TO") {
			s.Op = Rollback
			return s, nil
		}
		s.Op = RollbackTo
		p.acceptKeyword("SAVEPOINT")
	case p.acceptKeyword("SAVEPOINT"):
		s.Op = Savepoint
	case p.acceptKeyword("RELEASE"):
		s.Op = Release
		p.acceptKeyword("SAVEPOINT")
	}
	if !p.isNm(p.pos) {
		return nil, p.syntaxError()
	}
	s.Name = p.next().Text
	return s, nil
}

// transOpt is trans_opt: TRANSACTION and a name, which means nothing.
func (p *parser) transOpt() {
	if p.acceptKeyword("TRANSACTION") && p.isNm(p.pos) {
		p.pos++
	}
}
