package qlx

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/noobmaisfier/qlx/qt"
)

// ---------------------------------------------------------------------------
// Tables and columns
// ---------------------------------------------------------------------------

// TableRef names a table. Generated code embeds it in each table symbol.
// Required lists columns an INSERT must set (NOT NULL without default).
type TableRef struct {
	Schema, Name, Alias string
	Required            []string
	PK                  []string // primary key columns, when known; enables the GROUP BY check
	only                bool     // from Only(): render ONLY in FROM/JOIN and DML targets
}

func (t TableRef) clone() TableRef {
	t.Required = slices.Clone(t.Required)
	t.PK = slices.Clone(t.PK)
	return t
}

// Only returns the table with ONLY: the rows of the table itself, not those of
// its inheritance children or partitions. PostgreSQL accepts it in SELECT's
// FROM/JOIN, UPDATE, DELETE, MERGE and LOCK TABLE; everywhere else the
// renderer refuses it (ErrShape), including TRUNCATE and VACUUM/ANALYZE
// targets: those statements have their own statement-level Only methods
// (TruncateStmt.Only, MaintTarget.Only) instead of taking it on the table.
func (t TableRef) Only() TableRef {
	t = t.clone()
	t.only = true
	return t
}

func (t TableRef) key() string {
	if t.Alias != "" {
		return t.Alias
	}
	return t.Name
}

func (t TableRef) scopeKey() string { return t.key() }

// Table is implemented by every generated table symbol (it embeds TableRef).
type Table interface{ tableRef() TableRef }

func (t TableRef) tableRef() TableRef { return t.clone() }

func (t TableRef) renderName(b *builder) {
	if t.Schema != "" {
		b.ident(t.Schema)
		b.write(".")
	}
	b.ident(t.Name)
}

func (t TableRef) renderNoAlias(b *builder, stmt string) {
	t.renderNoAliasOnly(b, stmt, false)
}

// renderNoAliasOnly is renderNoAlias with the ONLY flag either refused or
// written; only LOCK TABLE accepts ONLY without an alias.
func (t TableRef) renderNoAliasOnly(b *builder, stmt string, allowOnly bool) {
	if t.Alias != "" {
		b.fail(fmt.Errorf("%w: %s does not accept a table alias (%s)", ErrShape, stmt, t.Alias))
		return
	}
	if t.only {
		if !allowOnly {
			b.fail(fmt.Errorf("%w: %s does not accept ONLY", ErrShape, stmt))
			return
		}
		b.write("ONLY ")
	}
	t.renderName(b)
}

func (t TableRef) renderFrom(b *builder) {
	if t.only {
		b.write("ONLY ")
	}
	t.renderName(b)
	if t.Alias != "" {
		b.write(" AS ")
		b.ident(t.Alias)
	}
}

// FromItem is a table (or later: view, subquery) usable after FROM or JOIN.
type FromItem interface {
	renderFrom(b *builder)
	scopeKey() string
}

func newColRef(t TableRef, name string) colRef {
	return colRef{t: t.clone(), name: name}
}

type colRef struct {
	t    TableRef
	name string
}

func (c colRef) render(b *builder) {
	if !b.inScope(c.t.key()) {
		b.fail(fmt.Errorf("%w: column %s.%s; add table %q with From or Join", ErrScope, c.t.key(), c.name, c.t.key()))
		return
	}
	if b.colHook != nil && b.aggDepth == 0 {
		b.colHook(c)
	}
	b.ident(c.t.key())
	b.write(".")
	b.ident(c.name)
	// The primary key is not in the SQL text, but checkGrouping's verdict
	// depends on it: in hash mode it must be part of the shape (see mixPK).
	b.mixPK(c.t.PK)
}

// ColumnRef is implemented by every generated column type.
type ColumnRef interface{ columnRef() colRef }

// ---------------------------------------------------------------------------
// Closed-set AST nodes
// ---------------------------------------------------------------------------

type argNode struct{ v any }

func (n argNode) render(b *builder) { b.arg(n.v) }

type defaultNode struct{}

func (defaultNode) render(b *builder) { b.write("DEFAULT") }

type nullNode struct{}

func (nullNode) render(b *builder) { b.write("NULL") }

type falseNode struct{}

func (falseNode) render(b *builder) { b.write("FALSE") }

type excludedNode struct{ name string }

func (n excludedNode) render(b *builder) {
	if b.excluded == 0 {
		b.fail(fmt.Errorf("%w: EXCLUDED.%s is only allowed in ON CONFLICT DO UPDATE", ErrShape, n.name))
		return
	}
	b.write("EXCLUDED.")
	b.ident(n.name)
}

type oldNewNode struct{ prefix, name string }

func (n oldNewNode) render(b *builder) {
	b.need(PG18, "RETURNING OLD/NEW")
	b.write(n.prefix)
	b.write(".")
	b.ident(n.name)
}

// cmpNode covers comparison and arithmetic. op always comes from a constant
// in this package, never from a caller.
type cmpNode struct {
	l, r  node
	op    string
	arith bool
}

// unwrapCompoundWrapper strips the wrappers that may sit around an operand
// (a placeholder type pin from ArgT/ArgP, or a version gate) so
// wrapIfCompound classifies the expression underneath. Only the
// classification is transparent — the wrappers' own renders still apply
// (casts, version gates) when the original node is rendered.
func unwrapCompoundWrapper(n node) node {
	for {
		switch c := n.(type) {
		case placeholderTyped:
			if isTypedNil(c.n) {
				return n
			}
			n = c.n
		case versioned:
			if isTypedNil(c.inner) {
				return n
			}
			n = c.inner
		case versionedRange:
			if isTypedNil(c.inner) {
				return n
			}
			n = c.inner
		default:
			return n
		}
	}
}

