package qlx_test

import (
	"errors"
	"math"
	"net/netip"
	"strings"
	"testing"
	"time"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
)

func TestPrecedenceAndDoubleNegationFixes(t *testing.T) {
	d18 := q.Dialect{Version: q.PG18}

	// Test(Pred) inside Eq/Ne must parenthesise comparisons and NOT.
	st, err := q.Render(d18, q.Select(Users.ID).From(Users).Where(q.Test(Users.ID.Eq(1)).Eq(true)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.SQL, `("users"."id" = $1) = $2`) {
		t.Errorf("Test(Eq).Eq missing parens: %s", st.SQL)
	}

	// Not(pred).IsTrue() must parenthesise NOT (...) because IS TRUE binds tighter in PostgreSQL.
	st, err = q.Render(d18, q.Select(Users.ID).From(Users).Where(q.Not(Users.ID.Eq(1)).IsTrue()))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.SQL, `(NOT ("users"."id" = $1)) IS TRUE`) {
		t.Errorf("Not(Eq).IsTrue missing parens: %s", st.SQL)
	}

	// Absent Pred.IsTrue() should stay absent rather than panicking.
	st, err = q.Render(d18, q.Select(Users.ID).From(Users).Where(q.Pred{}.IsTrue()))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(st.SQL, "WHERE") {
		t.Errorf("absent Pred.IsTrue should drop WHERE: %s", st.SQL)
	}

	// NotNull on PG < 19 unwraps its inner node, so compound arithmetic must still parenthesise.
	nn := q.NotNull(q.Nullable(Users.Balance.Add(1)))
	st, err = q.Render(d18, q.Select(q.NumExpr[int64]{Expr: nn}.Mul(2)).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.SQL, `("users"."balance" + $1) * $2`) {
		t.Errorf("NotNull arithmetic precedence broken on PG18: %s", st.SQL)
	}

	// Neg().Neg() must never emit "--" (an SQL line comment).
	st, err = q.Render(d18, q.Select(Users.Balance.Neg().Neg(), Users.ID).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(st.SQL, "--") {
		t.Errorf("Neg().Neg() emitted SQL comment: %s", st.SQL)
	}
	if !strings.Contains(st.SQL, `-(-"users"."balance")`) {
		t.Errorf("unexpected Neg().Neg() SQL: %s", st.SQL)
	}
}

func TestWindowStateAndGroupingFixes(t *testing.T) {
	d := q.Dialect{Version: q.PG18}

	// Nested SELECT inside WHERE must reset noWindow so legal subquery windows render.
	subWin := q.Select(Users.ID).From(Users).Where(
		q.Exists(q.Select(q.RowNumber().Over(q.Window())).From(Orders)),
	)
	if _, err := q.Render(d, subWin); err != nil {
		t.Fatalf("window in EXISTS subquery failed: %v", err)
	}

	// Disallowed window positions must fail with ErrShape.
	badWin := map[string]q.Statement{
		"UPDATE SET":    q.Update(Users).Set(Users.Balance.ToX(q.RowNumber().Over(q.Window()))).Where(Users.ID.Eq(1)),
		"RETURNING":     q.Update(Users).Set(Users.Balance.To(1)).Where(Users.ID.Eq(1)).Returning(q.RowNumber().Over(q.Window()).As("rn")),
		"INSERT VALUES": q.InsertInto(Users).Row(Users.Email.To("a@b"), Users.Balance.ToX(q.RowNumber().Over(q.Window()))),
		"ON CONFLICT DO UPDATE": q.InsertInto(Users).Row(Users.Email.To("a@b")).
			OnConflict(Users.Email).DoUpdate(Users.Balance.ToX(q.RowNumber().Over(q.Window()))),
		"FILTER": q.Select(q.CountAll().Filter(q.RowNumber().Over(q.Window()).Eq(1))).From(Users),
		"MERGE WHEN": q.Merge(Accounts).Using(Users).On(Accounts.ID.EqX(Users.ID)).
			WhenMatched(q.RowNumber().Over(q.Window()).Eq(1)).ThenDelete(),
		"MERGE UPDATE": q.Merge(Accounts).Using(Users).On(Accounts.ID.EqX(Users.ID)).
			WhenMatched().ThenUpdate(Accounts.Balance.ToX(q.RowNumber().Over(q.Window()))),
		"MERGE INSERT": q.Merge(Accounts).Using(Users).On(Accounts.ID.EqX(Users.ID)).
			WhenNotMatched().ThenInsert(Accounts.ID.ToX(q.RowNumber().Over(q.Window())), Accounts.Balance.To(0)),
		"COPY WHERE": q.CopyIn(Users).Where(q.RowNumber().Over(q.Window()).Eq(1)),
	}
	for name, st := range badWin {
		if _, err := q.Render(d, st); !errors.Is(err, q.ErrShape) {
			t.Errorf("%s with window: want ErrShape, got %v", name, err)
		}
	}

	// checkGrouping must check WINDOW definitions and DISTINCT ON.
	w := q.NewWindow("w", q.Window().PartitionBy(Users.Email))
	if _, err := q.Render(d, q.Select(q.CountAll(), q.RowNumber().Over(w.Spec())).From(Users).Windows(w)); !errors.Is(err, q.ErrShape) {
		t.Errorf("ungrouped column in named WINDOW: want ErrShape, got %v", err)
	}
	if _, err := q.Render(d, q.Select(Orders.UserID, q.CountAll()).DistinctOn(Orders.Total).From(Orders).GroupBy(Orders.UserID)); !errors.Is(err, q.ErrShape) {
		t.Errorf("ungrouped column in DISTINCT ON: want ErrShape, got %v", err)
	}
}

func TestCTEAndImplicitLateralScopeFixes(t *testing.T) {
	d := q.Dialect{Version: q.PG18}
	c := q.NewCTE("c", q.Select(Users.ID).From(Users))

	// CTEs not in FROM/JOIN/USING (or only present under a different alias) are out of scope.
	if _, err := q.Render(d, q.Select(q.RefNum(c, Users.ID)).With(c).From(Orders)); !errors.Is(err, q.ErrScope) {
		t.Errorf("unreferenced CTE: want ErrScope, got %v", err)
	}
	if _, err := q.Render(d, q.Select(q.RefNum(c, Users.ID)).With(c).From(c.As("c2"))); !errors.Is(err, q.ErrScope) {
		t.Errorf("unaliased ref to aliased CTE: want ErrScope, got %v", err)
	}

	// Referencing via the alias in FROM works.
	c2 := c.As("c2")
	if _, err := q.Render(d, q.Select(q.RefNum(c2, Users.ID)).With(c).From(c2)); err != nil {
		t.Errorf("aliased CTE in FROM: %v", err)
	}

	// TableFunc / JSONTable / XMLTable are implicitly LATERAL: cannot see items after them.
	nField := q.NewField[int64]("n")
	tf := q.GenerateSeries(q.Val[int64](1), Users.ID).As("g", nField)
	if _, err := q.Render(d, q.Select(q.Ref(tf, nField)).From(tf).Join(Users).On(q.True)); !errors.Is(err, q.ErrScope) {
		t.Errorf("TableFunc before Users: want ErrScope, got %v", err)
	}
	if _, err := q.Render(d, q.Select(q.Ref(tf, nField)).From(Users).CrossJoin(tf)); err != nil {
		t.Errorf("TableFunc after Users: %v", err)
	}

	jtCol := q.JSONColOrdinality(nField)
	docCol := q.NewCol[qt.RawJSON](Orders.TableRef, "payload")
	jt := q.JSONTable(docCol, q.Root(), "jt", jtCol)
	if _, err := q.Render(d, q.Select(q.Ref(jt, nField)).From(jt).Join(Orders).On(q.True)); !errors.Is(err, q.ErrScope) {
		t.Errorf("JSONTable before Orders: want ErrScope, got %v", err)
	}

	xmlCol := q.NewCol[qt.XML](Orders.TableRef, "xdoc")
	xt := q.XMLTable(q.Val("/r"), xmlCol, "xt", q.XMLColOrdinality(nField))
	if _, err := q.Render(d, q.Select(q.Ref(xt, nField)).From(xt).Join(Orders).On(q.True)); !errors.Is(err, q.ErrScope) {
		t.Errorf("XMLTable before Orders: want ErrScope, got %v", err)
	}
}

func TestParamCastsAndUtilityAliasesFixes(t *testing.T) {
	d := q.Dialect{Version: q.PG18}

	// LagBy/LeadBy/LagDefault/LeadDefault cast offset to ::int4 and bind int32.
	st, err := q.Render(d, q.Select(
		q.LagBy(Users.Email, 2).Over(q.Window()),
		q.LeadDefault(Users.Email, 3, "none").Over(q.Window()),
	).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.SQL, `$1::int4`) || !strings.Contains(st.SQL, `$2::int4`) {
		t.Errorf("lag/lead offset missing ::int4 cast: %s", st.SQL)
	}
	args, err := st.Args()
	if err != nil || args[0] != int32(2) || args[1] != int32(3) {
		t.Errorf("lag/lead args = %#v, err=%v; want int32(2), int32(3)", args, err)
	}
	if _, err := q.Render(d, q.Select(q.LagBy(Users.Email, math.MaxInt64).Over(q.Window())).From(Users)); !errors.Is(err, q.ErrParams) {
		t.Errorf("lag overflow: want ErrParams, got %v", err)
	}

	// pgTypeName supports Interval, Timestamptz, netip.Addr/Prefix, slices.
	iv := q.NewField[qt.Interval]("iv")
	ip := q.NewField[netip.Addr]("ip")
	arr := q.NewField[[]int32]("a")
	ts := q.NewField[qt.Timestamptz]("ts")
	vt := q.Values4("v", iv, ip, arr, ts, q.Row4[qt.Interval, netip.Addr, []int32, qt.Timestamptz]{
		A: qt.Interval{Days: 1},
		B: netip.MustParseAddr("127.0.0.1"),
		C: []int32{1, 2},
		D: qt.TimestamptzOf(time.Unix(0, 0).UTC()),
	})
	st, err = q.Render(d, q.Select(q.Ref(vt, iv)).From(vt))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`$1::interval`, `$2::inet`, `$3::int4[]`, `$4::timestamptz`} {
		if !strings.Contains(st.SQL, want) {
			t.Errorf("VALUES missing cast %s in %s", want, st.SQL)
		}
	}

	// ArgT(Val(qt.None[T]()), ...) still casts to target PgType.
	st, err = q.Render(d, q.Select(q.FuncCall[qt.Null[int32]]("pg_catalog", "length", q.ArgT(q.Val(qt.None[string]()), q.PgText))).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.SQL, `CAST($1 AS text)`) {
		t.Errorf("ArgT(Val(None)) missing CAST: %s", st.SQL)
	}

	// Utility commands reject aliased tables.
	u := Users.As("u")
	for name, stmt := range map[string]q.Statement{
		"Truncate":  q.Truncate(u),
		"LockTable": q.LockTable(q.LockAccessShare, false, u),
		"Vacuum":    q.Vacuum(nil, q.Target(u)),
		"CopyIn":    q.CopyIn(u),
		"CopyOut":   q.CopyTableOut(u),
		"Grant":     q.Grant(q.PrivSelect).OnTables(u).To(q.PublicRole),
		"Cluster":   q.Cluster(u, "idx"),
		"Repack":    q.Repack(nil, u, ""),
	} {
		if _, err := q.Render(q.Dialect{Version: q.PG19}, stmt); !errors.Is(err, q.ErrShape) {
			t.Errorf("%s with aliased table: want ErrShape, got %v", name, err)
		}
	}
}

