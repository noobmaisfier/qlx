package qlx

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"time"
	"uuid"

	"github.com/noobmaisfier/qlx/qt"
)

// ---------------------------------------------------------------------------
// Small nodes
// ---------------------------------------------------------------------------

type trueNode struct{}

func (trueNode) render(b *builder) { b.write("TRUE") }

// True and False are constant predicates (for example the ON condition of a
// LATERAL join).
var (
	True  = Pred{trueNode{}}
	False = Pred{falseNode{}}
)

func valNode(v Value) node {
	if isTypedNil(v) {
		return failNode{fmt.Errorf("%w: nil value argument", ErrShape)}
	}
	if n := v.valueNode(); !isTypedNil(n) {
		return n
	}
	return failNode{fmt.Errorf("%w: empty expression argument", ErrShape)}
}

func operandNode[T any](o Operand[T]) node {
	if isTypedNil(o) {
		return failNode{fmt.Errorf("%w: nil operand", ErrShape)}
	}
	if n := o.exprNode(); !isTypedNil(n) {
		return n
	}
	return failNode{fmt.Errorf("%w: empty expression operand", ErrShape)}
}

func reqNode(n node, what string) node {
	if isTypedNil(n) {
		return failNode{fmt.Errorf("%w: %s on empty expression", ErrShape, what)}
	}
	return n
}

// clonedArgNode captures a value argument, snapshotting it with cloneArg
// (deep for qt composite types; see cloneArg) so later caller mutation cannot
// change an already-built expression before it renders. builder.arg also
// clones at render time; this closes the window between construction and
// render.
func clonedArgNode(v any) argNode { return argNode{cloneArg(v)} }

func clonedTypedArgNode(v any) typedArgNode { return typedArgNode{cloneArg(v)} }

func (a Named[T]) valueNode() node { return a.it.n }

type typedArgNode struct{ v any }

func (n typedArgNode) render(b *builder) { b.typedArg(n.v) }

// Val binds a Go value as a typed expression, casting the placeholder to the
// value's PostgreSQL type so the server never has to guess it.
func Val[T any](v T) Expr[T] { return Expr[T]{clonedTypedArgNode(v)} }

type castedArgNode struct {
	v   any
	typ string // constant type name from this package
}

func (n castedArgNode) render(b *builder) {
	b.arg(n.v)
	b.write("::" + n.typ)
}

// ---------------------------------------------------------------------------
// Boolean expressions
// ---------------------------------------------------------------------------

// BoolExpr is a boolean value expression.
type BoolExpr struct{ Expr[bool] }

// Test turns a predicate into a boolean value, for SELECT lists.
func Test(p Pred) BoolExpr {
	if !p.valid() {
		return BoolExpr{Expr[bool]{failNode{fmt.Errorf("%w: absent predicate used as a value", ErrShape)}}}
	}
	return BoolExpr{Expr[bool]{p.n}}
}

// Pred uses the boolean as a condition.
func (e BoolExpr) Pred() Pred    { return Pred{e.n} }
func (e BoolExpr) IsTrue() Pred  { return Pred{boolTestNode{reqNode(e.n, "IS TRUE"), "IS TRUE"}} }
func (e BoolExpr) IsFalse() Pred { return Pred{boolTestNode{reqNode(e.n, "IS FALSE"), "IS FALSE"}} }
func (e BoolExpr) IsUnknown() Pred {
	return Pred{boolTestNode{reqNode(e.n, "IS UNKNOWN"), "IS UNKNOWN"}}
}
func (e BoolExpr) Not() BoolExpr { return BoolExpr{Expr[bool]{notNode{reqNode(e.n, "NOT")}}} }

type boolTestNode struct {
	n  node
	op string
}

func (n boolTestNode) render(b *builder) {
	wrapIfCompound(b, n.n)
	b.write(" " + n.op)
}

// BoolCol is a boolean column.
type BoolCol struct {
	BoolExpr
	colOps[bool]
}

// NewBoolCol is used by generated code.
func NewBoolCol(t TableRef, name string) BoolCol {
	r := newColRef(t, name)
	return BoolCol{BoolExpr{Expr[bool]{r}}, colOps[bool]{r}}
}

// ---------------------------------------------------------------------------
// IS DISTINCT FROM, NOT IN
// ---------------------------------------------------------------------------

// IsDistinctFrom is a NULL-safe inequality.
func (e Expr[T]) IsDistinctFrom(v T) Pred {
	return Pred{cmpNode{l: reqNode(e.n, "IS DISTINCT FROM"), op: "IS DISTINCT FROM", r: clonedArgNode(v)}}
}

// IsNotDistinctFrom is a NULL-safe equality.
func (e Expr[T]) IsNotDistinctFrom(v T) Pred {
	return Pred{cmpNode{l: reqNode(e.n, "IS NOT DISTINCT FROM"), op: "IS NOT DISTINCT FROM", r: clonedArgNode(v)}}
}

// NotIn renders "<> ALL($1)" with one array parameter. An empty list is TRUE.
// For a nullable element type a None element means NULL, matched with IS NOT NULL.
func (e Expr[T]) NotIn(vs ...T) Pred {
	return e.NotAll(vs)
}

