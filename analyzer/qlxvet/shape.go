package qlxvet

// Shape checks: mistakes that render rejects (ErrShape, ErrScope) but that are
// visible in the source, so they can be reported at build time. Every check
// follows two rules.
//
//  1. A finding about something that is *present* (a column assigned twice,
//     Limit together with FetchFirst) holds for any chain, however it is built.
//  2. A finding about something that is *absent* (an UPDATE with no Set) holds
//     only when the chain is handed straight to something (an argument, a
//     composite literal, a return from a function whose result is the
//     Statement interface). A chain assigned to a variable, or returned as a
//     builder, may be completed later, so it is left alone, exactly like V002.
//
// Anything the analyzer cannot resolve (spread arguments, helper functions that
// build assignments, aliased tables) makes a check stay silent, never guess.

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// V012 missing part, V013 contradictory or duplicated parts, V014 group by
// coverage, V015 EXPLAIN option rules, V016 lock scope, V017 CTE SEARCH/CYCLE.

func spread(call *ast.CallExpr) bool { return call.Ellipsis.IsValid() }

// noArgs reports a call that certainly passes nothing to its variadic tail.
func noArgs(call *ast.CallExpr) bool { return len(call.Args) == 0 && !spread(call) }

// builderParamTypes are concrete QLX builder types whose mandatory clauses
// (rows, Where, Set, When) may still be added by a helper or executor such as
// pgxexec.InsertMany, pgxexec.InsertManyReturning or a custom wrapper.
var builderParamTypes = map[string]bool{
	"InsertQuery": true, "UpdateQuery": true, "DeleteQuery": true, "MergeQuery": true,
}

// paramIsBuilder reports whether call is passed into a parameter typed as one
// of the concrete QLX builder types (not Statement, Query or any).
func (c *checker) paramIsBuilder(parent *ast.CallExpr, arg ast.Expr) bool {
	idx := -1
	for i, a := range parent.Args {
		if ast.Unparen(a) == arg {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false
	}
	sig, ok := c.pass.TypesInfo.TypeOf(parent.Fun).(*types.Signature)
	if !ok || sig.Params().Len() == 0 {
		return false
	}
	pIdx := idx
	if sig.Variadic() && pIdx >= sig.Params().Len()-1 {
		pIdx = sig.Params().Len() - 1
	}
	if pIdx >= sig.Params().Len() {
		return false
	}
	pt := sig.Params().At(pIdx).Type()
	if sig.Variadic() && idx >= sig.Params().Len()-1 {
		if sl, ok := pt.(*types.Slice); ok {
			pt = sl.Elem()
		}
	}
	n, ok := types.Unalias(pt).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == qlxPath && builderParamTypes[n.Obj().Name()]
}

// handedOn reports whether call, the outermost call of a chain, is passed on
// as an argument, returned, or stored in a composite literal: the situations
// where nothing can be added to it afterwards. Passing a builder to a function
// whose parameter is that concrete builder type (e.g. InsertMany(base InsertQuery))
// is not considered complete because the callee may add the missing clause.
func (c *checker) handedOn(call *ast.CallExpr, stack []ast.Node) bool {
	if len(stack) < 2 {
		return false
	}
	// Parentheses around the chain are transparent: use((q.Select(...)))
	// hands the chain over exactly like use(q.Select(...)).
	pi := len(stack) - 2
	for pi >= 0 {
		if _, ok := stack[pi].(*ast.ParenExpr); !ok {
			break
		}
		pi--
	}
	if pi < 0 {
		return false
	}
	switch parent := stack[pi].(type) {
	case *ast.CallExpr:
		for _, a := range parent.Args {
			if ast.Unparen(a) == ast.Expr(call) {
				return !c.paramIsBuilder(parent, ast.Expr(call))
			}
		}
		return false
	case *ast.ReturnStmt:
		return c.returnsStatement(call, parent, stack)
	case *ast.CompositeLit, *ast.KeyValueExpr:
		return c.compositeEltAcceptsCompleted(call, pi, stack)
	}
	return false
}

func (c *checker) compositeEltAcceptsCompleted(call *ast.CallExpr, pi int, stack []ast.Node) bool {
	var cl *ast.CompositeLit
	for i := pi; i >= 0; i-- {
		if x, ok := stack[i].(*ast.CompositeLit); ok {
			cl = x
			break
		}
		if _, ok := stack[i].(*ast.KeyValueExpr); ok {
			continue
		}
		break
	}
	if cl == nil {
		return true
	}
	t := c.exprType(cl)
	if t == nil {
		return true
	}
	switch u := t.Underlying().(type) {
	case *types.Slice:
		return !isConcreteQueryType(u.Elem())
	case *types.Array:
		return !isConcreteQueryType(u.Elem())
	case *types.Map:
		return !isConcreteQueryType(u.Elem())
	case *types.Struct:
		if kv, ok := stack[pi].(*ast.KeyValueExpr); ok {
			kname := keyName(kv.Key)
			for i := 0; i < u.NumFields(); i++ {
				if u.Field(i).Name() == kname {
					return !isConcreteQueryType(u.Field(i).Type())
				}
			}
		} else {
			for i, elt := range cl.Elts {
				if ast.Unparen(elt) == ast.Expr(call) && i < u.NumFields() {
					return !isConcreteQueryType(u.Field(i).Type())
				}
			}
		}
	}
	return true
}

// returnsStatement reports whether a return hands the chain over for good:
// the function's result is the Statement interface, which nothing can be added
// to. A helper that returns the builder itself (SelectQuery, UpdateQuery,
// TableFunc, ...) leaves the rest of the chain to its caller, so it is not
// judged here. When the result type cannot be read from the source, the answer
// is no: the check stays silent.
func (c *checker) returnsStatement(call *ast.CallExpr, ret *ast.ReturnStmt, stack []ast.Node) bool {
	idx := -1
	for i, r := range ret.Results {
		if ast.Unparen(r) == ast.Expr(call) {
			idx = i
		}
	}
	if idx < 0 {
		return false
	}
	var results *ast.FieldList
	for i := len(stack) - 1; i >= 0 && results == nil; i-- {
		switch f := stack[i].(type) {
		case *ast.FuncDecl:
			results = f.Type.Results
			i = -1
		case *ast.FuncLit:
			results = f.Type.Results
			i = -1
		}
		if i == -1 {
			break
		}
	}
	if results == nil {
		return false
	}
	n := 0
	for _, f := range results.List {
		w := len(f.Names)
		if w == 0 {
			w = 1
		}
		if idx < n+w {
			if t := c.pass.TypesInfo.TypeOf(f.Type); t != nil {
				return isNamed(t, "Statement")
			}
			switch t := f.Type.(type) {
			case *ast.SelectorExpr:
				return t.Sel.Name == "Statement"
			case *ast.Ident:
				return t.Name == "Statement"
			}
			return false
		}
		n += w
	}
	return false
}

// insideQLXCall reports whether an enclosing call belongs to QLX (or
// pgxexec.Exists), so the query may be a subquery whose scope includes the
// outer query's tables.
func (c *checker) insideQLXCall(stack []ast.Node) bool {
	for i := len(stack) - 2; i >= 0; i-- {
		if ce, ok := stack[i].(*ast.CallExpr); ok {
			if fn := c.callee(ce); fn != nil {
				sig, _ := fn.Type().(*types.Signature)
				if sig != nil && sig.Recv() == nil {
					switch fn.Name() {
					case "Render", "SQL", "Resolve", "Explain", "Prepare", "Tagged", "Register":
						continue
					}
				}
				return true
			}
			if c.pgxexecExistsFromIdx(ce) >= 0 {
				return true
			}
		}
	}
	return false
}

func findLinks(ls []link, name string) []link {
	var out []link
	for _, l := range ls {
		if l.name == name {
			out = append(out, l)
		}
	}
	return out
}

// assignTarget is one recognised assignment target: the column it writes and
// whether it is a subscript (an element or a slice). cond marks a ToIf
// assignment whose option is not visibly set (not a qt.Of(...) literal):
// whether it reaches the statement depends on the option value at run time,
// which static analysis cannot evaluate, so the duplicate and subscript
// checks ignore it (the renderer filters unset options and refuses a real
// duplicate when built).
type assignTarget struct {
	col     string
	display string
	sub     bool
	cond    bool // conditional ToIf: presence at run time is not certain
}

// parentCall returns the enclosing CallExpr in stack, skipping ParenExprs.
func parentCall(stack []ast.Node) (*ast.CallExpr, bool) {
	for i := len(stack) - 2; i >= 0; i-- {
		if _, ok := stack[i].(*ast.ParenExpr); ok {
			continue
		}
		c, ok := stack[i].(*ast.CallExpr)
		return c, ok
	}
	return nil, false
}

// isQtOfCall reports whether e is a qt.Of(...) call: the option it builds
// is certainly set, so a ToIf over it is an unconditional assignment.
// (callee() only resolves the qlx package, so resolve qt directly.)
func (c *checker) isQtOfCall(e ast.Expr) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	id := callIdent(call)
	if id == nil || id.Name != "Of" {
		return false
	}
	fn, _ := c.pass.TypesInfo.Uses[id].(*types.Func)
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == qtPath
}

