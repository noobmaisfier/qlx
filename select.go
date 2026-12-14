package qlx

import (
	"fmt"
	"slices"
)

func app[T any](s []T, v ...T) []T {
	// Full slice expression forces a copy, so every builder step returns a
	// new value and queries stay immutable and safe to share.
	return append(s[:len(s):len(s)], v...)
}

type joinClause struct {
	kind     string // closed set: JOIN, LEFT JOIN, ...
	item     FromItem
	on       Pred
	using    []string
	usingSet bool
	natural  bool
}

type lockClause struct {
	strength string // "UPDATE", "NO KEY UPDATE", "SHARE", "KEY SHARE"
	of       []TableRef
	wait     string // "", "NOWAIT", "SKIP LOCKED"
}

// SelectQuery is an immutable SELECT. Every method returns a new value.
type SelectQuery struct {
	ctes       []CTE
	items      []Selectable
	distinct   bool
	distinctOn []Value
	from       FromItem
	joins      []joinClause
	where      []Pred
	group      []Value
	having     []HavingCond
	order      []OrderTerm
	limit      *int64
	offset     *int64
	fetch      *int64
	ties       bool
	lock       *lockClause
	windows    []NamedWindow
}

// Select starts a SELECT. The items are copied: a slice passed as xs... can be
// reused or changed afterwards without changing the query.
func Select(items ...Selectable) SelectQuery { return SelectQuery{items: slices.Clone(items)} }

// SelectExists builds SELECT EXISTS (SELECT 1 FROM from WHERE ...). It returns
// a single bool column and binds no parameter for the literal 1.
func SelectExists(from FromItem, where ...Pred) SelectQuery {
	if isTypedNil(from) {
		return Select(Expr[bool]{failNode{fmt.Errorf("%w: SelectExists requires a FROM item", ErrShape)}})
	}
	sub := Select(Expr[int64]{kwNode("1")}).From(from)
	if len(where) > 0 {
		sub = sub.Where(where...)
	}
	return Select(Test(Exists(sub)))
}

func (SelectQuery) queryNode() {}
func (SelectQuery) cteBody()   {}

func (q SelectQuery) outNames() []string {
	out := make([]string, len(q.items))
	for i, it := range q.items {
		if !isTypedNil(it) {
			out[i] = it.selectNode().name()
		}
	}
	return out
}

// OutputNames lists the names of the result columns, in order: the column name,
// or the alias given with As. A tool that reads rows back by name uses it to
// check that a column is selected.
func (q SelectQuery) OutputNames() []string { return q.outNames() }

// OutputColumn returns the qualified source (schema, table-or-alias, column)
// of the i-th selected item when it is a column reference (with or without
// As), or empty strings for an expression or out-of-range index.
func (q SelectQuery) OutputColumn(i int) (schema, table, col string) {
	if i < 0 || i >= len(q.items) || isTypedNil(q.items[i]) {
		return "", "", ""
	}
	return colRefSource(q.items[i].selectNode().n)
}

// HasOrderOrLimit reports whether the query already has an ORDER BY, LIMIT,
// OFFSET or FETCH FIRST clause. Pagination helpers such as qpage use it to
// refuse base queries whose order or bounds would conflict with cursor paging.
func (q SelectQuery) HasOrderOrLimit() bool {
	return len(q.order) > 0 || q.limit != nil || q.offset != nil || q.fetch != nil
}

func (q SelectQuery) needsParens() bool {
	return len(q.order) > 0 || q.limit != nil || q.offset != nil || q.fetch != nil || q.lock != nil || len(q.ctes) > 0
}

// Windows defines named windows (the WINDOW clause) for use by Over.
func (q SelectQuery) Windows(ws ...NamedWindow) SelectQuery {
	q.windows = app(q.windows, ws...)
	return q
}

// With adds WITH items in front of the query.
func (q SelectQuery) With(ctes ...CTE) SelectQuery { q.ctes = app(q.ctes, ctes...); return q }

