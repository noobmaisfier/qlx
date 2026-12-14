package fixes

import (
	"testdata/src/pgxexec"
	"time"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qpage"
	"github.com/noobmaisfier/qlx/qt"
)

func use(...any) {}

type Row struct {
	ID        int64     `db:"id"`
	CreatedAt time.Time `db:"created_at"`
}

type DTO struct {
	Nick  qt.Opt[qt.Null[string]]  `json:"nick"` // want `V031`
	Bio   qt.Opt[qt.Null[string]]  ``            // want `V031`
	Age   qt.Opt[qt.Null[int32]]   // want `V031`
	Score qt.Opt[qt.Null[float64]] `json:"score,omitempty"` // want `V031`
	Meta  qt.Opt[qt.Null[string]]  `db:"meta"`              // want `V031`
	A, B  qt.Opt[qt.Null[string]]  `json:"ab"`              // want `V031`
}

func queryFixes(c *pgxexec.Client, ok qpage.SortSet[Row]) {
	//qlx:ignore unused stale suppression // want `V034`
	use(q.Select(Users.ID).From(Users))

	c.Page(nil, q.Select(Users.ID, Users.CreatedAt).From(Users).OrderBy(Users.ID.Asc()), ok, nil) // want `V032`

	use(q.Select(Users.ID).From(Users).Distinct().DistinctOn(Users.Email))       // want `V013`
	use(q.Select(Users.ID).From(Users).Join(Orders).Using("user_id", "user_id")) // want `V013`
	r := q.NewRole("app")
	use(q.Grant(q.PrivSelect).OnTables(Users).From(r)) // want `V023`
	use(q.Revoke(q.PrivSelect).OnTables(Users).To(r))  // want `V023`

	opt := qt.Opt[int64]{}
	use(q.InsertInto(Users).Row(Users.Email.To("a"), Users.Balance.ToIf(opt)).Row(Users.Email.To("b"), Users.Balance.To(2))) // want `V013 ToIf` `V013 rows of one INSERT`
}
