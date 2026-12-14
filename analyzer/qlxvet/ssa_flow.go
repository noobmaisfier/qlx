package qlxvet

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/buildssa"
	"golang.org/x/tools/go/ssa"
)

// ssa_flow.go implements May/Must dataflow analysis over SSA form
// (buildssa.Analyzer) to catch issues in variables passed across statements and
// conditional branches while avoiding false positives on incomplete branches.

func (c *checker) crossPkgQueryFact(e ast.Expr) (QueryFact, bool) {
	e = ast.Unparen(e)
	lookup := func(obj types.Object) (QueryFact, bool) {
		var sf SelectFact
		if c.pass.ImportObjectFact(obj, &sf) && sf.Kind != "" {
			return QueryFact{Kind: sf.Kind, May: sf.May, Must: sf.Must, Table: sf.Table, Items: sf.Items}, true
		}
		var qf QueryFact
		if c.pass.ImportObjectFact(obj, &qf) && qf.Kind != "" {
			return qf, true
		}
		return QueryFact{}, false
	}
	if ce, ok := e.(*ast.CallExpr); ok {
		if hf := c.anyCallee(ce); hf != nil && hf.Pkg() != nil && hf.Pkg() != c.pass.Pkg {
			return lookup(hf.Origin())
		}
		return QueryFact{}, false
	}
	if id := identOf(e); id != nil {
		if obj := c.pass.TypesInfo.Uses[id]; obj != nil && obj.Pkg() != nil && obj.Pkg() != c.pass.Pkg {
			return lookup(obj)
		}
	}
	return QueryFact{}, false
}

// BuilderState is the abstract state of a QLX query value at an SSA point.
type BuilderState struct {
	Known  bool
	Kind   string
	May    ClauseMask
	Must   ClauseMask
	Origin token.Pos
}

type ssaTracker struct {
	c    *checker
	memo map[ssa.Value]BuilderState
}

func (c *checker) runSSAFlow() {
	raw := c.pass.ResultOf[buildssa.Analyzer]
	ssaRes, _ := raw.(*buildssa.SSA)
	if ssaRes == nil {
		return
	}
	if c.pass.Pkg != nil {
		p := c.pass.Pkg.Path()
		if p == qlxPath || p == qpagePath || isPgxexec(p) {
			return
		}
	}
	st := &ssaTracker{
		c:    c,
		memo: map[ssa.Value]BuilderState{},
	}
	for _, fn := range ssaRes.SrcFuncs {
		if fn == nil || len(fn.Blocks) == 0 {
			continue
		}
		st.checkFunc(fn)
	}
}

func (t *ssaTracker) checkFunc(fn *ssa.Function) {
	for _, blk := range fn.Blocks {
		for _, instr := range blk.Instrs {
			ci, ok := instr.(ssa.CallInstruction)
			if !ok {
				continue
			}
			cc := ci.Common()
			if cc == nil {
				continue
			}
			callee := cc.StaticCallee()
			if callee == nil || callee.Pkg == nil || callee.Pkg.Pkg == nil {
				continue
			}
			pkgPath := callee.Pkg.Pkg.Path()
			fnName := callee.Name()
			sinkArg, sinkName, isSink := sinkQueryArg(cc, pkgPath, fnName)
			if !isSink || sinkArg == nil {
				continue
			}
			t.checkSinkArg(cc.Pos(), sinkArg, sinkName)
		}
	}
}

func sinkQueryArg(cc *ssa.CallCommon, pkgPath, fnName string) (ssa.Value, string, bool) {
	switch {
	case pkgPath == qlxPath:
		switch fnName {
		case "Render", "SQL", "Prepare", "Register", "Tagged":
			if len(cc.Args) >= 2 {
				return cc.Args[1], fnName, true
			}
		case "Explain":
			if len(cc.Args) >= 1 {
				return cc.Args[0], fnName, true
			}
		}
	case pkgPath == qpagePath && fnName == "Apply":
		if len(cc.Args) >= 2 {
			return cc.Args[1], "Apply", true
		}
	case isPgxexec(pkgPath):
		if fnName == "InsertMany" || fnName == "InsertManyReturning" {
			return nil, "", false
		}
		for _, a := range cc.Args {
			if a != nil && isQueryType(a.Type()) {
				return a, fnName, true
			}
		}
	}
	return nil, "", false
}

