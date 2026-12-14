package gaps

import (
	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
	"testdata/src/repo"
)

func use(...any) {}

// ---- GRANT / REVOKE ----

func grants() {
	r := q.NewRole("app")
	use(q.Grant(q.PrivSelect).OnTables(Users).To(r))                      // fine
	use(q.Revoke(q.PrivSelect).OnTables(Users).From(r).Cascade())         // fine
	use(q.Grant().OnTables(Users).To(r))                                  // want `V023 GRANT needs at least one privilege`
	use(q.Grant(q.PrivSelect).To(r))                                      // want `V023 GRANT needs OnTables`
	use(q.Grant(q.PrivSelect).OnTables(Users))                            // want `V023 GRANT needs To`
	use(q.Revoke(q.PrivSelect).OnTables(Users))                           // want `V023 REVOKE needs From`
	use(q.Grant(q.PrivSelect).OnTables(Users).From(r))                    // want `V023 GRANT names its roles with To, not From`
	use(q.Revoke(q.PrivSelect).OnTables(Users).To(r))                     // want `V023 REVOKE names its roles with From, not To`
	use(q.Revoke(q.PrivSelect).OnTables(Users).From(r).WithGrantOption()) // want `V023 WithGrantOption applies to GRANT only`
	use(q.Grant(q.PrivSelect).OnTables(Users).To(r).Cascade())            // want `V023 Cascade applies to REVOKE only`
	use(q.Grant(q.PrivSelect).OnTables().To(r))                           // want `V023 GRANT OnTables has no argument`
	g := q.Grant(q.PrivSelect).OnTables(Users)                            // assigned: may be completed later
	use(g.To(r))
}

// ---- REFRESH, SET CONSTRAINTS ----

func commands() {
	use(q.RefreshMaterializedView("public", "mv").Concurrently())              // fine
	use(q.RefreshMaterializedView("public", "mv").Concurrently().WithNoData()) // want `V024 REFRESH MATERIALIZED VIEW cannot combine`
	use(q.SetConstraints(true))                                                // want `V024 SetConstraints needs at least one constraint name`
	use(q.SetConstraints(true, "fk"))                                          // fine
	use(q.SetConstraintsAll(true))                                             // fine
}

// ---- table functions, JSON_TABLE, XMLTABLE ----

func tables(doc q.Operand[qt.RawJSON], x q.Operand[qt.XML], xp q.Operand[string]) {
	use(q.Select(Users.ID).From(q.Func("", "f")))                                 // want `V021 Func needs As`
	use(q.Select(Users.ID).From(q.Func("", "f").As("t", q.NewField[int64]("c")))) // fine
	use(q.Select(Users.ID).From(q.Func("", "f").As("t")))                         // want `V021 TableFunc.As requires at least one column`
	use(q.JSONTable(doc, q.Root(), "t"))                                          // want `V021 JSONTable needs at least one column`
	use(q.XMLTable(xp, x, "t"))                                                   // want `V021 XMLTable needs at least one column`
	use(q.JSONTable(doc, q.Root(), "", q.JSONColNested(q.Root())))                // want `V021 JSONTable needs a non-empty alias` `V012 JSONColNested requires at least one column`
}

// ---- JSON ----

func jsonPaths(doc q.Operand[qt.RawJSON], n q.Operand[int64]) {
	use(q.Select(Users.ID).From(Users).Where(q.JSONExists(doc, q.Var("min").Key("a")).Pred()))                                    // want `V022 path variable \$min is not passed`
	use(q.Select(Users.ID).From(Users).Where(q.JSONExists(doc, q.Var("min")).Passing(q.Pass("min", n)).Pred()))                   // fine
	use(q.Select(Users.ID).From(Users).Where(q.JSONExists(doc, q.Var("min")).Passing(q.Pass("min", n), q.Pass("min", n)).Pred())) // want `V013 path variable \$min is passed twice`
	use(q.Select(Users.ID).From(Users).Where(q.JSONExists(doc, q.Var("a")).Passing(q.Pass("b", n)).Pred()))                       // want `V022 path variable \$a is not passed`
	use(q.JSONQuery(doc, q.Root()).WithWrapper().OmitQuotes())                                                                    // want `V022 KeepQuotes/OmitQuotes cannot be combined`
	use(q.JSONQuery(doc, q.Root()).OmitQuotes())                                                                                  // fine
	use(q.JSONObjectAgg(q.JSONPair{}))                                                                                            // want `V012 empty JSONPair`
	use(q.JSONObject(q.JSONKV(Users.Email, Users.ID)))                                                                            // fine
}

