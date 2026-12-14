package qlx_test

import (
	"errors"
	"strings"
	"testing"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
)

// aggViaFunc is an aggregate smuggled into an Expr through FuncCall +
// Named.As, which the Go types otherwise keep out of WHERE, SET, VALUES
// and RETURNING.
func aggViaFunc() q.Expr[int64] {
	return q.FuncCall[int64]("", "f", q.CountAll().As("c"))
}

func wantErrShape(t *testing.T, name string, st q.Statement) {
	t.Helper()
	if _, err := q.Render(q.Dialect{Version: q.PG19}, st); !errors.Is(err, q.ErrShape) {
		t.Errorf("%s: want ErrShape, got %v", name, err)
	}
}

func wantOK(t *testing.T, name string, st q.Statement) string {
	t.Helper()
	sql, _, err := q.SQL(q.Dialect{Version: q.PG19}, st)
	if err != nil {
		t.Errorf("%s: %v", name, err)
	}
	return sql
}

// EXCLUDED.<col> is legal only in ON CONFLICT DO UPDATE SET / WHERE.
func TestExcludedOnlyInDoUpdate(t *testing.T) {
	bad := map[string]q.Statement{
		"select list": q.Select(Users.Tier.Excluded()).From(Users),
		"update set": q.Update(Users).Set(Users.Tier.ToX(Users.Tier.Excluded())).
			Where(Users.ID.Eq(1)),
		"insert values": q.InsertInto(Users).Row(Users.Email.To("a@b"), Users.Tier.ToX(Users.Tier.Excluded())),
		"returning":     q.InsertInto(Users).Row(Users.Email.To("a@b")).Returning(Users.Tier.Excluded()),
		"merge set": q.Merge(Accounts).Using(Users).On(Accounts.ID.EqX(Users.ID)).
			WhenMatched().ThenUpdate(Accounts.Balance.ToX(Accounts.Balance.Excluded())),
	}
	for name, st := range bad {
		wantErrShape(t, name, st)
	}

	sql := wantOK(t, "do update set", q.InsertInto(Users).
		Row(Users.Email.To("a@b"), Users.Tier.To("pro")).
		OnConflict(Users.Email).DoUpdate(Users.Tier.ToX(Users.Tier.Excluded())))
	if !strings.Contains(sql, `DO UPDATE SET "tier" = EXCLUDED."tier"`) {
		t.Errorf("do update set: %q", sql)
	}
	sql = wantOK(t, "do update where", q.InsertInto(Users).
		Row(Users.Email.To("a@b"), Users.Tier.To("pro")).
		OnConflict(Users.Email).DoUpdateWhere(Users.Balance.GtX(Users.Balance.Excluded()),
		Users.Tier.ToX(Users.Tier.Excluded())))
	if !strings.Contains(sql, `WHERE "users"."balance" > EXCLUDED."balance"`) {
		t.Errorf("do update where: %q", sql)
	}
}

// Aggregates are refused in the clauses PostgreSQL forbids them in, even
// when they arrive through Named / FuncCall.
func TestAggregatesRefusedOutsideAggClauses(t *testing.T) {
	bad := map[string]q.Statement{
		"where via FuncCall": q.Select(Users.ID).From(Users).Where(aggViaFunc().Eq(1)),
		"group by":           q.Select(Users.ID).From(Users).GroupBy(q.CountAll().As("c")),
		"returning": q.Update(Users).Set(Users.Balance.To(1)).Where(Users.ID.Eq(1)).
			Returning(q.CountAll().As("c")),
		"join on": q.Select(Users.ID).From(Users).Join(Orders).
			On(aggViaFunc().EqX(Orders.UserID)),
		"update set": q.Update(Users).Set(Users.Balance.ToX(aggViaFunc())).Where(Users.ID.Eq(1)),
		"insert values": q.InsertInto(Users).Row(Users.Email.To("a@b"),
			Users.Balance.ToX(aggViaFunc())),
		"do update set": q.InsertInto(Users).Row(Users.Email.To("a@b")).
			OnConflict(Users.Email).DoUpdate(Users.Balance.ToX(aggViaFunc())),
		"merge on": q.Merge(Accounts).Using(Users).On(aggViaFunc().EqX(Accounts.ID)).
			WhenMatched().ThenDelete(),
		"merge when": q.Merge(Accounts).Using(Users).On(Accounts.ID.EqX(Users.ID)).
			WhenMatched(aggViaFunc().Eq(1)).ThenDelete(),
		"merge update": q.Merge(Accounts).Using(Users).On(Accounts.ID.EqX(Users.ID)).
			WhenMatched().ThenUpdate(Accounts.Balance.ToX(aggViaFunc())),
		"merge insert": q.Merge(Accounts).Using(Users).On(Accounts.ID.EqX(Users.ID)).
			WhenNotMatched().ThenInsert(Accounts.ID.To(1), Accounts.Balance.ToX(aggViaFunc())),
		"filter":     q.Select(q.CountAll().Filter(aggViaFunc().Eq(1))).From(Users),
		"copy where": q.CopyIn(Users).Where(aggViaFunc().Eq(1)),
	}
	for name, st := range bad {
		wantErrShape(t, name, st)
	}

	// HAVING and ORDER BY stay legal (post-aggregation), as do aggregates
	// in a subquery's own select list.
	wantOK(t, "having", q.Select(Orders.UserID, q.CountAll()).From(Orders).
		GroupBy(Orders.UserID).Having(q.CountAll().Gt(0)))
	wantOK(t, "order by", q.Select(Orders.UserID, q.CountAll()).From(Orders).
		GroupBy(Orders.UserID).OrderBy(q.CountAll().Desc()))
	wantOK(t, "subquery select list", q.Select(Users.ID).From(Users).
		Where(q.Exists(q.Select(q.CountAll()).From(Orders))))
	wantOK(t, "select list", q.Select(q.CountAll()).From(Users))
}

