package qlxvet

import (
	"go/ast"
	"go/types"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// cte.go checks CTE composition and recursive rules (V036) and duplicate
// unaliased table names or duplicate aliases in the same FROM scope (V037).

type cteDef struct {
	name      string
	recursive bool
	notMat    bool
	hasSearch bool
	hasCycle  bool
	isDML     bool
	hasReturn bool
	anchor    ast.Expr
	step      ast.Expr
	body      ast.Expr
	call      *ast.CallExpr
}

// cteCallChecks checks standalone CTE methods/constructors that can be judged
// right at their call site (Recursive/Search/Cycle/SearchOrder/CycleMark).
func (c *checker) cteCallChecks(call *ast.CallExpr) {
	fn := c.callee(call)
	if fn == nil {
		return
	}
	sig, _ := fn.Type().(*types.Signature)
	if sig == nil {
		return
	}
	if sig.Recv() == nil {
		switch fn.Name() {
		case "Recursive", "RecursiveDistinct":
			c.checkRecursiveCTE(call, fn.Name())
		}
		return
	}
	if recvName(fn) != "CTE" {
		return
	}
	switch fn.Name() {
	case "SearchDepthFirst", "SearchBreadthFirst":
		if !spread(call) && len(call.Args) == 1 {
			if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
				if def, ok := c.resolveCTE(sel.X, 0); !ok || def.recursive {
					c.report(call, "V036", fn.Name()+" requires at least one BY column")
				}
			}
		}
	case "Cycle":
		if !spread(call) && len(call.Args) == 2 {
			if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
				if def, ok := c.resolveCTE(sel.X, 0); !ok || def.recursive {
					c.report(call, "V036", "Cycle requires at least one BY column")
				}
			}
		}
	case "NotMaterialized":
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
			if def, ok := c.resolveCTE(sel.X, 0); ok && def.isDML {
				c.report(call, "V036", "NotMaterialized is not allowed on a data-modifying CTE")
			}
		}
	}
}

func (c *checker) checkRecursiveCTE(call *ast.CallExpr, fnName string) {
	if len(call.Args) < 3 {
		return
	}
	anchor, stepFnExpr := call.Args[1], call.Args[2]
	if isTypedNilExpr(c.pass.TypesInfo.Types[anchor]) {
		c.report(call, "V040", fnName+" anchor query must not be nil")
		return
	}
	if fl, ok := ast.Unparen(stepFnExpr).(*ast.FuncLit); ok && fl.Body != nil {
		if stepExpr := singleReturnExpr(fl.Body); stepExpr != nil {
			c.checkRecursiveStep(call, fnName, anchor, stepExpr)
		}
	}
	aqc := c.resolveQueryExpr(anchor, 0)
	if aqc.kind == "Select" && aqc.root != nil && !spread(aqc.root) {
		for _, item := range aqc.root.Args {
			if name, ok := c.exactOutName(item); ok && name == "" && c.definitelyUnnamedAnchorItem(item) {
				c.report(item, "V036", "every column of a recursive CTE anchor needs a name (use a table column or .As(\"name\"))")
			}
		}
	}
}

func (c *checker) definitelyUnnamedAnchorItem(e ast.Expr) bool {
	ce, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	if sel, ok := ast.Unparen(ce.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "As" {
		return false
	}
	return c.callee(ce) != nil
}

var recursiveForbiddenClauses = map[string]bool{
	"Limit": true, "Offset": true, "FetchFirst": true,
	"Distinct": true, "DistinctOn": true,
	"GroupBy": true, "Having": true,
	"ForUpdate": true, "ForNoKeyUpdate": true, "ForShare": true, "ForKeyShare": true,
}

func (c *checker) checkRecursiveStep(cteCall *ast.CallExpr, fnName string, anchor, step ast.Expr) {
	if aw, ok1 := c.outWidthDepth(anchor, 0); ok1 {
		if sw, ok2 := c.outWidthDepth(step, 0); ok2 && aw != sw {
			c.reportRich(step, "V036", fnName+": anchor has "+strconv.Itoa(aw)+" columns, recursive step has "+strconv.Itoa(sw),
				[]analysis.RelatedInformation{{Pos: cteCall.Pos(), End: cteCall.End(), Message: "recursive CTE defined here"}}, nil)
		}
	}
	sqc := c.resolveQueryExpr(step, 0)
	if sqc.kind != "Select" {
		return
	}
	for _, l := range sqc.links {
		if recursiveForbiddenClauses[l.name] {
			c.report(l.call, "V036", l.name+" is not allowed in the recursive term of "+fnName)
		}
	}
}

func singleReturnExpr(body *ast.BlockStmt) ast.Expr {
	if body == nil || len(body.List) != 1 {
		return nil
	}
	ret, ok := body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil
	}
	return ret.Results[0]
}

