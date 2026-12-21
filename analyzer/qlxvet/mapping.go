package qlxvet

// V018: the result type R of client.One[R](ctx, stmt) is not tied to the
// columns of stmt by the compiler. When the statement is a Select written out
// in the source (directly, through Tagged/Register, or as a package-level
// variable), the analyzer compares R with the selected items the way pgxexec
// will at run time:
//
//   - R with a ScanTargets method (generated rows, qlx rows, TupleN) is read
//     by position: same count, same Go types, same order;
//   - any other struct is read by name (field name or `db` tag against the
//     column name or alias): every column needs a field and every field a column;
//   - any other type is a scalar: the query must select exactly one column.
//
// It stays silent when something is not known: spread arguments, a statement
// held in a local variable, a name the analyzer cannot derive (an aggregate
// without alias), a type it cannot classify.

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"reflect"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

const qtPath = "github.com/noobmaisfier/qlx/qt"

// rowFuncs are the pgxexec entry points whose first type argument is the
// result type; the statement is the first argument that resolves to a Select.
var rowFuncs = map[string]bool{
	"All": true, "One": true, "Maybe": true, "Each": true, "Page": true,
	"AllScan": true, "OneScan": true, "EachScan": true,
	"PipeAll": true, "PipeOne": true,
	"NewStatic0": true, "NewStatic1": true, "NewStatic2": true, "NewStatic3": true, "NewStatic4": true,
}

func isPgxexec(path string) bool {
	return path == qlxPath+"/pgxexec" || path == "testdata/src/pgxexec" || path == "testdata/src/gm/pgxexec"
}

// colDesc describes the Go type of a selected column in terms that survive
// serialisation, so a Select returned by a helper of another package can be
// compared with a result type through a fact.
type colDesc struct {
	Full       string // the whole type, qualified by import path
	Inner      string // the type inside qt.Null[...], or Full
	InnerShort string // Inner qualified by package name, for messages
	Class      string // classOf(inner)
	Null       bool   // the type is qt.Null[...] (the column can be NULL)
}

func describe(t types.Type) *colDesc {
	if t == nil {
		return nil
	}
	t = types.Unalias(t)
	short := func(p *types.Package) string { return p.Name() }
	xc, null := isNullType(t)
	xc = types.Unalias(xc)
	return &colDesc{
		Full: types.TypeString(t, nil), Inner: types.TypeString(xc, nil), InnerShort: types.TypeString(xc, short),
		Class: classOf(xc), Null: null,
	}
}

type item struct {
	d    *colDesc // the Go type of the value, nil when unknown
	name string   // lower-cased output column name, "" when unknown
	text string   // source text, for messages
	// outer: a plain column of the optional side of an outer join, which
	// the type says is NOT NULL but a row without a match makes NULL.
	outer bool
}

func (c *checker) mappingCheck(call *ast.CallExpr) {
	id, typeArg := callTypeArg(call)
	if id == nil {
		return
	}
	fn := c.funcOf(id, call)
	if fn == nil || fn.Pkg() == nil || !isPgxexec(fn.Pkg().Path()) || !rowFuncs[fn.Name()] {
		return
	}
	r := c.firstTypeArg(id, typeArg)
	if r == nil || hasTypeParam(r) {
		return
	}
	var items []item
	found := false
	for _, a := range call.Args {
		if its, ok := c.selectItems(a, 0); ok {
			items = its
			found = true
			break
		}
	}
	if !found {
		return
	}
	if len(items) == 0 {
		c.report(call, "V018", fn.Name()+" expects result columns, but the statement has no RETURNING clause")
		return
	}
	c.mapResult(call, r, items)
}

// columnTable returns the table variable of a plain column item, looking
// through .As("alias").
func (c *checker) columnTable(a ast.Expr) types.Object {
	a = ast.Unparen(a)
	if call, ok := a.(*ast.CallExpr); ok {
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "As" && len(call.Args) == 1 {
			a = ast.Unparen(sel.X)
		}
	}
	if sel, ok := a.(*ast.SelectorExpr); ok && c.isColumn(sel) {
		return c.tableVar(sel.X)
	}
	return nil
}

// outerTables returns the table variables on the optional side of an outer
// join in the chain: the joined table of a LEFT JOIN, every table seen so far
// for a RIGHT JOIN, both sides of a FULL JOIN. Tables it cannot name (aliases,
// subqueries) are not listed, so they are never reported.
func (c *checker) outerTables(links []link) map[types.Object]bool {
	nullable := map[types.Object]bool{}
	var seen []types.Object
	// SelectQuery.From overwrites: only the last From is effective, so a
	// later From drops the tables of the earlier one from the seen set.
	var fromTables []types.Object
	for _, l := range links {
		if l.name != "From" && !joinMethods[l.name] {
			continue
		}
		var added []types.Object
		for _, a := range l.call.Args {
			if v := c.tableVar(a); v != nil {
				added = append(added, v)
			}
		}
		if l.name == "From" {
			for _, v := range fromTables {
				delete(nullable, v)
				for i, w := range seen {
					if w == v {
						seen = append(seen[:i], seen[i+1:]...)
						break
					}
				}
			}
			fromTables = added
		}
		switch l.name {
		case "LeftJoin", "NaturalLeftJoin":
			for _, v := range added {
				nullable[v] = true
			}
		case "RightJoin", "NaturalRightJoin":
			for _, v := range seen {
				nullable[v] = true
			}
		case "FullJoin", "NaturalFullJoin":
			for _, v := range seen {
				nullable[v] = true
			}
			for _, v := range added {
				nullable[v] = true
			}
		}
		seen = append(seen, added...)
	}
	return nullable
}

func identOf(e ast.Expr) *ast.Ident {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		return x
	case *ast.SelectorExpr:
		return x.Sel
	}
	return nil
}

