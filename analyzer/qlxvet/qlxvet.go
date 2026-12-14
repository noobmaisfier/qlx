// Package qlxvet is the QLX static analyzer, written against
// golang.org/x/tools/go/analysis so it runs under `go vet -vettool`, gopls and
// golangci-lint, and is tested with analysistest.
//
// Findings (stable codes):
//
//	V001 discarded builder result (builders are immutable)
//	V002 UPDATE/DELETE chain handed on with neither Where nor All
//	V003 Register name not constant, or duplicated
//	V004 SQL/Render result or error discarded
//	V005 Register inside a function body
//	V006 column of a table that is not in the query's FROM/JOIN/USING scope
//	V007 aggregate mixed with bare columns and no GroupBy
//	V008 INSERT row that does not set every required column
//	V009 function, method or EXPLAIN option whose PostgreSQL version range does not cover -targets
//	V010 //qlx:ignore without a reason
//	V012 statement or clause missing a required part (UPDATE without Set, INSERT without row, MERGE without Using/On/When, ...)
//	V013 contradictory, duplicated or mismatched parts (column assigned twice, Limit with FetchFirst, set operands of different width, ONLY where PostgreSQL has none, ...)
//	V014 bare column next to a GroupBy that does not list its table
//	V015 EXPLAIN options that need ANALYZE or cannot be combined with it
//	V016 FOR ... OF a table that is not in the query's FROM/JOIN
//	V017 CTE SEARCH/CYCLE on a non-recursive CTE
//	V019 window function in WHERE/HAVING/ON/GROUP BY/SET/RETURNING/FILTER/MERGE
//	V020 named window used but not defined in the query
//	V021 table function without As, JSON_TABLE/XMLTable without alias or columns
//	V022 JSON path variable not passed, QUOTES combined with WITH WRAPPER
//	V023 GRANT/REVOKE missing or misdirected parts
//	V024 REFRESH CONCURRENTLY with NO DATA, SET CONSTRAINTS without a name
//	V025 SearchOrder/CycleMark on a CTE built without SEARCH/CYCLE
//	V026 conflict column or assignment naming a column of another table
//	V027 retired: ToOrDefault in a SET list no longer compiles (the code is not reused)
//	V028 FOR UPDATE/SHARE together with DISTINCT, GROUP BY, HAVING, aggregates or window functions
//	V029 SELECT DISTINCT ordered by a column that is not selected; DISTINCT ON not matching ORDER BY
//	V030 ToNull() on a column whose Go type cannot hold NULL
//	V031 qt.Opt[qt.Null[T]] struct field without omitzero in its json tag (unset, it cannot be marshaled)
//	V032 ORDER BY, LIMIT, OFFSET or FETCH FIRST on the SELECT given to Client.Page, Tx.Page or Window.Apply
//	V033 qpage.Sorts without a Tiebreak, duplicate or nullable keys, or ambiguous row struct fields
//	V018 result type that does not match the selected columns (count, names, Go types, nullability, order)
//
// A finding is suppressed by a comment on the same or the previous line:
//
//	//qlx:ignore <reason>
//
// With -audit every suppression is itself reported (V011) with its reason, so
// the count and the reasons are reviewable in CI output.
package qlxvet

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

const qlxPath = "github.com/noobmaisfier/qlx"

var (
	targetsFlag string
	auditFlag   bool
)

// Analyzer is the entry point.
var Analyzer = &analysis.Analyzer{
	Name:      "qlxvet",
	Doc:       "reports QLX misuse the type system cannot see (see package documentation)",
	Run:       run,
	FactTypes: []analysis.Fact{(*TableFact)(nil), (*VersionFact)(nil), (*RowFact)(nil), (*SelectFact)(nil)},
}

func init() {
	Analyzer.Flags.StringVar(&targetsFlag, "targets", "18,19", "comma-separated PostgreSQL majors the program must run on (V009)")
	Analyzer.Flags.BoolVar(&auditFlag, "audit", false, "report every //qlx:ignore with its reason (V011)")
}

type ignore struct {
	reason string
	pos    token.Pos
	used   bool
}

type checker struct {
	pass       *analysis.Pass
	regs       map[string]token.Position
	ignores    map[string]map[int]*ignore // file -> line -> ignore
	targets    []int
	reported   map[string]bool
	varInits   map[types.Object]ast.Expr // package-level variable initializers (V018)
	assigns    map[types.Object]ast.Expr // single-assignment variable initializers (V025)
	selInit    map[types.Object]ast.Expr // variable initializers, for the Select a variable holds (V018)
	selExt     map[types.Object][]link   // self-extension links of a variable (sel = sel.LeftJoin(...), ...)
	selCondExt map[types.Object]bool     // variables extended inside conditional/loop branches
	selBad     map[types.Object]bool     // variables reassigned to something else, or whose address is taken
	reassigned map[types.Object]bool
	aliases    map[aliasKey]types.Object // one object per (table variable, alias literal)
	funcDecls  map[types.Object]*ast.FuncDecl
	rowUses    map[*ast.CallExpr]rowUse // RowValues call-site classification
}

type rowUse struct {
	insertMaxRows int  // max row count of any INSERT Values/Chunks using this RowValues
	inSetPatch    bool // used in UpdateQuery.SetPatch(...)
	outside       bool // used outside Values/Chunks/SetPatch
}

func run(pass *analysis.Pass) (any, error) {
	exportFacts(pass)
	c := &checker{pass: pass, regs: map[string]token.Position{}, ignores: map[string]map[int]*ignore{}}
	for _, s := range strings.Split(targetsFlag, ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			c.targets = append(c.targets, n)
		}
	}
	sort.Ints(c.targets)
	for _, f := range pass.Files {
		c.collectIgnores(f)
	}
	c.exportSelectFacts()
	for _, f := range pass.Files {
		c.file(f)
	}
	if auditFlag {
		seenIg := map[*ignore]bool{}
		for _, byLine := range c.ignores {
			for _, ig := range byLine {
				if ig.reason != "" && !seenIg[ig] {
					seenIg[ig] = true
					pass.Reportf(ig.pos, "V011 suppressed finding: %s", ig.reason)
				}
			}
		}
	}
	return nil, nil
}

func (c *checker) collectIgnores(f *ast.File) {
	for _, cg := range f.Comments {
		for _, cm := range cg.List {
			txt := strings.TrimSpace(strings.TrimPrefix(cm.Text, "//"))
			if !strings.HasPrefix(txt, "qlx:ignore") {
				continue
			}
			reason := strings.TrimSpace(strings.TrimPrefix(txt, "qlx:ignore"))
			p := c.pass.Fset.Position(cm.Pos())
			if reason == "" {
				c.pass.Reportf(cm.Pos(), "V010 //qlx:ignore needs a reason: say why this finding is acceptable")
				continue
			}
			m := c.ignores[p.Filename]
			if m == nil {
				m = map[int]*ignore{}
				c.ignores[p.Filename] = m
			}
			ig := &ignore{reason: reason, pos: cm.Pos()}
			m[p.Line] = ig
			m[p.Line+1] = ig
		}
	}
}

func (c *checker) report(n ast.Node, code, msg string) {
	p := c.pass.Fset.Position(n.Pos())
	// A call can be reached through more than one walk (the file walk and the
	// descent into nested queries); report each finding once.
	key := p.String() + code + msg
	if c.reported[key] {
		return
	}
	if c.reported == nil {
		c.reported = map[string]bool{}
	}
	c.reported[key] = true
	if ig := c.ignores[p.Filename][p.Line]; ig != nil {
		ig.used = true
		return
	}
	c.pass.Reportf(n.Pos(), "%s %s", code, msg)
}

// callIdent decodes the function ident of a call, through an explicit
// generic instantiation (IndexExpr/IndexListExpr) when there is one.
func callIdent(call *ast.CallExpr) *ast.Ident {
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		return f.Sel
	case *ast.Ident:
		return f
	case *ast.IndexExpr:
		switch x := f.X.(type) {
		case *ast.SelectorExpr:
			return x.Sel
		case *ast.Ident:
			return x
		}
	case *ast.IndexListExpr:
		switch x := f.X.(type) {
		case *ast.SelectorExpr:
			return x.Sel
		case *ast.Ident:
			return x
		}
	}
	return nil
}

