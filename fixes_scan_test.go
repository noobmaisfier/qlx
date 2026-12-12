package qlx_test

import (
	"errors"
	"strings"
	"testing"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
)

// EXCLUDE is only valid after a frame clause; without one PostgreSQL rejects
// the statement, so it must not be dropped silently.
func TestWindowExcludeNeedsFrame(t *testing.T) {
	d := q.Dialect{Version: q.PG18}
	_, err := q.Render(d, q.Select(q.RowNumber().Over(q.Window().ExcludeCurrentRow()).As("r")).From(Users))
	if !errors.Is(err, q.ErrShape) {
		t.Fatalf("EXCLUDE without a frame: got %v, want ErrShape", err)
	}
	st, err := q.Render(d, q.Select(q.RowNumber().Over(q.Window().OrderBy(Users.ID.Asc()).
		Rows(q.UnboundedPreceding, q.CurrentRow).ExcludeCurrentRow()).As("r")).From(Users))
	if err != nil || !strings.Contains(st.SQL, "EXCLUDE CURRENT ROW") {
		t.Fatalf("EXCLUDE with a frame: %v %q", err, st.SQL)
	}
}

// Within one WINDOW clause a definition may only reference a window defined
// before it (PostgreSQL: "window \"w\" does not exist" otherwise).
func TestWindowReferenceMustBeDefinedEarlier(t *testing.T) {
	d := q.Dialect{Version: q.PG18}
	w := q.NewWindow("w", q.Window().PartitionBy(Users.Tier))
	w2 := q.NewWindow("w2", w.Spec())
	sel := q.Select(q.RowNumber().Over(w2.Spec()).As("r")).From(Users)

	_, err := q.Render(d, sel.Windows(w2, w))
	if !errors.Is(err, q.ErrScope) {
		t.Fatalf("forward window reference: got %v, want ErrScope", err)
	}
	st, err := q.Render(d, sel.Windows(w, w2))
	if err != nil || !strings.Contains(st.SQL, `"w2" AS ("w")`) {
		t.Fatalf("earlier window reference: %v %q", err, st.SQL)
	}
}

// Of, NoWait and SkipLocked set fields of the locking clause: calling them
// before the clause must keep them, not drop them.
func TestLockModifiersBeforeLockClause(t *testing.T) {
	d := q.Dialect{Version: q.PG18}
	st, err := q.Render(d, q.Select(Users.ID).From(Users).Of(Users).SkipLocked().ForUpdate())
	if err != nil || !strings.Contains(st.SQL, `FOR UPDATE OF "users" SKIP LOCKED`) {
		t.Fatalf("modifiers before the lock: %v %q", err, st.SQL)
	}
	if _, err := q.Render(d, q.Select(Users.ID).From(Users).SkipLocked()); !errors.Is(err, q.ErrShape) {
		t.Fatalf("SkipLocked alone: got %v, want ErrShape", err)
	}
}

// A column of the enclosing query used in a subquery is still ungrouped when
// the enclosing query groups, as PostgreSQL reports ("subquery uses ungrouped
// column ... from outer query").
func TestGroupingCheckSeesOuterColumnsInSubqueries(t *testing.T) {
	d := q.Dialect{Version: q.PG18}
	other := q.TableRef{Name: "other", PK: []string{"id"}}
	otherID := q.NewNumCol[int64](other, "id")

	sub := q.Select(Users.Tier).From(other).Where(otherID.EqX(Users.ID)).Limit(1)
	_, err := q.Render(d, q.Select(q.Scalar(sub, Users.Tier)).From(Users).GroupBy(Users.Balance))
	if !errors.Is(err, q.ErrShape) {
		t.Fatalf("outer column in a subquery: got %v, want ErrShape", err)
	}

	// An outer column inside the subquery's own aggregate is exempt, as the
	// server accepts it.
	aggSub := q.Select(q.Count(Users.ID).As("c")).From(other)
	if _, err := q.Render(d, q.Select(q.Scalar(aggSub, q.CountAll().As("c"))).From(Users).GroupBy(Users.Balance)); err != nil {
		t.Fatalf("outer column inside the subquery aggregate: %v", err)
	}
}
