package qlxvet

// Checks for mistakes that Render rejects (ErrShape) or the server rejects at
// PREPARE, and that are visible in the source:
//
//	GRANT/REVOKE missing or misdirected parts, REFRESH CONCURRENTLY with NO DATA
//	table functions without As, JSON_TABLE/XMLTable without alias or columns
//	JSON path variables that are not passed, QUOTES with a WITH WRAPPER
//	empty JSONPair, SET CONSTRAINTS without a name
//	SearchOrder/CycleMark on a CTE without SEARCH/CYCLE
//	window functions in WHERE/HAVING/ON/GROUP BY, named windows never defined
//	conflict target or assignment naming a column of another table
//	COPY option values newer than -targets
//
// The same two rules as shape.go apply: present things are reported for any
// chain, absent things only when the chain is handed on, and whatever cannot
// be resolved keeps the check silent.

import (
	"go/ast"
	"go/constant"
	"go/types"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// V019 window function where none is allowed, V020 named window never
// defined, V021 table function or JSON/XML table without its naming, V022
// JSON path variable not passed or QUOTES with WRAPPER, V023 GRANT/REVOKE
// shape, V024 REFRESH and SET CONSTRAINTS shape, V025 SearchOrder/CycleMark
// without SEARCH/CYCLE, V026 column of another table as target.

// recvName is the name of the type a qlx method is declared on.
func recvName(fn *types.Func) string {
	sig, _ := fn.Type().(*types.Signature)
	if sig == nil || sig.Recv() == nil {
		return ""
	}
	t := sig.Recv().Type()
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := t.(*types.Named); ok {
		return n.Obj().Name()
	}
	return ""
}

func (c *checker) qlxConst(e ast.Expr) string {
	var obj types.Object
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		obj = c.pass.TypesInfo.Uses[x]
	case *ast.SelectorExpr:
		obj = c.pass.TypesInfo.Uses[x.Sel]
	}
	if k, ok := obj.(*types.Const); ok && k.Pkg() != nil && k.Pkg().Path() == qlxPath {
		return k.Name()
	}
	return ""
}

// constString is the value of a constant string expression.
func (c *checker) constString(e ast.Expr) (string, bool) {
	tv := c.pass.TypesInfo.Types[e]
	if tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(tv.Value), true
}

// isQueryExpr reports whether e produces a query (a nested statement), whose
// own windows and clauses are judged separately.
func (c *checker) isQueryExpr(e ast.Expr) bool {
	t := c.pass.TypesInfo.TypeOf(e)
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := t.(*types.Named)
	if !ok || n.Obj().Pkg() == nil || n.Obj().Pkg().Path() != qlxPath {
		return false
	}
	return strings.HasSuffix(n.Obj().Name(), "Query") || n.Obj().Name() == "CTE"
}

// walkOuter visits n without entering nested queries or function literals.
func (c *checker) walkOuter(n ast.Node, f func(ast.Node)) {
	ast.Inspect(n, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if c.isQueryExpr(x) {
				return false
			}
		}
		f(x)
		return true
	})
}

// ---------------------------------------------------------------------------
// single-assignment variables, to follow `cte := NewCTE(...).Cycle(...)`
// ---------------------------------------------------------------------------

func (c *checker) singleInit(obj types.Object) ast.Expr {
	if c.assigns == nil {
		c.assigns = map[types.Object]ast.Expr{}
		c.reassigned = map[types.Object]bool{}
		for _, f := range c.pass.Files {
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.ValueSpec:
					if len(n.Names) == len(n.Values) {
						for i, id := range n.Names {
							if o := c.pass.TypesInfo.Defs[id]; o != nil {
								c.assigns[o] = n.Values[i]
							}
						}
					}
				case *ast.AssignStmt:
					for i, l := range n.Lhs {
						id, ok := l.(*ast.Ident)
						if !ok {
							continue
						}
						if n.Tok.String() == ":=" {
							if o := c.pass.TypesInfo.Defs[id]; o != nil {
								if len(n.Lhs) == len(n.Rhs) {
									c.assigns[o] = n.Rhs[i]
								} else if i == 0 && len(n.Lhs) == 2 && len(n.Rhs) == 1 {
									c.assigns[o] = n.Rhs[0]
								}
								continue
							}
						}
						if o := c.pass.TypesInfo.Uses[id]; o != nil {
							c.reassigned[o] = true
						}
					}
				case *ast.UnaryExpr:
					if n.Op.String() == "&" {
						if id, ok := ast.Unparen(n.X).(*ast.Ident); ok {
							if o := c.pass.TypesInfo.Uses[id]; o != nil {
								c.reassigned[o] = true
							}
						}
					}
				}
				return true
			})
		}
	}
	if c.reassigned[obj] {
		return nil
	}
	return c.assigns[obj]
}