// A path or a PASSING item held in a variable assigned once is followed.
func jsonVars(doc q.Operand[qt.RawJSON], n q.Operand[int64], param q.JSONPath) {
	path := q.Var("lo").Key("a")
	pass := q.Pass("lo", n)
	use(q.Select(Users.ID).From(Users).Where(q.JSONExists(doc, path).Pred()))               // want `V022 path variable \$lo is not passed`
	use(q.Select(Users.ID).From(Users).Where(q.JSONExists(doc, path).Passing(pass).Pred())) // fine
	use(q.Select(Users.ID).From(Users).Where(q.JSONExists(doc, param).Pred()))              // fine: a parameter, steps unknown
	moved := q.Var("hi")
	moved = q.Root()
	use(q.Select(Users.ID).From(Users).Where(q.JSONExists(doc, moved).Pred())) // fine: reassigned, silent
}

// ---- CTE SEARCH / CYCLE ----

func ctes() {
	plain := q.NewCTE("p", q.Select(Users.ID).From(Users))
	use(q.Select(Users.ID).From(Users).OrderBy(plain.SearchOrder())) // want `V025 SearchOrder on a CTE built without`
	use(plain.CycleMark())                                           // want `V025 CycleMark on a CTE built without Cycle`
	use(q.NewCTE("p", q.Select(Users.ID).From(Users)).CycleMark())   // want `V025 CycleMark on a CTE built without Cycle`
	r := q.Recursive("r", q.Select(Users.ID).From(Users), func(self q.CTE) q.Query { return q.Select(Users.ID).From(Users) }).SearchDepthFirst("ord", Users.ID)
	use(q.Select(Users.ID).From(Users).OrderBy(r.SearchOrder())) // fine
}

// ---- windows ----

func windows() {
	w := q.NewWindow("w", q.Window().OrderBy(Users.ID.Asc()))
	other := q.NewWindow("o", q.Window().OrderBy(Users.ID.Asc()))
	use(q.Select(q.RowNumber().Over(w.Spec())).From(Users).Windows(w))     // fine
	use(q.Select(q.RowNumber().Over(w.Spec())).From(Users).Windows(other)) // want `V020 window w is not defined`
	// A copy of a named window is that window.
	w2 := w
	use(q.Select(q.RowNumber().Over(w2.Spec())).From(Users).Windows(w))                                                                         // fine: w2 is w
	use(q.Select(q.RowNumber().Over(w.Spec())).From(Users).Windows(w2))                                                                         // fine: w2 defines w
	use(q.Select(q.RowNumber().Over(w2.Spec())).From(Users).Windows(other))                                                                     // want `V020 window w2 is not defined`
	use(q.Select(q.RowNumber().Over(w.Spec())).From(Users))                                                                                     // want `V020 window w is not defined`
	use(q.Select(Users.ID).From(Users).Where(q.RowNumber().Over(q.Window().OrderBy(Users.ID.Asc())).Eq(1)))                                     // want `V019 window function in WHERE`
	use(q.Select(Users.ID).From(Users).Where(q.Exists(q.Select(q.RowNumber().Over(q.Window().OrderBy(Users.ID.Asc()))).From(Orders))))          // fine: its own query
	use(q.Update(Users).Set(Users.Balance.ToX(q.RowNumber().Over(w.Spec()))).Where(Users.ID.Eq(1)))                                             // want `V019 window function in SET`
	use(q.DeleteFrom(Users).Where(Users.ID.Eq(1)).Returning(q.RowNumber().Over(w.Spec())))                                                      // want `V019 window function in RETURNING`
	use(q.Select(q.CountAll().Filter(q.RowNumber().Over(q.Window().OrderBy(Users.ID.Asc())).Eq(1))).From(Users))                                // want `V019 window function in FILTER`
	use(q.Merge(Users).Using(Orders).On(Orders.UserID.EqX(Users.ID)).WhenMatched().ThenUpdate(Users.Balance.ToX(q.RowNumber().Over(w.Spec())))) // want `V019 window function in THENUPDATE`
	use(q.Select(Users.ID).From(Users).DistinctOn(q.RowNumber().Over(q.Window().OrderBy(Users.ID.Asc()))))                                      // fine: window functions in DISTINCT ON are allowed across PG16+ (see distinctwin)
	use(q.Select(Users.ID).From(Users).DistinctOn(Users.ID))                                                                                    // fine
}

