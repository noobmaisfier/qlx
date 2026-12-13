package sql2go

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

var cmpMethod = map[string]string{"=": "Eq", "<>": "Ne", "!=": "Ne", "<": "Lt", "<=": "Lte", ">": "Gt", ">=": "Gte"}
var flipOp = map[string]string{"Eq": "Eq", "Ne": "Ne", "Lt": "Gt", "Gt": "Lt", "Lte": "Gte", "Gte": "Lte"}
var arithMethod = map[string]string{"+": "Add", "-": "Sub", "*": "Mul", "/": "Div", "%": "Mod"}

func ordered(fam string) bool {
	return fam == "num" || fam == "text" || fam == "time" || fam == "date"
}

func (c *conv) expr(n any) (val, error) {
	k, f := kindOf(n)
	switch k {
	case "ColumnRef":
		fs := names(list(f, "fields"))
		for _, x := range fs {
			if x == "*" {
				return val{}, c.unsupported(f, "* in an expression", "")
			}
		}
		return c.resolve(c.sc, fs, f)
	case "A_Const":
		l, err := c.constant(f)
		if err != nil {
			return val{}, err
		}
		return val{lit: l}, nil
	case "A_Expr":
		return c.aExpr(f)
	case "BoolExpr":
		return c.boolExpr(f)
	case "NullTest":
		arg, err := c.expr(f["arg"])
		if err != nil {
			return val{}, err
		}
		if arg.lit != nil {
			return val{}, c.unsupported(f, "NULL test of a literal", "")
		}
		if arg.aggOrPred() {
			// AggExpr has no IsNull/IsNotNull and a Pred is not a value:
			// both would emit a call that does not compile.
			return val{}, c.unsupported(f, "NULL test of an aggregate or predicate", "")
		}
		m := "IsNull"
		if str(f, "nulltesttype") == "IS_NOT_NULL" {
			m = "IsNotNull"
		}
		return val{code: arg.code + "." + m + "()", pred: true}, nil
	case "BooleanTest":
		arg, err := c.expr(f["arg"])
		if err != nil {
			return val{}, err
		}
		// IS TRUE has its own path here (never asPred): it is never NULL,
		// so .IsTrue() keeps its meaning under NOT. A bare Expr (EXCLUDED
		// bool) has no IsTrue method, so it stays refused.
		if str(f, "booltesttype") == "IS_TRUE" && arg.bare {
			return val{}, c.unsupported(f, "IS TRUE on a bare expression ("+arg.code+")", "Expr[T] has no IsTrue method")
		}
		if str(f, "booltesttype") == "IS_TRUE" && arg.fam == "bool" && arg.col != nil && !arg.col.Nullable {
			return val{code: arg.code + ".IsTrue()", pred: true}, nil
		}
		return val{}, c.unsupported(f, "boolean test "+str(f, "booltesttype"), "only IS TRUE on a NOT NULL boolean column")
	case "FuncCall":
		return c.funcCall(f)
	case "CoalesceExpr":
		return c.coalesce(f)
	case "SubLink":
		if str(f, "subLinkType") != "EXISTS_SUBLINK" {
			return val{}, c.unsupported(f, "subquery expression "+str(f, "subLinkType"), "only EXISTS is converted; use qlx.Exists / InSelect by hand")
		}
		sk, sf := kindOf(f["subselect"])
		if sk != "SelectStmt" {
			return val{}, c.unsupported(f, "subquery", "")
		}
		code, err := c.existsBody(sf)
		if err != nil {
			return val{}, err
		}
		return val{code: c.o.Q + ".Exists(" + code + ")", pred: true}, nil
	case "SQLValueFunction":
		if str(f, "op") == "SVFOP_CURRENT_TIMESTAMP" {
			return c.nowVal(), nil
		}
		return val{}, c.unsupported(f, "SQL value function "+str(f, "op"), "")
	case "ParamRef":
		return val{}, c.unsupported(f, "parameter $n", "declare it with qlx.NewParam[T]() and use the X variants")
	case "TypeCast":
		return c.castExpr(f)
	case "CaseExpr":
		return c.caseExpr(f)
	case "A_Indirection":
		return c.indirectionRead(f)
	}
	return val{}, c.unsupported(f, "expression "+k, "")
}

func (c *conv) nested(sf map[string]any) (string, error) {
	outer, aliases, items := c.sc, c.aliases, c.items
	c.sc = &scope{parent: outer}
	defer func() { c.sc, c.aliases, c.items = outer, aliases, items }()
	return c.selectStmt(sf)
}

func (c *conv) nowVal() val {
	for _, t := range c.names {
		for _, col := range t.Columns {
			if col.GoType == "qt.Timestamptz" || col.GoType == "qt.Null[qt.Timestamptz]" {
				return val{code: c.o.Q + ".NowTZ()", goT: "qt.Timestamptz", fam: "time"}
			}
		}
	}
	return val{code: c.o.Q + ".Now()", goT: "time.Time", fam: "time"}
}

// existsBody converts the SELECT inside EXISTS. Its select list is irrelevant
// to the result (EXISTS (SELECT 1 ...) is the usual spelling), but QLX
// still needs a selectable item, so a literal is replaced by the first column
// of the first table.
func (c *conv) existsBody(sf map[string]any) (string, error) {
	c.exists = true
	return c.nested(sf)
}