// assignTargets returns one target per recognisable assignment (Col.To, ToX,
// ToDefault, ToNull, ToIf, ToOrDefault, or the array forms
// Col.At(i).To..., Col.Slice(i, j).To...) in args, and whether every argument
// was recognised.
func (c *checker) assignTargets(args []ast.Expr) (ts []assignTarget, all bool) {
	all = true
	for _, a := range args {
		call, ok := ast.Unparen(a).(*ast.CallExpr)
		if !ok {
			all = false
			continue
		}
		sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok || c.callee(call) == nil {
			all = false
			continue
		}
		switch sel.Sel.Name {
		case "To", "ToX", "ToDefault", "ToNull", "ToIf", "ToOrDefault":
			col, display, sub := c.assignCol(sel.X)
			cond := sel.Sel.Name == "ToIf" && (len(call.Args) == 0 || !c.isQtOfCall(call.Args[0]))
			ts = append(ts, assignTarget{col: col, display: display, sub: sub, cond: cond})
		default:
			all = false
		}
	}
	return ts, all
}

// unwrapSubscript unwraps At/Slice subscript calls from a column expression.
func unwrapSubscript(e ast.Expr) (ast.Expr, bool) {
	sub := false
	cur := ast.Unparen(e)
	for {
		call, ok := cur.(*ast.CallExpr)
		if !ok {
			return cur, sub
		}
		sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "At" && sel.Sel.Name != "Slice") {
			return cur, sub
		}
		sub = true
		cur = ast.Unparen(sel.X)
	}
}

// assignCol reduces an assignment target to a canonical column key (handling
// table copies/aliases consistently), its display string, and whether it is subscripted.
func (c *checker) assignCol(e ast.Expr) (key, display string, sub bool) {
	base, sub := unwrapSubscript(e)
	display = types.ExprString(base)
	if sel := c.resolveColSel(base, 0); sel != nil && c.isFieldSel(sel) {
		if tv := c.tableVar(sel.X); tv != nil {
			pkg := ""
			if tv.Pkg() != nil {
				pkg = tv.Pkg().Path() + "."
			}
			return pkg + tv.Name() + "." + sel.Sel.Name, display, sub
		}
	}
	return display, display, sub
}

// firstAssignConflict is PostgreSQL's "multiple assignments to same column":
// a column may be assigned once as a whole, or several times by subscript, but
// the two cannot mix. Conditional (ToIf) targets are skipped: the renderer
// drops them when the option is unset, and whether it is set is a run-time
// fact the analyzer cannot see.
func firstAssignConflict(ts []assignTarget) string {
	type state struct{ whole, sub bool }
	seen := map[string]state{}
	for _, t := range ts {
		if t.cond {
			continue
		}
		s := seen[t.col]
		if t.sub {
			if s.whole {
				return t.display
			}
			s.sub = true
		} else {
			if s.whole || s.sub {
				return t.display
			}
			s.whole = true
		}
		seen[t.col] = s
	}
	return ""
}

// firstSubscript is the first target that writes an element or a slice: an
// INSERT row cannot express it (PostgreSQL has no subscript in an INSERT
// column list), so the renderer refuses it. Conditional (ToIf) subscripts
// are skipped for the same reason as in firstAssignConflict.
func firstSubscript(ts []assignTarget) string {
	for _, t := range ts {
		if t.sub && !t.cond {
			return t.display
		}
	}
	return ""
}

// targetCols is the column names of assignment targets, for comparisons that
// only care about which columns a row touches.
func targetCols(ts []assignTarget) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.col
	}
	return out
}

func firstDup(keys []string) string {
	seen := map[string]bool{}
	for _, k := range keys {
		if seen[k] {
			return k
		}
		seen[k] = true
	}
	return ""
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	m := map[string]int{}
	for _, k := range a {
		m[k]++
	}
	for _, k := range b {
		m[k]--
	}
	for _, n := range m {
		if n != 0 {
			return false
		}
	}
	return true
}

// outWidth is the number of columns a query expression produces, when it is
// written as Select(a, b, ...) or a set operation over such selects.
func (c *checker) outWidth(e ast.Expr) (int, bool) {
	return c.outWidthDepth(e, 0)
}

var setOpNames = map[string]bool{
	"Union": true, "UnionAll": true,
	"Intersect": true, "IntersectAll": true,
	"Except": true, "ExceptAll": true,
}

func (c *checker) setOpOperands(call *ast.CallExpr, fn *types.Func) (op string, left, right ast.Expr, ok bool) {
	if fn == nil || !setOpNames[fn.Name()] {
		return "", nil, nil, false
	}
	sig, _ := fn.Type().(*types.Signature)
	if sig == nil {
		return "", nil, nil, false
	}
	if sig.Recv() == nil && isFunc(fn, fn.Name()) && len(call.Args) == 2 && !spread(call) {
		return fn.Name(), call.Args[0], call.Args[1], true
	}
	if sig.Recv() != nil && len(call.Args) == 1 && !spread(call) {
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
			return fn.Name(), sel.X, call.Args[0], true
		}
	}
	return "", nil, nil, false
}

func (c *checker) outWidthDepth(e ast.Expr, depth int) (int, bool) {
	if depth > 4 || e == nil {
		return 0, false
	}
	qc := c.resolveQueryExpr(e, 0)
	if qc.kind == "SelectExists" {
		return 1, true
	}
	if qc.kind == "Select" && qc.root != nil {
		if spread(qc.root) {
			if items, ok := c.resolveColsFactItems(qc.root, qc.links); ok {
				return len(items), true
			}
			if args, ok := c.resolveColsSelect(qc.root); ok {
				return len(args), true
			}
			return 0, false
		}
		return len(qc.root.Args), true
	}
	if id := identOf(e); id != nil {
		if obj := c.pass.TypesInfo.Uses[id]; obj != nil && obj.Pkg() != nil && obj.Pkg() != c.pass.Pkg {
			var sf SelectFact
			if c.pass.ImportObjectFact(obj, &sf) {
				return len(sf.Items), true
			}
			var qf QueryFact
			if c.pass.ImportObjectFact(obj, &qf) && len(qf.Items) > 0 {
				return len(qf.Items), true
			}
		}
	}
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return 0, false
	}
	root, _ := chain(call)
	fn := c.callee(root)
	if _, left, _, ok := c.setOpOperands(root, fn); ok {
		return c.outWidthDepth(left, depth+1)
	}
	if fn == nil {
		if hf := c.anyCallee(root); hf != nil && hf.Pkg() != nil && hf.Pkg() != c.pass.Pkg {
			var sf SelectFact
			if c.pass.ImportObjectFact(hf.Origin(), &sf) {
				return len(sf.Items), true
			}
			var qf QueryFact
			if c.pass.ImportObjectFact(hf.Origin(), &qf) && len(qf.Items) > 0 {
				return len(qf.Items), true
			}
		}
	}
	return 0, false
}

func (c *checker) exactOutName(e ast.Expr) (string, bool) {
	return c.exactOutNameDepth(e, 0)
}

func (c *checker) exactOutNameDepth(e ast.Expr, depth int) (string, bool) {
	if depth > 4 || e == nil {
		return "", false
	}
	e = ast.Unparen(e)
	if sel := c.resolveColSel(e, 0); sel != nil {
		if v := c.tableVar(sel.X); v != nil {
			if n, ok := types.Unalias(v.Type()).(*types.Named); ok {
				var tf TableFact
				if c.pass.ImportObjectFact(n.Obj(), &tf) {
					if col := tf.Cols[sel.Sel.Name]; col != "" {
						return col, true
					}
				}
			}
		}
	}
	switch x := e.(type) {
	case *ast.Ident:
		if v, ok := c.pass.TypesInfo.Uses[x].(*types.Var); ok {
			init := c.singleInit(v)
			if init == nil && !c.selReassigned(v) {
				init = c.pkgVarInit(v)
			}
			if init != nil {
				return c.exactOutNameDepth(init, depth+1)
			}
		}
	case *ast.CallExpr:
		if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "As" && len(x.Args) == 1 && c.callee(x) != nil {
			return c.constString(x.Args[0])
		}
		if fn := c.callee(x); fn != nil {
			if isFunc(fn, "NewField") && len(x.Args) == 1 {
				return c.constString(x.Args[0])
			}
			if (isFunc(fn, "Ref") || isFunc(fn, "RefNum") || isFunc(fn, "RefText") || isFunc(fn, "RefTime") || isFunc(fn, "RefDate") || isFunc(fn, "RefBool")) && len(x.Args) == 2 {
				return c.exactOutNameDepth(x.Args[1], depth+1)
			}
			t := c.exprType(x)
			if isNamed(t, "Expr") || isNamed(t, "AggExpr") || isNamed(t, "BoolExpr") || isNamed(t, "WinExpr") {
				return "", true
			}
		}
	}
	return "", false
}

