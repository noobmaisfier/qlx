package qlxvet

import (
	"bytes"
	"encoding/gob"
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// TableFact is exported for every generated table type. It carries what the
// generated constructor says: the columns an INSERT must set and the mapping
// from Go field to SQL column, so a package that imports the schema can be
// checked without running the program.
type TableFact struct {
	Name     string
	Required []string
	PK       []string          // primary key columns (GroupBy coverage, V014)
	Cols     map[string]string // Go field -> SQL column
}

func (*TableFact) AFact()           {}
func (f *TableFact) String() string { return "table " + f.Name }

// tableFactWire is the deterministic encoding of TableFact. Go's gob encoder
// writes maps in iteration order, and the analysis checker requires facts to
// encode identically twice; fields are therefore sorted before encoding.
type tableFactWire struct {
	Name     string
	Required []string
	PK       []string
	Fields   []string
	Cols     []string
}

// GobEncode encodes the fact with a stable field order.
func (f *TableFact) GobEncode() ([]byte, error) {
	fields := make([]string, 0, len(f.Cols))
	for field := range f.Cols {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	cols := make([]string, len(fields))
	for i, field := range fields {
		cols[i] = f.Cols[field]
	}
	var buf bytes.Buffer
	err := gob.NewEncoder(&buf).Encode(tableFactWire{
		Name:     f.Name,
		Required: f.Required,
		PK:       f.PK,
		Fields:   fields,
		Cols:     cols,
	})
	return buf.Bytes(), err
}

// GobDecode decodes a fact written by GobEncode.
func (f *TableFact) GobDecode(data []byte) error {
	var w tableFactWire
	if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&w); err != nil {
		return err
	}
	f.Name, f.Required, f.PK = w.Name, w.Required, w.PK
	f.Cols = make(map[string]string, len(w.Fields))
	for i, field := range w.Fields {
		f.Cols[field] = w.Cols[i]
	}
	return nil
}

// VersionFact is exported for every function or method whose doc comment carries the
// "Requires PostgreSQL N." / "Removed in PostgreSQL N." sentences the
// generator writes.
type VersionFact struct{ Since, Until int }

func (*VersionFact) AFact() {}

// RowFact is exported for every ScanTargets method whose body is the plain
// `return []any{&r.A, &r.B}` that generated rows and qlx.TupleN use: the
// struct fields it scans, in column order (V018).
type RowFact struct{ Fields []string }

func (*RowFact) AFact()           {}
func (f *RowFact) String() string { return "row " + strings.Join(f.Fields, ",") }
func (f *VersionFact) String() string {
	return "versions " + strconv.Itoa(f.Since) + "-" + strconv.Itoa(f.Until)
}

var (
	reSince = regexp.MustCompile(`Requires PostgreSQL (\d+)`)
	reUntil = regexp.MustCompile(`Removed in PostgreSQL (\d+)`)
)

// SelectFact is exported for every exported function, method, or package var
// returning/holding a Select chain: the selected items and clause masks, so
// callers in other packages are checked by V018, V032, V028, and SSA flow.
type SelectFact struct {
	Items []ItemFact
	Kind  string
	May   ClauseMask
	Must  ClauseMask
	Table string
}

// ColDesc describes the Go type of a selected column in terms that survive
// serialisation, exported on ItemFact so gob round-trip tests and external facts
// see every field.
type ColDesc = colDesc

// ItemFact is one selected item of a SelectFact.
type ItemFact struct {
	Text, Name string
	Known      bool // the Go type of the item is known
	Desc       colDesc
	Outer      bool
}

func (*SelectFact) AFact() {}
func (f *SelectFact) String() string {
	names := make([]string, len(f.Items))
	for i, it := range f.Items {
		names[i] = it.Name
		if it.Name == "" {
			names[i] = "?"
		}
	}
	return "select " + strings.Join(names, ",")
}

func (f *SelectFact) items() []item {
	out := make([]item, len(f.Items))
	for i, it := range f.Items {
		out[i] = item{text: it.Text, name: it.Name, outer: it.Outer}
		if it.Known {
			d := it.Desc
			out[i].d = &d
		}
	}
	return out
}

func factOf(items []item) *SelectFact {
	f := &SelectFact{Items: make([]ItemFact, len(items))}
	for i, it := range items {
		f.Items[i] = ItemFact{Text: it.text, Name: it.name, Outer: it.outer}
		if it.d != nil {
			f.Items[i].Known, f.Items[i].Desc = true, *it.d
		}
	}
	return f
}

// ClauseMask tracks QLX builder clauses across SSA values and package boundaries.
type ClauseMask uint32

const (
	ClWhere ClauseMask = 1 << iota
	ClAll
	ClSet
	ClRows
	ClDefaultValues
	ClFromQuery
	ClColumns
	ClFrom
	ClUsing
	ClOn
	ClWhen
	ClOrderBy
	ClLimit
	ClOffset
	ClFetchFirst
	ClWithTies
	ClDistinct
	ClDistinctOn
	ClGroupBy
	ClHaving
	ClForLock
	ClLockMod
	ClReturning
	ClAgg
	ClWindow
	ClSetOp
)

// QueryFact is exported for exported functions, methods, and variables whose
// value is a QLX query builder, carrying its kind, clause masks, and selected items.
type QueryFact struct {
	Kind  string
	May   ClauseMask
	Must  ClauseMask
	Table string
	Items []ItemFact
}

func (*QueryFact) AFact() {}
func (f *QueryFact) String() string {
	return "query " + f.Kind + " items=" + strconv.Itoa(len(f.Items))
}

func (f *QueryFact) items() []item {
	out := make([]item, len(f.Items))
	for i, it := range f.Items {
		out[i] = item{text: it.Text, name: it.Name, outer: it.Outer}
		if it.Known {
			d := it.Desc
			out[i].d = &d
		}
	}
	return out
}

// ColsFact is exported for package-level ColList variables (q.Cols(...)).
type ColsFact struct {
	Items []ItemFact
}

func (*ColsFact) AFact()           {}
func (f *ColsFact) String() string { return "cols " + strconv.Itoa(len(f.Items)) }

func queryFactOf(kind string, may, must ClauseMask, table string, items []item) *QueryFact {
	var fs []ItemFact
	if len(items) > 0 {
		fs = factOf(items).Items
	}
	return &QueryFact{Kind: kind, May: may, Must: must, Table: table, Items: fs}
}

// exportSelectFacts exports SelectFact, QueryFact, and ColsFact for exported
// helpers, methods, generic helpers (via Origin), multi-return (Q, error)
// helpers, and exported package variables.
func (c *checker) exportSelectFacts() {
	c.singleInit(nil) // populate c.reassigned before checking package vars
	for _, f := range c.pass.Files {
		for _, d := range f.Decls {
			switch decl := d.(type) {
			case *ast.FuncDecl:
				if decl.Body == nil || !decl.Name.IsExported() {
					continue
				}
				fn, ok := c.pass.TypesInfo.Defs[decl.Name].(*types.Func)
				if !ok {
					continue
				}
				c.exportFuncFacts(fn, decl)
			case *ast.GenDecl:
				if decl.Tok != token.VAR {
					continue
				}
				for _, sp := range decl.Specs {
					vs, ok := sp.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, name := range vs.Names {
						if !name.IsExported() || i >= len(vs.Values) {
							continue
						}
						obj := c.pass.TypesInfo.Defs[name]
						if obj == nil || c.reassigned[obj] {
							continue
						}
						c.exportExprFacts(obj, vs.Values[i])
					}
				}
			}
		}
	}
}

func (c *checker) exportExprFacts(obj types.Object, expr ast.Expr) {
	t := c.exprType(expr)
	if isNamed(t, "ColList") {
		if colExprs, ok := c.resolveColsExpr(expr, 0); ok && len(colExprs) > 0 {
			items := make([]item, len(colExprs))
			hasTP := false
			for i, ce := range colExprs {
				items[i] = c.itemOf(ce)
				if hasTypeParam(c.exprType(ce)) {
					hasTP = true
				}
			}
			if !hasTP {
				c.pass.ExportObjectFact(obj, &ColsFact{Items: factOf(items).Items})
			}
		}
		return
	}
	if !isConcreteQueryType(t) {
		return
	}
	qc := c.resolveQueryExpr(expr, 0)
	if qc.kind == "" || qc.condExt {
		return
	}
	may := c.queryClauseMask(qc)
	if qc.kind == "Select" || qc.kind == "SelectExists" || qc.kind == "SetOp" {
		its, ok := c.selectItems(expr, 0)
		if !ok || c.selectHasTypeParam(expr) {
			return
		}
		sf := factOf(its)
		sf.Kind, sf.May, sf.Must, sf.Table = qc.kind, may, may, c.targetTableName(qc)
		c.pass.ExportObjectFact(obj, sf)
		return
	}
	c.pass.ExportObjectFact(obj, queryFactOf(qc.kind, may, may, c.targetTableName(qc), nil))
}

func isConcreteQueryType(t types.Type) bool {
	return isNamed(t, "SelectQuery") || isNamed(t, "UpdateQuery") ||
		isNamed(t, "DeleteQuery") || isNamed(t, "InsertQuery") ||
		isNamed(t, "MergeQuery") || isNamed(t, "SetQuery") ||
		isNamed(t, "SelectExists")
}

func (c *checker) selectHasTypeParam(expr ast.Expr) bool {
	qc := c.resolveQueryExpr(expr, 0)
	if qc.root == nil {
		return false
	}
	for _, a := range qc.root.Args {
		if hasTypeParam(c.exprType(a)) {
			return true
		}
	}
	return false
}

func (c *checker) exportFuncFacts(fn *types.Func, decl *ast.FuncDecl) {
	sig := fn.Type().(*types.Signature)
	isGeneric := sig.TypeParams().Len() > 0 || sig.RecvTypeParams().Len() > 0
	if !isGeneric {
		if ret := c.helperReturn(fn); ret != nil {
			if items, ok := c.selectItems(ret, 0); ok {
				qc := c.resolveQueryExpr(ret, 0)
				may := c.queryClauseMask(qc)
				sf := factOf(items)
				sf.Kind, sf.May, sf.Must, sf.Table = qc.kind, may, may, c.targetTableName(qc)
				c.pass.ExportObjectFact(fn, sf)
				return
			}
		}
	}
	retExprs := c.funcQueryReturns(decl)
	if len(retExprs) == 0 {
		return
	}
	var qf *QueryFact
	var firstItems []item
	haveItems := true
	for i, re := range retExprs {
		qc := c.resolveQueryExpr(re, 0)
		if qc.kind == "" || qc.condExt {
			return
		}
		m := c.queryClauseMask(qc)
		var its []item
		if qc.kind == "Select" || qc.kind == "SelectExists" || qc.kind == "SetOp" {
			s, ok := c.selectItems(re, 0)
			if !ok || c.selectHasTypeParam(re) {
				if len(s) == 0 {
					return
				}
				haveItems = false
			} else if haveItems {
				its = s
			}
		}
		if i == 0 {
			firstItems = its
			qf = queryFactOf(qc.kind, m, m, c.targetTableName(qc), its)
			continue
		}
		if qf.Kind != qc.kind {
			return
		}
		qf.May |= m
		qf.Must &= m
		if len(firstItems) != len(its) {
			haveItems = false
		}
	}
	if qf != nil {
		if !haveItems {
			qf.Items = nil
		}
		if qf.Kind == "Select" && haveItems && len(firstItems) > 0 {
			sf := factOf(firstItems)
			sf.Kind, sf.May, sf.Must, sf.Table = qf.Kind, qf.May, qf.Must, qf.Table
			c.pass.ExportObjectFact(fn, sf)
			return
		}
		c.pass.ExportObjectFact(fn, qf)
	}
}

func (c *checker) funcQueryReturns(decl *ast.FuncDecl) []ast.Expr {
	if decl.Body == nil || decl.Type.Results == nil {
		return nil
	}
	nf := decl.Type.Results.NumFields()
	if nf < 1 || nf > 2 {
		return nil
	}
	// Accept T or (T, error) / (T, bool) where T is a QLX query type.
	resType := c.exprType(decl.Type.Results.List[0].Type)
	if !isQueryType(resType) {
		return nil
	}
	var rets []ast.Expr
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		if _, isFuncLit := n.(*ast.FuncLit); isFuncLit {
			return false
		}
		r, ok := n.(*ast.ReturnStmt)
		if !ok || len(r.Results) != nf {
			return true
		}
		if nf == 2 && !isUntypedNil(r.Results[1]) {
			// Error return branch: skip zero query value `return q.SelectQuery{}, err`.
			if cl, ok := ast.Unparen(r.Results[0]).(*ast.CompositeLit); ok && len(cl.Elts) == 0 {
				return true
			}
		}
		rets = append(rets, r.Results[0])
		return true
	})
	return rets
}