// ---- foreign targets ----

func targets() {
	use(q.InsertInto(Users).Row(Users.Email.To("a")).OnConflict(Orders.ID).DoNothing())                    // want `V026 conflict column Orders.ID belongs to Orders` `V006 column Orders.ID`
	use(q.InsertInto(Users).Row(Users.Email.To("a")).OnConflict(Users.Email).DoUpdate(Orders.Total.To(1))) // want `V026 DoUpdate assigns Orders.Total` `V006 column Orders.Total`
	use(q.Update(Users).Set(Orders.Total.To(1)).Where(Users.ID.Eq(1)))                                     // want `V026 Set assigns Orders.Total` `V006`
	use(q.InsertInto(Users).Row(Orders.Status.To("x")))                                                    // want `V026 Row assigns Orders.Status`
	u := Users.As("u")
	use(q.Update(u).Set(u.Email.To("x")).Where(u.ID.Eq(1)))                     // fine: the alias is the target
	use(q.Update(Users.As("u")).Set(u.Email.To("x")).Where(u.ID.Eq(1)))         // fine: the same alias spelled inline
	use(q.Update(Users.As("v")).Set(u.Email.To("x")).Where(Users.ID.Eq(1)))     // want `V026 Set assigns u.Email` `V006 column u.Email` `V006 column Users.ID`
	use(q.Update(Users.As("v")).Set(Users.Email.To("x")).Where(Users.ID.Eq(1))) // want `V026 Set assigns Users.Email` `V006 column Users.Email` `V006 column Users.ID`
	use(q.Update(u).Set(Orders.Total.To(1)).Where(u.ID.Eq(1)))                  // want `V026 Set assigns Orders.Total` `V006 column Orders.Total`
	use(q.Update(Users).Set(Users.Balance.To(1)).Where(Users.ID.Eq(1)))         // fine
	// Values rows are assignments for the INSERT target: a RowValues naming
	// another table's column is a foreign target (V026), not an INSERT into
	// that other table (the old V008 message named orders).
	use(q.InsertInto(Users).Values(q.RowValues(Orders.Total.To(1))))  // want `V026 Values assigns Orders.Total`
	use(q.InsertInto(Users).Values(q.RowValues(Users.Email.To("a")))) // fine
	// A RowValues held in a variable and used in Values is followed for
	// V026/V008 against the INSERT target, and never guessed standalone.
	foreignRow := q.RowValues(Orders.Total.To(1)) // want `V026 Values assigns Orders.Total`
	use(q.InsertInto(Users).Values(foreignRow))
	missingRow := q.RowValues(Users.Tier.To("x")) // want `V008 INSERT INTO users does not set required column\(s\) email`
	use(q.InsertInto(Users).Values(missingRow))
	okRow := q.RowValues(Users.Email.To("a"))
	use(q.InsertInto(Users).Values(okRow)) // fine
}

