package qlxvet

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strconv"

	"golang.org/x/tools/go/analysis"
)

// cmds_check.go checks COPY/Batch rules (V038), Param/Prepare/Bind rules (V039),
// and remaining static shape/arity/window/JSON/XML/maintenance guards (V012/V013).

func (c *checker) cmdCheck(call *ast.CallExpr, stack []ast.Node) {
	c.checkParamDuplicateBinds(call)
	fn := c.anyCallee(call)
	if fn == nil || fn.Pkg() == nil {
		return
	}
	path := fn.Pkg().Path()
	name := fn.Name()

	// pgxexec checks
	if isPgxexec(path) {
		switch name {
		case "CopyIn":
			// pgxexec.CopyIn(ctx, db, st, rows) or Client/Tx.CopyIn(ctx, st, rows)
			stIdx := 2
			if recvName(fn) == "Client" || recvName(fn) == "Tx" {
				stIdx = 1
			}
			if len(call.Args) > stIdx {
				c.checkPgxexecCopyIn(call.Args[stIdx])
			}
		case "Queue":
			if recvName(fn) == "Batch" && len(call.Args) >= 1 {
				c.checkBatchQueue(call, call.Args[0])
			}
		}
		return
	}

	if path != qlxPath {
		return
	}
	sig, _ := fn.Type().(*types.Signature)
	if sig == nil {
		return
	}

	if sig.Recv() == nil {
		c.checkQlxFuncShape(call, name, stack)
		return
	}

	rn := recvName(fn)
	switch {
	case (rn == "CopyFromStdin" || rn == "CopyOut") && outermost(call, stack):
		c.checkCopyChain(call, rn == "CopyFromStdin")
	case rn == "WindowSpec" && outermost(call, stack):
		c.checkWindowSpecChain(call)
	case (rn == "AggExpr" || rn == "OrderedAgg") && name == "Over":
		c.checkAggOver(call)
	case rn == "SetQuery" && name == "OrderBy":
		c.checkSetOrderBy(call)
	case rn == "SelectQuery" && name == "Windows":
		c.checkDupWindows(call)
	case rn == "JSONArrayBuilder" && outermost(call, stack):
		c.checkJSONBuilder(call, "JSONArrayBuilder")
	case rn == "JSONObjectBuilder" && outermost(call, stack):
		c.checkJSONBuilder(call, "JSONObjectBuilder")
	case rn == "XMLColumn" && outermost(call, stack):
		c.checkXMLColumn(call)
	}
}

func (c *checker) checkPgxexecCopyIn(stExpr ast.Expr) {
	root, _ := c.unwrapCopyChain(stExpr)
	if root == nil {
		return
	}
	if isFunc(c.callee(root), "CopyIn") && !spread(root) && len(root.Args) == 1 {
		c.report(stExpr, "V038", "pgxexec.CopyIn requires at least one column in qlx.CopyIn(table, cols...)")
	}
}

func (c *checker) unwrapCopyChain(e ast.Expr) (*ast.CallExpr, []link) {
	ce, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		if id := identOf(e); id != nil {
			obj := c.pass.TypesInfo.Uses[id]
			if init := c.singleInit(obj); init != nil {
				return c.unwrapCopyChain(init)
			}
		}
		return nil, nil
	}
	return chain(ce)
}