func (t *ssaTracker) checkSinkArg(callPos token.Pos, arg ssa.Value, sinkName string) {
	if !callPos.IsValid() {
		return
	}
	st := t.eval(arg, map[ssa.Value]bool{})

	// Absent clauses: report only when Known && May == 0 (missing on all paths -> zero FP).
	if st.Known {
		switch st.Kind {
		case "Update":
			if st.May&(ClWhere|ClAll) == 0 {
				t.reportSink(callPos, st.Origin, "V002", "UPDATE reaches "+sinkName+" without Where or All; it will not render (add Where, or All() to mean every row)")
			}
			if st.May&ClSet == 0 {
				t.reportSink(callPos, st.Origin, "V012", "UPDATE reaches "+sinkName+" without Set or SetPatch; it will not render")
			}
		case "DeleteFrom":
			if st.May&(ClWhere|ClAll) == 0 {
				t.reportSink(callPos, st.Origin, "V002", "DELETE reaches "+sinkName+" without Where or All; it will not render (add Where, or All() to mean every row)")
			}
		case "InsertInto":
			if st.May&(ClRows|ClDefaultValues|ClFromQuery) == 0 {
				t.reportSink(callPos, st.Origin, "V012", "INSERT reaches "+sinkName+" without Row, Values, Chunks, DefaultValues, or FromQuery")
			}
		case "Merge":
			if st.May&ClUsing == 0 || st.May&ClOn == 0 || st.May&ClWhen == 0 {
				t.reportSink(callPos, st.Origin, "V012", "MERGE reaches "+sinkName+" missing Using, On, or When")
			}
		}
	}

	// Present forbidden clauses (safe on May, even if another branch is opaque).
	if sinkName == "Page" || sinkName == "Apply" {
		if st.May&(ClOrderBy|ClLimit|ClOffset|ClFetchFirst) != 0 {
			var clauses []string
			for _, cls := range []struct {
				b ClauseMask
				n string
			}{
				{ClOrderBy, "OrderBy"},
				{ClLimit, "Limit"},
				{ClOffset, "Offset"},
				{ClFetchFirst, "FetchFirst"},
			} {
				if st.May&cls.b != 0 {
					clauses = append(clauses, cls.n)
				}
			}
			t.reportSink(callPos, st.Origin, "V032", strings.Join(clauses, "/")+" on the SELECT given to "+sinkName+": qpage adds its own ORDER BY and LIMIT after yours, so rows can be skipped or repeated; remove it and declare the order with qpage.Sort")
		}
	}
	if st.May&ClForLock != 0 && st.May&(ClDistinct|ClDistinctOn|ClGroupBy|ClHaving|ClAgg|ClWindow|ClSetOp) != 0 {
		t.reportSink(callPos, st.Origin, "V028", "row locking combined with DISTINCT, GROUP BY, HAVING, aggregate, window, or set operation")
	}
	if st.May&ClLockMod != 0 && st.May&ClForLock == 0 && st.Known {
		t.reportSink(callPos, st.Origin, "V012", "Of/NoWait/SkipLocked requires a locking clause (ForUpdate/ForShare/...)")
	}
}

func (t *ssaTracker) reportSink(pos, origin token.Pos, code, msg string) {
	if t.c.hasReported(pos, code) {
		return
	}
	var rel []analysis.RelatedInformation
	if origin.IsValid() && origin != pos {
		rel = []analysis.RelatedInformation{{
			Pos:     origin,
			End:     origin,
			Message: "query built or modified here",
		}}
	}
	t.c.reportPosRich(pos, pos, code, msg, rel, nil)
}

func joinStates(states []BuilderState) BuilderState {
	if len(states) == 0 {
		return BuilderState{Known: false}
	}
	out := states[0]
	for _, st := range states[1:] {
		if !st.Known || !out.Known || st.Kind != out.Kind {
			out.Known = false
			out.May |= st.May
			out.Must = 0
			if out.Origin == token.NoPos {
				out.Origin = st.Origin
			}
			continue
		}
		out.May |= st.May
		out.Must &= st.Must
		if out.Origin == token.NoPos {
			out.Origin = st.Origin
		}
	}
	return out
}

