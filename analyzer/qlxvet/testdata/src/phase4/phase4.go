package phase4

import (
	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qpage"
	"testdata/src/pgxexec"
	"testdata/src/repo"
)

type oneColRow struct {
	ID int64 `db:"id"`
}

type idEmailRow struct {
	ID    int64  `db:"id"`
	Email string `db:"email"`
}

func use(...any) {}

func ssaVarAndBranchFlow(d q.Dialect, cond bool, cl *pgxexec.Client, w qpage.Window, sorts any) {
	// V002 via SSA: Update variable missing Where/All on every path reaches Render.
	uBad := q.Update(Users).Set(Users.Balance.To(1))
	_, err := q.Render(d, uBad) // want `V002`
	_ = err

	// V002 via SSA: DeleteFrom variable missing Where/All reaches ExecOne.
	delBad := q.DeleteFrom(Users)
	stDel, errDel := q.Render(d, delBad) // want `V002`
	_ = stDel
	_ = errDel

	// V012 via SSA: Update variable missing Set reaches Render.
	noSet := q.Update(Users).Where(Users.ID.Eq(1))
	_, err2 := q.Render(d, noSet) // want `V012`
	_ = err2

	// Zero FP: conditional Where might protect the path -> silent.
	uCond := q.Update(Users).Set(Users.Balance.To(1))
	if cond {
		uCond = uCond.Where(Users.ID.Eq(1))
	}
	_, err3 := q.Render(d, uCond) // fine: Where on a branch
	_ = err3

	// Zero FP: both branches satisfy Where/All -> Must has Where|All -> silent.
	uBoth := q.Update(Users).Set(Users.Balance.To(1))
	if cond {
		uBoth = uBoth.Where(Users.ID.Eq(1))
	} else {
		uBoth = uBoth.All()
	}
	_, err4 := q.Render(d, uBoth)
	_ = err4

	// V032 via SSA: OrderBy added on only one branch reaches Client.Page / Window.Apply.
	selPage := q.Select(Users.ID).From(Users)
	if cond {
		selPage = selPage.OrderBy(Users.ID.Asc())
	}
	_, _ = cl.Page(nil, selPage, sorts, nil) // want `V032`
	_, _ = w.Apply(selPage)                  // want `V032`

	// W7-2: Exclusive branches (ForUpdate and Distinct never coexist on one path) -> silent!
	selExcl := q.Select(Users.ID).From(Users)
	if cond {
		selExcl = selExcl.Distinct()
	} else {
		selExcl = selExcl.ForUpdate()
	}
	_, err5 := q.Render(d, selExcl) // fine: never combined
	_ = err5

	// V028 via SSA: Distinct on conditional branch then ForUpdate unconditionally after.
	selLock := q.Select(Users.ID).From(Users)
	if cond {
		selLock = selLock.Distinct()
	}
	selLock = selLock.ForUpdate()
	_, err6 := q.Render(d, selLock) // want `V028`
	_ = err6

	// W7-1: Generic sink One / Page receives SSA variable & cross-pkg helper.
	uGeneric := q.Update(Users).Set(Users.Balance.To(1)).Returning(Users.ID)
	_, _ = pgxexec.One[oneColRow](nil, nil, uGeneric)            // want `V002`
	_, _ = pgxexec.Page[oneColRow](cl, nil, selPage, sorts, nil) // want `V032`

	// W7-3: Store AFTER sink on addressed local must not mask V002 or mint ghost V032.
	var uAddr q.UpdateQuery
	uAddr = q.Update(Users).Set(Users.Balance.To(1))
	_ = &uAddr
	_, err7 := q.Render(d, uAddr) // want `V002`
	_ = err7
	uAddr = uAddr.Where(Users.ID.Eq(1))
	_ = uAddr

	selAddr := q.Select(Users.ID).From(Users)
	_ = &selAddr
	_, _ = pgxexec.Page[oneColRow](cl, nil, selAddr, sorts, nil) // fine: OrderBy added after Page
	selAddr = selAddr.OrderBy(Users.ID.Asc())
	_ = selAddr

	// W7-3: Loop-added OrderBy propagates May into Page.
	selLoop := q.Select(Users.ID).From(Users)
	for i := 0; i < 2; i++ {
		selLoop = selLoop.OrderBy(Users.ID.Asc())
	}
	_, _ = pgxexec.Page[oneColRow](cl, nil, selLoop, sorts, nil) // want `V032`

	// W7-3: CompositeLit typed as UpdateQuery stays silent; typed as Statement fires V002.
	_ = []q.UpdateQuery{q.Update(Users).Set(Users.Balance.To(1))}
	_ = []q.Statement{q.Update(Users).Set(Users.Balance.To(1))} // want `V002`
}

func crossPackageFacts(cl *pgxexec.Client, sorts any) {
	// Exported package var SelectFact & ColsFact (V018).
	pgxexec.One[oneColRow](nil, nil, repo.ExportedSelect)                                 // want `V018`
	pgxexec.One[oneColRow](nil, nil, q.Select(repo.ExportedCols.Select()...).From(Users)) // want `V018`

	// Multi-statement helper, (Query, error) helper, and generic helper (V018).
	pgxexec.One[oneColRow](nil, nil, repo.MultiStmt(10)) // want `V018`
	sPair, err := repo.PairHelper()
	_ = err
	pgxexec.One[oneColRow](nil, nil, sPair)                    // want `V018`
	pgxexec.One[oneColRow](nil, nil, repo.GenericFixed[int]()) // want `V018`

	// Cross-package QueryFact/SelectFact clause mask (V032).
	_, _ = cl.Page(nil, repo.PaginatedHelper(), sorts, nil) // want `V032`
	pVar := repo.PaginatedHelper()
	_, _ = pgxexec.Page[idEmailRow](cl, nil, pVar, sorts, nil) // want `V032`
	use(sPair)
}