// ---------------------------------------------------------------------------
// CASE
// ---------------------------------------------------------------------------

type caseWhen struct{ cond, then node }

type caseNode struct {
	whens []caseWhen
	els   node
}

func (n caseNode) render(b *builder) {
	if len(n.whens) == 0 {
		b.fail(fmt.Errorf("%w: CASE needs at least one When", ErrShape))
		return
	}
	b.write("CASE")
	for _, w := range n.whens {
		if w.cond == nil {
			b.fail(fmt.Errorf("%w: CASE branch has an absent condition", ErrShape))
			return
		}
		b.write(" WHEN ")
		w.cond.render(b)
		b.write(" THEN ")
		reqNode(w.then, "CASE branch").render(b)
	}
	if n.els != nil {
		b.write(" ELSE ")
		n.els.render(b)
	}
	b.write(" END")
}

// CaseBuilder builds CASE WHEN ... THEN ... END with a typed result.
type CaseBuilder[T any] struct{ n caseNode }

// Case starts a CASE expression whose branches all have type T.
func Case[T any]() CaseBuilder[T] { return CaseBuilder[T]{} }

func (c CaseBuilder[T]) add(p Pred, then node) CaseBuilder[T] {
	c.n.whens = app(c.n.whens, caseWhen{cond: p.n, then: then})
	return c
}

// When adds a branch with a constant result.
func (c CaseBuilder[T]) When(p Pred, v T) CaseBuilder[T] { return c.add(p, clonedTypedArgNode(v)) }

// WhenX adds a branch with an expression result.
func (c CaseBuilder[T]) WhenX(p Pred, o Operand[T]) CaseBuilder[T] {
	return c.add(p, operandNode(o))
}

// Else ends the CASE with a default value.
func (c CaseBuilder[T]) Else(v T) Expr[T] { c.n.els = clonedTypedArgNode(v); return Expr[T]{c.n} }

// ElseX ends the CASE with a default expression.
func (c CaseBuilder[T]) ElseX(o Operand[T]) Expr[T] {
	c.n.els = operandNode(o)
	return Expr[T]{c.n}
}

// End ends the CASE without ELSE; the result is NULL when no branch matches.
func (c CaseBuilder[T]) End() Expr[qt.Null[T]] { return Expr[qt.Null[T]]{c.n} }

// ---------------------------------------------------------------------------
// Casts and type symbols
// ---------------------------------------------------------------------------

// PgType is a PostgreSQL type tied to the Go type it maps to, so a cast
// changes the Go type of the expression in step with the SQL type.
type PgType[T any] struct {
	builtin      string
	schema, name string
	array        bool
}

// Built-in types.
var (
	PgInt2        = PgType[int16]{builtin: "int2"}
	PgInt4        = PgType[int32]{builtin: "int4"}
	PgInt8        = PgType[int64]{builtin: "int8"}
	PgFloat4      = PgType[float32]{builtin: "float4"}
	PgFloat8      = PgType[float64]{builtin: "float8"}
	PgNumeric     = PgType[qt.Numeric]{builtin: "numeric"}
	PgText        = PgType[string]{builtin: "text"}
	PgBool        = PgType[bool]{builtin: "bool"}
	PgBytea       = PgType[[]byte]{builtin: "bytea"}
	PgUUID        = PgType[uuid.UUID]{builtin: "uuid"}
	PgTimestamptz = PgType[time.Time]{builtin: "timestamptz"}
	PgTimestamp   = PgType[qt.LocalTime]{builtin: "timestamp"}
	PgDate        = PgType[qt.Date]{builtin: "date"}
	PgXML         = PgType[qt.XML]{builtin: "xml"}
	PgInterval    = PgType[qt.Interval]{builtin: "interval"}
	PgJSONB       = PgType[qt.RawJSON]{builtin: "jsonb"}
	PgJSON        = PgType[qt.RawJSON]{builtin: "json"}
	PgInet        = PgType[netip.Addr]{builtin: "inet"}
)

// NewPgType names a user-defined type (enum, composite, domain). Generated
// code uses it; the names are validated and quoted when rendered.
func NewPgType[T any](schema, name string) PgType[T] { return PgType[T]{schema: schema, name: name} }

// ArrayOf is the array type of t. (A function, because a method returning
// PgType[[]T] would instantiate itself forever.)
func ArrayOf[T any](t PgType[T]) PgType[[]T] {
	return PgType[[]T]{builtin: t.builtin, schema: t.schema, name: t.name, array: true}
}

type typeRef interface {
	renderType(b *builder)
	matchesType(pgType string) bool
}

func (t PgType[T]) matchesType(pgType string) bool {
	var name string
	switch {
	case t.builtin != "":
		name = t.builtin
	case t.schema == "" || t.schema == "pg_catalog":
		name = t.name
	default:
		return false
	}
	if name == "" {
		return false
	}
	if t.array {
		name += "[]"
	}
	return name == pgType
}