// callee returns the qlx function or method a call resolves to, or nil.
func (c *checker) callee(call *ast.CallExpr) *types.Func {
	id := callIdent(call)
	if id == nil {
		return nil
	}
	fn, _ := c.pass.TypesInfo.Uses[id].(*types.Func)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != qlxPath {
		return nil
	}
	return fn
}

func isFunc(fn *types.Func, name string) bool {
	if fn == nil || fn.Name() != name {
		return false
	}
	sig, _ := fn.Type().(*types.Signature)
	return sig != nil && sig.Recv() == nil
}

func isQLXValue(t types.Type) bool {
	if t == nil {
		return false
	}
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil {
		return false
	}
	return n.Obj().Pkg().Path() == qlxPath && n.Obj().Exported()
}

func embedsTableRefType(t types.Type) bool {
	if t == nil {
		return false
	}
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	return ok && embedsTableRef(n)
}

func isQLXImmutableReturn(fn *types.Func, t types.Type) bool {
	if fn == nil || fn.Pkg() == nil || t == nil {
		return false
	}
	path := fn.Pkg().Path()
	if isQLXValue(t) && (path == qlxPath || strings.HasPrefix(path, qlxPath+"/pgcat/")) {
		return true
	}
	if fn.Name() == "As" && embedsTableRefType(t) {
		return true
	}
	return false
}

func isQLXGeneratedFile(f *ast.File) bool {
	for _, cg := range f.Comments {
		for _, cm := range cg.List {
			if cm.Pos() > f.Package {
				return false
			}
			if strings.HasPrefix(cm.Text, "// Code generated by qlx;") {
				return true
			}
		}
	}
	return false
}

func (c *checker) file(f *ast.File) {
	qlxGen := isQLXGeneratedFile(f)
	var stack []ast.Node
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch n := n.(type) {
		case *ast.ExprStmt:
			c.discarded(n)
		case *ast.DeferStmt:
			c.checkDiscardedCall(n.Call)
		case *ast.GoStmt:
			c.checkDiscardedCall(n.Call)
		case *ast.AssignStmt:
			c.ignoredError(n)
			c.checkDiscardedAssign(n)
		case *ast.CompositeLit:
			c.gapLit(n)
		case *ast.StructType:
			if !qlxGen {
				c.optOmitZero(n)
			}
		case *ast.CallExpr:
			c.register(n, stack)
			c.unboundedDML(n, stack)
			c.versionGate(n)
			c.shapeCall(n, stack)
			c.rowValuesRequiredCheck(n, stack)
			c.mappingCheck(n)
			c.nullAssign(n)
			c.gapCall(n, stack)
			c.pageCall(n)
			if outermost(n, stack) {
				// A chain inside another QLX call is reached by that
				// call's own descent, with the outer query's tables in scope
				// (EXISTS and LATERAL subqueries use them); checking it again
				// here with an empty scope would report valid correlated
				// subqueries.
				if !c.insideQLXCall(stack) {
					c.chainChecks(n, nil)
				}
				c.shapeChain(n, stack)
				c.gapChain(n, stack)
			}
		}
		return true
	})
}

// outermost reports whether call is the last call of its method chain.
// Parentheses wrapping call are transparent so `(q.Select(...)).LeftJoin(...)`
// does not analyze the inner Select without its outer chain links.
func outermost(call *ast.CallExpr, stack []ast.Node) bool {
	var cur ast.Expr = call
	for i := len(stack) - 2; i >= 0; i-- {
		if p, ok := stack[i].(*ast.ParenExpr); ok {
			cur = p
			continue
		}
		if sel, ok := stack[i].(*ast.SelectorExpr); ok && sel.X == cur {
			return false
		}
		break
	}
	return true
}

func (c *checker) discarded(s *ast.ExprStmt) {
	call, ok := ast.Unparen(s.X).(*ast.CallExpr)
	if !ok {
		return
	}
	c.checkDiscardedCall(call)
}

func (c *checker) checkDiscardedAssign(a *ast.AssignStmt) {
	if len(a.Lhs) != len(a.Rhs) {
		return
	}
	for i, lhs := range a.Lhs {
		id, ok := ast.Unparen(lhs).(*ast.Ident)
		if !ok || id.Name != "_" {
			continue
		}
		if call, ok := ast.Unparen(a.Rhs[i]).(*ast.CallExpr); ok {
			c.checkDiscardedCall(call)
		}
	}
}

func (c *checker) checkDiscardedCall(call *ast.CallExpr) {
	if call == nil {
		return
	}
	fn := c.anyCallee(call)
	if fn == nil || (fn.Pkg() != nil && fn.Pkg().Path() == qlxPath && isFunc(fn, "Register")) {
		return
	}
	if fn.Pkg() != nil && fn.Pkg().Path() == qlxPath && (isFunc(fn, "SQL") || isFunc(fn, "Render")) {
		c.report(call, "V004", "result of "+fn.Name()+" is discarded: the rendered statement and its error are lost")
		return
	}
	if tv, ok := c.pass.TypesInfo.Types[call]; ok && isQLXImmutableReturn(fn, tv.Type) {
		c.report(call, "V001", "result of "+fn.Name()+" is discarded: QLX builders are immutable, so this call has no effect (assign the result)")
	}
}

func (c *checker) ignoredError(a *ast.AssignStmt) {
	if len(a.Rhs) != 1 {
		return
	}
	call, ok := ast.Unparen(a.Rhs[0]).(*ast.CallExpr)
	if !ok {
		return
	}
	fn := c.callee(call)
	if !isFunc(fn, "SQL") && !isFunc(fn, "Render") {
		return
	}
	if id, ok := a.Lhs[len(a.Lhs)-1].(*ast.Ident); ok && id.Name == "_" {
		c.report(call, "V004", "the error from "+fn.Name()+" is ignored: an unbound parameter or a version-gated feature would go unnoticed")
	}
}

func (c *checker) register(call *ast.CallExpr, stack []ast.Node) {
	if !isFunc(c.callee(call), "Register") || len(call.Args) == 0 {
		return
	}
	tv := c.pass.TypesInfo.Types[call.Args[0]]
	if tv.Value == nil || tv.Value.Kind() != constant.String {
		c.report(call, "V003", "Register needs a constant string name so snapshots and `qlx prepare` output are stable")
	} else {
		name := constant.StringVal(tv.Value)
		pos := c.pass.Fset.Position(call.Pos())
		if name == "" {
			c.report(call, "V003", "Register with an empty name panics")
		} else if first, dup := c.regs[name]; dup {
			c.report(call, "V003", "statement name \""+name+"\" is already registered at "+first.String()+": Register panics on duplicates")
		} else {
			c.regs[name] = pos
		}
	}
	for i := len(stack) - 2; i >= 0; i-- {
		switch fn := stack[i].(type) {
		case *ast.FuncLit:
			c.report(call, "V005", "Register inside a function literal: it runs every time the function does and panics the second time")
			return
		case *ast.FuncDecl:
			if fn.Name.Name != "init" || fn.Recv != nil {
				c.report(call, "V005", "Register inside function "+fn.Name.Name+": declare registered statements at package level (or in init) so the name is registered exactly once")
			}
			return
		}
	}
}

// link is one method call of a chain.
type link struct {
	name string
	call *ast.CallExpr
}

// chain unwinds X.A(..).B(..) into its root call and the links in call order.
func chain(call *ast.CallExpr) (root *ast.CallExpr, links []link) {
	cur := call
	for {
		sel, ok := ast.Unparen(cur.Fun).(*ast.SelectorExpr)
		if !ok {
			break
		}
		inner, ok := ast.Unparen(sel.X).(*ast.CallExpr)
		if !ok {
			break
		}
		links = append(links, link{sel.Sel.Name, cur})
		cur = inner
	}
	for i, j := 0, len(links)-1; i < j; i, j = i+1, j-1 {
		links[i], links[j] = links[j], links[i]
	}
	return cur, links
}