// Window functions are refused inside aggregate arguments and inside
// window specs, but DISTINCT ON is not a window context.
func TestWindowsRefusedInAggregatesAndSpecs(t *testing.T) {
	bad := map[string]q.Statement{
		"window in aggregate arg": q.Select(q.SumBig(q.RowNumber().Over(q.Window()))).From(Users),
		"window in partition": q.Select(q.RowNumber().Over(
			q.Window().PartitionBy(q.RowNumber().Over(q.Window())))).From(Users),
		"window in spec order": q.Select(q.RowNumber().Over(
			q.Window().OrderBy(q.RowNumber().Over(q.Window()).Asc()))).From(Users),
	}
	for name, st := range bad {
		wantErrShape(t, name, st)
	}

	// PostgreSQL accepts SELECT DISTINCT ON (row_number() OVER ()) 1 across PG16+.
	for _, ver := range []int{q.PG16, q.PG17, q.PG18, q.PG19} {
		st, err := q.Render(q.Dialect{Version: ver}, q.Select(Users.ID).From(Users).
			DistinctOn(q.RowNumber().Over(q.Window())))
		if err != nil {
			t.Errorf("window in distinct on at PG%d: unexpected err %v", ver, err)
		} else if !strings.Contains(st.SQL, "DISTINCT ON (row_number() OVER ())") {
			t.Errorf("window in distinct on at PG%d: %q", ver, st.SQL)
		}
	}

	// An aggregate *over* a grouped column stays legal, and an aggregate
	// inside a window spec is left to the server (not widened here).
	wantOK(t, "window over grouped aggregate", q.Select(Orders.Total,
		q.SumBig(Orders.Total).Over(q.Window())).From(Orders).GroupBy(Orders.Total))
	wantOK(t, "aggregate in spec", q.Select(q.RowNumber().Over(
		q.Window().PartitionBy(q.CountAll().As("c")))).From(Users))
}

// INSERT ... VALUES expressions cannot reference the target table; the
// target scope is cut while they render (outer scopes stay visible to
// scalar subqueries).
func TestInsertValuesTargetScopeCut(t *testing.T) {
	st := q.InsertInto(Users).Row(Users.Email.To("a@b"), Users.Balance.ToX(Users.ID))
	if _, err := q.Render(q.Dialect{Version: q.PG19}, st); !errors.Is(err, q.ErrScope) {
		t.Errorf("values referencing target: want ErrScope, got %v", err)
	}

	scalar := q.Scalar(q.Select(Orders.Status.As("s")).From(Orders), q.NewField[string]("s"))
	sql := wantOK(t, "scalar subquery in values", q.InsertInto(Users).
		Row(Users.Email.To("a@b"), Users.Nickname.ToX(scalar)))
	if !strings.Contains(sql, "SELECT") {
		t.Errorf("scalar subquery in values: %q", sql)
	}
}