func (c *checker) singleSelectOutName(qExpr ast.Expr) (string, bool) {
	qc := c.resolveQueryExpr(qExpr, 0)
	if qc.kind == "SelectExists" {
		return "exists", true
	}
	if qc.kind != "Select" || qc.root == nil {
		return "", false
	}
	args := qc.root.Args
	if spread(qc.root) {
		var ok bool
		args, ok = c.resolveColsSelect(qc.root)
		if !ok {
			return "", false
		}
	}
	if len(args) != 1 {
		return "", false
	}
	return c.exactOutName(args[0])
}

var joinMethods = map[string]bool{
	"Join": true, "LeftJoin": true, "RightJoin": true, "FullJoin": true, "CrossJoin": true,
	"NaturalJoin": true, "NaturalLeftJoin": true, "NaturalRightJoin": true, "NaturalFullJoin": true,
}

// shapeChain checks one complete method chain.
func (c *checker) shapeChain(call *ast.CallExpr, stack []ast.Node) {
	qc := c.resolveQueryChain(call)
	if qc.kind == "" {
		root, links := chain(call)
		fn := c.callee(root)
		switch {
		case isFunc(fn, "DeclareCursor"):
			if hasLink(links, "Scroll", "WithHold") && len(root.Args) >= 2 {
				qcArg := c.resolveQueryExpr(root.Args[1], 0)
				for _, l := range qcArg.links {
					if kw, ok := lockClause[l.name]; ok {
						c.report(l.call, "V028", kw+" is not allowed in a SCROLL or WITH HOLD cursor")
					}
				}
			}
		case isFunc(fn, "CountAll"):
			for _, l := range append(findLinks(links, "Distinct"), findLinks(links, "OrderBy")...) {
				c.report(l.call, "V013", "count(*) does not support "+l.name)
			}
		case isFunc(fn, "Case"):
			c.shapeCase(root, links)
		case isFunc(fn, "NewCTE"):
			for _, l := range links {
				switch l.name {
				case "SearchDepthFirst", "SearchBreadthFirst", "Cycle":
					c.report(l.call, "V017", l.name+" needs a recursive CTE: build it with Recursive or RecursiveDistinct, NewCTE makes an ordinary one")
				}
			}
		case isFunc(fn, "JSONArray"), isFunc(fn, "JSONArrayFrom"):
			if l := findLinks(links, "OrderBy"); len(l) > 0 {
				c.report(l[0].call, "V013", "OrderBy applies to JSONArrayAgg only, not "+fn.Name())
			}
		}
		return
	}
	complete := c.handedOn(call, stack) && !qc.condExt
	if qc.root == nil {
		// The head of the chain is not visible: only contradictions among
		// the visible links can be judged, never a missing part.
		switch qc.kind {
		case "Select":
			c.shapeSelectLinksOnly(qc.links)
		case "Update":
			c.shapeUpdate(nil, qc.links, false)
		case "InsertInto":
			c.shapeInsertLinksOnly(qc.links, false)
		case "Merge":
			c.shapeMerge(nil, qc.links, false)
		}
		return
	}
	switch qc.kind {
	case "Select":
		c.shapeSelect(qc.root, qc.links, complete, qc.condExt, stack)
	case "Update":
		c.shapeUpdate(qc.root, qc.links, complete)
	case "InsertInto":
		c.shapeInsert(qc.root, qc.links, complete)
	case "Merge":
		c.shapeMerge(qc.root, qc.links, complete)
	}
}

// shapeSelectLinksOnly is the part of shapeSelect that reads only the links:
// Limit with FetchFirst and Distinct with DistinctOn contradict each other
// however the head of the chain was built.
func (c *checker) shapeSelectLinksOnly(links []link) {
	if dLs := findLinks(links, "Distinct"); len(dLs) > 0 {
		for _, l := range findLinks(links, "DistinctOn") {
			if spread(l.call) {
				continue
			}
			if !noArgs(l.call) {
				dCall := dLs[0].call
				rel := []analysis.RelatedInformation{{Pos: dCall.Pos(), End: dCall.End(), Message: "Distinct called here"}}
				var fixes []analysis.SuggestedFix
				if len(dLs) == 1 && sameInlineChain(dCall, l.call) {
					if sel, ok := ast.Unparen(dCall.Fun).(*ast.SelectorExpr); ok {
						fixes = []analysis.SuggestedFix{{
							Message: "remove redundant Distinct()",
							TextEdits: []analysis.TextEdit{{
								Pos: sel.X.End(),
								End: dCall.End(),
							}},
						}}
					}
				}
				c.reportRich(l.call, "V013", "Distinct and DistinctOn cannot be combined: DistinctOn already deduplicates", rel, fixes)
				break
			}
		}
	}
	if lim, fetch := findLinks(links, "Limit"), findLinks(links, "FetchFirst"); len(lim) > 0 && len(fetch) > 0 {
		c.reportRich(fetch[0].call, "V013", "Limit and FetchFirst cannot be combined: use one of them",
			[]analysis.RelatedInformation{{Pos: lim[0].call.Pos(), End: lim[0].call.End(), Message: "Limit called here"}}, nil)
	}
	for _, l := range links {
		if l.name != "Using" || spread(l.call) {
			continue
		}
		if noArgs(l.call) {
			c.report(l.call, "V012", "Using needs at least one column name")
			continue
		}
		seen := make(map[string]ast.Expr, len(l.call.Args))
		for i, a := range l.call.Args {
			bl, ok := ast.Unparen(a).(*ast.BasicLit)
			if !ok || bl.Kind != token.STRING {
				continue
			}
			col, err := strconv.Unquote(bl.Value)
			if err != nil {
				continue
			}
			if col == "" {
				c.report(a, "V012", "Using column name cannot be empty")
				continue
			}
			if prev, dup := seen[col]; dup {
				rel := []analysis.RelatedInformation{{Pos: prev.Pos(), End: prev.End(), Message: "first occurrence of " + strconv.Quote(col)}}
				var fixes []analysis.SuggestedFix
				if i > 0 {
					fixes = []analysis.SuggestedFix{{
						Message: "remove duplicate column " + strconv.Quote(col),
						TextEdits: []analysis.TextEdit{{
							Pos: l.call.Args[i-1].End(),
							End: a.End(),
						}},
					}}
				}
				c.reportRich(a, "V013", "column "+col+" is listed twice in Using", rel, fixes)
				continue
			}
			seen[col] = a
		}
	}
}

func (c *checker) shapeSelect(root *ast.CallExpr, links []link, complete, condExt bool, stack []ast.Node) {
	if noArgs(root) {
		c.report(root, "V012", "Select with no item: SELECT needs at least one column or expression")
	}
	c.shapeSelectLinksOnly(links)
	if complete && hasLink(links, "Of", "NoWait", "SkipLocked") &&
		!hasLink(links, "ForUpdate", "ForNoKeyUpdate", "ForShare", "ForKeyShare") {
		l := findLinks(links, "Of")
		if len(l) == 0 {
			l = findLinks(links, "NoWait")
		}
		if len(l) == 0 {
			l = findLinks(links, "SkipLocked")
		}
		c.report(l[0].call, "V012", l[0].name+" needs a row-locking clause (ForUpdate, ForNoKeyUpdate, ForShare or ForKeyShare)")
	}
	if complete && hasLink(links, "WithTies") && !(hasLink(links, "FetchFirst") && hasLink(links, "OrderBy")) {
		c.report(findLinks(links, "WithTies")[0].call, "V013", "WithTies needs FetchFirst and OrderBy in the same query")
	}
	if complete && !hasLink(links, "From") {
		for _, l := range links {
			if joinMethods[l.name] {
				c.report(l.call, "V012", l.name+" without From: a join needs a first table")
				break
			}
		}
	}
	c.lockScope(links, stack)
	c.groupCoverage(root, links)
	if !condExt {
		c.lockConflicts(root, links)
	}
	c.distinctOrder(root, links)
}

// nonNullClasses are the Go types that cannot hold NULL when they are not
// wrapped in qt.Null; arrays, bytea and ranges are not in the list because nil
// or the Null flag is their NULL.
var nonNullClasses = map[string]bool{
	"bool": true, "int": true, "float": true, "string": true, "time": true, "id": true,
	"date": true, "interval": true, "timetz": true, "json": true, "inet": true, "uuid": true,
}

