package qlxvet

import (
	"go/ast"
	"go/constant"
	"go/types"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// consts.go validates constant arguments, enum values, numeric bounds,
// identifiers, forbidden zero literals, keyset edge cases, nil args, and
// unhashable Cache keys (V040 / V039 for Param{}).

var validEnums = map[string]map[string]bool{
	"CopyFormat":   {"text": true, "csv": true, "binary": true, "json": true},
	"OnErrorMode":  {"stop": true, "ignore": true, "set_null": true},
	"LogVerbosity": {"default": true, "verbose": true, "silent": true},
	"LockMode": {
		"ACCESS SHARE": true, "ROW SHARE": true, "ROW EXCLUSIVE": true,
		"SHARE UPDATE EXCLUSIVE": true, "SHARE": true, "SHARE ROW EXCLUSIVE": true,
		"EXCLUSIVE": true, "ACCESS EXCLUSIVE": true,
	},
	"Privilege": {
		"SELECT": true, "INSERT": true, "UPDATE": true, "DELETE": true,
		"TRUNCATE": true, "REFERENCES": true, "TRIGGER": true, "ALL PRIVILEGES": true,
	},
	"Isolation": {"": true, "READ COMMITTED": true, "REPEATABLE READ": true, "SERIALIZABLE": true},
	"PatternKind": {
		"LIKE": true, "NOT LIKE": true, "ILIKE": true, "NOT ILIKE": true,
		"SIMILAR TO": true, "NOT SIMILAR TO": true,
	},
	"CmpOp":        {"=": true, "<>": true, "<": true, "<=": true, ">": true, ">=": true},
	"ExtractField": {"YEAR": true, "MONTH": true, "DAY": true, "HOUR": true, "MINUTE": true, "SECOND": true, "DOW": true, "DOY": true, "WEEK": true, "QUARTER": true, "EPOCH": true},
	"JSONKind":     {"": true, " OBJECT": true, " ARRAY": true, " SCALAR": true},
	"XMLKind":      {"DOCUMENT": true, "CONTENT": true},
	"ReindexKind":  {"INDEX": true, "TABLE": true, "SCHEMA": true, "DATABASE": true},
	"JoinMethod": {
		"MERGE_JOIN_MATERIALIZE": true, "MERGE_JOIN_PLAIN": true,
		"NESTED_LOOP_MATERIALIZE": true, "NESTED_LOOP_MEMOIZE": true, "NESTED_LOOP_PLAIN": true,
		"HASH_JOIN": true,
	},
}

var zeroForbiddenTypes = map[string]bool{
	"ExplainOption": true, "Direction": true, "AdviceItem": true,
	"FrameBound": true, "OrderTerm": true, "PassArg": true,
	"JSONColumn": true, "XMLColumn": true, "XMLAttr": true,
	"CopyOption": true, "MaintOption": true, "RepackOption": true,
	"CheckpointOption": true, "JSONPath": true, "PathCond": true,
	"Delim": true, "Command": true,
}

var (
	reLSN     = regexp.MustCompile(`^[0-9A-Fa-f]{1,8}/[0-9A-Fa-f]{1,8}$`)
	reSafeLit = regexp.MustCompile(`^[\x20-\x7E]*$`)
)

func (c *checker) constLit(cl *ast.CompositeLit, stack []ast.Node) {
	t := c.exprType(cl)
	if t == nil {
		return
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil || n.Obj().Pkg().Path() != qlxPath {
		return
	}
	tname := n.Obj().Name()
	if tname == "Param" && len(cl.Elts) == 0 {
		c.report(cl, "V039", "uninitialized qlx.Param{} (use qlx.NewParam[T]())")
		return
	}
	if tname == "TxMode" {
		c.checkTxModeLit(cl)
		return
	}
	if len(cl.Elts) == 0 && zeroForbiddenTypes[tname] && c.isArgContext(stack) {
		c.report(cl, "V040", "zero value "+tname+"{} fails at render time")
	}
}

func (c *checker) isArgContext(stack []ast.Node) bool {
	if len(stack) < 2 {
		return false
	}
	for i := len(stack) - 2; i >= 0; i-- {
		switch p := stack[i].(type) {
		case *ast.CallExpr:
			return c.anyCallee(p) != nil
		case *ast.CompositeLit, *ast.KeyValueExpr, *ast.ParenExpr:
			continue
		default:
			return false
		}
	}
	return false
}

func (c *checker) checkTxModeLit(cl *ast.CompositeLit) {
	var deferrable, readOnly bool
	var defSet, roSet, isoSet bool
	var isoVal string
	for _, elt := range cl.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		k := keyName(kv.Key)
		switch k {
		case "Deferrable":
			if v, ok := c.constBool(kv.Value); ok {
				defSet, deferrable = true, v
			}
		case "ReadOnly":
			if v, ok := c.constBool(kv.Value); ok {
				roSet, readOnly = true, v
			}
		case "Isolation":
			c.checkEnumArg(kv.Value, "Isolation")
			if v, ok := c.constString(kv.Value); ok {
				isoSet, isoVal = true, v
			}
		}
	}
	if defSet && deferrable {
		if (isoSet && isoVal != "SERIALIZABLE") || !isoSet || (roSet && !readOnly) || !roSet {
			c.report(cl, "V013", "TxMode.Deferrable requires Isolation: qlx.Serializable and ReadOnly: true")
		}
	}
}

func (c *checker) constBool(e ast.Expr) (bool, bool) {
	tv, ok := c.pass.TypesInfo.Types[e]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.Bool {
		return false, false
	}
	return constant.BoolVal(tv.Value), true
}

func (c *checker) constFloat64(e ast.Expr) (float64, bool) {
	tv, ok := c.pass.TypesInfo.Types[e]
	if !ok || tv.Value == nil || (tv.Value.Kind() != constant.Float && tv.Value.Kind() != constant.Int) {
		return 0, false
	}
	v, _ := constant.Float64Val(tv.Value)
	return v, true
}

func (c *checker) checkEnumArg(e ast.Expr, enumType string) {
	allowed := validEnums[enumType]
	if allowed == nil {
		return
	}
	s, ok := c.constString(e)
	if !ok {
		return
	}
	if !allowed[s] {
		msg := strconv.Quote(s) + " is not a valid " + enumType
		var fixes []analysis.SuggestedFix
		if sug := closestEnumValue(s, allowed); sug != "" {
			msg += " (did you mean " + strconv.Quote(sug) + "?)"
			if bl, ok := ast.Unparen(e).(*ast.BasicLit); ok && !c.isGeneratedPos(bl.Pos()) {
				fixes = []analysis.SuggestedFix{{
					Message: "replace with " + strconv.Quote(sug),
					TextEdits: []analysis.TextEdit{{
						Pos:     bl.Pos(),
						End:     bl.End(),
						NewText: []byte(strconv.Quote(sug)),
					}},
				}}
			}
		}
		c.reportRich(e, "V040", msg, nil, fixes)
	}
}

func closestEnumValue(got string, allowed map[string]bool) string {
	candidates := make([]string, 0, len(allowed))
	for k := range allowed {
		if k != "" {
			candidates = append(candidates, k)
		}
	}
	sort.Strings(candidates)
	gl := strings.ToLower(got)
	best, bestDist := "", 4
	for _, cand := range candidates {
		d := editDistance(gl, strings.ToLower(cand))
		if d < bestDist {
			best, bestDist = cand, d
		}
	}
	if bestDist <= 3 && bestDist < len(best) {
		return best
	}
	return ""
}

func editDistance(a, b string) int {
	if a == b {
		return 0
	}
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	curr := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		curr[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	return prev[len(rb)]
}

func (c *checker) isEnumConversion(e ast.Expr) bool {
	ce, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(ce.Args) != 1 {
		return false
	}
	id := identOf(ce.Fun)
	if id == nil {
		return false
	}
	tn, ok := c.pass.TypesInfo.Uses[id].(*types.TypeName)
	return ok && tn.Pkg() != nil && tn.Pkg().Path() == qlxPath && validEnums[tn.Name()] != nil
}

func (c *checker) constCall(call *ast.CallExpr) {
	if c.isEnumConversion(call) {
		id := identOf(call.Fun)
		tn := c.pass.TypesInfo.Uses[id].(*types.TypeName)
		c.checkEnumArg(call.Args[0], tn.Name())
		return
	}
	fn := c.callee(call)
	if fn == nil {
		return
	}
	c.checkJoinMethodCall(call)
	sig, _ := fn.Type().(*types.Signature)
	if sig == nil {
		return
	}
	name := fn.Name()

	// Check enum parameters across all qlx calls using the Go parameter types
	// when not already a direct qlx enum type conversion (checked above).
	if params := sig.Params(); params != nil && !spread(call) {
		for i, a := range call.Args {
			if c.isEnumConversion(a) {
				continue
			}
			pIdx := i
			if sig.Variadic() && i >= params.Len()-1 {
				pIdx = params.Len() - 1
			}
			if pIdx < 0 || pIdx >= params.Len() {
				break
			}
			pt := params.At(pIdx).Type()
			if sig.Variadic() && pIdx == params.Len()-1 {
				if sl, ok := pt.(*types.Slice); ok {
					pt = sl.Elem()
				}
			}
			if n, ok := types.Unalias(pt).(*types.Named); ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == qlxPath {
				if validEnums[n.Obj().Name()] != nil {
					c.checkEnumArg(a, n.Obj().Name())
				}
			}
		}
	}

	if sig.Recv() == nil {
		switch name {
		case "Preceding", "Following", "VacParallel":
			if len(call.Args) == 1 {
				if v, ok := c.constInt64(call.Args[0]); ok && v < 0 {
					c.report(call.Args[0], "V040", name+" argument must be non-negative")
				}
			}
		case "WithRejectLimit", "Ntile":
			if len(call.Args) == 1 {
				if v, ok := c.constInt64(call.Args[0]); ok && v <= 0 {
					c.report(call.Args[0], "V040", name+" argument must be positive")
				}
			}
		case "NthValue", "NthValueN":
			if len(call.Args) == 2 {
				if v, ok := c.constInt64(call.Args[1]); ok && v <= 0 {
					c.report(call.Args[1], "V040", name+" position must be positive")
				}
			}
		case "Bernoulli", "System":
			if len(call.Args) == 1 {
				if v, ok := c.constFloat64(call.Args[0]); ok && (math.IsNaN(v) || v < 0 || v > 100) {
					c.report(call.Args[0], "V040", name+" percentage must be in [0, 100]")
				}
			}
		case "CurrentTimeP", "LocalTimeP", "CurrentTimestampP", "LocalTimestampP":
			if len(call.Args) == 1 {
				if v, ok := c.constInt64(call.Args[0]); ok && (v < 0 || v > 6) {
					c.report(call.Args[0], "V040", name+" precision must be between 0 and 6")
				}
			}
		case "WaitForLSN":
			if len(call.Args) >= 1 {
				if s, ok := c.constString(call.Args[0]); ok && !reLSN.MatchString(s) {
					c.report(call.Args[0], "V040", strconv.Quote(s)+" is not a valid PostgreSQL LSN (expected XXXXXXXX/XXXXXXXX)")
				}
			}
			if len(call.Args) >= 2 {
				if v, ok := c.constInt64(call.Args[1]); ok && v < 0 {
					c.report(call.Args[1], "V040", "WaitForLSN timeout must be non-negative")
				}
			}
		case "WithNull":
			if len(call.Args) == 1 {
				if s, ok := c.constString(call.Args[0]); ok && (!reSafeLit.MatchString(s) || strings.ContainsAny(s, `'\`)) {
					c.report(call.Args[0], "V040", "WithNull string "+strconv.Quote(s)+" must be printable ASCII without quote or backslash")
				}
			}
		case "Tagged":
			if len(call.Args) >= 1 {
				if s, ok := c.constString(call.Args[0]); ok && !validQlxQueryName(s) {
					c.report(call.Args[0], "V040", strconv.Quote(s)+" is not a valid Tagged name (letters, digits, . _ : / -, <= 64 chars, no --)")
				}
			}
			if len(call.Args) >= 2 && isUntypedNil(call.Args[1]) {
				c.report(call.Args[1], "V040", "Tagged statement must not be nil")
			}
		case "NewWindow", "NewCTE", "Recursive", "RecursiveDistinct":
			if len(call.Args) >= 1 {
				if s, ok := c.constString(call.Args[0]); ok && s == "" {
					c.report(call.Args[0], "V040", name+" requires a non-empty name")
				}
			}
			if name == "NewCTE" && len(call.Args) >= 2 && isUntypedNil(call.Args[1]) {
				c.report(call.Args[1], "V040", "NewCTE body must not be nil")
			}
		case "Explain", "Render", "SQL", "Resolve", "JSONArrayFrom", "CopyQueryOut":
			idx := 0
			if name == "Render" || name == "SQL" || name == "Resolve" {
				idx = 1
			}
			if len(call.Args) > idx && isUntypedNil(call.Args[idx]) {
				c.report(call.Args[idx], "V040", name+" statement argument must not be nil")
			}
		case "Prepare":
			if len(call.Args) >= 2 && isUntypedNil(call.Args[1]) {
				c.report(call.Args[1], "V040", "Prepare statement argument must not be nil")
			}
		case "Union", "UnionAll", "Intersect", "IntersectAll", "Except", "ExceptAll":
			for i := 0; i < 2 && i < len(call.Args); i++ {
				if isUntypedNil(call.Args[i]) {
					c.report(call.Args[i], "V040", name+" query operand must not be nil")
				}
			}
		case "KeyAsc", "KeyDesc":
			if len(call.Args) == 1 {
				if isUntypedNil(call.Args[0]) {
					c.report(call.Args[0], "V040", name+" operand must not be nil")
				} else if tv, ok := c.pass.TypesInfo.Types[call.Args[0]]; ok {
					if v := valueType(tv.Type); v != nil && isQPageNullableType(v) {
						c.report(call, "V040", name+" key column is nullable ("+types.TypeString(v, nil)+"); a keyset key must be NOT NULL")
					}
				}
			}
		}
		return
	}

	rn := recvName(fn)
	switch {
	case (rn == "SelectQuery" || rn == "SetQuery") && (name == "Limit" || name == "Offset" || name == "FetchFirst"):
		if len(call.Args) == 1 {
			if v, ok := c.constInt64(call.Args[0]); ok && v < 0 {
				c.report(call.Args[0], "V040", name+" count must be non-negative")
			}
		}
	case rn == "AdviceTarget" && name == "Occurrence":
		if len(call.Args) == 1 {
			if v, ok := c.constInt64(call.Args[0]); ok && v <= 0 {
				c.report(call.Args[0], "V040", "Occurrence must be >= 1")
			}
		}
	case rn == "Cache" && name == "Render":
		// Args: Cache.Render(d, key, build)
		keyIdx := 1
		if len(call.Args) > keyIdx {
			if kt := c.exprType(call.Args[keyIdx]); kt != nil && !hasTypeParam(kt) && !types.Comparable(kt) {
				c.report(call.Args[keyIdx], "V040", rn+".Render key type "+types.TypeString(kt, nil)+" is not comparable (ErrShape at runtime)")
			}
		}
	case rn == "KeyCol" && name == "After":
		if len(call.Args) == 1 && c.isNoneCall(call.Args[0]) {
			c.report(call.Args[0], "V040", "KeyCol.After(qt.None) renders `col > NULL` which is never true")
		}
	}
}

func (c *checker) isNoneCall(e ast.Expr) bool {
	ce, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	fn := c.anyCallee(ce)
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == qlxPath+"/qt" && fn.Name() == "None"
}

func validQlxQueryName(n string) bool {
	if n == "" || len(n) > 64 {
		return false
	}
	for _, r := range n {
		if !(r == '.' || r == '_' || r == ':' || r == '/' || r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return !strings.Contains(n, "--")
}

func isParamType(t types.Type) bool {
	return isNamed(t, "Param")
}

func isUntypedNil(e ast.Expr) bool {
	if id, ok := ast.Unparen(e).(*ast.Ident); ok && id.Name == "nil" {
		return true
	}
	return false
}

func isTypedNilExpr(tv types.TypeAndValue) bool {
	return tv.IsNil()
}