func hasLink(ls []link, names ...string) bool {
	for _, l := range ls {
		for _, n := range names {
			if l.name == n {
				return true
			}
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Resolving a query chain rooted in a helper call or a variable
// ---------------------------------------------------------------------------
//
// chain() unwraps a chain to its innermost call. When that root is written
// out (q.Select(...), q.Update(...), ...) the chain is literal. When it is a
// call to a helper that is one `return <chain>`, a variable assigned once
// (possibly extended with `sel = sel.Where(...)`), or a Tagged/Register
// wrapper, the chain is resolved to the literal root and the links written
// at the use site are appended after the links of the definition. When no
// literal root can be found (a helper of another package, a parameter), the
// kind is read from the type of the root (SelectQuery, UpdateQuery, ...) and
// root stays nil: only checks that read the visible links and never guess
// about the invisible head of the chain may run on it.

type qchain struct {
	root    *ast.CallExpr // literal q.Select/q.Update/... root, or nil when unresolved
	links   []link
	kind    string // Select, SelectExists, Update, DeleteFrom, InsertInto, Merge
	condExt bool   // chain went through a variable extended inside an if/switch/loop
}

func queryKindOfFunc(fn *types.Func) string {
	switch {
	case isFunc(fn, "Select"):
		return "Select"
	case isFunc(fn, "SelectExists"):
		return "SelectExists"
	case isFunc(fn, "Update"):
		return "Update"
	case isFunc(fn, "DeleteFrom"):
		return "DeleteFrom"
	case isFunc(fn, "InsertInto"):
		return "InsertInto"
	case isFunc(fn, "Merge"):
		return "Merge"
	}
	return ""
}

func queryKindOfType(t types.Type) string {
	if t == nil {
		return ""
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil || n.Obj().Pkg().Path() != qlxPath {
		return ""
	}
	switch n.Obj().Name() {
	case "SelectQuery":
		return "Select"
	case "UpdateQuery":
		return "Update"
	case "InsertQuery":
		return "InsertInto"
	case "DeleteQuery":
		return "DeleteFrom"
	case "MergeQuery":
		return "Merge"
	}
	return ""
}

func (c *checker) exprType(e ast.Expr) types.Type {
	if e == nil {
		return nil
	}
	if t := c.pass.TypesInfo.TypeOf(e); t != nil {
		return t
	}
	if tv, ok := c.pass.TypesInfo.Types[ast.Unparen(e)]; ok {
		return tv.Type
	}
	return nil
}

func dedupeLinks(ls []link) []link {
	seen := map[*ast.CallExpr]bool{}
	out := ls[:0]
	for _, l := range ls {
		if seen[l.call] {
			continue
		}
		seen[l.call] = true
		out = append(out, l)
	}
	return out
}

// varHeadedMethod reports whether call is a builder method on a non-call
// receiver (sel.Where(...), pkg.Sel.OrderBy(...)): chain() stops at call
// itself in that case, so call is the first link and its receiver is the base.
func (c *checker) varHeadedMethod(call *ast.CallExpr) (ast.Expr, link, bool) {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil, link{}, false
	}
	fn := c.callee(call)
	if fn == nil {
		return nil, link{}, false
	}
	sig, _ := fn.Type().(*types.Signature)
	if sig == nil || sig.Recv() == nil {
		return nil, link{}, false
	}
	recv := ast.Unparen(sel.X)
	if _, isCall := recv.(*ast.CallExpr); isCall {
		return nil, link{}, false
	}
	return recv, link{sel.Sel.Name, call}, true
}

func (c *checker) queryVarInit(obj types.Object) ast.Expr {
	if obj == nil {
		return nil
	}
	if init := c.pkgVarInit(obj); init != nil && !c.selReassigned(obj) {
		return init
	}
	if init := c.selectVarInit(obj); init != nil {
		return init
	}
	return c.singleInit(obj)
}

func (c *checker) extensionLinks(obj types.Object) []link {
	if obj == nil {
		return nil
	}
	c.indexSelectVars()
	ls := c.selExt[obj]
	if len(ls) == 0 {
		return nil
	}
	out := make([]link, len(ls))
	copy(out, ls)
	return out
}

func (c *checker) hasCondExt(obj types.Object) bool {
	if obj == nil {
		return false
	}
	c.indexSelectVars()
	return c.selCondExt[obj]
}

func (c *checker) resolveQueryChain(call *ast.CallExpr) qchain {
	return c.resolveQueryExpr(call, 0)
}

func (c *checker) resolveQueryExpr(e ast.Expr, depth int) qchain {
	if depth > 5 || e == nil {
		return qchain{}
	}
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		// A variable (or other expression) standing for a whole query.
		if obj := c.varObj(e); obj != nil {
			condExt := c.hasCondExt(obj)
			if init := c.queryVarInit(obj); init != nil {
				qc := c.resolveQueryExpr(init, depth+1)
				if qc.kind != "" {
					qc.links = dedupeLinks(append(qc.links, c.extensionLinks(obj)...))
					qc.condExt = qc.condExt || condExt
					return qc
				}
			}
			return qchain{kind: queryKindOfType(c.exprType(e)), condExt: condExt}
		}
		return qchain{kind: queryKindOfType(c.exprType(e))}
	}
	rootCall, links := chain(call)
	// sel.Where(...).OrderBy(...): chain() stops at the Where call.
	if base, first, isVar := c.varHeadedMethod(rootCall); isVar {
		eff := append([]link{first}, links...)
		if hasLink(eff, "Union", "UnionAll", "Intersect", "IntersectAll", "Except", "ExceptAll") {
			return qchain{links: eff, kind: queryKindOfType(c.exprType(call))}
		}
		bc := c.resolveQueryExpr(base, depth+1)
		if bc.kind == "" {
			return qchain{links: eff, kind: queryKindOfType(c.exprType(base)), condExt: bc.condExt}
		}
		return qchain{root: bc.root, links: dedupeLinks(append(bc.links, eff...)), kind: bc.kind, condExt: bc.condExt}
	}
	fn := c.callee(rootCall)
	if kind := queryKindOfFunc(fn); kind != "" {
		return qchain{root: rootCall, links: links, kind: kind}
	}
	if (isFunc(fn, "Tagged") || isFunc(fn, "Register")) && len(rootCall.Args) == 2 {
		inner := c.resolveQueryExpr(rootCall.Args[1], depth+1)
		if inner.kind != "" {
			return qchain{root: inner.root, links: dedupeLinks(append(inner.links, links...)), kind: inner.kind, condExt: inner.condExt}
		}
	}
	// A helper that is one `return <chain>`.
	if lf := c.localFunc(rootCall); lf != nil {
		if ret := c.helperReturn(lf); ret != nil && !hasLink(links, "Union", "UnionAll", "Intersect", "IntersectAll", "Except", "ExceptAll") {
			inner := c.resolveQueryExpr(ret, depth+1)
			if inner.kind != "" {
				return qchain{root: inner.root, links: dedupeLinks(append(inner.links, links...)), kind: inner.kind, condExt: inner.condExt}
			}
		}
	}
	// Unresolved head (another package, a parameter): kind from its type.
	return qchain{links: links, kind: queryKindOfType(c.exprType(rootCall))}
}

func (c *checker) unboundedDML(call *ast.CallExpr, stack []ast.Node) {
	if !outermost(call, stack) {
		return
	}
	qc := c.resolveQueryChain(call)
	if qc.root == nil {
		return // the head is not visible: a Where inside it cannot be told from here
	}
	kind := ""
	switch qc.kind {
	case "Update":
		kind = "UPDATE"
	case "DeleteFrom":
		kind = "DELETE"
	default:
		return
	}
	if hasLink(qc.links, "Where", "All") || qc.condExt || !c.handedOn(call, stack) {
		return
	}
	c.report(call, "V002", kind+" chain has neither Where nor All; it will not render (add Where, or All() to mean every row)")
}

// ---- chain-level checks ----

type scope struct {
	tables  map[types.Object]bool
	unknown bool // some FROM item is not a plain table variable
	aliased bool // some FROM item is an alias written as T.As("name")
}

// unknownScope is a scope about which nothing is known (an invisible chain
// head): no column correlation into it can be judged.
func unknownScope() *scope {
	return &scope{tables: map[types.Object]bool{}, unknown: true}
}

func (s *scope) clone() *scope {
	n := &scope{tables: map[types.Object]bool{}, unknown: s != nil && s.unknown, aliased: s != nil && s.aliased}
	if s != nil {
		for k := range s.tables {
			n.tables[k] = true
		}
	}
	return n
}

// tableVar names the table an expression stands for: a table variable, or an
// alias of one. `Users.As("u")` and a variable assigned once from it are the
// same table, so they resolve to one object; two different spellings of the
// same alias do not produce a false "not in scope". An alias whose name is not
// a constant, or a variable assigned more than once, is not resolved further
// than the variable itself.
func (c *checker) tableVar(e ast.Expr) types.Object {
	return c.tableVarDepth(e, 0)
}

type aliasKey struct {
	base  types.Object
	alias string
}

func (c *checker) tableVarDepth(e ast.Expr, depth int) types.Object {
	var obj types.Object
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident: // dot import or same package
		obj = c.pass.TypesInfo.Uses[x]
	case *ast.SelectorExpr: // db.Users, the usual qualified import
		obj = c.pass.TypesInfo.Uses[x.Sel]
	case *ast.CallExpr:
		if o := c.aliasOf(x, depth); o != nil {
			return o
		}
		// Users.Only() is Users with ONLY: the same table for scope checks.
		// Users.TableSample(m) (and .Repeatable(seed) on it) samples the same
		// table: follow those calls to their receiver too.
		if fn := c.callee(x); fn != nil {
			r := recvName(fn)
			if (fn.Name() == "Only" && r == "TableRef" && len(x.Args) == 0) ||
				(fn.Name() == "TableSample" && r != "" && len(x.Args) == 1) ||
				(fn.Name() == "Repeatable" && r == "SampledTable" && len(x.Args) == 1) {
				if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
					return c.tableVarDepth(sel.X, depth+1)
				}
			}
		}
		return nil
	default:
		return nil
	}
	v, ok := obj.(*types.Var)
	if !ok {
		return nil
	}
	n, ok := types.Unalias(v.Type()).(*types.Named)
	if !ok || !isTableVarType(n) {
		return nil
	}
	// Follow a single initializer: a copy (var myUsers = fx.Users), an alias
	// (u := Users.As("u")), an Only() or a TableSample() is the table it was
	// taken from, under its own identity when it is a known symbol.
	if depth < 3 && !v.IsField() {
		init := c.singleInit(v)
		if init == nil && !c.selReassigned(v) {
			init = c.pkgVarInit(v)
		}
		if init != nil {
			if resolved := c.tableVarDepth(init, depth+1); resolved != nil {
				return resolved
			}
		}
	}
	if plainTableRef(n) {
		// A plain TableRef/SampledTable variable whose initializer did not
		// resolve (a parameter, a hand-built TableRef{...}) does not name a
		// known table: leave the scope unknown, as before TableRef counted.
		return nil
	}
	return v
}