func (c *checker) resolveCTE(e ast.Expr, depth int) (cteDef, bool) {
	if depth > 4 || e == nil {
		return cteDef{}, false
	}
	var out cteDef
	cur := ast.Unparen(e)
	for {
		ce, ok := cur.(*ast.CallExpr)
		if !ok {
			break
		}
		fn := c.callee(ce)
		if fn == nil {
			return cteDef{}, false
		}
		sig, _ := fn.Type().(*types.Signature)
		if sig != nil && sig.Recv() == nil {
			switch fn.Name() {
			case "NewCTE":
				if len(ce.Args) >= 2 {
					name, _ := c.constString(ce.Args[0])
					out.name = name
					out.body = ce.Args[1]
					out.call = ce
					bqc := c.resolveQueryExpr(ce.Args[1], 0)
					switch bqc.kind {
					case "InsertInto", "Update", "DeleteFrom", "Merge":
						out.isDML = true
						out.hasReturn = hasLink(bqc.links, "Returning")
					case "Select", "SelectExists", "SetOp":
						out.hasReturn = true
					}
					return out, true
				}
			case "Recursive", "RecursiveDistinct":
				if len(ce.Args) >= 3 {
					name, _ := c.constString(ce.Args[0])
					out.name = name
					out.recursive = true
					out.hasReturn = true
					out.anchor = ce.Args[1]
					out.step = ce.Args[2]
					out.call = ce
					return out, true
				}
			}
			return cteDef{}, false
		}
		sel, ok := ast.Unparen(ce.Fun).(*ast.SelectorExpr)
		if !ok || recvName(fn) != "CTE" {
			return cteDef{}, false
		}
		switch fn.Name() {
		case "NotMaterialized":
			out.notMat = true
		case "SearchDepthFirst", "SearchBreadthFirst":
			out.hasSearch = true
		case "Cycle":
			out.hasCycle = true
		}
		cur = ast.Unparen(sel.X)
	}
	id := identOf(cur)
	if id == nil {
		return cteDef{}, false
	}
	obj := c.pass.TypesInfo.Uses[id]
	if obj == nil || c.reassigned[obj] {
		return cteDef{}, false
	}
	init := c.singleInit(obj)
	if init == nil {
		init = c.pkgVarInit(obj)
	}
	if init == nil {
		return cteDef{}, false
	}
	sub, ok := c.resolveCTE(init, depth+1)
	if !ok {
		return cteDef{}, false
	}
	sub.notMat = sub.notMat || out.notMat
	sub.hasSearch = sub.hasSearch || out.hasSearch
	sub.hasCycle = sub.hasCycle || out.hasCycle
	return sub, true
}

func (c *checker) cteCheck(call *ast.CallExpr, stack []ast.Node) {
	inSink := c.handedToSink(call, stack)
	c.checkQueryCTEsAndAliases(call, map[string]bool{}, false, true, inSink, 0)
}

func (c *checker) handedToSink(call *ast.CallExpr, stack []ast.Node) bool {
	if len(stack) < 2 {
		return false
	}
	parent := stack[len(stack)-2]
	ce, ok := parent.(*ast.CallExpr)
	if !ok {
		return false
	}
	fn := c.anyCallee(ce)
	if fn == nil || fn.Pkg() == nil {
		return false
	}
	path, name := fn.Pkg().Path(), fn.Name()
	if path == qlxPath && (name == "Render" || name == "SQL" || name == "Resolve" || name == "Explain" || name == "Prepare" || name == "Tagged" || name == "Register") {
		return true
	}
	if isPgxexec(path) || (path == qpagePath && name == "Apply") {
		return true
	}
	return false
}