func (c *conv) asPred(v val, at map[string]any) (string, error) {
	if v.aggPred {
		// An AggPred is a HavingCond, not a Pred: only a top-level
		// HAVING term accepts it (boolExpr, WHERE, ON all take Pred).
		if c.having {
			return v.code, nil
		}
		return "", c.unsupported(at, "aggregate comparison used as a condition", "AggPred is accepted by HAVING only")
	}
	if v.pred {
		return v.code, nil
	}
	if v.fam == "bool" && (v.col != nil || v.bare) {
		// A bare Expr[bool] (a subscript read such as flags[1], a CASE or
		// a COALESCE result) has Eq like any column: only the family
		// methods are missing on it. Eq(true), never IsTrue(): under NOT, a NULL from an outer join
		// must stay NULL (col = true is UNKNOWN, NOT UNKNOWN is
		// UNKNOWN), whereas IS TRUE turns NULL into false before the
		// negation and flips the meaning. .IsTrue() is reserved for an
		// explicit IS TRUE (BooleanTest above, its own path).
		// litCode wraps the literal in qt.Some[...] for a nullable
		// column, exactly as a comparison with TRUE would be written.
		code, err := c.litCode(&litv{kind: "bool", text: "true"}, v.goT, at)
		if err != nil {
			return "", err
		}
		return v.code + ".Eq(" + code + ")", nil
	}
	return "", c.unsupported(at, "expression used as a condition", "it is not a boolean column or comparison")
}

// predListCtx converts a condition list with an explicit HAVING context:
// aggPred operands are accepted only when having is true.
func (c *conv) predListCtx(n any, having bool) ([]string, error) {
	outer := c.having
	c.having = having
	defer func() { c.having = outer }()
	return c.predList(n)
}

// predList flattens a top-level AND into separate Where/Having arguments.
// A successful result is never empty: degenerate trees (an AND with no
// arguments) are Unsupported instead of an empty Where() or a ps[0] panic
// at the call sites.
func (c *conv) predList(n any) ([]string, error) {
	k, f := kindOf(n)
	if k == "BoolExpr" && str(f, "boolop") == "AND_EXPR" {
		args := list(f, "args")
		if len(args) == 0 {
			return nil, c.unsupported(f, "AND with no operands", "")
		}
		var out []string
		for _, a := range args {
			p, err := c.predList(a)
			if err != nil {
				return nil, err
			}
			out = append(out, p...)
		}
		return out, nil
	}
	v, err := c.expr(n)
	if err != nil {
		return nil, err
	}
	p, err := c.asPred(v, f)
	if err != nil {
		return nil, err
	}
	return []string{p}, nil
}

func (c *conv) boolExpr(f map[string]any) (val, error) {
	args := list(f, "args")
	if len(args) == 0 {
		// Degenerate tree: NOT would index ps[0], AND/OR would emit
		// q.And()/q.Or() with no operands.
		return val{}, c.unsupported(f, "boolean operator "+str(f, "boolop")+" with no operands", "")
	}
	if str(f, "boolop") == "NOT_EXPR" && len(args) != 1 {
		return val{}, c.unsupported(f, "NOT with "+fmt.Sprint(len(args))+" operands", "")
	}
	var ps []string
	for _, a := range args {
		v, err := c.expr(a)
		if err != nil {
			return val{}, err
		}
		if v.aggPred {
			// q.And/q.Or/q.Not take Pred; an AggPred cannot be
			// combined inside a boolean operator, only listed as
			// separate HAVING terms (predList flattens those).
			return val{}, c.unsupported(f, "aggregate predicate inside "+str(f, "boolop"), "list aggregate comparisons as separate HAVING terms")
		}
		_, af := kindOf(a)
		p, err := c.asPred(v, af)
		if err != nil {
			return val{}, err
		}
		ps = append(ps, p)
	}
	q := c.o.Q
	switch str(f, "boolop") {
	case "AND_EXPR":
		return val{code: q + ".And(" + strings.Join(ps, ", ") + ")", pred: true}, nil
	case "OR_EXPR":
		return val{code: q + ".Or(" + strings.Join(ps, ", ") + ")", pred: true}, nil
	case "NOT_EXPR":
		return val{code: q + ".Not(" + ps[0] + ")", pred: true}, nil
	}
	return val{}, c.unsupported(f, "boolean operator "+str(f, "boolop"), "")
}

