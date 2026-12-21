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

const conflictV028Mask = ClDistinct | ClDistinctOn | ClGroupBy | ClHaving | ClAgg | ClWindow | ClSetOp

func (c *checker) crossPkgQueryFact(e ast.Expr) (QueryFact, bool) {
	e = ast.Unparen(e)
	if id := identOf(e); id != nil {
		if obj := c.pass.TypesInfo.Uses[id]; obj != nil {
			if obj.Pkg() != nil && obj.Pkg() != c.pass.Pkg {
				return c.lookupCrossPkgQueryFact(obj)
			}
			if init := c.singleInit(obj); init != nil && !c.reassigned[obj] && !c.selReassigned(obj) {
				return c.crossPkgQueryFact(init)
			}
		}
		return QueryFact{}, false
	}
	if ce, ok := e.(*ast.CallExpr); ok {
		if hf := c.anyCallee(ce); hf != nil && hf.Pkg() != nil && hf.Pkg() != c.pass.Pkg {
			return c.lookupCrossPkgQueryFact(hf.Origin())
		}
	}
	return QueryFact{}, false
}

func (c *checker) lookupCrossPkgQueryFact(obj types.Object) (QueryFact, bool) {
	if obj == nil {
		return QueryFact{}, false
	}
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

// BuilderState is the abstract state of a QLX query value at an SSA point.
type BuilderState struct {
	Known        bool
	Kind         string
	May          ClauseMask
	Must         ClauseMask
	ConflictV028 bool // true iff some real path combined ClForLock with conflictV028Mask
	Origin       token.Pos
}

type ssaTracker struct {
	c              *checker
	memo           map[ssa.Value]BuilderState
	localSummaries map[*ssa.Function]BuilderState
	visitingFn     map[*ssa.Function]bool
	instrIdx       map[*ssa.BasicBlock]map[ssa.Instruction]int
	reach          map[*ssa.BasicBlock]map[*ssa.BasicBlock]bool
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
		c:              c,
		memo:           map[ssa.Value]BuilderState{},
		localSummaries: map[*ssa.Function]BuilderState{},
		visitingFn:     map[*ssa.Function]bool{},
		instrIdx:       map[*ssa.BasicBlock]map[ssa.Instruction]int{},
		reach:          map[*ssa.BasicBlock]map[*ssa.BasicBlock]bool{},
	}
	st.computeLocalSummaries(ssaRes.SrcFuncs)
	st.memo = map[ssa.Value]BuilderState{}
	for _, fn := range ssaRes.SrcFuncs {
		if fn == nil || len(fn.Blocks) == 0 {
			continue
		}
		st.checkFunc(fn)
	}
}

func funcReturnsQuery(fn *ssa.Function) (int, bool) {
	if fn == nil || fn.Signature == nil || fn.Signature.Results() == nil {
		return 0, false
	}
	n := fn.Signature.Results().Len()
	if n < 1 || n > 2 {
		return 0, false
	}
	if !isQueryType(fn.Signature.Results().At(0).Type()) {
		return 0, false
	}
	return n, true
}

func (t *ssaTracker) computeLocalSummaries(funcs []*ssa.Function) {
	var candidates []*ssa.Function
	for _, fn := range funcs {
		if fn == nil || len(fn.Blocks) == 0 {
			continue
		}
		if _, ok := funcReturnsQuery(fn); ok {
			candidates = append(candidates, fn)
		}
	}
	if len(candidates) == 0 {
		return
	}
	// Bounded fixed-point passes so callers benefit from callee summaries in any order.
	for pass := 0; pass < 3; pass++ {
		changed := false
		t.memo = map[ssa.Value]BuilderState{}
		for _, fn := range candidates {
			nRes, _ := funcReturnsQuery(fn)
			t.visitingFn[fn] = true
			var retStates []BuilderState
			opaque := false
			for _, blk := range fn.Blocks {
				for _, instr := range blk.Instrs {
					ret, ok := instr.(*ssa.Return)
					if !ok || len(ret.Results) != nRes {
						continue
					}
					if nRes == 2 && !isNilSSAVal(ret.Results[1]) {
						// Error return branch: ignore zero query value.
						if isZeroQuerySSAVal(ret.Results[0]) {
							continue
						}
					}
					rs := t.evalRoot(ret.Results[0])
					if !rs.Known && rs.May == 0 && !rs.ConflictV028 {
						opaque = true
					}
					retStates = append(retStates, rs)
				}
			}
			delete(t.visitingFn, fn)
			if len(retStates) == 0 {
				continue
			}
			sum := joinStates(retStates)
			if opaque {
				sum.Known = false
				sum.Must = 0
			}
			if !sum.Known && sum.May == 0 && !sum.ConflictV028 {
				continue
			}
			if prev, exists := t.localSummaries[fn]; !exists || prev != sum {
				t.localSummaries[fn] = sum
				changed = true
			}
		}
		if !changed {
			break
		}
	}
}