func (c *checker) checkCopyChain(call *ast.CallExpr, from bool) {
	root, links := chain(call)
	rfn := c.callee(root)
	if rfn == nil {
		return
	}
	if from && rfn.Name() == "CopyIn" && len(root.Args) >= 1 {
		c.checkNoAlias(root.Args[0], "COPY")
	} else if !from && rfn.Name() == "CopyTableOut" && len(root.Args) >= 1 {
		c.checkNoAlias(root.Args[0], "COPY")
	}

	hasRejectLimit := false
	hasOnErrorIgnore := false
	withUnknown := false
	hasInline := hasLink(links, "InlineArgs")

	for _, l := range links {
		if l.name != "With" {
			continue
		}
		if spread(l.call) {
			withUnknown = true
			continue
		}
		for _, a := range l.call.Args {
			optCall, ok := ast.Unparen(a).(*ast.CallExpr)
			if !ok {
				// Package var WithFreeze / WithForceArray.
				if id := identOf(a); id != nil {
					if obj := c.pass.TypesInfo.Uses[id]; obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == qlxPath {
						switch obj.Name() {
						case "WithFreeze":
							if !from {
								c.report(a, "V038", "WithFreeze is only valid on COPY ... FROM")
							}
						case "WithForceArray":
							if from {
								c.report(a, "V038", "WithForceArray is only valid on COPY ... TO")
							}
						default:
							withUnknown = true
						}
					} else {
						withUnknown = true
					}
				} else {
					withUnknown = true
				}
				continue
			}
			ofn := c.callee(optCall)
			if ofn == nil {
				withUnknown = true
				continue
			}
			switch ofn.Name() {
			case "WithOnError":
				if !from {
					c.report(a, "V038", "WithOnError is only valid on COPY ... FROM")
				}
				if len(optCall.Args) == 1 {
					if v, ok := c.constString(optCall.Args[0]); ok {
						if v == "ignore" {
							hasOnErrorIgnore = true
						}
					} else {
						withUnknown = true
					}
				}
			case "WithRejectLimit":
				hasRejectLimit = true
				if !from {
					c.report(a, "V038", "WithRejectLimit is only valid on COPY ... FROM")
				}
			case "WithLogVerbosity", "WithForceNotNull", "WithForceNull":
				if !from {
					c.report(a, "V038", ofn.Name()+" is only valid on COPY ... FROM")
				}
			case "WithForceQuote":
				if from {
					c.report(a, "V038", "WithForceQuote is only valid on COPY ... TO")
				}
			case "WithFormat":
				if len(optCall.Args) == 1 {
					if v, ok := c.constString(optCall.Args[0]); ok && v == "json" && from {
						c.report(a, "V038", "WithFormat(CopyJSON) is only valid on COPY ... TO")
					}
				}
			case "WithHeader":
				if len(optCall.Args) == 1 {
					if n, ok := c.constInt64(optCall.Args[0]); ok && n > 1 && !from {
						c.report(a, "V038", "WithHeader("+strconv.FormatInt(n, 10)+") is only valid on COPY ... FROM")
					}
				}
			}
		}
	}
	if hasRejectLimit && !hasOnErrorIgnore && !withUnknown {
		c.report(call, "V038", "WithRejectLimit requires WithOnError(qlx.OnErrorIgnore)")
	}
	if hasInline {
		for _, l := range links {
			if l.name == "Where" {
				for _, pa := range l.call.Args {
					c.checkNoParamInside(pa, "InlineArgs COPY FROM ... WHERE")
				}
			}
		}
		if !from && rfn.Name() == "CopyQueryOut" && len(root.Args) == 1 {
			c.checkNoParamInside(root.Args[0], "InlineArgs COPY ... TO")
		}
		return
	}
	// COPY cannot take $n parameters unless InlineArgs() is used.
	// Only the last Where(...) on CopyFromStdin is active.
	inlineFix := func() []analysis.SuggestedFix {
		if !call.End().IsValid() || c.isGeneratedPos(call.Pos()) {
			return nil
		}
		return []analysis.SuggestedFix{{
			Message: "append .InlineArgs()",
			TextEdits: []analysis.TextEdit{{
				Pos:     call.End(),
				End:     call.End(),
				NewText: []byte(".InlineArgs()"),
			}},
		}}
	}
	if from {
		if wl := findLinks(links, "Where"); len(wl) > 0 {
			last := wl[len(wl)-1]
			if len(last.call.Args) == 1 && c.subtreeHasBoundParamOrConst(last.call.Args[0]) {
				c.reportRich(last.call, "V038", "COPY FROM ... WHERE with parameters requires .InlineArgs()", nil, inlineFix())
			}
		}
	} else if rfn.Name() == "CopyQueryOut" && len(root.Args) == 1 && c.subtreeHasBoundParamOrConst(root.Args[0]) {
		c.reportRich(call, "V038", "COPY (query) TO with bound parameters requires .InlineArgs()", nil, inlineFix())
	}
}

func (c *checker) checkBatchQueue(queueCall *ast.CallExpr, stExpr ast.Expr) {
	id := identOf(stExpr)
	if id == nil {
		return
	}
	obj := c.pass.TypesInfo.Uses[id]
	if orig, ok := c.varOrigin(obj); ok && orig != nil {
		obj = orig
	}
	renderExpr := c.stmtRenderSource(obj)
	if renderExpr == nil {
		return
	}
	if ce, ok := ast.Unparen(renderExpr).(*ast.CallExpr); ok && isFunc(c.callee(ce), "Execute") && len(ce.Args) > 1 {
		c.report(queueCall, "V038", "pgxexec.Batch.Queue cannot run qlx.Execute with bound arguments (use qlx.ExecuteInline or Client.Exec)")
	}
}

