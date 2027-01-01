package compile

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/function"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/sql/parse"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/vdbe"
)

// function is the TK_FUNCTION case of resolveExprStep. A non-nil result
// stops the walk: the call is refused at once, as the errors it may make
// are not known.
func (r *resolver) function(e *parse.Expr) error {
	def, ok, exists := function.Find(e.Text, len(e.List))
	if ok && (def.Kind == function.Shell || def.Kind == function.Unsafe && r.c.inView) {
		r.unsup = fmt.Errorf("unsupported: function %s", e.Text)
		r.last = r.unsup
		return r.last
	}
	fail := func(format string) { r.last = fmt.Errorf(format, e.Text) }
	if ok && parse.EqualName(e.Text, "likelihood") && !r.laterRow && !isProbability(e.List[1]) {
		fail("second argument to %s() must be a constant between 0.0 and 1.0")
	}
	if ok && def.Kind == function.Direct && r.c.inView {
		fail("unsafe use of %s()")
	}
	agg := ok && (def.Kind == function.Aggregate || def.Kind == function.Unsafe)
	switch {
	case ok && def.Kind == function.Window:
		fail("misuse of window function %s()")
	case agg && !r.allowAgg:
		fail("misuse of aggregate function %s()")
		agg = false
	case !exists || ok && def.Kind == function.Internal:
		fail("no such function: %s")
	case !ok:
		fail("wrong number of arguments to function %s()")
	default:
		known := vdbe.FindAggregate(parse.FoldName(e.Text)) != nil
		if !agg {
			known = (parse.EqualName(e.Text, "like") || parse.EqualName(e.Text, "glob")) && e.Flags&parse.FlagDistinct == 0
		}
		if !known {
			r.c.refuseFunction(e.Text)
		}
	}
	allowed := r.allowAgg
	if agg {
		// An aggregate may not be an argument of another.
		e.Flags |= parse.FlagAgg
		r.allowAgg = false
	}
	// sqlite3WalkExprList stops at the first argument that aborts.
	for _, x := range e.List {
		if r.walk(x) != nil {
			break
		}
	}
	r.allowAgg = allowed
	if agg {
		r.ownAgg(e)
	}
	if r.unsup != nil {
		return r.unsup
	}
	return nil
}

// ownAgg finds the query that the call e of an aggregate belongs to: the
// innermost one whose table it reads, or the one it is in if it reads none.
func (r *resolver) ownAgg(e *parse.Expr) {
	owner := r
	e.AggDepth = 0
	if !r.c.readBy(e) {
		depth := 0
		for o := r.c.outer; o != nil; o = o.next {
			depth += 1 + o.nested
			if o.readBy(e) {
				owner, e.AggDepth = o.r, depth
				break
			}
		}
	}
	owner.hasAgg = true
	switch parse.FoldName(e.Text) {
	case "count":
	case "min", "max":
		owner.minMaxAgg = true
	default:
		owner.orderAgg = true
	}
}

// readBy reports whether e reads one of the tables of s.
func (s *scope) readBy(e *parse.Expr) bool {
	return slices.ContainsFunc(s.sources(), func(src *source) bool { return readsCursor(e, src.cur) })
}

// isProbability is whether exprProbability takes e: a literal with a
// decimal point or an exponent, up to 1.0.
func isProbability(e *parse.Expr) bool {
	if e.Op != parse.OpFloat {
		return false
	}
	v, err := strconv.ParseFloat(e.Text, 64)
	return err == nil && v <= 1
}

// eachAgg calls f with each call of an aggregate in e.
func eachAgg(e *parse.Expr, f func(*parse.Expr)) {
	if e == nil {
		return
	}
	if e.Op == parse.OpFunction && e.Flags&parse.FlagAgg != 0 {
		f(e)
	}
	eachAgg(e.Left, f)
	eachAgg(e.Right, f)
	for _, x := range e.List {
		eachAgg(x, f)
	}
}

// dropsAgg reports whether e has an AND or OR that is coded without one of
// its operands (sqlite3ExprSimplifiedAndOr) and calls an aggregate.
func dropsAgg(e *parse.Expr) bool {
	if e == nil {
		return false
	}
	if simplifiedAndOr(e) != e && hasAgg(e) {
		return true
	}
	return dropsAgg(e.Left) || dropsAgg(e.Right) || slices.ContainsFunc(e.List, dropsAgg)
}

// hasAgg reports whether e calls an aggregate, not looking into subqueries.
func hasAgg(e *parse.Expr) bool {
	found := false
	eachAgg(e, func(*parse.Expr) { found = true })
	return found
}

// needsCollation is SQLITE_FUNC_NEEDCOLL.
func needsCollation(e *parse.Expr) bool {
	switch parse.FoldName(e.Text) {
	case "min", "max", "nullif":
		return true
	}
	return false
}