func (t PgType[T]) renderType(b *builder) {
	if t.builtin != "" {
		b.write(t.builtin)
	} else {
		if t.schema != "" {
			b.ident(t.schema)
			b.write(".")
		}
		b.ident(t.name)
	}
	if t.array {
		b.write("[]")
	}
}

type castNode struct {
	n node
	t typeRef
}

func (n castNode) render(b *builder) {
	b.write("CAST(")
	n.n.render(b)
	b.write(" AS ")
	n.t.renderType(b)
	b.write(")")
}

// Cast converts a non-null operand: CAST(x AS type).
func Cast[From, To any](o Operand[From], t PgType[To]) Expr[To] {
	return Expr[To]{castNode{operandNode(o), t}}
}

// CastN converts a nullable operand; the result is nullable too.
func CastN[From, To any](o Operand[From], t PgType[To]) Expr[qt.Null[To]] {
	return Expr[qt.Null[To]]{castNode{operandNode(o), t}}
}

// ---------------------------------------------------------------------------
// Function calls
// ---------------------------------------------------------------------------

type qualFnNode struct {
	schema, name string
	args         []node
}

func (n qualFnNode) render(b *builder) {
	if n.schema != "" {
		b.ident(n.schema)
		b.write(".")
	}
	b.ident(n.name)
	b.write("(")
	joinParts(b, len(n.args), func(i int) { reqNode(n.args[i], n.name+"()").render(b) })
	b.write(")")
}

// FuncCall calls a user-defined function. Generated code uses it for every
// function found in the catalog; the schema and name are validated and
// quoted, never spliced. T is the Go type of the result.
func FuncCall[T any](schema, name string, args ...Value) Expr[T] {
	return Expr[T]{qualFnNode{schema, name, nodesOf(args)}}
}

type notNullNode struct{ n node }

func (n notNullNode) render(b *builder) {
	if b.version >= PG19 {
		b.write("error_on_null(")
		n.n.render(b)
		b.write(")")
		return
	}
	n.n.render(b)
}

// NotNull asserts that a nullable expression is not NULL. On PostgreSQL 19 it
// renders error_on_null(expr), so a violated assumption fails in SQL with a
// clear message; on 18 the assertion is enforced when the row is scanned.
func NotNull[T any](o Operand[qt.Null[T]]) Expr[T] {
	return Expr[T]{notNullNode{operandNode(o)}}
}

// Nullable types a value as possibly NULL without changing the SQL. Use it
// for a column from the optional side of a LEFT, RIGHT or FULL JOIN: the
// column is declared NOT NULL, but a row without a match yields NULL, and
// reading that into a plain field fails. The result is an Expr[qt.Null[T]], so
// the Go type says what the row can hold:
//
//	q.Select(Users.Email, q.Nullable(Orders.Total).As("total")).
//		From(Users).LeftJoin(Orders).On(Orders.UserID.EqX(Users.ID))
func Nullable[T any](o Operand[T]) Expr[qt.Null[T]] {
	return Expr[qt.Null[T]]{operandNode(o)}
}

// Coalesce returns the first non-NULL of a nullable operand and a fallback.
func Coalesce[T any](a Operand[qt.Null[T]], fallback T) Expr[T] {
	return Expr[T]{fnNode{"coalesce", []node{operandNode(a), clonedArgNode(fallback)}}}
}

// CoalesceOp is coalesce(a, b) over two nullable operands.
func CoalesceOp[T any](a, b Operand[qt.Null[T]]) Expr[qt.Null[T]] {
	return Expr[qt.Null[T]]{fnNode{"coalesce", []node{operandNode(a), operandNode(b)}}}
}

// CoalesceOpDefault is coalesce(a, b) where b is never NULL.
func CoalesceOpDefault[T any](a Operand[qt.Null[T]], b Operand[T]) Expr[T] {
	return Expr[T]{fnNode{"coalesce", []node{operandNode(a), operandNode(b)}}}
}

// NullIf is nullif(a, b).
func NullIf[T any](a Operand[T], b T) Expr[qt.Null[T]] {
	return Expr[qt.Null[T]]{fnNode{"nullif", []node{operandNode(a), clonedArgNode(b)}}}
}

// Greatest and Least pick the extreme of non-null operands.
func Greatest[T any](a Operand[T], rest ...Operand[T]) Expr[T] {
	return Expr[T]{fnNode{"greatest", opNodes(a, rest)}}
}
func Least[T any](a Operand[T], rest ...Operand[T]) Expr[T] {
	return Expr[T]{fnNode{"least", opNodes(a, rest)}}
}

func opNodes[T any](a Operand[T], rest []Operand[T]) []node {
	out := []node{operandNode(a)}
	for _, r := range rest {
		out = append(out, operandNode(r))
	}
	return out
}

// ---------------------------------------------------------------------------
// Text functions
// ---------------------------------------------------------------------------

func fn1[T any](name string, e Expr[T]) Expr[T] {
	return Expr[T]{fnNode{name, []node{reqNode(e.n, name)}}}
}

// Concat appends with the || operator.
func (e TextExpr[T]) Concat(s string) TextExpr[T] {
	return TextExpr[T]{Expr[T]{cmpNode{l: reqNode(e.n, "||"), op: "||", r: argNode{s}, arith: true}}}
}