// plainTableRef reports whether n is qlx.TableRef or qlx.SampledTable itself,
// as opposed to a generated table type embedding TableRef.
func plainTableRef(n *types.Named) bool {
	return n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == qlxPath &&
		(n.Obj().Name() == "TableRef" || n.Obj().Name() == "SampledTable")
}

// isTableVarType reports whether a named type can stand for a table: a
// generated table type embedding TableRef, a plain TableRef (Users.Only()
// returns one), or a SampledTable wrapping a table.
func isTableVarType(n *types.Named) bool {
	if embedsTableRef(n) {
		return true
	}
	if n.Obj().Pkg() == nil || n.Obj().Pkg().Path() != qlxPath {
		return false
	}
	return n.Obj().Name() == "TableRef" || n.Obj().Name() == "SampledTable"
}

// aliasOf resolves `T.As("name")` with a constant name on a table variable.
func (c *checker) aliasOf(call *ast.CallExpr, depth int) types.Object {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "As" || len(call.Args) != 1 || depth > 3 {
		return nil
	}
	tv := c.pass.TypesInfo.Types[call.Args[0]]
	if tv.Value == nil || tv.Value.Kind() != constant.String {
		return nil
	}
	base := c.tableVarDepth(sel.X, depth+1)
	if base == nil {
		return nil
	}
	if c.isAliasObj(base) {
		return nil // an alias of an alias is not a table qlx lets you write
	}
	key := aliasKey{base, constant.StringVal(tv.Value)}
	if c.aliases == nil {
		c.aliases = map[aliasKey]types.Object{}
	}
	if o, ok := c.aliases[key]; ok {
		return o
	}
	o := types.NewVar(token.NoPos, c.pass.Pkg, base.Name()+".As("+strconv.Quote(key.alias)+")", base.Type())
	c.aliases[key] = o
	return o
}

var scopeAdders = map[string]bool{
	"From": true, "Join": true, "LeftJoin": true, "RightJoin": true, "FullJoin": true, "CrossJoin": true,
	"NaturalJoin": true, "NaturalLeftJoin": true, "NaturalRightJoin": true, "NaturalFullJoin": true,
	"Using": true,
}

func isScopeAdder(kind, name string) bool {
	// Select chains can hold JoinBuilder.Using(cols...) whose string arguments
	// name join columns rather than FROM tables; only DeleteFrom/Merge Using
	// introduces a FROM source.
	if name == "Using" {
		return kind == "DeleteFrom" || kind == "Merge"
	}
	return scopeAdders[name]
}