// stripNotNullWrapper removes notNullNode wrappers from n, rebuilding any
// placeholder/version wrappers around them so their renders (casts,
// version gates) still apply.
func stripNotNullWrapper(n node) node {
	if isTypedNil(n) {
		return n
	}
	switch c := n.(type) {
	case notNullNode:
		return stripNotNullWrapper(c.n)
	case placeholderTyped:
		c.n = stripNotNullWrapper(c.n)
		return c
	case versioned:
		c.inner = stripNotNullWrapper(c.inner)
		return c
	case versionedRange:
		c.inner = stripNotNullWrapper(c.inner)
		return c
	}
	return n
}

// unwrapTransparentWrapper strips the wrappers whose render passes the
// inner node through bare at the builder's version: placeholder pins and
// version gates always, NOT NULL only below PG19 (at PG19 it renders
// error_on_null(...), whose own parentheses classify it). Classification
// sites (grouping, logic nesting, unary nesting) must see through these
// wrappers, or a wrapped compound renders and judges bare while the
// checks see the wrapper.
func unwrapTransparentWrapper(version int, n node) node {
	for {
		if isTypedNil(n) {
			return n
		}
		switch c := n.(type) {
		case placeholderTyped:
			n = c.n
		case versioned:
			n = c.inner
		case versionedRange:
			n = c.inner
		case notNullNode:
			if version >= PG19 {
				return n
			}
			n = c.n
		default:
			return n
		}
	}
}

func wrapIfCompound(b *builder, n node) {
	if isTypedNil(n) {
		b.fail(fmt.Errorf("%w: empty expression", ErrShape))
		return
	}
	switch unwrapCompoundWrapper(n).(type) {
	case notNullNode:
		if b.version < PG19 {
			// Drop only the NOT NULL wrapper itself: the wrappers
			// around it (casts, version gates) must still render.
			wrapIfCompound(b, stripNotNullWrapper(n))
			return
		}
	case cmpNode, logicNode, notNode, isNullNode, boolTestNode,
		betweenNode, likeNode, patNode, anyNode, notAllNode, arrayHasNode, rowCmpNode,
		inSelectNode, quantNode, collateNode, jsonOptNode:
		b.write("(")
		n.render(b)
		b.write(")")
		return
	}
	n.render(b)
}

func (n cmpNode) render(b *builder) {
	wrapIfCompound(b, n.l)
	b.write(" " + n.op + " ")
	wrapIfCompound(b, n.r)
}

type isNullNode struct {
	n   node
	not bool
}

func (n isNullNode) render(b *builder) {
	wrapIfCompound(b, n.n)
	if n.not {
		b.write(" IS NOT NULL")
	} else {
		b.write(" IS NULL")
	}
}

type logicNode struct {
	op    string // "AND" or "OR"
	parts []node
}

func (n logicNode) render(b *builder) { renderLogic(b, n.op, n.parts) }

// renderLogic writes parts joined by op; a nested node of the other operator
// is parenthesised.
func renderLogic(b *builder, op string, parts []node) {
	for i, p := range parts {
		if i > 0 {
			b.write(" ")
			b.write(op)
			b.write(" ")
		}
		renderLogicPart(b, op, p)
	}
}

func renderLogicPart(b *builder, op string, p node) {
	// Classify through the transparent wrappers: a wrapped opposite-
	// operator part (NotNull(Or(...)) below PG19, an ArgT pin) renders
	// bare, so it needs the parentheses its wrapper hides.
	if l, ok := unwrapTransparentWrapper(b.version, p).(logicNode); ok && l.op != op {
		b.write("(")
		p.render(b)
		b.write(")")
	} else {
		p.render(b)
	}
}

// renderAndBegin reports whether And(ps...) would be a present predicate.
func renderAndBegin(ps []Pred) bool {
	for _, p := range ps {
		if p.valid() {
			return true
		}
	}
	return false
}

// renderAnd writes And(ps...) without building the combined node: the same
// text, no allocation. A single present predicate is written as it is.
func renderAnd(b *builder, ps []Pred) {
	n := 0
	var only node
	for _, p := range ps {
		if p.valid() {
			n++
			only = p.n
		}
	}
	if n == 1 {
		only.render(b)
		return
	}
	first := true
	for _, p := range ps {
		if !p.valid() {
			continue
		}
		if !first {
			b.write(" AND ")
		}
		first = false
		renderLogicPart(b, "AND", p.n)
	}
}

type notNode struct{ n node }

func (n notNode) render(b *builder) {
	b.write("NOT (")
	n.n.render(b)
	b.write(")")
}

type anyNode struct {
	l   node
	arr any
}

func (n anyNode) render(b *builder) {
	wrapIfCompound(b, n.l)
	b.write(" = ANY(")
	b.arg(n.arr)
	b.write(")")
}

type notAllNode struct {
	l   node
	arr any
}

func (n notAllNode) render(b *builder) {
	wrapIfCompound(b, n.l)
	b.write(" <> ALL(")
	b.arg(n.arr)
	b.write(")")
}

type likeNode struct {
	l       node
	op      string // "LIKE" or "ILIKE"
	pattern string
}

func (n likeNode) render(b *builder) {
	wrapIfCompound(b, n.l)
	b.write(" " + n.op + " ")
	b.arg(n.pattern)
}

type fnNode struct {
	name string // constant function name from this package
	args []node
}