func (c *checker) checkQueryCTEsAndAliases(expr ast.Expr, outerCTEs map[string]bool, outerUnknown, topLevel, atSink bool, depth int) {
	if depth > 6 || expr == nil {
		return
	}
	ce, ok := ast.Unparen(expr).(*ast.CallExpr)
	if !ok {
		return
	}
	qc := c.resolveQueryChain(ce)
	if qc.kind == "" {
		return
	}
	if qc.kind == "Select" || qc.kind == "Update" || qc.kind == "DeleteFrom" || qc.kind == "Merge" {
		c.checkDuplicateScopeKeys(qc.kind, qc.root, qc.links)
	}

	active := make(map[string]bool, len(outerCTEs))
	for k, v := range outerCTEs {
		active[k] = v
	}
	withUnknown := outerUnknown
	type cteEntry struct {
		name string
		arg  ast.Expr
		def  cteDef
	}
	var locals []cteEntry
	anyRec := false
	seenWith := map[string]ast.Expr{}
	for _, wl := range findLinks(qc.links, "With") {
		if spread(wl.call) {
			withUnknown = true
			continue
		}
		for _, arg := range wl.call.Args {
			def, ok := c.resolveCTE(arg, 0)
			if !ok || def.name == "" {
				withUnknown = true
				continue
			}
			if def.recursive {
				anyRec = true
			}
			if prev, dup := seenWith[def.name]; dup {
				c.reportRich(arg, "V036", "duplicate CTE name "+strconv.Quote(def.name)+" in WITH clause",
					[]analysis.RelatedInformation{{Pos: prev.Pos(), End: prev.End(), Message: "first CTE with this name"}}, nil)
			} else {
				seenWith[def.name] = arg
			}
			if def.isDML && !topLevel {
				c.report(arg, "V036", "data-modifying CTE "+strconv.Quote(def.name)+" must be attached to the top-level statement, not a subquery")
			}
			active[def.name] = true
			locals = append(locals, cteEntry{def.name, arg, def})
		}
	}

	// Non-recursive forward reference check between siblings in the same WITH.
	if !anyRec && len(locals) > 1 {
		later := map[string]ast.Expr{}
		for _, e := range locals {
			later[e.name] = e.arg
		}
		for _, e := range locals {
			delete(later, e.name)
			if e.def.body != nil && len(later) > 0 {
				c.checkForwardCTERef(e.def.body, e.name, later)
			}
		}
	}

	// Recurse into CTE bodies (CTE bodies see previously declared active CTEs, and non-top-level DML CTE rule applies).
	for _, e := range locals {
		if e.def.body != nil {
			c.checkQueryCTEsAndAliases(e.def.body, active, withUnknown, false, atSink, depth+1)
		}
		if e.def.anchor != nil {
			c.checkQueryCTEsAndAliases(e.def.anchor, active, withUnknown, false, atSink, depth+1)
		}
	}

	// Check FROM/JOIN/USING CTE uses inside this query.
	for _, l := range qc.links {
		if !isScopeAdder(qc.kind, l.name) {
			continue
		}
		for _, a := range l.call.Args {
			if !isNamed(c.exprType(a), "CTE") {
				continue
			}
			def, ok := c.resolveCTE(a, 0)
			if !ok {
				continue
			}
			if def.isDML && !def.hasReturn {
				c.report(a, "V036", "data-modifying CTE "+strconv.Quote(def.name)+" cannot be read in "+l.name+" without Returning(...)")
			}
			if atSink && !withUnknown && def.name != "" && !active[def.name] {
				c.report(a, "V036", "CTE "+strconv.Quote(def.name)+" used in "+l.name+" is not attached via With(...)")
			}
		}
	}

	// Recurse into nested Subquery / Lateral / FromQuery.
	for _, l := range qc.links {
		switch l.name {
		case "FromQuery":
			if len(l.call.Args) == 1 {
				c.checkQueryCTEsAndAliases(l.call.Args[0], active, withUnknown, false, atSink, depth+1)
			}
		default:
			if isScopeAdder(qc.kind, l.name) {
				for _, a := range l.call.Args {
					if sc, ok := ast.Unparen(a).(*ast.CallExpr); ok {
						sfn := c.callee(sc)
						if (isFunc(sfn, "Subquery") || isFunc(sfn, "Lateral")) && len(sc.Args) >= 1 {
							c.checkQueryCTEsAndAliases(sc.Args[0], active, withUnknown, false, atSink, depth+1)
						}
					}
				}
			}
		}
	}
}