func (c *conv) aExpr(f map[string]any) (val, error) {
	op := ""
	if ns := names(list(f, "name")); len(ns) > 0 {
		// OPERATOR(other.=) names another schema's operator: the
		// qualifier must not be silently dropped. pg_catalog is the
		// only qualifier whose operators are the built-ins emitted here.
		if len(ns) > 1 && strings.Join(ns[:len(ns)-1], ".") != "pg_catalog" {
			return val{}, c.unsupported(f, "qualified operator "+strings.Join(ns, "."), "only pg_catalog operators are converted")
		}
		op = ns[len(ns)-1]
	}
	q := c.o.Q
	switch str(f, "kind") {
	case "AEXPR_OP":
		if f["lexpr"] == nil {
			return c.unary(op, f)
		}
		l, err := c.expr(f["lexpr"])
		if err != nil {
			return val{}, err
		}
		r, err := c.expr(f["rexpr"])
		if err != nil {
			return val{}, err
		}
		if m, ok := cmpMethod[op]; ok {
			return c.compare(m, l, r, f)
		}
		if op == "||" {
			return c.concat(l, r, f)
		}
		if m, ok := arithMethod[op]; ok {
			return c.arith(m, op, l, r, f)
		}
		return val{}, c.unsupported(f, "operator "+op, "use qlx.BinaryOp / the pgcat operator wrappers")
	case "AEXPR_IN":
		l, err := c.expr(f["lexpr"])
		if err != nil {
			return val{}, err
		}
		if l.aggOrPred() {
			// AggExpr has no In method (and is not an Operand).
			return val{}, c.unsupported(f, "IN on an aggregate or predicate", "")
		}
		if l.col == nil && !l.bare {
			// A bare Expr[T] (a subscript read, COALESCE/CAST/CASE
			// result, EXCLUDED) has In: it is defined on Expr[T].
			return val{}, c.unsupported(f, "IN on a computed expression", "")
		}
		var vs []string
		for _, it := range items(f["rexpr"]) {
			v, err := c.expr(it)
			if err != nil {
				return val{}, err
			}
			if v.lit == nil {
				return val{}, c.unsupported(f, "IN with non-literal elements", "")
			}
			code, err := c.litCodeFam(v.lit, l.goT, l.fam, f)
			if err != nil {
				return val{}, err
			}
			vs = append(vs, code)
		}
		code := l.code + ".In(" + strings.Join(vs, ", ") + ")"
		if op == "<>" {
			code = q + ".Not(" + code + ")"
		}
		return val{code: code, pred: true}, nil
	case "AEXPR_LIKE", "AEXPR_ILIKE":
		l, err := c.expr(f["lexpr"])
		if err != nil {
			return val{}, err
		}
		r, err := c.expr(f["rexpr"])
		if err != nil {
			return val{}, err
		}
		if l.bareAggOrPred() {
			// Like/ILike live on TextExpr only: neither a bare Expr
			// (EXCLUDED, COALESCE) nor an AggExpr has them.
			return val{}, c.unsupported(f, "LIKE on a bare or aggregate expression", "")
		}
		if l.fam != "text" || r.lit == nil || r.lit.kind != "str" {
			return val{}, c.unsupported(f, "LIKE needs a text column and a string literal", "")
		}
		m := "Like"
		if str(f, "kind") == "AEXPR_ILIKE" {
			m = "ILike"
		}
		code := fmt.Sprintf("%s.%s(%q)", l.code, m, r.lit.text)
		if strings.HasPrefix(op, "!") {
			code = q + ".Not(" + code + ")"
		}
		return val{code: code, pred: true}, nil
	case "AEXPR_BETWEEN", "AEXPR_NOT_BETWEEN":
		l, err := c.expr(f["lexpr"])
		if err != nil {
			return val{}, err
		}
		if l.bareAggOrPred() {
			// Between (and the Gte/Lte pair used for text) live on the
			// family wrappers only.
			return val{}, c.unsupported(f, "BETWEEN on a bare or aggregate expression", "")
		}
		it := items(f["rexpr"])
		if len(it) != 2 || !ordered(l.fam) {
			return val{}, c.unsupported(f, "BETWEEN", "needs a numeric, text or time column and two literals")
		}
		var b [2]string
		for i := range b {
			v, err := c.expr(it[i])
			if err != nil {
				return val{}, err
			}
			if v.lit == nil {
				return val{}, c.unsupported(f, "BETWEEN with non-literal bounds", "")
			}
			if b[i], err = c.litCodeFam(v.lit, l.goT, l.fam, f); err != nil {
				return val{}, err
			}
		}
		var code string
		if l.fam == "text" {
			code = fmt.Sprintf("%s.And(%s.Gte(%s), %s.Lte(%s))", q, l.code, b[0], l.code, b[1])
		} else {
			code = fmt.Sprintf("%s.Between(%s, %s)", l.code, b[0], b[1])
		}
		if str(f, "kind") == "AEXPR_NOT_BETWEEN" {
			code = q + ".Not(" + code + ")"
		}
		return val{code: code, pred: true}, nil
	}
	return val{}, c.unsupported(f, "operator form "+str(f, "kind"), "")
}

func (c *conv) unary(op string, f map[string]any) (val, error) {
	r, err := c.expr(f["rexpr"])
	if err != nil {
		return val{}, err
	}
	if op != "-" {
		return val{}, c.unsupported(f, "prefix operator "+op, "")
	}
	if r.lit != nil && (r.lit.kind == "int" || r.lit.kind == "float") {
		// Flip the sign instead of prefixing: -(-5) is 5, and "--5"
		// would be a comment in SQL (and invalid Go here).
		text := r.lit.text
		if strings.HasPrefix(text, "-") {
			text = text[1:]
		} else {
			text = "-" + text
		}
		return val{lit: &litv{kind: r.lit.kind, text: text}}, nil
	}
	if r.bareAggOrPred() {
		// Neg lives on NumExpr only.
		return val{}, c.unsupported(f, "unary minus on a bare or aggregate expression", "")
	}
	if r.fam == "num" {
		r.code += ".Neg()"
		return r, nil
	}
	return val{}, c.unsupported(f, "unary minus", "")
}