func (n fnNode) render(b *builder) {
	b.write(n.name)
	b.write("(")
	for i, a := range n.args {
		if i > 0 {
			b.write(", ")
		}
		if isTypedNil(a) {
			b.fail(fmt.Errorf("%w: empty argument in %s()", ErrShape, n.name))
			return
		}
		a.render(b)
	}
	b.write(")")
}

type existsNode struct{ q Query }

func (n existsNode) render(b *builder) {
	if isTypedNil(n.q) {
		b.fail(fmt.Errorf("%w: Exists has nil query", ErrShape))
		return
	}
	b.write("EXISTS (")
	n.q.render(b)
	b.write(")")
}

type inSelectNode struct {
	l node
	q Query
}

func (n inSelectNode) render(b *builder) {
	if !checkOneColSubquery(b, n.q, "InSelect") {
		return
	}
	wrapIfCompound(b, n.l)
	b.write(" IN (")
	n.q.render(b)
	b.write(")")
}

// ---------------------------------------------------------------------------
// Operands, expressions, predicates
// ---------------------------------------------------------------------------

// Operand is a typed value expression: a column, an expression or a Param.
// Aggregates are deliberately not Operands, so they cannot be used where
// PostgreSQL forbids them (WHERE, JOIN conditions, arguments of aggregates).
type Operand[T any] interface {
	exprNode() node
	typ() T
}

// Value is any expression, whatever its type; used by GROUP BY and DISTINCT ON.
type Value interface{ valueNode() node }

// Selectable can appear in a SELECT list.
type Selectable interface{ selectNode() selectItem }

// ReturningItem can appear in a RETURNING list. It is a superset of
// Selectable: OLD and NEW references are accepted here and nowhere else.
type ReturningItem interface{ returningNode() selectItem }

// ColItem is an item accepted by both SELECT and RETURNING (columns, scalar
// expressions and their .As aliases). Aggregates and OLD/NEW references do not
// implement it.
type ColItem interface {
	Selectable
	ReturningItem
}

// ColList holds a fixed list of ColItems usable in both Select and Returning
// without type assertions or per-query allocations.
type ColList struct {
	sel []Selectable
	ret []ReturningItem
}

// Cols builds a reusable ColList for SELECT and RETURNING.
func Cols(items ...ColItem) ColList {
	sel := make([]Selectable, len(items))
	ret := make([]ReturningItem, len(items))
	for i, it := range items {
		sel[i] = it
		ret[i] = it
	}
	return ColList{sel: sel, ret: ret}
}

// Select returns the items for q.Select(cols.Select()...).
func (c ColList) Select() []Selectable { return c.sel[:len(c.sel):len(c.sel)] }

// Returning returns the items for stmt.Returning(cols.Returning()...).
func (c ColList) Returning() []ReturningItem { return c.ret[:len(c.ret):len(c.ret)] }

// Len reports how many items the list holds.
func (c ColList) Len() int { return len(c.sel) }

type selectItem struct {
	n     node
	alias string
}

// name is the output column name: the alias, or the column's own name.
func (s selectItem) name() string {
	if s.alias != "" {
		return s.alias
	}
	if c, ok := s.n.(colRef); ok {
		return c.name
	}
	return ""
}

func (s selectItem) render(b *builder) {
	if isTypedNil(s.n) {
		b.fail(fmt.Errorf("%w: empty expression in SELECT or RETURNING", ErrShape))
		return
	}
	s.n.render(b)
	if s.alias != "" {
		b.write(" AS ")
		b.ident(s.alias)
	}
}

// Expr is a typed scalar expression. T is the Go type of the value; a
// nullable expression has T = qt.Null[X]. Derived expressions follow the
// "safe by default" rule: they are typed nullable unless they cannot be NULL.
type Expr[T any] struct{ n node }

func (e Expr[T]) exprNode() node            { return e.n }
func (Expr[T]) typ() (z T)                  { return }
func (e Expr[T]) valueNode() node           { return e.n }
func (e Expr[T]) selectNode() selectItem    { return selectItem{n: e.n} }
func (e Expr[T]) returningNode() selectItem { return selectItem{n: e.n} }
func (e Expr[T]) As(alias string) Named[T]  { return Named[T]{selectItem{e.n, alias}} }
func (e Expr[T]) outName() string {
	if c, ok := e.n.(colRef); ok {
		return c.name
	}
	return ""
}

func (e Expr[T]) colName() string {
	if c, ok := e.n.(colRef); ok {
		return c.name
	}
	return ""
}

// Eq compares with =. A nullable value that holds NULL (qt.None) renders
// IS NULL, as In does: "= NULL" is never true and would silently match nothing.
func (e Expr[T]) Eq(v T) Pred {
	l := reqNode(e.n, "Eq")
	if isNullArg(v) {
		return Pred{isNullNode{n: l}}
	}
	return Pred{cmpNode{l: l, op: "=", r: clonedArgNode(v)}}
}
func isStaticNullNode(n node) bool {
	switch x := n.(type) {
	case typedArgNode:
		return isNullArg(x.v)
	case argNode:
		return isNullArg(x.v)
	}
	return false
}

func (e Expr[T]) EqX(o Operand[T]) Pred {
	l, r := reqNode(e.n, "EqX"), operandNode(o)
	if isStaticNullNode(r) {
		return Pred{isNullNode{n: l}}
	}
	return Pred{cmpNode{l: l, op: "=", r: r}}
}