// ---------------------------------------------------------------------------
// literals
// ---------------------------------------------------------------------------

func (c *checker) gapLit(lit *ast.CompositeLit) {
	n, ok := types.Unalias(c.pass.TypesInfo.TypeOf(lit)).(*types.Named)
	if !ok || n.Obj().Pkg() == nil || n.Obj().Pkg().Path() != qlxPath {
		return
	}
	if n.Obj().Name() == "JSONPair" && len(lit.Elts) == 0 {
		c.report(lit, "V012", "empty JSONPair has no key and no value: build it with JSONKV(key, value)")
	}
}

// ---------------------------------------------------------------------------
// single calls
// ---------------------------------------------------------------------------

var copyOptionSince = map[string]int{
	"OnErrorIgnore": 17, "OnErrorSetNull": 19, "LogVerbose": 17, "LogSilent": 18, "CopyJSON": 19,
}

func (c *checker) gapCall(call *ast.CallExpr, stack []ast.Node) {
	fn := c.callee(call)
	if fn == nil {
		return
	}
	switch {
	case isFunc(fn, "SetConstraints"):
		if len(call.Args) == 1 && !spread(call) {
			c.report(call, "V024", "SetConstraints needs at least one constraint name (SetConstraintsAll covers every constraint)")
		}
	case isFunc(fn, "JSONTable"), isFunc(fn, "XMLTable"):
		if !spread(call) && len(call.Args) == 3 {
			c.report(call, "V021", fn.Name()+" needs at least one column")
		}
		if len(call.Args) >= 3 {
			if s, ok := c.constString(call.Args[2]); ok && s == "" {
				c.report(call.Args[2], "V021", fn.Name()+" needs a non-empty alias")
			}
		}
	case isFunc(fn, "WithOnError"), isFunc(fn, "WithLogVerbosity"), isFunc(fn, "WithFormat"):
		if len(call.Args) == 1 {
			if since := copyOptionSince[c.qlxConst(call.Args[0])]; since > 0 {
				c.needsVersion(call, "COPY option "+c.qlxConst(call.Args[0]), since)
			}
		}
	case fn.Name() == "SearchOrder" && recvName(fn) == "CTE", fn.Name() == "CycleMark" && recvName(fn) == "CTE":
		c.cteClause(call, fn.Name())
	case isFunc(fn, "CopyIn"), isFunc(fn, "CopyTableOut"), isFunc(fn, "Target"),
		isFunc(fn, "WithForceQuote"), isFunc(fn, "WithForceNotNull"), isFunc(fn, "WithForceNull"):
		if len(call.Args) >= 2 && !spread(call) {
			if tbl := c.tableVar(call.Args[0]); tbl != nil {
				for _, a := range call.Args[1:] {
					base, _ := unwrapSubscript(a)
					if s := c.resolveColSel(base, 0); s != nil && c.isFieldSel(s) {
						if t := c.tableVar(s.X); t != nil && t != tbl && c.comparable(tbl, t) {
							c.report(a, "V026", fn.Name()+" names "+types.ExprString(a)+", a column of "+t.Name()+" while the target is "+tbl.Name())
						}
					}
				}
			}
		}
	case isFunc(fn, "MergeAction"):
		c.checkMergeAction(call, stack)
	case (recvName(fn) == "colOps" || strings.HasSuffix(recvName(fn), "Col")) &&
		(fn.Name() == "Old" || fn.Name() == "New" || fn.Name() == "Excluded"):
		c.checkDMLPseudoCol(call, fn.Name(), stack)
	case recvName(fn) != "" && (noWindowMethods[fn.Name()] || (recvName(fn) == "WindowSpec" && fn.Name() == "OrderBy")):
		clause := strings.ToUpper(fn.Name())
		disallowAgg := noAggMethods[fn.Name()]
		for _, a := range call.Args {
			c.walkOuter(a, func(n ast.Node) {
				if e, ok := n.(ast.Expr); ok && isNamed(c.exprType(e), "WinExpr") {
					c.report(e, "V019", "window function in "+clause+": PostgreSQL does not allow it there; compute it in a subquery or CTE first")
					return
				}
				ce, ok := n.(*ast.CallExpr)
				if !ok {
					return
				}
				if f := c.callee(ce); f != nil && f.Name() == "Over" && recvName(f) != "" {
					c.report(ce, "V019", "window function in "+clause+": PostgreSQL does not allow it there; compute it in a subquery or CTE first")
					return
				}
				if disallowAgg && !c.hasWindowMethod(ce) && c.isAnyAggCall(ce) {
					c.report(ce, "V019", "aggregate function in "+clause+": PostgreSQL does not allow it there")
				}
			})
		}
	case c.isAggConstructorOrClause(fn):
		for _, a := range call.Args {
			c.walkOuter(a, func(n ast.Node) {
				if e, ok := n.(ast.Expr); ok && isNamed(c.exprType(e), "WinExpr") {
					c.report(e, "V019", "window function not allowed inside an aggregate")
					return
				}
				ce, ok := n.(*ast.CallExpr)
				if !ok {
					return
				}
				if f := c.callee(ce); f != nil && f.Name() == "Over" && recvName(f) != "" {
					c.report(ce, "V019", "window function not allowed inside an aggregate")
					return
				}
				if !c.hasWindowMethod(ce) && c.isAnyAggCall(ce) {
					c.report(ce, "V019", "aggregate function calls cannot be nested")
				}
			})
		}
	}
}