func TestShapeValidationAndNilGuardFixes(t *testing.T) {
	d := q.Dialect{Version: q.PG18}

	if _, err := q.Render(d, q.Select(q.JSONArray(Users.ID).OrderBy(Users.ID.Asc()).Expr()).From(Users)); !errors.Is(err, q.ErrShape) {
		t.Errorf("JSONArray.OrderBy: want ErrShape, got %v", err)
	}
	if _, err := q.Render(d, q.InsertInto(Users).Row(Users.Email.To("a@b")).
		OnConflict(Users.Email).DoUpdate(Users.Balance.To(1), Users.Balance.To(2))); !errors.Is(err, q.ErrShape) {
		t.Errorf("DoUpdate duplicate col: want ErrShape, got %v", err)
	}
	if _, err := q.Render(d, q.InsertInto(Users).Row(Users.Email.To("a@b")).
		OnConflict(Users.Email).DoNothing().ForUpdate()); !errors.Is(err, q.ErrShape) {
		t.Errorf("DoNothing.ForUpdate: want ErrShape, got %v", err)
	}
	if _, err := q.Render(d, q.InsertInto(Users).Row(Users.Email.To("a@b")).ForUpdate()); !errors.Is(err, q.ErrShape) {
		t.Errorf("Insert.ForUpdate without OnConflict: want ErrShape, got %v", err)
	}

	treeSearch := q.Recursive("t", q.Select(Users.ID).From(Users), func(self q.CTE) q.Query {
		return q.Select(Users.ID).From(Users)
	}).SearchDepthFirst("ord")
	if _, err := q.Render(d, q.Select(q.RefNum(treeSearch, Users.ID)).With(treeSearch).From(treeSearch)); !errors.Is(err, q.ErrShape) {
		t.Errorf("SearchDepthFirst without BY columns: want ErrShape, got %v", err)
	}
	treeCycle := q.Recursive("t", q.Select(Users.ID).From(Users), func(self q.CTE) q.Query {
		return q.Select(Users.ID).From(Users)
	}).Cycle("mark", "path")
	if _, err := q.Render(d, q.Select(q.RefNum(treeCycle, Users.ID)).With(treeCycle).From(treeCycle)); !errors.Is(err, q.ErrShape) {
		t.Errorf("Cycle without BY columns: want ErrShape, got %v", err)
	}

	// Nil statements / operands must return ErrShape rather than panic.
	if _, _, err := q.DefaultShapes.Resolve(d, nil); !errors.Is(err, q.ErrShape) {
		t.Errorf("DefaultShapes.Resolve(nil): want ErrShape, got %v", err)
	}
	if _, err := q.Render(d, q.Prepare("p", nil)); !errors.Is(err, q.ErrShape) {
		t.Errorf("Prepare(nil): want ErrShape, got %v", err)
	}
	if _, err := q.Render(d, q.Explain(nil)); !errors.Is(err, q.ErrShape) {
		t.Errorf("Explain(nil): want ErrShape, got %v", err)
	}
	if _, err := q.Render(d, q.Tagged("t", nil)); !errors.Is(err, q.ErrShape) {
		t.Errorf("Tagged(nil): want ErrShape, got %v", err)
	}
	if _, err := q.Render(d, q.Union(nil, q.Select(Users.ID).From(Users))); !errors.Is(err, q.ErrShape) {
		t.Errorf("Union(nil, ...): want ErrShape, got %v", err)
	}
	badRec := q.Recursive("t", nil, nil)
	if _, err := q.Render(d, q.Select(Users.ID).With(badRec).From(Users)); !errors.Is(err, q.ErrShape) {
		t.Errorf("Recursive(nil, nil): want ErrShape, got %v", err)
	}

	// Distinct + DistinctOn must fail with ErrShape.
	if _, err := q.Render(d, q.Select(Users.ID).From(Users).Distinct().DistinctOn(Users.Email)); !errors.Is(err, q.ErrShape) {
		t.Errorf("Distinct + DistinctOn: want ErrShape, got %v", err)
	}

	// ArrayFromQuery validates single column name/count like Scalar.
	if _, err := q.Render(d, q.Select(q.ArrayFromQuery(q.Select(Users.ID, Users.Email).From(Users), Users.Email).As("es"))); !errors.Is(err, q.ErrShape) {
		t.Errorf("ArrayFromQuery with 2 columns: want ErrShape, got %v", err)
	}
	if _, err := q.Render(d, q.Select(q.ArrayFromQuery(q.Select(Users.ID).From(Users), Users.Email).As("es"))); !errors.Is(err, q.ErrShape) {
		t.Errorf("ArrayFromQuery with wrong column: want ErrShape, got %v", err)
	}
	if _, err := q.Render(d, q.Select(q.ArrayFromQuery(q.Select(Users.Email).From(Users), Users.Email).As("es"))); err != nil {
		t.Errorf("ArrayFromQuery valid: %v", err)
	}

	// MERGE RETURNING and WHEN NOT MATCHED BY SOURCE require PostgreSQL 17.
	d16 := q.Dialect{Version: q.PG16}
	if _, err := q.Render(d16, q.Merge(Accounts).Using(Users).On(Accounts.ID.EqX(Users.ID)).WhenMatched().ThenDelete().Returning(Accounts.ID)); !errors.Is(err, q.ErrUnsupportedByServer) {
		t.Errorf("MERGE RETURNING on PG16: want ErrUnsupportedByServer, got %v", err)
	}
	if _, err := q.Render(d16, q.Merge(Accounts).Using(Users).On(Accounts.ID.EqX(Users.ID)).WhenNotMatchedBySource().ThenDelete()); !errors.Is(err, q.ErrUnsupportedByServer) {
		t.Errorf("WHEN NOT MATCHED BY SOURCE on PG16: want ErrUnsupportedByServer, got %v", err)
	}
}