func (c *checker) pgxexecExistsFromIdx(call *ast.CallExpr) int {
	id, _ := callTypeArg(call)
	if id == nil {
		return -1
	}
	fn := c.funcOf(id, call)
	if fn == nil || fn.Pkg() == nil || !isPgxexec(fn.Pkg().Path()) || fn.Name() != "Exists" {
		return -1
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok {
		return -1
	}
	if sig.Recv() != nil {
		if len(call.Args) >= 2 {
			return 1
		}
		return -1
	}
	if len(call.Args) >= 4 {
		return 3
	}
	return -1
}

func (c *checker) chainChecks(call *ast.CallExpr, outer *scope) {
	if fromIdx := c.pgxexecExistsFromIdx(call); fromIdx >= 0 {
		c.scopeCheckExistsArgs(call, call.Args[fromIdx:], outer)
		return
	}
	qc := c.resolveQueryChain(call)
	switch qc.kind {
	case "Select", "SelectExists", "Update", "DeleteFrom", "Merge":
		if qc.root != nil {
			c.scopeCheck(qc.root, qc.links, qc.kind, outer)
		} else {
			// The head is not visible (another package, a parameter): its
			// FROM/JOIN is unknown, so nested queries descending from the
			// visible links are judged with an unknown scope: a correlation
			// to a table of the invisible head cannot be told apart.
			c.nestedLinks(qc.links, unknownScope())
			return
		}
	case "InsertInto":
		if qc.root != nil {
			c.requiredCheck(qc.root, qc.links)
			// Every INSERT clause is in the target table's scope, judged
			// by scopeCheck below, except FromQuery and With: their
			// queries have a scope of their own (the INSERT target is not
			// one of their tables), so only they are descended into with
			// the outer scope. Descending the other links again with the
			// outer scope alone would miss the target (and EXCLUDED, which
			// spells as the target's columns) and report valid correlated
			// subqueries, e.g. in DoUpdate.
			var scoped, own []link
			for _, l := range qc.links {
				switch l.name {
				case "FromQuery", "With":
					own = append(own, l)
				default:
					scoped = append(scoped, l)
				}
			}
			c.scopeCheck(qc.root, scoped, qc.kind, outer)
			c.nestedLinks(own, outer)
		} else {
			c.nestedLinks(qc.links, unknownScope())
		}
		return
	default:
		root, links := chain(call)
		if outer == nil && c.isCorrelatedSubqueryCall(root) {
			// A correlated subquery predicate/expression built before the outer
			// query (stored in a variable or appended to a filter slice) does
			// not know its enclosing FROM tables here.
			outer = unknownScope()
		}
		c.nested(root, links, outer)
		return
	}
	if qc.kind == "Select" && qc.root != nil {
		c.groupByCheck(qc.root, qc.links)
	}
}

// nested recurses into chains found in the arguments of a chain.
func (c *checker) isCorrelatedSubqueryCall(call *ast.CallExpr) bool {
	fn := c.callee(call)
	return isFunc(fn, "Lateral") || isFunc(fn, "Exists") || isFunc(fn, "Scalar") ||
		isFunc(fn, "InSelect") || isFunc(fn, "NotInSelect") || isFunc(fn, "AnySelect") || isFunc(fn, "AllSelect")
}

func (c *checker) nested(root *ast.CallExpr, links []link, outer *scope) {
	if root != nil {
		for _, a := range root.Args {
			c.descend(a, outer)
		}
	}
	c.nestedLinks(links, outer)
}

func (c *checker) nestedLinks(links []link, outer *scope) {
	for _, l := range links {
		for _, a := range l.call.Args {
			c.descend(a, outer)
		}
	}
}

func isScopeKind(kind string) bool {
	switch kind {
	case "Select", "SelectExists", "Update", "DeleteFrom", "InsertInto", "Merge":
		return true
	}
	return false
}

func (c *checker) descend(e ast.Expr, outer *scope) {
	ast.Inspect(e, func(n ast.Node) bool {
		cl, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if c.pgxexecExistsFromIdx(cl) >= 0 || isScopeKind(c.resolveQueryChain(cl).kind) || (outer == nil && c.isCorrelatedSubqueryCall(cl)) {
			c.chainChecks(cl, outer)
			return false
		}
		return true
	})
}

func (c *checker) scopeCheck(root *ast.CallExpr, links []link, kind string, outer *scope) {
	sc := outer.clone()
	selectExists := kind == "SelectExists"
	if kind != "Select" && !selectExists && len(root.Args) > 0 {
		if v := c.tableVar(root.Args[0]); v != nil {
			sc.tables[v] = true
			if c.isAliasObj(v) {
				sc.aliased = true
			}
		} else {
			sc.unknown = true
		}
	}
	// SelectQuery.From overwrites: only the last From of a SELECT is in
	// effect, earlier ones (in a helper or earlier in the chain) are gone.
	lastFrom := -1
	if kind == "Select" || selectExists {
		for i, l := range links {
			if l.name == "From" {
				lastFrom = i
			}
		}
	}
	// Merge.Using overwrites like Select.From: only the last source is
	// in effect (the renderer keeps it), earlier ones never enter scope.
	lastUsing := -1
	if kind == "Merge" {
		for i, l := range links {
			if l.name == "Using" {
				lastUsing = i
			}
		}
	}
	for i, l := range links {
		if !isScopeAdder(kind, l.name) {
			continue
		}
		if l.name == "From" && lastFrom >= 0 && i != lastFrom {
			continue
		}
		if l.name == "Using" && lastUsing >= 0 && i != lastUsing {
			continue
		}
		for _, a := range l.call.Args {
			if v := c.tableVar(a); v != nil {
				sc.tables[v] = true
				if c.isAliasObj(v) {
					sc.aliased = true
				}
			} else if a != nil {
				// subquery, CTE, function table or aliased expression
				sc.unknown = true
			}
		}
	}
	if selectExists {
		// SelectExists(from, where...) puts `from` in scope only for its own
		// inner WHERE predicates, not for clauses chained onto the outer query.
		inner := sc.clone()
		if len(root.Args) > 0 {
			if v := c.tableVar(root.Args[0]); v != nil {
				inner.tables[v] = true
				if c.isAliasObj(v) {
					inner.aliased = true
				}
			} else {
				inner.unknown = true
			}
		}
		c.checkScopeArgs(root, root.Args, inner)
	} else {
		c.checkScopeArgs(root, root.Args, sc)
	}
	if kind == "Merge" {
		c.checkScopeMerge(root, links, sc, outer)
		return
	}
	for _, l := range links {
		if l.name == "With" {
			// A CTE body is rendered before the host FROM scope exists:
			// it sees only the outer scope, whatever the host kind
			// (Insert/Merge already descended outer in their paths).
			for _, a := range l.call.Args {
				c.descend(a, outer)
			}
			continue
		}
		if kind == "InsertInto" && (l.name == "Row" || l.name == "Values" || l.name == "Chunks") {
			// INSERT row values cannot see the target table (it is not in
			// FROM): they are judged in the outer scope alone. The
			// assignment receivers are exempt (V026 covers them). A
			// RowValues held in a variable is resolved to its assignments
			// first, exactly as foreignTargets/requiredCheck resolve it.
			args := l.call.Args
			if l.name == "Values" {
				args = nil
				for _, a := range l.call.Args {
					if rv, ok := c.rowValuesCall(a, 0); ok {
						args = append(args, rv.Args...)
					} else {
						args = append(args, a)
					}
				}
			} else if l.name == "Chunks" && len(l.call.Args) > 0 {
				args = nil
				for _, a := range chunkElems(l.call.Args[0]) {
					if rv, ok := c.rowValuesCall(a, 0); ok {
						args = append(args, rv.Args...)
					} else {
						args = append(args, a)
					}
				}
			}
			c.checkValueScopeArgs(root, args, outer.clone())
			continue
		}
		if isScopeAdder(kind, l.name) {
			// join items may be nested queries; still descend for those
			for _, a := range l.call.Args {
				c.descend(a, sc)
			}
			continue
		}
		c.checkScopeArgs(root, l.call.Args, sc)
	}
}

// checkScopeMerge judges MERGE clauses in the scope PostgreSQL gives each
// WHEN: NOT MATCHED sees only the source, NOT MATCHED BY SOURCE only the
// target, and On/Returning/MATCHED see both. Assignment receivers are
// exempt (V026 covers them); their values are judged in the WHEN's scope.
func (c *checker) checkScopeMerge(root *ast.CallExpr, links []link, both, outer *scope) {
	srcScope := outer.clone()
	srcUnknown := false
	var tgtObj types.Object
	if len(root.Args) > 0 {
		tgtObj = c.tableVar(root.Args[0])
	}
	for _, l := range links {
		if l.name != "Using" {
			continue
		}
		// A later Using replaces the source (the renderer keeps the
		// last): reset, do not accumulate.
		srcScope = outer.clone()
		srcUnknown = false
		for _, a := range l.call.Args {
			if v := c.tableVar(a); v != nil {
				srcScope.tables[v] = true
				if c.isAliasObj(v) {
					srcScope.aliased = true
				}
			} else {
				srcUnknown = true
			}
		}
	}
	if srcUnknown {
		srcScope.unknown = true
	}
	tgtScope := outer.clone()
	if tgtObj != nil {
		tgtScope.tables[tgtObj] = true
		if c.isAliasObj(tgtObj) {
			tgtScope.aliased = true
		}
	} else {
		tgtScope.unknown = true
	}
	when := ""
	for _, l := range links {
		switch l.name {
		case "Using":
			// The USING source is rendered with emptied scopes: it
			// cannot correlate to the target, so only outer is visible.
			for _, a := range l.call.Args {
				c.descend(a, outer)
			}
		case "With":
			for _, a := range l.call.Args {
				c.descend(a, outer)
			}
		case "On", "Returning":
			c.checkScopeArgs(root, l.call.Args, both)
		case "WhenMatched":
			when = "matched"
			c.checkScopeArgs(root, l.call.Args, both)
		case "WhenNotMatched":
			when = "notmatched"
			c.checkScopeArgs(root, l.call.Args, srcScope)
		case "WhenNotMatchedBySource":
			when = "bysource"
			c.checkScopeArgs(root, l.call.Args, tgtScope)
		case "ThenUpdate", "ThenDelete", "ThenDoNothing":
			s := both
			if when == "notmatched" {
				s = srcScope
			} else if when == "bysource" {
				s = tgtScope
			}
			c.checkValueScopeArgs(root, l.call.Args, s)
		case "ThenInsert", "ThenInsertDefaults":
			c.checkValueScopeArgs(root, l.call.Args, srcScope)
		default:
			c.checkScopeArgs(root, l.call.Args, both)
		}
	}
}

func (c *checker) reportOutOfScope(n *ast.SelectorExpr, root *ast.CallExpr, sc *scope) {
	c.reportOutOfScopeAt(n, n, root, sc)
}

func (c *checker) reportOutOfScopeAt(at ast.Expr, n *ast.SelectorExpr, root *ast.CallExpr, sc *scope) {
	if sc.unknown || !c.isFieldSel(n) {
		return
	}
	v := c.tableVar(n.X)
	if v == nil || sc.tables[v] || c.declaredInside(v, root) {
		return
	}
	if sc.aliased && !c.isKnownTable(v) {
		return // an alias is in scope and v may be spelled the same: not sure
	}
	if c.sameTableMaybe(v, sc) {
		return // a copy or parameter of an in-scope table: identity unknown
	}
	c.report(at, "V006", "column "+types.ExprString(n)+" belongs to table variable "+v.Name()+", which is not in this query's FROM/JOIN scope")
}

// typedNameArgNodes collects the typedName arguments of Scalar,
// ScalarN and ArrayFromQuery calls in args: they are name-only column
// handles (the column's output name as a string), never a table
// reference in scope, so the scope walk must not judge their selectors.
func (c *checker) typedNameArgNodes(args []ast.Expr) map[ast.Expr]bool {
	skip := map[ast.Expr]bool{}
	for _, a := range args {
		ast.Inspect(a, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if fn := c.callee(call); fn != nil && len(call.Args) >= 2 &&
				(isFunc(fn, "Scalar") || isFunc(fn, "ScalarN") || isFunc(fn, "ArrayFromQuery")) {
				skip[call.Args[len(call.Args)-1]] = true
			}
			return true
		})
	}
	return skip
}