var noWindowMethods = map[string]bool{
	"Where": true, "Having": true, "On": true, "GroupBy": true,
	"Returning": true, "Set": true, "SetPatch": true, "Row": true, "Values": true, "Chunks": true,
	"DoUpdate": true, "DoUpdateWhere": true, "Filter": true, "PartitionBy": true,
	"WhenMatched": true, "WhenNotMatched": true, "WhenNotMatchedBySource": true,
	"ThenUpdate": true, "ThenInsert": true,
}

var noAggMethods = map[string]bool{
	"Where": true, "On": true, "GroupBy": true,
	"Returning": true, "Set": true, "SetPatch": true, "Row": true, "Values": true, "Chunks": true,
	"DoUpdate": true, "DoUpdateWhere": true, "Filter": true,
	"WhenMatched": true, "WhenNotMatched": true, "WhenNotMatchedBySource": true,
	"ThenUpdate": true, "ThenInsert": true,
}

func (c *checker) isAnyAggCall(ce *ast.CallExpr) bool {
	fn := c.callee(ce)
	if isFunc(fn, "JSONObjectAgg") || isFunc(fn, "JSONArrayAgg") || isFunc(fn, "GroupingFn") {
		return true
	}
	if fn != nil {
		sig, _ := fn.Type().(*types.Signature)
		if sig != nil && sig.Recv() == nil && aggregates[fn.Name()] {
			return true
		}
	}
	return isAggType(c.exprType(ce))
}

func (c *checker) isAggConstructorOrClause(fn *types.Func) bool {
	if fn == nil {
		return false
	}
	if recvName(fn) == "AggExpr" && fn.Name() == "OrderBy" {
		return true
	}
	if recvName(fn) == "OrderedAgg" && fn.Name() == "WithinGroup" {
		return true
	}
	sig, _ := fn.Type().(*types.Signature)
	if sig != nil && sig.Recv() == nil {
		return aggregates[fn.Name()] || isFunc(fn, "AggCall") || isFunc(fn, "JSONObjectAgg") || isFunc(fn, "JSONArrayAgg")
	}
	return false
}

