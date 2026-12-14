package sql2go

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/noobmaisfier/qlx/internal/codegen"
)

// chain joins builder calls one per line.
func chain(first string, calls []string) string {
	if len(calls) == 0 {
		return first
	}
	return first + ".\n" + strings.Join(calls, ".\n")
}

func (c *conv) fromTree(n any) (first string, joins []string, err error) {
	k, f := kindOf(n)
	switch k {
	case "RangeVar":
		b, err := c.bindRange(f)
		if err != nil {
			return "", nil, err
		}
		return b.relCode(), nil, nil
	case "JoinExpr":
		if f["join_using_alias"] != nil {
			return "", nil, c.unsupported(f, "JOIN ... USING (...) AS alias", "")
		}
		baseCols := 0
		if c.sc != nil {
			baseCols = len(c.sc.cols)
		}
		first, joins, err = c.fromTree(f["larg"])
		if err != nil {
			return "", nil, err
		}
		leftCols := append([]scopeCol(nil), c.sc.cols[baseCols:]...)
		rk, rf := kindOf(f["rarg"])
		if rk != "RangeVar" {
			return "", nil, c.unsupported(f, "joined item "+rk, "only tables and views can be joined")
		}
		rightBase := len(c.sc.cols)
		rb, err := c.bindRange(rf)
		if err != nil {
			return "", nil, err
		}
		rightCols := append([]scopeCol(nil), c.sc.cols[rightBase:]...)
		jt := str(f, "jointype")
		isNatural, _ := f["isNatural"].(bool)
		usingCols := names(list(f, "usingClause"))
		if isNatural && (len(usingCols) > 0 || f["quals"] != nil) {
			return "", nil, c.unsupported(f, "NATURAL JOIN with ON or USING", "")
		}
		if len(usingCols) > 0 && f["quals"] != nil {
			return "", nil, c.unsupported(f, "JOIN ... USING with ON", "")
		}
		joinMethod := map[string]string{
			"JOIN_INNER": "Join", "JOIN_LEFT": "LeftJoin",
			"JOIN_RIGHT": "RightJoin", "JOIN_FULL": "FullJoin",
		}
		if isNatural {
			m, ok := joinMethod[jt]
			if !ok {
				return "", nil, c.unsupported(f, "join type "+jt, "")
			}
			merged, err := c.mergeJoinCols(f, jt, nil, true, leftCols, rightCols)
			if err != nil {
				return "", nil, err
			}
			c.sc.cols = append(c.sc.cols[:baseCols], merged...)
			return first, append(joins, "Natural"+m+"("+rb.relCode()+")"), nil
		}
		if len(usingCols) > 0 {
			m, ok := joinMethod[jt]
			if !ok {
				return "", nil, c.unsupported(f, "join type "+jt, "")
			}
			merged, err := c.mergeJoinCols(f, jt, usingCols, false, leftCols, rightCols)
			if err != nil {
				return "", nil, err
			}
			c.sc.cols = append(c.sc.cols[:baseCols], merged...)
			quoted := make([]string, len(usingCols))
			for i, col := range usingCols {
				quoted[i] = strconv.Quote(col)
			}
			return first, append(joins, fmt.Sprintf("%s(%s).Using(%s)", m, rb.relCode(), strings.Join(quoted, ", "))), nil
		}
		if f["quals"] == nil {
			if jt == "JOIN_INNER" || jt == "" {
				return first, append(joins, "CrossJoin("+rb.relCode()+")"), nil
			}
			return "", nil, c.unsupported(f, "outer join without ON", "")
		}
		ps, err := c.predListCtx(f["quals"], false)
		if err != nil {
			return "", nil, err
		}
		on := ps[0]
		if len(ps) > 1 {
			on = c.o.Q + ".And(" + strings.Join(ps, ", ") + ")"
		}
		m, ok := joinMethod[jt]
		if !ok {
			return "", nil, c.unsupported(f, "join type "+jt, "")
		}
		return first, append(joins, fmt.Sprintf("%s(%s).On(%s)", m, rb.relCode(), on)), nil
	}
	return "", nil, c.unsupported(f, "FROM item "+k, "only tables, views and joins are converted")
}

func colCountIndex(cols []scopeCol, name string) (idx, count int) {
	idx = -1
	for i, c := range cols {
		if c.name == name {
			if count == 0 {
				idx = i
			}
			count++
		}
	}
	return idx, count
}