func (c *conv) compare(m string, l, r val, at map[string]any) (val, error) {
	if l.lit != nil && r.lit != nil {
		return val{}, c.unsupported(at, "comparison of two literals", "")
	}
	if l.lit != nil {
		l, r, m = r, l, flipOp[m]
	}
	if l.lit == nil && l.code == "" {
		return val{}, c.unsupported(at, "comparison operand", "")
	}
	if l.pred {
		return val{}, c.unsupported(at, "comparison on a predicate", "")
	}
	if r.lit != nil {
		if r.lit.kind == "null" {
			return val{}, c.unsupported(at, "comparison with NULL", "it is never true; use IS NULL / IS NOT NULL")
		}
		if m != "Eq" && m != "Ne" && !ordered(l.fam) {
			return val{}, c.unsupported(at, "ordering comparison on a column of type "+l.goT, "")
		}
		if l.bare && m != "Eq" && m != "Ne" {
			// A bare Expr[T] (EXCLUDED(...), COALESCE(...)) has Eq/Ne
			// but no Gt/Gte/Lt/Lte: excluded.balance > 100 cannot be
			// spelled on it.
			return val{}, c.unsupported(at, "ordering comparison on a bare expression ("+l.code+")", "Expr[T] has no "+m+" method; only Eq/Ne compile on it")
		}
		code, err := c.litCodeFam(r.lit, l.goT, l.fam, at)
		if err != nil {
			return val{}, err
		}
		if l.agg {
			// The one AggExpr chaining that compiles: AggExpr has the
			// literal Eq..Lte, returning an AggPred. asPred accepts
			// it only as a top-level HAVING term.
			return val{code: l.code + "." + m + "(" + code + ")", pred: true, aggPred: true}, nil
		}
		return val{code: l.code + "." + m + "(" + code + ")", pred: true}, nil
	}
	if r.aggOrPred() {
		// The X forms take an Operand[T]: an AggExpr is deliberately
		// not one, and a Pred is not a value.
		return val{}, c.unsupported(at, "column-to-column comparison with an aggregate or predicate operand", "")
	}
	if l.agg {
		// AggExpr has no EqX/NeX/GtX/... methods.
		return val{}, c.unsupported(at, "column-to-column comparison on an aggregate", "AggExpr supports only literal Eq..Lte comparisons (HAVING)")
	}
	if l.bare && m != "Eq" && m != "Ne" {
		return val{}, c.unsupported(at, "ordering comparison on a bare expression ("+l.code+")", "Expr[T] has no "+m+"X method; only EqX/NeX compile on it")
	}
	if l.goT != "" && r.goT != "" && l.goT != r.goT {
		return val{}, c.unsupported(at, "mismatched column types "+l.goT+" and "+r.goT, "")
	}
	switch m {
	case "Eq", "Ne":
		return val{code: l.code + "." + m + "X(" + r.code + ")", pred: true}, nil
	case "Gt", "Lt":
		if l.fam == "num" || l.fam == "time" || l.fam == "date" {
			return val{code: l.code + "." + m + "X(" + r.code + ")", pred: true}, nil
		}
	case "Gte", "Lte":
		// a >= b is NOT (a < b) in three-valued logic as well, except for
		// TimeExpr/DateExpr which also provide GteX/LteX directly.
		if l.fam == "time" || l.fam == "date" {
			return val{code: l.code + "." + m + "X(" + r.code + ")", pred: true}, nil
		}
		if l.fam == "num" {
			opp := map[string]string{"Gte": "Lt", "Lte": "Gt"}[m]
			return val{code: c.o.Q + ".Not(" + l.code + "." + opp + "X(" + r.code + "))", pred: true}, nil
		}
	}
	return val{}, c.unsupported(at, "column-to-column ordering on a non-numeric column", "use qlx.BinaryOp")
}

func (c *conv) arith(m, op string, l, r val, at map[string]any) (val, error) {
	if l.lit != nil && r.lit == nil && (op == "+" || op == "*") {
		l, r = r, l
	}
	if l.lit != nil || l.fam != "num" {
		return val{}, c.unsupported(at, "arithmetic needs a numeric column on the left", "")
	}
	if l.bareAggOrPred() {
		// Add/Sub/... live on NumExpr only: count(*)+1 and
		// excluded.balance+1 emit calls that do not compile.
		return val{}, c.unsupported(at, "arithmetic on a bare or aggregate expression ("+l.code+")", "AggExpr and Expr[T] have no "+m+" method")
	}
	out := val{goT: l.goT, fam: "num"}
	if r.lit != nil {
		code, err := c.litCodeFam(r.lit, l.goT, l.fam, at)
		if err != nil {
			return val{}, err
		}
		out.code = l.code + "." + m + "(" + code + ")"
		return out, nil
	}
	if r.aggOrPred() {
		// AddX/SubX take an Operand[T]; an AggExpr is not one.
		return val{}, c.unsupported(at, "arithmetic with an aggregate or predicate operand", "")
	}
	if op != "+" && op != "-" {
		return val{}, c.unsupported(at, "column "+op+" column", "only + and - have typed column-to-column forms; use qlx.BinaryOp")
	}
	if l.goT != "" && r.goT != "" && l.goT != r.goT {
		// AddX/SubX take Operand[l.goT] exactly: different integer
		// widths or a nullable operand would not compile.
		return val{}, c.unsupported(at, "arithmetic on mismatched column types "+l.goT+" and "+r.goT, "")
	}
	out.code = l.code + "." + m + "X(" + r.code + ")"
	return out, nil
}

func (c *conv) concat(l, r val, at map[string]any) (val, error) {
	if l.fam != "text" || l.lit != nil {
		return val{}, c.unsupported(at, "|| needs a text column on the left", "")
	}
	if l.bareAggOrPred() {
		// Concat/ConcatX live on TextExpr only.
		return val{}, c.unsupported(at, "|| on a bare or aggregate expression ("+l.code+")", "")
	}
	out := val{goT: l.goT, fam: "text"}
	if r.lit != nil && r.lit.kind == "str" {
		out.code = fmt.Sprintf("%s.Concat(%q)", l.code, r.lit.text)
	} else if r.lit == nil && !r.agg && !r.pred && r.fam == "text" && r.goT == l.goT {
		// ConcatX takes Operand[l.goT] exactly: a nullable or
		// differently typed text operand would not compile.
		out.code = l.code + ".ConcatX(" + r.code + ")"
	} else {
		return val{}, c.unsupported(at, "|| operand", "")
	}
	return out, nil
}