func (c *checker) checkForwardCTERef(body ast.Expr, curName string, later map[string]ast.Expr) {
	var walk func(n ast.Node, shadowed map[string]bool)
	walk = func(n ast.Node, shadowed map[string]bool) {
		if n == nil {
			return
		}
		if ce, ok := n.(*ast.CallExpr); ok {
			fn := c.callee(ce)
			if isMethod(fn, "With") {
				// Any subquery carrying its own .With(...) shadows sibling names it defines locally.
				sub := map[string]bool{}
				for k, v := range shadowed {
					sub[k] = v
				}
				for _, a := range ce.Args {
					if def, ok := c.resolveCTE(a, 0); ok && def.name != "" {
						sub[def.name] = true
					}
				}
				shadowed = sub
			}
			if fn != nil && scopeAdders[fn.Name()] {
				for _, a := range ce.Args {
					if !isNamed(c.exprType(a), "CTE") {
						continue
					}
					if def, ok := c.resolveCTE(a, 0); ok && def.name != "" && !shadowed[def.name] {
						if laterArg, isLater := later[def.name]; isLater {
							c.reportRich(a, "V036", "non-recursive CTE "+strconv.Quote(curName)+" references "+strconv.Quote(def.name)+" before it is defined in WITH",
								[]analysis.RelatedInformation{{Pos: laterArg.Pos(), End: laterArg.End(), Message: strconv.Quote(def.name) + " defined later here"}}, nil)
						}
					}
				}
			}
		}
		ast.Inspect(n, func(child ast.Node) bool {
			if child == n {
				return true
			}
			if child != nil {
				walk(child, shadowed)
			}
			return false
		})
	}
	walk(body, map[string]bool{})
}

func (c *checker) checkDuplicateScopeKeys(kind string, root *ast.CallExpr, links []link) {
	type seenKey struct {
		node ast.Node
		key  string
	}
	seen := map[string]seenKey{}
	record := func(n ast.Node, k string) {
		if k == "" {
			return
		}
		if prev, dup := seen[k]; dup {
			c.reportRich(n, "V037", "duplicate table or alias name "+strconv.Quote(k)+" in the same FROM scope (use .As(\"alias\"))",
				[]analysis.RelatedInformation{{Pos: prev.node.Pos(), End: prev.node.End(), Message: "first occurrence of " + strconv.Quote(k)}}, nil)
			return
		}
		seen[k] = seenKey{n, k}
	}

	if (kind == "Update" || kind == "DeleteFrom" || kind == "Merge") && root != nil && len(root.Args) >= 1 {
		if key := c.fromItemScopeKey(root.Args[0]); key != "" {
			record(root.Args[0], key)
		}
	}
	lastFromIdx := -1
	if kind == "Select" {
		for i, l := range links {
			if l.name == "From" {
				lastFromIdx = i
			}
		}
	}
	for i, l := range links {
		if !isScopeAdder(kind, l.name) {
			continue
		}
		if kind == "Select" && l.name == "From" && i != lastFromIdx {
			continue // SelectQuery.From overwrites any earlier From
		}
		if spread(l.call) {
			continue
		}
		for _, a := range l.call.Args {
			if key := c.fromItemScopeKey(a); key != "" {
				record(a, key)
			}
		}
	}
}

func (c *checker) fromItemScopeKey(e ast.Expr) string {
	e = ast.Unparen(e)
	if id := identOf(e); id != nil {
		if obj := c.pass.TypesInfo.Uses[id]; obj != nil && (c.reassigned[obj] || c.selReassigned(obj)) {
			return ""
		}
	}
	if isNamed(c.exprType(e), "CTE") {
		if ce, ok := e.(*ast.CallExpr); ok {
			if fn := c.callee(ce); isMethod(fn, "As") && len(ce.Args) == 1 {
				if alias, ok := c.constString(ce.Args[0]); ok && alias != "" {
					return alias
				}
				return ""
			}
		}
		if def, ok := c.resolveCTE(e, 0); ok {
			return def.name
		}
		return ""
	}
	if obj, info, ok := c.resolveNonTableSource(e); ok {
		if obj != nil && (c.reassigned[obj] || c.selReassigned(obj)) {
			return ""
		}
		return info.alias
	}
	if tv := c.tableVar(e); tv != nil {
		if c.isAliasObj(tv) {
			name := tv.Name()
			if idx := strings.Index(name, ".As("); idx >= 0 && strings.HasSuffix(name, ")") {
				if u, err := strconv.Unquote(name[idx+4 : len(name)-1]); err == nil {
					return u
				}
			}
			return ""
		}
		if !c.isKnownTable(tv) {
			return "" // parameter or reassigned table variable may carry a runtime alias
		}
		if tf := c.tableFactOf(tv); tf != nil && tf.Name != "" {
			return tf.Name
		}
	}
	if ce, ok := e.(*ast.CallExpr); ok {
		if sel, ok := ast.Unparen(ce.Fun).(*ast.SelectorExpr); ok {
			if fn := c.callee(ce); isMethod(fn, "Only") || isMethod(fn, "TableSample") {
				return c.fromItemScopeKey(sel.X)
			}
		}
	}
	return ""
}