// ConcatX appends another text expression.
func (e TextExpr[T]) ConcatX(o Operand[T]) TextExpr[T] {
	return TextExpr[T]{Expr[T]{cmpNode{l: reqNode(e.n, "||"), op: "||", r: operandNode(o), arith: true}}}
}

func (e TextExpr[T]) Trim() TextExpr[T]    { return TextExpr[T]{fn1("btrim", e.Expr)} }
func (e TextExpr[T]) Reverse() TextExpr[T] { return TextExpr[T]{fn1("reverse", e.Expr)} }

// Casefold is casefold(text), new in PostgreSQL 18.
//
// Requires PostgreSQL 18.
func (e TextExpr[T]) Casefold() TextExpr[T] {
	return TextExpr[T]{Expr[T]{versioned{PG18, "casefold", fnNode{"casefold", []node{reqNode(e.n, "casefold")}}}}}
}

// Replace is replace(text, from, to); from and to are bound parameters.
func (e TextExpr[T]) Replace(from, to string) TextExpr[T] {
	return TextExpr[T]{Expr[T]{fnNode{"replace", []node{reqNode(e.n, "replace"), argNode{from}, argNode{to}}}}}
}

// Length is length(text). The result is typed nullable (strict function).
func (e TextExpr[T]) Length() NumExpr[qt.Null[int32]] {
	return NumExpr[qt.Null[int32]]{Expr[qt.Null[int32]]{fnNode{"length", []node{reqNode(e.n, "length")}}}}
}

// StartsWith is the ^@ operator.
func (e TextExpr[T]) StartsWith(prefix string) Pred {
	return Pred{cmpNode{l: reqNode(e.n, "^@"), op: "^@", r: argNode{prefix}}}
}

// Regexp is the ~ operator; Regexpi ignores case.
func (e TextExpr[T]) Regexp(pattern string) Pred {
	return Pred{cmpNode{l: reqNode(e.n, "~"), op: "~", r: argNode{pattern}}}
}
func (e TextExpr[T]) Regexpi(pattern string) Pred {
	return Pred{cmpNode{l: reqNode(e.n, "~*"), op: "~*", r: argNode{pattern}}}
}

// versioned renders inner only on servers at or above a version.
type versioned struct {
	min   int
	what  string
	inner node
}

func (n versioned) render(b *builder) {
	b.need(n.min, n.what)
	n.inner.render(b)
}

// versionedRange gates a construct to the majors min <= version < until
// (min 0: from the first supported major). Built-ins that a later major
// removed or renamed (pg_read_file_old, interval_avg ...) need the upper bound.
type versionedRange struct {
	min, until int
	what       string
	inner      node
}

func (n versionedRange) render(b *builder) {
	if n.min > 0 {
		b.need(n.min, n.what)
	}
	if n.until > 0 && b.version >= n.until {
		b.fail(fmt.Errorf("%w: %s was removed in PostgreSQL %d, target is %d", ErrUnsupportedByServer, n.what, n.until, b.version))
		return
	}
	n.inner.render(b)
}

// ---------------------------------------------------------------------------
// Numeric functions
// ---------------------------------------------------------------------------

func (e NumExpr[T]) Abs() NumExpr[T] { return NumExpr[T]{fn1("abs", e.Expr)} }
func (e NumExpr[T]) Mod(v T) NumExpr[T] {
	return NumExpr[T]{Expr[T]{cmpNode{l: reqNode(e.n, "%"), op: "%", r: argNode{v}, arith: true}}}
}
func (e NumExpr[T]) Neg() NumExpr[T] { return NumExpr[T]{Expr[T]{unaryNode{"-", reqNode(e.n, "-")}}} }

type unaryNode struct {
	op string
	n  node
}

func (n unaryNode) render(b *builder) {
	if n.n == nil {
		b.fail(fmt.Errorf("%w: unary %s on empty expression", ErrShape, n.op))
		return
	}
	b.write(n.op)
	// Classify through the transparent wrappers: a nested unary under a
	// pin/version gate (or NOT NULL below PG19) still renders bare, and
	// "--" would turn the rest of the statement into a comment.
	if _, neg := unwrapTransparentWrapper(b.version, n.n).(unaryNode); neg {
		// Parenthesise nested unary "-" so "--" never turns into an SQL comment.
		b.write("(")
		n.n.render(b)
		b.write(")")
		return
	}
	wrapIfCompound(b, n.n)
}

// Gamma is gamma(float8), new in PostgreSQL 18.
//
// Requires PostgreSQL 18.
func Gamma(o Operand[float64]) NumExpr[qt.Null[float64]] {
	return NumExpr[qt.Null[float64]]{Expr[qt.Null[float64]]{versioned{PG18, "gamma()", fnNode{"gamma", []node{operandNode(o)}}}}}
}

