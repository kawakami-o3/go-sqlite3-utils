package parse

import "strings"

// The keyword classes below come from sqlite3 3.54.1's keyword table
// (zKWText / aKWCode) and its parser's fallback table (yyFallback), read
// from sqlite3.c and listed here as generated, not chosen.
type kwClass int

const (
	notKeyword kwClass = iota
	// kwFallback keywords fall back to ID: in a state of the parser where
	// the keyword itself has no action, it is read as an identifier.
	kwFallback
	kwJoin     // JOIN_KW: usable as a name (nm, idj) but not as a bare alias
	kwIndexed  // INDEXED: likewise
	kwWindow   // WINDOW, OVER, FILTER: keywords only in context (see class)
	kwReserved // no fallback: never an identifier
)

var keywords = map[string]kwClass{
	"ABORT":             kwFallback,
	"ACTION":            kwFallback,
	"ADD":               kwReserved,
	"AFTER":             kwFallback,
	"ALL":               kwReserved,
	"ALTER":             kwReserved,
	"ALWAYS":            kwFallback,
	"ANALYZE":           kwFallback,
	"AND":               kwReserved,
	"AS":                kwReserved,
	"ASC":               kwFallback,
	"ATTACH":            kwFallback,
	"AUTOINCREMENT":     kwReserved,
	"BEFORE":            kwFallback,
	"BEGIN":             kwFallback,
	"BETWEEN":           kwReserved,
	"BY":                kwFallback,
	"CASCADE":           kwFallback,
	"CASE":              kwReserved,
	"CAST":              kwFallback,
	"CHECK":             kwReserved,
	"COLLATE":           kwReserved,
	"COLUMN":            kwFallback,
	"COMMIT":            kwReserved,
	"CONFLICT":          kwFallback,
	"CONSTRAINT":        kwReserved,
	"CREATE":            kwReserved,
	"CROSS":             kwJoin,
	"CURRENT":           kwFallback,
	"CURRENT_DATE":      kwFallback,
	"CURRENT_TIME":      kwFallback,
	"CURRENT_TIMESTAMP": kwFallback,
	"DATABASE":          kwFallback,
	"DEFAULT":           kwReserved,
	"DEFERRABLE":        kwReserved,
	"DEFERRED":          kwFallback,
	"DELETE":            kwReserved,
	"DESC":              kwFallback,
	"DETACH":            kwFallback,
	"DISTINCT":          kwReserved,
	"DO":                kwFallback,
	"DROP":              kwReserved,
	"EACH":              kwFallback,
	"ELSE":              kwReserved,
	"END":               kwFallback,
	"ESCAPE":            kwReserved,
	"EXCEPT":            kwReserved,
	"EXCLUDE":           kwFallback,
	"EXCLUSIVE":         kwFallback,
	"EXISTS":            kwReserved,
	"EXPLAIN":           kwFallback,
	"FAIL":              kwFallback,
	"FILTER":            kwWindow,
	"FIRST":             kwFallback,
	"FOLLOWING":         kwFallback,
	"FOR":               kwFallback,
	"FOREIGN":           kwReserved,
	"FROM":              kwReserved,
	"FULL":              kwJoin,
	"GENERATED":         kwFallback,
	"GLOB":              kwFallback,
	"GROUP":             kwReserved,
	"GROUPS":            kwFallback,
	"HAVING":            kwReserved,
	"IF":                kwFallback,
	"IGNORE":            kwFallback,
	"IMMEDIATE":         kwFallback,
	"IN":                kwReserved,
	"INDEX":             kwReserved,
	"INDEXED":           kwIndexed,
	"INITIALLY":         kwFallback,
	"INNER":             kwJoin,
	"INSERT":            kwReserved,
	"INSTEAD":           kwFallback,
	"INTERSECT":         kwReserved,
	"INTO":              kwReserved,
	"IS":                kwReserved,
	"ISNULL":            kwReserved,
	"JOIN":              kwReserved,
	"KEY":               kwFallback,
	"LAST":              kwFallback,
	"LEFT":              kwJoin,
	"LIKE":              kwFallback,
	"LIMIT":             kwReserved,
	"MATCH":             kwFallback,
	"MATERIALIZED":      kwFallback,
	"NATURAL":           kwJoin,
	"NO":                kwFallback,
	"NOT":               kwReserved,
	"NOTHING":           kwReserved,
	"NOTNULL":           kwReserved,
	"NULL":              kwReserved,
	"NULLS":             kwFallback,
	"OF":                kwFallback,
	"OFFSET":            kwFallback,
	"ON":                kwReserved,
	"OR":                kwReserved,
	"ORDER":             kwReserved,
	"OTHERS":            kwFallback,
	"OUTER":             kwJoin,
	"OVER":              kwWindow,
	"PARTITION":         kwFallback,
	"PLAN":              kwFallback,
	"PRAGMA":            kwFallback,
	"PRECEDING":         kwFallback,
	"PRIMARY":           kwReserved,
	"QUERY":             kwFallback,
	"RAISE":             kwFallback,
	"RANGE":             kwFallback,
	"RECURSIVE":         kwFallback,
	"REFERENCES":        kwReserved,
	"REGEXP":            kwFallback,
	"REINDEX":           kwFallback,
	"RELEASE":           kwFallback,
	"RENAME":            kwFallback,
	"REPLACE":           kwFallback,
	"RESTRICT":          kwFallback,
	"RETURNING":         kwReserved,
	"RIGHT":             kwJoin,
	"ROLLBACK":          kwFallback,
	"ROW":               kwFallback,
	"ROWS":              kwFallback,
	"SAVEPOINT":         kwFallback,
	"SELECT":            kwReserved,
	"SET":               kwReserved,
	"TABLE":             kwReserved,
	"TEMP":              kwFallback,
	"TEMPORARY":         kwFallback,
	"THEN":              kwReserved,
	"TIES":              kwFallback,
	"TO":                kwReserved,
	"TRANSACTION":       kwReserved,
	"TRIGGER":           kwFallback,
	"UNBOUNDED":         kwFallback,
	"UNION":             kwReserved,
	"UNIQUE":            kwReserved,
	"UPDATE":            kwReserved,
	"USING":             kwReserved,
	"VACUUM":            kwFallback,
	"VALUES":            kwReserved,
	"VIEW":              kwFallback,
	"VIRTUAL":           kwFallback,
	"WHEN":              kwReserved,
	"WHERE":             kwReserved,
	"WINDOW":            kwWindow,
	"WITH":              kwFallback,
	"WITHOUT":           kwFallback,
}