func skipTypedName(skip map[ast.Expr]bool, n ast.Node) bool {
	e, ok := n.(ast.Expr)
	return ok && skip[e]
}

func (c *checker) checkScopeArgs(root *ast.CallExpr, args []ast.Expr, sc *scope) {
	skip := c.typedNameArgNodes(args)
	for _, a := range args {
		ast.Inspect(a, func(n ast.Node) bool {
			if skipTypedName(skip, n) {
				return false
			}
			switch n := n.(type) {
			case *ast.CallExpr:
				if isScopeKind(c.resolveQueryChain(n).kind) || c.pgxexecExistsFromIdx(n) >= 0 {
					c.chainChecks(n, sc)
					return false
				}
			case *ast.SelectorExpr:
				c.reportOutOfScope(n, root, sc)
			case *ast.Ident:
				if sel := c.resolveColSel(n, 0); sel != nil {
					c.reportOutOfScopeAt(n, sel, root, sc)
				}
			}
			return true
		})
	}
}

var assignMethods = map[string]bool{
	"To": true, "ToX": true, "ToDefault": true, "ToNull": true, "ToIf": true, "ToOrDefault": true,
}

// checkValueScopeArgs is checkScopeArgs for assignment lists: the receiver
// of a To* call is the column being written, judged by V026, so only its
// values are judged, in sc.
func (c *checker) checkValueScopeArgs(root *ast.CallExpr, args []ast.Expr, sc *scope) {
	skip := c.typedNameArgNodes(args)
	for _, a := range args {
		ast.Inspect(a, func(n ast.Node) bool {
			if skipTypedName(skip, n) {
				return false
			}
			switch n := n.(type) {
			case *ast.CallExpr:
				if isScopeKind(c.resolveQueryChain(n).kind) || c.pgxexecExistsFromIdx(n) >= 0 {
					c.chainChecks(n, sc)
					return false
				}
				if sel, ok := ast.Unparen(n.Fun).(*ast.SelectorExpr); ok && assignMethods[sel.Sel.Name] && c.callee(n) != nil {
					for _, va := range n.Args {
						c.checkValueScopeArgs(root, []ast.Expr{va}, sc)
					}
					return false
				}
			case *ast.SelectorExpr:
				c.reportOutOfScope(n, root, sc)
			case *ast.Ident:
				if sel := c.resolveColSel(n, 0); sel != nil {
					c.reportOutOfScopeAt(n, sel, root, sc)
				}
			}
			return true
		})
	}
}

// scopeCheckExistsArgs runs V006 on pgxexec.Exists / Client.Exists / Tx.Exists,
// where args[0] is the FROM item and args[1:] are WHERE predicates.
func (c *checker) scopeCheckExistsArgs(root *ast.CallExpr, args []ast.Expr, outer *scope) {
	sc := outer.clone()
	if v := c.tableVar(args[0]); v != nil {
		sc.tables[v] = true
		if c.isAliasObj(v) {
			sc.aliased = true
		}
	} else {
		sc.unknown = true
	}
	c.checkScopeArgs(root, args, sc)
}

// declaredInside is true for variables declared within the chain itself
// (function literals in arguments), which are not outer tables.
func (c *checker) declaredInside(v types.Object, root *ast.CallExpr) bool {
	return v.Pos() >= root.Pos() && v.Pos() <= root.End()
}

var aggregates = map[string]bool{
	"CountAll": true, "Count": true, "CountDistinct": true, "Sum": true, "SumBig": true, "SumNumeric": true, "SumFloat": true,
	"Avg": true, "AvgNumeric": true, "AvgFloat": true, "Max": true, "Min": true, "MaxN": true, "MinN": true, "BoolAnd": true, "BoolOr": true,
	"ArrayAgg": true, "StringAgg": true, "JSONObjectAgg": true, "JSONArrayAgg": true,
}

// isAggType reports whether t is an aggregate builder type (AggExpr or
// OrderedAgg of package qlx, or a type embedding one). Catalog aggregates
// of other packages (pgcat) return AggExpr, so their type says what their
// name does not: q.AggCall, q.GroupingFn and an OrderedAgg completed with
// WithinGroup are AggExpr values too.
func isAggType(t types.Type) bool { return isAggTypeDepth(t, 0) }

func isAggTypeDepth(t types.Type, depth int) bool {
	if t == nil || depth > 4 {
		return false
	}
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil {
		return false
	}
	if n.Obj().Pkg().Path() == qlxPath && (n.Obj().Name() == "AggExpr" || n.Obj().Name() == "OrderedAgg") {
		return true
	}
	if st, ok := n.Underlying().(*types.Struct); ok {
		for i := 0; i < st.NumFields(); i++ {
			if f := st.Field(i); f.Embedded() && isAggTypeDepth(f.Type(), depth+1) {
				return true
			}
		}
	}
	return false
}

// methodChain unwinds the method calls of e to their base expression
// (a plain call, a variable, a column) and lists the method names.
func (c *checker) methodChain(e ast.Expr) (ast.Expr, []string) {
	cur := ast.Unparen(e)
	var methods []string
	for {
		call, ok := cur.(*ast.CallExpr)
		if !ok {
			break
		}
		sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok {
			break
		}
		if fn := c.anyCallee(call); fn != nil {
			if sig, _ := fn.Type().(*types.Signature); sig != nil && sig.Recv() == nil {
				break // a plain function call is the base
			}
		} else if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok {
			if _, isPkg := c.pass.TypesInfo.Uses[id].(*types.PkgName); isPkg {
				break
			}
		}
		methods = append(methods, sel.Sel.Name)
		cur = ast.Unparen(sel.X)
	}
	return cur, methods
}

func (c *checker) hasWindowMethod(e ast.Expr) bool {
	_, methods := c.methodChain(e)
	for _, m := range methods {
		if m == "Over" {
			return true
		}
	}
	return false
}

// isAggregateExpr reports whether e denotes an aggregate value: by the name
// map above for the hand-written qlx aggregates, or by its type (AggExpr /
// OrderedAgg) for catalog aggregates of any package, AggCall, GroupingFn and
// WithinGroup completions. A window form (.Over(...)) is not an aggregate.
func (c *checker) isAggregateExpr(e ast.Expr) bool {
	if c.hasWindowMethod(e) {
		return false
	}
	if isAggType(c.exprType(e)) {
		return true
	}
	base, _ := c.methodChain(e)
	if isAggType(c.exprType(base)) {
		return true
	}
	if call, ok := ast.Unparen(base).(*ast.CallExpr); ok {
		if aggregates[funcName(c, call)] {
			return true
		}
		if isAggType(c.exprType(call)) {
			return true
		}
	}
	return false
}

// isOnlyTableExpr reports whether e is a TableRef.Only() call, or a variable
// whose single initializer is one (directly, or through copies).
func (c *checker) isOnlyTableExpr(e ast.Expr, depth int) bool {
	if depth > 3 || e == nil {
		return false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		fn := c.anyCallee(x)
		return fn != nil && fn.Name() == "Only" && recvName(fn) == "TableRef"
	case *ast.Ident, *ast.SelectorExpr:
		obj := c.varObj(e)
		if obj == nil {
			return false
		}
		init := c.singleInit(obj)
		if init == nil && !c.selReassigned(obj) {
			init = c.pkgVarInit(obj)
		}
		return init != nil && c.isOnlyTableExpr(init, depth+1)
	}
	return false
}