// cteClause: SearchOrder/CycleMark on a CTE built without SEARCH/CYCLE.
func (c *checker) cteClause(call *ast.CallExpr, name string) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return
	}
	x := ast.Unparen(sel.X)
	if id, ok := x.(*ast.Ident); ok {
		obj := c.pass.TypesInfo.Uses[id]
		if obj == nil {
			return
		}
		x = nil
		if init := c.singleInit(obj); init != nil {
			x = ast.Unparen(init)
		}
	}
	ce, ok := x.(*ast.CallExpr)
	if !ok {
		return
	}
	root, links := chain(ce)
	rf := c.callee(root)
	if spread(root) || !(isFunc(rf, "NewCTE") || isFunc(rf, "Recursive") || isFunc(rf, "RecursiveDistinct")) {
		return
	}
	for _, l := range links {
		if spread(l.call) {
			return
		}
	}
	if name == "SearchOrder" && !hasLink(links, "SearchDepthFirst", "SearchBreadthFirst") {
		c.report(call, "V025", "SearchOrder on a CTE built without SearchDepthFirst or SearchBreadthFirst")
	}
	if name == "CycleMark" && !hasLink(links, "Cycle") {
		c.report(call, "V025", "CycleMark on a CTE built without Cycle")
	}
}

// ---------------------------------------------------------------------------
// chains
// ---------------------------------------------------------------------------

func allEmpty(ls []link) bool {
	for _, l := range ls {
		if !noArgs(l.call) {
			return false
		}
	}
	return len(ls) > 0
}

func (c *checker) gapChain(call *ast.CallExpr, stack []ast.Node) {
	root, links := chain(call)
	complete := c.handedOn(call, stack)
	if isNamed(c.exprType(call), "TableFunc") {
		asLinks := findLinks(links, "As")
		if complete && len(asLinks) == 0 {
			name := "table function"
			if id := callIdent(root); id != nil {
				name = id.Name
			}
			c.report(root, "V021", name+" needs As(alias, columns...): the columns of a table function are named by As")
		}
		for _, l := range asLinks {
			if spread(l.call) || len(l.call.Args) == 0 {
				continue
			}
			if s, ok := c.constString(l.call.Args[0]); ok && s == "" {
				c.report(l.call.Args[0], "V021", "TableFunc.As requires a non-empty alias")
			}
			if len(l.call.Args) < 2 {
				c.report(l.call, "V021", "TableFunc.As requires at least one column")
			}
		}
	}
	fn := c.callee(root)
	if fn != nil {
		switch {
		case isFunc(fn, "Grant"), isFunc(fn, "Revoke"):
			c.grantShape(fn.Name() == "Revoke", root, links, complete)
			return
		case isFunc(fn, "RefreshMaterializedView"):
			if hasLink(links, "Concurrently") && hasLink(links, "WithNoData") {
				c.report(findLinks(links, "WithNoData")[0].call, "V024", "REFRESH MATERIALIZED VIEW cannot combine Concurrently and WithNoData")
			}
			return
		case isFunc(fn, "JSONExists"), isFunc(fn, "JSONValue"), isFunc(fn, "JSONQuery"), isFunc(fn, "JSONTable"):
			c.jsonPassing(fn, root, links, complete)
			if isFunc(fn, "JSONQuery") && hasLink(links, "KeepQuotes", "OmitQuotes") && hasLink(links, "WithWrapper", "WithConditionalWrapper") {
				l := findLinks(links, "KeepQuotes")
				if len(l) == 0 {
					l = findLinks(links, "OmitQuotes")
				}
				c.report(l[0].call, "V022", "KeepQuotes/OmitQuotes cannot be combined with a WITH WRAPPER clause: the server rejects it")
			}
			return
		case isFunc(fn, "Select"):
			c.windowScope(root, links, complete)
			return
		}
	}
	// A chain rooted in a helper or a variable resolves to its literal
	// root here: the same window and foreign-target checks apply.
	if qc := c.resolveQueryChain(call); qc.root != nil {
		switch qc.kind {
		case "Select":
			c.windowScope(qc.root, qc.links, complete && !qc.condExt)
		case "InsertInto", "Update", "Merge":
			c.foreignTargets(qc.root, qc.links)
		}
	}
}

