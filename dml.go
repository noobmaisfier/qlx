package qlx

import (
	"fmt"
	"slices"
)

func sameTable(a, b TableRef) bool {
	return a.Schema == b.Schema && a.Name == b.Name && a.Alias == b.Alias
}

func checkAssignTable(b *builder, t TableRef, a Assignment) bool {
	if !sameTable(a.col.t, t) {
		b.fail(fmt.Errorf("%w: column %s.%s assigned in a statement on %s", ErrScope, a.col.t.key(), a.col.name, t.key()))
		return false
	}
	return true
}

// RowAssigner is implemented by the generated insert and patch types: it
// yields the assignments for one row.
type RowAssigner interface{ Assignments() []Assignment }

type rowValues []Assignment

func (r rowValues) Assignments() []Assignment { return r }

// RowValues bundles column assignments (To, ToX, ToDefault, ToNull, ToIf,
// ToOrDefault) into a RowAssigner for InsertQuery.Values, pgxexec.InsertMany
// and InsertManyReturning. It is the preferred way to build bulk insert rows
// from DTOs carrying qt.Opt fields (using ToOrDefault so every row keeps the
// same columns).
func RowValues(as ...RowValue) RowAssigner {
	return rowValues(rowAssignments(as))
}

// Constraint names a constraint; generated code declares one per constraint.
type Constraint struct{ Name string }

func returningNames(items []ReturningItem) []string {
	out := make([]string, len(items))
	for i, it := range items {
		if !isTypedNil(it) {
			out[i] = it.returningNode().name()
		}
	}
	return out
}

func renderReturning(b *builder, items []ReturningItem) {
	if len(items) == 0 {
		return
	}
	b.write(" RETURNING ")
	b.withoutWindowAgg(func() {
		joinParts(b, len(items), func(i int) {
			if isTypedNil(items[i]) {
				b.fail(fmt.Errorf("%w: nil item in RETURNING", ErrShape))
				return
			}
			items[i].returningNode().render(b)
		})
	})
}

func renderWhere(b *builder, ps []Pred) bool {
	w := And(ps...)
	if !w.valid() {
		return false
	}
	b.write(" WHERE ")
	b.withoutWindowAgg(func() { w.n.render(b) })
	return true
}

func scopeKeysOf(t TableRef, items []FromItem) []string {
	keys := []string{t.key()}
	for _, it := range items {
		if !isTypedNil(it) {
			keys = append(keys, it.scopeKey())
		} else {
			keys = append(keys, "")
		}
	}
	return keys
}

// ---------------------------------------------------------------------------
// INSERT
// ---------------------------------------------------------------------------

type conflictClause struct {
	targets    []colRef
	constraint string
	action     string // "nothing", "update", "select"
	sets       []Assignment
	where      Pred
	lock       string // "", "UPDATE", "SHARE" (DO SELECT only)
}

// InsertQuery is an immutable INSERT.
type InsertQuery struct {
	ctes       []CTE
	table      TableRef
	rows       [][]Assignment
	cols       []colRef
	source     Query
	defaults   bool
	overriding string // "", "SYSTEM VALUE", "USER VALUE"
	conflict   *conflictClause
	returning  []ReturningItem
}

// InsertInto starts an INSERT on t.
func InsertInto(t Table) InsertQuery {
	if isTypedNil(t) {
		return InsertQuery{}
	}
	return InsertQuery{table: t.tableRef()}
}

func (InsertQuery) cteBody()             {}
func (q InsertQuery) outNames() []string { return returningNames(q.returning) }

func (q InsertQuery) With(ctes ...CTE) InsertQuery { q.ctes = app(q.ctes, ctes...); return q }

// Row adds one row of assignments. Every row must assign the same columns.
func (q InsertQuery) Row(as ...RowValue) InsertQuery {
	q.rows = app(q.rows, slices.Clone(rowAssignments(as))) // a copy: as... may be reused by the caller
	return q
}

// Values adds rows from generated insert types.
func (q InsertQuery) Values(rows ...RowAssigner) InsertQuery {
	for _, r := range rows {
		if isTypedNil(r) {
			q.rows = app(q.rows, []Assignment(nil))
			continue
		}
		q.rows = app(q.rows, slices.Clone(live(r.Assignments())))
	}
	return q
}

// DefaultValues renders INSERT ... DEFAULT VALUES.
func (q InsertQuery) DefaultValues() InsertQuery { q.defaults = true; return q }