func (q SelectQuery) From(f FromItem) SelectQuery { q.from = f; return q }
func (q SelectQuery) Distinct() SelectQuery       { q.distinct = true; return q }
func (q SelectQuery) DistinctOn(vs ...Value) SelectQuery {
	q.distinctOn = app(q.distinctOn, vs...)
	return q
}
func (q SelectQuery) Where(ps ...Pred) SelectQuery { q.where = app(q.where, ps...); return q }
func (q SelectQuery) GroupBy(vs ...Value) SelectQuery {
	q.group = app(q.group, vs...)
	return q
}
func (q SelectQuery) Having(cs ...HavingCond) SelectQuery { q.having = app(q.having, cs...); return q }
func (q SelectQuery) OrderBy(ts ...OrderTerm) SelectQuery { q.order = app(q.order, ts...); return q }
func (q SelectQuery) Limit(n int64) SelectQuery           { q.limit = &n; return q }
func (q SelectQuery) Offset(n int64) SelectQuery          { q.offset = &n; return q }

// FetchFirst is FETCH FIRST n ROWS ONLY, the standard spelling of LIMIT.
// Add WithTies to include rows that tie with the last one.
func (q SelectQuery) FetchFirst(n int64) SelectQuery { q.fetch = &n; return q }

// WithTies turns FetchFirst into FETCH FIRST n ROWS WITH TIES (needs ORDER BY).
func (q SelectQuery) WithTies() SelectQuery { q.ties = true; return q }

// JoinBuilder finishes a join with its ON or USING condition.
type JoinBuilder struct {
	q    SelectQuery
	kind string
	item FromItem
}

// On sets the join condition.
func (j JoinBuilder) On(p Pred) SelectQuery {
	j.q.joins = app(j.q.joins, joinClause{kind: j.kind, item: j.item, on: p})
	return j.q
}

// Using joins on one or more identically named columns: JOIN ... USING (col, ...).
func (j JoinBuilder) Using(cols ...string) SelectQuery {
	j.q.joins = app(j.q.joins, joinClause{
		kind:     j.kind,
		item:     j.item,
		using:    append([]string(nil), cols...),
		usingSet: true,
	})
	return j.q
}

func (q SelectQuery) Join(f FromItem) JoinBuilder      { return JoinBuilder{q, "JOIN", f} }
func (q SelectQuery) LeftJoin(f FromItem) JoinBuilder  { return JoinBuilder{q, "LEFT JOIN", f} }
func (q SelectQuery) RightJoin(f FromItem) JoinBuilder { return JoinBuilder{q, "RIGHT JOIN", f} }
func (q SelectQuery) FullJoin(f FromItem) JoinBuilder  { return JoinBuilder{q, "FULL JOIN", f} }

// CrossJoin joins without a condition.
func (q SelectQuery) CrossJoin(f FromItem) SelectQuery {
	q.joins = app(q.joins, joinClause{kind: "CROSS JOIN", item: f})
	return q
}

// NaturalJoin joins implicitly on all columns with matching names. Because the
// join predicates depend on schema evolution, use explicit On or Using where
// stability matters.
func (q SelectQuery) NaturalJoin(f FromItem) SelectQuery {
	q.joins = app(q.joins, joinClause{kind: "NATURAL JOIN", item: f, natural: true})
	return q
}

// NaturalLeftJoin performs a NATURAL LEFT JOIN on all columns with matching names.
func (q SelectQuery) NaturalLeftJoin(f FromItem) SelectQuery {
	q.joins = app(q.joins, joinClause{kind: "NATURAL LEFT JOIN", item: f, natural: true})
	return q
}

// NaturalRightJoin performs a NATURAL RIGHT JOIN on all columns with matching names.
func (q SelectQuery) NaturalRightJoin(f FromItem) SelectQuery {
	q.joins = app(q.joins, joinClause{kind: "NATURAL RIGHT JOIN", item: f, natural: true})
	return q
}

// NaturalFullJoin performs a NATURAL FULL JOIN on all columns with matching names.
func (q SelectQuery) NaturalFullJoin(f FromItem) SelectQuery {
	q.joins = app(q.joins, joinClause{kind: "NATURAL FULL JOIN", item: f, natural: true})
	return q
}