func isQueryType(t types.Type) bool {
	return isNamed(t, "SelectQuery") || isNamed(t, "UpdateQuery") ||
		isNamed(t, "DeleteQuery") || isNamed(t, "InsertQuery") ||
		isNamed(t, "MergeQuery") || isNamed(t, "SetQuery") ||
		isNamed(t, "SelectExists") || isNamed(t, "Query") || isNamed(t, "Statement")
}

func (c *checker) queryClauseMask(qc qchain) ClauseMask {
	m := clauseMaskFromLinks(qc.links, qc.kind)
	if qc.kind == "Select" && qc.root != nil {
		for _, a := range qc.root.Args {
			var found bool
			ast.Inspect(a, func(n ast.Node) bool {
				if found {
					return false
				}
				e, ok := n.(ast.Expr)
				if !ok {
					return true
				}
				t := c.exprType(e)
				if isNamed(t, "AggExpr") || isNamed(t, "OrderedAgg") {
					m |= ClAgg
					found = true
				} else if isNamed(t, "WinExpr") {
					m |= ClWindow
					found = true
				}
				return true
			})
		}
	}
	return m
}

func clauseMaskFromLinks(links []link, kind string) ClauseMask {
	var m ClauseMask
	if kind == "SelectExists" {
		m |= ClWhere
	}
	for _, l := range links {
		m |= clauseBit(l.name)
	}
	return m
}