func (t *ssaTracker) eval(v ssa.Value, visiting map[ssa.Value]bool) BuilderState {
	if v == nil {
		return BuilderState{Known: false}
	}
	if cached, ok := t.memo[v]; ok {
		return cached
	}
	if visiting[v] {
		return BuilderState{Known: false}
	}
	visiting[v] = true
	defer delete(visiting, v)

	var st BuilderState
	hitCycle := false
	switch x := v.(type) {
	case *ssa.MakeInterface:
		st = t.eval(x.X, visiting)
	case *ssa.ChangeType:
		st = t.eval(x.X, visiting)
	case *ssa.Phi:
		edges := make([]BuilderState, 0, len(x.Edges))
		for _, e := range x.Edges {
			if visiting[e] {
				hitCycle = true
			}
			edges = append(edges, t.eval(e, visiting))
		}
		st = joinStates(edges)
	case *ssa.Call:
		st = t.evalCall(x, visiting)
	case *ssa.Extract:
		// Call returning (Query, error) or (Query, bool)
		if x.Index == 0 {
			if call, ok := x.Tuple.(*ssa.Call); ok {
				st = t.evalCall(call, visiting)
			}
		}
	case *ssa.UnOp:
		if x.Op == token.MUL {
			st = t.evalLoad(x.X, visiting)
		}
	default:
		st = BuilderState{Known: false}
	}
	if !hitCycle {
		t.memo[v] = st
	}
	return st
}

func (t *ssaTracker) evalLoad(ptr ssa.Value, visiting map[ssa.Value]bool) BuilderState {
	switch p := ptr.(type) {
	case *ssa.Global:
		obj := p.Object()
		if obj != nil && !t.c.reassigned[obj] {
			var sf SelectFact
			if t.c.pass.ImportObjectFact(obj, &sf) && sf.Kind != "" {
				return stateFromQueryFact(&QueryFact{Kind: sf.Kind, May: sf.May, Must: sf.Must, Table: sf.Table}, p.Pos())
			}
			var qf QueryFact
			if t.c.pass.ImportObjectFact(obj, &qf) && qf.Kind != "" {
				return stateFromQueryFact(&qf, p.Pos())
			}
			if init := t.c.pkgVarInit(obj); init != nil {
				qc := t.c.resolveQueryExpr(init, 0)
				if qc.kind != "" {
					m := clauseMaskFromLinks(qc.links, qc.kind)
					return BuilderState{Known: true, Kind: qc.kind, May: m, Must: m, Origin: init.Pos()}
				}
			}
		}
	case *ssa.Alloc:
		refs := p.Referrers()
		if refs == nil {
			return BuilderState{Known: false}
		}
		var stores []BuilderState
		for _, instr := range *refs {
			s, ok := instr.(*ssa.Store)
			if !ok || s.Addr != p {
				continue
			}
			if visiting[s.Val] {
				return BuilderState{Known: false}
			}
			stores = append(stores, t.eval(s.Val, visiting))
		}
		if len(stores) > 0 {
			return joinStates(stores)
		}
	}
	return BuilderState{Known: false}
}