func (c *conv) mergeJoinCols(f map[string]any, jt string, usingCols []string, isNatural bool, leftCols, rightCols []scopeCol) ([]scopeCol, error) {
	var mergeNames []string
	if isNatural {
		for _, lc := range leftCols {
			if _, rc := colCountIndex(rightCols, lc.name); rc > 0 {
				mergeNames = append(mergeNames, lc.name)
			}
		}
	} else {
		seen := make(map[string]bool, len(usingCols))
		for _, u := range usingCols {
			if seen[u] {
				return nil, c.unsupported(f, "duplicate column "+u+" in USING", "PostgreSQL rejects it too")
			}
			seen[u] = true
			mergeNames = append(mergeNames, u)
		}
	}
	if len(mergeNames) == 0 {
		out := make([]scopeCol, 0, len(leftCols)+len(rightCols))
		return append(append(out, leftCols...), rightCols...), nil
	}
	leftUsed := make([]bool, len(leftCols))
	rightUsed := make([]bool, len(rightCols))
	merged := make([]scopeCol, 0, len(leftCols)+len(rightCols))
	for _, name := range mergeNames {
		li, lcnt := colCountIndex(leftCols, name)
		ri, rcnt := colCountIndex(rightCols, name)
		if lcnt == 0 || rcnt == 0 {
			return nil, c.unsupported(f, "column "+name+" in USING", "must exist in both joined tables")
		}
		if lcnt > 1 || rcnt > 1 {
			return nil, c.unsupported(f, "ambiguous common column "+name+" in join", "PostgreSQL rejects it too")
		}
		leftUsed[li], rightUsed[ri] = true, true
		lc, rc := leftCols[li], rightCols[ri]
		switch jt {
		case "JOIN_INNER", "":
			if !lc.fullCoalesced {
				merged = append(merged, lc)
			} else if !rc.fullCoalesced {
				merged = append(merged, rc)
			} else {
				merged = append(merged, scopeCol{name: name, fullCoalesced: true})
			}
		case "JOIN_LEFT":
			if !lc.fullCoalesced {
				merged = append(merged, lc)
			} else {
				merged = append(merged, scopeCol{name: name, fullCoalesced: true})
			}
		case "JOIN_RIGHT":
			if !rc.fullCoalesced {
				merged = append(merged, rc)
			} else {
				merged = append(merged, scopeCol{name: name, fullCoalesced: true})
			}
		case "JOIN_FULL":
			merged = append(merged, scopeCol{name: name, fullCoalesced: true})
		default:
			return nil, c.unsupported(f, "join type "+jt, "")
		}
	}
	for i, lc := range leftCols {
		if !leftUsed[i] {
			merged = append(merged, lc)
		}
	}
	for i, rc := range rightCols {
		if !rightUsed[i] {
			merged = append(merged, rc)
		}
	}
	return merged, nil
}

func (c *conv) star(f map[string]any) ([]val, bool, error) {
	fs := list(f, "fields")
	if len(fs) == 0 {
		return nil, false, nil
	}
	if k, _ := kindOf(fs[len(fs)-1]); k != "A_Star" {
		return nil, false, nil
	}
	var schema, qual string
	switch len(fs) {
	case 1:
	case 2:
		qs := names(fs[:1])
		if len(qs) == 0 {
			return nil, true, c.unsupported(f, "qualified *", "")
		}
		qual = qs[0]
	case 3:
		// schema.table.*: the schema disambiguates same-named tables.
		qs := names(fs[:2])
		if len(qs) != 2 {
			return nil, true, c.unsupported(f, "qualified *", "")
		}
		schema, qual = qs[0], qs[1]
	default:
		return nil, true, c.unsupported(f, "qualified *", "")
	}
	var out []val
	if schema == "" && qual == "" {
		for _, scCol := range c.sc.cols {
			if scCol.fullCoalesced {
				return nil, true, c.unsupported(f, "* with merged column "+scCol.name+" in FULL JOIN USING/NATURAL", "PG coalesces FULL JOIN merged columns with COALESCE(l."+scCol.name+", r."+scCol.name+"); qualify columns or use INNER/LEFT/RIGHT JOIN")
			}
			out = append(out, scCol.val)
		}
	} else {
		for _, b := range c.sc.b {
			if schema != "" && b.tbl.Schema != schema {
				continue
			}
			if qual != "" && b.qual != qual {
				continue
			}
			for _, col := range b.tbl.Columns {
				out = append(out, colVal(b, col))
			}
		}
	}
	if len(out) == 0 {
		return nil, true, c.unsupported(f, "* with nothing to expand", "")
	}
	return out, true, nil
}