func (c *conv) coalesce(f map[string]any) (val, error) {
	args := list(f, "args")
	if len(args) != 2 {
		return val{}, c.unsupported(f, "COALESCE with "+fmt.Sprint(len(args))+" arguments", "only two are converted")
	}
	a, err := c.expr(args[0])
	if err != nil {
		return val{}, err
	}
	b, err := c.expr(args[1])
	if err != nil {
		return val{}, err
	}
	in, nullable := inner(a.goT)
	if !nullable || a.aggOrPred() || (a.col == nil && !a.bare) {
		// A bare nullable Expr[qt.Null[T]] (a subscript read such as
		// tags[1], a CAST/CASE result, an EXCLUDED column) is an
		// Operand[qt.Null[T]] like a nullable column is, so Coalesce
		// compiles on it; an aggregate is not an Operand at all.
		return val{}, c.unsupported(f, "COALESCE of a non-nullable or computed value", "")
	}
	q := c.o.Q
	// Every Coalesce form returns a bare Expr[T]: Eq/Ne/... compile on
	// the result, the family methods (Lower, Gt, Add, ...) do not.
	out := val{goT: in, fam: a.fam, bare: true}
	switch {
	case b.lit != nil:
		// litCode confronts the literal with `in` (inner of a.goT).
		code, err := c.litCodeFam(b.lit, in, a.fam, f)
		if err != nil {
			return val{}, err
		}
		out.code = fmt.Sprintf("%s.Coalesce(%s, %s)", q, a.code, code)
	case b.col != nil || b.bare:
		// A column or a bare result (subscript read, CAST/CASE/COALESCE)
		// as fallback: nullable by its Go type goes through
		// CoalesceOp[T](a, b Operand[qt.Null[T]]) with exact type
		// equality, otherwise CoalesceOpDefault[T] wants b's type to be
		// exactly inner(a.goT).
		if _, bNullable := inner(b.goT); bNullable {
			if b.goT != a.goT {
				return val{}, c.unsupported(f, "COALESCE of mismatched types "+a.goT+" and "+b.goT, "")
			}
			out.code = fmt.Sprintf("%s.CoalesceOp(%s, %s)", q, a.code, b.code)
			out.goT = a.goT
		} else {
			if b.goT != in {
				return val{}, c.unsupported(f, "COALESCE of mismatched types "+a.goT+" and "+b.goT, "")
			}
			out.code = fmt.Sprintf("%s.CoalesceOpDefault(%s, %s)", q, a.code, b.code)
		}
	default:
		return val{}, c.unsupported(f, "COALESCE fallback", "")
	}
	return out, nil
}

// pgCastTypes maps a pg_catalog type name to its qlx PgType symbol and the
// Go type a Cast/CastN produces. User-defined types (enums, domains,
// composites) have no symbol the converter can name from the schema alone,
// so casts to them stay refused, as do casts with type modifiers (a
// varchar(10) length or numeric precision is semantics CAST AS text drops).
var pgCastTypes = map[string]struct{ sym, goT, fam string }{
	"int2":        {"PgInt2", "int16", "num"},
	"int4":        {"PgInt4", "int32", "num"},
	"int8":        {"PgInt8", "int64", "num"},
	"float4":      {"PgFloat4", "float32", "num"},
	"float8":      {"PgFloat8", "float64", "num"},
	"numeric":     {"PgNumeric", "qt.Numeric", "num"},
	"text":        {"PgText", "string", "text"},
	"bool":        {"PgBool", "bool", "bool"},
	"bytea":       {"PgBytea", "[]byte", ""},
	"uuid":        {"PgUUID", "uuid.UUID", ""},
	"timestamptz": {"PgTimestamptz", "time.Time", "time"},
	"timestamp":   {"PgTimestamp", "qt.LocalTime", "time"},
	"date":        {"PgDate", "qt.Date", "date"},
	"interval":    {"PgInterval", "qt.Interval", "time"},
	"json":        {"PgJSON", "qt.RawJSON", ""},
	"jsonb":       {"PgJSONB", "qt.RawJSON", ""},
	"inet":        {"PgInet", "netip.Addr", ""},
	"xml":         {"PgXML", "qt.XML", ""},
}