func (c *checker) stmtRenderSource(obj types.Object) ast.Expr {
	if obj == nil || c.reassigned[obj] {
		return nil
	}
	// singleInit covers both single-value initializers and 2-value
	// `st, err := qlx.Render(d, expr)` declarations.
	init := c.singleInit(obj)
	if init == nil {
		init = c.pkgVarInit(obj)
	}
	ce, ok := ast.Unparen(init).(*ast.CallExpr)
	if !ok {
		return nil
	}
	if fn := c.callee(ce); isFunc(fn, "Render") && len(ce.Args) >= 2 {
		return ce.Args[1]
	}
	return nil
}

func (c *checker) checkNoParamInside(e ast.Expr, ctx string) {
	if e == nil {
		return
	}
	ast.Inspect(e, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if t := c.exprType(x); isParamType(t) {
				c.report(x, "V039", "qlx.Param cannot be used inside "+ctx)
				return false
			}
		case *ast.Ident:
			if t := c.pass.TypesInfo.TypeOf(x); isParamType(t) {
				c.report(x, "V039", "qlx.Param cannot be used inside "+ctx)
			}
		}
		return true
	})
}

func (c *checker) checkParamDuplicateBinds(call *ast.CallExpr) {
	if call.Ellipsis.IsValid() {
		return
	}
	type bindEntry struct {
		pos  token.Pos
		end  token.Pos
		name string
	}
	seen := map[types.Object]bindEntry{}
	for _, a := range call.Args {
		ce, ok := ast.Unparen(a).(*ast.CallExpr)
		if !ok || len(ce.Args) != 1 {
			continue
		}
		sel, ok := ast.Unparen(ce.Fun).(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Bind" {
			continue
		}
		if !isParamType(c.exprType(sel.X)) {
			continue
		}
		pid := identOf(sel.X)
		if pid == nil {
			continue
		}
		obj := c.pass.TypesInfo.Uses[pid]
		if orig, ok := c.varOrigin(obj); ok && orig != nil {
			obj = orig
		}
		if obj == nil {
			continue
		}
		if prev, dup := seen[obj]; dup {
			c.reportRich(ce, "V039", "parameter "+obj.Name()+" is bound twice in the same call",
				[]analysis.RelatedInformation{{Pos: prev.pos, End: prev.end, Message: "first binding of " + obj.Name()}}, nil)
			continue
		}
		seen[obj] = bindEntry{ce.Pos(), ce.End(), obj.Name()}
	}
}