// targets renders a select or returning list. The boolean reports
// whether a literal item was replaced by a column (the EXISTS-body
// spelling): the select list is then no longer the one the SQL wrote,
// which matters to a DISTINCT ... OFFSET inside EXISTS.
func (c *conv) targets(l []any, record bool) ([]string, bool, error) {
	existsBody := c.exists
	c.exists = false
	replaced := false
	var out []string
	for _, t := range l {
		k, f := kindOf(t)
		if k != "ResTarget" {
			return nil, false, c.unsupported(f, "target "+k, "")
		}
		if ck, cf := kindOf(f["val"]); ck == "ColumnRef" {
			if vs, ok, err := c.star(cf); err != nil {
				return nil, false, err
			} else if ok {
				for _, v := range vs {
					out = append(out, v.code)
					if record {
						c.items = append(c.items, v)
					}
				}
				continue
			}
		}
		v, err := c.expr(f["val"])
		if err != nil {
			return nil, false, err
		}
		if v.lit != nil && existsBody && len(c.sc.b) > 0 && len(c.sc.b[0].tbl.Columns) > 0 {
			v = colVal(c.sc.b[0], c.sc.b[0].tbl.Columns[0])
			replaced = true
		}
		if v.lit != nil {
			return nil, false, c.unsupported(f, "literal in a select list", "use qlx.Val(x)")
		}
		if v.pred {
			return nil, false, c.unsupported(f, "condition in a select list", "")
		}
		alias := str(f, "name")
		code := v.code
		if record {
			c.items = append(c.items, v)
			if alias != "" {
				c.aliases[alias] = v
			}
		}
		if alias != "" && (v.col == nil || v.col.SQL != alias) {
			code += fmt.Sprintf(".As(%q)", alias)
		}
		out = append(out, code)
	}
	return out, replaced, nil
}

// offsetNonZero reports whether an OFFSET node is an integer literal
// other than zero. A non-literal OFFSET is not judged here: intLit
// refuses it when the OFFSET itself is emitted.
func (c *conv) offsetNonZero(n any) bool {
	k, f := kindOf(n)
	if k != "A_Const" {
		return false
	}
	l, err := c.constant(f)
	if err != nil || l.kind != "int" {
		return false
	}
	i, err := strconv.ParseInt(l.text, 10, 64)
	return err == nil && i != 0
}

func (c *conv) intLit(n any, what string) (string, error) {
	k, f := kindOf(n)
	if k == "A_Const" {
		l, err := c.constant(f)
		if err == nil && l.kind == "int" {
			return l.text, nil
		}
	}
	return "", c.unsupported(f, what+" that is not an integer literal", "bind it with qlx.NewParam")
}