// nullAssign is V030: ToNull() on a column whose Go type cannot hold NULL. The
// server would answer 23502 (not_null_violation); the type of the column says
// so now.
func (c *checker) nullAssign(call *ast.CallExpr) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "ToNull" || len(call.Args) != 0 || c.callee(call) == nil {
		return
	}
	tv, ok := c.pass.TypesInfo.Types[sel.X]
	if !ok {
		return
	}
	v := valueType(tv.Type)
	if v == nil {
		return
	}
	if _, null := isNullType(v); null || !nonNullClasses[classOf(v)] {
		return
	}
	c.report(call, "V030", types.ExprString(ast.Unparen(sel.X))+" is declared NOT NULL (its Go type is "+types.TypeString(v, func(p *types.Package) string { return p.Name() })+", which cannot hold NULL): ToNull() would be rejected by the server with 23502")
}

var lockClause = map[string]string{
	"ForUpdate": "FOR UPDATE", "ForNoKeyUpdate": "FOR NO KEY UPDATE",
	"ForShare": "FOR SHARE", "ForKeyShare": "FOR KEY SHARE",
}

// lockConflicts is V028: PostgreSQL refuses a row-locking clause on a query
// that does not return rows of a table one to one: DISTINCT, GROUP BY, HAVING,
// aggregates, window functions, set operations, or locking the nullable side
// of an outer join.
func (c *checker) lockConflicts(root *ast.CallExpr, links []link) {
	var lock link
	for _, l := range links {
		if _, ok := lockClause[l.name]; ok {
			lock = l
			break
		}
	}
	if lock.call == nil {
		return
	}
	outer := c.outerTables(links)
	if len(outer) > 0 {
		ofs := findLinks(links, "Of")
		if len(ofs) == 0 {
			c.report(lock.call, "V028", lockClause[lock.name]+" cannot be applied to the nullable side of an outer join: specify .Of(...) with only non-nullable tables")
		} else {
			for _, of := range ofs {
				for _, a := range of.call.Args {
					if tv := c.tableVar(a); tv != nil && outer[tv] {
						c.report(a, "V028", lockClause[lock.name]+" OF cannot target "+types.ExprString(ast.Unparen(a))+" on the nullable side of an outer join")
					}
				}
			}
		}
	}
	hasExprAggOrWin := func(args []ast.Expr) string {
		found := ""
		for _, a := range args {
			c.walkOuter(a, func(n ast.Node) {
				if found != "" {
					return
				}
				e, ok := n.(ast.Expr)
				if !ok {
					return
				}
				if c.hasWindowMethod(e) || isNamed(c.exprType(e), "WinExpr") {
					found = "window functions"
					return
				}
				if ce, ok := e.(*ast.CallExpr); ok && c.isAggregateExpr(ce) {
					found = "aggregate functions"
				}
			})
			if found != "" {
				return found
			}
		}
		return ""
	}
	with := ""
	switch {
	case hasLink(links, "Union", "UnionAll", "Intersect", "IntersectAll", "Except", "ExceptAll"):
		with = "a set operation"
	case hasLink(links, "Distinct", "DistinctOn"):
		with = "DISTINCT clause"
	case hasLink(links, "GroupBy"):
		with = "GROUP BY clause"
	case hasLink(links, "Having"):
		with = "HAVING clause"
	case !spread(root):
		with = hasExprAggOrWin(root.Args)
	}
	if with == "" {
		for _, l := range findLinks(links, "OrderBy") {
			if spread(l.call) {
				continue
			}
			if with = hasExprAggOrWin(l.call.Args); with != "" {
				break
			}
		}
	}
	if with != "" {
		c.report(lock.call, "V028", lockClause[lock.name]+" is not allowed with "+with+": the server rejects it; lock the rows with a query of their own, or select from a locked subquery")
	}
}

var orderSuffix = map[string]bool{"Asc": true, "Desc": true, "NullsFirst": true, "NullsLast": true}

var nonDeterministicFuncs = map[string]bool{
	"Random": true, "RandomNormal": true, "GenRandomUUID": true, "UUIDv4": true, "UUIDv7": true,
	"ClockTimestamp": true, "StatementTimestamp": true, "TimeOfDay": true,
	"NextVal": true, "CurrVal": true, "SetVal": true,
}

// canonicalExprKey produces a structural key for comparing expressions between
// SELECT / DISTINCT ON / GROUP BY and ORDER BY. Returns ("", false) whenever
// an expression contains an unresolvable or non-deterministic component.
func (c *checker) canonicalExprKey(e ast.Expr) (string, bool) {
	return c.canonicalExprKeyDepth(e, 0)
}

func (c *checker) canonicalExprKeyDepth(e ast.Expr, depth int) (string, bool) {
	if depth > 8 || e == nil {
		return "", false
	}
	for {
		e = ast.Unparen(e)
		call, ok := e.(*ast.CallExpr)
		if !ok {
			break
		}
		sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok || !(orderSuffix[sel.Sel.Name] || sel.Sel.Name == "As") {
			break
		}
		e = sel.X
	}
	if sel := c.resolveColSel(e, 0); sel != nil && c.isColumn(sel) {
		if t := c.tableVar(sel.X); t != nil {
			pkg := ""
			if t.Pkg() != nil {
				pkg = t.Pkg().Path() + "."
			}
			return "col:" + pkg + t.Name() + "." + sel.Sel.Name, true
		}
	}
	if call, ok := e.(*ast.CallExpr); ok {
		fn := c.anyCallee(call)
		if fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == qlxPath {
			if isFunc(fn, "Ref") || isFunc(fn, "RefNum") || isFunc(fn, "RefText") ||
				isFunc(fn, "RefTime") || isFunc(fn, "RefDate") || isFunc(fn, "RefBool") {
				if len(call.Args) == 2 {
					srcKey, srcOK := c.sourceCanonKey(call.Args[0])
					colName, colOK := c.exactOutName(call.Args[1])
					if srcOK && colOK && colName != "" {
						return "ref:" + srcKey + "." + colName, true
					}
				}
				return "", false
			}
		}
		if fn == nil || call.Ellipsis.IsValid() || nonDeterministicFuncs[fn.Name()] {
			return "", false
		}
		var b strings.Builder
		b.WriteString("call:")
		if fn.Pkg() != nil {
			b.WriteString(fn.Pkg().Path())
			b.WriteByte('.')
		}
		b.WriteString(fn.Name())
		b.WriteByte('(')
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
			if sig, _ := fn.Type().(*types.Signature); sig != nil && sig.Recv() != nil {
				rk, ok := c.canonicalExprKeyDepth(sel.X, depth+1)
				if !ok {
					return "", false
				}
				b.WriteString(rk)
				b.WriteByte(';')
			}
		}
		for i, arg := range call.Args {
			if i > 0 {
				b.WriteByte(',')
			}
			ak, ok := c.canonicalExprKeyDepth(arg, depth+1)
			if !ok {
				return "", false
			}
			b.WriteString(ak)
		}
		b.WriteByte(')')
		return b.String(), true
	}
	if tv, ok := c.pass.TypesInfo.Types[e]; ok && tv.Value != nil {
		return "const:" + tv.Type.String() + ":" + tv.Value.ExactString(), true
	}
	return "", false
}

func (c *checker) sourceCanonKey(e ast.Expr) (string, bool) {
	if obj := c.varObj(ast.Unparen(e)); obj != nil && !c.selReassigned(obj) {
		return "var:" + obj.Name(), true
	}
	return "", false
}

// plainColumn resolves `Users.Email`, `Users.Email.As("e")` or
// `Users.Email.Desc().NullsFirst()` to the table variable and column it names.
func (c *checker) plainColumn(e ast.Expr) (types.Object, string, bool) {
	for {
		e = ast.Unparen(e)
		if call, ok := e.(*ast.CallExpr); ok {
			sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok || !(orderSuffix[sel.Sel.Name] || sel.Sel.Name == "As") {
				return nil, "", false
			}
			e = sel.X
			continue
		}
		break
	}
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return nil, "", false
	}
	if t := c.tableVar(sel.X); t != nil && c.isFieldSel(sel) {
		return t, sel.Sel.Name, true
	}
	return nil, "", false
}