// castExpr converts CAST(x AS type) to q.Cast / q.CastN. The result is a
// bare Expr (like Coalesce): no family methods chain on it.
func (c *conv) castExpr(f map[string]any) (val, error) {
	// TypeName is an embedded struct: the real parser emits it flat
	// ({"names": [...], ...}), like RangeVar — embedded() accepts both.
	tf, _ := embedded(f["typeName"], "TypeName")
	if len(list(tf, "typmods")) > 0 {
		return val{}, c.unsupported(f, "CAST with type modifiers", "the length or precision is part of the cast's meaning; write it by hand")
	}
	tn := names(list(tf, "names"))
	if len(tn) == 2 && tn[0] == "pg_catalog" {
		tn = tn[1:]
	}
	if len(tn) != 1 {
		return val{}, c.unsupported(f, "CAST to "+strings.Join(tn, "."), "only pg_catalog scalar types are converted")
	}
	spec, ok := pgCastTypes[tn[0]]
	if !ok {
		return val{}, c.unsupported(f, "CAST to "+tn[0], "no qlx PgType symbol is known for it here; write the cast by hand")
	}
	v, err := c.expr(f["arg"])
	if err != nil {
		return val{}, err
	}
	operand := v.code
	if v.lit != nil {
		if v.lit.kind == "null" {
			return val{}, c.unsupported(f, "CAST operand", "a NULL literal has no type to cast from; write the typed value by hand")
		}
		// A non-NULL literal is a typed operand via q.Val: Val(5) is an
		// Expr[int] Cast accepts, where the bare literal is not an
		// Operand at all. litCode confronts the literal with the cast
		// target (range and kind checks), except that a numeric literal
		// for PgNumeric needs no qt.ParseNumeric construction — Val
		// binds it and the CAST converts it server-side.
		if spec.goT == "qt.Numeric" && (v.lit.kind == "int" || v.lit.kind == "float") {
			// Keep the literal's exact decimal text: Val(0.1) would bind
			// a float64 and the CAST would convert that approximation,
			// losing both digits and scale. qt.Numeric binds as numeric.
			c.useQt()
			operand = c.o.Q + ".Val(qt.Numeric(" + strconv.Quote(v.lit.text) + "))"
		} else {
			litCode, err := c.litCode(v.lit, spec.goT, f)
			if err != nil {
				return val{}, err
			}
			operand = c.o.Q + ".Val(" + litCode + ")"
		}
	} else if v.aggOrPred() || v.goT == "" {
		return val{}, c.unsupported(f, "CAST operand", "only a typed column or expression is converted")
	}
	sym := c.o.Q + "." + spec.sym
	goT := spec.goT
	for range list(tf, "arrayBounds") {
		sym = c.o.Q + ".ArrayOf(" + sym + ")"
		goT = "[]" + goT
	}
	fn, resT := "Cast", goT
	if v.lit == nil && strings.HasPrefix(v.goT, "qt.Null[") {
		fn, resT = "CastN", "qt.Null["+goT+"]"
	}
	fam := spec.fam
	if len(list(tf, "arrayBounds")) > 0 {
		fam = ""
	}
	return val{code: fmt.Sprintf("%s.%s(%s, %s)", c.o.Q, fn, operand, sym), goT: resT, fam: fam, bare: true}, nil
}

// caseExpr converts a searched CASE (CASE WHEN ... THEN ... [ELSE ...] END)
// to q.Case[T](). The simple form (CASE x WHEN ...) is refused: rewriting
// it to searched CASE would re-evaluate x per branch. Branch types must
// match exactly (like COALESCE); literal branches are coded against the
// inferred result type. Without ELSE the result is qt.Null[T] (End()).
func (c *conv) caseExpr(f map[string]any) (val, error) {
	if f["arg"] != nil {
		return val{}, c.unsupported(f, "simple CASE (CASE x WHEN ...)", "only searched CASE (CASE WHEN ...) is converted; write it by hand")
	}
	whens := list(f, "args")
	if len(whens) == 0 {
		return val{}, c.unsupported(f, "CASE without WHEN", "")
	}
	type branch struct {
		cond string
		res  val
	}
	var bs []branch
	resultT, fam := "", ""
	for _, w := range whens {
		_, wf := kindOf(w)
		cv, err := c.expr(wf["expr"])
		if err != nil {
			return val{}, err
		}
		if cv.aggPred {
			return val{}, c.unsupported(wf, "aggregate condition in CASE WHEN", "AggPred is a HavingCond, not a Pred")
		}
		cond, err := c.asPred(cv, wf)
		if err != nil {
			return val{}, err
		}
		rv, err := c.expr(wf["result"])
		if err != nil {
			return val{}, err
		}
		if rv.aggOrPred() {
			return val{}, c.unsupported(wf, "CASE branch value", "")
		}
		if rv.lit == nil {
			if rv.goT == "" {
				return val{}, c.unsupported(wf, "CASE branch of unknown type", "")
			}
			if resultT == "" {
				resultT, fam = rv.goT, rv.fam
			} else if rv.goT != resultT {
				return val{}, c.unsupported(wf, "CASE branches of mismatched types "+resultT+" and "+rv.goT, "")
			}
		}
		bs = append(bs, branch{cond: cond, res: rv})
	}
	var elseVal *val
	if f["defresult"] != nil {
		ev, err := c.expr(f["defresult"])
		if err != nil {
			return val{}, err
		}
		if ev.aggOrPred() {
			return val{}, c.unsupported(f, "CASE ELSE value", "")
		}
		if ev.lit == nil {
			if ev.goT == "" {
				return val{}, c.unsupported(f, "CASE ELSE of unknown type", "")
			}
			if resultT == "" {
				resultT, fam = ev.goT, ev.fam
			} else if ev.goT != resultT {
				return val{}, c.unsupported(f, "CASE ELSE of mismatched type "+ev.goT, "")
			}
		}
		elseVal = &ev
	}
	if resultT == "" {
		// Every branch is a literal. Only a uniform string or boolean
		// kind fixes the Go type (string / bool, or their qt.Null forms
		// when a NULL branch is present): a numeric literal fixes no
		// width, and NULL alone fixes nothing.
		kinds := map[string]bool{}
		hasNull := false
		noteLit := func(rv val) {
			if rv.lit == nil {
				return
			}
			if rv.lit.kind == "null" {
				hasNull = true
			} else {
				kinds[rv.lit.kind] = true
			}
		}
		for _, b := range bs {
			noteLit(b.res)
		}
		if elseVal != nil {
			noteLit(*elseVal)
		}
		switch {
		case len(kinds) == 1 && kinds["str"]:
			fam = "text"
			resultT = "string"
			if hasNull {
				resultT = "qt.Null[string]"
			}
		case len(kinds) == 1 && kinds["bool"]:
			fam = "bool"
			resultT = "bool"
			if hasNull {
				resultT = "qt.Null[bool]"
			}
		default:
			return val{}, c.unsupported(f, "CASE with only literal branches", "the result type cannot be inferred from numeric or NULL literals alone; write the typed value by hand")
		}
	}
	q := c.o.Q
	// The CASE type argument is emitted, so it goes through emitType like
	// every other emitted type: a generated-package type (an enum) takes
	// Options.Pkg and a qualified type (uuid.UUID, time.Time) registers
	// its import. An unknown qualifier is refused, never guessed.
	emittedT, err := c.emitType(resultT)
	if err != nil {
		return val{}, c.unsupported(f, err.Error(), "write the CASE by hand")
	}
	// branchCode renders one branch result against the inferred T.
	branchCode := func(rv val, at map[string]any) (string, bool, error) {
		if rv.lit != nil {
			if rv.lit.kind == "null" {
				in, nullable := inner(resultT)
				if !nullable {
					return "", false, c.unsupported(at, "NULL branch in a CASE typed "+resultT, "")
				}
				et, err := c.emitType(in)
				if err != nil {
					return "", false, c.unsupported(at, err.Error(), "write the typed value by hand")
				}
				c.useQt()
				// WhenX/ElseX take an Operand[T]: a bare qt.None[T]()
				// value is not one (qt.Null has no exprNode). q.Val
				// wraps it as Expr[qt.Null[T]], which is.
				return fmt.Sprintf("%s.Val(qt.None[%s]())", q, et), false, nil
			}
			code, err := c.litCode(rv.lit, resultT, at)
			return code, true, err
		}
		return rv.code, false, nil
	}
	code := fmt.Sprintf("%s.Case[%s]()", q, emittedT)
	for _, b := range bs {
		bc, isLit, err := branchCode(b.res, f)
		if err != nil {
			return val{}, err
		}
		if isLit {
			code += fmt.Sprintf(".When(%s, %s)", b.cond, bc)
		} else {
			code += fmt.Sprintf(".WhenX(%s, %s)", b.cond, bc)
		}
	}
	resT := resultT
	switch {
	case elseVal != nil:
		bc, isLit, err := branchCode(*elseVal, f)
		if err != nil {
			return val{}, err
		}
		if isLit {
			code += fmt.Sprintf(".Else(%s)", bc)
		} else {
			code += fmt.Sprintf(".ElseX(%s)", bc)
		}
	default:
		code += ".End()"
		resT = "qt.Null[" + resultT + "]"
	}
	return val{code: code, goT: resT, fam: fam, bare: true}, nil
}

