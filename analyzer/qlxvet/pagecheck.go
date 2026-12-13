package qlxvet

import (
	"go/ast"
	"go/types"
	"strconv"
	"strings"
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
		c.sortsTiebreak(call)
		c.sortsRowFields(call, id, typeArg)
	case path == qpagePath && (fn.Name() == "Tiebreak" || fn.Name() == "Sort") && sig.Recv() == nil:
		c.checkDuplicateKeys(call, fn.Name())
	case path == qpagePath && (fn.Name() == "Asc" || fn.Name() == "Desc") && sig.Recv() == nil:
		c.checkKeyNullability(call)
	case path == qpagePath && fn.Name() == "Apply" && recvName(fn) == "Window" && len(call.Args) == 1:
		c.pageBase(call.Args[0], fn.Name())
	case isPgxexec(path) && fn.Name() == "Page" && (recvName(fn) == "Client" || recvName(fn) == "Tx") && len(call.Args) >= 2:
		c.pageBase(call.Args[1], "Page")
	}
}

func (c *checker) sortsRowFields(call *ast.CallExpr, id *ast.Ident, typeArg ast.Expr) {
	r := c.firstTypeArg(id, typeArg)
	if r == nil || hasTypeParam(r) {
		return
	}
	if ms := types.NewMethodSet(types.NewPointer(r)); ms.Len() > 0 && ms.Lookup(nil, "ScanTargets") != nil {
		return
	}
	st, ok := r.Underlying().(*types.Struct)
	if !ok {
		return
	}
	var fields []field
	collectFields(st, &fields)
	seen := map[string]field{}
	for _, f := range fields {
		if prev, dup := seen[f.name]; dup {
			c.report(call, "V033", "qpage.Sorts row type "+types.TypeString(r, nil)+": two fields ("+prev.goName+" and "+f.goName+") map to column "+strconv.Quote(f.name)+": tag one `db:\"-\"` or give it a distinct `db:\"...\"` tag")
			return
		}
		seen[f.name] = f
	}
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
	seen := map[keyRef]bool{}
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
		if seen[kr] {
			c.report(kc, "V033", "qpage."+kind+": column "+types.ExprString(ast.Unparen(kc.Args[0]))+" is a key twice")
			continue
		}
		seen[kr] = true
	}
}

func (c *checker) checkKeyNullability(call *ast.CallExpr) {
	if len(call.Args) != 1 {
		return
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

func (c *checker) sortsTiebreak(call *ast.CallExpr) {
	if call.Ellipsis.IsValid() {
		return // the options come from a slice: not readable here
	}
	for _, a := range call.Args {
		ce, ok := ast.Unparen(a).(*ast.CallExpr)
		if !ok {
			return // an option held in a variable: it may be the tiebreak
		}
		fn := c.anyCallee(ce)
		if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != qpagePath || (fn.Name() != "Sort" && fn.Name() != "Tiebreak" && fn.Name() != "Sizes") {
			return // an unknown call (a helper): it may be the tiebreak, stay silent
		}
		if fn.Name() == "Tiebreak" && len(ce.Args) > 0 {
			return
		}
		// Tiebreak() with no key adds nothing to the order: keep looking
		// for one that does, and report if none does.
	}
	c.report(call, "V033", "qpage.Sorts without a Tiebreak: if the sort keys are not unique, rows that share a value can be skipped or repeated at a page boundary; end every sort with the primary key (qpage.Tiebreak), or //qlx:ignore with the reason if a Sort already ends with a unique key")
}

func (c *checker) pageBase(arg ast.Expr, entry string) {
	qc := c.resolveQueryExpr(arg, 0)
	if qc.kind != "Select" && qc.kind != "SelectExists" {
		return
	}
	for _, l := range qc.links {
		switch l.name {
		case "OrderBy", "Limit", "Offset", "FetchFirst":
			c.report(l.call, "V032", l.name+" on the SELECT given to "+entry+": qpage adds its own ORDER BY and LIMIT after yours, so the cursor no longer follows the order of the rows (rows skipped or repeated); remove it and declare the order with qpage.Sort")
		}
	}
}

// anyCallee is callee without the restriction to package qlx.
func (c *checker) anyCallee(call *ast.CallExpr) *types.Func {
	var id *ast.Ident
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		id = f.Sel
	case *ast.Ident:
		id = f
	case *ast.IndexExpr:
		switch x := f.X.(type) {
		case *ast.SelectorExpr:
			id = x.Sel
		case *ast.Ident:
			id = x
		}
	case *ast.IndexListExpr:
		if s, ok := f.X.(*ast.SelectorExpr); ok {
			id = s.Sel
		}
	}
	if id == nil {
		return nil
	}
	fn, _ := c.pass.TypesInfo.Uses[id].(*types.Func)
	return fn
}