func isIDLike(t Token, c kwClass) bool {
	return t.Kind == Quoted || t.Kind == String || t.Kind == Ident && (c == notKeyword || c == kwFallback || c == kwJoin)
}

// class is the keyword class of token i. WINDOW, OVER and FILTER are
// classified as sqlite3's tokenizer does (analyzeWindowKeyword,
// analyzeOverKeyword, analyzeFilterKeyword): WINDOW is a keyword only
// before "name AS", OVER only after ")" and before "(" or a name, FILTER
// only after ")" and before "("; otherwise they are identifiers.
func (p *parser) class(i int) kwClass {
	t := p.toks[i]
	if t.Kind != Ident {
		return notKeyword
	}
	c := keywords[strings.ToUpper(t.Text)]
	if c != kwWindow {
		return c
	}
	next := func(j int) Token {
		if j < len(p.toks) {
			return p.toks[j]
		}
		return Token{Kind: EOF}
	}
	idLike := func(j int) bool {
		n := next(j)
		if n.Kind != Ident {
			return isIDLike(n, notKeyword)
		}
		k := keywords[strings.ToUpper(n.Text)]
		return k == notKeyword || k == kwFallback || k == kwJoin || k == kwWindow &&
			!strings.EqualFold(n.Text, "FILTER")
	}
	prevRP := i > 0 && p.toks[i-1].Kind == Punct && p.toks[i-1].Text == ")"
	lp := func(j int) bool { n := next(j); return n.Kind == Punct && n.Text == "(" }
	switch strings.ToUpper(t.Text) {
	case "WINDOW":
		if idLike(i+1) && next(i+2).Keyword("AS") {
			return kwReserved
		}
	case "OVER":
		if prevRP && (lp(i+1) || idLike(i+1)) {
			return kwReserved
		}
	case "FILTER":
		if prevRP && lp(i+1) {
			return kwReserved
		}
	}
	return notKeyword
}

// isNm reports whether token i can be read as nm (ID, INDEXED, JOIN_KW or
// STRING; keywords that fall back to ID count as ID).
func (p *parser) isNm(i int) bool {
	c := p.class(i)
	return isIDLike(p.toks[i], c) || c == kwIndexed
}

// isIds reports whether token i can be read as ids (ID or STRING), the
// form of an alias written without AS.
func (p *parser) isIds(i int) bool {
	c := p.class(i)
	t := p.toks[i]
	return t.Kind == Quoted || t.Kind == String || t.Kind == Ident && (c == notKeyword || c == kwFallback)
}