func clauseBit(name string) ClauseMask {
	switch name {
	case "Where", "WhereAny":
		return ClWhere
	case "All":
		return ClAll
	case "Set", "SetPatch":
		return ClSet
	case "Row", "Values", "Chunks":
		return ClRows
	case "DefaultValues":
		return ClDefaultValues
	case "FromQuery":
		return ClFromQuery
	case "Columns":
		return ClColumns
	case "From":
		return ClFrom
	case "Using":
		return ClUsing
	case "On":
		return ClOn
	case "WhenMatched", "WhenNotMatched", "WhenNotMatchedBySource":
		return ClWhen
	case "OrderBy":
		return ClOrderBy
	case "Limit":
		return ClLimit
	case "Offset":
		return ClOffset
	case "FetchFirst":
		return ClFetchFirst
	case "WithTies":
		return ClWithTies
	case "Distinct":
		return ClDistinct
	case "DistinctOn":
		return ClDistinctOn
	case "GroupBy":
		return ClGroupBy
	case "Having":
		return ClHaving
	case "ForUpdate", "ForNoKeyUpdate", "ForShare", "ForKeyShare":
		return ClForLock
	case "Of", "NoWait", "SkipLocked":
		return ClLockMod
	case "Returning":
		return ClReturning
	}
	return 0
}