func isNilSSAVal(v ssa.Value) bool {
	if c, ok := v.(*ssa.Const); ok {
		return c.IsNil()
	}
	return false
}

func isZeroQuerySSAVal(v ssa.Value) bool {
	if c, ok := v.(*ssa.Const); ok {
		return c.Value == nil
	}
	if un, ok := v.(*ssa.UnOp); ok && un.Op == token.MUL {
		if alloc, ok := un.X.(*ssa.Alloc); ok && alloc.Referrers() != nil {
			for _, r := range *alloc.Referrers() {
				if _, isStore := r.(*ssa.Store); isStore {
					return false
				}
			}
			return true
		}
	}
	return false
}

func calleePkgAndName(callee *ssa.Function) (pkgPath, name string, fnObj *types.Func, ok bool) {
	if callee == nil {
		return "", "", nil, false
	}
	if fn, ok := callee.Object().(*types.Func); ok && fn.Pkg() != nil {
		return fn.Pkg().Path(), fn.Name(), fn.Origin(), true
	}
	if orig := callee.Origin(); orig != nil {
		if fn, ok := orig.Object().(*types.Func); ok && fn.Pkg() != nil {
			return fn.Pkg().Path(), fn.Name(), fn.Origin(), true
		}
		if orig.Pkg != nil && orig.Pkg.Pkg != nil {
			return orig.Pkg.Pkg.Path(), orig.Name(), nil, true
		}
	}
	if callee.Pkg != nil && callee.Pkg.Pkg != nil {
		return callee.Pkg.Pkg.Path(), callee.Name(), nil, true
	}
	return "", "", nil, false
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
			pkgPath, fnName, _, ok := calleePkgAndName(cc.StaticCallee())
			if !ok {
				continue
			}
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
		case "Render", "SQL", "Resolve", "Prepare", "Register", "Tagged":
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
	st := t.evalRoot(arg)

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
	if st.ConflictV028 ||
		(st.Must&ClForLock != 0 && st.May&conflictV028Mask != 0) ||
		(st.May&ClForLock != 0 && st.Must&conflictV028Mask != 0) {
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
			out.ConflictV028 = out.ConflictV028 || st.ConflictV028
			if out.Origin == token.NoPos {
				out.Origin = st.Origin
			}
			continue
		}
		out.May |= st.May
		out.Must &= st.Must
		out.ConflictV028 = out.ConflictV028 || st.ConflictV028
		if out.Origin == token.NoPos {
			out.Origin = st.Origin
		}
	}
	return out
}

func (t *ssaTracker) evalRoot(v ssa.Value) BuilderState {
	if cached, ok := t.memo[v]; ok {
		return cached
	}
	// Run bounded fixed-point passes if a cycle is encountered so loop-added May
	// clauses (such as OrderBy in a loop) stabilize without leaving Known=true.
	var prev BuilderState
	for pass := 0; pass < 4; pass++ {
		cycleMemo := map[ssa.Value]BuilderState{}
		for k, mv := range t.memo {
			cycleMemo[k] = mv
		}
		st, hitCycle := t.evalWithCycles(v, map[ssa.Value]bool{}, cycleMemo)
		if !hitCycle {
			return st
		}
		// Keep previous May across iterations for back-edges; always Unknown/Must=0.
		st.Known = false
		st.Must = 0
		if st == prev && pass > 0 {
			t.memo[v] = st
			return st
		}
		prev = st
		t.memo[v] = st
	}
	return prev
}