// Ne is the opposite: a NULL value renders IS NOT NULL.
func (e Expr[T]) Ne(v T) Pred {
	l := reqNode(e.n, "Ne")
	if isNullArg(v) {
		return Pred{isNullNode{n: l, not: true}}
	}
	return Pred{cmpNode{l: l, op: "<>", r: clonedArgNode(v)}}
}
func (e Expr[T]) NeX(o Operand[T]) Pred {
	l, r := reqNode(e.n, "NeX"), operandNode(o)
	if isStaticNullNode(r) {
		return Pred{isNullNode{n: l, not: true}}
	}
	return Pred{cmpNode{l: l, op: "<>", r: r}}
}
func (e Expr[T]) IsNull() Pred    { return Pred{isNullNode{n: reqNode(e.n, "IsNull")}} }
func (e Expr[T]) IsNotNull() Pred { return Pred{isNullNode{n: reqNode(e.n, "IsNotNull"), not: true}} }
func (e Expr[T]) Asc() OrderTerm  { return OrderTerm{n: reqNode(e.n, "Asc")} }
func (e Expr[T]) Desc() OrderTerm { return OrderTerm{n: reqNode(e.n, "Desc"), desc: true} }

// In renders "= ANY($1)" with one array parameter, so the statement shape
// does not change with the number of values.
//
// For a nullable element type (qt.Null[T]) a None element means NULL and is
// matched with IS NULL: In(Some("a"), None) is (col = ANY($1) OR col IS NULL).
// SQL's own "= NULL" never matches, so passing the NULL inside the array would
// silently find nothing.
func (e Expr[T]) In(vs ...T) Pred {
	l := reqNode(e.n, "In")
	if len(vs) == 0 {
		return Pred{falseNode{}}
	}
	// The variadic slice may share its backing array with the caller
	// (Expr.In(vals...)), and the predicate keeps it until render time.
	vs = cloneSlice(vs)
	if keep, ok := splitNullElems(vs); ok {
		isNull := Pred{isNullNode{n: l}}
		if len(keep) == 0 {
			return isNull
		}
		return Or(Pred{anyNode{l: l, arr: keep}}, isNull)
	}
	return Pred{anyNode{l: l, arr: vs}}
}

// isNullArg reports whether v is a nullable value (qt.Null[T] and the like)
// that currently holds NULL. Eq and Ne then render IS NULL / IS NOT NULL, as
// In does, because "= NULL" is never true and would silently match nothing.
func isNullArg(v any) bool {
	if v == nil {
		return true
	}
	switch x := v.(type) {
	case argValuer:
		// normalizeArg may hand back a typed nil (qt.Some[[]byte](nil)
		// unwraps to a nil slice), which == nil does not catch.
		return isTypedNil(normalizeArg(x))
	case qt.RangeReader:
		return x.RangeIsNull()
	case qt.MultirangeReader:
		return x.MultirangeIsNull()
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map:
		return rv.IsNil()
	}
	return false
}

// splitNullElems separates the NULL elements of a slice of nullable values
// (qt.Null[T], qt.Range[T], qt.Multirange[T], pointer, slice and map types).
// ok is false when there is nothing to separate: the elements are not of a
// nullable type, or none is NULL.
func splitNullElems[T any](vs []T) (keep []T, ok bool) {
	nullable := false
	switch any(vs[0]).(type) {
	case argValuer, qt.RangeReader, qt.MultirangeReader:
		nullable = true
	default:
		k := reflect.TypeFor[T]().Kind()
		nullable = k == reflect.Pointer || k == reflect.Interface || k == reflect.Slice || k == reflect.Map
	}
	if !nullable {
		return nil, false
	}
	// First pass: check whether any element is NULL; if none are, avoid
	// allocating the keep slice at all.
	hasNull := false
	for _, v := range vs {
		if isNullArg(v) {
			hasNull = true
			break
		}
	}
	if !hasNull {
		return nil, false
	}
	// Second pass: collect the non-NULL elements.
	for _, v := range vs {
		if !isNullArg(v) {
			keep = append(keep, v)
		}
	}
	return keep, true
}

// Any is In for a slice you already hold: = ANY($1) with the slice as the one
// array parameter. An empty slice is constant false, as with In.
func (e Expr[T]) Any(vs []T) Pred { return e.In(vs...) }

// NotAll renders "<> ALL($1)": true when the value differs from every element.
// An empty slice is TRUE, not an absent predicate: "differs from every one of
// none" holds, and the statement shape stays explicit.
//
// For a nullable element type a None element means NULL: the value must also
// not be NULL. NotAll([]qt.Null[string]{Some("a"), None}) is
// (col <> ALL($1) AND col IS NOT NULL); with SQL's own rules a NULL inside the
// list would make the predicate never true.
func (e Expr[T]) NotAll(vs []T) Pred {
	l := reqNode(e.n, "NotAll")
	if len(vs) == 0 {
		return Pred{trueNode{}}
	}
	// See In: the predicate must not alias the caller's backing array.
	vs = cloneSlice(vs)
	if keep, ok := splitNullElems(vs); ok {
		notNull := Pred{isNullNode{n: l, not: true}}
		if len(keep) == 0 {
			return notNull
		}
		return And(Pred{notAllNode{l: l, arr: keep}}, notNull)
	}
	return Pred{notAllNode{l: l, arr: vs}}
}

// EqIf drops the predicate when the option is unset.
func (e Expr[T]) EqIf(o qt.Opt[T]) Pred {
	if !o.Set {
		return Pred{}
	}
	return e.Eq(o.V)
}

// Named is a typed expression with a result name. Because it keeps its type,
// it can later be referenced from a subquery or CTE with Ref, which is how
// derived tables get typed columns without any string typing.
type Named[T any] struct{ it selectItem }