// The scope of INSERT and MERGE clauses: the target table (and MERGE's USING
// source), not whatever table a clause happens to name.
func scopes() {
	use(q.InsertInto(Users).Row(Users.Email.To("a")).Returning(Users.ID))  // fine
	use(q.InsertInto(Users).Row(Users.Email.To("a")).Returning(Orders.ID)) // want `V006 column Orders.ID`
	// A subquery in DoUpdate may correlate with the INSERT target: it is
	// judged in the target's scope, not again with the outer scope alone.
	use(q.InsertInto(Users).Row(Users.Email.To("a")).OnConflict(Users.Email).DoUpdateWhere(q.Exists(q.Select(Orders.ID).From(Orders).Where(Orders.UserID.EqX(Users.ID))), Users.Tier.To("x"))) // fine
	use(q.Merge(Users).Using(Orders).On(Orders.UserID.EqX(Users.ID)).WhenMatched().ThenUpdate(Users.Balance.To(1)))                                                                            // fine
	use(q.Merge(Users).Using(Orders).On(Accounts.ID.EqX(Users.ID)).WhenMatched().ThenUpdate(Users.Balance.To(1)))                                                                              // want `V006 column Accounts.ID`
	use(q.Merge(Users).Using(Orders).On(Orders.UserID.EqX(Users.ID)).WhenMatched().ThenUpdate(Accounts.Balance.To(1)))                                                                         // want `V026 ThenUpdate assigns Accounts.Balance`
	// Each WHEN sees only its own side(s): conditions and assignment
	// values are judged there, receivers by V026.
	use(q.Merge(Users).Using(Orders).On(Orders.UserID.EqX(Users.ID)).WhenNotMatched(Users.ID.Eq(1)).ThenInsert(Users.Email.To("a"), Users.Tier.ToX(Orders.Status))) // want `V006 column Users.ID`
	use(q.Merge(Users).Using(Orders).On(Orders.UserID.EqX(Users.ID)).WhenNotMatched().ThenInsert(Users.Balance.ToX(Users.Balance)))                                 // want `V006 column Users.Balance` `V008 INSERT INTO users does not set required`
	use(q.Merge(Users).Using(Orders).On(Orders.UserID.EqX(Users.ID)).WhenNotMatched().ThenInsert(Users.Email.ToX(Orders.Status)))                                   // fine: source value, target receiver
	use(q.Merge(Users).Using(Orders).On(Orders.UserID.EqX(Users.ID)).WhenNotMatchedBySource().ThenUpdate(Users.Balance.ToX(Orders.Total)))                          // want `V006 column Orders.Total`
	use(q.Merge(Users).Using(Orders).On(Orders.UserID.EqX(Users.ID)).WhenMatched().ThenUpdate(Users.Balance.ToX(Orders.Total)))                                     // fine: MATCHED sees both sides
	// INSERT row values cannot see the target table.
	use(q.InsertInto(Users).Row(Users.Email.To("a"), Users.Balance.ToX(Users.Balance))) // want `V006 column Users.Balance`
	// A MERGE handed straight to a caller is still one chain: correlated
	// subqueries in On see target and source, as the renderer renders them.
	use(q.Merge(Users).Using(Orders).On(q.Exists(q.Select(Accounts.ID).From(Accounts).Where(Accounts.ID.EqX(Orders.UserID)))).WhenMatched().ThenUpdate(Users.Balance.To(1))) // fine
	// Without Using the statement is already invalid (V012), but its
	// ThenInsert values are still judged: no source is in scope.
	use(q.Merge(Users).On(Users.ID.Eq(1)).WhenNotMatched().ThenInsert(Users.Email.To("a"), Users.Balance.ToX(Accounts.Balance))) // want `V012 MERGE needs Using` `V006 column Accounts.Balance`
	// A RowValues variable's values are judged at the Values site too
	// (the diagnostic lands on the offending selector at its definition).
	rv := q.RowValues(Users.Email.To("a"), Users.Balance.ToX(Users.Balance)) // want `V006 column Users.Balance`
	use(q.InsertInto(Users).Values(rv))                                      // fine
	// A typedName argument is name-only, never a scope reference: the
	// Users.Email handle in ArrayFromQuery names the subquery's output.
	use(q.Select(Orders.ID, q.ArrayFromQuery(q.Select(Users.Email).From(Users), Users.Email)).From(Orders)) // fine
	// A CTE body sees only the outer scope, not the host FROM.
	use(q.Select(Accounts.ID).With(q.NewCTE("c", q.Select(Accounts.ID).From(Accounts).Where(Accounts.ID.EqX(Orders.ID)))).From(Accounts)) // want `V006 column Orders.ID`
	// A second Using replaces the source (the renderer keeps the last).
	use(q.Merge(Users).Using(Orders).Using(Accounts).On(Accounts.ID.EqX(Users.ID)).WhenNotMatched().ThenInsert(Users.Email.ToX(Orders.Status))) // want `V006 column Orders.Status`
	// Chunks rows are INSERT row values: judged in the outer scope, and
	// their assignment receivers by V026 like Row/Values.
	use(q.InsertInto(Users).Chunks([]q.RowAssigner{q.RowValues(Users.Email.To("a"), Users.Balance.ToX(Users.Balance))}, 10)) // want `V006 column Users.Balance`
	use(q.InsertInto(Users).Chunks([]q.RowAssigner{q.RowValues(Users.Email.To("a"), Orders.Total.To(1))}, 10))               // want `V026 Chunks assigns Orders.Total`
}