func (t *ssaTracker) evalWithCycles(v ssa.Value, visiting map[ssa.Value]bool, cycleMemo map[ssa.Value]BuilderState) (BuilderState, bool) {
	if v == nil {
		return BuilderState{Known: false}, false
	}
	if cached, ok := cycleMemo[v]; ok && !visiting[v] {
		// In pass > 0, if v was cached only from a previous cycle pass, allow re-evaluation when active?
		// Keep cached result from t.memo unless revisiting a cycle root.
		return cached, false
	}
	if visiting[v] {
		if prev, ok := t.memo[v]; ok {
			return BuilderState{
				Known:        false,
				Kind:         prev.Kind,
				May:          prev.May,
				Must:         0,
				ConflictV028: prev.ConflictV028,
				Origin:       prev.Origin,
			}, true
		}
		return BuilderState{Known: false}, true
	}
	visiting[v] = true
	defer delete(visiting, v)

	var st BuilderState
	hitCycle := false
	switch x := v.(type) {
	case *ssa.MakeInterface:
		st, hitCycle = t.evalWithCycles(x.X, visiting, cycleMemo)
	case *ssa.ChangeType:
		st, hitCycle = t.evalWithCycles(x.X, visiting, cycleMemo)
	case *ssa.Phi:
		edges := make([]BuilderState, 0, len(x.Edges))
		for _, e := range x.Edges {
			es, hc := t.evalWithCycles(e, visiting, cycleMemo)
			if hc {
				hitCycle = true
			}
			edges = append(edges, es)
		}
		st = joinStates(edges)
	case *ssa.Call:
		st, hitCycle = t.evalCall(x, visiting, cycleMemo)
	case *ssa.Extract:
		if x.Index == 0 {
			if call, ok := x.Tuple.(*ssa.Call); ok {
				st, hitCycle = t.evalCall(call, visiting, cycleMemo)
			}
		}
	case *ssa.UnOp:
		if x.Op == token.MUL {
			st, hitCycle = t.evalLoad(x.X, x, visiting, cycleMemo)
		}
	default:
		st = BuilderState{Known: false}
	}
	if !hitCycle {
		t.memo[v] = st
	}
	cycleMemo[v] = st
	return st, hitCycle
}

func (t *ssaTracker) evalLoad(ptr ssa.Value, load *ssa.UnOp, visiting map[ssa.Value]bool, cycleMemo map[ssa.Value]BuilderState) (BuilderState, bool) {
	switch p := ptr.(type) {
	case *ssa.Global:
		obj := p.Object()
		if obj != nil && !t.c.reassigned[obj] {
			if qf, ok := t.c.lookupCrossPkgQueryFact(obj); ok {
				return stateFromQueryFact(&qf, p.Pos()), false
			}
			if init := t.c.pkgVarInit(obj); init != nil {
				qc := t.c.resolveQueryExpr(init, 0)
				if qc.kind != "" {
					m := clauseMaskFromLinks(qc.links, qc.kind)
					return BuilderState{
						Known:        true,
						Kind:         qc.kind,
						May:          m,
						Must:         m,
						ConflictV028: m&ClForLock != 0 && m&conflictV028Mask != 0,
						Origin:       init.Pos(),
					}, false
				}
			}
		}
	case *ssa.Alloc:
		refs := p.Referrers()
		if refs == nil {
			return BuilderState{Known: false}, false
		}
		var stores []BuilderState
		allDominate := true
		hitCycle := false
		for _, instr := range *refs {
			s, ok := instr.(*ssa.Store)
			if !ok || s.Addr != p {
				continue
			}
			if !t.storeReachesLoad(s, load) {
				continue
			}
			if !t.storeDominatesLoad(s, load) {
				allDominate = false
			}
			if visiting[s.Val] {
				hitCycle = true
				continue
			}
			es, hc := t.evalWithCycles(s.Val, visiting, cycleMemo)
			if hc {
				hitCycle = true
			}
			stores = append(stores, es)
		}
		if len(stores) > 0 {
			st := joinStates(stores)
			if !allDominate || len(stores) > 1 {
				st.Known = false
				st.Must = 0
			}
			return st, hitCycle
		}
	case *ssa.FieldAddr:
		return t.evalFieldLoad(p.X, p.Field, load, visiting, cycleMemo)
	}
	return BuilderState{Known: false}, false
}