func hasTypeParam(t types.Type) bool {
	switch x := types.Unalias(t).(type) {
	case *types.TypeParam:
		return true
	case *types.Pointer:
		return hasTypeParam(x.Elem())
	case *types.Slice:
		return hasTypeParam(x.Elem())
	case *types.Array:
		return hasTypeParam(x.Elem())
	case *types.Map:
		return hasTypeParam(x.Key()) || hasTypeParam(x.Elem())
	case *types.Named:
		if ta := x.TypeArgs(); ta != nil {
			for i := 0; i < ta.Len(); i++ {
				if hasTypeParam(ta.At(i)) {
					return true
				}
			}
		}
	}
	return false
}

// selectItems resolves e to the selected items of a Select: written out,
// wrapped in Tagged or Register, held in a variable, returned by a helper of
// this package (whose whole body is `return <Select chain>`), or returned by an
// exported helper of another package that exported a SelectFact. Anything else
// is unknown, and unknown stays silent.
func (c *checker) selectItems(e ast.Expr, depth int) ([]item, bool) {
	return c.selectItemsExtra(e, depth, nil)
}

// selectItemsExtra carries the links written outside the definition of the
// Select (helper().LeftJoin(...), the self-extensions of a variable): they
// come after the definition's own links, so outerTables sees the joins the
// rendered query actually has.
func (c *checker) selectItemsExtra(e ast.Expr, depth int, extra []link) ([]item, bool) {
	if depth > 4 {
		return nil, false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		root, links := chain(x)
		fn := c.callee(root)
		switch {
		case isFunc(fn, "SelectExists"):
			return []item{{d: describe(types.Typ[types.Bool]), name: "exists", text: "exists"}}, true
		}
		if qc := c.resolveQueryChain(x); qc.kind == "SelectExists" {
			return []item{{d: describe(types.Typ[types.Bool]), name: "exists", text: "exists"}}, true
		} else if qc.kind == "Select" && qc.root != nil {
			merged := append(append([]link{}, qc.links...), extra...)
			return c.itemsOf(qc.root, dedupeLinks(merged))
		} else if (qc.kind == "InsertInto" || qc.kind == "Update" || qc.kind == "DeleteFrom" || qc.kind == "Merge") && qc.root != nil && !qc.condExt {
			merged := dedupeLinks(append(append([]link{}, qc.links...), extra...))
			retLinks := findLinks(merged, "Returning")
			if len(retLinks) == 0 {
				return []item{}, true
			}
			var args []ast.Expr
			for _, rl := range retLinks {
				if spread(rl.call) {
					return nil, false
				}
				args = append(args, rl.call.Args...)
			}
			if len(args) == 0 {
				return []item{}, true
			}
			items := make([]item, len(args))
			for i, a := range args {
				items[i] = c.itemOf(a)
				// On INSERT/MERGE, OLD columns are NULL for inserted rows; on DELETE/MERGE, NEW columns are NULL for deleted rows.
				if pseudo := dmlPseudoMethod(a); (pseudo == "Old" && (qc.kind == "InsertInto" || qc.kind == "Merge")) ||
					(pseudo == "New" && (qc.kind == "DeleteFrom" || qc.kind == "Merge")) {
					items[i].outer = true
				}
			}
			return items, true
		}
		if _, left, right, ok := c.setOpOperands(root, fn); ok {
			lItems, okL := c.selectItems(left, depth+1)
			if !okL {
				return nil, false
			}
			if rItems, okR := c.selectItems(right, depth+1); okR && len(rItems) == len(lItems) {
				for i := range lItems {
					if rItems[i].outer {
						lItems[i].outer = true
					}
					if rItems[i].d != nil && rItems[i].d.Null && lItems[i].d != nil && !lItems[i].d.Null {
						d := *lItems[i].d
						d.Null = true
						lItems[i].d = &d
					}
				}
			}
			return lItems, true
		}
		switch {
		case isFunc(fn, "Tagged") && len(root.Args) == 2, isFunc(fn, "Register") && len(root.Args) == 2:
			return c.selectItemsExtra(root.Args[1], depth+1, append(append([]link{}, links...), extra...))
		case fn == nil:
			// A helper that is one `return <Select chain>`: activeUsers().Where(...)
			// selects what the helper selects.
			if lf := c.localFunc(root); lf != nil {
				if ret := c.helperReturn(lf); ret != nil {
					return c.selectItemsExtra(ret, depth+1, append(append([]link{}, links...), extra...))
				}
			}
			if hf := c.anyCallee(root); hf != nil && hf.Pkg() != nil && hf.Pkg() != c.pass.Pkg {
				var sf SelectFact
				if c.pass.ImportObjectFact(hf.Origin(), &sf) {
					// The fact carries the helper's own outer flags; the
					// tables of its items are not in this package, so links
					// added here cannot reclassify them.
					return sf.items(), true
				}
				var qf QueryFact
				if c.pass.ImportObjectFact(hf.Origin(), &qf) && len(qf.Items) > 0 {
					return qf.items(), true
				}
			}
		}
	case *ast.Ident, *ast.SelectorExpr:
		if id := identOf(x); id != nil {
			obj := c.pass.TypesInfo.Uses[id]
			if obj != nil && obj.Pkg() != nil && obj.Pkg() != c.pass.Pkg {
				var sf SelectFact
				if c.pass.ImportObjectFact(obj, &sf) {
					return sf.items(), true
				}
				var qf QueryFact
				if c.pass.ImportObjectFact(obj, &qf) && len(qf.Items) > 0 {
					return qf.items(), true
				}
			}
			if localInit, localExt, ok := c.localVarStateAt(x.Pos(), obj); ok {
				return c.selectItemsExtra(localInit, depth+1, append(append([]link{}, localExt...), extra...))
			}
			withExt := append(append([]link{}, c.extensionLinks(obj)...), extra...)
			if init := c.pkgVarInit(obj); init != nil && !c.selReassigned(obj) {
				return c.selectItemsExtra(init, depth+1, withExt)
			}
			if init := c.selectVarInit(obj); init != nil {
				return c.selectItemsExtra(init, depth+1, withExt)
			}
			if init := c.singleInit(obj); init != nil && !c.reassigned[obj] && !c.selReassigned(obj) {
				return c.selectItemsExtra(init, depth+1, withExt)
			}
		}
	}
	return nil, false
}