func (a Named[T]) selectNode() selectItem    { return a.it }
func (a Named[T]) returningNode() selectItem { return a.it }
func (a Named[T]) outName() string           { return a.it.alias }
func (a Named[T]) colName() string {
	if c, ok := a.it.n.(colRef); ok {
		return c.name
	}
	return ""
}
func (Named[T]) typ() (z T) { return }

// ReturningExpr is an OLD or NEW reference (PostgreSQL 18). Only RETURNING
// accepts it, so using one in WHERE or SELECT does not compile.
type ReturningExpr[T any] struct{ n node }

func (r ReturningExpr[T]) returningNode() selectItem { return selectItem{n: r.n} }
func (r ReturningExpr[T]) As(alias string) NamedReturning[T] {
	return NamedReturning[T]{selectItem{r.n, alias}}
}

// NamedReturning is a named OLD or NEW reference.
type NamedReturning[T any] struct{ it selectItem }

func (a NamedReturning[T]) returningNode() selectItem { return a.it }

// Pred is a boolean condition usable in WHERE, ON and HAVING. The zero Pred
// is "absent" and is dropped, which is how dynamic filters work.
type Pred struct{ n node }

func (p Pred) valid() bool      { return !isTypedNil(p.n) }
func (p Pred) havingNode() node { return p.n }
func (p Pred) And(q Pred) Pred  { return And(p, q) }
func (p Pred) Or(q Pred) Pred   { return Or(p, q) }

// HavingCond is accepted by HAVING: ordinary predicates and aggregate ones.
type HavingCond interface{ havingNode() node }

// AggPred is a condition over an aggregate. It is accepted by HAVING only.
type AggPred struct{ n node }

func (p AggPred) havingNode() node { return p.n }

func combine(op string, ps []Pred) Pred {
	var parts []node
	for _, p := range ps {
		if p.valid() {
			parts = append(parts, p.n)
		}
	}
	switch len(parts) {
	case 0:
		return Pred{}
	case 1:
		return Pred{parts[0]}
	}
	return Pred{logicNode{op: op, parts: parts}}
}

// And joins predicates; absent ones are skipped.
func And(ps ...Pred) Pred { return combine("AND", ps) }

// Or joins predicates; absent ones are skipped.
func Or(ps ...Pred) Pred { return combine("OR", ps) }

// Not negates a predicate. Not of an absent predicate is absent.
func Not(p Pred) Pred {
	if !p.valid() {
		return Pred{}
	}
	return Pred{notNode{p.n}}
}

// If keeps p only when cond is true.
func If(cond bool, p Pred) Pred {
	if cond {
		return p
	}
	return Pred{}
}

// Exists renders EXISTS (subquery). The subquery may refer to outer tables.
func Exists(q Query) Pred { return Pred{existsNode{q}} }

// InSelect renders "expr IN (subquery)".
func InSelect[T any](e Expr[T], q Query) Pred {
	return Pred{inSelectNode{l: reqNode(e.n, "InSelect"), q: q}}
}

// ---------------------------------------------------------------------------
// Ordering
// ---------------------------------------------------------------------------

// OrderTerm is one ORDER BY item.
type OrderTerm struct {
	n     node
	desc  bool
	nulls string
}

// Asc and Desc set the direction explicitly (ByName returns an OrderTerm).
func (o OrderTerm) Asc() OrderTerm  { o.desc = false; return o }
func (o OrderTerm) Desc() OrderTerm { o.desc = true; return o }

// NullsFirst places NULLs first.
func (o OrderTerm) NullsFirst() OrderTerm { o.nulls = " NULLS FIRST"; return o }

// NullsLast places NULLs last.
func (o OrderTerm) NullsLast() OrderTerm { o.nulls = " NULLS LAST"; return o }

func (o OrderTerm) render(b *builder) {
	if isTypedNil(o.n) {
		b.fail(fmt.Errorf("%w: empty OrderTerm", ErrShape))
		return
	}
	o.n.render(b)
	if o.desc {
		b.write(" DESC")
	}
	b.write(o.nulls)
}

// ---------------------------------------------------------------------------
// Column families
// ---------------------------------------------------------------------------

// Assignment sets a column in INSERT, UPDATE or ON CONFLICT DO UPDATE.
type Assignment struct {
	col    colRef
	target node // nil: the column itself; else the lvalue (a subscript)
	val    node
	skip   bool // from ToIf with an unset option: left out when the statement is built
}

// renderAssign writes "<target> = <value>": the column, or the subscripted
// element/slice the assignment names.
func (a Assignment) renderAssign(b *builder) {
	if a.target == nil {
		b.ident(a.col.name)
	} else {
		a.target.render(b)
	}
	b.write(" = ")
	reqNode(a.val, "assignment").render(b)
}

// trackAssign enforces PostgreSQL's rule for a repeated assignment target: a
// column may be assigned once as a whole, or several times by subscript, but
// the two cannot mix ("multiple assignments to same column").
func trackAssign(whole, touched map[string]bool, a Assignment) bool {
	col := a.col.name
	if a.target == nil {
		if touched[col] {
			return false
		}
		whole[col] = true
	} else if whole[col] {
		return false
	}
	touched[col] = true
	return true
}

type colOps[T any] struct{ ref colRef }

func (c colOps[T]) columnRef() colRef           { return c.ref }
func (c colOps[T]) To(v T) Assignment           { return Assignment{col: c.ref, val: clonedArgNode(v)} }
func (c colOps[T]) ToX(o Operand[T]) Assignment { return Assignment{col: c.ref, val: operandNode(o)} }
func (c colOps[T]) ToDefault() Assignment       { return Assignment{col: c.ref, val: defaultNode{}} }