func (c *checker) grantShape(revoke bool, root *ast.CallExpr, links []link, complete bool) {
	verb, dir, wrong := "GRANT", "To", "From"
	if revoke {
		verb, dir, wrong = "REVOKE", "From", "To"
	}
	if noArgs(root) {
		c.report(root, "V023", verb+" needs at least one privilege")
	}
	if l := findLinks(links, wrong); len(l) > 0 {
		var fixes []analysis.SuggestedFix
		if sel, ok := ast.Unparen(l[0].call.Fun).(*ast.SelectorExpr); ok {
			fixes = []analysis.SuggestedFix{{
				Message: "replace " + wrong + " with " + dir,
				TextEdits: []analysis.TextEdit{{
					Pos:     sel.Sel.Pos(),
					End:     sel.Sel.End(),
					NewText: []byte(dir),
				}},
			}}
		}
		c.reportRich(l[0].call, "V023", verb+" names its roles with "+dir+", not "+wrong, nil, fixes)
	}
	if revoke && hasLink(links, "WithGrantOption") {
		c.report(findLinks(links, "WithGrantOption")[0].call, "V023", "WithGrantOption applies to GRANT only")
	}
	if !revoke && hasLink(links, "Cascade") {
		c.report(findLinks(links, "Cascade")[0].call, "V023", "Cascade applies to REVOKE only")
	}
	for _, name := range []string{"OnTables", dir} {
		ls := findLinks(links, name)
		if allEmpty(ls) {
			c.report(ls[0].call, "V023", verb+" "+name+" has no argument")
		}
	}
	if complete {
		if !hasLink(links, "OnTables") {
			c.report(root, "V023", verb+" needs OnTables")
		}
		if !hasLink(links, dir) && !hasLink(links, wrong) {
			c.report(root, "V023", verb+" needs "+dir+" (the roles)")
		}
	}
}

// jsonPassing: every $variable of the path must be bound by Passing, and Passing
// must not pass the same variable name twice.
func (c *checker) jsonPassing(fn *types.Func, root *ast.CallExpr, links []link, complete bool) {
	if spread(root) || len(root.Args) < 2 {
		return
	}
	passed := map[string]bool{}
	var names []string
	passingOK := true
	for _, l := range links {
		if l.name != "Passing" {
			continue
		}
		if spread(l.call) {
			passingOK = false
			break
		}
		for _, a := range l.call.Args {
			if id, isID := ast.Unparen(a).(*ast.Ident); isID {
				if v, isVar := c.pass.TypesInfo.Uses[id].(*types.Var); isVar {
					if init := c.singleInit(v); init != nil {
						a = init // pass := q.Pass("x", n)
					}
				}
			}
			pc, ok := ast.Unparen(a).(*ast.CallExpr)
			if !ok || !isFunc(c.callee(pc), "Pass") || len(pc.Args) < 1 {
				passingOK = false
				break
			}
			s, ok := c.constString(pc.Args[0])
			if !ok {
				passingOK = false
				break
			}
			passed[s] = true
			names = append(names, s)
		}
		if !passingOK {
			break
		}
	}
	if d := firstDup(names); d != "" {
		c.report(root, "V013", "path variable $"+d+" is passed twice")
	}
	if !complete || !passingOK {
		return
	}
	pathArgs := []ast.Expr{root.Args[1]}
	if fn.Name() == "JSONTable" && len(root.Args) > 3 {
		pathArgs = append(pathArgs, root.Args[3:]...)
	}
	used := map[string]ast.Expr{}
	unknown := false
	// scan reads the Var("x") calls of a path expression, following a path
	// held in a variable that is assigned exactly once.
	var scan func(root ast.Expr, e ast.Expr, depth int)
	scan = func(at ast.Expr, e ast.Expr, depth int) {
		ast.Inspect(e, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if f := c.callee(n); isFunc(f, "Var") && len(n.Args) == 1 {
					if s, ok := c.constString(n.Args[0]); ok {
						used[s] = at
					} else {
						unknown = true
					}
				}
			case *ast.Ident:
				if !isNamed(c.pass.TypesInfo.TypeOf(n), "JSONPath") {
					return true
				}
				v, isVar := c.pass.TypesInfo.Uses[n].(*types.Var)
				if !isVar {
					return true
				}
				if init := c.singleInit(v); init != nil && depth < 4 {
					scan(at, init, depth+1)
				} else {
					unknown = true // a parameter, a field or a reassigned variable: its steps are not visible
				}
			}
			return true
		})
	}
	for _, a := range pathArgs {
		scan(a, a, 0)
	}
	if unknown || len(used) == 0 {
		return
	}
	for name, at := range used {
		if !passed[name] {
			c.report(at, "V022", "path variable $"+name+" is not passed: add Passing(Pass(\""+name+"\", value))")
		}
	}
}