func (q SelectQuery) setLock(strength string) SelectQuery {
	var l lockClause
	if q.lock != nil {
		l = *q.lock // keep Of/SkipLocked/NoWait set before the locking clause
	}
	l.strength = strength
	q.lock = &l
	return q
}

// ForUpdate adds FOR UPDATE.
func (q SelectQuery) ForUpdate() SelectQuery { return q.setLock("UPDATE") }

// ForNoKeyUpdate adds FOR NO KEY UPDATE.
func (q SelectQuery) ForNoKeyUpdate() SelectQuery { return q.setLock("NO KEY UPDATE") }

// ForShare adds FOR SHARE.
func (q SelectQuery) ForShare() SelectQuery { return q.setLock("SHARE") }

// ForKeyShare adds FOR KEY SHARE.
func (q SelectQuery) ForKeyShare() SelectQuery { return q.setLock("KEY SHARE") }

func (q SelectQuery) withLock(f func(*lockClause)) SelectQuery {
	var l lockClause
	if q.lock != nil {
		l = *q.lock
	}
	f(&l)
	q.lock = &l
	return q
}

// Of restricts the lock to the given tables.
func (q SelectQuery) Of(ts ...Table) SelectQuery {
	return q.withLock(func(l *lockClause) {
		for _, t := range ts {
			if isTypedNil(t) {
				l.of = app(l.of, TableRef{})
				continue
			}
			l.of = app(l.of, t.tableRef())
		}
	})
}

// SkipLocked adds SKIP LOCKED.
func (q SelectQuery) SkipLocked() SelectQuery {
	return q.withLock(func(l *lockClause) { l.wait = "SKIP LOCKED" })
}

// NoWait adds NOWAIT.
func (q SelectQuery) NoWait() SelectQuery {
	return q.withLock(func(l *lockClause) { l.wait = "NOWAIT" })
}

func joinParts(b *builder, n int, f func(i int)) {
	for i := 0; i < n; i++ {
		if i > 0 {
			b.write(", ")
		}
		f(i)
	}
}