// Lgamma is lgamma(float8), new in PostgreSQL 18.
//
// Requires PostgreSQL 18.
func Lgamma(o Operand[float64]) NumExpr[qt.Null[float64]] {
	return NumExpr[qt.Null[float64]]{Expr[qt.Null[float64]]{versioned{PG18, "lgamma()", fnNode{"lgamma", []node{operandNode(o)}}}}}
}

// Random is random(), a float8 in [0, 1). It is volatile.
func Random() NumExpr[float64] { return NumExpr[float64]{Expr[float64]{fnNode{"random", nil}}} }

// RandomInt is random(min, max) for integers (PostgreSQL 17).
//
// Requires PostgreSQL 17.
func RandomInt(min, max int64) NumExpr[int64] {
	return NumExpr[int64]{Expr[int64]{versioned{17, "random(min, max)", fnNode{"random", []node{typedArgNode{min}, typedArgNode{max}}}}}}
}

// RandomTime is random(min, max) for timestamps (PostgreSQL 19).
//
// Requires PostgreSQL 19.
func RandomTime(min, max time.Time) TimeExpr[time.Time] {
	return TimeExpr[time.Time]{Expr[time.Time]{versioned{PG19, "random(min, max) over timestamps", fnNode{"random", []node{typedArgNode{min}, typedArgNode{max}}}}}}
}

// Uuidv7 is uuidv7(), new in PostgreSQL 18; T is the Go UUID type in use.
//
// Requires PostgreSQL 18.
func Uuidv7[T any]() Expr[T] { return Expr[T]{versioned{PG18, "uuidv7()", fnNode{"uuidv7", nil}}} }

// Uuidv4 is uuidv4(), new in PostgreSQL 18.
//
// Requires PostgreSQL 18.
func Uuidv4[T any]() Expr[T] { return Expr[T]{versioned{PG18, "uuidv4()", fnNode{"uuidv4", nil}}} }

// ---------------------------------------------------------------------------
// Time functions
// ---------------------------------------------------------------------------

// TruncUnit is a date_trunc precision.
type TruncUnit string

// Units accepted by DateTrunc.
const (
	Microseconds TruncUnit = "microseconds"
	Milliseconds TruncUnit = "milliseconds"
	Second       TruncUnit = "second"
	Minute       TruncUnit = "minute"
	Hour         TruncUnit = "hour"
	Day          TruncUnit = "day"
	Week         TruncUnit = "week"
	Month        TruncUnit = "month"
	Quarter      TruncUnit = "quarter"
	Year         TruncUnit = "year"
)

// DateTrunc is date_trunc(unit, ts); the unit is a typed constant bound as a
// parameter.
func DateTrunc[T TimeT](u TruncUnit, e TimeExpr[T]) TimeExpr[T] {
	return TimeExpr[T]{Expr[T]{fnNode{"date_trunc", []node{castedArgNode{string(u), "text"}, reqNode(e.n, "date_trunc")}}}}
}

// ExtractField is an EXTRACT field.
type ExtractField string

// Fields accepted by Extract (Week is the ISO week; PostgreSQL 18 extends
// EXTRACT with WEEK for intervals).
const (
	FieldYear    ExtractField = "YEAR"
	FieldMonth   ExtractField = "MONTH"
	FieldDay     ExtractField = "DAY"
	FieldHour    ExtractField = "HOUR"
	FieldMinute  ExtractField = "MINUTE"
	FieldSecond  ExtractField = "SECOND"
	FieldDOW     ExtractField = "DOW"
	FieldDOY     ExtractField = "DOY"
	FieldWeek    ExtractField = "WEEK"
	FieldQuarter ExtractField = "QUARTER"
	FieldEpoch   ExtractField = "EPOCH"
)

type extractNode struct {
	field ExtractField
	n     node
}

func (n extractNode) render(b *builder) {
	if !n.field.valid() {
		badEnum(b, "EXTRACT field", string(n.field))
		return
	}
	b.write("EXTRACT(" + string(n.field) + " FROM ")
	n.n.render(b)
	b.write(")")
}

// Extract is EXTRACT(field FROM ts); the result is numeric.
func Extract[T TemporalT](f ExtractField, e Operand[T]) Expr[qt.Null[qt.Numeric]] {
	return Expr[qt.Null[qt.Numeric]]{extractNode{f, operandNode(e)}}
}

type intervalNode struct{ v qt.Interval }

func (n intervalNode) render(b *builder) {
	b.arg(n.v)
	b.write("::interval")
}

func (e TimeExpr[T]) shift(op string, i qt.Interval) TimeExpr[T] {
	return TimeExpr[T]{Expr[T]{cmpNode{l: reqNode(e.n, op), op: op, r: intervalNode{i}, arith: true}}}
}

// AddInterval is ts + interval.
func (e TimeExpr[T]) AddInterval(i qt.Interval) TimeExpr[T] { return e.shift("+", i) }

// SubInterval is ts - interval.
func (e TimeExpr[T]) SubInterval(i qt.Interval) TimeExpr[T] { return e.shift("-", i) }

// Diff is ts - ts, an interval.
func (e TimeExpr[T]) Diff(o Operand[T]) Expr[qt.Null[qt.Interval]] {
	return Expr[qt.Null[qt.Interval]]{cmpNode{l: reqNode(e.n, "-"), op: "-", r: operandNode(o), arith: true}}
}

