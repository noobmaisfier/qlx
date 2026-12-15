package qlxvet

import (
	"go/ast"
	"go/types"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

const qpagePath = qlxPath + "/qpage"

// pageCall checks cursor pagination (package qpage) mistakes that the type
// system cannot see.
//
// V032: the SELECT given to Client.Page, Tx.Page or Window.Apply has its own
// ORDER BY, LIMIT, OFFSET or FETCH FIRST. qpage appends its own ORDER BY after
// yours, so the cursor predicate would no longer follow the order the rows come
// in (rows skipped or repeated, silently), and its LIMIT replaces yours.
// A SELECT held in a variable or returned by a single-return helper is
// followed to its literal chain, like the other chain checks.
//
// V033: qpage.Sorts / Sort / Tiebreak / Asc / Desc errors (missing Tiebreak,
// duplicate key in Sort/Tiebreak, nullable key column, or ambiguous struct
// fields on the row type).
func (c *checker) pageCall(call *ast.CallExpr) {
	id, typeArg := callTypeArg(call)
	fn := c.anyCallee(call)
	if fn == nil || fn.Pkg() == nil {
		return
	}
	sig, _ := fn.Type().(*types.Signature)
	if sig == nil {
		return
	}
	path := fn.Pkg().Path()
	switch {
	case path == qpagePath && fn.Name() == "Sorts" && sig.Recv() == nil:
		c.sortsCall(call, id, typeArg)
	case path == qpagePath && (fn.Name() == "Tiebreak" || fn.Name() == "Sort") && sig.Recv() == nil:
		c.checkDuplicateKeys(call, fn.Name())
	case path == qpagePath && (fn.Name() == "Asc" || fn.Name() == "Desc") && sig.Recv() == nil:
		c.checkKeyNullability(call)
	case path == qpagePath && fn.Name() == "Apply" && recvName(fn) == "Window" && len(call.Args) == 1:
		c.pageBase(call.Args[0], fn.Name(), nil)
	case isPgxexec(path) && fn.Name() == "Page" && (recvName(fn) == "Client" || recvName(fn) == "Tx") && len(call.Args) >= 3:
		c.pageBase(call.Args[1], "Page", call.Args[2])
	case isPgxexec(path) && fn.Name() == "Page" && sig.Recv() == nil && len(call.Args) >= 4:
		c.pageBase(call.Args[2], "Page", call.Args[3])
	}
}

func (c *checker) sortsRowFields(call *ast.CallExpr, id *ast.Ident, typeArg ast.Expr) (map[string]field, types.Type, bool, bool) {
	r := c.firstTypeArg(id, typeArg)
	if r == nil || hasTypeParam(r) {
		return nil, nil, false, false
	}
	st, ok := r.Underlying().(*types.Struct)
	if !ok {
		c.report(call, "V033", "qpage.Sorts row type "+types.TypeString(r, nil)+" is not a struct")
		return nil, r, false, false
	}
	if ms := types.NewMethodSet(types.NewPointer(r)); ms.Len() > 0 && ms.Lookup(nil, "ScanTargets") != nil {
		return nil, r, true, true
	}
	var fields []field
	collectFields(st, &fields)
	byName := map[string]field{}
	for _, f := range fields {
		if prev, dup := byName[f.name]; dup {
			var rel []analysis.RelatedInformation
			if prev.pos.IsValid() {
				rel = []analysis.RelatedInformation{{Pos: prev.pos, End: prev.end, Message: "first field mapped to " + strconv.Quote(f.name)}}
			}
			c.reportRich(call, "V033", "qpage.Sorts row type "+types.TypeString(r, nil)+": two fields ("+prev.goName+" and "+f.goName+") map to column "+strconv.Quote(f.name)+": tag one `db:\"-\"` or give it a distinct `db:\"...\"` tag", rel, nil)
			return nil, r, false, false
		}
		byName[f.name] = f
	}
	return byName, r, false, true
}

func (c *checker) checkDuplicateKeys(call *ast.CallExpr, kind string) {
	if call.Ellipsis.IsValid() {
		return
	}
	args := call.Args
	if kind == "Sort" {
		if len(args) < 2 {
			return
		}
		args = args[1:]
	}
	type keyRef struct {
		t   types.Object
		col string
	}
	seen := map[keyRef]ast.Node{}
	for _, a := range args {
		kc, ok := ast.Unparen(a).(*ast.CallExpr)
		if !ok {
			continue
		}
		kfn := c.anyCallee(kc)
		if kfn == nil || kfn.Pkg() == nil || kfn.Pkg().Path() != qpagePath || (kfn.Name() != "Asc" && kfn.Name() != "Desc") || len(kc.Args) != 1 {
			continue
		}
		t, col, ok := c.plainColumn(kc.Args[0])
		if !ok {
			continue
		}
		kr := keyRef{t, col}
		if prev, dup := seen[kr]; dup {
			c.reportRich(kc, "V033", "qpage."+kind+": column "+types.ExprString(ast.Unparen(kc.Args[0]))+" is a key twice",
				[]analysis.RelatedInformation{{Pos: prev.Pos(), End: prev.End(), Message: "first occurrence of key"}}, nil)
			continue
		}
		seen[kr] = kc
	}
}

func (c *checker) checkKeyNullability(call *ast.CallExpr) {
	if len(call.Args) != 1 {
		return
	}
	if _, _, ok := c.plainColumn(call.Args[0]); !ok {
		if ce, isCall := ast.Unparen(call.Args[0]).(*ast.CallExpr); isCall {
			if fn := c.callee(ce); fn != nil {
				c.report(call, "V033", "key "+types.ExprString(ast.Unparen(call.Args[0]))+" must be a plain column, not an expression")
				return
			}
		}
	}
	tv, ok := c.pass.TypesInfo.Types[call.Args[0]]
	if !ok {
		return
	}
	v := valueType(tv.Type)
	if v == nil {
		return
	}
	if isQPageNullableType(v) {
		c.report(call, "V033", "key "+types.ExprString(ast.Unparen(call.Args[0]))+" is nullable ("+types.TypeString(v, nil)+"); a qpage key must be NOT NULL")
	}
}

func isQPageNullableType(t types.Type) bool {
	if _, ok := t.(*types.Pointer); ok {
		return true
	}
	if _, null := isNullType(t); null {
		return true
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil {
		return false
	}
	pkg, name := n.Obj().Pkg().Path(), n.Obj().Name()
	if pkg == "database/sql" && strings.HasPrefix(name, "Null") {
		return true
	}
	if strings.HasPrefix(pkg, "github.com/jackc/pgx/") && strings.HasSuffix(pkg, "/pgtype") {
		if st, ok := t.Underlying().(*types.Struct); ok {
			for i := 0; i < st.NumFields(); i++ {
				f := st.Field(i)
				if f.Name() == "Valid" {
					if b, ok := f.Type().Underlying().(*types.Basic); ok && b.Kind() == types.Bool {
						return true
					}
				}
			}
		}
	}
	return false
}

func callTypeArg(call *ast.CallExpr) (*ast.Ident, ast.Expr) {
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		return f.Sel, nil
	case *ast.Ident:
		return f, nil
	case *ast.IndexExpr:
		return identOf(f.X), f.Index
	case *ast.IndexListExpr:
		if len(f.Indices) > 0 {
			return identOf(f.X), f.Indices[0]
		}
		return identOf(f.X), nil
	}
	return nil, nil
}

func (c *checker) firstTypeArg(id *ast.Ident, typeArg ast.Expr) types.Type {
	if typeArg != nil {
		if t := c.pass.TypesInfo.TypeOf(typeArg); t != nil {
			return t
		}
	}
	if id != nil {
		if inst, ok := c.pass.TypesInfo.Instances[id]; ok && inst.TypeArgs != nil && inst.TypeArgs.Len() > 0 {
			return inst.TypeArgs.At(0)
		}
	}
	return nil
}

func (c *checker) sortsCall(call *ast.CallExpr, id *ast.Ident, typeArg ast.Expr) {
	byName, r, hasScanTargets, okStruct := c.sortsRowFields(call, id, typeArg)
	allKnown := !call.Ellipsis.IsValid()
	hasSort := false
	hasTiebreak := false
	allSortsCoverPK := true
	seenNames := map[string]ast.Expr{}

	checkKeysAgainstRow := func(kind string, args []ast.Expr, hasEllipsis bool) bool {
		if hasEllipsis {
			return false
		}
		coveredByTable := map[types.Object]map[string]bool{}
		allPlain := len(args) > 0
		for _, ka := range args {
			kc, ok := ast.Unparen(ka).(*ast.CallExpr)
			if !ok {
				allPlain = false
				continue
			}
			kfn := c.anyCallee(kc)
			if kfn == nil || kfn.Pkg() == nil || kfn.Pkg().Path() != qpagePath || (kfn.Name() != "Asc" && kfn.Name() != "Desc") || len(kc.Args) != 1 {
				allPlain = false
				continue
			}
			t, goField, ok := c.plainColumn(kc.Args[0])
			if !ok {
				allPlain = false
				continue
			}
			tf := c.tableFactOf(t)
			if tf == nil {
				allPlain = false
				continue
			}
			sqlCol := tf.Cols[goField]
			if sqlCol == "" {
				allPlain = false
				continue
			}
			if coveredByTable[t] == nil {
				coveredByTable[t] = map[string]bool{}
			}
			coveredByTable[t][strings.ToLower(sqlCol)] = true

			if okStruct && !hasScanTargets && byName != nil {
				f, found := byName[strings.ToLower(sqlCol)]
				if !found {
					c.report(kc, "V033", "qpage."+kind+": "+types.TypeString(r, nil)+" has no field for column "+sqlCol+" (tag a field with `db:"+strconv.Quote(sqlCol)+"`)")
					continue
				}
				if tv, ok := c.pass.TypesInfo.Types[kc.Args[0]]; ok {
					if kv := valueType(tv.Type); kv != nil && !hasTypeParam(kv) && !hasTypeParam(f.typ) && !types.Identical(f.typ, kv) {
						var rel []analysis.RelatedInformation
						if f.pos.IsValid() {
							rel = []analysis.RelatedInformation{{Pos: f.pos, End: f.end, Message: "row field " + f.goName + " declared here"}}
						}
						c.reportRich(kc, "V033", "qpage."+kind+": column "+sqlCol+" is "+types.TypeString(kv, nil)+" but field "+f.goName+" of "+types.TypeString(r, nil)+" is "+types.TypeString(f.typ, nil), rel, nil)
					}
				}
			}
		}
		if !allPlain {
			return false
		}
		for t, cols := range coveredByTable {
			tf := c.tableFactOf(t)
			if tf == nil || len(tf.PK) == 0 {
				continue
			}
			full := true
			for _, pk := range tf.PK {
				if !cols[strings.ToLower(pk)] {
					full = false
					break
				}
			}
			if full {
				return true
			}
		}
		return false
	}

	for _, a := range call.Args {
		ce, ok := ast.Unparen(a).(*ast.CallExpr)
		if !ok {
			allKnown = false
			continue
		}
		fn := c.anyCallee(ce)
		if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != qpagePath || (fn.Name() != "Sort" && fn.Name() != "Tiebreak" && fn.Name() != "Sizes") {
			allKnown = false
			continue
		}
		switch fn.Name() {
		case "Sort":
			hasSort = true
			if len(ce.Args) >= 1 {
				if name, ok := c.constString(ce.Args[0]); ok {
					if name == "" || strings.ContainsAny(name, ", ") {
						c.report(ce.Args[0], "V033", "qpage.Sort name "+strconv.Quote(name)+" is empty or contains a comma or a space")
					} else if prev, dup := seenNames[name]; dup {
						c.reportRich(ce.Args[0], "V033", "qpage.Sort "+strconv.Quote(name)+" declared twice",
							[]analysis.RelatedInformation{{Pos: prev.Pos(), End: prev.End(), Message: "first Sort with this name"}}, nil)
					} else {
						seenNames[name] = ce.Args[0]
					}
				}
			}
			if len(ce.Args) == 1 && !ce.Ellipsis.IsValid() {
				c.report(ce, "V033", "qpage.Sort has no key")
				allSortsCoverPK = false
			} else if len(ce.Args) >= 2 {
				if !checkKeysAgainstRow("Sort", ce.Args[1:], ce.Ellipsis.IsValid()) {
					allSortsCoverPK = false
				}
			}
		case "Tiebreak":
			if len(ce.Args) > 0 {
				hasTiebreak = true
				checkKeysAgainstRow("Tiebreak", ce.Args, ce.Ellipsis.IsValid())
			}
		}
	}
	if !allKnown {
		return
	}
	if !hasSort {
		c.report(call, "V033", "qpage.Sorts has no Sort: declare at least one qpage.Sort or Sorts panics at run time")
		return
	}
	if !hasTiebreak && !allSortsCoverPK {
		c.report(call, "V033", "qpage.Sorts without a Tiebreak: if the sort keys are not unique, rows that share a value can be skipped or repeated at a page boundary; end every sort with the primary key (qpage.Tiebreak), or //qlx:ignore with the reason if a Sort already ends with a unique key")
	}
}

func (c *checker) pageBase(arg ast.Expr, entry string, sortArg ast.Expr) {
	qc := c.resolveQueryExpr(arg, 0)
	if qc.root == nil && len(qc.links) == 0 {
		if qf, ok := c.crossPkgQueryFact(arg); ok && (qf.Kind == "Select" || qf.Kind == "SelectExists") {
			for _, cls := range []struct {
				bit  ClauseMask
				name string
			}{
				{ClOrderBy, "OrderBy"},
				{ClLimit, "Limit"},
				{ClOffset, "Offset"},
				{ClFetchFirst, "FetchFirst"},
			} {
				if qf.May&cls.bit != 0 {
					c.report(arg, "V032", cls.name+" on the SELECT given to "+entry+": qpage adds its own ORDER BY and LIMIT after yours, so the cursor no longer follows the order of the rows (rows skipped or repeated); remove it and declare the order with qpage.Sort")
				}
			}
			if qf.Kind == "Select" && sortArg != nil {
				c.checkPageSortKeysInSelect(arg, sortArg, entry)
			}
			return
		}
	}
	if qc.kind == "Select" || qc.kind == "SelectExists" {
		for _, l := range qc.links {
			switch l.name {
			case "OrderBy", "Limit", "Offset", "FetchFirst":
				var rel []analysis.RelatedInformation
				var fixes []analysis.SuggestedFix
				if l.call.Pos() >= arg.Pos() && l.call.End() <= arg.End() {
					if sel, ok := ast.Unparen(l.call.Fun).(*ast.SelectorExpr); ok {
						fixes = []analysis.SuggestedFix{{
							Message: "remove " + l.name + " from paginated SELECT",
							TextEdits: []analysis.TextEdit{{
								Pos: sel.X.End(),
								End: l.call.End(),
							}},
						}}
					}
				} else {
					rel = []analysis.RelatedInformation{{
						Pos:     l.call.Pos(),
						End:     l.call.End(),
						Message: l.name + " added here",
					}}
				}
				c.reportRich(arg, "V032", l.name+" on the SELECT given to "+entry+": qpage adds its own ORDER BY and LIMIT after yours, so the cursor no longer follows the order of the rows (rows skipped or repeated); remove it and declare the order with qpage.Sort", rel, fixes)
			}
		}
	}
	if qc.kind == "Select" && sortArg != nil {
		c.checkPageSortKeysInSelect(arg, sortArg, entry)
	}
}

func (c *checker) resolveSortsCall(e ast.Expr, depth int) *ast.CallExpr {
	if depth > 4 || e == nil {
		return nil
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		if fn := c.anyCallee(x); fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == qpagePath && fn.Name() == "Sorts" {
			return x
		}
	case *ast.Ident, *ast.SelectorExpr:
		id := identOf(x)
		if id == nil {
			return nil
		}
		obj := c.pass.TypesInfo.Uses[id]
		if init := c.singleInit(obj); init != nil {
			return c.resolveSortsCall(init, depth+1)
		}
		if init := c.pkgVarInit(obj); init != nil {
			return c.resolveSortsCall(init, depth+1)
		}
	}
	return nil
}

func (c *checker) checkPageSortKeysInSelect(baseArg, sortArg ast.Expr, entry string) {
	sorts := c.resolveSortsCall(sortArg, 0)
	if sorts == nil {
		return
	}
	items, ok := c.selectItems(baseArg, 0)
	if !ok || len(items) == 0 {
		return
	}
	selected := make(map[string]bool, len(items))
	for _, it := range items {
		if it.name == "" {
			return // wildcard/All() or unnamed column: cannot know all output names
		}
		selected[it.name] = true
	}
	for _, a := range sorts.Args {
		ce, ok := ast.Unparen(a).(*ast.CallExpr)
		if !ok || ce.Ellipsis.IsValid() {
			continue
		}
		fn := c.anyCallee(ce)
		if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != qpagePath || (fn.Name() != "Sort" && fn.Name() != "Tiebreak") {
			continue
		}
		keys := ce.Args
		if fn.Name() == "Sort" {
			if len(keys) < 2 {
				continue
			}
			keys = keys[1:]
		}
		for _, ka := range keys {
			kc, ok := ast.Unparen(ka).(*ast.CallExpr)
			if !ok || len(kc.Args) != 1 {
				continue
			}
			kfn := c.anyCallee(kc)
			if kfn == nil || kfn.Pkg() == nil || kfn.Pkg().Path() != qpagePath || (kfn.Name() != "Asc" && kfn.Name() != "Desc") {
				continue
			}
			t, goField, ok := c.plainColumn(kc.Args[0])
			if !ok {
				continue
			}
			tf := c.tableFactOf(t)
			if tf == nil || tf.Cols[goField] == "" {
				continue
			}
			sqlCol := strings.ToLower(tf.Cols[goField])
			if !selected[sqlCol] {
				c.reportRich(baseArg, "V033", entry+": sort key column "+sqlCol+" is not selected by the base SELECT (cursor cannot read its value)",
					[]analysis.RelatedInformation{{Pos: kc.Pos(), End: kc.End(), Message: "sort key declared here"}}, nil)
				return
			}
		}
	}
}

// anyCallee is callee without the restriction to package qlx.
func (c *checker) anyCallee(call *ast.CallExpr) *types.Func {
	id := callIdent(call)
	if id == nil {
		return nil
	}
	fn, _ := c.pass.TypesInfo.Uses[id].(*types.Func)
	return fn
}