// Columns names the target columns for InsertQuery.FromQuery. It is refused
// with Row, Values or DefaultValues, which name their columns themselves.
func (q InsertQuery) Columns(cols ...ColumnRef) InsertQuery {
	for _, c := range cols {
		if isTypedNil(c) {
			q.cols = app(q.cols, colRef{})
			continue
		}
		q.cols = app(q.cols, c.columnRef())
	}
	return q
}

// FromQuery inserts the rows of a query (INSERT ... SELECT). Name the target
// columns with Columns first; the query must produce them in that order.
func (q InsertQuery) FromQuery(src Query) InsertQuery { q.source = src; return q }

// OverridingSystemValue is OVERRIDING SYSTEM VALUE, needed to set a
// GENERATED ALWAYS identity column.
func (q InsertQuery) OverridingSystemValue() InsertQuery { q.overriding = "SYSTEM VALUE"; return q }

// OverridingUserValue is OVERRIDING USER VALUE.
func (q InsertQuery) OverridingUserValue() InsertQuery { q.overriding = "USER VALUE"; return q }

// Returning adds a RETURNING list. OLD and NEW references need PostgreSQL 18.
func (q InsertQuery) Returning(items ...ReturningItem) InsertQuery {
	q.returning = app(q.returning, items...)
	return q
}

// ConflictBuilder chooses the ON CONFLICT action.
type ConflictBuilder struct {
	q          InsertQuery
	targets    []colRef
	constraint string
}

// OnConflict starts ON CONFLICT (cols). The columns must match a unique
// index or constraint; PREPARE on the server verifies that.
func (q InsertQuery) OnConflict(cols ...ColumnRef) ConflictBuilder {
	t := make([]colRef, len(cols))
	for i, c := range cols {
		if !isTypedNil(c) {
			t[i] = c.columnRef()
		}
	}
	return ConflictBuilder{q: q, targets: t}
}

// OnConflictConstraint starts ON CONFLICT ON CONSTRAINT name.
func (q InsertQuery) OnConflictConstraint(c Constraint) ConflictBuilder {
	return ConflictBuilder{q: q, constraint: c.Name}
}

func (c ConflictBuilder) with(cc conflictClause) InsertQuery {
	cc.targets, cc.constraint = c.targets, c.constraint
	c.q.conflict = &cc
	return c.q
}

// DoNothing renders DO NOTHING.
func (c ConflictBuilder) DoNothing() InsertQuery { return c.with(conflictClause{action: "nothing"}) }

// DoUpdate renders DO UPDATE SET ...; use Col.Excluded() for the proposed row.
func (c ConflictBuilder) DoUpdate(sets ...Assignment) InsertQuery {
	return c.with(conflictClause{action: "update", sets: slices.Clone(live(sets))})
}

// DoUpdateWhere is DoUpdate with a WHERE condition.
func (c ConflictBuilder) DoUpdateWhere(p Pred, sets ...Assignment) InsertQuery {
	return c.with(conflictClause{action: "update", sets: slices.Clone(live(sets)), where: p})
}

// DoSelect renders ON CONFLICT DO SELECT (PostgreSQL 19), which returns the
// existing row through RETURNING. It requires a RETURNING list.
//
// Requires PostgreSQL 19.
func (c ConflictBuilder) DoSelect() InsertQuery { return c.with(conflictClause{action: "select"}) }

func (q InsertQuery) lockExisting(strength string) InsertQuery {
	if q.conflict == nil {
		q.conflict = &conflictClause{lock: strength}
		return q
	}
	cc := *q.conflict
	cc.lock = strength
	q.conflict = &cc
	return q
}

// ForUpdate locks the existing row selected by DoSelect.
func (q InsertQuery) ForUpdate() InsertQuery { return q.lockExisting("UPDATE") }

// ForShare locks the existing row selected by DoSelect with FOR SHARE.
func (q InsertQuery) ForShare() InsertQuery { return q.lockExisting("SHARE") }

func (q InsertQuery) checkRequired(b *builder, have map[string]bool) bool {
	for _, req := range q.table.Required {
		if !have[req] {
			b.fail(fmt.Errorf("%w: INSERT into %s is missing required column %q", ErrShape, q.table.Name, req))
			return false
		}
	}
	return true
}