// A table passed in as a parameter, or copied into a local, may be the
// package table under another name: V006/V026 stay silent for it, and
// still fire for a different table's type.
func paramTables(u UsersT, o OrdersT) {
	copied := Users
	use(q.Select(u.ID, copied.Email).From(Users))                        // fine: may be Users
	use(q.Select(o.ID).From(Users))                                      // want `V006 column o.ID`
	use(q.Update(u).Set(Users.Email.To("x")).Where(u.ID.Eq(1)))          // fine: the parameter may be the target
	use(q.Update(Users).Set(copied.Email.To("x")).Where(Users.ID.Eq(1))) // fine: the copy is Users
	use(q.Update(Users).Set(o.Total.To(1)).Where(Users.ID.Eq(1)))        // want `V026 Set assigns o.Total` `V006 column o.Total`
}

// ---- COPY option versions (targets default 18,19; see app2 for lower targets) ----

func copies() {
	use(q.WithOnError(q.OnErrorSetNull)) // want `V009 COPY option OnErrorSetNull requires PostgreSQL 19`
	use(q.WithOnError(q.OnErrorIgnore))  // fine: 17
	use(q.WithFormat(q.CopyJSON))        // want `V009 COPY option CopyJSON requires PostgreSQL 19`
	use(q.WithFormat(q.CopyCSV))         // fine
}

// ---- helpers that return a builder leave the rest of the chain to the caller ----

func helperTableFunc() q.TableFunc { return q.Func("", "f") } // quiet: the caller names it with As

func helperUpdate() q.UpdateQuery { return q.Update(Users).Set(Users.Tier.To("x")) } // quiet: the caller adds Where

func helperStatement() q.Statement {
	return q.Update(Users).Set(Users.Tier.To("x")) // want `V002 UPDATE chain has neither Where nor All`
}

func helperFuncLit() func() q.Statement {
	return func() q.Statement {
		return q.Select(Users.ID).From(q.Func("", "f")) // want `V021 Func needs As`
	}
}

// ---- chains rooted in a helper or a variable are checked at the call site ----

func helperSelectBase() q.SelectQuery { return q.Select(Users.ID).From(Users) }

func genericSelect[T any](v T) q.SelectQuery { return q.Select(Users.ID).From(Users) }

func genericPair[A, B any](a A, b B) q.SelectQuery { return q.Select(Users.Email).From(Users) }