// itemsOf describes the items of a Select root call, or reports false when the
// list is not known (a spread argument other than ColList.Select(), no argument).
func (c *checker) itemsOf(root *ast.CallExpr, links []link) ([]item, bool) {
	args := root.Args
	if spread(root) {
		if items, ok := c.resolveColsFactItems(root, links); ok {
			return items, true
		}
		resolved, ok := c.resolveColsSelect(root)
		if !ok {
			return nil, false
		}
		args = resolved
	}
	if len(args) == 0 {
		return nil, false
	}
	outer := c.outerTables(links)
	items := make([]item, len(args))
	for i, a := range args {
		items[i] = c.itemOf(a)
		if t := c.columnTable(a); t != nil && outer[t] {
			items[i].outer = true
		}
	}
	return items, true
}

// resolveColsSelect resolves `q.Select(cols.Select()...)` where cols is built
// with `q.Cols(a, b, ...)` (inline, package var, or single-assignment local var).
func (c *checker) resolveColsFactItems(root *ast.CallExpr, links []link) ([]item, bool) {
	if len(root.Args) != 1 {
		return nil, false
	}
	call, ok := ast.Unparen(root.Args[0]).(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return nil, false
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Select" {
		return nil, false
	}
	id := identOf(sel.X)
	if id == nil {
		return nil, false
	}
	obj := c.pass.TypesInfo.Uses[id]
	if obj == nil || obj.Pkg() == nil || obj.Pkg() == c.pass.Pkg {
		return nil, false
	}
	var cf ColsFact
	if !c.pass.ImportObjectFact(obj, &cf) || len(cf.Items) == 0 {
		return nil, false
	}
	return (&SelectFact{Items: cf.Items}).items(), true
}

func (c *checker) resolveColsSelect(root *ast.CallExpr) ([]ast.Expr, bool) {
	if len(root.Args) != 1 {
		return nil, false
	}
	call, ok := ast.Unparen(root.Args[0]).(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return nil, false
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Select" {
		return nil, false
	}
	fn := c.callee(call)
	if fn == nil || fn.Name() != "Select" {
		return nil, false
	}
	return c.resolveColsExpr(sel.X, 0)
}

func (c *checker) resolveColsExpr(e ast.Expr, depth int) ([]ast.Expr, bool) {
	if depth > 4 {
		return nil, false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		if isFunc(c.callee(x), "Cols") && !spread(x) && len(x.Args) > 0 {
			return x.Args, true
		}
	case *ast.Ident, *ast.SelectorExpr:
		if id := identOf(x); id != nil {
			obj := c.pass.TypesInfo.Uses[id]
			if localInit, _, ok := c.localVarStateAt(x.Pos(), obj); ok {
				return c.resolveColsExpr(localInit, depth+1)
			}
			if init := c.pkgVarInit(obj); init != nil && !c.selReassigned(obj) {
				return c.resolveColsExpr(init, depth+1)
			}
			if init := c.selectVarInit(obj); init != nil {
				return c.resolveColsExpr(init, depth+1)
			}
		}
	}
	return nil, false
}

// selectVarInit returns the initializer of a local variable that holds a
// Select: `sel := q.Select(...)...`. The variable may be extended with
// `sel = sel.Where(...)`, `sel = sel.OrderBy(...)`, `sel = sel.LeftJoin(...).On(...)`
// and so on: no builder method changes the selected items, so the columns are
// those of the initializer. Any other assignment (another query, an address
// taken, a set operation) makes the variable unknown, and unknown stays silent.
func (c *checker) selectVarInit(obj types.Object) ast.Expr {
	if obj == nil {
		return nil
	}
	c.indexSelectVars()
	if c.selBad[obj] {
		return nil
	}
	return c.selInit[obj]
}

func (c *checker) selReassigned(obj types.Object) bool {
	c.indexSelectVars()
	return c.selBad[obj]
}

var typeChangingMethods = map[string]bool{
	"Union": true, "UnionAll": true, "Intersect": true, "IntersectAll": true, "Except": true, "ExceptAll": true,
}