// ToNull assigns NULL: `SET nickname = NULL`, or a NULL in an INSERT row. It
// is the short form of To(qt.None[T]()) and also covers the nullable columns
// that are not a qt.Null: an array, a bytea, a range. Go cannot reserve a
// method for some type arguments, so ToNull compiles on a NOT NULL column too;
// the server then answers 23502 at run time, and the analyzer reports it
// beforehand (V030).
func (c colOps[T]) ToNull() Assignment { return Assignment{col: c.ref, val: nullNode{}} }

// ToIf assigns the value of an option and leaves the assignment out when the
// option is unset: no column in an INSERT (the column takes its DEFAULT), no
// SET in an UPDATE (the column is not touched). It is the inline form of a
// generated patch, for a body whose fields may be absent:
//
//	q.InsertInto(Users).Row(Users.Email.To(r.Email), Users.Tier.ToIf(r.Tier))
//	q.Update(Users).Set(Users.Email.ToIf(p.Email), Users.Nickname.ToIf(p.Nickname))
//
// With a nullable column, the option holds a qt.Null: Opt[Null[string]] is
// "absent", "NULL" or "a value". Every combination of present columns is a
// different statement shape, and the shape cache stores each one: with n
// optional columns there can be 2^n shapes (watch ShapeCache.OnThrash). A
// required column (NOT NULL without default) assigned with ToIf can disappear;
// the renderer reports it as it does for a missing column, and the analyzer
// (V008) reports it. If every assignment of an UPDATE is left out, the
// statement has no SET and does not render. In a multi-row INSERT every row
// must keep the same columns, so rows that differ in which options are set
// do not render: use ToOrDefault.
func (c colOps[T]) ToIf(o qt.Opt[T]) Assignment {
	return Assignment{col: c.ref, val: clonedArgNode(o.V), skip: !o.Set}
}

// ToOrDefault assigns the value of an option, or DEFAULT when it is unset. It
// is for INSERT: the column is always in the list, so the rows of a multi-row
// insert keep the same columns whatever each row's options hold (the SQL text
// still differs between a value and DEFAULT, so the shape count is the same as
// with ToIf). In an UPDATE it would reset the column to its default, which is
// almost never what an absent field means; use ToIf there. The result is a
// DefaultingAssignment, which InsertQuery.Row and NotMatchedBuilder.ThenInsert
// accept and Set, DoUpdate and ThenUpdate do not: that mistake does not compile.
func (c colOps[T]) ToOrDefault(o qt.Opt[T]) DefaultingAssignment {
	if !o.Set {
		return DefaultingAssignment{Assignment{col: c.ref, val: defaultNode{}}}
	}
	return DefaultingAssignment{Assignment{col: c.ref, val: clonedArgNode(o.V)}}
}

// DefaultingAssignment is the result of ToOrDefault: an assignment that writes
// DEFAULT when its option is unset. It can only go where a new row is written
// (Row, ThenInsert), never in a SET list, where DEFAULT would silently reset
// the column.
type DefaultingAssignment struct{ a Assignment }

// Assignment returns the underlying Assignment so callers can include
// ToOrDefault values in custom RowAssigner slices (such as pgxexec.InsertMany
// and InsertManyReturning).
func (d DefaultingAssignment) Assignment() Assignment { return d.a }

// RowValue is what a row of values accepts: an Assignment or a
// DefaultingAssignment.
type RowValue interface{ rowAssignment() Assignment }

func (a Assignment) rowAssignment() Assignment           { return a }
func (d DefaultingAssignment) rowAssignment() Assignment { return d.a }

// rowAssignments flattens row values, dropping the ToIf assignments left out
// and nil values, which render as an empty row.
func rowAssignments(vs []RowValue) []Assignment {
	as := make([]Assignment, 0, len(vs))
	for _, v := range vs {
		if isTypedNil(v) {
			continue
		}
		as = append(as, v.rowAssignment())
	}
	return live(as)
}

// live drops the assignments that ToIf left out. The slice is returned as it
// is when nothing was dropped.
func live(as []Assignment) []Assignment {
	n := 0
	for _, a := range as {
		if a.skip {
			n++
		}
	}
	if n == 0 {
		return as
	}
	out := make([]Assignment, 0, len(as)-n)
	for _, a := range as {
		if !a.skip {
			out = append(out, a)
		}
	}
	return out
}

func (c colOps[T]) Excluded() Expr[T] { return Expr[T]{excludedNode{c.ref.name}} }

// Old: Requires PostgreSQL 18.
func (c colOps[T]) Old() ReturningExpr[T] { return ReturningExpr[T]{oldNewNode{"old", c.ref.name}} }

// New: Requires PostgreSQL 18.
func (c colOps[T]) New() ReturningExpr[T] { return ReturningExpr[T]{oldNewNode{"new", c.ref.name}} }

// Col is a column of any type with equality, null tests, ordering and
// assignment.
type Col[T any] struct {
	Expr[T]
	colOps[T]
}

// NewCol is used by generated code.
func NewCol[T any](t TableRef, name string) Col[T] {
	r := newColRef(t, name)
	return Col[T]{Expr[T]{r}, colOps[T]{r}}
}

// Num is the set of numeric Go types, nullable or not.
type Num interface {
	~int16 | ~int32 | ~int64 | ~float32 | ~float64 |
		qt.Null[int16] | qt.Null[int32] | qt.Null[int64] | qt.Null[float32] | qt.Null[float64]
}