func (q InsertQuery) render(b *builder) {
	if q.table.Name == "" {
		b.fail(fmt.Errorf("%w: INSERT needs a table", ErrShape))
		return
	}
	if q.table.only {
		// PostgreSQL's INSERT grammar has no ONLY (UPDATE, DELETE, MERGE
		// and SELECT do).
		b.fail(fmt.Errorf("%w: INSERT does not accept ONLY", ErrShape))
		return
	}
	renderWith(b, q.ctes)
	b.pushScope(q.table.key())
	defer b.popScope()

	if q.source != nil && isTypedNil(q.source) {
		b.fail(fmt.Errorf("%w: INSERT ... SELECT has nil query", ErrShape))
		return
	}
	if q.source == nil && len(q.cols) > 0 {
		b.fail(fmt.Errorf("%w: Columns only applies to INSERT ... SELECT (FromQuery)", ErrShape))
		return
	}
	switch {
	case q.source != nil:
		if len(q.rows) > 0 || q.defaults {
			b.fail(fmt.Errorf("%w: INSERT takes either rows or FromQuery", ErrShape))
			return
		}
		if len(q.cols) == 0 {
			b.fail(fmt.Errorf("%w: INSERT ... SELECT needs Columns", ErrShape))
			return
		}
		if n := len(q.source.outNames()); n != len(q.cols) {
			b.fail(fmt.Errorf("%w: INSERT names %d columns but the query produces %d", ErrShape, len(q.cols), n))
			return
		}
		have := map[string]bool{}
		for _, c := range q.cols {
			if !sameTable(c.t, q.table) {
				b.fail(fmt.Errorf("%w: column %s.%s is not a column of %s", ErrScope, c.t.key(), c.name, q.table.key()))
				return
			}
			if have[c.name] {
				b.fail(fmt.Errorf("%w: column %s listed twice", ErrShape, c.name))
				return
			}
			have[c.name] = true
		}
		if !q.checkRequired(b, have) {
			return
		}
		b.write("INSERT INTO ")
		q.table.renderFrom(b)
		b.write(" (")
		joinParts(b, len(q.cols), func(i int) { b.ident(q.cols[i].name) })
		b.write(")")
		q.renderOverriding(b)
		b.write(" ")
		saved := b.scopes
		b.scopes = nil
		q.source.render(b)
		b.scopes = saved
	case q.defaults:
		if len(q.rows) > 0 {
			b.fail(fmt.Errorf("%w: DefaultValues cannot be combined with rows", ErrShape))
			return
		}
		if !q.checkRequired(b, map[string]bool{}) {
			return
		}
		b.write("INSERT INTO ")
		q.table.renderFrom(b)
		b.write(" DEFAULT VALUES")
	default:
		if !q.renderRows(b) {
			return
		}
	}
	if !q.renderConflict(b) {
		return
	}
	renderReturning(b, q.returning)
}

func (q InsertQuery) renderOverriding(b *builder) {
	if q.overriding != "" {
		b.write(" OVERRIDING " + q.overriding)
	}
}

func (q InsertQuery) renderRows(b *builder) bool {
	if len(q.rows) == 0 || len(q.rows[0]) == 0 {
		b.fail(fmt.Errorf("%w: INSERT into %s has no row; call Row or Values", ErrShape, q.table.Name))
		return false
	}
	for _, r := range q.rows {
		for _, a := range r {
			if a.target != nil {
				// PostgreSQL has no subscript in an INSERT column list.
				b.fail(fmt.Errorf("%w: an INSERT row cannot assign an array element; assign the whole column", ErrShape))
				return false
			}
		}
	}
	first := q.rows[0]
	pos := make(map[string]int, len(first))
	for i, a := range first {
		if !checkAssignTable(b, q.table, a) {
			return false
		}
		if _, dup := pos[a.col.name]; dup {
			b.fail(fmt.Errorf("%w: column %s assigned twice", ErrShape, a.col.name))
			return false
		}
		pos[a.col.name] = i
	}
	for _, r := range q.rows[1:] {
		if len(r) != len(first) {
			b.fail(fmt.Errorf("%w: rows of one INSERT must assign the same columns", ErrShape))
			return false
		}
		seen := make([]bool, len(first))
		for _, a := range r {
			if !checkAssignTable(b, q.table, a) {
				return false
			}
			i, ok := pos[a.col.name]
			if !ok {
				b.fail(fmt.Errorf("%w: rows of one INSERT must assign the same columns (%s)", ErrShape, a.col.name))
				return false
			}
			if seen[i] { // with equal counts, a repeat would leave another column unassigned
				b.fail(fmt.Errorf("%w: column %s assigned twice", ErrShape, a.col.name))
				return false
			}
			seen[i] = true
		}
	}
	have := make(map[string]bool, len(pos))
	for k := range pos {
		have[k] = true
	}
	if !q.checkRequired(b, have) {
		return false
	}

	b.write("INSERT INTO ")
	q.table.renderFrom(b)
	b.write(" (")
	joinParts(b, len(first), func(i int) { b.ident(first[i].col.name) })
	b.write(")")
	q.renderOverriding(b)
	b.write(" VALUES ")
	for ri, r := range q.rows {
		if ri > 0 {
			b.write(", ")
		}
		b.write("(")
		ordered := make([]Assignment, len(first))
		for _, a := range r {
			ordered[pos[a.col.name]] = a
		}
		// A VALUES expression cannot see the target table (it is not
		// in FROM): cut its scope frame while the values render, as
		// INSERT ... SELECT does for its source, but keep the outer
		// scopes (a scalar subquery may still correlate with them).
		// The assignments themselves are checked by checkAssignTable
		// above, which does not use scopes.
		b.withoutWindowAgg(func() {
			b.withVisible(nil, func() {
				joinParts(b, len(ordered), func(i int) { reqNode(ordered[i].val, "INSERT value").render(b) })
			})
		})
		b.write(")")
	}
	return true
}

