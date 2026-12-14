package bugscan

import (
	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/pgcat/num"
	"github.com/noobmaisfier/qlx/qpage"
	"github.com/noobmaisfier/qlx/qt"
)

func use(...any) {}

func discardedVariants(cmd q.Statement) {
	s := q.Select(Users.ID).From(Users)
	_ = s.Where(Users.ID.Eq(1))    // want `V001 result of Where is discarded`
	defer s.Where(Users.ID.Eq(1))  // want `V001 result of Where is discarded`
	go s.Where(Users.ID.Eq(1))     // want `V001 result of Where is discarded`
	num.AbsInt8(Users.Balance)     // want `V001 result of AbsInt8 is discarded`
	_ = num.AbsInt8(Users.Balance) // want `V001 result of AbsInt8 is discarded`
	defer q.SQL(q.Dialect{}, cmd)  // want `V004 result of SQL is discarded`
	go q.Render(q.Dialect{}, cmd)  // want `V004 result of Render is discarded`
	_ = q.Update(Users)            // want `V001 result of Update is discarded`
	Users.As("u")                  // want `V001 result of As is discarded`
	Users.Only()                   // want `V001 result of Only is discarded`
}

func columnVars() {
	ordID := Orders.ID
	email := Users.Email
	total := Orders.Total
	use(q.Select(ordID).From(Users))                            // want `V006 column Orders.ID belongs to table variable Orders`
	use(q.Select(email, q.CountAll()).From(Users))              // want `V007 column email is selected next to an aggregate`
	use(q.Update(Users).Set(total.To(1)).Where(Users.ID.Eq(1))) // want `V006 column Orders.Total belongs to table variable Orders` `V026 Set assigns total, a column of Orders`
}

func windowsAndLocks() {
	use(q.Update(Users).SetPatch(q.RowValues(Users.Balance.ToX(q.RowNumber().Over(q.Window().OrderBy(Users.ID.Asc()))))).Where(Users.ID.Eq(1))) // want `V019 window function in SETPATCH`
	use(q.InsertInto(Users).Chunks([]q.RowAssigner{q.RowValues(Users.Email.To("a"), Users.Balance.ToX(q.RowNumber().Over(q.Window())))}, 10))   // want `V019 window function in CHUNKS`
	use(q.Select(q.RowNumber().Over(q.Window().PartitionBy(q.RowNumber().Over(q.Window())))).From(Users))                                       // want `V019 window function in PARTITIONBY`
	use(q.Select(Users.ID).From(Users).OrderBy(q.RowNumber().Over(q.Window()).Asc()).ForUpdate())                                               // want `V028 FOR UPDATE is not allowed with window functions`
	use(q.Select(Users.ID).From(Users).OrderBy(q.CountAll().Asc()).ForUpdate())                                                                 // want `V028 FOR UPDATE is not allowed with aggregate functions`
	use(q.Select(Users.ID).From(Users).ForUpdate().Union(q.Select(Orders.ID).From(Orders)))                                                     // want `V028 FOR UPDATE is not allowed with a set operation`
}

func updateDup() {
	use(q.Update(Users).SetPatch(q.RowValues(Users.Balance.To(1))).Set(Users.Balance.To(2)).Where(Users.ID.Eq(1))) // want `V013 column Users.Balance is assigned twice in this UPDATE`
}

type row struct {
	ID int64 `db:"id"`
}

func sortsNoSort() {
	_ = qpage.Sorts[row](qpage.Tiebreak(qpage.Desc(Users.ID))) // want `V033 qpage.Sorts has no Sort`
}

func wave5Fixes(t1, t2 UsersT, cond bool) {
	// V016: parameters of the same generated table type may alias at run time.
	use(q.Select(t1.ID).From(t1).ForUpdate().Of(t2))     // fine
	use(q.Select(t1.ID).From(t1).ForUpdate().Of(Orders)) // want `V016 Of\(Orders\)`

	// V020: distinct Go variables with the same PostgreSQL window name match.
	w1 := q.NewWindow("w", q.Window().OrderBy(Users.ID.Asc()))
	w2 := q.NewWindow("w", q.Window().OrderBy(Users.ID.Asc()))
	use(q.Select(q.RowNumber().Over(w2.Spec())).From(Users).Windows(w1)) // fine

	// V012 / V002: conditional branch extensions are skipped from missing checks.
	up := q.Update(Users)
	if cond {
		up = up.Set(Users.Email.To("a"))
	} else {
		up = up.Set(Users.Balance.To(1))
	}
	use(up.Where(Users.ID.Eq(1))) // fine

	// V008: reassigned RowValues consumed exclusively via SetPatch stays quiet.
	var patch q.RowAssigner
	if cond {
		patch = q.RowValues(Users.Balance.To(1))
	} else {
		patch = q.RowValues(Users.Balance.To(2))
	}
	use(q.Update(Users).SetPatch(patch).Where(Users.ID.Eq(1))) // fine

	// V026: SetPatch with a foreign table column is caught.
	use(q.Update(Users).SetPatch(q.RowValues(Orders.Total.To(1))).Where(Users.ID.Eq(1))) // want `V026 SetPatch assigns Orders.Total` `V006`
}

func correlatedExistsInVarsAndSlices() {
	ex := q.Exists(q.Select(Orders.ID).From(Orders).Where(Orders.UserID.EqX(Users.ID)))
	var wheres []q.Pred
	wheres = append(wheres, ex)
	wheres = append(wheres, q.Exists(q.Select(Orders.ID).From(Orders).Where(Orders.UserID.EqX(Users.ID))))
	wheres = append(wheres, q.And(Users.ID.Gt(0), q.Exists(q.Select(Orders.ID).From(Orders).Where(Orders.UserID.EqX(Users.ID)))))
	use(q.Select(Users.ID).From(Users).Where(wheres...))

	// Inline correlated EXISTS with an unrelated table still fails V006.
	use(q.Select(Users.ID).From(Users).Where(q.Exists(q.Select(Orders.ID).From(Orders).Where(Accounts.ID.Eq(1))))) // want `V006 column Accounts.ID`

	// SumNumeric and AvgNumeric count as aggregates for V007.
	amt := q.NewCol[qt.Numeric](Orders.TableRef, "amt")
	use(q.Select(Orders.ID, q.SumNumeric(amt)).From(Orders)) // want `V007 column Orders.ID`
	use(q.Select(Orders.ID, q.AvgNumeric(amt)).From(Orders)) // want `V007 column Orders.ID`
	use(q.Select(q.SumNumeric(amt)).From(Orders))            // fine
}