func TestCoreFixesAcceptOnPostgres(t *testing.T) {
	env, _ := pgEnv(t)
	d := q.Dialect{Version: q.PG18}

	iv := q.NewField[qt.Interval]("iv")
	vt := q.Values1("v", iv, qt.Interval{Days: 1})

	stmts := map[string]q.Statement{
		"Test(Eq).Eq":     q.Select(Users.ID).From(Users).Where(q.Test(Users.ID.Eq(1)).Eq(true)),
		"Not(Eq).IsTrue":  q.Select(Users.ID).From(Users).Where(q.Not(Users.ID.Eq(1)).IsTrue()),
		"NotNull arith":   q.Select(q.NumExpr[int64]{Expr: q.NotNull(q.Nullable(Users.Balance.Add(1)))}.Mul(2)).From(Users),
		"Neg().Neg()":     q.Select(Users.Balance.Neg().Neg(), Users.ID).From(Users),
		"EXISTS(window)":  q.Select(Users.ID).From(Users).Where(q.Exists(q.Select(q.RowNumber().Over(q.Window())).From(Orders))),
		"LagBy/LeadBy":    q.Select(q.LagBy(Users.Email, 2).Over(q.Window()), q.LeadDefault(Users.Email, 3, "x").Over(q.Window())).From(Users),
		"Values Interval": q.Select(q.Ref(vt, iv)).From(vt),
		"ArgT(Val(None))": q.Select(q.FuncCall[qt.Null[int32]]("pg_catalog", "length", q.ArgT(q.Val(qt.None[string]()), q.PgText))).From(Users),
		"Date arithmetic": q.Select(q.CurrentDate().AddDays(2).As("d"), q.CurrentDate().Diff(q.CurrentDate().SubDays(1)).As("diff"), q.CurrentDate().AddInterval(qt.Interval{Days: 1}).As("ts"), q.Extract(q.FieldHour, q.LocalTime()).As("hr"), q.Extract(q.FieldHour, q.CurrentTime()).As("hrtz")).From(Users),
	}
	for name, stmt := range stmts {
		st, err := q.Render(d, stmt)
		if err != nil {
			t.Fatalf("%s render: %v", name, err)
		}
		if err := prepare(env, st.SQL); err != nil {
			t.Errorf("%s rejected by PostgreSQL:\n%s\n%v", name, st.SQL, err)
		}
	}
}

