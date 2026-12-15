package phase3

import (
	"time"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qpage"
	"github.com/noobmaisfier/qlx/qt"
	"testdata/src/pgxexec"
)

func use(...any) {}

type badKeyRow struct {
	ID int64 `db:"id"`
}

type wrongTypeRow struct {
	ID        int64  `db:"id"`
	CreatedAt string `db:"created_at"`
}

type goodPKRow struct {
	ID int64 `db:"id"`
}

type badShape struct {
	Items []string
}

func testBatch3A(cl *pgxexec.Client) {
	// V014: non-aggregated arithmetic without GROUP BY, plus valid PK coverage.
	use(q.Select(Orders.Status, Orders.Total.Add(1), q.CountAll()).From(Orders).GroupBy(Orders.Status))                    // want `V014`
	use(q.Select(Users.ID, Users.Email, q.CountAll()).From(Users).GroupBy(Users.ID))                                       // fine: Users.ID is PK
	use(q.Select(Users.ID, Users.Email, Users.Balance).From(Users).GroupBy(Users.ID))                                      // fine: PK covers all
	use(q.Select(Users.ID, q.Count(Orders.ID)).From(Users).Join(Orders).On(Orders.UserID.EqX(Users.ID)).GroupBy(Users.ID)) // fine

	// V028: ForUpdate on nullable side of LEFT JOIN, DeclareCursor Scroll.
	use(q.Select(Users.ID, Orders.ID).From(Users).LeftJoin(Orders).On(Orders.UserID.EqX(Users.ID)).ForUpdate()) // want `V028`
	use(q.DeclareCursor("cur", q.Select(Users.ID).From(Users).ForUpdate()).Scroll())                            // want `V028`

	// V029: Distinct / DistinctOn with non-matching OrderBy.
	use(q.Select(Users.Email).Distinct().From(Users).OrderBy(Users.ID.Asc()))                        // want `V029`
	use(q.Select(Users.Email, Users.ID).DistinctOn(Users.Email).From(Users).OrderBy(Users.ID.Asc())) // want `V029`
	use(q.Select(Users.Balance.Add(1)).Distinct().From(Users).OrderBy(Users.Balance.Add(1).Desc()))  // fine: canonical match

	// V019: nested aggregate and window in aggregate.
	use(q.Select(q.Count(Users.Email).OrderBy(q.CountAll().Asc())).From(Users)) // want `V019`
	w := q.Window().OrderBy(Users.ID.Asc())
	use(q.Select(q.Count(q.RowNumber().Over(w))).From(Users)) // want `V019`

	// V033: hardened qpage checks.
	_ = qpage.Sorts[int64](qpage.Sort("id", qpage.Asc(Users.ID)), qpage.Tiebreak(qpage.Asc(Users.ID)))                    // want `V033 qpage.Sorts row type int64 is not a struct`
	_ = qpage.Sorts[goodPKRow](qpage.Sort("empty"), qpage.Tiebreak(qpage.Asc(Users.ID)))                                  // want `V033 qpage.Sort has no key`
	_ = qpage.Sorts[goodPKRow](qpage.Sort("bad name", qpage.Asc(Users.ID)), qpage.Tiebreak(qpage.Asc(Users.ID)))          // want `V033 qpage.Sort name`
	_ = qpage.Sorts[goodPKRow](qpage.Sort("s", qpage.Asc(Users.ID)), qpage.Sort("s", qpage.Desc(Users.ID)))               // want `V033 qpage.Sort "s" declared twice`
	_ = qpage.Sorts[badKeyRow](qpage.Sort("email", qpage.Asc(Users.Email)), qpage.Tiebreak(qpage.Asc(Users.ID)))          // want `V033 qpage.Sort: .* has no field for column email`
	_ = qpage.Sorts[wrongTypeRow](qpage.Sort("created", qpage.Asc(Users.CreatedAt)), qpage.Tiebreak(qpage.Asc(Users.ID))) // want `V033 qpage.Sort: column created_at is time.Time but field CreatedAt of .* is string`
	use(qpage.Sort("expr", qpage.Asc(Users.ID.Add(1))))                                                                   // want `V033 key .* must be a plain column`
	pkAuto := qpage.Sorts[goodPKRow](qpage.Sort("pk", qpage.Asc(Users.ID)))                                               // fine: covers full PK
	cl.Page(nil, q.Select(Users.Email).From(Users), pkAuto, qpage.Request{})                                              // want `V033 Page: sort key column id is not selected`
}