func isNamed(t types.Type, name string) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == qlxPath && n.Obj().Name() == name
}

// varOrigin follows plain copies (w2 := w, var w2 = w) to the variable
// the value came from. known is false when the chain passes through a
// reassigned variable, whose value cannot be told from the source.
func (c *checker) varOrigin(o types.Object) (types.Object, bool) {
	seen := map[types.Object]bool{}
	for {
		init := c.singleInit(o) // builds assigns/reassigned on first call
		if c.reassigned[o] {
			return nil, false
		}
		if init == nil {
			return o, true
		}
		src := c.varObj(init)
		if src == nil {
			return o, true // w := NewWindow(...): w is the origin
		}
		if seen[src] {
			return nil, false
		}
		seen[src] = true
		o = src
	}
}

// windowPGName resolves e to its PostgreSQL window name when built with
// q.NewWindow("name", ...) directly or via single-assignment copies.
func (c *checker) windowPGName(e ast.Expr) (string, bool) {
	return c.windowPGNameDepth(e, 0)
}

func (c *checker) windowPGNameDepth(e ast.Expr, depth int) (string, bool) {
	if depth > 4 || e == nil {
		return "", false
	}
	if call, ok := ast.Unparen(e).(*ast.CallExpr); ok {
		if isFunc(c.callee(call), "NewWindow") && len(call.Args) >= 1 {
			if tv, ok := c.pass.TypesInfo.Types[call.Args[0]]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
				if name := constant.StringVal(tv.Value); name != "" {
					return name, true
				}
			}
		}
		return "", false
	}
	o := c.varObj(e)
	if o == nil {
		return "", false
	}
	init := c.singleInit(o)
	if init == nil && !c.selReassigned(o) {
		init = c.pkgVarInit(o)
	}
	if init == nil {
		return "", false
	}
	return c.windowPGNameDepth(init, depth+1)
}

// windowScope: Over(w.Spec()) or Over(w.Extend()) where w is not in this
// query's Windows(...) (or references a window defined later in Windows(...)).
func (c *checker) windowScope(root *ast.CallExpr, links []link, complete bool) {
	if !complete || spread(root) {
		return
	}
	defined := map[types.Object]bool{}
	definedNames := map[string]bool{}
	checkWith := func(a ast.Expr, reportAt ast.Expr, def map[types.Object]bool, defNames map[string]bool) {
		c.walkOuter(a, func(n ast.Node) {
			ce, ok := n.(*ast.CallExpr)
			if !ok {
				return
			}
			f := c.callee(ce)
			if f == nil || recvName(f) != "NamedWindow" || (f.Name() != "Spec" && f.Name() != "Extend") {
				return
			}
			sel, ok := ast.Unparen(ce.Fun).(*ast.SelectorExpr)
			if !ok {
				return
			}
			if name, knownName := c.windowPGName(sel.X); knownName {
				if defNames[name] {
					return
				}
				if c.varObj(sel.X) == nil {
					at := ast.Node(ce)
					if reportAt != nil {
						at = reportAt
					}
					c.report(at, "V020", "window "+strconv.Quote(name)+" is not defined in this query: add it with Windows(...)")
					return
				}
			}
			if o := c.varObj(sel.X); o != nil {
				// w2 := w; Over(w2.Spec()) refers to w's window.
				if orig, known := c.varOrigin(o); known && !def[orig] {
					at := ast.Node(ce)
					if reportAt != nil {
						at = reportAt
					}
					c.report(at, "V020", "window "+types.ExprString(sel.X)+" is not defined in this query: add it with Windows("+types.ExprString(sel.X)+")")
				}
			}
		})
	}
	for _, l := range links {
		if l.name != "Windows" {
			continue
		}
		if spread(l.call) {
			return
		}
		for _, a := range l.call.Args {
			// Check references inside a against windows defined earlier in Windows(...).
			checkWith(a, nil, defined, definedNames)
			if o := c.varObj(a); o != nil {
				if init := c.singleInit(o); init != nil && !c.reassigned[o] {
					checkWith(init, a, defined, definedNames)
				}
			}
			name, knownName := c.windowPGName(a)
			if knownName {
				definedNames[name] = true
			}
			o := c.varObj(a)
			if o == nil {
				if !knownName {
					return // a helper: unknown
				}
				continue
			}
			orig, known := c.varOrigin(o)
			if !known {
				if !knownName {
					return // a reassigned copy: unknown, stay silent
				}
				continue
			}
			defined[orig] = true
		}
	}
	check := func(a ast.Expr) { checkWith(a, nil, defined, definedNames) }
	for _, a := range root.Args {
		check(a)
	}
	for _, l := range links {
		if l.name == "Windows" {
			continue
		}
		for _, a := range l.call.Args {
			check(a)
		}
	}
}