func TestCmdsCopyAndCommandFixes(t *testing.T) {
	d18 := q.Dialect{Version: q.PG18}
	d19 := q.Dialect{Version: q.PG19}

	badShape := []struct {
		name string
		d    q.Dialect
		stmt q.Statement
	}{
		{"zero CopyOut", d18, q.CopyOut{}},
		{"CopyQueryOut(nil)", d18, q.CopyQueryOut(nil)},
		{"CopyIn(nil)", d18, q.CopyIn(nil)},
		{"zero CopyFromStdin", d18, q.CopyFromStdin{}},
		{"CopyTableOut(nil)", d18, q.CopyTableOut(nil)},
		{"CopyIn nil col", d18, q.CopyIn(Users, nil)},
		{"CopyTableOut nil col", d18, q.CopyTableOut(Users, nil)},
		{"zero CopyOption", d18, q.CopyIn(Users).With(q.CopyOption{})},
		{"WithForceQuote nil table", d18, q.CopyTableOut(Users).With(q.WithForceQuote(nil, Users.ID))},
		{"WithForceQuote 0 cols", d18, q.CopyTableOut(Users).With(q.WithForceQuote(Users))},
		{"WithForceNotNull 0 cols", d18, q.CopyIn(Users).With(q.WithForceNotNull(Users))},
		{"WithForceNull 0 cols", d18, q.CopyIn(Users).With(q.WithForceNull(Users))},
		{"WithRejectLimit 0", d18, q.CopyIn(Users).With(q.WithOnError(q.OnErrorIgnore), q.WithRejectLimit(0))},
		{"WithRejectLimit -1", d18, q.CopyIn(Users).With(q.WithOnError(q.OnErrorIgnore), q.WithRejectLimit(-1))},
		{"WithRejectLimit without ON_ERROR ignore", d18, q.CopyIn(Users).With(q.WithRejectLimit(5))},
		{"Target(nil)", d18, q.Vacuum(nil, q.Target(nil))},
		{"VacParallel(-1)", d18, q.Vacuum([]q.MaintOption{q.VacParallel(-1)}, q.Target(Users))},
		{"zero MaintOption", d18, q.Vacuum([]q.MaintOption{{}}, q.Target(Users))},
		{"Truncate(nil)", d18, q.Truncate(nil)},
		{"LockTable(nil)", d18, q.LockTable(q.LockShare, false, nil)},
		{"Grant OnTables(nil)", d18, q.Grant(q.PrivSelect).OnTables(nil).To(q.PublicRole)},
		{"Grant.From", d18, q.Grant(q.PrivSelect).OnTables(Users).From(q.PublicRole)},
		{"Revoke.To", d18, q.Revoke(q.PrivSelect).OnTables(Users).To(q.PublicRole)},
		{"WaitForLSN negative timeout", d19, q.WaitForLSN("0/1", -5, false)},
		{"Insert Values(nil)", d18, q.InsertInto(Users).Values(nil)},
		{"Insert Values(row, nil)", d18, q.InsertInto(Users).Values(sliceRow{[]q.Assignment{Users.Email.To("a@b.com")}}, nil)},
		{"Update SetPatch(nil)", d18, q.Update(Users).SetPatch(nil).Where(Users.ID.Eq(1))},
	}
	for _, tc := range badShape {
		if _, err := q.Render(tc.d, tc.stmt); !errors.Is(err, q.ErrShape) {
			t.Errorf("%s: want ErrShape, got %v", tc.name, err)
		}
	}

	if _, _, _, err := q.CopyIn(nil).Target(); !errors.Is(err, q.ErrShape) {
		t.Errorf("CopyIn(nil).Target(): want ErrShape, got %v", err)
	}
	if _, _, _, err := q.CopyIn(Users, nil).Target(); !errors.Is(err, q.ErrShape) {
		t.Errorf("CopyIn(Users, nil).Target(): want ErrShape, got %v", err)
	}

	good := []struct {
		name string
		d    q.Dialect
		stmt q.Statement
	}{
		{"WithRejectLimit + OnErrorIgnore", d18, q.CopyIn(Users).With(q.WithOnError(q.OnErrorIgnore), q.WithRejectLimit(5))},
		{"VacParallel(0)", d18, q.Vacuum([]q.MaintOption{q.VacParallel(0)}, q.Target(Users))},
		{"WaitForLSN(0)", d19, q.WaitForLSN("0/1", 0, false)},
	}
	for _, tc := range good {
		if _, err := q.Render(tc.d, tc.stmt); err != nil {
			t.Errorf("%s: unexpected render error %v", tc.name, err)
		}
	}
}