func (c *conv) selectStmt(f map[string]any) (string, error) {
	switch {
	case f["withClause"] != nil:
		return "", c.unsupported(f, "WITH", "use qlx.NewCTE")
	case str(f, "op") != "" && str(f, "op") != "SETOP_NONE":
		return "", c.unsupported(f, "set operation "+str(f, "op"), "use qlx.Union / Intersect / Except")
	case len(list(f, "windowClause")) > 0:
		return "", c.unsupported(f, "WINDOW", "")
	case len(list(f, "valuesLists")) > 0:
		return "", c.unsupported(f, "VALUES as a query", "use qlx.Values1..N")
	case f["intoClause"] != nil:
		return "", c.unsupported(f, "SELECT INTO", "")
	}
	if c.sc == nil {
		c.sc = &scope{}
	}
	existsBody := c.exists
	c.aliases, c.items = map[string]val{}, nil
	q := c.o.Q

	var first string
	var joins []string
	for i, n := range list(f, "fromClause") {
		fi, js, err := c.fromTree(n)
		if err != nil {
			return "", err
		}
		if i == 0 {
			first, joins = fi, js
			continue
		}
		if len(js) > 0 {
			return "", c.unsupported(f, "comma-separated joins", "")
		}
		joins = append(joins, "CrossJoin("+fi+")")
	}

	sel, replacedLiteral, err := c.targets(list(f, "targetList"), true)
	if err != nil {
		return "", err
	}
	var calls []string
	if d := list(f, "distinctClause"); len(d) > 0 {
		var ons []string
		for _, n := range d {
			if k, _ := kindOf(n); k == "" {
				continue
			}
			v, err := c.expr(n)
			if err != nil {
				return "", err
			}
			if v.code == "" {
				return "", c.unsupported(f, "DISTINCT ON of a literal", "")
			}
			if v.aggOrPred() {
				return "", c.unsupported(f, "DISTINCT ON of an aggregate or predicate", "")
			}
			ons = append(ons, v.code)
		}
		if len(ons) == 0 {
			// Inside EXISTS a literal select item is replaced by a column
			// (the list is irrelevant to "are there rows"), but that only
			// holds without DISTINCT: SELECT DISTINCT 1 yields one row
			// while SELECT DISTINCT col yields one per value, and an
			// OFFSET can then turn an empty result into a non-empty one.
			if existsBody && replacedLiteral && c.offsetNonZero(f["limitOffset"]) {
				// Only a replaced literal makes the list differ from
				// the SQL, and only a non-zero OFFSET can then turn
				// an empty EXISTS result into a non-empty one (or
				// the reverse): a real column list, or OFFSET 0,
				// keeps the meaning.
				return "", c.unsupported(f, "DISTINCT with OFFSET inside EXISTS", "the select list is not irrelevant there; write the EXISTS by hand")
			}
			calls = append(calls, "Distinct()")
		} else {
			calls = append(calls, "DistinctOn("+strings.Join(ons, ", ")+")")
		}
	}
	if first != "" {
		calls = append(calls, "From("+first+")")
	}
	calls = append(calls, joins...)
	if f["whereClause"] != nil {
		ps, err := c.predListCtx(f["whereClause"], false)
		if err != nil {
			return "", err
		}
		calls = append(calls, "Where("+strings.Join(ps, ", ")+")")
	}
	if g := list(f, "groupClause"); len(g) > 0 {
		var gs []string
		for _, n := range g {
			v, err := c.expr(n)
			if err != nil {
				return "", err
			}
			if v.code == "" {
				return "", c.unsupported(nil, "GROUP BY of a literal or ordinal", "")
			}
			if v.aggOrPred() {
				return "", c.unsupported(nil, "GROUP BY of an aggregate or predicate", "")
			}
			gs = append(gs, v.code)
		}
		calls = append(calls, "GroupBy("+strings.Join(gs, ", ")+")")
	}
	if f["havingClause"] != nil {
		// HAVING is the one place an AggPred (aggregate literal
		// comparison) is accepted, as a top-level term.
		ps, err := c.predListCtx(f["havingClause"], true)
		if err != nil {
			return "", err
		}
		calls = append(calls, "Having("+strings.Join(ps, ", ")+")")
	}
	if so := list(f, "sortClause"); len(so) > 0 {
		var ts []string
		for _, n := range so {
			t, err := c.sortTerm(n)
			if err != nil {
				return "", err
			}
			ts = append(ts, t)
		}
		calls = append(calls, "OrderBy("+strings.Join(ts, ", ")+")")
	}
	ties := str(f, "limitOption") == "LIMIT_OPTION_WITH_TIES"
	if f["limitCount"] != nil {
		if k, cf := kindOf(f["limitCount"]); k == "A_Const" {
			if b, _ := cf["isnull"].(bool); b {
				goto offset
			}
		}
		n, err := c.intLit(f["limitCount"], "LIMIT")
		if err != nil {
			return "", err
		}
		if ties {
			calls = append(calls, "FetchFirst("+n+")", "WithTies()")
		} else {
			calls = append(calls, "Limit("+n+")")
		}
	}
offset:
	if f["limitOffset"] != nil {
		n, err := c.intLit(f["limitOffset"], "OFFSET")
		if err != nil {
			return "", err
		}
		calls = append(calls, "Offset("+n+")")
	}
	if lc := list(f, "lockingClause"); len(lc) > 0 {
		_, lf := kindOf(lc[0])
		m, ok := map[string]string{"LCS_FORUPDATE": "ForUpdate", "LCS_FORNOKEYUPDATE": "ForNoKeyUpdate",
			"LCS_FORSHARE": "ForShare", "LCS_FORKEYSHARE": "ForKeyShare"}[str(lf, "strength")]
		if !ok || len(lc) > 1 {
			return "", c.unsupported(lf, "locking clause", "")
		}
		calls = append(calls, m+"()")
		var of []string
		for _, r := range list(lf, "lockedRels") {
			_, rf := kindOf(r)
			name := str(rf, "relname")
			schema := str(rf, "schemaname")
			found := false
			for _, b := range c.sc.b {
				// An unqualified name matches the alias (or the table
				// name when there is no alias). A schema-qualified name
				// matches only that schema's table under its real name:
				// matching on relname alone would lock the first of two
				// same-named tables in different schemas.
				if schema != "" {
					if b.tbl.Schema == schema && b.tbl.SQL == name && b.qual == b.tbl.SQL {
						of = append(of, b.code)
						found = true
						break
					}
					continue
				}
				if b.qual == name {
					of = append(of, b.code)
					found = true
					break
				}
			}
			if !found {
				return "", c.unsupported(rf, "FOR UPDATE OF "+strings.Trim(schema+"."+name, "."), "")
			}
		}
		if len(of) > 0 {
			calls = append(calls, "Of("+strings.Join(of, ", ")+")")
		}
		switch str(lf, "waitPolicy") {
		case "LockWaitSkip":
			calls = append(calls, "SkipLocked()")
		case "LockWaitError":
			calls = append(calls, "NoWait()")
		}
	}
	return chain(q+".Select("+strings.Join(sel, ", ")+")", calls), nil
}