// distinctOrder is V029: SELECT DISTINCT needs its ORDER BY expressions in the
// select list, and DISTINCT ON needs them to start with the DISTINCT ON
// expressions. Compares plain columns, Ref*, column vars, ColList and
// canonical expressions.
func (c *checker) distinctOrder(root *ast.CallExpr, links []link) {
	var order []ast.Expr
	for _, l := range links {
		if l.name == "OrderBy" {
			if spread(l.call) {
				return // OrderBy(ts...) may expand to anything: unknown
			}
			order = append(order, l.call.Args...)
		}
	}
	if len(order) == 0 {
		return
	}
	selArgs := root.Args
	if spread(root) {
		resolved, ok := c.resolveColsSelect(root)
		if !ok {
			return
		}
		selArgs = resolved
	}
	if d := findLinks(links, "Distinct"); len(d) > 0 && !hasLink(links, "DistinctOn") {
		in := map[string]bool{}
		for _, a := range selArgs {
			k, ok := c.canonicalExprKey(a)
			if !ok {
				return // unknown or whole-table expression: the list is not fully known
			}
			in[k] = true
		}
		for _, o := range order {
			if k, ok := c.canonicalExprKey(o); ok && !in[k] {
				c.report(o, "V029", "SELECT DISTINCT needs its ORDER BY expressions in the select list, and "+types.ExprString(ast.Unparen(o))+" is not selected: select it, or order in an outer query")
			}
		}
		return
	}
	if on := findLinks(links, "DistinctOn"); len(on) > 0 {
		for _, l := range on {
			if spread(l.call) {
				return // DistinctOn(vs...) may expand to anything: unknown
			}
		}
		// PostgreSQL compares DISTINCT ON with the leading ORDER BY
		// expressions position by position, not as a set:
		// DISTINCT ON (a, b) ORDER BY b, a is rejected by the server.
		var want []string
		for _, l := range on {
			for _, a := range l.call.Args {
				k, ok := c.canonicalExprKey(a)
				if !ok {
					return
				}
				want = append(want, k)
			}
		}
		if len(order) < len(want) {
			c.report(on[0].call, "V029", "DISTINCT ON expressions must match the leading ORDER BY expressions, but the ORDER BY list is shorter than the DISTINCT ON list")
			return
		}
		for i := range want {
			if k, ok := c.canonicalExprKey(order[i]); ok && k != want[i] {
				c.report(order[i], "V029", "DISTINCT ON expressions must match the leading ORDER BY expressions in order, and ORDER BY term "+types.ExprString(ast.Unparen(order[i]))+" is not the DISTINCT ON expression at this position")
			}
		}
	}
}

// V016 / V028: FOR UPDATE OF t where t is not one of the query's tables or is a CTE/VALUES/TableFunc.
func (c *checker) lockScope(links []link, stack []ast.Node) {
	ofs := findLinks(links, "Of")
	if len(ofs) == 0 {
		return
	}
	for _, l := range ofs {
		for _, a := range l.call.Args {
			if t := c.exprType(a); isNamed(t, "CTE") || isNamed(t, "ValuesTable") || isNamed(t, "TableFunc") || isNamed(t, "Derived") {
				c.report(a, "V028", "Of("+types.ExprString(a)+"): FOR UPDATE OF cannot lock a CTE, VALUES, subquery or table function")
			}
		}
	}
	if c.insideQLXCall(stack) || !hasLink(links, "From") {
		return
	}
	tables := map[types.Object]bool{}
	lastFrom := -1 // From overwrites: only the last one is in effect
	for i, l := range links {
		if l.name == "From" {
			lastFrom = i
		}
	}
	for i, l := range links {
		if l.name == "From" && i != lastFrom {
			continue
		}
		if l.name != "From" && !joinMethods[l.name] {
			continue
		}
		for _, a := range l.call.Args {
			v := c.tableVar(a)
			if v == nil {
				return // alias, subquery, function table: scope not known
			}
			tables[v] = true
		}
	}
	for _, l := range ofs {
		for _, a := range l.call.Args {
			v := c.tableVar(a)
			if v == nil || tables[v] {
				continue
			}
			incomparable := false
			for tv := range tables {
				if !c.comparable(tv, v) {
					incomparable = true
					break
				}
			}
			if !incomparable {
				c.report(a, "V016", "Of("+types.ExprString(a)+"): the table is not in this query's FROM/JOIN")
			}
		}
	}
}

func (c *checker) tableFactOf(v types.Object) *TableFact {
	if v == nil || v.Type() == nil {
		return nil
	}
	n, ok := types.Unalias(v.Type()).(*types.Named)
	if !ok {
		return nil
	}
	var tf TableFact
	if !c.pass.ImportObjectFact(n.Obj(), &tf) {
		return nil
	}
	return &tf
}

// V014: a column used outside an aggregate in SELECT/HAVING/ORDER BY/DISTINCT ON
// must appear in GROUP BY or belong to a table whose entire primary key is grouped.
func (c *checker) groupCoverage(root *ast.CallExpr, links []link) {
	gbs := findLinks(links, "GroupBy")
	if len(gbs) == 0 {
		return
	}
	grouped := map[types.Object]map[string]bool{}
	groupedExprs := map[string]bool{}
	for _, l := range gbs {
		if spread(l.call) {
			return
		}
		for _, a := range l.call.Args {
			if ca, ok := ast.Unparen(a).(*ast.CallExpr); ok {
				if fn := c.callee(ca); isFunc(fn, "Rollup") || isFunc(fn, "Cube") || isFunc(fn, "GroupingSets") {
					return
				}
			}
			if sel := c.resolveColSel(a, 0); sel != nil && c.isColumn(sel) {
				tv := c.tableVar(sel.X)
				tf := c.tableFactOf(tv)
				col := strings.ToLower(sel.Sel.Name)
				if tf != nil && tf.Cols[sel.Sel.Name] != "" {
					col = tf.Cols[sel.Sel.Name]
				}
				if grouped[tv] == nil {
					grouped[tv] = map[string]bool{}
				}
				grouped[tv][col] = true
				continue
			}
			if k, ok := c.canonicalExprKey(a); ok {
				groupedExprs[k] = true
				continue
			}
			return // unknown expression: do not guess
		}
	}
	pkCovered := map[types.Object]bool{}
	for tv, cols := range grouped {
		tf := c.tableFactOf(tv)
		if tf == nil || len(tf.PK) == 0 {
			continue
		}
		ok := true
		for _, pk := range tf.PK {
			if !cols[pk] {
				ok = false
				break
			}
		}
		if ok {
			pkCovered[tv] = true
		}
	}

	checkExpr := func(rootArg ast.Expr, clause string) {
		var walk func(n ast.Node)
		walk = func(n ast.Node) {
			if n == nil {
				return
			}
			switch x := n.(type) {
			case *ast.FuncLit:
				return
			case *ast.ParenExpr:
				walk(x.X)
				return
			case *ast.CallExpr:
				if isScopeKind(c.resolveQueryChain(x).kind) {
					return
				}
				if !c.hasWindowMethod(x) && c.isAggregateExpr(x) {
					return
				}
				if k, ok := c.canonicalExprKey(x); ok && groupedExprs[k] {
					return
				}
				if sel := c.resolveColSel(x, 0); sel != nil && c.isColumn(sel) {
					n = sel
					goto checkSel
				}
				if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
					walk(sel.X)
				} else {
					walk(x.Fun)
				}
				for _, a := range x.Args {
					walk(a)
				}
				return
			case *ast.SelectorExpr:
				goto checkSel
			case *ast.Ident:
				if sel := c.resolveColSel(x, 0); sel != nil && c.isColumn(sel) {
					n = sel
					goto checkSel
				}
				return
			}
			ast.Inspect(n, func(sub ast.Node) bool {
				if sub == nil || sub == n {
					return sub == n
				}
				walk(sub)
				return false
			})
			return

		checkSel:
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || !c.isColumn(sel) {
				return
			}
			tv := c.tableVar(sel.X)
			tf := c.tableFactOf(tv)
			if tf == nil || len(tf.PK) == 0 {
				return
			}
			sqlCol := tf.Cols[sel.Sel.Name]
			if sqlCol == "" {
				sqlCol = strings.ToLower(sel.Sel.Name)
			}
			if !pkCovered[tv] && !grouped[tv][sqlCol] {
				c.report(sel, "V014", "column "+types.ExprString(sel)+" in "+clause+" must appear in GROUP BY or be used in an aggregate")
			}
		}
		walk(rootArg)
	}

	selArgs := root.Args
	if spread(root) {
		if resolved, ok := c.resolveColsSelect(root); ok {
			selArgs = resolved
		} else {
			selArgs = nil
		}
	}
	for _, a := range selArgs {
		checkExpr(a, "SELECT")
	}
	for _, l := range findLinks(links, "Having") {
		for _, a := range l.call.Args {
			checkExpr(a, "HAVING")
		}
	}
	for _, l := range findLinks(links, "OrderBy") {
		if !spread(l.call) {
			for _, a := range l.call.Args {
				checkExpr(a, "ORDER BY")
			}
		}
	}
	for _, l := range findLinks(links, "DistinctOn") {
		if !spread(l.call) {
			for _, a := range l.call.Args {
				checkExpr(a, "DISTINCT ON")
			}
		}
	}
}