// elemFam maps an array element's Go type to its value family, for the
// same checks a plain column of that type gets (ordering refusals name
// the real reason: a bare Expr has no Gt method). Named types with no
// family wrapper (enums, uuid.UUID) map to "col", like a plain column
// of that type: equality only, never an ordering family.
func elemFam(goT string) string {
	if in, nullable := inner(goT); nullable {
		return elemFam(in)
	}
	switch goT {
	case "string":
		return "text"
	case "bool":
		return "bool"
	case "int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64", "uintptr", "byte", "rune",
		"float32", "float64", "qt.Numeric":
		return "num"
	case "time.Time", "qt.Timestamptz", "qt.LocalTime", "qt.Interval", "qt.TimeOfDay", "qt.TimeTZ":
		return "time"
	case "qt.Date":
		return "date"
	case "uuid.UUID":
		return "col"
	}
	// An enum or other named type (Mood, model.Mood): a capitalized leaf
	// names a generated-package or model type, never a builtin family.
	leaf := goT
	if i := strings.LastIndex(leaf, "."); i >= 0 {
		leaf = leaf[i+1:]
	}
	if leaf != "" && leaf[0] >= 'A' && leaf[0] <= 'Z' {
		return "col"
	}
	return ""
}

// indirectionRead converts a subscript read (arr[i], arr[i:j]) to
// col.At(i).Expr() / col.Slice(lo, hi).Expr(). A single subscript lives in
// uidx (gram.y: '[' a_expr ']' builds A_Indices{uidx}); slice bounds are
// lidx/uidx. Field indirection (composite access) stays refused: there is
// no typed form for it.
func (c *conv) indirectionRead(f map[string]any) (val, error) {
	ind := list(f, "indirection")
	if len(ind) != 1 {
		return val{}, c.unsupported(f, "multiple indirections", "read the whole column, or write it by hand")
	}
	k, af := kindOf(ind[0])
	if k != "A_Indices" {
		return val{}, c.unsupported(f, "field indirection", "composite field access has no typed form; write it by hand")
	}
	v, err := c.expr(f["arg"])
	if err != nil {
		return val{}, err
	}
	if v.bare {
		// A bare Expr[T] has no At/Slice: excluded.tags[1] would emit
		// Users.Tags.Excluded().At(1), which does not compile.
		what := "subscript read on a bare expression (" + v.code + ")"
		if strings.Contains(v.code, ".Excluded()") {
			what = "subscript read on an EXCLUDED column (" + v.code + ")"
		}
		return val{}, c.unsupported(f, what, "a bare Expr[T] has no At/Slice method; subscript the plain array column")
	}
	elemT, isArray := "", false
	if v.col != nil {
		elemT, isArray = arrayElemType(*v.col)
	}
	if !isArray {
		return val{}, c.unsupported(f, "subscript read on a non-array value", "")
	}
	if isSlice, _ := af["is_slice"].(bool); isSlice {
		lo, err := c.subscriptIndex(af["lidx"], f)
		if err != nil {
			return val{}, err
		}
		hi, err := c.subscriptIndex(af["uidx"], f)
		if err != nil {
			return val{}, err
		}
		return val{code: fmt.Sprintf("%s.Slice(%d, %d).Expr()", v.code, lo, hi), goT: v.col.GoType, fam: v.fam, bare: true}, nil
	}
	i, err := c.subscriptIndex(af["uidx"], f)
	if err != nil {
		return val{}, err
	}
	return val{code: fmt.Sprintf("%s.At(%d).Expr()", v.code, i), goT: "qt.Null[" + elemT + "]", fam: elemFam(elemT), bare: true}, nil
}