func (c *checker) checkQlxFuncShape(call *ast.CallExpr, name string, stack []ast.Node) {
	switch name {
	case "CopyQueryOut":
		if outermost(call, stack) && len(call.Args) == 1 && c.subtreeHasBoundParamOrConst(call.Args[0]) {
			var fixes []analysis.SuggestedFix
			if call.End().IsValid() && !c.isGeneratedPos(call.Pos()) {
				fixes = []analysis.SuggestedFix{{
					Message: "append .InlineArgs()",
					TextEdits: []analysis.TextEdit{{
						Pos:     call.End(),
						End:     call.End(),
						NewText: []byte(".InlineArgs()"),
					}},
				}}
			}
			c.reportRich(call, "V038", "COPY (query) TO with bound parameters requires .InlineArgs()", nil, fixes)
		}
	case "ExecuteInline":
		for i := 1; i < len(call.Args); i++ {
			c.checkNoParamInside(call.Args[i], "ExecuteInline")
		}
	case "Prepare":
		c.checkPrepare(call)
	case "CopyIn":
		if len(call.Args) >= 1 {
			c.checkNoAlias(call.Args[0], "COPY")
		}
	case "CopyTableOut":
		if len(call.Args) >= 1 {
			c.checkNoAlias(call.Args[0], "COPY")
		}
	case "Target":
		if len(call.Args) >= 1 {
			c.checkNoAlias(call.Args[0], "VACUUM/ANALYZE")
		}
	case "Repack":
		if len(call.Args) >= 2 {
			c.checkNoAlias(call.Args[1], "REPACK")
		}
	case "Truncate":
		if !spread(call) {
			for _, a := range call.Args {
				c.checkNoAlias(a, "TRUNCATE")
			}
		}
	case "LockTable":
		if !spread(call) {
			for i := 2; i < len(call.Args); i++ {
				c.checkNoAlias(call.Args[i], "LOCK TABLE")
			}
		}
	case "Cluster":
		if len(call.Args) >= 1 {
			c.checkNoAlias(call.Args[0], "CLUSTER")
		}
	case "AnalyzeTables":
		c.checkAnalyzeTables(call)
	case "Reindex":
		if len(call.Args) == 3 {
			if k, ok := c.constString(call.Args[0]); ok && (k == "SCHEMA" || k == "DATABASE") {
				if s, ok := c.constString(call.Args[1]); ok && s != "" {
					c.report(call.Args[1], "V013", "REINDEX "+k+" does not accept a schema name")
				}
			}
		}
	case "Rollup", "Cube", "GroupingSets":
		if !spread(call) && len(call.Args) == 0 {
			c.report(call, "V012", name+" requires at least one argument")
		}
	case "JSONColNested":
		if !spread(call) && len(call.Args) == 1 {
			c.report(call, "V012", "JSONColNested requires at least one column")
		}
	case "WithForceQuote", "WithForceNotNull", "WithForceNull", "NewForeignKey":
		if !spread(call) && len(call.Args) == 1 {
			c.report(call, "V012", name+" requires at least one item")
		}
	case "SeqScan", "TIDScan", "BitmapHeapScan", "DoNotScan", "NoGather", "Gather", "GatherMerge",
		"Partitionwise", "SemijoinUnique", "SemijoinNonUnique", "HashJoin":
		if !spread(call) && len(call.Args) == 0 {
			c.report(call, "V012", name+" requires at least one target")
		}
	case "JoinOrder", "Group", "GatherTogether", "PartitionwiseTogether":
		if !spread(call) && len(call.Args) < 2 {
			c.report(call, "V012", name+" requires at least two items")
		}
	case "Swappable":
		if !spread(call) && len(call.Args) < 2 {
			c.report(call, "V012", "Swappable requires at least two items")
		}
		for _, a := range call.Args {
			if ac, ok := ast.Unparen(a).(*ast.CallExpr); ok {
				if afn := c.callee(ac); isFunc(afn, "Group") || isFunc(afn, "Swappable") {
					c.report(a, "V013", "Swappable cannot contain "+afn.Name()+" sublists")
				}
			}
		}
	case "ForeignJoin":
		if !spread(call) && len(call.Args) == 0 {
			c.report(call, "V012", "ForeignJoin requires at least one group")
		}
		for _, a := range call.Args {
			if cl, ok := ast.Unparen(a).(*ast.CompositeLit); ok && len(cl.Elts) < 2 {
				c.report(a, "V012", "ForeignJoin group needs at least two targets")
			}
		}
	}
}

func (c *checker) checkNoAlias(e ast.Expr, stmt string) {
	if c.isAliasedExpr(e) {
		c.report(e, "V013", stmt+" does not accept an aliased table")
	}
}

func (c *checker) isAliasedExpr(e ast.Expr) bool {
	if ce, ok := ast.Unparen(e).(*ast.CallExpr); ok {
		if sel, ok := ast.Unparen(ce.Fun).(*ast.SelectorExpr); ok && isMethod(c.callee(ce), "As") {
			return true
		} else if ok && isMethod(c.callee(ce), "Only") {
			return c.isAliasedExpr(sel.X)
		}
	}
	tv := c.tableVar(e)
	return tv != nil && c.isAliasObj(tv)
}