func (t *ssaTracker) evalFieldLoad(structPtr ssa.Value, field int, load *ssa.UnOp, visiting map[ssa.Value]bool, cycleMemo map[ssa.Value]BuilderState) (BuilderState, bool) {
	if structPtr == nil || visiting[structPtr] {
		return BuilderState{Known: false}, structPtr != nil
	}
	visiting[structPtr] = true
	defer delete(visiting, structPtr)
	baseRefs := structPtr.Referrers()
	if baseRefs == nil {
		return BuilderState{Known: false}, false
	}
	var stores []BuilderState
	allDominate := true
	escaped := false
	hitCycle := false
	for _, ref := range *baseRefs {
		switch r := ref.(type) {
		case *ssa.FieldAddr:
			if r.Field != field || r.Referrers() == nil {
				continue
			}
			for _, instr := range *r.Referrers() {
				s, ok := instr.(*ssa.Store)
				if !ok || s.Addr != r {
					continue
				}
				if !t.storeReachesLoad(s, load) {
					continue
				}
				if !t.storeDominatesLoad(s, load) {
					allDominate = false
				}
				if visiting[s.Val] {
					hitCycle = true
					continue
				}
				es, hc := t.evalWithCycles(s.Val, visiting, cycleMemo)
				if hc {
					hitCycle = true
				}
				stores = append(stores, es)
			}
		case *ssa.Store:
			if r.Addr == structPtr {
				// Whole-struct copy such as `h := queryHolder{base: q}` emits
				// `*h = *complit` in Go SSA.
				if !t.storeReachesLoad(r, load) {
					continue
				}
				if !t.storeDominatesLoad(r, load) {
					allDominate = false
				}
				if un, ok := r.Val.(*ssa.UnOp); ok && un.Op == token.MUL {
					es, hc := t.evalFieldLoad(un.X, field, un, visiting, cycleMemo)
					if hc {
						hitCycle = true
					}
					if es.Known || es.May != 0 || es.ConflictV028 {
						stores = append(stores, es)
					}
				}
			} else if r.Val == structPtr {
				escaped = true
			}
		case *ssa.Call:
			escaped = true
		}
	}
	if len(stores) > 0 {
		st := joinStates(stores)
		if escaped || !allDominate || len(stores) > 1 {
			st.Known = false
			st.Must = 0
		}
		return st, hitCycle
	}
	return BuilderState{Known: false}, hitCycle
}

func (t *ssaTracker) blockInstrIndex(b *ssa.BasicBlock, target ssa.Instruction) int {
	m, ok := t.instrIdx[b]
	if !ok {
		m = make(map[ssa.Instruction]int, len(b.Instrs))
		for i, ins := range b.Instrs {
			m[ins] = i
		}
		t.instrIdx[b] = m
	}
	if idx, ok := m[target]; ok {
		return idx
	}
	return -1
}

func (t *ssaTracker) reachableFrom(start *ssa.BasicBlock) map[*ssa.BasicBlock]bool {
	if cached, ok := t.reach[start]; ok {
		return cached
	}
	seen := map[*ssa.BasicBlock]bool{}
	queue := []*ssa.BasicBlock{start}
	for len(queue) > 0 {
		b := queue[0]
		queue = queue[1:]
		if b == nil || seen[b] {
			continue
		}
		seen[b] = true
		queue = append(queue, b.Succs...)
	}
	t.reach[start] = seen
	return seen
}

func (t *ssaTracker) storeDominatesLoad(s *ssa.Store, load *ssa.UnOp) bool {
	sb, lb := s.Block(), load.Block()
	if sb == nil || lb == nil {
		return false
	}
	if sb == lb {
		return t.blockInstrIndex(sb, s) < t.blockInstrIndex(lb, load)
	}
	return sb.Dominates(lb)
}

func (t *ssaTracker) storeReachesLoad(s *ssa.Store, load *ssa.UnOp) bool {
	sb, lb := s.Block(), load.Block()
	if sb == nil || lb == nil {
		return false
	}
	if sb == lb {
		if t.blockInstrIndex(sb, s) < t.blockInstrIndex(lb, load) {
			return true
		}
		// Store comes after load in the same block: only reaches via a back-edge.
		for _, succ := range sb.Succs {
			if t.reachableFrom(succ)[lb] {
				return true
			}
		}
		return false
	}
	return t.reachableFrom(sb)[lb]
}