func (c *checker) checkMergeAction(call *ast.CallExpr, stack []ast.Node) {
	for i := len(stack) - 2; i >= 0; i-- {
		if _, isLit := stack[i].(*ast.FuncLit); isLit {
			return
		}
		ce, ok := stack[i].(*ast.CallExpr)
		if !ok {
			continue
		}
		if qc := c.resolveQueryChain(ce); qc.kind != "" {
			if qc.kind != "Merge" {
				c.report(call, "V035", "MergeAction() is only valid in MERGE ... RETURNING")
			}
			return
		}
	}
}

func (c *checker) checkDMLPseudoCol(call *ast.CallExpr, method string, stack []ast.Node) {
	inDoUpdate := false
	hasStatement := false
	var targetTbl types.Object
	for i := len(stack) - 2; i >= 0; i-- {
		if _, isLit := stack[i].(*ast.FuncLit); isLit {
			break
		}
		ce, ok := stack[i].(*ast.CallExpr)
		if !ok {
			continue
		}
		if fn := c.callee(ce); fn != nil && recvName(fn) == "ConflictBuilder" &&
			(fn.Name() == "DoUpdate" || fn.Name() == "DoUpdateWhere") {
			inDoUpdate = true
		}
		qc := c.resolveQueryChain(ce)
		if qc.kind == "" {
			continue
		}
		hasStatement = true
		if qc.kind == "InsertInto" || qc.kind == "Update" || qc.kind == "DeleteFrom" || qc.kind == "Merge" {
			if qc.root != nil && len(qc.root.Args) == 1 && !spread(qc.root) {
				targetTbl = c.tableVar(qc.root.Args[0])
			}
			break
		}
	}
	if method == "Excluded" && hasStatement && !inDoUpdate {
		c.report(call, "V035", "Excluded() is only allowed inside ON CONFLICT DO UPDATE")
		return
	}
	if targetTbl == nil {
		return
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return
	}
	if s := c.resolveColSel(sel.X, 0); s != nil && c.isFieldSel(s) {
		if colTbl := c.tableVar(s.X); colTbl != nil && colTbl != targetTbl && c.comparable(targetTbl, colTbl) {
			c.report(call, "V035", method+"() references a column of "+colTbl.Name()+", but the target table is "+targetTbl.Name())
		}
	}
}

func (c *checker) varObj(e ast.Expr) types.Object {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		if v, ok := c.pass.TypesInfo.Uses[x].(*types.Var); ok {
			return v
		}
	case *ast.SelectorExpr:
		if v, ok := c.pass.TypesInfo.Uses[x.Sel].(*types.Var); ok {
			return v
		}
	}
	return nil
}