func (c *checker) checkPrepare(call *ast.CallExpr) {
	if len(call.Args) < 2 {
		return
	}
	declsKnown := !spread(call)
	declared := map[types.Object]ast.Expr{}
	for i := 2; i < len(call.Args); i++ {
		dc, ok := ast.Unparen(call.Args[i]).(*ast.CallExpr)
		if !ok || !isFunc(c.callee(dc), "Declare") || len(dc.Args) < 1 {
			declsKnown = false
			continue
		}
		pid := identOf(dc.Args[0])
		if pid == nil {
			declsKnown = false
			continue
		}
		pobj := c.pass.TypesInfo.Uses[pid]
		if pobj == nil {
			declsKnown = false
			continue
		}
		if orig, ok := c.varOrigin(pobj); ok && orig != nil {
			pobj = orig
		}
		if prev, dup := declared[pobj]; dup {
			c.reportRich(dc, "V039", "parameter "+pobj.Name()+" declared twice in Prepare",
				[]analysis.RelatedInformation{{Pos: prev.Pos(), End: prev.End(), Message: "first Declare of " + pobj.Name()}}, nil)
		} else {
			declared[pobj] = dc
		}
	}
	stmtExpr := c.resolveInlineOrVarExpr(call.Args[1])
	if stmtExpr == nil {
		return
	}
	ast.Inspect(stmtExpr, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if obj := c.pass.TypesInfo.Uses[sel.Sel]; obj != nil && isParamType(obj.Type()) {
				keyObj := obj
				if orig, ok := c.varOrigin(obj); ok && orig != nil {
					keyObj = orig
				}
				if declsKnown && declared[keyObj] == nil {
					c.report(sel, "V039", "parameter "+obj.Name()+" used in Prepare has no Declare")
				}
				return false
			}
		}
		if id, ok := n.(*ast.Ident); ok {
			if obj := c.pass.TypesInfo.Uses[id]; obj != nil && isParamType(obj.Type()) {
				keyObj := obj
				if orig, ok := c.varOrigin(obj); ok && orig != nil {
					keyObj = orig
				}
				if declsKnown && declared[keyObj] == nil {
					c.report(id, "V039", "parameter "+obj.Name()+" used in Prepare has no Declare")
				}
			}
		}
		if ce, ok := n.(*ast.CallExpr); ok {
			if c.callBindsRawConstant(ce) {
				c.report(ce, "V039", "Prepare statements may only use typed Params, not bound constants")
			}
		}
		return true
	})
}

func (c *checker) resolveInlineOrVarExpr(e ast.Expr) ast.Expr {
	e = ast.Unparen(e)
	if id := identOf(e); id != nil {
		if obj := c.pass.TypesInfo.Uses[id]; obj != nil {
			if init := c.singleInit(obj); init != nil {
				return init
			}
		}
	}
	return e
}

var valueArgMethods = map[string]bool{
	"Eq": true, "Ne": true, "Gt": true, "Gte": true, "Lt": true, "Lte": true,
	"Like": true, "ILike": true, "SimilarTo": true, "Contains": true, "ContainedBy": true,
	"To": true,
}

func (c *checker) callBindsRawConstant(ce *ast.CallExpr) bool {
	fn := c.callee(ce)
	if fn == nil {
		return false
	}
	sig, _ := fn.Type().(*types.Signature)
	if sig == nil {
		return false
	}
	if sig.Recv() == nil && fn.Name() == "Val" && len(ce.Args) == 1 {
		return true
	}
	if sig.Recv() != nil && valueArgMethods[fn.Name()] && len(ce.Args) >= 1 {
		// Column/Expr value methods take raw T and always emit a bound constant slot.
		rn := recvName(fn)
		if rn != "Param" && rn != "SelectQuery" {
			return true
		}
	}
	return false
}