func (t *ssaTracker) evalCall(call *ssa.Call, visiting map[ssa.Value]bool, cycleMemo map[ssa.Value]BuilderState) (BuilderState, bool) {
	pkgPath, name, fnObj, ok := calleePkgAndName(call.Call.StaticCallee())
	if !ok {
		return BuilderState{Known: false}, false
	}

	if pkgPath == qlxPath {
		var isMethod bool
		if callee := call.Call.StaticCallee(); callee != nil && callee.Signature != nil && callee.Signature.Recv() != nil {
			isMethod = true
		} else if fnObj != nil {
			if sig, _ := fnObj.Type().(*types.Signature); sig != nil && sig.Recv() != nil {
				isMethod = true
			}
		}

		if !isMethod {
			switch name {
			case "Select":
				m := t.callArgClauses(call.Call.Args)
				return BuilderState{Known: true, Kind: "Select", May: m, Must: m, Origin: call.Pos()}, false
			case "SelectExists":
				return BuilderState{Known: true, Kind: "SelectExists", May: ClWhere, Must: ClWhere, Origin: call.Pos()}, false
			case "Update":
				return BuilderState{Known: true, Kind: "Update", Origin: call.Pos()}, false
			case "DeleteFrom":
				return BuilderState{Known: true, Kind: "DeleteFrom", Origin: call.Pos()}, false
			case "InsertInto":
				return BuilderState{Known: true, Kind: "InsertInto", Origin: call.Pos()}, false
			case "Merge":
				return BuilderState{Known: true, Kind: "Merge", Origin: call.Pos()}, false
			case "Tagged", "Register":
				if len(call.Call.Args) == 2 {
					return t.evalWithCycles(call.Call.Args[1], visiting, cycleMemo)
				}
			case "Union", "UnionAll", "Intersect", "IntersectAll", "Except", "ExceptAll":
				if len(call.Call.Args) == 2 {
					l, hc1 := t.evalWithCycles(call.Call.Args[0], visiting, cycleMemo)
					r, hc2 := t.evalWithCycles(call.Call.Args[1], visiting, cycleMemo)
					conflict := l.ConflictV028 || r.ConflictV028 || ((l.May|r.May)&ClForLock != 0)
					return BuilderState{
						Known:        l.Known && r.Known,
						Kind:         "SetOp",
						May:          l.May | r.May | ClSetOp,
						Must:         (l.Must & r.Must) | ClSetOp,
						ConflictV028: conflict,
						Origin:       call.Pos(),
					}, hc1 || hc2
				}
			}
			return BuilderState{Known: false}, false
		}

		// Builder method call: receiver is Args[0].
		if len(call.Call.Args) >= 1 && isQueryType(call.Call.Args[0].Type()) {
			base, hc := t.evalWithCycles(call.Call.Args[0], visiting, cycleMemo)
			if name == "Union" || name == "UnionAll" || name == "Intersect" || name == "IntersectAll" || name == "Except" || name == "ExceptAll" {
				var r BuilderState
				var hc2 bool
				if len(call.Call.Args) >= 2 {
					r, hc2 = t.evalWithCycles(call.Call.Args[1], visiting, cycleMemo)
				}
				conflict := base.ConflictV028 || r.ConflictV028 || ((base.May|r.May)&ClForLock != 0)
				return BuilderState{
					Known:        base.Known && r.Known,
					Kind:         "SetOp",
					May:          base.May | r.May | ClSetOp,
					Must:         (base.Must & r.Must) | ClSetOp,
					ConflictV028: conflict,
					Origin:       call.Pos(),
				}, hc || hc2
			}
			bit := clauseBit(name)
			if name == "Select" || name == "SelectExists" {
				return base, hc
			}
			out := base
			if bit&ClForLock != 0 && base.May&conflictV028Mask != 0 {
				out.ConflictV028 = true
			}
			if bit&conflictV028Mask != 0 && base.May&ClForLock != 0 {
				out.ConflictV028 = true
			}
			out.May |= bit
			if out.Known {
				out.Must |= bit
			}
			if bit&(ClOrderBy|ClLimit|ClOffset|ClFetchFirst|ClForLock|ClLockMod|ClDistinct|ClDistinctOn|ClGroupBy|ClHaving) != 0 {
				out.Origin = call.Pos()
			}
			return out, hc
		}
	}

	// Intra-package helper function summary (covers unexported / branching helpers).
	if callee := call.Call.StaticCallee(); callee != nil && !t.visitingFn[callee] {
		if ls, ok := t.localSummaries[callee]; ok {
			if ls.Origin == token.NoPos {
				ls.Origin = call.Pos()
			}
			return ls, false
		}
		if orig := callee.Origin(); orig != nil && !t.visitingFn[orig] {
			if ls, ok := t.localSummaries[orig]; ok {
				if ls.Origin == token.NoPos {
					ls.Origin = call.Pos()
				}
				return ls, false
			}
		}
	}

	// Cross-package or helper function returning a SelectFact or QueryFact.
	if fnObj != nil {
		if qf, ok := t.c.lookupCrossPkgQueryFact(fnObj); ok {
			return stateFromQueryFact(&qf, call.Pos()), false
		}
	}
	return BuilderState{Known: false}, false
}