func (t *ssaTracker) evalCall(call *ssa.Call, visiting map[ssa.Value]bool) BuilderState {
	callee := call.Call.StaticCallee()
	if callee == nil || callee.Pkg == nil || callee.Pkg.Pkg == nil {
		return BuilderState{Known: false}
	}
	pkgPath := callee.Pkg.Pkg.Path()
	name := callee.Name()

	if pkgPath == qlxPath {
		sig := callee.Signature
		if sig != nil && sig.Recv() == nil {
			switch name {
			case "Select":
				m := t.callArgClauses(call.Call.Args)
				return BuilderState{Known: true, Kind: "Select", May: m, Must: m, Origin: call.Pos()}
			case "SelectExists":
				return BuilderState{Known: true, Kind: "SelectExists", May: ClWhere, Must: ClWhere, Origin: call.Pos()}
			case "Update":
				return BuilderState{Known: true, Kind: "Update", Origin: call.Pos()}
			case "DeleteFrom":
				return BuilderState{Known: true, Kind: "DeleteFrom", Origin: call.Pos()}
			case "InsertInto":
				return BuilderState{Known: true, Kind: "InsertInto", Origin: call.Pos()}
			case "Merge":
				return BuilderState{Known: true, Kind: "Merge", Origin: call.Pos()}
			case "Tagged", "Register":
				if len(call.Call.Args) == 2 {
					return t.eval(call.Call.Args[1], visiting)
				}
			case "Union", "UnionAll", "Intersect", "IntersectAll", "Except", "ExceptAll":
				if len(call.Call.Args) == 2 {
					l := t.eval(call.Call.Args[0], visiting)
					r := t.eval(call.Call.Args[1], visiting)
					return BuilderState{
						Known:  l.Known && r.Known,
						Kind:   "SetOp",
						May:    l.May | r.May | ClSetOp,
						Must:   (l.Must & r.Must) | ClSetOp,
						Origin: call.Pos(),
					}
				}
			}
			return BuilderState{Known: false}
		}

		// Builder method call: receiver is Args[0].
		if len(call.Call.Args) >= 1 && isQueryType(call.Call.Args[0].Type()) {
			base := t.eval(call.Call.Args[0], visiting)
			if name == "Union" || name == "UnionAll" || name == "Intersect" || name == "IntersectAll" || name == "Except" || name == "ExceptAll" {
				var r BuilderState
				if len(call.Call.Args) >= 2 {
					r = t.eval(call.Call.Args[1], visiting)
				}
				return BuilderState{
					Known:  base.Known && r.Known,
					Kind:   "SetOp",
					May:    base.May | r.May | ClSetOp,
					Must:   (base.Must & r.Must) | ClSetOp,
					Origin: call.Pos(),
				}
			}
			bit := clauseBit(name)
			if name == "Select" || name == "SelectExists" || !base.Known {
				return base
			}
			out := base
			out.May |= bit
			out.Must |= bit
			if bit&(ClOrderBy|ClLimit|ClOffset|ClFetchFirst|ClForLock|ClLockMod|ClDistinct|ClDistinctOn|ClGroupBy|ClHaving) != 0 {
				out.Origin = call.Pos()
			}
			return out
		}
	}

	// Cross-package or helper function returning a SelectFact or QueryFact.
	if obj := callee.Object(); obj != nil {
		if fn, ok := obj.(*types.Func); ok {
			var sf SelectFact
			if t.c.pass.ImportObjectFact(fn.Origin(), &sf) && sf.Kind != "" {
				return stateFromQueryFact(&QueryFact{Kind: sf.Kind, May: sf.May, Must: sf.Must, Table: sf.Table}, call.Pos())
			}
			var qf QueryFact
			if t.c.pass.ImportObjectFact(fn.Origin(), &qf) && qf.Kind != "" {
				return stateFromQueryFact(&qf, call.Pos())
			}
		}
	}
	return BuilderState{Known: false}
}

func (t *ssaTracker) callArgClauses(args []ssa.Value) ClauseMask {
	// Detect aggregate or window arguments passed inside Select(...).
	var m ClauseMask
	for _, a := range args {
		s, ok := a.(*ssa.Slice)
		if !ok {
			continue
		}
		refs := s.Referrers()
		if refs == nil {
			continue
		}
		for _, r := range *refs {
			ia, ok := r.(*ssa.IndexAddr)
			if !ok || ia.X != s || ia.Referrers() == nil {
				continue
			}
			for _, ir := range *ia.Referrers() {
				st, ok := ir.(*ssa.Store)
				if !ok || st.Addr != ia || st.Val == nil {
					continue
				}
				tn := st.Val.Type().String()
				switch {
				case strings.Contains(tn, ".AggExpr["):
					m |= ClAgg
				case strings.Contains(tn, ".WinExpr["):
					m |= ClWindow
				}
			}
		}
	}
	return m
}

func stateFromQueryFact(qf *QueryFact, pos token.Pos) BuilderState {
	return BuilderState{
		Known:  true,
		Kind:   qf.Kind,
		May:    qf.May,
		Must:   qf.Must,
		Origin: pos,
	}
}