func (c *checker) targetTableName(qc qchain) string {
	if qc.root == nil || len(qc.root.Args) == 0 {
		return ""
	}
	if tv := c.tableVar(qc.root.Args[0]); tv != nil {
		if tf := c.tableFactOf(tv); tf != nil {
			return tf.Name
		}
	}
	return ""
}

func versionFactFromDoc(doc *ast.CommentGroup) (VersionFact, bool) {
	if doc == nil {
		return VersionFact{}, false
	}
	txt := doc.Text()
	var vf VersionFact
	if m := reSince.FindStringSubmatch(txt); m != nil {
		vf.Since, _ = strconv.Atoi(m[1])
	}
	if m := reUntil.FindStringSubmatch(txt); m != nil {
		vf.Until, _ = strconv.Atoi(m[1])
	}
	return vf, vf.Since > 0 || vf.Until > 0
}

func exportFacts(pass *analysis.Pass) {
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if vf, ok := versionFactFromDoc(d.Doc); ok {
					if obj, ok := pass.TypesInfo.Defs[d.Name].(*types.Func); ok {
						pass.ExportObjectFact(obj, &vf)
					}
				}
				if d.Body != nil {
					tableFact(pass, d)
					rowFact(pass, d)
				}
			case *ast.GenDecl:
				if d.Tok != token.VAR && d.Tok != token.CONST {
					continue
				}
				for _, sp := range d.Specs {
					vs, ok := sp.(*ast.ValueSpec)
					if !ok {
						continue
					}
					doc := vs.Doc
					if doc == nil && len(d.Specs) == 1 {
						doc = d.Doc
					}
					vf, ok := versionFactFromDoc(doc)
					if !ok {
						continue
					}
					for _, name := range vs.Names {
						if obj := pass.TypesInfo.Defs[name]; obj != nil {
							vfc := vf
							pass.ExportObjectFact(obj, &vfc)
						}
					}
				}
			}
		}
	}
}