func testCTEsAndAliases() {
	d := q.Dialect{Version: q.PG19}
	c1 := q.NewCTE("c1", q.Select(Users.ID).From(Users))
	c2 := q.NewCTE("c1", q.Select(Orders.ID).From(Orders))
	_, err := q.Render(d, q.Select(Users.ID).From(c1)) // want `V036 CTE "c1" used in From is not attached via With`
	_ = err
	use(q.Select(Users.ID).With(c1, c2).From(c1)) // want `V036 duplicate CTE name "c1"`

	// Non-recursive forward ref.
	later := q.NewCTE("later_cte", q.Select(Users.ID).From(Users))
	earlier := q.NewCTE("earlier_cte", q.Select(Users.ID).From(later)) // want `V036 non-recursive CTE "earlier_cte" references "later_cte" before it is defined in WITH`
	use(q.Select(Users.ID).With(earlier, later).From(earlier))

	// DML CTE rules.
	insNoRet := q.NewCTE("ins", q.InsertInto(Users).Row(Users.Email.To("a@b.c")))
	insRet := q.NewCTE("ins", q.InsertInto(Users).Row(Users.Email.To("a@b.c")).Returning(Users.ID))
	use(q.Select(Users.ID).With(insNoRet).From(insNoRet))                                         // want `V036 data-modifying CTE "ins" cannot be read in From without Returning`
	use(insRet.NotMaterialized())                                                                 // want `V036 NotMaterialized is not allowed on a data-modifying CTE`
	use(q.Select(Users.ID).From(q.Subquery(q.Select(Users.ID).With(insRet).From(insRet), "sub"))) // want `V036 data-modifying CTE "ins" must be attached to the top-level statement`

	// Recursive CTE rules.
	use(q.Recursive("r", q.Select(q.Val(1)).From(Users), func(self q.CTE) q.Query { return q.Select(Users.ID).From(self) })) // want `V036 every column of a recursive CTE anchor needs a name`
	recBad := q.Recursive("r", q.Select(Users.ID, Users.Email).From(Users), func(self q.CTE) q.Query {                       // mismatch + LIMIT in step
		return q.Select(Users.ID).From(self).Limit(5) // want `V036 Recursive: anchor has 2 columns, recursive step has 1` `V036 Limit is not allowed in the recursive term of Recursive`
	})
	use(recBad.SearchDepthFirst("ord")) // want `V036 SearchDepthFirst requires at least one BY column`
	use(recBad.Cycle("mark", "path"))   // want `V036 Cycle requires at least one BY column`

	// V037: duplicate table or alias name in scope.
	use(q.Select(Users.ID).From(Users).Join(Users).On(Users.ID.Eq(1))) // want `V037 duplicate table or alias name "users"`
	uAlias := Users.As("u")
	oAlias := Orders.As("u")
	use(q.Select(uAlias.ID).From(uAlias).Join(oAlias).On(oAlias.UserID.EqX(uAlias.ID))) // want `V037 duplicate table or alias name "u"`
	u2 := Users.As("u2")
	use(q.Select(Users.ID).From(Users).Join(u2).On(u2.ID.EqX(Users.ID))) // fine: distinct alias
}