func (c *conv) sortTerm(n any) (string, error) {
	k, f := kindOf(n)
	if k != "SortBy" {
		return "", c.unsupported(f, "ORDER BY item "+k, "")
	}
	var v val
	var err error
	nk, nf := kindOf(f["node"])
	switch {
	case nk == "ColumnRef" && len(list(nf, "fields")) == 1 && len(names(list(nf, "fields"))) == 1 && c.aliases[names(list(nf, "fields"))[0]].code != "":
		v = c.aliases[names(list(nf, "fields"))[0]]
	case nk == "A_Const":
		var l *litv
		if l, err = c.constant(nf); err != nil {
			return "", err
		}
		i, _ := strconv.Atoi(l.text)
		if l.kind != "int" || i < 1 || i > len(c.items) {
			return "", c.unsupported(nf, "ORDER BY position", "")
		}
		v = c.items[i-1]
	default:
		if v, err = c.expr(f["node"]); err != nil {
			return "", err
		}
	}
	if v.code == "" || v.pred {
		return "", c.unsupported(nf, "ORDER BY expression", "")
	}
	switch str(f, "sortby_dir") {
	case "SORTBY_USING":
		return "", c.unsupported(f, "ORDER BY ... USING", "")
	case "SORTBY_DESC":
		v.code += ".Desc()"
	default:
		v.code += ".Asc()"
	}
	switch str(f, "sortby_nulls") {
	case "SORTBY_NULLS_FIRST":
		v.code += ".NullsFirst()"
	case "SORTBY_NULLS_LAST":
		v.code += ".NullsLast()"
	}
	return v.code, nil
}

// ---- DML ----

func (c *conv) target(f map[string]any) (binding, error) {
	if c.sc == nil {
		c.sc = &scope{}
	}
	rf, ok := embedded(f["relation"], "RangeVar")
	if !ok {
		return binding{}, c.unsupported(f, "target relation", "")
	}
	return c.bindRange(rf)
}

func (c *conv) targetCol(b binding, name string, at map[string]any) (codegen.ColumnName, error) {
	col, ok := b.tbl.Column(name)
	if !ok {
		return col, c.unsupported(at, "unknown column "+name, "not in schema.lock")
	}
	return col, nil
}

// (No nilableGoType helper: for a nullable column that is not a qt.Null,
// ToNull() renders NULL for every column wrapper, whatever Go type the
// column uses — []byte, slices, maps, named slice types, pointers.)

// assign renders `Tbl.Col.To(...)` for one SET / VALUES entry.
func (c *conv) assign(b binding, col codegen.ColumnName, n any) (string, error) {
	target := b.code + "." + col.Field
	k, f := kindOf(n)
	if k == "SetToDefault" {
		return target + ".ToDefault()", nil
	}
	v, err := c.expr(n)
	if err != nil {
		return "", err
	}
	if v.lit != nil {
		if v.lit.kind == "null" {
			// col.Nullable is the source of truth: a nullable slice, map or
			// []byte column is not wrapped in qt.Null, it holds nil.
			if in, isNull := inner(col.GoType); isNull {
				c.useQt()
				et, err := c.emitType(in)
				if err != nil {
					return "", c.unsupported(f, err.Error(), "write the assignment by hand")
				}
				return fmt.Sprintf("%s.To(qt.None[%s]())", target, et), nil
			}
			if !col.Nullable {
				return "", c.unsupported(f, "NULL for the NOT NULL column "+col.SQL, "")
			}
			return target + ".ToNull()", nil
		}
		code, err := c.litCodeFam(v.lit, col.GoType, col.Family, f)
		if err != nil {
			return "", err
		}
		return target + ".To(" + code + ")", nil
	}
	if v.pred {
		return "", c.unsupported(f, "condition as a value", "")
	}
	if v.agg {
		// ToX takes an Operand[col.GoType]; an AggExpr is not one.
		return "", c.unsupported(f, "assignment of an aggregate", "")
	}
	if v.goT != "" && v.goT != col.GoType {
		// ToX takes Operand[col.GoType] exactly: emitting it with a
		// differently typed value (another column's type, another
		// integer width, nullable into NOT NULL) produces Go that
		// does not compile, so the mismatch is reported instead.
		return "", c.unsupported(f, "assignment of a "+v.goT+" value to column "+col.SQL+" ("+col.GoType+")", "convert the value in Go or CAST it in the SQL")
	}
	return target + ".ToX(" + v.code + ")", nil
}

