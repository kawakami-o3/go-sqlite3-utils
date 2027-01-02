package compile

import (
	"fmt"
	"slices"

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
	if ok && inlineFunc(parse.FoldName(e.Text)) == inlineLikely {
		e.Flags |= parse.FlagUnlikely
	}
	if r.self {
		// A wrong call, which the definition of an index has only in a
		// file made by hand or with functions of its own, and one not
		// implemented are found as it is coded.
		e.Flags |= parse.FlagPure
		for _, x := range e.List {
			if r.walk(x) != nil {
				break
			}
		}
		return nil
	}
	fail := func(format string) { r.last = fmt.Errorf(format, e.Text) }
	if ok && parse.EqualName(e.Text, "likelihood") && !r.laterRow && !parse.IsProbability(e.List[1]) {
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
		if agg && vdbe.FindAggregate(parse.FoldName(e.Text)) == nil || !agg && !runnable(e) {
			r.c.refuseFunction(e.Text)
		}
	}
	if ok && (function.ReadsSubtype(e.Text) || e.Has(parse.FlagSubtypeArg)) {
		markSubtypeArgs(e.List)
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

// funcCollation is the collation a call with the arguments args compares
// them by.
func (c *compiler) funcCollation(args []*parse.Expr) vdbe.Collation {
	for _, x := range args {
		if k := c.collSeq(x); k.name != "" {
			coll, _ := lookupCollation(k.name)
			return coll
		}
	}
	return vdbe.Binary
}

// Functions that are coded without a call (SQLITE_FUNC_INLINE).
const (
	inlineCoalesce = iota + 1
	inlineIif
	inlineLikely
)

// inlineFunc is which of them the function called name, in lower case, is, or 0.
func inlineFunc(name string) int {
	switch name {
	case "coalesce", "ifnull":
		return inlineCoalesce
	case "iif", "if":
		return inlineIif
	case "likely", "unlikely", "likelihood":
		return inlineLikely
	}
	return 0
}

// runnable reports whether the scalar function that e calls is implemented.
func runnable(e *parse.Expr) bool {
	name := parse.FoldName(e.Text)
	return inlineFunc(name) != 0 || vdbe.FindFunc(name, len(e.List)) != nil
}

// checkFunction reports whether the call e of a scalar function can be coded.
// A call that is not resolved, as it is in a DEFAULT, may be wrong.
func (c *compiler) checkFunction(e *parse.Expr) bool {
	def, ok, _ := function.Find(e.Text, len(e.List))
	switch {
	case !ok || def.Kind == function.Aggregate || def.Kind == function.Window || def.Kind == function.Internal:
		c.fail(fmt.Errorf("unknown function: %s()", e.Text))
		return false
	case !runnable(e):
		c.refuseFunction(e.Text)
	}
	return true
}

// markSubtypeArgs is resolveSetExprSubtypeArg: the subtypes of list are read.
func markSubtypeArgs(list []*parse.Expr) {
	for _, e := range list {
		for e.Flags |= parse.FlagSubtypeArg; e.Op == parse.OpUPlus; e.Flags |= parse.FlagSubtypeArg {
			e = e.Left
		}
		if q, ok := e.Query.(*query); ok && e.Op == parse.OpSelect {
			for _, rc := range q.cols {
				markSubtypeArgs([]*parse.Expr{rc.Expr})
			}
		}
	}
}

// canReturnSubtype is sqlite3ExprCanReturnSubtype: whether the value of e may
// have a subtype, which marks a text as JSON.
func canReturnSubtype(e *parse.Expr) bool {
	if e == nil {
		return false
	}
	switch e.Op {
	case parse.OpFunction:
		if function.ResultSubtype(e.Text) {
			return true
		}
	case parse.OpCase, parse.OpUPlus, parse.OpCollate, parse.OpCast:
	default:
		return false
	}
	return canReturnSubtype(e.Left) || canReturnSubtype(e.Right) || slices.ContainsFunc(e.List, canReturnSubtype)
}