// NumBase is the non-null numeric types.
type NumBase interface {
	~int16 | ~int32 | ~int64 | ~float32 | ~float64
}

// Text is the set of text Go types, nullable or not.
type Text interface{ ~string | qt.Null[string] }

// TimeT is the set of timestamp Go types, nullable or not.
type TimeT interface {
	time.Time | qt.LocalTime | qt.Timestamptz |
		qt.Null[time.Time] | qt.Null[qt.LocalTime] | qt.Null[qt.Timestamptz]
}

// DateT is the set of SQL date Go types, nullable or not.
type DateT interface {
	qt.Date | time.Time | qt.Null[qt.Date] | qt.Null[time.Time]
}

// ClockT is the set of time-of-day Go types, nullable or not.
type ClockT interface {
	qt.TimeOfDay | qt.TimeTZ | qt.Null[qt.TimeOfDay] | qt.Null[qt.TimeTZ]
}

// TemporalT is any date, time-of-day, or timestamp Go type accepted by EXTRACT.
type TemporalT interface {
	TimeT | qt.Date | qt.Null[qt.Date] | ClockT
}

func ordCmp(l node, op string, r node) Pred {
	return Pred{cmpNode{l: reqNode(l, op), op: op, r: reqNode(r, op)}}
}

// NumExpr is a numeric expression.
type NumExpr[T Num] struct{ Expr[T] }

func (e NumExpr[T]) Gt(v T) Pred           { return ordCmp(e.n, ">", argNode{v}) }
func (e NumExpr[T]) GtX(o Operand[T]) Pred { return ordCmp(e.n, ">", operandNode(o)) }
func (e NumExpr[T]) Gte(v T) Pred          { return ordCmp(e.n, ">=", argNode{v}) }
func (e NumExpr[T]) Lt(v T) Pred           { return ordCmp(e.n, "<", argNode{v}) }
func (e NumExpr[T]) LtX(o Operand[T]) Pred { return ordCmp(e.n, "<", operandNode(o)) }
func (e NumExpr[T]) Lte(v T) Pred          { return ordCmp(e.n, "<=", argNode{v}) }
func (e NumExpr[T]) Between(lo, hi T) Pred {
	return And(e.Gte(lo), e.Lte(hi))
}
func (e NumExpr[T]) arith(op string, r node) NumExpr[T] {
	return NumExpr[T]{Expr[T]{cmpNode{l: reqNode(e.n, op), op: op, r: reqNode(r, op), arith: true}}}
}
func (e NumExpr[T]) Add(v T) NumExpr[T]           { return e.arith("+", argNode{v}) }
func (e NumExpr[T]) AddX(o Operand[T]) NumExpr[T] { return e.arith("+", operandNode(o)) }
func (e NumExpr[T]) Sub(v T) NumExpr[T]           { return e.arith("-", argNode{v}) }
func (e NumExpr[T]) SubX(o Operand[T]) NumExpr[T] { return e.arith("-", operandNode(o)) }
func (e NumExpr[T]) Mul(v T) NumExpr[T]           { return e.arith("*", argNode{v}) }
func (e NumExpr[T]) Div(v T) NumExpr[T]           { return e.arith("/", argNode{v}) }

// NumCol is a numeric column.
type NumCol[T Num] struct {
	NumExpr[T]
	colOps[T]
}

// NewNumCol is used by generated code.
func NewNumCol[T Num](t TableRef, name string) NumCol[T] {
	r := newColRef(t, name)
	return NumCol[T]{NumExpr[T]{Expr[T]{r}}, colOps[T]{r}}
}

// TextExpr is a text expression.
type TextExpr[T Text] struct{ Expr[T] }

func (e TextExpr[T]) Gt(v T) Pred  { return ordCmp(e.n, ">", argNode{v}) }
func (e TextExpr[T]) Gte(v T) Pred { return ordCmp(e.n, ">=", argNode{v}) }
func (e TextExpr[T]) Lt(v T) Pred  { return ordCmp(e.n, "<", argNode{v}) }
func (e TextExpr[T]) Lte(v T) Pred { return ordCmp(e.n, "<=", argNode{v}) }