func (q InsertQuery) renderConflict(b *builder) bool {
	c := q.conflict
	if c == nil {
		return true
	}
	if c.lock != "" && c.action != "select" {
		b.fail(fmt.Errorf("%w: FOR %s only applies to ON CONFLICT DO SELECT", ErrShape, c.lock))
		return false
	}
	for _, t := range c.targets {
		if t.name == "" {
			b.fail(fmt.Errorf("%w: nil column in OnConflict", ErrShape))
			return false
		}
		if !sameTable(t.t, q.table) {
			b.fail(fmt.Errorf("%w: conflict target %s.%s is not a column of %s", ErrScope, t.t.key(), t.name, q.table.key()))
			return false
		}
	}
	if c.action != "nothing" && len(c.targets) == 0 && c.constraint == "" {
		b.fail(fmt.Errorf("%w: ON CONFLICT DO %s needs conflict columns or a constraint", ErrShape, c.action))
		return false
	}
	b.write(" ON CONFLICT")
	switch {
	case c.constraint != "":
		b.write(" ON CONSTRAINT ")
		b.ident(c.constraint)
	case len(c.targets) > 0:
		b.write(" (")
		joinParts(b, len(c.targets), func(i int) { b.ident(c.targets[i].name) })
		b.write(")")
	}
	switch c.action {
	case "nothing":
		b.write(" DO NOTHING")
	case "update":
		if len(c.sets) == 0 {
			b.fail(fmt.Errorf("%w: DO UPDATE needs at least one assignment", ErrShape))
			return false
		}
		b.write(" DO UPDATE SET ")
		whole, touched := map[string]bool{}, map[string]bool{}
		// EXCLUDED.<col> is legal here and nowhere else.
		b.withoutWindowAgg(func() {
			b.withExcluded(func() {
				joinParts(b, len(c.sets), func(i int) {
					if !checkAssignTable(b, q.table, c.sets[i]) {
						return
					}
					if !trackAssign(whole, touched, c.sets[i]) {
						b.fail(fmt.Errorf("%w: column %s assigned twice", ErrShape, c.sets[i].col.name))
						return
					}
					c.sets[i].renderAssign(b)
				})
				if c.where.valid() {
					b.write(" WHERE ")
					c.where.n.render(b)
				}
			})
		})
	case "select":
		b.need(PG19, "ON CONFLICT DO SELECT")
		if len(q.returning) == 0 {
			b.fail(fmt.Errorf("%w: DO SELECT needs a RETURNING list", ErrShape))
			return false
		}
		b.write(" DO SELECT")
		if c.lock != "" {
			b.write(" FOR " + c.lock)
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// UPDATE
// ---------------------------------------------------------------------------

// UpdateQuery is an immutable UPDATE.
type UpdateQuery struct {
	ctes      []CTE
	table     TableRef
	sets      []Assignment
	from      []FromItem
	where     []Pred
	all       bool
	returning []ReturningItem
}

// Update starts an UPDATE on t.
func Update(t Table) UpdateQuery {
	if isTypedNil(t) {
		return UpdateQuery{}
	}
	return UpdateQuery{table: t.tableRef()}
}

func (UpdateQuery) cteBody()             {}
func (q UpdateQuery) outNames() []string { return returningNames(q.returning) }

func (q UpdateQuery) With(ctes ...CTE) UpdateQuery     { q.ctes = app(q.ctes, ctes...); return q }
func (q UpdateQuery) Set(as ...Assignment) UpdateQuery { q.sets = app(q.sets, live(as)...); return q }

// SetPatch applies a generated patch: only the fields that are set become
// assignments, so an empty patch is reported instead of updating nothing.
func (q UpdateQuery) SetPatch(p RowAssigner) UpdateQuery {
	if isTypedNil(p) {
		return q
	}
	return q.Set(p.Assignments()...)
}

// From adds UPDATE ... FROM items; join them to the target in Where.
func (q UpdateQuery) From(items ...FromItem) UpdateQuery { q.from = app(q.from, items...); return q }

func (q UpdateQuery) Where(ps ...Pred) UpdateQuery { q.where = app(q.where, ps...); return q }

// All confirms that updating every row is intended.
func (q UpdateQuery) All() UpdateQuery { q.all = true; return q }

func (q UpdateQuery) Returning(items ...ReturningItem) UpdateQuery {
	q.returning = app(q.returning, items...)
	return q
}

func (q UpdateQuery) render(b *builder) {
	if q.table.Name == "" {
		b.fail(fmt.Errorf("%w: UPDATE needs a table", ErrShape))
		return
	}
	if len(q.sets) == 0 {
		b.fail(fmt.Errorf("%w: UPDATE of %s has no assignment; call Set or SetPatch with at least one field", ErrShape, q.table.Name))
		return
	}
	renderWith(b, q.ctes)
	keys := scopeKeysOf(q.table, q.from)
	b.pushScope(keys...)
	defer b.popScope()
	b.write("UPDATE ")
	q.table.renderFrom(b)
	b.write(" SET ")
	whole, touched := map[string]bool{}, map[string]bool{}
	b.withoutWindowAgg(func() {
		joinParts(b, len(q.sets), func(i int) {
			a := q.sets[i]
			if !checkAssignTable(b, q.table, a) {
				return
			}
			if !trackAssign(whole, touched, a) {
				b.fail(fmt.Errorf("%w: column %s assigned twice", ErrShape, a.col.name))
				return
			}
			a.renderAssign(b)
		})
	})
	if len(q.from) > 0 {
		b.write(" FROM ")
		// the target table is not visible to a LATERAL item in FROM
		joinParts(b, len(q.from), func(i int) {
			if isTypedNil(q.from[i]) {
				b.fail(fmt.Errorf("%w: nil item in UPDATE FROM", ErrShape))
				return
			}
			b.renderFromItem(q.from[i], keys[1:1+i])
		})
	}
	if !renderWhere(b, q.where) && !q.all {
		b.fail(fmt.Errorf("%w: UPDATE of %s without WHERE; add Where or call All()", ErrShape, q.table.Name))
		return
	}
	renderReturning(b, q.returning)
}

// ---------------------------------------------------------------------------
// DELETE
// ---------------------------------------------------------------------------

// DeleteQuery is an immutable DELETE.
type DeleteQuery struct {
	ctes      []CTE
	table     TableRef
	using     []FromItem
	where     []Pred
	all       bool
	returning []ReturningItem
}

// DeleteFrom starts a DELETE on t.
func DeleteFrom(t Table) DeleteQuery {
	if isTypedNil(t) {
		return DeleteQuery{}
	}
	return DeleteQuery{table: t.tableRef()}
}

func (DeleteQuery) cteBody()             {}
func (q DeleteQuery) outNames() []string { return returningNames(q.returning) }

func (q DeleteQuery) With(ctes ...CTE) DeleteQuery { q.ctes = app(q.ctes, ctes...); return q }

// Using adds DELETE ... USING items; join them to the target in Where.
func (q DeleteQuery) Using(items ...FromItem) DeleteQuery { q.using = app(q.using, items...); return q }

func (q DeleteQuery) Where(ps ...Pred) DeleteQuery { q.where = app(q.where, ps...); return q }

// All confirms that deleting every row is intended.
func (q DeleteQuery) All() DeleteQuery { q.all = true; return q }

func (q DeleteQuery) Returning(items ...ReturningItem) DeleteQuery {
	q.returning = app(q.returning, items...)
	return q
}

func (q DeleteQuery) render(b *builder) {
	if q.table.Name == "" {
		b.fail(fmt.Errorf("%w: DELETE needs a table", ErrShape))
		return
	}
	renderWith(b, q.ctes)
	keys := scopeKeysOf(q.table, q.using)
	b.pushScope(keys...)
	defer b.popScope()
	b.write("DELETE FROM ")
	q.table.renderFrom(b)
	if len(q.using) > 0 {
		b.write(" USING ")
		joinParts(b, len(q.using), func(i int) {
			if isTypedNil(q.using[i]) {
				b.fail(fmt.Errorf("%w: nil item in DELETE USING", ErrShape))
				return
			}
			b.renderFromItem(q.using[i], keys[1:1+i])
		})
	}
	if !renderWhere(b, q.where) && !q.all {
		b.fail(fmt.Errorf("%w: DELETE from %s without WHERE; add Where or call All()", ErrShape, q.table.Name))
		return
	}
	renderReturning(b, q.returning)
}