// tableFact recognises the generated constructor shape:
//
//	func newUsers(alias string) UsersT {
//		t := qlx.TableRef{Schema: "public", Name: "users", Alias: alias, Required: []string{"email"}}
//		return UsersT{TableRef: t, ID: qlx.NewNumCol[int64](t, "id"), ...}
//	}
func tableFact(pass *analysis.Pass, fd *ast.FuncDecl) {
	var ref *ast.CompositeLit
	var ret *ast.CompositeLit
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		tv, ok := pass.TypesInfo.Types[cl]
		if !ok {
			return true
		}
		named, ok := tv.Type.(*types.Named)
		if !ok {
			return true
		}
		if named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == qlxPath && named.Obj().Name() == "TableRef" {
			ref = cl
		} else if embedsTableRef(named) {
			ret = cl
		}
		return true
	})
	if ref == nil || ret == nil {
		return
	}
	tv := pass.TypesInfo.Types[ret]
	named := tv.Type.(*types.Named)
	tf := &TableFact{Cols: map[string]string{}}
	for _, e := range ref.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		switch keyName(kv.Key) {
		case "Name":
			tf.Name = strLit(kv.Value)
		case "Required":
			if l, ok := kv.Value.(*ast.CompositeLit); ok {
				for _, x := range l.Elts {
					tf.Required = append(tf.Required, strLit(x))
				}
			}
		case "PK":
			if l, ok := kv.Value.(*ast.CompositeLit); ok {
				for _, x := range l.Elts {
					tf.PK = append(tf.PK, strLit(x))
				}
			}
		}
	}
	for _, e := range ret.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		call, ok := kv.Value.(*ast.CallExpr)
		if !ok || len(call.Args) < 2 {
			continue
		}
		if col := strLit(call.Args[len(call.Args)-1]); col != "" {
			tf.Cols[keyName(kv.Key)] = col
		}
	}
	pass.ExportObjectFact(named.Obj(), tf)
}

func keyName(e ast.Expr) string {
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func strLit(e ast.Expr) string {
	bl, ok := e.(*ast.BasicLit)
	if !ok || bl.Kind != token.STRING {
		return ""
	}
	s, err := strconv.Unquote(bl.Value)
	if err != nil {
		return ""
	}
	return s
}

func embedsTableRef(n *types.Named) bool {
	st, ok := n.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := 0; i < st.NumFields(); i++ {
		f := st.Field(i)
		if !f.Embedded() {
			continue
		}
		if nt, ok := f.Type().(*types.Named); ok && nt.Obj().Pkg() != nil &&
			nt.Obj().Pkg().Path() == qlxPath && nt.Obj().Name() == "TableRef" {
			return true
		}
	}
	return false
}

// rowFact recognises func (r *T) ScanTargets() []any { return []any{&r.A, ...} }.
func rowFact(pass *analysis.Pass, fd *ast.FuncDecl) {
	if fd.Name.Name != "ScanTargets" || fd.Recv == nil || len(fd.Recv.List) != 1 ||
		len(fd.Recv.List[0].Names) != 1 || len(fd.Body.List) != 1 {
		return
	}
	recv := fd.Recv.List[0].Names[0].Name
	ret, ok := fd.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return
	}
	lit, ok := ret.Results[0].(*ast.CompositeLit)
	if !ok {
		return
	}
	rf := &RowFact{}
	for _, e := range lit.Elts {
		u, ok := e.(*ast.UnaryExpr)
		if !ok || u.Op != token.AND {
			return
		}
		sel, ok := u.X.(*ast.SelectorExpr)
		if !ok {
			return
		}
		if id, ok := sel.X.(*ast.Ident); !ok || id.Name != recv {
			return
		}
		rf.Fields = append(rf.Fields, sel.Sel.Name)
	}
	if obj, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func); ok {
		pass.ExportObjectFact(obj, rf)
	}
}
