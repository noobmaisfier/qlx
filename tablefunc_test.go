package qlx_test

import (
	"errors"
	"strings"
	"testing"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
)

func tableFuncCases() []goldenCase {
	x := q.NewField[int64]("x")
	n := q.NewField[int64]("n")
	arr := q.NewParam[[]int64]()
	w := q.NewWindow("w", q.Window().PartitionBy(Orders.UserID).OrderBy(Orders.ID.Asc()))
	series := q.GenerateSeries(q.Val[int64](1), q.Val[int64](5)).As("s", x)
	un := q.Unnest(arr).As("u", x).WithOrdinality(n)
	return []goldenCase{
		{name: "generate_series in FROM", stmt: q.Select(q.RefNum(series, x)).From(series)},
		{name: "unnest with ordinality", stmt: q.Select(q.RefNum(un, x), q.RefNum(un, n)).From(un)},
		{name: "unnest joined laterally to a table", stmt: q.Select(Users.ID, q.RefNum(un, x)).From(Users).CrossJoin(un)},
		{name: "named window reused", stmt: q.Select(
			q.RowNumber().Over(w.Spec()).As("rn"),
			q.SumBig(Orders.Total).Over(w.Extend().Rows(q.UnboundedPreceding, q.CurrentRow)).As("run")).
			From(Orders).Windows(w)},
	}
}

func TestTableFuncGolden(t *testing.T) { checkGolden(t, "tablefunc", tableFuncCases()) }

func TestUndefinedNamedWindowIsRefused(t *testing.T) {
	w := q.NewWindow("w", q.Window().OrderBy(Orders.ID.Asc()))
	_, _, err := q.SQL(q.Dialect{Version: q.PG19}, q.Select(q.RowNumber().Over(w.Spec())).From(Orders))
	if err == nil {
		t.Fatal("window used without being defined must fail")
	}
}

// A Spec() used as the body of another named window is a reference, not an
// empty window: WINDOW "w2" AS ("w"), never WINDOW "w2" AS ().
func TestWindowDefinedFromAnotherWindowSpec(t *testing.T) {
	w := q.NewWindow("w", q.Window().PartitionBy(Orders.UserID))
	w2 := q.NewWindow("w2", w.Spec())
	sql, _, err := q.SQL(q.Dialect{Version: q.PG18}, q.Select(q.RowNumber().Over(w2.Spec())).From(Orders).Windows(w, w2))
	if err != nil {
		t.Fatal(err)
	}
	if want := `"w2" AS ("w")`; !strings.Contains(sql, want) {
		t.Fatalf("sql = %s, want it to contain %s", sql, want)
	}
	if strings.Contains(sql, `"w2" AS ()`) {
		t.Fatalf("sql = %s, the reference to w was dropped", sql)
	}
	// Adding ORDER BY to a Spec() in OVER keeps the reference.
	sql, _, err = q.SQL(q.Dialect{Version: q.PG18}, q.Select(q.RowNumber().Over(w.Spec().OrderBy(Orders.ID.Desc()))).From(Orders).Windows(w))
	if err != nil {
		t.Fatal(err)
	}
	if want := `OVER ("w" ORDER BY "orders"."id" DESC)`; !strings.Contains(sql, want) {
		t.Fatalf("sql = %s, want it to contain %s", sql, want)
	}
	// PARTITION BY on a referencing window is refused by PostgreSQL, so it
	// is refused here instead of being dropped or emitted.
	_, err = q.Render(q.Dialect{Version: q.PG18}, q.Select(q.RowNumber().Over(w.Spec().PartitionBy(Orders.UserID))).From(Orders).Windows(w))
	if !errors.Is(err, q.ErrShape) {
		t.Fatalf("PARTITION BY on a referencing window: got %v, want ErrShape", err)
	}
}

func TestTableFuncValidationFixes(t *testing.T) {
	d := q.Dialect{Version: q.PG18}
	x := q.NewField[int64]("x")
	arr := q.NewParam[[]int64]()

	nilCol := q.GenerateSeries(q.Val[int64](1), q.Val[int64](5)).As("s", nil)
	if _, err := q.Render(d, q.Select(q.Val(1)).From(nilCol)); !errors.Is(err, q.ErrShape) {
		t.Errorf("TableFunc.As(nil): want ErrShape, got %v", err)
	}

	emptyOrd := q.Unnest(arr).As("u", x).WithOrdinality(q.NewField[int64](""))
	if _, err := q.Render(d, q.Select(q.RefNum(emptyOrd, x)).From(emptyOrd)); !errors.Is(err, q.ErrInvalidIdent) {
		t.Errorf("TableFunc.WithOrdinality(empty): want ErrInvalidIdent, got %v", err)
	}
}