// AddDays is date + days, keeping a date.
func (e DateExpr[T]) AddDays(days int32) DateExpr[T] {
	return DateExpr[T]{Expr[T]{cmpNode{l: reqNode(e.n, "+"), op: "+", r: castedArgNode{days, "int4"}, arith: true}}}
}

// SubDays is date - days, keeping a date.
func (e DateExpr[T]) SubDays(days int32) DateExpr[T] {
	return DateExpr[T]{Expr[T]{cmpNode{l: reqNode(e.n, "-"), op: "-", r: castedArgNode{days, "int4"}, arith: true}}}
}

// AddInterval is date + interval, which PostgreSQL promotes to timestamp without time zone.
func (e DateExpr[T]) AddInterval(i qt.Interval) TimeExpr[qt.Null[qt.LocalTime]] {
	return TimeExpr[qt.Null[qt.LocalTime]]{Expr[qt.Null[qt.LocalTime]]{cmpNode{l: reqNode(e.n, "+"), op: "+", r: intervalNode{i}, arith: true}}}
}

// SubInterval is date - interval, which PostgreSQL promotes to timestamp without time zone.
func (e DateExpr[T]) SubInterval(i qt.Interval) TimeExpr[qt.Null[qt.LocalTime]] {
	return TimeExpr[qt.Null[qt.LocalTime]]{Expr[qt.Null[qt.LocalTime]]{cmpNode{l: reqNode(e.n, "-"), op: "-", r: intervalNode{i}, arith: true}}}
}

// Diff is date - date, an integer day count in PostgreSQL.
func (e DateExpr[T]) Diff(o Operand[T]) Expr[qt.Null[int32]] {
	return Expr[qt.Null[int32]]{cmpNode{l: reqNode(e.n, "-"), op: "-", r: operandNode(o), arith: true}}
}

// ---------------------------------------------------------------------------
// Arrays
// ---------------------------------------------------------------------------

// ArrayExpr is an array expression with element type E.
type ArrayExpr[E any] struct{ Expr[[]E] }

func arrOp[E any](e ArrayExpr[E], op string, vs []E) Pred {
	// The predicate keeps the slice until render time; do not alias the
	// caller's backing array (arr.Contains(vals...)).
	cloned := cloneSlice(vs)
	if cloned == nil {
		// An empty variadic call or nil slice means the empty PostgreSQL
		// array '{}', not SQL NULL (which evaluates @>, <@, && to UNKNOWN).
		cloned = make([]E, 0)
	}
	return Pred{cmpNode{l: reqNode(e.n, op), op: op, r: argNode{cloned}}}
}

// Contains is arr @> values.
func (e ArrayExpr[E]) Contains(vs ...E) Pred { return arrOp(e, "@>", vs) }

// ContainedBy is arr <@ values.
func (e ArrayExpr[E]) ContainedBy(vs ...E) Pred { return arrOp(e, "<@", vs) }

// Overlaps is arr && values.
func (e ArrayExpr[E]) Overlaps(vs ...E) Pred { return arrOp(e, "&&", vs) }

// Has is "value = ANY(arr)".
func (e ArrayExpr[E]) Has(v E) Pred { return Pred{arrayHasNode{cloneArg(v), reqNode(e.n, "= ANY")}} }

type arrayHasNode struct {
	v   any
	arr node
}

func (n arrayHasNode) render(b *builder) {
	b.arg(n.v)
	b.write(" = ANY(")
	n.arr.render(b)
	b.write(")")
}

// Cardinality is cardinality(arr).
func (e ArrayExpr[E]) Cardinality() NumExpr[qt.Null[int32]] {
	return NumExpr[qt.Null[int32]]{Expr[qt.Null[int32]]{fnNode{"cardinality", []node{reqNode(e.n, "cardinality")}}}}
}

// Sort is array_sort(arr), new in PostgreSQL 18.
//
// Requires PostgreSQL 18.
func (e ArrayExpr[E]) Sort() ArrayExpr[E] {
	return ArrayExpr[E]{Expr[[]E]{versioned{PG18, "array_sort()", fnNode{"array_sort", []node{reqNode(e.n, "array_sort")}}}}}
}

// Reverse is array_reverse(arr), new in PostgreSQL 18.
//
// Requires PostgreSQL 18.
func (e ArrayExpr[E]) Reverse() ArrayExpr[E] {
	return ArrayExpr[E]{Expr[[]E]{versioned{PG18, "array_reverse()", fnNode{"array_reverse", []node{reqNode(e.n, "array_reverse")}}}}}
}

// ArrayCol is an array column.
type ArrayCol[E any] struct {
	ArrayExpr[E]
	colOps[[]E]
}

// NewArrayCol is used by generated code.
func NewArrayCol[E any](t TableRef, name string) ArrayCol[E] {
	r := newColRef(t, name)
	return ArrayCol[E]{ArrayExpr[E]{Expr[[]E]{r}}, colOps[[]E]{r}}
}

