package phase1

import (
	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
)

func use(...any) {}

func helperSelect() q.SelectQuery {
	return q.Select(Users.ID).From(Users)
}

func helperUpdate() q.UpdateQuery {
	return q.Update(Users)
}

func phase1Checks(doc q.Operand[qt.RawJSON]) {
	// P0: VersionFact on var (WithForceArray requires PG 19, default targets 18,19 has lo=18)
	use(q.CopyQueryOut(q.Select(Users.ID).From(Users)).With(q.WithForceArray)) // want `V009 WithForceArray requires PostgreSQL 19`

	// P0: helper-rooted gapChain -> V020 & V026
	w := q.NewWindow("w", q.Window().OrderBy(Users.ID.Asc()))
	use(helperSelect().OrderBy(q.RowNumber().Over(w.Spec()).Asc()))    // want `V020 window w is not defined`
	use(helperUpdate().Set(Orders.Total.To(1)).Where(Users.ID.Eq(1)))  // want `V026 Set assigns Orders\.Total` `V006`
	use(helperUpdate().Set(Users.Balance.To(1)).Where(Users.ID.Eq(1))) // fine

	// P0: set-op width mismatch (UnionAll + method forms) & RHS lock V028
	a1 := q.Select(Users.ID).From(Users)
	a2 := q.Select(Users.ID, Users.Email).From(Users)
	use(q.UnionAll(a1, a2))                                     // want `V013 UnionAll operands have 1 and 2 columns`
	use(a1.UnionAll(a2))                                        // want `V013 UnionAll operands have 1 and 2 columns`
	use(a1.Except(a2))                                          // want `V013 Except operands have 1 and 2 columns`
	use(a1.Union(q.Select(Orders.ID).From(Orders).ForUpdate())) // want `V028 FOR UPDATE is not allowed with a set operation`
	locked := q.Select(Users.ID).From(Users).ForUpdate()        // want `V028 FOR UPDATE is not allowed with a set operation`
	use(locked.Union(q.Select(Orders.ID).From(Orders)))         // fine

	// P0: TableFunc V021 beyond q.Func
	arr := q.NewParam[[]int64]()
	f := q.NewField[int64]("x")
	use(q.Select(Users.ID).From(q.Unnest(arr)))            // want `V021 Unnest needs As`
	use(q.Select(Users.ID).From(q.Unnest(arr).As("", f)))  // want `V021 TableFunc\.As requires a non-empty alias`
	use(q.Select(Users.ID).From(q.Unnest(arr).As("u")))    // want `V021 TableFunc\.As requires at least one column`
	use(q.Select(Users.ID).From(q.Unnest(arr).As("u", f))) // fine

	// P0: trailing comment //qlx:ignore does not mask next line; word boundary checked
	use(q.Update(Users).Set(Users.Balance.To(1))) //qlx:ignore intentional for test
	use(q.Update(Users).Set(Users.Balance.To(2))) // want `V002`
	//qlx:ignorefoo does not suppress
	use(q.DeleteFrom(Users)) // want `V002`

	// P0: duplicate Passing without Var(x) in path
	use(q.JSONExists(doc, q.Root()).Passing(q.Pass("x", q.Val[int64](1)), q.Pass("x", q.Val[int64](2)))) // want `V013 path variable \$x is passed twice`

	// P0: forward reference in Windows(...)
	w2 := q.NewWindow("w2", w.Spec())
	use(q.Select(q.RowNumber().Over(w2.Spec())).From(Users).Windows(w2, w)) // want `V020 window w is not defined`
	use(q.Select(q.RowNumber().Over(w2.Spec())).From(Users).Windows(w, w2)) // fine

	// P0: assignCol canonical across copied table var
	myUsers := Users
	use(q.Update(Users).Set(Users.Balance.To(1), myUsers.Balance.To(2)).Where(Users.ID.Eq(1))) // want `V013 column myUsers\.Balance is assigned twice`

	// V035: Excluded outside DoUpdate, cross-table Old/New/Excluded, MergeAction outside Merge
	use(q.Select(Users.Email.Excluded()).From(Users))                                                                             // want `V035 Excluded\(\) is only allowed inside ON CONFLICT DO UPDATE`
	use(q.InsertInto(Users).Row(Users.Email.To("a")).OnConflict(Users.Email).DoUpdate(Users.Nickname.ToNull()))                   // fine
	use(q.InsertInto(Users).Row(Users.Email.To("a")).OnConflict(Users.Email).DoUpdate(Users.Email.ToX(Orders.Status.Excluded()))) // want `V035 Excluded\(\) references a column of Orders` `V006`
	use(q.Update(Users).Set(Users.Balance.To(1)).From(Orders).Where(Users.ID.EqX(Orders.UserID)).Returning(Orders.Total.Old()))   // want `V035 Old\(\) references a column of Orders`
	use(q.Update(Users).Set(Users.Balance.To(1)).From(Orders).Where(Users.ID.EqX(Orders.UserID)).Returning(Orders.Total.New()))   // want `V035 New\(\) references a column of Orders`
	use(q.Update(Users).Set(Users.Balance.To(1)).Where(Users.ID.Eq(1)).Returning(q.MergeAction()))                                // want `V035 MergeAction\(\) is only valid in MERGE`
	use(q.Update(Users).Set(Users.Balance.To(1)).Where(Users.ID.Eq(1)).Returning(Users.Balance.Old(), Users.Balance.New()))       // fine

	// Quick wins: CountAll().Distinct()/OrderBy(), SkipLocked without lock, Scalar* name match, JSONArrayFrom width
	use(q.Select(q.CountAll().Distinct().As("c")).From(Users))                                            // want `V013 count\(\*\) does not support Distinct`
	use(q.Select(q.CountAll().OrderBy(Users.ID.Asc()).As("c")).From(Users))                               // want `V013 count\(\*\) does not support OrderBy`
	use(q.Select(Users.ID).From(Users).SkipLocked())                                                      // want `V012 SkipLocked needs a row-locking clause`
	use(q.Select(Users.ID).From(Users).Of(Users).SkipLocked().ForUpdate())                                // fine
	use(q.Select(q.Scalar(q.Select(q.CountAll()).From(Orders), Users.Balance)).From(Users))               // want `V013 Scalar subquery column has no name`
	use(q.Select(q.Scalar(q.Select(Orders.Total).From(Orders), Users.Balance)).From(Users))               // want `V013 Scalar subquery selects "total", expected "balance"`
	use(q.Select(q.Scalar(q.Select(Orders.Total.As("balance")).From(Orders), Users.Balance)).From(Users)) // fine
	use(q.Select(q.JSONArrayFrom(q.Select(Users.ID, Users.Email).From(Users)).Expr()).From(Users))        // want `V013 JSONArrayFrom subquery selects 2 columns`
}