func TestHardeningFixes(t *testing.T) {
	d18 := q.Dialect{Version: q.PG18}

	// 1. ShapeCache hash-mode must escape embedded quotes in identifiers.
	c := q.NewShapeCache(32)
	s1 := q.Select(Users.ID.As(`a", "users"."id" AS "b`)).From(Users)
	s2 := q.Select(Users.ID.As("a"), Users.ID.As("b")).From(Users)
	sql1, _, err := c.Resolve(d18, s1)
	if err != nil {
		t.Fatal(err)
	}
	sql2, _, err := c.Resolve(d18, s2)
	if err != nil {
		t.Fatal(err)
	}
	if sql1 == sql2 {
		t.Fatalf("ShapeCache collided quoted identifiers: %s", sql1)
	}

	// 2. pgTypeName casts qt.Date/TimestamptzInfinity/TimeOfDay/TimeTZ/RawJSON accurately.
	for name, tc := range map[string]struct {
		v    any
		want string
	}{
		"date":     {q.Val(qt.DateOf(2026, 3, 15)), "::date"},
		"date inf": {q.Val(qt.DateInfinity), "::date"},
		"tstz inf": {q.Val(qt.TimestamptzInfinity), "::timestamptz"},
		"time":     {q.Val(qt.TimeOfDay(3600e6)), "::time"},
		"timetz":   {q.Val(qt.TimeTZ{Time: qt.TimeOfDay(3600e6)}), "::timetz"},
		"raw json": {q.Val(qt.Raw([]byte(`{}`))), "::jsonb"},
	} {
		st, err := q.Render(d18, q.Select(tc.v.(q.Selectable)).From(Users))
		if err != nil || !strings.Contains(st.SQL, tc.want) {
			t.Errorf("%s: got %q (%v), want %s", name, st.SQL, err, tc.want)
		}
	}

	// 3. wrapIfCompound wraps arrayHasNode and rowCmpNode inside Test(...).
	arrCol := q.NewArrayCol[string](Users.TableRef, "tags")
	st, err := q.Render(d18, q.Select(Users.ID).From(Users).Where(q.Test(arrCol.Has("x")).Eq(true)))
	if err != nil || !strings.Contains(st.SQL, `($1 = ANY("users"."tags")) = $2`) {
		t.Errorf("Test(arr.Has).Eq: %s (%v)", st.SQL, err)
	}
	k := q.KeyAsc(Users.ID).After(1)
	k2 := q.KeyAsc(Users.Balance).After(2)
	st, err = q.Render(d18, q.Select(Users.ID).From(Users).Where(q.Test(q.After(k, k2)).Eq(true)))
	if err != nil || !strings.Contains(st.SQL, `(("users"."id", "users"."balance") > ($1, $2)) = $3`) {
		t.Errorf("Test(After).Eq: %s (%v)", st.SQL, err)
	}

	// 4. Range{Null: true} and nil Multirange render IS NULL / IS NOT NULL.
	rngCol := q.NewCol[qt.Range[int32]](Users.TableRef, "win")
	mrCol := q.NewCol[qt.Multirange[int32]](Users.TableRef, "wins")
	st, err = q.Render(d18, q.Select(Users.ID).From(Users).Where(rngCol.Eq(qt.Range[int32]{Null: true}), mrCol.Ne(nil)))
	if err != nil || !strings.Contains(st.SQL, `"users"."win" IS NULL AND "users"."wins" IS NOT NULL`) {
		t.Errorf("range/multirange null Eq/Ne: %s (%v)", st.SQL, err)
	}

	// 5. Nil and zero guards return ErrShape instead of panicking.
	zeroExpr := q.Expr[int64]{}
	for name, stmt := range map[string]q.Statement{
		"Select(nil)":        q.Select(nil).From(Users),
		"Join(nil)":          q.Select(Users.ID).From(Users).Join(nil).On(q.True),
		"Update(nil)":        q.Update(nil).All(),
		"DeleteFrom(nil)":    q.DeleteFrom(nil).All(),
		"InsertInto(nil)":    q.InsertInto(nil).DefaultValues(),
		"Merge(nil)":         q.Merge(nil),
		"DeclareCursor(nil)": q.DeclareCursor("c", nil),
		"Subquery(nil)":      q.Select(q.Val(1)).From(q.Subquery(nil, "s")),
		"zero OrderTerm":     q.Select(Users.ID).From(Users).OrderBy(q.OrderTerm{}),
		"zero Expr.Eq":       q.Select(Users.ID).From(Users).Where(zeroExpr.Eq(1)),
		"Count(nil)":         q.Select(q.Count[int64](nil)).From(Users),
		"OnFK nil pair":      q.Select(Users.ID).From(Users).Join(Orders).OnFK(q.NewForeignKey("k", q.FKPair(nil, Users.ID))),
	} {
		if _, err := q.Render(d18, stmt); !errors.Is(err, q.ErrShape) {
			t.Errorf("%s: want ErrShape, got %v", name, err)
		}
	}
	d19 := q.Dialect{Version: q.PG19}
	for name, stmt := range map[string]q.Statement{
		"empty RepackOpt": q.Repack([]q.RepackOption{{}}, Users, ""),
		"empty CkptOpt":   q.Checkpoint(q.CheckpointOption{}),
	} {
		if _, err := q.Render(d19, stmt); !errors.Is(err, q.ErrShape) {
			t.Errorf("%s: want ErrShape, got %v", name, err)
		}
	}

	// 6. Bulk Chunks deducts parameters already present in base.
	base := q.InsertInto(Users).OnConflict(Users.Email).DoUpdateWhere(Users.Balance.Gt(0), Users.Tier.To("pro")).Returning(Users.ID)
	rows := make([]q.RowAssigner, 5)
	for i := range rows {
		rows[i] = sliceRow{[]q.Assignment{Users.Email.To("a@b.c")}}
	}
	// base has 2 params (0 and "pro"), budget=4 -> 2 rows max per chunk -> 3 chunks (2, 2, 1).
	chunks, err := base.Chunks(rows, 4)
	if err != nil || len(chunks) != 3 {
		t.Fatalf("Chunks with base params: len=%d err=%v", len(chunks), err)
	}

	// 7. InlineArgs handles qt.Date and qt.LocalTime cleanly.
	lt := qt.LocalTime(time.Date(2026, 3, 15, 10, 0, 0, 0, time.UTC))
	dateStmt := q.CopyQueryOut(q.Select(Users.ID).From(Users).Where(q.NewDateCol[qt.Date](Users.TableRef, "d").Eq(qt.DateOf(2026, 3, 15)), q.NewTimeCol[qt.LocalTime](Users.TableRef, "t").Eq(lt))).InlineArgs()
	st, err = q.Render(d18, dateStmt)
	if err != nil || !strings.Contains(st.SQL, `'2026-03-15'::date`) || !strings.Contains(st.SQL, `'2026-03-15T10:00:00'::timestamp`) {
		t.Errorf("InlineArgs Date/LocalTime: %s (%v)", st.SQL, err)
	}
}