// ArrayElem is one element of an array column: an assignment target
// (Users.Tags.At(1).To(v) is SET "tags"[1] = $1) and a readable value
// (Expr, or directly in a SELECT list). The index is the SQL subscript
// (PostgreSQL arrays are 1-based unless created with another lower bound) and
// is bound as a parameter.
type ArrayElem[E any] struct {
	col colRef
	idx node
}

// At is element i of the array, by SQL subscript.
func (c ArrayCol[E]) At(i int) ArrayElem[E] {
	return ArrayElem[E]{col: c.ref, idx: int4ArgNode{int64(i)}}
}

func (e ArrayElem[E]) assign(v node) Assignment {
	return Assignment{col: e.col, target: subscriptNode{col: e.col, lo: e.idx}, val: v}
}

// To assigns a value to the element.
func (e ArrayElem[E]) To(v E) Assignment { return e.assign(clonedArgNode(v)) }

// ToX assigns an expression of the element type.
func (e ArrayElem[E]) ToX(o Operand[E]) Assignment { return e.assign(operandNode(o)) }

// ToNull sets the element to NULL; the other elements are unchanged. (On a
// NULL array the assignment leaves it NULL, as in SQL.)
func (e ArrayElem[E]) ToNull() Assignment { return e.assign(nullNode{}) }

// ToIf assigns the element only when the option is set, like colOps.ToIf.
func (e ArrayElem[E]) ToIf(o qt.Opt[E]) Assignment {
	return Assignment{col: e.col, target: subscriptNode{col: e.col, lo: e.idx}, val: clonedArgNode(o.V), skip: !o.Set}
}

// Expr reads the element as a typed expression. The result is NULL when
// the array is NULL or the subscript is out of range, hence qt.Null[E]
// even for a non-nullable element type. For an array of qt.Null[T]
// elements the result type is qt.Null[qt.Null[T]]: the outer Null is the
// read's own nullability, the inner is the element's.
func (e ArrayElem[E]) Expr() Expr[qt.Null[E]] {
	return Expr[qt.Null[E]]{readSubscriptNode{col: e.col, lo: e.idx}}
}

func (e ArrayElem[E]) exprNode() node            { return readSubscriptNode{col: e.col, lo: e.idx} }
func (e ArrayElem[E]) valueNode() node           { return e.exprNode() }
func (e ArrayElem[E]) selectNode() selectItem    { return selectItem{n: e.exprNode()} }
func (e ArrayElem[E]) returningNode() selectItem { return selectItem{n: e.exprNode()} }
func (ArrayElem[E]) typ() (z qt.Null[E])         { return }

// ArraySlice is a range of an array column, an assignment target:
// Users.Tags.Slice(1, 2).To(v) is SET "tags"[1:2] = $1.
type ArraySlice[E any] struct {
	col    colRef
	lo, hi node
}

// Slice is the inclusive SQL subscript range from..to.
func (c ArrayCol[E]) Slice(from, to int) ArraySlice[E] {
	return ArraySlice[E]{col: c.ref, lo: int4ArgNode{int64(from)}, hi: int4ArgNode{int64(to)}}
}

// To assigns an array to the slice.
func (s ArraySlice[E]) To(v []E) Assignment { return s.assign(v, false) }

// ToX assigns an array expression to the slice.
func (s ArraySlice[E]) ToX(o Operand[[]E]) Assignment {
	return Assignment{col: s.col, target: subscriptNode{col: s.col, lo: s.lo, hi: s.hi}, val: operandNode(o)}
}

// ToIf assigns the slice only when the option is set.
func (s ArraySlice[E]) ToIf(o qt.Opt[[]E]) Assignment { return s.assign(o.V, !o.Set) }

func (s ArraySlice[E]) assign(v []E, skip bool) Assignment {
	a := Assignment{col: s.col, target: subscriptNode{col: s.col, lo: s.lo, hi: s.hi}, skip: skip}
	if skip {
		return a
	}
	if v == nil {
		// A nil slice binds SQL NULL, which PostgreSQL ignores for a slice
		// assignment; there is no ToNull for slices, so refuse it here.
		a.val = failNode{fmt.Errorf("%w: a nil slice assigned to a slice of %q is SQL NULL, which PostgreSQL ignores; assign a non-nil array", ErrShape, s.col.name)}
		return a
	}
	a.val = clonedArgNode(v)
	return a
}

// Expr reads the slice as an array value: NULL when the array is NULL,
// carried as a nil slice like any array column.
func (s ArraySlice[E]) Expr() Expr[[]E] {
	return Expr[[]E]{readSubscriptNode{col: s.col, lo: s.lo, hi: s.hi}}
}

func (s ArraySlice[E]) exprNode() node            { return readSubscriptNode{col: s.col, lo: s.lo, hi: s.hi} }
func (s ArraySlice[E]) valueNode() node           { return s.exprNode() }
func (s ArraySlice[E]) selectNode() selectItem    { return selectItem{n: s.exprNode()} }
func (s ArraySlice[E]) returningNode() selectItem { return selectItem{n: s.exprNode()} }
func (ArraySlice[E]) typ() (z []E)                { return }