// comparable: two table symbols can be told apart by identity. When the write
// target is an alias, a symbol that is not a package-level table or another
// alias (a parameter, a field) may be that same alias under another name.
// Symmetrically, a copy or parameter of the target's own generated table
// type may be the target value itself, whichever side it is on.
func (c *checker) comparable(target, other types.Object) bool {
	if c.isAliasObj(target) {
		return c.isKnownTable(other)
	}
	if target.Type() != nil && other.Type() != nil && types.Identical(target.Type(), other.Type()) &&
		(!c.isKnownTable(target) || !c.isKnownTable(other)) {
		return false
	}
	return true
}

// foreignTargets: a conflict column or an assignment that names a column of
// a table other than the one written to.
// chunkElems lists the elements of a Chunks slice argument when it is
// a composite literal; any other spelling (a variable slice) is opaque
// and yields the argument itself, which assigns nothing.
func chunkElems(a ast.Expr) []ast.Expr {
	if lit, ok := ast.Unparen(a).(*ast.CompositeLit); ok {
		return lit.Elts
	}
	return []ast.Expr{a}
}

func (c *checker) foreignTargets(root *ast.CallExpr, links []link) {
	if len(root.Args) != 1 || spread(root) {
		return
	}
	tbl := c.tableVar(root.Args[0])
	if tbl == nil {
		return // alias or subquery: not resolvable
	}
	colTable := func(col ast.Expr) types.Object {
		base, _ := unwrapSubscript(col)
		if s := c.resolveColSel(base, 0); s != nil && c.isFieldSel(s) {
			return c.tableVar(s.X)
		}
		return nil
	}
	assigns := func(what string, args []ast.Expr) {
		for _, a := range args {
			ac, ok := ast.Unparen(a).(*ast.CallExpr)
			if !ok {
				continue
			}
			sel, ok := ast.Unparen(ac.Fun).(*ast.SelectorExpr)
			if !ok || c.callee(ac) == nil {
				continue
			}
			switch sel.Sel.Name {
			case "To", "ToX", "ToDefault", "ToNull", "ToIf", "ToOrDefault":
				if t := colTable(sel.X); t != nil && t != tbl && c.comparable(tbl, t) {
					c.report(a, "V026", what+" assigns "+types.ExprString(sel.X)+", a column of "+t.Name()+" while the statement writes to "+tbl.Name())
				}
			}
		}
	}
	for _, l := range links {
		switch l.name {
		case "Set", "Row", "DoUpdate", "ThenUpdate", "ThenInsert":
			assigns(l.name, l.call.Args)
		case "SetPatch":
			if len(l.call.Args) == 1 {
				if rv, ok := c.rowValuesCall(l.call.Args[0], 0); ok {
					assigns(l.name, rv.Args)
					continue
				}
				assigns(l.name, l.call.Args)
			}
		case "Values":
			// Values takes RowAssigners; RowValues(...) carries the column
			// assignments (also through a variable assigned once), a
			// generated insert type is opaque here.
			for _, a := range l.call.Args {
				if rv, ok := c.rowValuesCall(a, 0); ok {
					assigns(l.name, rv.Args)
					continue
				}
				assigns(l.name, []ast.Expr{a})
			}
		case "Chunks":
			// Chunks takes a slice of RowAssigners plus a chunk size:
			// judge the literal slice's elements like Values rows.
			if len(l.call.Args) > 0 {
				for _, a := range chunkElems(l.call.Args[0]) {
					if rv, ok := c.rowValuesCall(a, 0); ok {
						assigns(l.name, rv.Args)
						continue
					}
					assigns(l.name, []ast.Expr{a})
				}
			}
		case "DoUpdateWhere":
			if len(l.call.Args) > 1 {
				assigns(l.name, l.call.Args[1:])
			}
		case "Columns":
			for _, a := range l.call.Args {
				if t := colTable(a); t != nil && t != tbl && c.comparable(tbl, t) {
					c.report(a, "V026", "Columns names "+types.ExprString(a)+", a column of "+t.Name()+" while the INSERT writes to "+tbl.Name())
				}
			}
		case "OnConflict":
			for _, a := range l.call.Args {
				if t := colTable(a); t != nil && t != tbl && c.comparable(tbl, t) {
					c.report(a, "V026", "conflict column "+types.ExprString(a)+" belongs to "+t.Name()+", not to "+tbl.Name())
				}
			}
		}
	}
}