// Like matches a pattern the caller wrote on purpose, metacharacters included.
func (e TextExpr[T]) Like(pattern string) Pred {
	return Pred{likeNode{reqNode(e.n, "LIKE"), "LIKE", pattern}}
}
func (e TextExpr[T]) ILike(pattern string) Pred {
	return Pred{likeNode{reqNode(e.n, "ILIKE"), "ILIKE", pattern}}
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// Contains matches s as a literal substring: %, _ and \ in s are escaped.
func (e TextExpr[T]) Contains(s string) Pred {
	return Pred{likeNode{reqNode(e.n, "Contains"), "LIKE", "%" + likeEscaper.Replace(s) + "%"}}
}

// ContainsFold is Contains, ignoring case.
func (e TextExpr[T]) ContainsFold(s string) Pred {
	return Pred{likeNode{reqNode(e.n, "ContainsFold"), "ILIKE", "%" + likeEscaper.Replace(s) + "%"}}
}

// HasPrefix matches s as a literal prefix.
func (e TextExpr[T]) HasPrefix(s string) Pred {
	return Pred{likeNode{reqNode(e.n, "HasPrefix"), "LIKE", likeEscaper.Replace(s) + "%"}}
}

func (e TextExpr[T]) Lower() TextExpr[T] {
	return TextExpr[T]{Expr[T]{fnNode{"lower", []node{reqNode(e.n, "lower")}}}}
}
func (e TextExpr[T]) Upper() TextExpr[T] {
	return TextExpr[T]{Expr[T]{fnNode{"upper", []node{reqNode(e.n, "upper")}}}}
}

// TextCol is a text column.
type TextCol[T Text] struct {
	TextExpr[T]
	colOps[T]
}

// NewTextCol is used by generated code.
func NewTextCol[T Text](t TableRef, name string) TextCol[T] {
	r := newColRef(t, name)
	return TextCol[T]{TextExpr[T]{Expr[T]{r}}, colOps[T]{r}}
}

// TimeExpr is a timestamp expression.
type TimeExpr[T TimeT] struct{ Expr[T] }

func (e TimeExpr[T]) Gt(v T) Pred  { return ordCmp(e.n, ">", argNode{v}) }
func (e TimeExpr[T]) Gte(v T) Pred { return ordCmp(e.n, ">=", argNode{v}) }
func (e TimeExpr[T]) Lt(v T) Pred  { return ordCmp(e.n, "<", argNode{v}) }
func (e TimeExpr[T]) Lte(v T) Pred { return ordCmp(e.n, "<=", argNode{v}) }

// GtX, GteX, LtX and LteX compare with another expression of the same type,
// such as a column or Now().
func (e TimeExpr[T]) GtX(o Operand[T]) Pred  { return ordCmp(e.n, ">", operandNode(o)) }
func (e TimeExpr[T]) GteX(o Operand[T]) Pred { return ordCmp(e.n, ">=", operandNode(o)) }
func (e TimeExpr[T]) LtX(o Operand[T]) Pred  { return ordCmp(e.n, "<", operandNode(o)) }
func (e TimeExpr[T]) LteX(o Operand[T]) Pred { return ordCmp(e.n, "<=", operandNode(o)) }
func (e TimeExpr[T]) Between(lo, hi T) Pred {
	return And(e.Gte(lo), e.Lte(hi))
}

// TimeCol is a timestamp column.
type TimeCol[T TimeT] struct {
	TimeExpr[T]
	colOps[T]
}

// NewTimeCol is used by generated code.
func NewTimeCol[T TimeT](t TableRef, name string) TimeCol[T] {
	r := newColRef(t, name)
	return TimeCol[T]{TimeExpr[T]{Expr[T]{r}}, colOps[T]{r}}
}

// NowTZ is now() typed as qt.Timestamptz, for columns generated with
// `timestamptz: qt`: valid_until > NowTZ() compares like for like.
func NowTZ() TimeExpr[qt.Timestamptz] {
	return TimeExpr[qt.Timestamptz]{Expr[qt.Timestamptz]{fnNode{"now", nil}}}
}

// Now is now().
func Now() TimeExpr[time.Time] { return TimeExpr[time.Time]{Expr[time.Time]{fnNode{"now", nil}}} }

// DateExpr is a SQL date expression.
type DateExpr[T DateT] struct{ Expr[T] }

func (e DateExpr[T]) Gt(v T) Pred            { return ordCmp(e.n, ">", argNode{v}) }
func (e DateExpr[T]) Gte(v T) Pred           { return ordCmp(e.n, ">=", argNode{v}) }
func (e DateExpr[T]) Lt(v T) Pred            { return ordCmp(e.n, "<", argNode{v}) }
func (e DateExpr[T]) Lte(v T) Pred           { return ordCmp(e.n, "<=", argNode{v}) }
func (e DateExpr[T]) GtX(o Operand[T]) Pred  { return ordCmp(e.n, ">", operandNode(o)) }
func (e DateExpr[T]) GteX(o Operand[T]) Pred { return ordCmp(e.n, ">=", operandNode(o)) }
func (e DateExpr[T]) LtX(o Operand[T]) Pred  { return ordCmp(e.n, "<", operandNode(o)) }
func (e DateExpr[T]) LteX(o Operand[T]) Pred { return ordCmp(e.n, "<=", operandNode(o)) }
func (e DateExpr[T]) Between(lo, hi T) Pred {
	return And(e.Gte(lo), e.Lte(hi))
}

// DateCol is a date column.
type DateCol[T DateT] struct {
	DateExpr[T]
	colOps[T]
}

// NewDateCol is used by generated code.
func NewDateCol[T DateT](t TableRef, name string) DateCol[T] {
	r := newColRef(t, name)
	return DateCol[T]{DateExpr[T]{Expr[T]{r}}, colOps[T]{r}}
}

// ClockExpr is a SQL time or timetz expression.
type ClockExpr[T ClockT] struct{ Expr[T] }

func (e ClockExpr[T]) Gt(v T) Pred            { return ordCmp(e.n, ">", argNode{v}) }
func (e ClockExpr[T]) Gte(v T) Pred           { return ordCmp(e.n, ">=", argNode{v}) }
func (e ClockExpr[T]) Lt(v T) Pred            { return ordCmp(e.n, "<", argNode{v}) }
func (e ClockExpr[T]) Lte(v T) Pred           { return ordCmp(e.n, "<=", argNode{v}) }
func (e ClockExpr[T]) GtX(o Operand[T]) Pred  { return ordCmp(e.n, ">", operandNode(o)) }
func (e ClockExpr[T]) GteX(o Operand[T]) Pred { return ordCmp(e.n, ">=", operandNode(o)) }
func (e ClockExpr[T]) LtX(o Operand[T]) Pred  { return ordCmp(e.n, "<", operandNode(o)) }
func (e ClockExpr[T]) LteX(o Operand[T]) Pred { return ordCmp(e.n, "<=", operandNode(o)) }
func (e ClockExpr[T]) Between(lo, hi T) Pred {
	return And(e.Gte(lo), e.Lte(hi))
}