// subscriptNode is an assignment lvalue: "col"[i] or "col"[i:j]. The target
// is written unqualified, as PostgreSQL requires in a SET list.
type subscriptNode struct {
	col    colRef
	lo, hi node // hi nil: a single element
}

func (n subscriptNode) render(b *builder) {
	renderSubscript(b, n.col, n.lo, n.hi, false)
}

// readSubscriptNode is a subscript read in value position: the qualified
// column with its subscript. Rendering goes through colRef, so scope
// checking and the grouping probe see it exactly like a plain column.
type readSubscriptNode struct {
	col    colRef
	lo, hi node // hi nil: a single element
}

func (n readSubscriptNode) render(b *builder) {
	renderSubscript(b, n.col, n.lo, n.hi, true)
}

// renderSubscript writes a subscripted column: the unqualified name for an
// assignment target, the qualified column for a read - qualified selects
// scope checking and the grouping probe, exactly as a plain column does -
// then the shared "[lo]" or "[lo:hi]" suffix. The empty-subscript check
// comes first, before either form of the column is written.
func renderSubscript(b *builder, col colRef, lo, hi node, qualified bool) {
	if lo == nil {
		b.fail(fmt.Errorf("%w: empty array subscript", ErrShape))
		return
	}
	if qualified {
		col.render(b)
	} else {
		b.ident(col.name)
	}
	b.write("[")
	lo.render(b)
	if hi != nil {
		b.write(":")
		hi.render(b)
	}
	b.write("]")
}

// ---------------------------------------------------------------------------
// JSON
// ---------------------------------------------------------------------------

// JSONExpr is a json or jsonb expression. T is the Go type it decodes to.
type JSONExpr[T any] struct{ Expr[T] }

type jsonOptNode struct {
	l   node
	op  string
	arg any
	typ string
}

func (n jsonOptNode) render(b *builder) {
	wrapIfCompound(b, n.l)
	b.write(" " + n.op + " ")
	b.arg(n.arg)
	b.write("::" + n.typ)
}

// Get is expr -> key (an object field).
func (e JSONExpr[T]) Get(key string) JSONExpr[qt.Null[qt.RawJSON]] {
	return JSONExpr[qt.Null[qt.RawJSON]]{Expr[qt.Null[qt.RawJSON]]{jsonOptNode{reqNode(e.n, "->"), "->", key, "text"}}}
}

// GetIdx is expr -> index (an array element).
func (e JSONExpr[T]) GetIdx(i int32) JSONExpr[qt.Null[qt.RawJSON]] {
	return JSONExpr[qt.Null[qt.RawJSON]]{Expr[qt.Null[qt.RawJSON]]{jsonOptNode{reqNode(e.n, "->"), "->", i, "int4"}}}
}

// GetText is expr ->> key, as text.
func (e JSONExpr[T]) GetText(key string) TextExpr[qt.Null[string]] {
	return TextExpr[qt.Null[string]]{Expr[qt.Null[string]]{jsonOptNode{reqNode(e.n, "->>"), "->>", key, "text"}}}
}

// Path is expr #> path.
func (e JSONExpr[T]) Path(keys ...string) JSONExpr[qt.Null[qt.RawJSON]] {
	p := slices.Clone(keys)
	if p == nil {
		p = []string{}
	}
	return JSONExpr[qt.Null[qt.RawJSON]]{Expr[qt.Null[qt.RawJSON]]{jsonOptNode{reqNode(e.n, "#>"), "#>", p, "text[]"}}}
}

// PathText is expr #>> path, as text.
func (e JSONExpr[T]) PathText(keys ...string) TextExpr[qt.Null[string]] {
	p := slices.Clone(keys)
	if p == nil {
		p = []string{}
	}
	return TextExpr[qt.Null[string]]{Expr[qt.Null[string]]{jsonOptNode{reqNode(e.n, "#>>"), "#>>", p, "text[]"}}}
}

// Contains is jsonb @> doc.
func (e JSONExpr[T]) Contains(doc json.RawMessage) Pred {
	return Pred{jsonOptNode{reqNode(e.n, "@>"), "@>", string(doc), "jsonb"}}
}

// HasKey is jsonb ? key.
func (e JSONExpr[T]) HasKey(key string) Pred {
	return Pred{jsonOptNode{reqNode(e.n, "?"), "?", key, "text"}}
}

// JSONBCol is a json or jsonb column.
type JSONBCol[T any] struct {
	JSONExpr[T]
	colOps[T]
}

// NewJSONBCol is used by generated code.
func NewJSONBCol[T any](t TableRef, name string) JSONBCol[T] {
	r := newColRef(t, name)
	return JSONBCol[T]{JSONExpr[T]{Expr[T]{r}}, colOps[T]{r}}
}

type nodeValue struct{ n node }

func (v nodeValue) valueNode() node { return v.n }

// Arg adapts a typed operand to the untyped Value that FuncCall and Call take.
// Generated function wrappers use it so their parameters stay typed.
func Arg[T any](o Operand[T]) Value { return nodeValue{operandNode(o)} }