func testCommandsAndConsts(cache *q.Cache) {
	d := q.Dialect{Version: q.PG19}
	// V038: COPY & Batch
	use(q.CopyTableOut(Users).With(q.WithFreeze))                                // want `V038 WithFreeze is only valid on COPY ... FROM`
	use(q.CopyIn(Users, Users.Email).With(q.WithForceQuote(Users, Users.Email))) // want `V038 WithForceQuote is only valid on COPY ... TO`
	use(q.CopyIn(Users, Users.Email).With(q.WithRejectLimit(5)))                 // want `V038 WithRejectLimit requires WithOnError`
	use(q.CopyIn(Users, Users.Email).Where(Users.Balance.Gt(0)))                 // want `V038 COPY FROM ... WHERE with parameters requires .InlineArgs`
	_, _ = pgxexec.CopyIn(nil, nil, q.CopyIn(Users), nil)                        // want `V038 pgxexec.CopyIn requires at least one column`
	var b pgxexec.Batch
	stExec, err := q.Render(d, q.Execute("p", 1))
	_ = err
	b.Queue(stExec) // want `V038 pgxexec.Batch.Queue cannot run qlx.Execute with bound arguments`

	// V039: Param / Prepare / Bind
	pZero := q.Param[int64]{} // want `V039 uninitialized qlx.Param`
	p1 := q.NewParam[int64]()
	stSel, errSel := q.Render(d, q.Select(Users.ID).From(Users).Where(Users.ID.EqX(p1)))
	_ = errSel
	_, _ = stSel.Args(p1.Bind(1), p1.Bind(2))                                                                                         // want `V039 parameter p1 is bound twice`
	use(q.ExecuteInline("q1", p1))                                                                                                    // want `V039 qlx.Param cannot be used inside ExecuteInline`
	use(q.Prepare("prep1", q.Select(Users.ID).From(Users).Where(Users.ID.EqX(p1))))                                                   // want `V039 parameter p1 used in Prepare has no Declare`
	use(q.Prepare("prep2", q.Select(Users.ID).From(Users).Where(Users.ID.Eq(1))))                                                     // want `V039 Prepare statements may only use typed Params`
	use(q.Prepare("prep3", q.Select(Users.ID).From(Users).Where(Users.ID.EqX(p1)), q.Declare(p1, q.PgInt8), q.Declare(p1, q.PgInt8))) // want `V039 parameter p1 declared twice in Prepare`
	_ = pZero

	// Additional V012 / V013 guards
	use(q.Union(q.Select(Users.ID).From(Users), q.Select(Orders.ID).From(Orders)).OrderBy(Users.ID.Asc())) // want `V013 SetQuery.OrderBy must use`
	s := q.Union(q.Select(Users.ID).From(Users), q.Select(Orders.ID).From(Orders))
	use(s.OrderBy(s.ByName(Users.Email))) // want `V013 SetQuery.OrderBy column "email" is not one of the query's output columns`
	use(q.Window().ExcludeCurrentRow())   // want `V012 ExcludeCurrentRow requires a frame clause`
	nw := q.NewWindow("w", q.Window().OrderBy(Users.ID.Asc()))
	use(nw.Extend().PartitionBy(Users.Tier))                                                  // want `V013 PartitionBy cannot be added to a WindowSpec built with Extend/Spec`
	use(q.Window().Rows(q.CurrentRow, q.Preceding(1)))                                        // want `V013 window frame start cannot come after frame end`
	use(q.Select(q.Count(Users.ID).Distinct().Over(q.Window())).From(Users))                  // want `V013 DISTINCT aggregate cannot be used as a window function`
	use(q.Select(Users.ID).From(Users).Windows(nw, q.NewWindow("w", q.Window())))             // want `V013 duplicate WINDOW name "w"`
	use(q.Truncate(Users.As("u")))                                                            // want `V013 TRUNCATE does not accept an aliased table`
	use(q.JSONArrayFrom(q.Select(Users.ID).From(Users)).Filter(Users.Balance.Gt(0)).Expr())   // want `V013 Filter is not allowed on JSONArrayFrom`
	use(q.XMLColOrdinality(q.NewField[int64]("n")).Path(q.Val("/a")))                         // want `V013 Path cannot be used on an XMLColOrdinality column`
	use(q.Begin(q.TxMode{Deferrable: true}))                                                  // want `V013 TxMode.Deferrable requires Isolation: qlx.Serializable and ReadOnly: true`
	use(q.Rollup())                                                                           // want `V012 Rollup requires at least one argument`
	use(q.JoinOrder(q.Rel(q.On(Users))))                                                      // want `V012 JoinOrder requires at least two items`
	use(q.Swappable(q.Group(q.Rel(q.On(Users)), q.Rel(q.On(Orders))), q.Rel(q.On(Accounts)))) // want `V013 Swappable cannot contain Group sublists`
	use(q.AnalyzeTables([]q.MaintOption{q.VacFull}, q.Target(Users)))                         // want `V013 VacFull is a VACUUM option`
	use(q.Reindex(q.ReindexSchema, "public", "public"))                                       // want `V013 REINDEX SCHEMA does not accept a schema name`

	// V040: enums, numeric bounds, zero literals, identifiers, KeyCol, Cache, nil
	use(q.LockTable(q.LockMode("BOGUS"), false, Users))                                              // want `V040 "BOGUS" is not a valid LockMode`
	use(q.CopyIn(Users, Users.Email).With(q.WithFormat(q.CopyFormat("xml"))))                        // want `V040 "xml" is not a valid CopyFormat`
	use(q.JoinMethod("BAD_JOIN").Using(q.On(Users)))                                                 // want `V040 "BAD_JOIN" is not a valid JoinMethod`
	use(q.Select(Users.ID).From(Users).Limit(-1))                                                    // want `V040 Limit count must be non-negative`
	use(q.Select(Users.ID).From(Users.TableSample(q.Bernoulli(120))))                                // want `V040 Bernoulli percentage must be in`
	use(q.Select(q.CurrentTimeP(9)).From(Users))                                                     // want `V040 CurrentTimeP precision must be between 0 and 6`
	use(q.WaitForLSN("not-lsn", -1, false))                                                          // want `V040 "not-lsn" is not a valid PostgreSQL LSN` `V040 WaitForLSN timeout must be non-negative` `V009 WaitForLSN requires PostgreSQL 19`
	use(q.Explain(q.Select(Users.ID).From(Users), q.ExplainOption{}))                                // want `V040 zero value ExplainOption`
	use(q.Tagged("bad name", q.Select(Users.ID).From(Users)))                                        // want `V040 "bad name" is not a valid Tagged name`
	_, _ = cache.Render(d, badShape{}, func() q.Statement { return q.Select(Users.ID).From(Users) }) // want `V040 Cache.Render key type .* is not comparable`
	use(q.KeyAsc(Users.Nickname))                                                                    // want `V040 KeyAsc key column is nullable`
	kID := q.KeyAsc(Users.ID)
	use(kID.After(0))
	kNick := q.KeyAsc(Users.Nickname)   // want `V040 KeyAsc key column is nullable`
	use(kNick.After(qt.None[string]())) // want `V040 KeyCol.After\(qt.None\)`
	use(q.Explain(nil))                 // want `V040 Explain statement argument must not be nil`
	_ = time.Second

	// W7-4 & W7-5 regressions.
	// Closing-line //qlx:ignore on multi-line chain (no V034).
	use(q.Update(Users).
		Set(Users.Balance.To(1))) //qlx:ignore V002 intentional bulk update

	// Inner .With shadows outer forward CTE name (no V036).
	c2Shadow := q.NewCTE("c2_shadow", q.Select(Users.ID).From(Users))
	cLocalShadow := q.NewCTE("c2_shadow", q.Select(Users.ID).From(Users))
	c1Shadow := q.NewCTE("c1_shadow", q.Select(Users.ID).From(cLocalShadow).With(cLocalShadow))
	use(q.Select(Users.ID).From(c2Shadow).With(c1Shadow, c2Shadow))

	// Case-sensitive V037 aliases, overwritten From, and reassigned table var (no false V037).
	uUpper := Users.As("U")
	oLower := Orders.As("u")
	use(q.Select(uUpper.ID).From(uUpper).Join(oLower).On(oLower.UserID.EqX(uUpper.ID)))
	use(q.Select(Users.ID).From(Users).From(Users))
	tVar := q.FromItem(Users)
	tVar = Orders
	use(q.Select(Users.ID).From(Users).Join(tVar).On(Users.ID.Eq(1)))

	// V038 precision: non-constant WithOnError, overwritten CopyFromStdin.Where, standalone CopyQueryOut, var copy in Batch.Queue.
	var modeVar q.OnErrorMode
	use(q.CopyIn(Users, Users.Email).With(q.WithRejectLimit(5), q.WithOnError(modeVar)))
	use(q.CopyIn(Users, Users.Email).Where(Users.Balance.Gt(0)).Where(Users.Nickname.IsNotNull()))
	use(q.CopyQueryOut(q.Select(Users.ID).From(Users).Where(Users.ID.Eq(1)))) // want `V038 COPY \(query\) TO with bound parameters requires .InlineArgs`
	stExecCopy := stExec
	b.Queue(stExecCopy) // want `V038 pgxexec.Batch.Queue cannot run qlx.Execute with bound arguments`

	// V039 precision: Param copy preserves origin for Declare.
	pCopy := p1
	use(q.Prepare("prep_copy", q.Select(Users.ID).From(Users).Where(Users.ID.EqX(pCopy)), q.Declare(p1, q.PgInt8)))

	// V040 extra nil checks.
	use(q.Resolve(d, nil))      // want `V040 Resolve statement argument must not be nil`
	use(q.NewCTE("c_nil", nil)) // want `V040 NewCTE body must not be nil`
	use(q.KeyAsc[int64](nil))   // want `V040 KeyAsc operand must not be nil`
}