// REPACK takes an optional table; only USING INDEX needs one.
func TestRepackWithoutTable(t *testing.T) {
	d := q.Dialect{Version: q.PG19}
	sql, _, err := q.SQL(d, q.Repack(nil, nil, ""))
	if err != nil || sql != "REPACK" {
		t.Fatalf("Repack(nil): %q %v", sql, err)
	}
	if _, _, err := q.SQL(d, q.Repack(nil, nil, "idx")); !errors.Is(err, q.ErrShape) {
		t.Fatalf("Repack(nil, usingIndex): got %v, want ErrShape", err)
	}
	if sql, _, err := q.SQL(d, q.Repack(nil, Users, "users_pkey")); err != nil || !strings.Contains(sql, `REPACK "public"."users" USING INDEX "users_pkey"`) {
		t.Fatalf("Repack with a table: %q %v", sql, err)
	}
}

func TestJoinUsingAndNatural(t *testing.T) {
	d := q.Dialect{Version: q.PG18}
	u := Users.As("u")
	o := Orders.As("o")

	cases := []struct {
		name string
		q    q.Statement
		want string
	}{
		{
			"inner using single",
			q.Select(u.ID, o.Total).From(u).Join(o).Using("id"),
			`SELECT "u"."id", "o"."total" FROM "public"."users" AS "u" JOIN "public"."orders" AS "o" USING ("id")`,
		},
		{
			"left using multiple",
			q.Select(u.ID, o.Total).From(u).LeftJoin(o).Using("id", "user_id"),
			`SELECT "u"."id", "o"."total" FROM "public"."users" AS "u" LEFT JOIN "public"."orders" AS "o" USING ("id", "user_id")`,
		},
		{
			"right using",
			q.Select(u.ID, o.Total).From(u).RightJoin(o).Using("id"),
			`SELECT "u"."id", "o"."total" FROM "public"."users" AS "u" RIGHT JOIN "public"."orders" AS "o" USING ("id")`,
		},
		{
			"full using",
			q.Select(u.ID, o.Total).From(u).FullJoin(o).Using("id"),
			`SELECT "u"."id", "o"."total" FROM "public"."users" AS "u" FULL JOIN "public"."orders" AS "o" USING ("id")`,
		},
		{
			"natural join",
			q.Select(u.ID, o.Total).From(u).NaturalJoin(o),
			`SELECT "u"."id", "o"."total" FROM "public"."users" AS "u" NATURAL JOIN "public"."orders" AS "o"`,
		},
		{
			"natural left join",
			q.Select(u.ID, o.Total).From(u).NaturalLeftJoin(o),
			`SELECT "u"."id", "o"."total" FROM "public"."users" AS "u" NATURAL LEFT JOIN "public"."orders" AS "o"`,
		},
		{
			"natural right join",
			q.Select(u.ID, o.Total).From(u).NaturalRightJoin(o),
			`SELECT "u"."id", "o"."total" FROM "public"."users" AS "u" NATURAL RIGHT JOIN "public"."orders" AS "o"`,
		},
		{
			"natural full join",
			q.Select(u.ID, o.Total).From(u).NaturalFullJoin(o),
			`SELECT "u"."id", "o"."total" FROM "public"."users" AS "u" NATURAL FULL JOIN "public"."orders" AS "o"`,
		},
	}
	for _, tc := range cases {
		sql, _, err := q.SQL(d, tc.q)
		if err != nil || sql != tc.want {
			t.Errorf("%s:\n got  %q (err=%v)\n want %q", tc.name, sql, err, tc.want)
		}
	}

	// Mutating the caller's slice passed to Using must not alter the rendered query.
	cols := []string{"id", "tenant_id"}
	st := q.Select(u.ID).From(u).Join(o).Using(cols...)
	cols[0] = "mutated"
	sql, _, err := q.SQL(d, st)
	if err != nil || !strings.Contains(sql, `USING ("id", "tenant_id")`) {
		t.Fatalf("Using slice aliasing: got %q err=%v", sql, err)
	}
}