func (q SelectQuery) render(b *builder) {
	if len(q.items) == 0 {
		b.fail(fmt.Errorf("%w: SELECT needs at least one item", ErrShape))
		return
	}
	if isTypedNil(q.from) && len(q.joins) > 0 {
		b.fail(fmt.Errorf("%w: JOIN without FROM", ErrShape))
		return
	}
	if q.distinct && len(q.distinctOn) > 0 {
		b.fail(fmt.Errorf("%w: Distinct and DistinctOn cannot be combined", ErrShape))
		return
	}
	if q.limit != nil && q.fetch != nil {
		b.fail(fmt.Errorf("%w: Limit and FetchFirst cannot be combined", ErrShape))
		return
	}
	if q.ties && (q.fetch == nil || len(q.order) == 0) {
		b.fail(fmt.Errorf("%w: WithTies needs FetchFirst and OrderBy", ErrShape))
		return
	}
	for _, c := range [...]struct {
		what string
		v    *int64
	}{{"Limit", q.limit}, {"Offset", q.offset}, {"FetchFirst", q.fetch}} {
		if c.v != nil && *c.v < 0 {
			b.fail(fmt.Errorf("%w: %s must not be negative (got %d)", ErrShape, c.what, *c.v))
			return
		}
	}
	renderWith(b, q.ctes)

	if q.from != nil && isTypedNil(q.from) {
		b.fail(fmt.Errorf("%w: nil item in FROM", ErrShape))
		return
	}
	if d, ok := q.from.(Derived); ok && isTypedNil(d.q) {
		b.fail(fmt.Errorf("%w: subquery has nil query", ErrShape))
		return
	}
	keys := make([]string, 0, len(q.joins)+1)
	if !isTypedNil(q.from) {
		keys = append(keys, q.from.scopeKey())
	}
	for _, j := range q.joins {
		if isTypedNil(j.item) {
			b.fail(fmt.Errorf("%w: %s has a nil join target", ErrShape, j.kind))
			return
		}
		if d, ok := j.item.(Derived); ok && isTypedNil(d.q) {
			b.fail(fmt.Errorf("%w: subquery has nil query", ErrShape))
			return
		}
		keys = append(keys, j.item.scopeKey())
	}
	b.pushScope(keys...)
	defer b.popScope()

	// outerDepth and outerAgg describe the enclosing query at the point this
	// one starts: which scopes are outside it, and whether it is itself an
	// argument of an aggregate. A column of an outer scope used anywhere in
	// this SELECT (including its subqueries) must be grouped in the enclosing
	// query, and probe below is how that check sees it; PostgreSQL exempts
	// what is inside an aggregate, so nothing is propagated then.
	outerDepth, outerAgg := len(b.scopes)-1, b.aggDepth > 0
	savedHook, savedQualHook, savedDepth, savedAgg, savedNoWin, savedNoAgg := b.colHook, b.qualHook, b.aggDepth, b.sawAgg, b.noWindow, b.noAgg
	b.colHook, b.qualHook, b.aggDepth, b.sawAgg, b.noWindow, b.noAgg = nil, nil, 0, false, 0, 0 // a nested SELECT is checked on its own
	if savedHook != nil && !outerAgg {
		// Keep the hook for references to outer scopes only: this SELECT's own
		// columns are judged by its own checkGrouping.
		b.colHook = func(c colRef) {
			if i := b.scopeIndex(c.t.key()); i >= 0 && i < outerDepth {
				savedHook(c)
			}
		}
	}
	if savedQualHook != nil && !outerAgg {
		b.qualHook = func(qn qualNode) {
			if i := b.scopeIndex(qn.key); i >= 0 && i < outerDepth {
				savedQualHook(qn)
			}
		}
	}
	defer func() {
		b.colHook, b.qualHook, b.aggDepth, b.sawAgg, b.noWindow, b.noAgg = savedHook, savedQualHook, savedDepth, savedAgg, savedNoWin, savedNoAgg
	}()
	savedWin := b.windows
	b.windows = nil
	for _, w := range q.windows {
		b.windows = append(b.windows, w.name)
	}
	defer func() { b.windows = savedWin }()

	b.write("SELECT ")
	if q.distinct {
		b.write("DISTINCT ")
	}
	if len(q.distinctOn) > 0 {
		b.write("DISTINCT ON (")
		joinParts(b, len(q.distinctOn), func(i int) { valNode(q.distinctOn[i]).render(b) })
		b.write(") ")
	}
	joinParts(b, len(q.items), func(i int) {
		if isTypedNil(q.items[i]) {
			b.fail(fmt.Errorf("%w: nil item in SELECT", ErrShape))
			return
		}
		q.items[i].selectNode().render(b)
	})

	if !isTypedNil(q.from) {
		b.write(" FROM ")
		b.renderFromItem(q.from, nil) // a LATERAL first item sees nothing of this FROM
		for ji, j := range q.joins {
			if j.kind == "" {
				b.fail(fmt.Errorf("%w: empty join kind", ErrShape))
				return
			}
			b.write(" " + j.kind + " ")
			b.renderFromItem(j.item, keys[:1+ji])
			switch {
			case j.kind == "CROSS JOIN" || j.natural:
			case j.usingSet:
				if len(j.using) == 0 {
					b.fail(fmt.Errorf("%w: %s USING needs at least one column", ErrShape, j.kind))
					return
				}
				seen := make(map[string]bool, len(j.using))
				for _, col := range j.using {
					if col == "" {
						b.fail(fmt.Errorf("%w: empty column name in %s USING", ErrShape, j.kind))
						return
					}
					if seen[col] {
						b.fail(fmt.Errorf("%w: duplicate column %q in %s USING", ErrShape, col, j.kind))
						return
					}
					seen[col] = true
				}
				b.write(" USING (")
				joinParts(b, len(j.using), func(i int) { b.ident(j.using[i]) })
				b.write(")")
			default:
				if !j.on.valid() {
					b.fail(fmt.Errorf("%w: %s needs a condition", ErrShape, j.kind))
					return
				}
				b.write(" ON ")
				// an ON clause sees the items up to and including its own join
				b.withoutWindowAgg(func() {
					b.withVisible(keys[:2+ji], func() { j.on.n.render(b) })
				})
			}
		}
	}
	if renderAndBegin(q.where) {
		b.write(" WHERE ")
		b.withoutWindowAgg(func() { renderAnd(b, q.where) })
	}
	if len(q.group) > 0 {
		b.write(" GROUP BY ")
		b.withoutWindowAgg(func() { joinParts(b, len(q.group), func(i int) { valNode(q.group[i]).render(b) }) })
	}
	var hvBuf [4]node
	hv := hvBuf[:0]
	for _, h := range q.having {
		if h == nil {
			continue
		}
		if isTypedNil(h) {
			b.fail(fmt.Errorf("%w: nil HAVING condition", ErrShape))
			continue
		}
		if n := h.havingNode(); !isTypedNil(n) {
			hv = append(hv, n)
		}
	}
	if len(hv) > 0 {
		b.write(" HAVING ")
		b.withoutWindow(func() {
			if len(hv) == 1 {
				hv[0].render(b)
			} else {
				renderLogic(b, "AND", hv)
			}
		})
	}
	if len(q.windows) > 0 {
		b.write(" WINDOW ")
		all := b.windows
		joinParts(b, len(q.windows), func(i int) {
			// A window definition may only reference windows defined
			// earlier in the same WINDOW clause (PostgreSQL: "window
			// \"w\" does not exist" otherwise).
			b.windows = all[:i]
			b.ident(q.windows[i].name)
			b.write(" AS ")
			q.windows[i].spec.renderBody(b)
			b.windows = all
		})
	}
	if len(q.order) > 0 {
		b.write(" ORDER BY ")
		joinParts(b, len(q.order), func(i int) { q.order[i].render(b) })
	}
	if q.limit != nil {
		b.write(" LIMIT ")
		b.arg(*q.limit)
	}
	if q.offset != nil {
		b.write(" OFFSET ")
		b.arg(*q.offset)
	}
	if q.fetch != nil {
		b.write(" FETCH FIRST ")
		b.arg(*q.fetch)
		if q.ties {
			b.write(" ROWS WITH TIES")
		} else {
			b.write(" ROWS ONLY")
		}
	}
	if q.lock != nil {
		if q.lock.strength == "" {
			b.fail(fmt.Errorf("%w: Of, NoWait and SkipLocked need a locking clause (ForUpdate, ForShare, ...)", ErrShape))
			return
		}
		b.write(" FOR " + q.lock.strength)
		if len(q.lock.of) > 0 {
			b.write(" OF ")
			joinParts(b, len(q.lock.of), func(i int) {
				t := q.lock.of[i]
				if t.only {
					b.fail(fmt.Errorf("%w: FOR %s OF does not accept ONLY", ErrShape, q.lock.strength))
					return
				}
				if !b.inScope(t.key()) {
					b.fail(fmt.Errorf("%w: FOR %s OF %s", ErrScope, q.lock.strength, t.key()))
					return
				}
				b.ident(t.key())
			})
		}
		if q.lock.wait != "" {
			b.write(" " + q.lock.wait)
		}
	}
	// Only grouped queries pay for the check: it re-renders the expressions.
	if b.err == nil && (len(q.group) > 0 || b.sawAgg) {
		q.checkGrouping(b)
	}
}