// hasPK reports whether the generated table type of v declares a primary key.
// Render only rejects the ungrouped column when it has one, and an unknown
// table (no fact) is never reported.
func (c *checker) hasPK(v types.Object) bool {
	n, ok := types.Unalias(v.Type()).(*types.Named)
	if !ok {
		return false
	}
	var tf TableFact
	return c.pass.ImportObjectFact(n.Obj(), &tf) && len(tf.PK) > 0
}

func (c *checker) shapeUpdate(root *ast.CallExpr, links []link, complete bool) {
	has := false
	var keys []assignTarget
	for _, l := range links {
		switch l.name {
		case "SetPatch":
			has = true
			if len(l.call.Args) == 1 && !spread(l.call) {
				if rv, ok := c.rowValuesCall(l.call.Args[0], 0); ok {
					k, _ := c.assignTargets(rv.Args)
					keys = append(keys, k...)
				}
			}
		case "Set":
			if !noArgs(l.call) {
				has = true
			}
			k, _ := c.assignTargets(l.call.Args)
			keys = append(keys, k...)
		}
	}
	if complete && root != nil && !has {
		c.report(root, "V012", "UPDATE has no assignment: call Set or SetPatch with at least one field")
	}
	if d := firstAssignConflict(keys); d != "" {
		at := ast.Node(root)
		if at == nil && len(links) > 0 {
			at = links[0].call
		}
		if at != nil {
			c.report(at, "V013", "column "+d+" is assigned twice in this UPDATE")
		}
	}
}

func sameInlineChain(a, b *ast.CallExpr) bool {
	contains := func(outer, target *ast.CallExpr) bool {
		cur := outer
		for cur != nil {
			if cur == target {
				return true
			}
			sel, ok := ast.Unparen(cur.Fun).(*ast.SelectorExpr)
			if !ok {
				return false
			}
			next, ok := ast.Unparen(sel.X).(*ast.CallExpr)
			if !ok {
				return false
			}
			cur = next
		}
		return false
	}
	return contains(a, b) || contains(b, a)
}