func (c *checker) subtreeHasBoundParamOrConst(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.Ident:
			if isParamType(c.pass.TypesInfo.TypeOf(x)) {
				found = true
				return false
			}
		case *ast.SelectorExpr:
			if isParamType(c.exprType(x)) {
				found = true
				return false
			}
		case *ast.CallExpr:
			if c.callBindsRawConstant(x) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func (c *checker) checkWindowSpecChain(call *ast.CallExpr) {
	root, links := chain(call)
	hasFrame := false
	hasBase := false
	if rfn := c.callee(root); isMethod(rfn, "Extend") || isMethod(rfn, "Spec") {
		hasBase = true
	}
	for _, l := range links {
		switch l.name {
		case "Extend", "Spec":
			hasBase = true
		case "Rows", "Range", "Groups":
			hasFrame = true
			if len(l.call.Args) == 2 {
				c.checkFrameBounds(l.call, l.call.Args[0], l.call.Args[1])
			}
		}
	}
	for _, l := range links {
		switch l.name {
		case "ExcludeCurrentRow", "ExcludeGroup", "ExcludeTies":
			if !hasFrame {
				c.report(l.call, "V012", l.name+" requires a frame clause (Rows, Range, or Groups)")
			}
		case "PartitionBy":
			if hasBase {
				c.report(l.call, "V013", "PartitionBy cannot be added to a WindowSpec built with Extend/Spec")
			}
		}
	}
}

func (c *checker) checkFrameBounds(call *ast.CallExpr, start, end ast.Expr) {
	sk, _ := c.frameBoundKind(start)
	ek, _ := c.frameBoundKind(end)
	if sk == 0 || ek == 0 {
		return
	}
	if sk == 5 {
		c.report(start, "V013", "frame start cannot be UnboundedFollowing")
		return
	}
	if ek == 1 {
		c.report(end, "V013", "frame end cannot be UnboundedPreceding")
		return
	}
	if sk > ek && !(sk == 2 && ek == 2) && !(sk == 4 && ek == 4) {
		c.report(call, "V013", "window frame start cannot come after frame end")
	}
}

// 1: UnboundedPreceding, 2: Preceding, 3: CurrentRow, 4: Following, 5: UnboundedFollowing
func (c *checker) frameBoundKind(e ast.Expr) (int, bool) {
	e = ast.Unparen(e)
	if id := identOf(e); id != nil {
		if obj := c.pass.TypesInfo.Uses[id]; obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == qlxPath {
			switch obj.Name() {
			case "UnboundedPreceding":
				return 1, true
			case "CurrentRow":
				return 3, true
			case "UnboundedFollowing":
				return 5, true
			}
		}
	}
	if ce, ok := e.(*ast.CallExpr); ok {
		if fn := c.callee(ce); isFunc(fn, "Preceding") {
			return 2, true
		} else if isFunc(fn, "Following") {
			return 4, true
		}
	}
	return 0, false
}

func (c *checker) checkAggOver(call *ast.CallExpr) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return
	}
	root, links := chainExpr(sel.X)
	if rfn := c.callee(root); rfn != nil && rfn.Name() == "GroupingFn" {
		c.report(call, "V013", "GROUPING(...) cannot be used as a window function (Over)")
		return
	}
	for _, l := range links {
		switch l.name {
		case "Distinct":
			c.report(l.call, "V013", "DISTINCT aggregate cannot be used as a window function (Over)")
		case "OrderBy":
			c.report(l.call, "V013", "aggregate with OrderBy cannot be used as a window function (Over); put OrderBy inside WindowSpec")
		case "WithinGroup":
			c.report(l.call, "V013", "ordered-set aggregate (WithinGroup) cannot be used as a window function (Over)")
		}
	}
}

func chainExpr(e ast.Expr) (*ast.CallExpr, []link) {
	ce, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return nil, nil
	}
	return chain(ce)
}

func (c *checker) checkSetOrderBy(call *ast.CallExpr) {
	if spread(call) {
		return
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return
	}
	var validCols map[string]bool
	if items, ok := c.selectItems(sel.X, 0); ok && len(items) > 0 {
		m := map[string]bool{}
		allNamed := true
		for _, it := range items {
			if it.name == "" {
				allNamed = false
				break
			}
			m[it.name] = true
		}
		if allNamed {
			validCols = m
		}
	}
	for _, a := range call.Args {
		tCall, baseCall := c.unwrapOrderTerm(a)
		if tCall == nil {
			continue
		}
		tfn := c.callee(baseCall)
		if tfn == nil {
			continue
		}
		if tfn.Name() == "ByName" {
			if validCols != nil && len(baseCall.Args) == 1 {
				if name, ok := c.exactOutName(baseCall.Args[0]); ok && name != "" && !validCols[name] {
					c.report(a, "V013", "SetQuery.OrderBy column "+strconv.Quote(name)+" is not one of the query's output columns")
				}
			}
			continue
		}
		if isMethod(tfn, "Asc") || isMethod(tfn, "Desc") || isMethod(tfn, "NullsFirst") || isMethod(tfn, "NullsLast") {
			c.report(a, "V013", "SetQuery.OrderBy must use s.ByName(...) rather than a table column or expression")
		}
	}
}

func (c *checker) unwrapOrderTerm(e ast.Expr) (top, base *ast.CallExpr) {
	cur, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return nil, nil
	}
	top = cur
	for {
		sel, ok := ast.Unparen(cur.Fun).(*ast.SelectorExpr)
		if !ok {
			return top, cur
		}
		fn := c.callee(cur)
		if fn != nil && fn.Name() == "ByName" {
			return top, cur
		}
		if fn != nil && orderSuffix[fn.Name()] {
			if next, ok := ast.Unparen(sel.X).(*ast.CallExpr); ok {
				cur = next
				continue
			}
		}
		return top, cur
	}
}