var pgfnHint = "use the typed wrapper from the pg facade or a pgcat area package (names carry the argument type, e.g. num.AbsInt8)"

func (c *conv) funcCall(f map[string]any) (val, error) {
	fn := names(list(f, "funcname"))
	if len(fn) == 0 {
		return val{}, c.unsupported(f, "function call", "")
	}
	rawName := fn[len(fn)-1]
	// A qualified name must not lose its schema (other.lower(...) is not
	// lower(...)), and a quoted name keeps its case: folding "Lower" to
	// lower would call a different function than the SQL names.
	if len(fn) > 1 && strings.Join(fn[:len(fn)-1], ".") != "pg_catalog" {
		return val{}, c.unsupported(f, "qualified function "+strings.Join(fn, "."), "only pg_catalog functions are converted")
	}
	for _, r := range rawName {
		if unicode.IsUpper(r) {
			return val{}, c.unsupported(f, "quoted function name "+rawName, "its case is significant and no wrapper is known for it")
		}
	}
	name := strings.ToLower(rawName)
	if f["over"] != nil {
		return val{}, c.unsupported(f, "window function "+name, "use qlx.Over / NewWindow")
	}
	if f["agg_filter"] != nil || len(list(f, "agg_order")) > 0 {
		return val{}, c.unsupported(f, "aggregate FILTER / ORDER BY", "")
	}
	q := c.o.Q
	if star, _ := f["agg_star"].(bool); star {
		if name != "count" {
			return val{}, c.unsupported(f, name+"(*)", "")
		}
		return val{code: q + ".CountAll()", goT: "int64", fam: "num", agg: true}, nil
	}
	args := list(f, "args")
	if name == "now" && len(args) == 0 {
		return c.nowVal(), nil
	}
	if len(args) != 1 {
		return val{}, c.unsupported(f, "function "+name, pgfnHint)
	}
	a, err := c.expr(args[0])
	if err != nil {
		return val{}, err
	}
	if a.lit != nil || a.code == "" {
		return val{}, c.unsupported(f, name+" of a literal", "")
	}
	if a.aggOrPred() {
		// Every wrapper below takes an Operand (or a TextExpr): an
		// AggExpr is not an Operand, so count(sum(x))/lower(max(x))
		// would not compile.
		return val{}, c.unsupported(f, name+" of an aggregate or predicate", "")
	}
	distinct, _ := f["agg_distinct"].(bool)
	in, _ := inner(a.goT)
	agg := func(fn, goT, fam string) (val, error) {
		if distinct {
			return val{}, c.unsupported(f, name+"(DISTINCT ...)", "")
		}
		return val{code: q + "." + fn + "(" + a.code + ")", goT: goT, fam: fam, agg: true}, nil
	}
	switch name {
	case "count":
		if distinct {
			return val{code: q + ".CountDistinct(" + a.code + ")", goT: "int64", fam: "num", agg: true}, nil
		}
		return agg("Count", "int64", "num")
	case "sum", "avg":
		switch in {
		case "int16", "int32":
			if name == "sum" {
				return agg("Sum", "qt.Null[int64]", "num")
			}
			return agg("Avg", "qt.Null[qt.Numeric]", "num")
		case "int64":
			if name == "sum" {
				return agg("SumBig", "qt.Null[qt.Numeric]", "num")
			}
			return agg("Avg", "qt.Null[qt.Numeric]", "num")
		case "float32", "float64":
			if name == "sum" {
				return agg("SumFloat", "qt.Null[float64]", "num")
			}
			return agg("AvgFloat", "qt.Null[float64]", "num")
		}
		return val{}, c.unsupported(f, name+" of a "+a.goT+" column", "use qlx.Sum* / Avg* by hand")
	case "min", "max":
		fnm := map[string]string{"min": "Min", "max": "Max"}[name]
		if _, nullable := inner(a.goT); nullable {
			// q.Min/q.Max over an Operand[qt.Null[T]] would infer
			// AggExpr[qt.Null[qt.Null[T]]]; MinN/MaxN take the
			// already-nullable operand and keep qt.Null[T]. SQL
			// min/max ignore NULL inputs, so semantics match.
			fnm += "N"
		}
		return agg(fnm, "qt.Null["+in+"]", a.fam)
	case "lower", "upper":
		if a.bare {
			// Lower/Upper live on TextExpr only: lower(excluded.email)
			// and lower(coalesce(...)) have no such method on Expr[T].
			return val{}, c.unsupported(f, name+" of a bare expression ("+a.code+")", "Expr[T] has no "+name+" wrapper; use a text column")
		}
		if a.fam != "text" {
			return val{}, c.unsupported(f, name+" of a non-text value", "")
		}
		m := map[string]string{"lower": "Lower", "upper": "Upper"}[name]
		return val{code: a.code + "." + m + "()", goT: a.goT, fam: "text"}, nil
	case "length":
		if a.bare {
			return val{}, c.unsupported(f, "length of a bare expression ("+a.code+")", "Expr[T] has no Length wrapper; use a text column")
		}
		if a.fam == "text" {
			return val{code: a.code + ".Length()", goT: "qt.Null[int32]", fam: "num"}, nil
		}
	}
	return val{}, c.unsupported(f, "function "+name, pgfnHint)
}