// selfChainLinks unwinds a method chain that starts at the variable obj
// (`sel.LeftJoin(t).On(p)`) into its links, in call order.
func (c *checker) selfChainLinks(e ast.Expr, obj types.Object) []link {
	var rev []link
	for {
		call, ok := ast.Unparen(e).(*ast.CallExpr)
		if !ok {
			return nil
		}
		sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok || typeChangingMethods[sel.Sel.Name] {
			return nil
		}
		rev = append(rev, link{sel.Sel.Name, call})
		if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok {
			if c.pass.TypesInfo.Uses[id] != obj {
				return nil
			}
			break
		}
		e = sel.X
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev
}

// extendsSelf reports whether e is a method chain that starts at the variable
// obj and uses no set operation: `sel.Where(a).OrderBy(b)`.
func (c *checker) extendsSelf(e ast.Expr, obj types.Object) bool {
	for {
		call, ok := ast.Unparen(e).(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok || typeChangingMethods[sel.Sel.Name] {
			return false
		}
		if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok {
			return c.pass.TypesInfo.Uses[id] == obj
		}
		e = sel.X
	}
}

// localVarStateAt resolves the unconditional assignment to obj preceding usePos
// inside the innermost enclosing function body. When a variable (including a
// package-level variable) is reassigned sequentially in the same function, V018
// sees the active RHS rather than silently disabling the check.
func (c *checker) localVarStateAt(usePos token.Pos, obj types.Object) (ast.Expr, []link, bool) {
	if obj == nil || !usePos.IsValid() {
		return nil, nil, false
	}
	body := c.enclosingFuncBody(usePos)
	if body == nil {
		return nil, nil, false
	}
	var curExpr ast.Expr
	var curExt []link
	var hasExpr, ambiguous bool

	writesObjOrAddr := func(n ast.Node) bool {
		bad := false
		ast.Inspect(n, func(sub ast.Node) bool {
			if sub == nil || bad {
				return false
			}
			switch s := sub.(type) {
			case *ast.AssignStmt:
				for _, l := range s.Lhs {
					if id, ok := ast.Unparen(l).(*ast.Ident); ok &&
						(c.pass.TypesInfo.Uses[id] == obj || c.pass.TypesInfo.Defs[id] == obj) {
						bad = true
						return false
					}
				}
			case *ast.UnaryExpr:
				if s.Op == token.AND {
					if id, ok := ast.Unparen(s.X).(*ast.Ident); ok && c.pass.TypesInfo.Uses[id] == obj {
						bad = true
						return false
					}
				}
			}
			return true
		})
		return bad
	}

	var scanStmts func(stmts []ast.Stmt)
	scanStmts = func(stmts []ast.Stmt) {
		for _, st := range stmts {
			if st == nil || st.Pos() > usePos {
				return
			}
			if st.Pos() <= usePos && usePos <= st.End() {
				switch s := st.(type) {
				case *ast.BlockStmt:
					scanStmts(s.List)
				case *ast.IfStmt:
					if s.Init != nil && s.Init.End() < usePos {
						scanStmts([]ast.Stmt{s.Init})
					}
					if s.Body != nil && s.Body.Pos() <= usePos && usePos <= s.Body.End() {
						scanStmts(s.Body.List)
					} else if s.Else != nil && s.Else.Pos() <= usePos && usePos <= s.Else.End() {
						scanStmts([]ast.Stmt{s.Else})
					}
				}
				return
			}
			// Statement ends strictly before usePos.
			switch s := st.(type) {
			case *ast.AssignStmt:
				if writesObjOrAddr(s) {
					matched := false
					for i, l := range s.Lhs {
						id, ok := ast.Unparen(l).(*ast.Ident)
						if !ok {
							continue
						}
						isTarget := c.pass.TypesInfo.Uses[id] == obj || (s.Tok == token.DEFINE && c.pass.TypesInfo.Defs[id] == obj)
						if isTarget && len(s.Lhs) == len(s.Rhs) {
							matched = true
							rhs := s.Rhs[i]
							if s.Tok == token.ASSIGN && c.extendsSelf(rhs, obj) && !ambiguous {
								curExt = append(curExt, c.selfChainLinks(rhs, obj)...)
							} else {
								curExpr = rhs
								curExt = nil
								hasExpr = true
								ambiguous = false
							}
						}
					}
					if !matched {
						curExpr, curExt, hasExpr, ambiguous = nil, nil, false, true
					}
				}
			case *ast.DeclStmt:
				if gd, ok := s.Decl.(*ast.GenDecl); ok {
					for _, sp := range gd.Specs {
						if vs, ok := sp.(*ast.ValueSpec); ok && len(vs.Names) == len(vs.Values) {
							for i, n := range vs.Names {
								if c.pass.TypesInfo.Defs[n] == obj {
									curExpr, curExt, hasExpr, ambiguous = vs.Values[i], nil, true, false
								}
							}
						}
					}
				}
			case *ast.BlockStmt:
				scanStmts(s.List)
			default:
				if writesObjOrAddr(st) {
					curExpr, curExt, hasExpr, ambiguous = nil, nil, false, true
				}
			}
		}
	}
	scanStmts(body.List)
	if ambiguous || !hasExpr || curExpr == nil {
		return nil, nil, false
	}
	return curExpr, curExt, true
}

func (c *checker) enclosingFuncBody(pos token.Pos) *ast.BlockStmt {
	var best *ast.BlockStmt
	var bestSpan token.Pos
	for _, f := range c.pass.Files {
		if pos < f.Pos() || pos > f.End() {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil || pos < n.Pos() || pos > n.End() {
				return false
			}
			var body *ast.BlockStmt
			switch fn := n.(type) {
			case *ast.FuncDecl:
				body = fn.Body
			case *ast.FuncLit:
				body = fn.Body
			}
			if body != nil && body.Pos() <= pos && pos <= body.End() {
				span := body.End() - body.Pos()
				if best == nil || span < bestSpan {
					best, bestSpan = body, span
				}
			}
			return true
		})
	}
	return best
}

func (c *checker) indexSelectVars() {
	if c.selInit != nil {
		return
	}
	c.selInit = map[types.Object]ast.Expr{}
	c.selExt = map[types.Object][]link{}
	c.selCondExt = map[types.Object]bool{}
	c.selBad = map[types.Object]bool{}
	type scopeDepth struct{ branch, fn int }
	declDepth := map[types.Object]scopeDepth{}
	initAssigns := map[types.Object]int{}
	hasValueSpecInit := map[types.Object]bool{}
	inInit := false
	for _, f := range c.pass.Files {
		var depth scopeDepth
		var walk func(ast.Node)
		walk = func(n ast.Node) {
			if n == nil {
				return
			}
			switch n := n.(type) {
			case *ast.FuncDecl:
				prev := inInit
				inInit = n.Recv == nil && n.Name != nil && n.Name.Name == "init"
				if n.Body != nil {
					walk(n.Body)
				}
				inInit = prev
				return
			case *ast.IfStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt, *ast.ForStmt, *ast.RangeStmt:
				if rs, ok := n.(*ast.RangeStmt); ok {
					for _, e := range []ast.Expr{rs.Key, rs.Value} {
						if id, ok := e.(*ast.Ident); ok {
							if o := c.pass.TypesInfo.Uses[id]; o != nil {
								c.selBad[o] = true
							}
						}
					}
				}
				depth.branch++
				ast.Inspect(n, func(sub ast.Node) bool {
					if sub == nil || sub == n {
						return true
					}
					walk(sub)
					return false
				})
				depth.branch--
				return
			case *ast.FuncLit:
				depth.fn++
				ast.Inspect(n, func(sub ast.Node) bool {
					if sub == nil || sub == n {
						return true
					}
					walk(sub)
					return false
				})
				depth.fn--
				return
			case *ast.ValueSpec:
				if len(n.Names) == len(n.Values) {
					for i, id := range n.Names {
						if o := c.pass.TypesInfo.Defs[id]; o != nil {
							c.selInit[o] = n.Values[i]
							declDepth[o] = depth
							hasValueSpecInit[o] = true
						}
					}
				}
			case *ast.AssignStmt:
				for i, l := range n.Lhs {
					id, ok := l.(*ast.Ident)
					if !ok {
						continue
					}
					if n.Tok == token.DEFINE {
						if o := c.pass.TypesInfo.Defs[id]; o != nil {
							if len(n.Lhs) == len(n.Rhs) {
								c.selInit[o] = n.Rhs[i]
								declDepth[o] = depth
							}
							continue
						}
					}
					o := c.pass.TypesInfo.Uses[id]
					if o == nil {
						continue
					}
					if n.Tok == token.ASSIGN && len(n.Lhs) == len(n.Rhs) && c.extendsSelf(n.Rhs[i], o) {
						if declDepth[o] == depth {
							c.selExt[o] = append(c.selExt[o], c.selfChainLinks(n.Rhs[i], o)...)
						} else {
							c.selCondExt[o] = true
						}
						continue
					}
					if inInit && depth.branch == 0 && depth.fn == 0 && n.Tok == token.ASSIGN && len(n.Lhs) == len(n.Rhs) && !hasValueSpecInit[o] {
						if v, ok := o.(*types.Var); ok && v.Pkg() == c.pass.Pkg && v.Parent() == c.pass.Pkg.Scope() {
							initAssigns[o]++
							if initAssigns[o] == 1 {
								c.selInit[o] = n.Rhs[i]
								declDepth[o] = depth
								continue
							}
						}
					}
					c.selBad[o] = true
				}
			case *ast.UnaryExpr:
				if n.Op == token.AND {
					if id, ok := ast.Unparen(n.X).(*ast.Ident); ok {
						if o := c.pass.TypesInfo.Uses[id]; o != nil {
							c.selBad[o] = true
						}
					}
				}
			}
			ast.Inspect(n, func(sub ast.Node) bool {
				if sub == nil || sub == n {
					return true
				}
				walk(sub)
				return false
			})
		}
		walk(f)
	}
}

// localFunc resolves the function or method a call names when it is declared
// in the package being analysed.
func (c *checker) localFunc(call *ast.CallExpr) *types.Func {
	id := callIdent(call)
	if id == nil {
		return nil
	}
	fn, _ := c.pass.TypesInfo.Uses[id].(*types.Func)
	if fn == nil || fn.Pkg() != c.pass.Pkg {
		return nil
	}
	return fn
}

// helperReturn returns the expression a function of this package returns when
// its whole body is `return expr`. Anything else (several statements, several
// returns, a named result) is not followed: the answer is then "unknown", and
// unknown stays silent. A helper in another package is not followed either:
// the types of its body belong to that package's analysis.
func (c *checker) helperReturn(fn *types.Func) ast.Expr {
	if c.funcDecls == nil {
		c.funcDecls = map[types.Object]*ast.FuncDecl{}
		for _, f := range c.pass.Files {
			for _, d := range f.Decls {
				if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
					if o := c.pass.TypesInfo.Defs[fd.Name]; o != nil {
						c.funcDecls[o] = fd
					}
				}
			}
		}
	}
	fd := c.funcDecls[fn.Origin()]
	if fd == nil || len(fd.Body.List) != 1 || fd.Type.Results == nil || fd.Type.Results.NumFields() != 1 {
		return nil
	}
	if names := fd.Type.Results.List[0].Names; len(names) > 0 {
		return nil
	}
	ret, ok := fd.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil
	}
	return ret.Results[0]
}