func unwrapAs(e ast.Expr) ast.Expr {
	e = ast.Unparen(e)
	if call, ok := e.(*ast.CallExpr); ok {
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "As" && len(call.Args) == 1 {
			return ast.Unparen(sel.X)
		}
	}
	return e
}

// V007: SELECT agg(...), t.col with no GROUP BY. Window functions are not
// aggregates here: they are built with .Over(...), which is not a bare call.
func (c *checker) groupByCheck(root *ast.CallExpr, links []link) {
	// A WINDOW clause does not group anything: agg(...) plus a bare
	// column stays invalid with Windows(...) present.
	if hasLink(links, "GroupBy", "GroupByAll") {
		return
	}
	hasAgg, hasBare := false, false
	var bare ast.Node
	for _, a := range root.Args {
		a = ast.Unparen(a)
		switch x := a.(type) {
		case *ast.CallExpr:
			if sel, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "As" && len(x.Args) == 1 {
				if col := c.resolveColSel(sel.X, 0); col != nil && c.isColumn(col) {
					hasBare = true
					bare = col
					continue
				}
			}
			// By name for the hand-written aggregates, by type for the
			// others (catalog aggregates, AggCall, GroupingFn, WithinGroup).
			// FILTER does not stop an aggregate from being one: only OVER
			// (a window function) exempts it, inside isAggregateExpr.
			if c.isAggregateExpr(x) {
				hasAgg = true
			}
		case *ast.SelectorExpr:
			if c.isColumn(x) {
				hasBare = true
				bare = x
			} else if isAggType(c.exprType(x)) {
				hasAgg = true
			}
		case *ast.Ident:
			if col := c.resolveColSel(x, 0); col != nil && c.isColumn(col) {
				hasBare = true
				bare = x
			} else if isAggType(c.exprType(x)) {
				hasAgg = true
			}
		}
	}
	if hasAgg && hasBare {
		c.report(bare, "V007", "column "+types.ExprString(bare.(ast.Expr))+" is selected next to an aggregate but the query has no GroupBy")
	}
}

func funcName(c *checker, call *ast.CallExpr) string {
	if fn := c.callee(call); fn != nil {
		return fn.Name()
	}
	return ""
}

func (c *checker) resolveColSel(e ast.Expr, depth int) *ast.SelectorExpr {
	if depth > 3 || e == nil {
		return nil
	}
	e = ast.Unparen(e)
	if s, ok := e.(*ast.SelectorExpr); ok {
		return s
	}
	id, ok := e.(*ast.Ident)
	if !ok {
		return nil
	}
	obj := c.varObj(id)
	if obj == nil || c.selReassigned(obj) {
		return nil
	}
	init := c.singleInit(obj)
	if init == nil {
		init = c.pkgVarInit(obj)
	}
	if init == nil {
		return nil
	}
	return c.resolveColSel(init, depth+1)
}

func (c *checker) isColumn(s *ast.SelectorExpr) bool {
	return c.isFieldSel(s) && c.tableVar(s.X) != nil
}

// isFieldSel reports whether a selector names a struct field (a column), not a
// method (Users.As).
func (c *checker) isFieldSel(s *ast.SelectorExpr) bool {
	_, ok := c.pass.TypesInfo.Uses[s.Sel].(*types.Var)
	return ok
}

func (c *checker) isAliasObj(o types.Object) bool {
	for _, a := range c.aliases {
		if a == o {
			return true
		}
	}
	return false
}

// sameTableMaybe reports whether v may be the same table value as one
// already in scope: same generated table type, but at least one side is
// not identity-known (a parameter, a copied variable, a field). Generated
// table types are per-relation, so identical types are the only way two
// spellings can denote one table without being the same variable.
func (c *checker) sameTableMaybe(v types.Object, sc *scope) bool {
	if v == nil || v.Type() == nil {
		return false
	}
	for w := range sc.tables {
		if w == v || w.Type() == nil {
			continue
		}
		if types.Identical(v.Type(), w.Type()) && (!c.isKnownTable(v) || !c.isKnownTable(w)) {
			return true
		}
	}
	return false
}

// isKnownTable: a table symbol the analyzer can compare by identity, which is
// a package-level variable (the generated Users, db.Orders) or an alias
// resolved from T.As("name"). A parameter, a struct field or a variable
// assigned more than once may be the same table under another name.
func (c *checker) isKnownTable(o types.Object) bool {
	if c.isAliasObj(o) {
		return true
	}
	if o.Parent() == nil || o.Parent().Parent() != types.Universe {
		return false
	}
	// A package variable whose single initializer is a copy of another
	// table (var myUsers = fx.Users, var u = Users.Only()) is that table,
	// not a symbol of its own: tableVarDepth resolves it, and should the
	// object itself still surface, it is not identity-known.
	if c.selReassigned(o) {
		return false // a reassigned package variable has no single known identity
	}
	init := c.singleInit(o)
	if init == nil {
		init = c.pkgVarInit(o)
	}
	if init != nil {
		if resolved := c.tableVarDepth(init, 1); resolved != nil && resolved != o {
			return false
		}
	}
	return true
}

// V008: INSERT rows must set every column the schema says is required.
func (c *checker) requiredCheck(root *ast.CallExpr, links []link) {
	if hasLink(links, "DefaultValues", "FromQuery", "Columns") || len(root.Args) == 0 {
		return
	}
	tv, ok := c.pass.TypesInfo.Types[root.Args[0]]
	if !ok {
		return
	}
	named, ok := types.Unalias(tv.Type).(*types.Named)
	if !ok {
		return
	}
	var tf TableFact
	if !c.pass.ImportObjectFact(named.Obj(), &tf) || len(tf.Required) == 0 {
		return
	}
	for _, l := range links {
		switch l.name {
		case "Row":
			c.checkRowRequired(l.call, tf)
		case "Values":
			// The rows are assignments for this INSERT's target table, known
			// here: check RowValues rows against it rather than letting the
			// standalone RowValues pass guess a table from the columns.
			for _, a := range l.call.Args {
				if rv, ok := c.rowValuesCall(a, 0); ok {
					c.checkRowRequired(rv, tf)
				}
			}
		case "Chunks":
			if len(l.call.Args) > 0 {
				for _, a := range chunkElems(l.call.Args[0]) {
					if rv, ok := c.rowValuesCall(a, 0); ok {
						c.checkRowRequired(rv, tf)
					}
				}
			}
		}
	}
}