// probe renders a node into a scratch builder that reports the columns it
// uses outside aggregate calls (plain columns and references into derived
// tables, CTEs and VALUES alike), and whether it contains an aggregate.
func probe(b *builder, n node) (cols []colRef, quals []qualNode, sawAgg bool) {
	p := &builder{version: b.version, paramPos: map[int]int{}, scopes: b.scopes, windows: b.windows}
	p.colHook = func(c colRef) { cols = append(cols, c) }
	p.qualHook = func(qn qualNode) { quals = append(quals, qn) }
	n.render(p)
	return cols, quals, p.sawAgg
}

// checkGrouping enforces PostgreSQL's rule that, in a grouped query, every
// column outside an aggregate appears in GROUP BY or is functionally
// dependent on a grouped primary key. It is deliberately conservative: it
// only judges columns of tables whose primary key is known (generated code
// sets TableRef.PK), and it stands down when GROUP BY holds anything but plain
// columns — through the transparent wrappers that render them bare —
// (grouping sets, expressions), where a text comparison would guess.
func (q SelectQuery) checkGrouping(b *builder) {
	if b.hash {
		// Skipped in hash mode: a shape that rendered once already passed
		// this check, and the hash mixes in everything the verdict depends
		// on beyond the SQL text (TableRef.PK in colRef.render, qualNode
		// pk/col in qualNode.render; see mixPK), so no shape with a
		// different verdict can share the entry.
		return
	}
	var exprs []node
	for _, it := range q.items {
		if isTypedNil(it) {
			continue
		}
		exprs = append(exprs, it.selectNode())
	}
	for _, d := range q.distinctOn {
		exprs = append(exprs, valNode(d))
	}
	for _, h := range q.having {
		if isTypedNil(h) {
			continue
		}
		if n := h.havingNode(); !isTypedNil(n) {
			exprs = append(exprs, n)
		}
	}
	for _, w := range q.windows {
		exprs = append(exprs, windowBodyNode{w.spec})
	}
	for _, o := range q.order {
		exprs = append(exprs, o.n)
	}
	hasAgg := false
	var uses []colRef
	var quses []qualNode
	for _, e := range exprs {
		cols, quals, agg := probe(b, e)
		hasAgg = hasAgg || agg
		uses = append(uses, cols...)
		quses = append(quses, quals...)
	}
	if len(q.group) == 0 && !hasAgg {
		return
	}
	grouped := map[string]bool{}
	for _, g := range q.group {
		// Classify through the transparent wrappers (ArgT pins, version
		// gates, NOT NULL below PG19): they render the bare column, so a
		// wrapped GROUP BY column groups exactly like the plain one —
		// standing down here would also poison the ShapeCache, whose
		// hash cannot tell the wrapped form from the plain one.
		switch c := unwrapTransparentWrapper(b.version, valNode(g)).(type) {
		case colRef:
			grouped[c.t.key()+"\x00"+c.name] = true
		case qualNode:
			grouped[c.key+"\x00"+c.name] = true
			if c.col != "" && len(c.pk) > 0 {
				// A Ref on a base-table column grouped by that column
				// (or by its output alias) counts as grouped either way.
				// Derived sources get no such equivalence: PostgreSQL
				// does not see through a subquery's output names.
				grouped[c.key+"\x00"+c.col] = true
			}
		default:
			return // expression or grouping sets: do not guess
		}
	}
	pkCoveredKey := func(key string, pk []string) bool {
		for _, k := range pk {
			if !grouped[key+"\x00"+k] {
				return false
			}
		}
		return true
	}
	pkCovered := func(t TableRef) bool { return pkCoveredKey(t.key(), t.PK) }
	for _, c := range uses {
		if grouped[c.t.key()+"\x00"+c.name] || len(c.t.PK) == 0 || pkCovered(c.t) {
			continue
		}
		b.fail(fmt.Errorf("%w: column %s.%s must appear in GROUP BY or be used inside an aggregate", ErrShape, c.t.key(), c.name))
		return
	}
	// References into derived tables, CTEs and VALUES carry no primary
	// key to be functionally dependent on: they must be grouped exactly.
	// A Ref on a base table is the exception: grouped by its column (by
	// output alias or by underlying name), or covered by its primary
	// key like a plain column, it is functionally dependent as well.
	for _, qn := range quses {
		if grouped[qn.key+"\x00"+qn.name] ||
			(len(qn.pk) > 0 && ((qn.col != "" && grouped[qn.key+"\x00"+qn.col]) || pkCoveredKey(qn.key, qn.pk))) {
			continue
		}
		b.fail(fmt.Errorf("%w: column %s.%s must appear in GROUP BY or be used inside an aggregate", ErrShape, qn.key, qn.name))
		return
	}
}