// References into derived tables, CTEs and VALUES must be grouped
// exactly in a grouped query: no primary-key exemption.
func TestGroupingDerivedReferences(t *testing.T) {
	sub := q.Select(Users.ID.As("id"), Users.Email.As("email")).From(Users)
	d := q.Subquery(sub, "d")
	idRef := q.RefNum(d, Users.ID.As("id"))
	emailRef := q.RefText(d, Users.Email.As("email"))

	wantErrShape(t, "derived ungrouped",
		q.Select(emailRef, q.CountAll()).From(d))
	wantErrShape(t, "derived partially grouped",
		q.Select(idRef, emailRef, q.CountAll()).From(d).GroupBy(idRef))
	wantOK(t, "derived grouped", q.Select(emailRef, q.CountAll()).From(d).GroupBy(emailRef))
	wantOK(t, "derived inside aggregate", q.Select(q.Count(emailRef)).From(d))

	cte := q.NewCTE("c", q.Select(Users.ID.As("id"), Users.Email.As("email")).From(Users))
	cEmail := q.RefText(cte, Users.Email.As("email"))
	wantErrShape(t, "cte ungrouped", q.Select(cEmail, q.CountAll()).From(cte))
	wantOK(t, "cte grouped", q.Select(cEmail, q.CountAll()).From(cte).GroupBy(cEmail))

	vt := q.Values2("v", q.NewField[int64]("id"), q.NewField[string]("email"),
		q.Row2[int64, string]{1, "a@b"})
	vEmail := q.RefText(vt, q.NewField[string]("email"))
	wantErrShape(t, "values ungrouped", q.Select(vEmail, q.CountAll()).From(vt))
	wantOK(t, "values grouped", q.Select(vEmail, q.CountAll()).From(vt).GroupBy(vEmail))
}