func helperRooted() {
	use(helperSelectBase().Where(Orders.ID.Eq(1))) // want `V006 column Orders.ID`
	use(helperSelectBase().Where(Users.ID.Eq(1)))  // fine
	use(helperSelectBase().Limit(1).FetchFirst(1)) // want `V013 Limit and FetchFirst cannot be combined`
	use(helperUpdate())                            // want `V002 UPDATE chain has neither Where nor All`
	// A generic helper is followed through its explicit instantiation.
	use(genericSelect[int](1).Where(Orders.ID.Eq(1)))            // want `V006 column Orders.ID`
	use(genericSelect[int](1).Where(Users.ID.Eq(1)))             // fine
	use(genericPair[int, string](1, "x").Where(Orders.ID.Eq(1))) // want `V006 column Orders.ID`

	sel := q.Select(Users.ID).From(Users)
	use(sel.Where(Orders.ID.Eq(1))) // want `V006 column Orders.ID`
	use(sel.Where(Users.ID.Eq(1)))  // fine
}

// A chain whose head is a parameter or another package's helper: the head's
// tables are invisible, so a subquery correlating with them is not judged.
func paramRooted(sel q.SelectQuery) {
	use(sel.Where(q.Exists(q.Select(Orders.ID).From(Orders).Where(Orders.UserID.EqX(Users.ID)))))                // fine: Users may be the invisible head's table
	use(repo.ActiveUsers().Where(q.Exists(q.Select(Orders.ID).From(Orders).Where(Orders.UserID.EqX(Users.ID))))) // fine: same, through a cross-package helper
}

// ---- ToIf and ToOrDefault ----

func optionalAssignments() {
	var tier qt.Opt[string]
	var nick qt.Opt[qt.Null[string]]
	var emailOpt qt.Opt[string]
	use(q.InsertInto(Users).Row(Users.Email.To("a"), Users.Tier.ToIf(tier), Users.Nickname.ToIf(nick)))                                       // fine
	use(q.InsertInto(Users).Row(Users.Email.To("a"), Users.Tier.ToOrDefault(tier)))                                                           // fine
	use(q.InsertInto(Users).Row(Users.Email.ToIf(qt.Of("a")), Users.Tier.To("x")))                                                            // fine: qt.Of is certainly set, so the assignment is unconditional
	use(q.InsertInto(Users).Row(Users.Email.ToOrDefault(qt.Of("a"))))                                                                         // fine: qt.Of is certainly set, so no DEFAULT is written
	use(q.InsertInto(Users).Row(Users.Email.ToIf(emailOpt)))                                                                                  // want `V008 INSERT INTO users sets required column email with ToIf`
	use(q.InsertInto(Users).Row(Users.Email.ToOrDefault(emailOpt)))                                                                           // want `V008 INSERT INTO users sets required column email with ToOrDefault`
	use(q.InsertInto(Users).Row(Users.Email.To("a"), Users.Tier.ToIf(tier), Users.Tier.To("y")))                                              // fine: the ToIf may be dropped at run time, so no duplicate is certain
	use(q.InsertInto(Users).Row(Users.Email.To("a"), Users.Tier.ToIf(tier)).Row(Users.Email.To("b"), Users.Tier.ToIf(tier)))                  // want `V013 ToIf can leave a column out of one row`
	use(q.InsertInto(Users).Row(Users.Email.To("a"), Users.Tier.ToIf(qt.Of("pro"))).Row(Users.Email.To("b"), Users.Tier.ToIf(qt.Of("gold")))) // fine: qt.Of is certainly set in every row
	use(q.InsertInto(Users).Row(Users.Email.To("a"), Users.Tier.ToOrDefault(tier)).Row(Users.Email.To("b"), Users.Tier.ToOrDefault(tier)))    // fine
	use(q.Update(Users).Set(Users.Tier.ToIf(tier), Users.Nickname.ToIf(nick)).Where(Users.ID.Eq(1)))                                          // fine
	use(q.Update(Users).Set(Users.Tier.ToIf(tier), Users.Tier.To("z")).Where(Users.ID.Eq(1)))                                                 // fine: conditional, see above
	use(q.Update(Users).Set(Orders.Status.ToIf(qt.Of("x"))).Where(Users.ID.Eq(1)))                                                            // want `V026 Set assigns Orders.Status` `V006`
	use(q.InsertInto(Users).Row(Users.Email.To("a")).OnConflict(Users.Email).DoUpdate(Users.Tier.ToIf(tier)))                                 // fine
}