func (c *checker) checkDupWindows(call *ast.CallExpr) {
	if spread(call) {
		return
	}
	seen := map[string]ast.Expr{}
	for _, a := range call.Args {
		expr := a
		if id := identOf(expr); id != nil {
			if init := c.singleInit(c.pass.TypesInfo.Uses[id]); init != nil {
				expr = init
			}
		}
		ce, ok := ast.Unparen(expr).(*ast.CallExpr)
		if !ok || !isFunc(c.callee(ce), "NewWindow") || len(ce.Args) < 1 {
			continue
		}
		name, ok := c.constString(ce.Args[0])
		if !ok || name == "" {
			continue
		}
		if prev, dup := seen[name]; dup {
			c.reportRich(a, "V013", "duplicate WINDOW name "+strconv.Quote(name)+" in SelectQuery.Windows",
				[]analysis.RelatedInformation{{Pos: prev.Pos(), End: prev.End(), Message: "first window " + strconv.Quote(name)}}, nil)
		} else {
			seen[name] = a
		}
	}
}

func (c *checker) checkJSONBuilder(call *ast.CallExpr, kind string) {
	root, links := chain(call)
	rfn := c.callee(root)
	if rfn == nil {
		return
	}
	switch rfn.Name() {
	case "JSONArrayFrom":
		for _, l := range links {
			switch l.name {
			case "NullOnNull", "AbsentOnNull", "Filter":
				c.report(l.call, "V013", l.name+" is not allowed on JSONArrayFrom")
			}
		}
	case "JSONArray":
		for _, l := range links {
			if l.name == "Filter" {
				c.report(l.call, "V013", "Filter is only allowed on JSONArrayAgg")
			}
		}
	case "JSONObject":
		for _, l := range links {
			if l.name == "Filter" {
				c.report(l.call, "V013", "Filter is only allowed on JSONObjectAgg")
			}
		}
	}
}

func (c *checker) checkXMLColumn(call *ast.CallExpr) {
	root, links := chain(call)
	if !isFunc(c.callee(root), "XMLColOrdinality") {
		return
	}
	for _, l := range links {
		switch l.name {
		case "Path", "Default", "NotNull", "Nullable":
			c.report(l.call, "V013", l.name+" cannot be used on an XMLColOrdinality column")
		}
	}
}

var vacuumOnlyOpts = map[string]bool{
	"VacFull": true, "VacFreeze": true, "VacAnalyze": true,
	"VacNoTruncate": true, "VacNoIndexClean": true, "VacDisablePageSkipping": true,
	"VacParallel": true,
}

func (c *checker) checkAnalyzeTables(call *ast.CallExpr) {
	if len(call.Args) == 0 {
		return
	}
	cl, ok := ast.Unparen(call.Args[0]).(*ast.CompositeLit)
	if !ok {
		return
	}
	for _, elt := range cl.Elts {
		if id := identOf(elt); id != nil {
			if obj := c.pass.TypesInfo.Uses[id]; obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == qlxPath && vacuumOnlyOpts[obj.Name()] {
				c.report(elt, "V013", obj.Name()+" is a VACUUM option, not valid in AnalyzeTables")
			}
		} else if ce, ok := ast.Unparen(elt).(*ast.CallExpr); ok {
			if fn := c.callee(ce); isFunc(fn, "VacParallel") {
				c.report(elt, "V013", "VacParallel is a VACUUM option, not valid in AnalyzeTables")
			}
		}
	}
}

func (c *checker) constInt64(e ast.Expr) (int64, bool) {
	tv, ok := c.pass.TypesInfo.Types[e]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.Int {
		return 0, false
	}
	return constant.Int64Val(tv.Value)
}

func (c *checker) checkJoinMethodCall(call *ast.CallExpr) {
	fn := c.callee(call)
	if fn == nil || recvName(fn) != "JoinMethod" {
		return
	}
	if !spread(call) {
		switch fn.Name() {
		case "Using":
			if len(call.Args) == 0 {
				c.report(call, "V012", "JoinMethod.Using requires at least one target")
			}
		case "Together":
			if len(call.Args) < 2 {
				c.report(call, "V012", "JoinMethod.Together requires at least two targets")
			}
		}
	}
}