// A typed-nil slice is SQL NULL: Eq/Ne render IS NULL / IS NOT NULL and
// In separates a nil element into its own IS NULL.
func TestEqNeInTypedNilSlice(t *testing.T) {
	tr := q.TableRef{Schema: "public", Name: "files"}
	data := q.NewCol[qt.Null[[]byte]](tr, "data")
	blob := q.NewCol[[]byte](tr, "blob")
	sel := func(p q.Pred) string {
		s, _, err := q.SQL(q.Dialect{Version: q.PG19}, q.Select(data).From(tr).Where(p))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	cases := []struct{ got, want string }{
		{sel(data.Eq(qt.Some[[]byte](nil))), `IS NULL`},
		{sel(data.Ne(qt.Some[[]byte](nil))), `IS NOT NULL`},
		{sel(data.Eq(qt.Some([]byte{1}))), `= $1`},
		{sel(blob.Eq(nil)), `IS NULL`},
	}
	for _, c := range cases {
		if !strings.HasSuffix(c.got, c.want) {
			t.Errorf("got %q, want suffix %q", c.got, c.want)
		}
	}
	if got := sel(data.In(qt.Some[[]byte](nil))); strings.Contains(got, "= ANY") || !strings.HasSuffix(got, "IS NULL") {
		t.Errorf("In only nil slice: %q", got)
	}
	if got := sel(data.In(qt.Some[[]byte](nil), qt.Some([]byte{1}))); !strings.Contains(got, "= ANY($1)") || !strings.Contains(got, "IS NULL") || strings.Contains(got, "$2") {
		t.Errorf("In with nil slice element: %q", got)
	}
	if got := sel(blob.In(nil, []byte{1})); !strings.Contains(got, "= ANY($1)") || !strings.Contains(got, "IS NULL") {
		t.Errorf("In with plain nil slice element: %q", got)
	}
}

// CopyIn.Target refuses an ONLY table, like the COPY rendering does.
func TestCopyTargetRefusesOnly(t *testing.T) {
	if _, _, _, err := q.CopyIn(Users.Only(), Users.Email).Target(); !errors.Is(err, q.ErrShape) {
		t.Errorf("ONLY target: want ErrShape, got %v", err)
	}
	schema, table, cols, err := q.CopyIn(Users, Users.Email).Target()
	if err != nil || schema != "public" || table != "users" || len(cols) != 1 || cols[0] != "email" {
		t.Errorf("plain target: %q %q %v %v", schema, table, cols, err)
	}
}

// JSON_OBJECTAGG / JSON_ARRAYAGG are aggregates too: the noAgg guard
// covers them, not just aggNode.
func TestJSONAggRefusedOutsideAggClauses(t *testing.T) {
	agg := q.JSONObjectAgg(q.JSONKV(q.Val("k"), Orders.Total)).Expr()
	_ = wantOK(t, "select list", q.Select(agg).From(Orders))
	wantErrShape(t, "group by", q.Select(Orders.ID).From(Orders).GroupBy(agg))
}

// The FILTER of a JSON aggregate forbids aggregates and window functions
// exactly like an aggNode FILTER (withoutWindowAgg, not just
// withoutWindow): a smuggled aggregate or a window call there is ErrShape.
func TestJSONAggFilterForbidsAggAndWindow(t *testing.T) {
	wantErrShape(t, "objectagg filter aggregate",
		q.Select(q.JSONObjectAgg(q.JSONKV(q.Val("k"), Orders.Total)).Filter(aggViaFunc().Eq(1)).Expr()).From(Orders))
	wantErrShape(t, "arrayagg filter aggregate",
		q.Select(q.JSONArrayAgg(Orders.ID).Filter(aggViaFunc().Eq(1)).Expr()).From(Orders))
	wantErrShape(t, "arrayagg filter window",
		q.Select(q.JSONArrayAgg(Orders.ID).Filter(q.RowNumber().Over(q.Window()).Eq(1)).Expr()).From(Orders))
	wantErrShape(t, "objectagg filter window",
		q.Select(q.JSONObjectAgg(q.JSONKV(q.Val("k"), Orders.Total)).Filter(q.RowNumber().Over(q.Window()).Eq(1)).Expr()).From(Orders))

	// An ordinary predicate in FILTER still renders.
	sql := wantOK(t, "arrayagg filter plain predicate",
		q.Select(q.JSONArrayAgg(Orders.ID).Filter(Orders.Total.Gt(0)).Expr()).From(Orders))
	if !strings.Contains(sql, "FILTER (WHERE") {
		t.Errorf("plain filter lost: %q", sql)
	}
}

// A Ref on a base-table column is functionally dependent like the plain
// column: grouped by the primary key, or by the column itself, it passes;
// grouped by neither, it is refused. The equivalence does not extend to
// derived sources: grouping by one output column of a subquery does not
// cover another output column of the same underlying column.
func TestGroupingRefOnBaseTable(t *testing.T) {
	_ = wantOK(t, "ref grouped by pk",
		q.Select(q.Ref(Users, Users.Email.As("email")), q.CountAll().As("c")).From(Users).GroupBy(Users.ID))
	_ = wantOK(t, "ref grouped by its column",
		q.Select(q.Ref(Users, Users.Email), q.CountAll().As("c")).From(Users).GroupBy(Users.Email))
	_ = wantOK(t, "ref grouped by ref",
		q.Select(q.Ref(Users, Users.Email.As("email")), q.CountAll().As("c")).From(Users).GroupBy(q.Ref(Users, Users.Email.As("email"))))
	wantErrShape(t, "ref grouped by neither",
		q.Select(q.Ref(Users, Users.Email.As("email")), q.CountAll().As("c")).From(Users).GroupBy(Users.Tier))
	sub := q.Subquery(q.Select(Users.Email.As("em"), Users.Email.As("email")).From(Users), "sub")
	wantErrShape(t, "derived sibling output not covered",
		q.Select(q.Ref(sub, Users.Email.As("em")), q.CountAll().As("c")).From(sub).GroupBy(q.Ref(sub, Users.Email.As("email"))))
	_ = wantOK(t, "derived grouped by itself",
		q.Select(q.Ref(sub, Users.Email.As("em")), q.CountAll().As("c")).From(sub).GroupBy(q.Ref(sub, Users.Email.As("em"))))
}

func TestSubqueryPredicatesRequireOneColumn(t *testing.T) {
	sub2 := q.Select(Orders.ID, Orders.UserID).From(Orders)
	for name, pred := range map[string]q.Pred{
		"InSelect":    q.InSelect(Users.ID.Expr, sub2),
		"NotInSelect": q.NotInSelect(Users.ID, sub2),
		"AnySelect":   q.AnySelect(Users.ID, q.OpEq, sub2),
		"AllSelect":   q.AllSelect(Users.ID, q.OpNe, sub2),
	} {
		wantErrShape(t, name, q.Select(Users.ID).From(Users).Where(pred))
	}
}

func TestJoinUsingValidation(t *testing.T) {
	wantErrShape(t, "Using empty", q.Select(Users.ID).From(Users).Join(Orders).Using())
	wantErrShape(t, "Using empty col name", q.Select(Users.ID).From(Users).Join(Orders).Using("id", ""))
	wantErrShape(t, "Using duplicate col", q.Select(Users.ID).From(Users).Join(Orders).Using("id", "id"))
	wantErrShape(t, "zero JoinBuilder On", (q.JoinBuilder{}).On(q.True))
	wantErrShape(t, "zero JoinBuilder Using", (q.JoinBuilder{}).Using("id"))
}

func TestSumAndAvgNumericRender(t *testing.T) {
	amt := q.NewCol[qt.Numeric](Orders.TableRef, "amount")
	amtN := q.NewCol[qt.Null[qt.Numeric]](Orders.TableRef, "amount_opt")
	sql, args, err := q.SQL(q.Dialect{Version: q.PG18},
		q.Select(q.SumNumeric(amt), q.SumNumeric(amtN), q.AvgNumeric(amt)).From(Orders))
	if err != nil {
		t.Fatal(err)
	}
	want := `SELECT sum("orders"."amount"), sum("orders"."amount_opt"), avg("orders"."amount") FROM "public"."orders"`
	if sql != want || len(args) != 0 {
		t.Fatalf("got SQL=%q args=%v, want %q", sql, args, want)
	}
}
