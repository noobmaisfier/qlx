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

	// V028 via SSA: ForUpdate combined with Distinct across conditional branches.
	selLock := q.Select(Users.ID).From(Users)
	if cond {
		selLock = selLock.Distinct()
	}
	if !cond {
		selLock = selLock.ForUpdate()
	}
	_, err5 := q.Render(d, selLock) // want `V028`
	_ = err5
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
	use(sPair)
}