func (c *checker) toIfToDefaultFixes(args []ast.Expr) []analysis.SuggestedFix {
	var edits []analysis.TextEdit
	for _, a := range args {
		ac, ok := ast.Unparen(a).(*ast.CallExpr)
		if !ok || c.callee(ac) == nil {
			continue
		}
		sel, ok := ast.Unparen(ac.Fun).(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "ToIf" {
			continue
		}
		if len(ac.Args) > 0 && c.isQtOfCall(ac.Args[0]) {
			continue
		}
		fld := c.resolveColSel(sel.X, 0)
		if fld == nil || !c.isFieldSel(fld) {
			return nil
		}
		tv := c.tableVar(fld.X)
		if tv == nil {
			return nil
		}
		named, ok := types.Unalias(tv.Type()).(*types.Named)
		if !ok {
			return nil
		}
		var tf TableFact
		if !c.pass.ImportObjectFact(named.Obj(), &tf) {
			return nil
		}
		col := tf.Cols[fld.Sel.Name]
		if col == "" || slices.Contains(tf.Required, col) {
			return nil
		}
		edits = append(edits, analysis.TextEdit{
			Pos:     sel.Sel.Pos(),
			End:     sel.Sel.End(),
			NewText: []byte("ToOrDefault"),
		})
	}
	if len(edits) == 0 {
		return nil
	}
	return []analysis.SuggestedFix{{
		Message:   "replace ToIf with ToOrDefault",
		TextEdits: edits,
	}}
}

// hasAssign reports whether any argument is a call of the named assignment
// method (ToIf) on a column, conditionally: a ToIf over qt.Of(...) is
// certainly present, so it never counts here.
func (c *checker) hasAssign(args []ast.Expr, method string) bool {
	for _, a := range args {
		if ac, ok := ast.Unparen(a).(*ast.CallExpr); ok {
			if sel, ok := ast.Unparen(ac.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == method && c.callee(ac) != nil {
				if method == "ToIf" && len(ac.Args) > 0 && c.isQtOfCall(ac.Args[0]) {
					continue // qt.Of is certainly set: unconditional
				}
				return true
			}
		}
	}
	return false
}

// rowValuesCall resolves e to a literal q.RowValues(...) call, following a
// variable assigned exactly once.
func (c *checker) rowValuesCall(e ast.Expr, depth int) (*ast.CallExpr, bool) {
	if depth > 3 {
		return nil, false
	}
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		obj := c.varObj(e)
		if obj == nil {
			return nil, false
		}
		init := c.singleInit(obj)
		if init == nil && !c.selReassigned(obj) {
			init = c.pkgVarInit(obj)
		}
		if init == nil {
			return nil, false
		}
		return c.rowValuesCall(init, depth+1)
	}
	if !isFunc(c.callee(call), "RowValues") {
		return nil, false
	}
	return call, true
}

func (c *checker) shapeInsert(root *ast.CallExpr, links []link, complete bool) {
	rows := false
	var rowKeys [][]string
	rowKeysKnown := true
	for _, l := range links {
		switch l.name {
		case "Row":
			if !noArgs(l.call) {
				rows = true
			}
			k, all := c.assignTargets(l.call.Args)
			if !all || spread(l.call) {
				rowKeysKnown = false
			}
			var ucols []string
			for _, t := range k {
				if !t.cond {
					ucols = append(ucols, t.col)
				}
			}
			rowKeys = append(rowKeys, ucols)
		case "Values":
			if !noArgs(l.call) {
				rows = true
			}
			// The renderer accumulates Row and Values rows alike into the
			// same list: a Values row built from a literal RowValues has
			// known columns, exactly like a Row.
			if spread(l.call) {
				rowKeysKnown = false
				continue
			}
			valsKnown := true
			var valsKeys [][]string
			for _, a := range l.call.Args {
				rv, ok := c.rowValuesCall(a, 0)
				if !ok {
					valsKnown = false
					break
				}
				k, all := c.assignTargets(rv.Args)
				if !all || spread(rv) {
					valsKnown = false
					break
				}
				var ucols []string
				for _, t := range k {
					if !t.cond {
						ucols = append(ucols, t.col)
					}
				}
				valsKeys = append(valsKeys, ucols)
			}
			if valsKnown {
				rowKeys = append(rowKeys, valsKeys...)
			} else {
				rowKeysKnown = false
			}
		case "Chunks":
			if len(l.call.Args) == 0 {
				continue
			}
			if _, isLit := ast.Unparen(l.call.Args[0]).(*ast.CompositeLit); !isLit {
				rowKeysKnown = false
				continue
			}
			valsKnown := true
			var valsKeys [][]string
			for _, a := range chunkElems(l.call.Args[0]) {
				rv, ok := c.rowValuesCall(a, 0)
				if !ok {
					valsKnown = false
					break
				}
				k, all := c.assignTargets(rv.Args)
				if !all || spread(rv) {
					valsKnown = false
					break
				}
				var ucols []string
				for _, t := range k {
					if !t.cond {
						ucols = append(ucols, t.col)
					}
				}
				valsKeys = append(valsKeys, ucols)
			}
			if valsKnown {
				rowKeys = append(rowKeys, valsKeys...)
			} else {
				rowKeysKnown = false
			}
		}
	}
	defaults := hasLink(links, "DefaultValues")
	fq := findLinks(links, "FromQuery")
	chunks := findLinks(links, "Chunks")
	cols := findLinks(links, "Columns")
	switch {
	case len(chunks) > 0 && (rows || defaults || len(fq) > 0):
		c.report(chunks[0].call, "V013", "Chunks needs an insert without rows, source or DEFAULT VALUES")
	case len(cols) > 0 && len(fq) == 0 && (rows || defaults || len(chunks) > 0):
		c.report(cols[0].call, "V013", "Columns only applies to INSERT ... SELECT (FromQuery)")
	case complete && len(cols) > 0 && len(fq) == 0:
		c.report(cols[0].call, "V013", "Columns requires FromQuery")
	case complete && !rows && !defaults && len(fq) == 0 && len(chunks) == 0:
		c.report(root, "V012", "INSERT has no row: call Row, Values, DefaultValues or FromQuery")
	case len(fq) > 0 && (rows || defaults):
		c.report(fq[0].call, "V013", "INSERT takes either rows or FromQuery, not both")
	case defaults && rows:
		c.report(findLinks(links, "DefaultValues")[0].call, "V013", "DefaultValues cannot be combined with rows")
	}
	if len(rowKeys) > 1 {
		for _, l := range findLinks(links, "Row") {
			if c.hasAssign(l.call.Args, "ToIf") {
				c.reportRich(l.call, "V013", "ToIf can leave a column out of one row and not of another, and rows of one INSERT must assign the same columns: use ToOrDefault",
					nil, c.toIfToDefaultFixes(l.call.Args))
				break
			}
		}
	}
	if rowKeysKnown && len(rowKeys) > 1 {
		for _, k := range rowKeys[1:] {
			if !sameSet(rowKeys[0], k) {
				c.report(root, "V013", "rows of one INSERT must assign the same columns")
				break
			}
		}
	}
	if len(cols) > 0 {
		seenCols := map[string]ast.Expr{}
		totalCols := 0
		colsKnown := true
		for _, cl := range cols {
			if spread(cl.call) {
				colsKnown = false
				continue
			}
			totalCols += len(cl.call.Args)
			for _, a := range cl.call.Args {
				if sel := c.resolveColSel(a, 0); sel != nil && c.isFieldSel(sel) {
					key, display, _ := c.assignCol(sel)
					if prev, dup := seenCols[key]; dup {
						c.reportRich(a, "V013", "column "+display+" is listed twice in Columns",
							[]analysis.RelatedInformation{{Pos: prev.Pos(), End: prev.End(), Message: "first occurrence"}}, nil)
					} else {
						seenCols[key] = a
					}
				}
			}
		}
		if len(fq) > 0 && colsKnown && len(fq[0].call.Args) == 1 {
			if n, ok := c.outWidth(fq[0].call.Args[0]); ok && n != totalCols {
				c.report(fq[0].call, "V013", "INSERT names "+strconv.Itoa(totalCols)+" columns but the query produces "+strconv.Itoa(n))
			}
		}
	} else if len(fq) > 0 && complete {
		c.report(fq[0].call, "V012", "INSERT ... SELECT needs Columns naming the target columns")
	}
	c.shapeInsertLinksOnly(links, complete)
}

func (c *checker) shapeInsertLinksOnly(links []link, complete bool) {
	for i, l := range links {
		switch l.name {
		case "Row":
			k, _ := c.assignTargets(l.call.Args)
			if d := firstAssignConflict(k); d != "" {
				c.report(l.call, "V013", "column "+d+" is assigned twice in this row")
			}
			if d := firstSubscript(k); d != "" {
				c.report(l.call, "V013", "column "+d+" is assigned by subscript in an INSERT row: assign the whole column")
			}
		case "OnConflict":
			if noArgs(l.call) && i+1 < len(links) {
				switch links[i+1].name {
				case "DoUpdate", "DoUpdateWhere", "DoSelect":
					c.report(l.call, "V012", "ON CONFLICT "+links[i+1].name+" needs conflict columns or OnConflictConstraint")
				}
			}
		case "DoUpdate":
			if noArgs(l.call) {
				c.report(l.call, "V012", "DoUpdate needs at least one assignment")
			}
			k, _ := c.assignTargets(l.call.Args)
			if d := firstAssignConflict(k); d != "" {
				c.report(l.call, "V013", "column "+d+" is assigned twice in DoUpdate")
			}
		case "DoUpdateWhere":
			if len(l.call.Args) <= 1 && !spread(l.call) {
				c.report(l.call, "V012", "DoUpdateWhere needs at least one assignment after the condition")
			} else if len(l.call.Args) > 1 {
				k, _ := c.assignTargets(l.call.Args[1:])
				if d := firstAssignConflict(k); d != "" {
					c.report(l.call, "V013", "column "+d+" is assigned twice in DoUpdateWhere")
				}
			}
		case "DoSelect":
			if complete && !hasLink(links, "Returning") {
				c.report(l.call, "V012", "DoSelect needs a Returning list")
			}
		}
	}
	var lockLinks []link
	lockLinks = append(lockLinks, findLinks(links, "ForUpdate")...)
	lockLinks = append(lockLinks, findLinks(links, "ForShare")...)
	if len(lockLinks) > 0 {
		switch {
		case hasLink(links, "DoNothing", "DoUpdate", "DoUpdateWhere"):
			c.report(lockLinks[0].call, "V013", lockLinks[0].name+" applies to ON CONFLICT DO SELECT only")
		case complete && !hasLink(links, "DoSelect"):
			c.report(lockLinks[0].call, "V013", lockLinks[0].name+" on INSERT requires OnConflict(...).DoSelect()")
		}
	}
}

func (c *checker) shapeMerge(root *ast.CallExpr, links []link, complete bool) {
	if complete {
		if !hasLink(links, "Using") {
			c.report(root, "V012", "MERGE needs Using (the source)")
		}
		if !hasLink(links, "On") {
			c.report(root, "V012", "MERGE needs On (the join condition)")
		}
		if !hasLink(links, "ThenUpdate", "ThenInsert", "ThenInsertDefaults", "ThenDelete", "ThenDoNothing") {
			c.report(root, "V012", "MERGE needs at least one When clause finished by a Then action")
		}
	}
	for _, l := range links {
		if l.name != "ThenUpdate" && l.name != "ThenInsert" {
			continue
		}
		if noArgs(l.call) {
			c.report(l.call, "V012", l.name+" needs at least one assignment")
		}
		k, _ := c.assignTargets(l.call.Args)
		if d := firstAssignConflict(k); d != "" {
			c.report(l.call, "V013", "column "+d+" is assigned twice in "+l.name)
		}
		if l.name == "ThenInsert" {
			if d := firstSubscript(k); d != "" {
				c.report(l.call, "V013", "column "+d+" is assigned by subscript in ThenInsert: assign the whole column")
			}
		}
	}
}

func (c *checker) shapeCase(root *ast.CallExpr, links []link) {
	for _, l := range links {
		switch l.name {
		case "When", "WhenX":
			return
		case "Else", "ElseX", "End":
			c.report(l.call, "V012", "CASE needs at least one When before "+l.name)
			return
		}
	}
}

// explainNeedsAnalyze lists EXPLAIN options the server refuses without ANALYZE;
// explainSince gives the major that introduced an option.
var (
	explainNeedsAnalyze = map[string]bool{"Wal": true, "IO": true, "SerializeText": true, "SerializeBinary": true}
	explainSince        = map[string]int{"GenericPlan": 16, "Memory": 17, "SerializeText": 17, "SerializeBinary": 17, "IO": 19, "PlanAdvice": 19}
)

// versionAtLeast reports against -targets (V009) a construct that needs
// PostgreSQL since or later.
func (c *checker) needsVersion(n ast.Node, what string, since int) {
	if len(c.targets) == 0 || since <= 0 {
		return
	}
	if lo := c.targets[0]; lo < since {
		c.report(n, "V009", what+" requires PostgreSQL "+strconv.Itoa(since)+" but the targets include "+strconv.Itoa(lo))
	}
}

// onlyRefused reports V013 when arg is an ONLY table in a position whose
// grammar has no ONLY: the renderer refuses it (ErrShape), so the statement
// can never render. Truncate(...).Only() and Target(...).Only() spell the
// same thing the valid way and are not calls on a table at all.
func (c *checker) onlyRefused(arg ast.Expr, what string) {
	if c.isOnlyTableExpr(arg, 0) {
		c.report(arg, "V013", what+" does not accept ONLY ("+types.ExprString(ast.Unparen(arg))+"): the renderer rejects an ONLY table here")
	}
}

// shapeCall checks a single call, whatever chain it belongs to.
func (c *checker) shapeCall(call *ast.CallExpr, stack []ast.Node) {
	c.checkBulkInsertCall(call)
	fn := c.callee(call)
	if fn == nil {
		return
	}
	sig, _ := fn.Type().(*types.Signature)
	isPlain := sig != nil && sig.Recv() == nil
	switch {
	case isFunc(fn, "RowValues"):
		if noArgs(call) {
			c.report(call, "V012", "RowValues needs at least one assignment")
		}
		k, _ := c.assignTargets(call.Args)
		if d := firstAssignConflict(k); d != "" {
			c.report(call, "V013", "column "+d+" is assigned twice in this row")
		}
		u := c.rowUseOf(call)
		inSetPatch := u.inSetPatch && u.insertMaxRows == 0 && !u.outside
		if !inSetPatch {
			if parent, ok := parentCall(stack); ok {
				if pfn := c.callee(parent); pfn != nil && pfn.Name() == "SetPatch" {
					inSetPatch = true
				}
			}
		}
		if !inSetPatch {
			if d := firstSubscript(k); d != "" {
				c.report(call, "V013", "column "+d+" is assigned by subscript in RowValues: assign the whole column")
			}
		}
		singleInsert := u.insertMaxRows == 1 && !u.inSetPatch && !u.outside
		if !inSetPatch && !singleInsert && c.hasAssign(call.Args, "ToIf") {
			c.reportRich(call, "V013", "ToIf can leave a column out of one row and not of another, and rows of one INSERT must assign the same columns: use ToOrDefault",
				nil, c.toIfToDefaultFixes(call.Args))
		}
	case func() bool {
		op, left, right, ok := c.setOpOperands(call, fn)
		if !ok {
			return false
		}
		l, lok := c.outWidth(left)
		r, rok := c.outWidth(right)
		if lok && rok && l != r {
			c.report(call, "V013", op+" operands have "+strconv.Itoa(l)+" and "+strconv.Itoa(r)+" columns")
		}
		for _, a := range []ast.Expr{left, right} {
			qcArg := c.resolveQueryExpr(a, 0)
			for _, lnk := range qcArg.links {
				if kw, ok := lockClause[lnk.name]; ok {
					c.report(lnk.call, "V028", kw+" is not allowed with a set operation: the server rejects it; lock the rows with a query of their own, or select from a locked subquery")
				}
			}
		}
		return true
	}():
	case isFunc(fn, "ArrayFromQuery"), isFunc(fn, "Scalar"), isFunc(fn, "ScalarN"):
		if len(call.Args) == 2 {
			if n, ok := c.outWidth(call.Args[0]); ok && n != 1 {
				c.report(call, "V013", fn.Name()+" subquery selects "+strconv.Itoa(n)+" columns; expected 1")
			} else if ok && n == 1 {
				if wantName, okWant := c.exactOutName(call.Args[1]); okWant && wantName != "" {
					if gotName, okGot := c.singleSelectOutName(call.Args[0]); okGot && gotName != wantName {
						if gotName == "" {
							c.report(call, "V013", fn.Name()+" subquery column has no name; add .As("+strconv.Quote(wantName)+")")
						} else {
							c.report(call, "V013", fn.Name()+" subquery selects "+strconv.Quote(gotName)+", expected "+strconv.Quote(wantName))
						}
					}
				}
			}
		}
	case isFunc(fn, "JSONArrayFrom"):
		if len(call.Args) == 1 {
			if n, ok := c.outWidth(call.Args[0]); ok && n != 1 {
				c.report(call, "V013", "JSONArrayFrom subquery selects "+strconv.Itoa(n)+" columns; expected 1")
			}
		}
	case isFunc(fn, "InSelect"), isFunc(fn, "NotInSelect"):
		if len(call.Args) == 2 {
			if n, ok := c.outWidth(call.Args[1]); ok && n != 1 {
				c.report(call, "V013", fn.Name()+" subquery selects "+strconv.Itoa(n)+" columns; expected 1")
			}
		}
	case isFunc(fn, "AnySelect"), isFunc(fn, "AllSelect"):
		if len(call.Args) == 3 {
			if n, ok := c.outWidth(call.Args[2]); ok && n != 1 {
				c.report(call, "V013", fn.Name()+" subquery selects "+strconv.Itoa(n)+" columns; expected 1")
			}
		}
	case isFunc(fn, "InsertInto"):
		if len(call.Args) >= 1 {
			c.onlyRefused(call.Args[0], "INSERT")
		}
	case isFunc(fn, "CopyIn"), isFunc(fn, "CopyTableOut"):
		if len(call.Args) >= 1 {
			c.onlyRefused(call.Args[0], "COPY")
		}
	case isFunc(fn, "Cluster"):
		if len(call.Args) >= 1 {
			c.onlyRefused(call.Args[0], "CLUSTER")
		}
	case isFunc(fn, "Repack"):
		if len(call.Args) >= 2 {
			c.onlyRefused(call.Args[1], "REPACK")
		}
	case isFunc(fn, "Target"):
		if len(call.Args) >= 1 {
			c.onlyRefused(call.Args[0], "VACUUM/ANALYZE target")
		}
	case fn.Name() == "OnTables" && recvName(fn) == "GrantStmt":
		for _, a := range call.Args {
			c.onlyRefused(a, "GRANT/REVOKE")
		}
	case fn.Name() == "Of" && recvName(fn) == "SelectQuery":
		for _, a := range call.Args {
			c.onlyRefused(a, "FOR UPDATE OF")
		}
	case isFunc(fn, "Truncate"):
		if noArgs(call) {
			c.report(call, "V012", "Truncate needs at least one table")
		}
		for _, a := range call.Args {
			c.onlyRefused(a, "TRUNCATE")
		}
	case isFunc(fn, "LockTable"):
		if len(call.Args) == 2 && !spread(call) {
			c.report(call, "V012", "LockTable needs at least one table")
		}
	case isFunc(fn, "Values1"), isFunc(fn, "Values2"), isFunc(fn, "Values3"), isFunc(fn, "Values4"):
		fixed := int(fn.Name()[len(fn.Name())-1]-'0') + 1
		if len(call.Args) == fixed && !spread(call) {
			c.report(call, "V012", fn.Name()+" needs at least one row")
		}
	case isFunc(fn, "XMLConcat"), isFunc(fn, "XMLForest"):
		if noArgs(call) {
			c.report(call, "V012", fn.Name()+" needs at least one argument")
		}
	case isFunc(fn, "Checkpoint"):
		// Checkpoint(opts...) with a spread slice may expand to no
		// options at all (plain CHECKPOINT, every version): unknown,
		// so silent, like elsewhere.
		if !noArgs(call) && !spread(call) {
			c.needsVersion(call, "Checkpoint options", 19)
		}
	case isFunc(fn, "WithHeader"):
		if len(call.Args) == 1 {
			if tv := c.pass.TypesInfo.Types[call.Args[0]]; tv.Value != nil && tv.Value.Kind() == constant.Int {
				if n, ok := constant.Int64Val(tv.Value); ok && n > 1 {
					c.needsVersion(call, "WithHeader(n) with n > 1", 19)
				}
			}
		}
	case fn.Name() == "Explain":
		args := call.Args
		if isPlain && len(args) > 0 {
			args = args[1:] // Explain(stmt, opts...)
		}
		c.explainOptions(call, args)
	}
}

// checkBulkInsertCall reports V013 when a pgxexec.InsertMany / InsertManyReturning
// base InsertQuery already carries rows, FromQuery or DefaultValues (Chunks
// refuses it at render time with ErrShape).
func (c *checker) checkBulkInsertCall(call *ast.CallExpr) {
	id, _ := callTypeArg(call)
	if id == nil {
		return
	}
	fn := c.funcOf(id, call)
	if fn == nil || fn.Pkg() == nil || !isPgxexec(fn.Pkg().Path()) {
		return
	}
	if fn.Name() != "InsertMany" && fn.Name() != "InsertManyReturning" {
		return
	}
	for _, a := range call.Args {
		qc := c.resolveQueryExpr(a, 0)
		if qc.kind != "InsertInto" {
			continue
		}
		if hasLink(qc.links, "Row", "Values", "DefaultValues", "FromQuery") {
			c.report(a, "V013", fn.Name()+" needs an insert without rows, source or DEFAULT VALUES")
		}
		return
	}
}

// explainOptions checks the options given to an EXPLAIN: those that need or
// exclude ANALYZE (V015) and those newer than the targets (V009).
func (c *checker) explainOptions(call *ast.CallExpr, args []ast.Expr) {
	names := map[string]ast.Expr{}
	unknown := spread(call)
	for _, a := range args {
		var id *ast.Ident
		switch x := ast.Unparen(a).(type) {
		case *ast.Ident:
			id = x
		case *ast.SelectorExpr:
			id = x.Sel
		}
		var v *types.Var
		if id != nil {
			v, _ = c.pass.TypesInfo.Uses[id].(*types.Var)
		}
		if v == nil || v.Pkg() == nil || v.Pkg().Path() != qlxPath {
			unknown = true
			continue
		}
		names[v.Name()] = a
	}
	_, analyze := names["Analyze"]
	for name, a := range names {
		if explainNeedsAnalyze[name] && !analyze && !unknown {
			var fixes []analysis.SuggestedFix
			if len(args) > 0 && args[0].Pos().IsValid() && !c.isGeneratedPos(a.Pos()) {
				qual := ""
				if sel, ok := ast.Unparen(a).(*ast.SelectorExpr); ok {
					if id := identOf(sel.X); id != nil {
						qual = id.Name + "."
					}
				}
				fixes = []analysis.SuggestedFix{{
					Message: "add " + qual + "Analyze to Explain options",
					TextEdits: []analysis.TextEdit{{
						Pos:     args[0].Pos(),
						End:     args[0].Pos(),
						NewText: []byte(qual + "Analyze, "),
					}},
				}}
			}
			c.reportRich(a, "V015", "EXPLAIN option "+name+" requires Analyze", nil, fixes)
		}
		if name == "GenericPlan" && analyze {
			c.report(a, "V015", "EXPLAIN options Analyze and GenericPlan cannot be used together")
		}
		if since := explainSince[name]; since > 0 {
			c.needsVersion(a, "EXPLAIN option "+name, since)
		}
	}
}