// pkgVarInit returns the initializer of a package-level variable declared with
// a single value in this package.
func (c *checker) pkgVarInit(obj types.Object) ast.Expr {
	v, ok := obj.(*types.Var)
	if !ok || v.Pkg() != c.pass.Pkg || v.Parent() != c.pass.Pkg.Scope() {
		return nil
	}
	if c.varInits == nil {
		c.varInits = map[types.Object]ast.Expr{}
		for _, f := range c.pass.Files {
			for _, d := range f.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok {
					continue
				}
				for _, sp := range gd.Specs {
					vs, ok := sp.(*ast.ValueSpec)
					if !ok || len(vs.Names) != len(vs.Values) {
						continue
					}
					for i, n := range vs.Names {
						if o := c.pass.TypesInfo.Defs[n]; o != nil {
							c.varInits[o] = vs.Values[i]
						}
					}
				}
			}
		}
	}
	return c.varInits[obj]
}

// valueType is the Go type of the value an expression type produces:
// Expr[T], Named[T], AggExpr[T], and every column or expression type that
// embeds one of them.
func valueType(t types.Type) types.Type {
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil || n.Obj().Pkg().Path() != qlxPath {
		return nil
	}
	switch n.Obj().Name() {
	case "Expr", "Named", "AggExpr":
		if ta := n.TypeArgs(); ta != nil && ta.Len() > 0 {
			return ta.At(0)
		}
		return nil
	}
	st, ok := n.Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	for i := 0; i < st.NumFields(); i++ {
		if f := st.Field(i); f.Embedded() {
			if v := valueType(f.Type()); v != nil {
				return v
			}
		}
	}
	return nil
}

