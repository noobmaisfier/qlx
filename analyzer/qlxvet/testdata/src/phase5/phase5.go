package phase5

import (
	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
)

func use(...any) {}

type queryHolder struct {
	base q.SelectQuery
}

// unexported helper with branches (SSA intra-package summary).
func buildUnboundedUpdate(withBal bool) q.UpdateQuery {
	u := q.Update(Users).Set(Users.Email.To("a@b.c"))
	if withBal {
		u = u.Set(Users.Balance.To(1))
	}
	return u
}

func buildMaybeOrdered(ordered bool) q.SelectQuery {
	sel := q.Select(Users.ID).From(Users)
	if ordered {
		return sel.OrderBy(Users.ID.Asc())
	}
	return sel
}

type paramHolder struct {
	ID q.Param[int64]
}

func testPhase5(d q.Dialect, flag bool) {
	// V004 and V002 via qlx.Resolve.
	u := buildUnboundedUpdate(flag)
	q.Resolve(d, u) // want `V004` `V002`

	_, _, _ = q.Resolve(d, q.Select(Users.ID).From(Users)) // want `V004`

	// GroupBy + ForUpdate across branch -> V028 via SSA.
	gba := q.Select(Orders.Status, q.CountAll()).From(Orders).GroupBy(Orders.Status)
	if flag {
		gba = gba.ForUpdate()
	}
	_, err := q.Render(d, gba) // want `V028`
	_ = err

	// Aggregate wrapped with .As(...) + ForUpdate -> V028 via SSA (callArgClauses fix).
	agg := q.Select(q.SumBig(Orders.Total).As("total")).From(Orders)
	if flag {
		agg = agg.ForUpdate()
	}
	_, err2 := q.Render(d, agg) // want `V028`
	_ = err2

	// Struct field SSA tracking (FieldAddr).
	h := queryHolder{base: q.Select(Users.ID).From(Users).GroupBy(Users.ID)}
	locked := h.base.ForUpdate()
	_, err3 := q.Render(d, locked) // want `V028`
	_ = err3

	// Intra-package branching helper summary propagated to caller.
	sel := buildMaybeOrdered(flag)
	_ = sel

	// Stacked scoped //qlx:ignore directives above one statement.
	//qlx:ignore V002 intentional batch update
	//qlx:ignore V006 intentional external reference
	_, err4 := q.Render(d, q.Update(Users).Set(Users.Balance.ToX(Orders.ID)))
	_ = err4

	// Param stored in struct field inside ExecuteInline -> V039.
	ph := paramHolder{ID: q.NewParam[int64]()}
	use(q.ExecuteInline("SELECT 1", ph.ID)) // want `V039`

	// V040 closest enum suggestion.
	use(q.LockTable(q.LockMode("EXCLUSIV"), false, Users)) // want `V040 "EXCLUSIV" is not a valid LockMode \(did you mean "EXCLUSIVE"\?\)`
}
