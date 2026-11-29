package qlx_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
)

func TestExprSyntax(t *testing.T) {
	cases := []struct {
		name string
		sel  q.Statement
		want string
	}{
		{"not like", q.Select(Users.ID).From(Users).Where(Users.Email.NotLike("a%")), `"email" NOT LIKE $1`},
		{"similar", q.Select(Users.ID).From(Users).Where(Users.Email.SimilarTo("(a|b)%")), `"email" SIMILAR TO $1`},
		{"like escape", q.Select(Users.ID).From(Users).Where(Users.Email.LikeEscape(q.PatLike, "a!%", "!")), `LIKE $1 ESCAPE $2`},
		{"not between", q.Select(Users.ID).From(Users).Where(Users.Balance.NotBetween(1, 5)), `NOT BETWEEN $1 AND $2`},
		{"between symmetric", q.Select(Users.ID).From(Users).Where(Users.Balance.BetweenSymmetric(5, 1)), `BETWEEN SYMMETRIC $1 AND $2`},
		{"is not true", q.Select(Users.ID).From(Users).Where(Users.Balance.Eq(1).IsNotTrue()), `IS NOT TRUE`},
		{"current user", q.Select(q.CurrentUser().As("u")).From(Users), `CURRENT_USER`},
		{"current ts prec", q.Select(q.CurrentTimestampP(3).As("n")).From(Users), `CURRENT_TIMESTAMP(3)`},
		{"collate", q.Select(Users.ID).From(Users).OrderBy(Users.Email.Collate("C").Asc()), `COLLATE "C"`},
		{"any select", q.Select(Users.ID).From(Users).Where(q.AnySelect(Users.ID, q.OpEq, q.Select(Orders.UserID).From(Orders))), `= ANY (SELECT`},
		{"at zone compound lhs", q.Select(Users.CreatedAt.AddInterval(qt.Interval{Days: 1}).AtTimeZone[qt.LocalTime]("UTC").As("t")).From(Users), `(("users"."created_at" + $1::interval) AT TIME ZONE $2)`},
		{"at local compound lhs", q.Select(Users.CreatedAt.AddInterval(qt.Interval{Days: 1}).AtLocal[qt.LocalTime]().As("t")).From(Users), `(("users"."created_at" + $1::interval) AT LOCAL)`},
		{"at zone compound rhs", q.Select(Users.CreatedAt.AtTimeZoneX[qt.LocalTime](Users.Email.Collate("C")).As("t")).From(Users), `("users"."created_at" AT TIME ZONE ("users"."email" COLLATE "C"))`},
	}
	for _, c := range cases {
		sql, _, err := q.SQL(q.Dialect{Version: q.PG18}, c.sel)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !strings.Contains(sql, c.want) {
			t.Errorf("%s: %s does not contain %s", c.name, sql, c.want)
		}
	}
}

func TestExprSyntaxNilGuards(t *testing.T) {
	var zeroTime q.TimeExpr[time.Time]
	var zeroID q.Expr[int64]
	sub := q.Select(Orders.UserID).From(Orders)

	bad := []struct {
		name string
		stmt q.Statement
	}{
		{"AtTimeZone zero expr", q.Select(zeroTime.AtTimeZone[qt.LocalTime]("UTC").As("t")).From(Users)},
		{"AtTimeZoneX zero expr", q.Select(zeroTime.AtTimeZoneX[qt.LocalTime](Users.Email).As("t")).From(Users)},
		{"AtTimeZoneX nil zone", q.Select(Users.CreatedAt.AtTimeZoneX[qt.LocalTime](nil).As("t")).From(Users)},
		{"AtLocal zero expr", q.Select(zeroTime.AtLocal[qt.LocalTime]().As("t")).From(Users)},
		{"Exists nil query", q.Select(Users.ID).From(Users).Where(q.Exists(nil))},
		{"InSelect zero expr", q.Select(Users.ID).From(Users).Where(q.InSelect(zeroID, sub))},
		{"InSelect nil query", q.Select(Users.ID).From(Users).Where(q.InSelect(Users.ID.Expr, nil))},
		{"NotInSelect nil operand", q.Select(Users.ID).From(Users).Where(q.NotInSelect[int64](nil, sub))},
		{"NotInSelect nil query", q.Select(Users.ID).From(Users).Where(q.NotInSelect(Users.ID, nil))},
		{"AnySelect nil operand", q.Select(Users.ID).From(Users).Where(q.AnySelect[int64](nil, q.OpEq, sub))},
		{"AnySelect nil query", q.Select(Users.ID).From(Users).Where(q.AnySelect(Users.ID, q.OpEq, nil))},
		{"AllSelect nil operand", q.Select(Users.ID).From(Users).Where(q.AllSelect[int64](nil, q.OpNe, sub))},
		{"AllSelect nil query", q.Select(Users.ID).From(Users).Where(q.AllSelect(Users.ID, q.OpNe, nil))},
	}
	for _, tc := range bad {
		if _, err := q.Render(q.Dialect{Version: q.PG18}, tc.stmt); !errors.Is(err, q.ErrShape) {
			t.Errorf("%s: want ErrShape, got %v", tc.name, err)
		}
	}
}