func (c *checker) itemOf(a ast.Expr) item {
	a = ast.Unparen(a)
	it := item{text: types.ExprString(a)}
	if tv, ok := c.pass.TypesInfo.Types[a]; ok {
		it.d = describe(valueType(tv.Type))
	}
	switch x := a.(type) {
	case *ast.CallExpr:
		if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "As" && len(x.Args) == 1 {
			if tv := c.pass.TypesInfo.Types[x.Args[0]]; tv.Value != nil && tv.Value.Kind() == constant.String {
				it.name = strings.ToLower(constant.StringVal(tv.Value))
			}
		} else if pseudo := dmlPseudoMethod(x); pseudo != "" {
			if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
				if sub := c.itemOf(sel.X); sub.name != "" {
					it.name = sub.name
				}
			}
		}
	case *ast.SelectorExpr:
		if v := c.tableVar(x.X); v != nil {
			if n, ok := types.Unalias(v.Type()).(*types.Named); ok {
				var tf TableFact
				if c.pass.ImportObjectFact(n.Obj(), &tf) {
					if col := tf.Cols[x.Sel.Name]; col != "" {
						it.name = strings.ToLower(col)
					}
				}
			}
		}
	}
	return it
}

func dmlPseudoMethod(a ast.Expr) string {
	call, ok := ast.Unparen(a).(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return ""
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if sel.Sel.Name == "Old" || sel.Sel.Name == "New" {
		return sel.Sel.Name
	}
	return ""
}

type field struct {
	goName string // Go field name
	name   string // lower-cased match key
	typ    types.Type
	pos    token.Pos
	end    token.Pos
}

// collectFields mirrors pgxexec: exported fields, `db` tags, "-" to skip,
// anonymous struct fields without a tag flattened.
func collectFields(st *types.Struct, out *[]field) {
	for i := 0; i < st.NumFields(); i++ {
		f := st.Field(i)
		tag, hasTag := reflect.StructTag(st.Tag(i)).Lookup("db")
		if f.Embedded() {
			if es, ok := f.Type().Underlying().(*types.Struct); ok && tag == "" {
				collectFields(es, out)
				continue
			}
		}
		if !f.Exported() {
			continue
		}
		name := f.Name()
		if hasTag {
			if tag == "-" {
				continue
			}
			name = tag
		}
		var end token.Pos
		if p := f.Pos(); p.IsValid() {
			end = p + token.Pos(len(f.Name()))
		}
		*out = append(*out, field{f.Name(), strings.ToLower(name), f.Type(), f.Pos(), end})
	}
}

func (c *checker) mapResult(call *ast.CallExpr, r types.Type, items []item) {
	name := types.TypeString(r, func(p *types.Package) string {
		if p == c.pass.Pkg {
			return ""
		}
		return p.Name()
	})

	// Positional: a ScanTargets method whose body we understood.
	if ms := types.NewMethodSet(types.NewPointer(r)); ms.Len() > 0 {
		if sel := ms.Lookup(nil, "ScanTargets"); sel != nil {
			c.mapPositional(call, r, name, sel, items)
			return
		}
	}

	st, isStruct := r.Underlying().(*types.Struct)
	if !isStruct {
		if _, isParam := r.(*types.TypeParam); isParam {
			// A type parameter: R may be a struct or a single value, unknown.
			return
		}
		if len(items) != 1 {
			c.report(call, "V018", name+" is not a struct, so the query must select exactly one column, but it selects "+strconv.Itoa(len(items)))
			return
		}
		if msg := mismatch(items[0], r); msg != "" {
			c.report(call, "V018", "column "+items[0].text+": "+msg+" ("+name+")")
		}
		return
	}
	var fields []field
	collectFields(st, &fields)
	if len(items) == 1 && isSingleValueType(r, fields) {
		// A struct that is one value (time.Time, qt.Null[T], sql.Scanner, ...).
		// When the type is one the analyzer classifies, the column is compared with it.
		if _, null := isNullType(r); null || classOf(r) != "" {
			if msg := mismatch(items[0], r); msg != "" {
				c.report(call, "V018", "column "+items[0].text+": "+msg+" ("+name+")")
			}
		}
		return
	}
	byName := map[string]field{}
	for _, f := range fields {
		if prev, dup := byName[f.name]; dup {
			var rel []analysis.RelatedInformation
			if prev.pos.IsValid() {
				rel = []analysis.RelatedInformation{{Pos: prev.pos, End: prev.end, Message: "first field mapped to " + strconv.Quote(f.name)}}
			}
			c.reportRich(call, "V018", "two fields of "+name+" ("+prev.goName+" and "+f.goName+") map to column "+strconv.Quote(f.name)+": tag one `db:\"-\"` or give it a distinct `db:\"...\"` tag", rel, nil)
			return
		}
		byName[f.name] = f
	}
	used := map[string]bool{}
	allNamed := true
	seen := map[string]bool{}
	for _, it := range items {
		if it.name == "" {
			allNamed = false
			continue
		}
		if seen[it.name] {
			c.report(call, "V018", "two columns of the query are called "+strconv.Quote(it.name)+" and "+name+" is read by name: both would go into one field; give one an alias with .As(...)")
			continue
		}
		seen[it.name] = true
		f, ok := byName[it.name]
		if !ok {
			c.report(call, "V018", name+" has no field for column "+strconv.Quote(it.name)+" (tag a field `db:\""+it.name+"\"`)")
			continue
		}
		used[f.name] = true
		if msg := mismatch(it, f.typ); msg != "" {
			var rel []analysis.RelatedInformation
			if f.pos.IsValid() {
				rel = []analysis.RelatedInformation{{Pos: f.pos, End: f.end, Message: "destination field " + name + "." + f.goName}}
			}
			c.reportRich(call, "V018", "column "+it.name+" into "+name+"."+f.goName+": "+msg, rel, nil)
		}
	}
	if allNamed {
		for _, f := range fields {
			if !used[f.name] {
				var rel []analysis.RelatedInformation
				if f.pos.IsValid() {
					rel = []analysis.RelatedInformation{{Pos: f.pos, End: f.end, Message: "unmatched field " + name + "." + f.goName}}
				}
				c.reportRich(call, "V018", "field "+name+"."+f.goName+" has no column in the query (tag it `db:\"-\"` to skip it)", rel, nil)
			}
		}
	}
}

func (c *checker) mapPositional(call *ast.CallExpr, r types.Type, name string, sel *types.Selection, items []item) {
	fn, ok := sel.Obj().(*types.Func)
	if !ok {
		return
	}
	var rf RowFact
	if !c.pass.ImportObjectFact(fn.Origin(), &rf) {
		return
	}
	if len(rf.Fields) != len(items) {
		c.report(call, "V018", name+" scans "+strconv.Itoa(len(rf.Fields))+" columns (its ScanTargets) but the query selects "+strconv.Itoa(len(items)))
		return
	}
	st, ok := r.Underlying().(*types.Struct)
	if !ok {
		if p, isPtr := r.Underlying().(*types.Pointer); isPtr {
			st, _ = p.Elem().Underlying().(*types.Struct)
		}
		if st == nil {
			return
		}
	}
	ftypes := map[string]types.Type{}
	for i := 0; i < st.NumFields(); i++ {
		ftypes[st.Field(i).Name()] = st.Field(i).Type()
	}
	for i, it := range items {
		if ft := ftypes[rf.Fields[i]]; ft != nil {
			if msg := mismatch(it, ft); msg != "" {
				c.report(call, "V018", "column "+strconv.Itoa(i+1)+" ("+it.text+") into "+name+"."+rf.Fields[i]+": "+msg)
			}
		}
	}
	// Same types in a different order cannot be seen by type; names can.
	norm := func(s string) string { return strings.ReplaceAll(strings.ToLower(s), "_", "") }
	for i, it := range items {
		if it.name == "" || norm(it.name) == norm(rf.Fields[i]) {
			continue
		}
		for j, f := range rf.Fields {
			if j != i && norm(f) == norm(it.name) {
				c.report(call, "V018", "column "+it.name+" (position "+strconv.Itoa(i+1)+") matches field "+name+"."+f+" (position "+strconv.Itoa(j+1)+"): ScanTargets reads by position, so the field order must follow the select order")
				return
			}
		}
	}
}

// ---- Go type compatibility ----

// isSingleValueType reports whether a struct type scans a single SQL column as
// a scalar value (no scannable fields, stdlib/pgtype/qt value wrapper, or
// custom sql.Scanner / RangeWriter). Mirrors pgxexec.isSingleValueStruct.
func isSingleValueType(r types.Type, fields []field) bool {
	if len(fields) == 0 || classOf(r) != "" {
		return true
	}
	if _, null := isNullType(r); null {
		return true
	}
	if n, ok := types.Unalias(r).(*types.Named); ok && n.Obj().Pkg() != nil {
		pkg := n.Obj().Pkg().Path()
		if pkg == "database/sql" || (strings.HasPrefix(pkg, "github.com/jackc/pgx/") && strings.HasSuffix(pkg, "/pgtype")) {
			return true
		}
	}
	ms := types.NewMethodSet(types.NewPointer(r))
	if sel := ms.Lookup(nil, "Scan"); sel != nil {
		if sig, ok := sel.Type().(*types.Signature); ok && sig.Params().Len() == 1 && sig.Results().Len() == 1 {
			return true
		}
	}
	for _, m := range []string{"RangeSetNull", "MultirangeSetNull"} {
		if ms.Lookup(nil, m) != nil {
			return true
		}
	}
	return false
}

func isNullType(t types.Type) (types.Type, bool) {
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil || n.Obj().Pkg().Path() != qtPath || n.Obj().Name() != "Null" {
		return t, false
	}
	if ta := n.TypeArgs(); ta != nil && ta.Len() == 1 {
		return ta.At(0), true
	}
	return t, false
}

// classOf buckets a type for the scan rules that matter; "" means unknown,
// and unknown never produces a finding.
func classOf(t types.Type) string {
	if n, ok := types.Unalias(t).(*types.Named); ok && n.Obj().Pkg() != nil {
		switch pkg, name := n.Obj().Pkg().Path(), n.Obj().Name(); {
		case pkg == "time" && name == "Time", pkg == qtPath && name == "Timestamptz":
			return "time"
		case pkg == qtPath && name == "ID":
			return "id"
		case pkg == qtPath && name == "Date":
			return "date"
		case pkg == qtPath && name == "Interval":
			return "interval"
		case pkg == qtPath && name == "TimeTZ":
			return "timetz"
		case pkg == qtPath && (name == "Range" || name == "Multirange"):
			return "range"
		case pkg == qtPath && name == "JSONB":
			return "json"
		case pkg == "net/netip" && (name == "Addr" || name == "Prefix"):
			return "inet"
		}
	}
	if a, ok := t.Underlying().(*types.Array); ok {
		if b, ok := a.Elem().Underlying().(*types.Basic); ok && b.Kind() == types.Uint8 && a.Len() == 16 {
			return "uuid"
		}
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch {
		case u.Info()&types.IsBoolean != 0:
			return "bool"
		case u.Info()&types.IsInteger != 0:
			return "int"
		case u.Info()&types.IsFloat != 0:
			return "float"
		case u.Info()&types.IsString != 0:
			return "string"
		}
	case *types.Slice:
		if b, ok := u.Elem().Underlying().(*types.Basic); ok && b.Kind() == types.Uint8 {
			return "bytes"
		}
		return "slice"
	}
	return ""
}

// mismatch explains why a column of Go type x cannot be read into y, or "".
func mismatch(it item, y types.Type) string {
	d := it.d
	if d == nil || y == nil {
		return ""
	}
	xNull := d.Null
	if it.outer && !xNull {
		xNull = true
	}
	y = types.Unalias(y)
	if d.Full == types.TypeString(y, nil) && !it.outer {
		return ""
	}
	yt, yNullable := y, false
	if p, ok := yt.(*types.Pointer); ok {
		yt, yNullable = types.Unalias(p.Elem()), true
	}
	if yc, ok := isNullType(yt); ok {
		yt, yNullable = types.Unalias(yc), true
	}
	a, b := d.Class, classOf(yt)
	if xNull && !yNullable {
		_, basic := yt.Underlying().(*types.Basic)
		nonNullRich := b == "time" || b == "id" || b == "date" || b == "interval" || b == "timetz" || b == "inet" || b == "uuid"
		if basic || nonNullRich {
			if it.outer {
				return "the column comes from the optional side of an outer join, so it can be NULL, but the field cannot hold it; wrap it with q.Nullable and read it into qt.Null[" + d.Inner + "] or a pointer"
			}
			return "the column can be NULL but the field cannot hold it; use qt.Null[" + d.Inner + "] or a pointer"
		}
	}
	short := func(p *types.Package) string { return p.Name() }
	if a == "id" && b == "id" && d.Inner != types.TypeString(yt, nil) {
		return "an id of " + d.InnerShort + " is read into " + types.TypeString(yt, short) + ", the id of another table"
	}
	if a == "" || b == "" || a == b {
		return ""
	}
	if a == "id" && b == "int" {
		return "" // the integer behind the id
	}
	if (a == "id" || a == "int") && b == "string" {
		return "an integer column is read into a string field, which gives its decimal text (\"196\"), not an opaque id or a label; read it into " + d.InnerShort + " (an id: convert with String() at the edge), or cast it in the query if the text is what you want"
	}
	num := func(c string) bool { return c == "int" || c == "float" }
	// Types that carry their own wire format (dates, intervals, ranges, inet,
	// uuid, time with zone): a column of one reads into a field of the same
	// kind, or into text, bytes or a JSON-ish value, which pgx can render. The
	// text-like side is never decided by the Go type alone (a uuid column may
	// be mapped to string, a range to a string alias), so it stays silent.
	rich := func(c string) bool {
		switch c {
		case "date", "interval", "timetz", "range", "inet", "uuid":
			return true
		}
		return false
	}
	vague := func(c string) bool { return c == "string" || c == "bytes" || c == "slice" || c == "json" }
	if rich(a) || rich(b) {
		switch {
		case vague(a) || vague(b):
			return ""
		case a == "date" && b == "time", a == "time" && b == "date":
			return "" // a date reads into time.Time and back
		}
	}
	if (a == "json" || b == "json") && (num(a) || num(b) || a == "bool" || b == "bool") {
		return "" // a JSON value may be a scalar
	}
	if a == "json" && (b == "string" || b == "bytes" || b == "slice" || b == "time") {
		// pgx's JSON codec hands the raw JSON to a string, []byte or
		// json.RawMessage, unmarshals it into slices and structs, and
		// into time.Time when the JSON value is a quoted timestamp:
		// the payload shape is data, not something the column type
		// alone can refuse.
		return ""
	}
	if b == "json" && (a == "string" || a == "bytes") {
		// The other way: qt.JSONB implements sql.Scanner, so its text codec
		// hands the text or bytes to it and it parses the JSON itself.
		return ""
	}
	switch {
	case num(a) && num(b):
		return "" // pgx plans int <-> float (a value that does not fit fails on that row)
	case num(a) && b == "string":
		return "" // pgx renders numbers as text
	case b == "string" && (a == "bool" || a == "bytes" || a == "slice"):
		return "" // not decided by the type
	case (b == "bytes" || b == "slice") && (a == "string" || a == "bytes"):
		return "" // text and bytea scan into byte slices and arrays alike
	}
	return a + " column (" + d.Inner + ") cannot be read into a " + b + " field (" + types.TypeString(yt, nil) + ")"
}

// funcOf resolves the function or method an identifier of a call names.
func (c *checker) funcOf(id *ast.Ident, call *ast.CallExpr) *types.Func {
	if fn, ok := c.pass.TypesInfo.Uses[id].(*types.Func); ok {
		return fn
	}
	// A method selected on a value: look at the selection as well.
	var sel *ast.SelectorExpr
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		sel = f
	case *ast.IndexExpr:
		sel, _ = ast.Unparen(f.X).(*ast.SelectorExpr)
	case *ast.IndexListExpr:
		sel, _ = ast.Unparen(f.X).(*ast.SelectorExpr)
	}
	if sel != nil {
		if s := c.pass.TypesInfo.Selections[sel]; s != nil {
			if fn, ok := s.Obj().(*types.Func); ok {
				return fn
			}
		}
	}
	return nil
}