func (c *conv) setList(b binding, l []any) ([]string, error) {
	var out []string
	for _, t := range l {
		_, f := kindOf(t)
		col, err := c.targetCol(b, str(f, "name"), f)
		if err != nil {
			return nil, err
		}
		var a string
		if ind := list(f, "indirection"); len(ind) > 0 {
			a, err = c.assignSubscript(b, col, ind, f["val"], f)
		} else {
			a, err = c.assign(b, col, f["val"])
		}
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// subscriptIndex reads a subscript bound: only a 32-bit integer literal is
// converted, since ArrayElem/ArraySlice take a Go int.
func (c *conv) subscriptIndex(n any, at map[string]any) (int, error) {
	if k, f := kindOf(n); k == "A_Const" {
		if l, err := c.constant(f); err == nil && l.kind == "int" {
			if i, err := strconv.ParseInt(l.text, 10, 64); err == nil && i >= math.MinInt32 && i <= math.MaxInt32 {
				return int(i), nil
			}
		}
	}
	return 0, c.unsupported(at, "subscript that is not a 32-bit integer literal", "use an integer literal, or write the statement by hand")
}

// assignSubscript renders SET col[i] = v, col[i:j] = v or col[i] = NULL.
func (c *conv) assignSubscript(b binding, col codegen.ColumnName, ind []any, n any, at map[string]any) (string, error) {
	elemT, isArray := arrayElemType(col)
	if !isArray {
		return "", c.unsupported(at, "subscripted assignment to the non-array column "+col.SQL+" ("+col.GoType+")", "PostgreSQL refuses to subscript this type too")
	}
	if len(ind) != 1 {
		return "", c.unsupported(at, "multiple subscripts on "+col.SQL, "assign the whole column, or write the statement by hand")
	}
	k, af := kindOf(ind[0])
	if k != "A_Indices" {
		return "", c.unsupported(at, "assignment to a field of "+col.SQL, "assign the whole composite value, or write the statement by hand")
	}
	isSlice, _ := af["is_slice"].(bool)
	target := b.code + "." + col.Field
	want := elemT
	if isSlice {
		lo, err := c.subscriptIndex(af["lidx"], at)
		if err != nil {
			return "", err
		}
		hi, err := c.subscriptIndex(af["uidx"], at)
		if err != nil {
			return "", err
		}
		target += ".Slice(" + strconv.Itoa(lo) + ", " + strconv.Itoa(hi) + ")"
		want = col.GoType
	} else {
		// A single subscript is the upper index in libpg_query's tree
		// (gram.y: '[' a_expr ']' builds A_Indices{uidx}); lidx is only
		// the lower bound of a slice.
		i, err := c.subscriptIndex(af["uidx"], at)
		if err != nil {
			return "", err
		}
		target += ".At(" + strconv.Itoa(i) + ")"
	}
	// Only a whole-slice assignment carries the column family; an
	// element assignment's family is the element's, which the column
	// does not name.
	sliceFam := ""
	if isSlice {
		sliceFam = col.Family
	}
	v, err := c.expr(n)
	if err != nil {
		return "", err
	}
	if v.pred {
		return "", c.unsupported(at, "condition as a value", "")
	}
	if v.agg {
		return "", c.unsupported(at, "assignment of an aggregate", "")
	}
	if v.lit != nil {
		if v.lit.kind == "null" {
			if isSlice {
				return "", c.unsupported(at, "NULL assigned to a slice of "+col.SQL, "assign an array, or write the statement by hand")
			}
			return target + ".ToNull()", nil
		}
		code, err := c.litCodeFam(v.lit, want, sliceFam, at)
		if err != nil {
			return "", err
		}
		return target + ".To(" + code + ")", nil
	}
	if v.goT != "" && v.goT != want {
		return "", c.unsupported(at, "assignment of a "+v.goT+" value to "+col.SQL+" ("+want+")", "convert the value in Go or CAST it in the SQL")
	}
	return target + ".ToX(" + v.code + ")", nil
}

func (c *conv) whereOrAll(f map[string]any, kind string) ([]string, error) {
	if f["whereClause"] == nil {
		c.warn("%s without WHERE: emitted .All(), which is how QLX spells \"every row\"", kind)
		return []string{"All()"}, nil
	}
	ps, err := c.predListCtx(f["whereClause"], false)
	if err != nil {
		return nil, err
	}
	return []string{"Where(" + strings.Join(ps, ", ") + ")"}, nil
}

func (c *conv) returning(f map[string]any) ([]string, error) {
	rl := list(f, "returningList")
	if len(rl) == 0 {
		return nil, nil
	}
	ts, _, err := c.targets(rl, false)
	if err != nil {
		return nil, err
	}
	return []string{"Returning(" + strings.Join(ts, ", ") + ")"}, nil
}

func (c *conv) insertStmt(f map[string]any) (string, error) {
	if f["withClause"] != nil {
		return "", c.unsupported(f, "WITH on INSERT", "")
	}
	if str(f, "override") != "" && str(f, "override") != "OVERRIDING_NOT_SET" {
		return "", c.unsupported(f, "OVERRIDING", "use OverridingSystemValue() / OverridingUserValue()")
	}
	b, err := c.target(f)
	if err != nil {
		return "", err
	}
	if b.only {
		// PostgreSQL's INSERT grammar has no ONLY (UPDATE, DELETE, MERGE
		// and SELECT do).
		return "", c.unsupported(f, "ONLY on INSERT", "PostgreSQL's INSERT has no ONLY")
	}
	var cols []codegen.ColumnName
	for _, t := range list(f, "cols") {
		_, tf := kindOf(t)
		if len(list(tf, "indirection")) > 0 {
			return "", c.unsupported(tf, "subscripted insert column "+str(tf, "name")+"[...]", "assign the whole array or composite value, or write this INSERT by hand")
		}
		col, err := c.targetCol(b, str(tf, "name"), tf)
		if err != nil {
			return "", err
		}
		cols = append(cols, col)
	}
	var calls []string
	sk, sf := kindOf(f["selectStmt"])
	switch {
	case sk == "":
		calls = append(calls, "DefaultValues()")
	case sk != "SelectStmt":
		return "", c.unsupported(f, "INSERT source "+sk, "")
	case len(list(sf, "valuesLists")) > 0:
		if len(cols) == 0 {
			return "", c.unsupported(f, "INSERT without a column list", "list the columns: positional inserts break when a column is added")
		}
		outer := c.sc
		c.sc = nil
		for _, row := range list(sf, "valuesLists") {
			vs := items(row)
			if len(vs) != len(cols) {
				c.sc = outer
				return "", c.unsupported(sf, "VALUES row with "+strconv.Itoa(len(vs))+" values for "+strconv.Itoa(len(cols))+" columns", "")
			}
			var as []string
			for i, v := range vs {
				a, err := c.assign(b, cols[i], v)
				if err != nil {
					c.sc = outer
					return "", err
				}
				as = append(as, a)
			}
			calls = append(calls, "Row("+strings.Join(as, ", ")+")")
		}
		c.sc = outer
	default:
		if len(cols) == 0 {
			return "", c.unsupported(f, "INSERT ... SELECT without a column list", "")
		}
		var cs []string
		for _, col := range cols {
			cs = append(cs, b.code+"."+col.Field)
		}
		outer := c.sc
		c.sc = nil
		sub, err := c.selectStmt(sf)
		c.sc = outer
		if err != nil {
			return "", err
		}
		calls = append(calls, "Columns("+strings.Join(cs, ", ")+")", "FromQuery("+sub+")")
	}
	if oc, ok := f["onConflictClause"].(map[string]any); ok {
		cc, err := c.onConflict(b, oc)
		if err != nil {
			return "", err
		}
		calls = append(calls, cc...)
	}
	r, err := c.returning(f)
	if err != nil {
		return "", err
	}
	calls = append(calls, r...)
	return chain(c.o.Q+".InsertInto("+b.code+")", calls), nil
}

func (c *conv) onConflict(b binding, oc map[string]any) ([]string, error) {
	var cols []string
	if inf, ok := oc["infer"].(map[string]any); ok {
		if str(inf, "conname") != "" {
			return nil, c.unsupported(oc, "ON CONFLICT ON CONSTRAINT", "use OnConflictConstraint with the constraint symbol")
		}
		if inf["whereClause"] != nil {
			return nil, c.unsupported(oc, "partial-index conflict target", "")
		}
		for _, e := range list(inf, "indexElems") {
			_, ef := kindOf(e)
			for _, field := range []string{"collation", "opclass", "opclassopts"} {
				if fieldPresent(ef, field) {
					// Reading only IndexElem.name would silently
					// drop the collation/operator class the SQL
					// names, targeting a different index.
					return nil, c.unsupported(oc, "ON CONFLICT "+field+" in conflict target", "write the conflict target by hand")
				}
			}
			// ordering/nulls_ordering (the JSON keys of IndexElem in
			// libpg_query's proto, pg_query.pb.go) are always emitted
			// by the real parser, with their DEFAULT values for a plain
			// target: only a non-default value names a different index
			// (DESC, an explicit NULLS FIRST/LAST, ...), so only it is
			// refused.
			for _, spec := range []struct{ field, def string }{
				{"ordering", "SORTBY_DEFAULT"},
				{"nulls_ordering", "SORTBY_NULLS_DEFAULT"},
			} {
				if fieldPresent(ef, spec.field) && str(ef, spec.field) != spec.def {
					return nil, c.unsupported(oc, "ON CONFLICT "+spec.field+" in conflict target", "write the conflict target by hand")
				}
			}
			if str(ef, "name") == "" {
				return nil, c.unsupported(oc, "expression in conflict target", "")
			}
			col, err := c.targetCol(b, str(ef, "name"), oc)
			if err != nil {
				return nil, err
			}
			cols = append(cols, b.code+"."+col.Field)
		}
	}
	start := "OnConflict(" + strings.Join(cols, ", ") + ")"
	switch str(oc, "action") {
	case "ONCONFLICT_NOTHING":
		return []string{start, "DoNothing()"}, nil
	case "ONCONFLICT_UPDATE":
		// EXCLUDED is visible while the SET list and WHERE are converted.
		c.sc.b = append(c.sc.b, binding{qual: "excluded", code: b.code, tbl: b.tbl, excluded: true})
		defer func() { c.sc.b = c.sc.b[:len(c.sc.b)-1] }()
		sets, err := c.setList(b, list(oc, "targetList"))
		if err != nil {
			return nil, err
		}
		if oc["whereClause"] != nil {
			ps, err := c.predListCtx(oc["whereClause"], false)
			if err != nil {
				return nil, err
			}
			p := ps[0]
			if len(ps) > 1 {
				p = c.o.Q + ".And(" + strings.Join(ps, ", ") + ")"
			}
			return []string{start, "DoUpdateWhere(" + p + ", " + strings.Join(sets, ", ") + ")"}, nil
		}
		return []string{start, "DoUpdate(" + strings.Join(sets, ", ") + ")"}, nil
	}
	return nil, c.unsupported(oc, "ON CONFLICT action "+str(oc, "action"), "")
}

func (c *conv) updateStmt(f map[string]any) (string, error) {
	if f["withClause"] != nil {
		return "", c.unsupported(f, "WITH on UPDATE", "")
	}
	b, err := c.target(f)
	if err != nil {
		return "", err
	}
	var froms []string
	if fc := list(f, "fromClause"); len(fc) > 0 {
		for _, n := range fc {
			fi, js, err := c.fromTree(n)
			if err != nil || len(js) > 0 {
				if err == nil {
					err = c.unsupported(f, "joins in UPDATE ... FROM", "list the tables and put the condition in WHERE")
				}
				return "", err
			}
			froms = append(froms, fi)
		}
	}
	sets, err := c.setList(b, list(f, "targetList"))
	if err != nil {
		return "", err
	}
	calls := []string{"Set(" + strings.Join(sets, ", ") + ")"}
	if len(froms) > 0 {
		calls = append(calls, "From("+strings.Join(froms, ", ")+")")
	}
	w, err := c.whereOrAll(f, "UPDATE")
	if err != nil {
		return "", err
	}
	r, err := c.returning(f)
	if err != nil {
		return "", err
	}
	calls = append(append(calls, w...), r...)
	return chain(c.o.Q+".Update("+b.relCode()+")", calls), nil
}

func (c *conv) deleteStmt(f map[string]any) (string, error) {
	if f["withClause"] != nil {
		return "", c.unsupported(f, "WITH on DELETE", "")
	}
	b, err := c.target(f)
	if err != nil {
		return "", err
	}
	var calls []string
	if uc := list(f, "usingClause"); len(uc) > 0 {
		var us []string
		for _, n := range uc {
			fi, js, err := c.fromTree(n)
			if err != nil || len(js) > 0 {
				if err == nil {
					err = c.unsupported(f, "joins in DELETE ... USING", "list the tables and put the condition in WHERE")
				}
				return "", err
			}
			us = append(us, fi)
		}
		calls = append(calls, "Using("+strings.Join(us, ", ")+")")
	}
	w, err := c.whereOrAll(f, "DELETE")
	if err != nil {
		return "", err
	}
	r, err := c.returning(f)
	if err != nil {
		return "", err
	}
	calls = append(append(calls, w...), r...)
	return chain(c.o.Q+".DeleteFrom("+b.relCode()+")", calls), nil
}