// rowUseOf classifies every RowValues call by how it is consumed across the
// package (INSERT Values/Chunks, UpdateQuery.SetPatch, or standalone/other),
// following single-init and reassigned variables.
func (c *checker) rowUseOf(call *ast.CallExpr) rowUse {
	if c.rowUses == nil {
		c.rowUses = map[*ast.CallExpr]rowUse{}
		handled := map[*ast.CallExpr]bool{}
		varAssigns := map[types.Object][]*ast.CallExpr{}
		lhsIdents := map[*ast.Ident]bool{}
		argVarUses := map[*ast.Ident]bool{}
		markInsert := func(rv *ast.CallExpr, n int) {
			u := c.rowUses[rv]
			if n > u.insertMaxRows {
				u.insertMaxRows = n
			}
			c.rowUses[rv] = u
		}
		markDirect := func(e ast.Expr) {
			if rv, ok := ast.Unparen(e).(*ast.CallExpr); ok && isFunc(c.callee(rv), "RowValues") {
				handled[rv] = true
			}
		}
		for _, f := range c.pass.Files {
			ast.Inspect(f, func(n ast.Node) bool {
				switch s := n.(type) {
				case *ast.ValueSpec:
					if len(s.Names) == len(s.Values) {
						for i, id := range s.Names {
							if o := c.pass.TypesInfo.Defs[id]; o != nil {
								if rv, ok := ast.Unparen(s.Values[i]).(*ast.CallExpr); ok && isFunc(c.callee(rv), "RowValues") {
									varAssigns[o] = append(varAssigns[o], rv)
								}
							}
						}
					}
				case *ast.AssignStmt:
					if len(s.Lhs) != len(s.Rhs) {
						return true
					}
					for i, l := range s.Lhs {
						id, ok := ast.Unparen(l).(*ast.Ident)
						if !ok {
							continue
						}
						lhsIdents[id] = true
						var o types.Object
						if s.Tok == token.DEFINE {
							o = c.pass.TypesInfo.Defs[id]
						} else {
							o = c.pass.TypesInfo.Uses[id]
						}
						if o == nil {
							continue
						}
						if rv, ok := ast.Unparen(s.Rhs[i]).(*ast.CallExpr); ok && isFunc(c.callee(rv), "RowValues") {
							varAssigns[o] = append(varAssigns[o], rv)
						}
					}
				}
				return true
			})
		}
		handleArg := func(e ast.Expr, apply func(rv *ast.CallExpr)) {
			markDirect(e)
			if rv, ok := c.rowValuesCall(e, 0); ok {
				apply(rv)
				return
			}
			if id, ok := ast.Unparen(e).(*ast.Ident); ok {
				if o := c.varObj(id); o != nil && c.singleInit(o) == nil && len(varAssigns[o]) > 0 {
					argVarUses[id] = true
					for _, rv := range varAssigns[o] {
						apply(rv)
					}
				}
			}
		}
		for _, f := range c.pass.Files {
			ast.Inspect(f, func(n ast.Node) bool {
				cl, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				fn := c.callee(cl)
				if fn == nil {
					return true
				}
				switch {
				case fn.Name() == "Values" && recvName(fn) == "InsertQuery":
					nrows := len(cl.Args)
					if spread(cl) || nrows == 0 {
						nrows = 2 // unknown/spread: treat conservatively as multi-row
					}
					for _, a := range cl.Args {
						handleArg(a, func(rv *ast.CallExpr) { markInsert(rv, nrows) })
					}
				case fn.Name() == "Chunks" && recvName(fn) == "InsertQuery" && len(cl.Args) > 0:
					elems := chunkElems(cl.Args[0])
					nrows := len(elems)
					if _, isLit := ast.Unparen(cl.Args[0]).(*ast.CompositeLit); !isLit || nrows == 0 {
						nrows = 2
					}
					for _, a := range elems {
						handleArg(a, func(rv *ast.CallExpr) { markInsert(rv, nrows) })
					}
				case fn.Name() == "SetPatch" && recvName(fn) == "UpdateQuery" && len(cl.Args) == 1:
					handleArg(cl.Args[0], func(rv *ast.CallExpr) {
						u := c.rowUses[rv]
						u.inSetPatch = true
						c.rowUses[rv] = u
					})
				}
				return true
			})
		}
		for id, obj := range c.pass.TypesInfo.Uses {
			if lhsIdents[id] || argVarUses[id] || c.singleInit(obj) != nil {
				continue
			}
			for _, rv := range varAssigns[obj] {
				u := c.rowUses[rv]
				u.outside = true
				c.rowUses[rv] = u
			}
		}
		for _, f := range c.pass.Files {
			ast.Inspect(f, func(n ast.Node) bool {
				cl, ok := n.(*ast.CallExpr)
				if !ok || !isFunc(c.callee(cl), "RowValues") || handled[cl] {
					return true
				}
				// If cl is assigned to a variable used only inside
				// Values/Chunks/SetPatch, it is already recorded in c.rowUses and
				// must not also be marked outside unless another use exists.
				// Any direct call not handled above (e.g. passed to use() or a
				// helper) marks outside.
				u := c.rowUses[cl]
				if u.insertMaxRows == 0 && !u.inSetPatch {
					u.outside = true
					c.rowUses[cl] = u
				}
				return true
			})
		}
	}
	return c.rowUses[call]
}

// rowValuesRequiredCheck applies V008 to standalone qlx.RowValues(...) calls
// when every assignment names a column of the same generated table (skipped
// for SetPatch, where partial updates are expected, and for INSERT
// Values/Chunks, where the target table is known).
func (c *checker) rowValuesRequiredCheck(call *ast.CallExpr, stack []ast.Node) {
	if !isFunc(c.callee(call), "RowValues") || len(call.Args) == 0 || spread(call) {
		return
	}
	u := c.rowUseOf(call)
	if u.insertMaxRows > 0 || u.inSetPatch && !u.outside {
		return
	}
	if parent, ok := parentCall(stack); ok {
		if pfn := c.callee(parent); pfn != nil && (pfn.Name() == "SetPatch" || pfn.Name() == "Values") {
			return
		}
	}
	var tableType *types.Named
	for _, a := range call.Args {
		ac, ok := ast.Unparen(a).(*ast.CallExpr)
		if !ok {
			return
		}
		sel, ok := ast.Unparen(ac.Fun).(*ast.SelectorExpr)
		if !ok {
			return
		}
		fld, ok := ast.Unparen(sel.X).(*ast.SelectorExpr)
		if !ok {
			return
		}
		tv, ok := c.pass.TypesInfo.Types[fld.X]
		if !ok {
			return
		}
		named, ok := types.Unalias(tv.Type).(*types.Named)
		if !ok {
			return
		}
		if tableType == nil {
			tableType = named
		} else if tableType.Obj() != named.Obj() {
			return
		}
	}
	if tableType == nil {
		return
	}
	var tf TableFact
	if !c.pass.ImportObjectFact(tableType.Obj(), &tf) || len(tf.Required) == 0 {
		return
	}
	c.checkRowRequired(call, tf)
}

func (c *checker) checkRowRequired(call *ast.CallExpr, tf TableFact) {
	have := map[string]bool{}
	maybe := map[string]string{} // required column -> ToIf / ToOrDefault that may leave it out
	complete := true
	for _, a := range call.Args {
		ac, ok := ast.Unparen(a).(*ast.CallExpr)
		if !ok {
			complete = false
			break
		}
		sel, ok := ast.Unparen(ac.Fun).(*ast.SelectorExpr)
		if !ok {
			complete = false
			break
		}
		fld, ok := ast.Unparen(sel.X).(*ast.SelectorExpr)
		if !ok {
			complete = false
			break
		}
		col, ok := tf.Cols[fld.Sel.Name]
		if !ok {
			complete = false
			break
		}
		have[col] = true
		if m := sel.Sel.Name; (m == "ToIf" || m == "ToOrDefault") &&
			(len(ac.Args) == 0 || !c.isQtOfCall(ac.Args[0])) {
			// A qt.Of(...) argument is certainly set, so neither form
			// may leave the column out or write DEFAULT: unconditional.
			maybe[col] = m
		}
	}
	if !complete {
		return
	}
	var missing []string
	for _, r := range tf.Required {
		if !have[r] {
			missing = append(missing, r)
		}
	}
	if len(missing) > 0 {
		c.report(call, "V008", "INSERT INTO "+tf.Name+" does not set required column(s) "+strings.Join(missing, ", ")+" (NOT NULL without default)")
	}
	for _, r := range tf.Required {
		if m, ok := maybe[r]; ok {
			c.report(call, "V008", "INSERT INTO "+tf.Name+" sets required column "+r+" with "+m+", which leaves it out or writes DEFAULT when the option is unset (NOT NULL without default): use To")
		}
	}
}

// V009: a function with a version range must cover every target.
func (c *checker) versionGate(call *ast.CallExpr) {
	if len(c.targets) == 0 {
		return
	}
	id := callIdent(call)
	if id == nil {
		return
	}
	obj, ok := c.pass.TypesInfo.Uses[id].(*types.Func)
	if !ok {
		return
	}
	obj = obj.Origin() // methods of instantiated generic types carry the fact on their origin
	var vf VersionFact
	if !c.pass.ImportObjectFact(obj, &vf) {
		return
	}
	lo, hi := c.targets[0], c.targets[len(c.targets)-1]
	if vf.Since > 0 && lo < vf.Since {
		c.report(call, "V009", obj.Name()+" requires PostgreSQL "+strconv.Itoa(vf.Since)+" but the targets include "+strconv.Itoa(lo))
	}
	if vf.Until > 0 && hi >= vf.Until {
		c.report(call, "V009", obj.Name()+" was removed in PostgreSQL "+strconv.Itoa(vf.Until)+" but the targets include "+strconv.Itoa(hi))
	}
}