func (t *ssaTracker) callArgClauses(args []ssa.Value) ClauseMask {
	// Detect aggregate (AggExpr/OrderedAgg) or window (WinExpr) arguments
	// passed inside Select(...), including expressions wrapped with .As(...),
	// predicates, or other non-query operators.
	var m ClauseMask
	seen := map[ssa.Value]bool{}
	for _, a := range args {
		s, ok := a.(*ssa.Slice)
		if !ok {
			continue
		}
		// In Go SSA, variadic arguments are stored into the backing array s.X
		// (an *ssa.Alloc), then sliced via `slice s.X[:]`.
		target := s.X
		if target == nil || target.Referrers() == nil {
			target = s
		}
		refs := target.Referrers()
		if refs == nil {
			continue
		}
		for _, r := range *refs {
			ia, ok := r.(*ssa.IndexAddr)
			if !ok || ia.X != target || ia.Referrers() == nil {
				continue
			}
			for _, ir := range *ia.Referrers() {
				st, ok := ir.(*ssa.Store)
				if !ok || st.Addr != ia || st.Val == nil {
					continue
				}
				m |= aggWinMaskOfSSA(st.Val, seen)
			}
		}
	}
	return m
}

func aggWinMaskOfSSA(v ssa.Value, seen map[ssa.Value]bool) ClauseMask {
	if v == nil || seen[v] {
		return 0
	}
	seen[v] = true
	if typ := v.Type(); typ != nil {
		switch {
		case isNamed(typ, "WinExpr"):
			return ClWindow
		case isAggType(typ):
			return ClAgg
		}
		tn := typ.String()
		switch {
		case strings.Contains(tn, ".WinExpr["):
			return ClWindow
		case strings.Contains(tn, ".AggExpr["), strings.Contains(tn, ".OrderedAgg["):
			return ClAgg
		}
	}
	switch x := v.(type) {
	case *ssa.MakeInterface:
		return aggWinMaskOfSSA(x.X, seen)
	case *ssa.ChangeType:
		return aggWinMaskOfSSA(x.X, seen)
	case *ssa.Call:
		pkgPath, name, _, ok := calleePkgAndName(x.Call.StaticCallee())
		if !ok {
			return 0
		}
		if pkgPath == qlxPath {
			switch name {
			case "Over":
				return ClWindow
			case "Select", "SelectExists", "Scalar", "ScalarN", "Exists", "ArrayFromQuery",
				"Subquery", "Lateral", "InSelect", "NotInSelect", "AnySelect", "AllSelect":
				// Nested query has its own SELECT/FROM/locking scope.
				return 0
			}
		}
		var m ClauseMask
		for _, a := range x.Call.Args {
			m |= aggWinMaskOfSSA(a, seen)
		}
		return m
	case *ssa.BinOp:
		return aggWinMaskOfSSA(x.X, seen) | aggWinMaskOfSSA(x.Y, seen)
	case *ssa.UnOp:
		return aggWinMaskOfSSA(x.X, seen)
	}
	return 0
}

func stateFromQueryFact(qf *QueryFact, pos token.Pos) BuilderState {
	return BuilderState{
		Known:        true,
		Kind:         qf.Kind,
		May:          qf.May,
		Must:         qf.Must,
		ConflictV028: qf.May&ClForLock != 0 && qf.May&conflictV028Mask != 0,
		Origin:       pos,
	}
}
