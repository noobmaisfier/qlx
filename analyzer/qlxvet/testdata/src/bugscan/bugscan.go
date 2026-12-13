package bugscan

import (
	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/pgcat/num"
	"github.com/noobmaisfier/qlx/qpage"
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
