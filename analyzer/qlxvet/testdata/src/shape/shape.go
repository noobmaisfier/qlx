package shape

import (
	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
	"testdata/src/pgxexec"
)

func use(...any) {}

var tags = q.NewArrayCol[string](Users.TableRef, "tags")

// ---- UPDATE ----

func updates() {
	use(q.Update(Users).Where(Users.ID.Eq(1)))                                                   // want `V012 UPDATE has no assignment`
	use(q.Update(Users).Set().Where(Users.ID.Eq(1)))                                             // want `V012 UPDATE has no assignment`
	use(q.Update(Users).Set(Users.Balance.To(1), Users.Balance.To(2)).Where(Users.ID.Eq(1)))     // want `V013 column Users.Balance is assigned twice in this UPDATE`
	use(q.Update(Users).Set(Users.Balance.To(1)).Set(Users.Balance.To(2)).Where(Users.ID.Eq(1))) // want `V013 column Users.Balance is assigned twice`
	use(q.Update(Users).Set(Users.Balance.To(1), Users.Tier.To("x")).Where(Users.ID.Eq(1)))      // fine
	// Subscript assignments: elements of one column may repeat (the server
	// allows it), but an element and the whole column cannot mix.
	use(q.Update(Users).Set(tags.At(1).To("a"), tags.At(1).To("b")).Where(Users.ID.Eq(1)))     // fine: elements may repeat
	use(q.Update(Users).Set(tags.At(1).To("a"), tags.To([]string{"b"})).Where(Users.ID.Eq(1))) // want `V013 column tags is assigned twice`
	use(q.Update(Users).Set(tags.To([]string{"a"}), tags.At(1).To("b")).Where(Users.ID.Eq(1))) // want `V013 column tags is assigned twice`
	// A ToIf over qt.Of(...) is certainly present and counts toward a
	// duplicate; over an opaque option variable it does not (see gaps).
	use(q.Update(Users).Set(Users.Balance.ToIf(qt.Of(int64(1))), Users.Balance.To(2)).Where(Users.ID.Eq(1))) // want `V013 column Users.Balance is assigned twice in this UPDATE`
	use(q.Update(Users).Set(tags.At(1).ToIf(qt.Of("a")), tags.To([]string{"b"})).Where(Users.ID.Eq(1)))      // want `V013 column tags is assigned twice`
	u := q.Update(Users).Where(Users.ID.Eq(1))                                                               // assigned: may be completed later
	use(u.Set(Users.Balance.To(1)))
}

// ---- INSERT ----

func inserts() {
	use(q.InsertInto(Users))                                                                                                                    // want `V012 INSERT has no row`
	use(q.InsertInto(Users).Row())                                                                                                              // want `V012 INSERT has no row` `V008`
	use(q.InsertInto(Users).Row(Users.Email.To("a")).DefaultValues())                                                                           // want `V013 DefaultValues cannot be combined with rows`
	use(q.InsertInto(Users).Row(Users.Email.To("a")).FromQuery(q.Select(Users.Email).From(Users)).Columns(Users.Email))                         // want `V013 INSERT takes either rows or FromQuery`
	use(q.InsertInto(Users).FromQuery(q.Select(Users.Email).From(Users)))                                                                       // want `V012 INSERT ... SELECT needs Columns`
	use(q.InsertInto(Users).Columns(Users.Email, Users.Tier).FromQuery(q.Select(Users.Email).From(Users)))                                      // want `V013 INSERT names 2 columns but the query produces 1`
	use(q.InsertInto(Users).Columns(Users.Email).FromQuery(q.Select(Users.Email).From(Users)))                                                  // fine
	use(q.InsertInto(Users).Columns(Users.Email).FromQuery(q.Union(q.Select(Users.Email).From(Users), q.Select(Users.Email).From(Users))))      // fine
	use(q.InsertInto(Users).Row(Users.Email.To("a"), Users.Email.To("b")))                                                                      // want `V013 column Users.Email is assigned twice in this row`
	use(q.InsertInto(Users).Row(tags.At(1).To("a")))                                                                                            // want `V013 column tags is assigned by subscript in an INSERT row`
	use(q.InsertInto(Users).Row(tags.At(1).ToIf(qt.Of("a"))))                                                                                   // want `V013 column tags is assigned by subscript in an INSERT row`
	use(q.RowValues(tags.At(1).To("a")))                                                                                                        // want `V013 column tags is assigned by subscript in RowValues`
	use(q.InsertInto(Users).Row(Users.Email.To("a")).Row(Users.Tier.To("x")))                                                                   // want `V013 rows of one INSERT must assign the same columns` `V008`
	use(q.InsertInto(Users).Row(Users.Email.To("a"), Users.Tier.To("x")).Row(Users.Tier.To("y"), Users.Email.To("b")))                          // fine: same set, other order
	use(q.InsertInto(Users).Values(q.RowValues(Users.Email.To("a")), q.RowValues(Users.Tier.To("x"))))                                          // want `V013 rows of one INSERT must assign the same columns` `V008 INSERT INTO users does not set required column\(s\) email`
	use(q.InsertInto(Users).Values(q.RowValues(Users.Email.To("a"), Users.Tier.To("x")), q.RowValues(Users.Tier.To("y"), Users.Email.To("b")))) // fine: same set, other order
	use(q.InsertInto(Users).Row(Users.Email.To("a")).Values(q.RowValues(Users.Tier.To("x"))))                                                   // want `V013 rows of one INSERT must assign the same columns` `V008`
	use(q.InsertInto(Users).DefaultValues())                                                                                                    // want `V008 INSERT INTO users does not set required`
	use(q.InsertInto(Users.Only()).Row(Users.Email.To("a")))                                                                                    // want `V013 INSERT does not accept ONLY`
}

func conflicts() {
	use(q.InsertInto(Users).Row(Users.Email.To("a")).OnConflict().DoUpdate(Users.Tier.To("x")))                                // want `V012 ON CONFLICT DoUpdate needs conflict columns`
	use(q.InsertInto(Users).Row(Users.Email.To("a")).OnConflict(Users.Email).DoUpdate())                                       // want `V012 DoUpdate needs at least one assignment`
	use(q.InsertInto(Users).Row(Users.Email.To("a")).OnConflict(Users.Email).DoUpdate(Users.Tier.To("x"), Users.Tier.To("y"))) // want `V013 column Users.Tier is assigned twice in DoUpdate`
	use(q.InsertInto(Users).Row(Users.Email.To("a")).OnConflict(Users.Email).DoUpdateWhere(Users.ID.Eq(1)))                    // want `V012 DoUpdateWhere needs at least one assignment`
	use(q.InsertInto(Users).Row(Users.Email.To("a")).OnConflict(Users.Email).DoSelect())                                       // want `V012 DoSelect needs a Returning list` `V009 DoSelect requires PostgreSQL 19`
	use(q.InsertInto(Users).Row(Users.Email.To("a")).OnConflict().DoNothing())                                                 // fine: DO NOTHING needs no target
	use(q.InsertInto(Users).Row(Users.Email.To("a")).OnConflict(Users.Email).DoUpdate(Users.Tier.To("x")))                     // fine
}

// ---- MERGE ----

func merges() {
	use(q.Merge(Users).On(Users.ID.EqX(Orders.UserID)).WhenMatched().ThenDelete())                                                     // want `V012 MERGE needs Using` `V006 column Orders.UserID`
	use(q.Merge(Users).Using(Orders).WhenMatched().ThenDelete())                                                                       // want `V012 MERGE needs On`
	use(q.Merge(Users).Using(Orders).On(Users.ID.EqX(Orders.UserID)))                                                                  // want `V012 MERGE needs at least one When clause`
	use(q.Merge(Users).Using(Orders).On(Users.ID.EqX(Orders.UserID)).WhenMatched().ThenUpdate())                                       // want `V012 ThenUpdate needs at least one assignment`
	use(q.Merge(Users).Using(Orders).On(Users.ID.EqX(Orders.UserID)).WhenMatched().ThenUpdate(Users.Tier.To("a"), Users.Tier.To("b"))) // want `V013 column Users.Tier is assigned twice in ThenUpdate`
	use(q.Merge(Users).Using(Orders).On(Users.ID.EqX(Orders.UserID)).WhenNotMatched().ThenInsert(tags.At(1).To("a")))                  // want `V013 column tags is assigned by subscript in ThenInsert`
	use(q.Merge(Users).Using(Orders).On(Users.ID.EqX(Orders.UserID)).WhenMatched().ThenDelete())                                       // fine
}

// ---- SELECT ----

func selects() {
	use(q.Select())                                                                                         // want `V012 Select with no item`
	use(q.Select(Users.ID).From(Users).Limit(1).FetchFirst(1))                                              // want `V013 Limit and FetchFirst cannot be combined`
	use(q.Select(Users.ID).From(Users).FetchFirst(1).WithTies())                                            // want `V013 WithTies needs FetchFirst and OrderBy`
	use(q.Select(Users.ID).From(Users).OrderBy(Users.ID.Asc()).FetchFirst(1).WithTies())                    // fine
	use(q.Select(Users.ID).CrossJoin(Orders))                                                               // want `V012 CrossJoin without From` `V006`
	use(q.Select(Users.ID).From(Users).CrossJoin(Orders))                                                   // fine
	use(q.Select(Users.ID).NaturalJoin(Orders))                                                             // want `V012 NaturalJoin without From` `V006`
	use(q.Select(Users.ID).From(Users).NaturalJoin(Orders).ForUpdate().Of(Orders))                          // fine
	use(q.Select(Users.ID).From(Users).Join(Orders).Using("id").ForUpdate().Of(Orders))                     // fine
	use(q.Select(Users.ID).From(Users).Join(Orders).Using())                                                // want `V012 Using needs at least one column name`
	use(q.Select(Users.ID).From(Users).Join(Orders).Using(""))                                              // want `V012 Using column name cannot be empty`
	use(q.Select(Users.ID).From(Users).Join(Orders).Using("id", "id"))                                      // want `V013 column id is listed twice in Using`
	use(q.Select(Users.ID, Accounts.ID).From(Users).Join(Orders).Using("id"))                               // want `V006 column Accounts.ID`
	use(q.Select(Users.ID).From(Users).ForUpdate().Of(Orders))                                              // want `V016 Of\(Orders\)`
	use(q.Select(Users.ID).From(Users).ForUpdate().Of(Users))                                               // fine
	use(q.Select(Users.ID).From(Users).ForUpdate().Of(Users.Only()))                                        // want `V013 FOR UPDATE OF does not accept ONLY`
	use(q.Select(Users.ID).From(Users).From(Orders))                                                        // want `V006 column Users.ID`
	use(q.Select(Orders.ID).From(Users).From(Orders))                                                       // fine: the last From wins
	use(q.Select(Users.ID).From(Orders).From(Users).ForUpdate().Of(Orders))                                 // want `V016 Of\(Orders\)`
	use(q.Select(Users.ID).From(Users).Join(Orders).On(Orders.UserID.EqX(Users.ID)).ForUpdate().Of(Orders)) // fine
	use(q.Select(Users.Email, q.CountAll()).From(Users).GroupBy(Orders.Status))                             // want `V014 column Users.Email` `V006`
	use(q.Select(Users.Email).From(Users).GroupBy(Users.ID))                                                // fine: primary key grouped
	use(q.Select(Users.Email).From(Users).GroupBy(Users.Email))                                             // fine
}

func setops() {
	use(q.Union(q.Select(Users.ID).From(Users), q.Select(Orders.ID, Orders.Total).From(Orders))) // want `V013 Union operands have 1 and 2 columns`
	use(q.Except(q.Select(Users.ID).From(Users), q.Select(Orders.ID).From(Orders)))              // fine
}

// ---- misc ----

func misc() {
	use(q.Case[string]().Else("x"))                                          // want `V012 CASE needs at least one When`
	use(q.Case[string]().When(Users.ID.Eq(1), "a").Else("x"))                // fine
	use(q.Truncate())                                                        // want `V012 Truncate needs at least one table`
	use(q.Truncate(Users))                                                   // fine
	use(q.NewCTE("c", q.Select(Users.ID).From(Users)).SearchDepthFirst("s")) // want `V017 SearchDepthFirst needs a recursive CTE`
	use(q.XMLConcat())                                                       // want `V012 XMLConcat needs at least one argument`
}

func explain() {
	use(q.Explain(q.Select(Users.ID).From(Users), q.IO))                        // want `V015 EXPLAIN option IO requires Analyze` `V009 EXPLAIN option IO requires PostgreSQL 19`
	use(q.Explain(q.Select(Users.ID).From(Users), q.Analyze, q.IO))             // want `V009 EXPLAIN option IO requires PostgreSQL 19`
	use(q.Explain(q.Select(Users.ID).From(Users), q.Analyze, q.GenericPlan))    // want `V015 EXPLAIN options Analyze and GenericPlan`
	use(q.Select(Users.ID).From(Users).Explain(q.Wal))                          // want `V015 EXPLAIN option Wal requires Analyze`
	use(q.Explain(q.Select(Users.ID).From(Users), q.Analyze, q.Wal, q.Buffers)) // fine
	use(q.Explain(q.Select(Users.ID).From(Users), q.Memory))                    // fine: 17 is below the targets
}

// ---- version gates on methods ----

func gates() {
	use(q.Update(Accounts).Set(Accounts.Balance.To(1)).Where(Accounts.ID.Eq(1)).Returning(Accounts.Balance.Old().As("b"))) // fine at 18
	use(q.Select(q.Uuidv7[string]()).From(Users))                                                                          // fine at 18
}

// ---- correlated subqueries use the outer tables (no V006) ----

var correlated = q.Select(Users.Email).From(Users).Where(
	q.Exists(q.Select(Orders.ID).From(Orders).Where(Orders.UserID.EqX(Users.ID))),
)

var lateral = q.Select(Users.Email).From(Users).LeftJoin(q.Lateral(
	q.Select(Orders.ID).From(Orders).Where(Orders.UserID.EqX(Users.ID)).Limit(1), "last")).On(q.True)

// A LATERAL subquery built before the query that joins it.
func lateralVar() {
	last := q.Lateral(q.Select(Orders.ID).From(Orders).Where(Orders.UserID.EqX(Users.ID)).Limit(1), "last")
	use(last)
}

// ---- row locks and DISTINCT ----

func locks() {
	use(q.Select(Users.ID).From(Users).ForUpdate())                                                           // fine
	use(q.Select(Users.Email).From(Users).Distinct().ForUpdate())                                             // want `V028 FOR UPDATE is not allowed with DISTINCT clause`
	use(q.Select(Users.Email).From(Users).GroupBy(Users.Email).ForShare())                                    // want `V028 FOR SHARE is not allowed with GROUP BY clause`
	use(q.Select(Users.Email).From(Users).GroupBy(Users.Email).Having(q.CountAll().Gt(1)).ForNoKeyUpdate())   // want `V028 FOR NO KEY UPDATE is not allowed with GROUP BY clause`
	use(q.Select(q.CountAll()).From(Users).ForUpdate())                                                       // want `V028 FOR UPDATE is not allowed with aggregate functions`
	use(q.Select(q.MaxN(Users.Nickname)).From(Users).ForUpdate())                                             // want `V028 FOR UPDATE is not allowed with aggregate functions`
	use(q.Select(q.MinN(Users.Nickname)).From(Users).ForUpdate())                                             // want `V028 FOR UPDATE is not allowed with aggregate functions`
	use(q.Select(Users.ID, q.RowNumber().Over(q.Window().OrderBy(Users.ID.Asc()))).From(Users).ForKeyShare()) // want `V028 FOR KEY SHARE is not allowed with window functions`
	use(q.Select(Users.ID).From(Users).Where(Users.ID.In(1, 2)).ForUpdate().SkipLocked())                     // fine
	use(q.Select(q.PercentileCont(0.5).WithinGroup(Users.Balance.Asc())).From(Users).ForUpdate())             // want `V028 FOR UPDATE is not allowed with aggregate functions`
	use(q.Select(q.AggCall[int64](0, 0, "public", "my_agg", Users.Balance)).From(Users).ForShare())           // want `V028 FOR SHARE is not allowed with aggregate functions`
}

func distinctOrder() {
	use(q.Select(Users.Email).From(Users).Distinct().OrderBy(Users.Email.Asc()))                                                  // fine
	use(q.Select(Users.Email).From(Users).Distinct().OrderBy(Users.ID.Asc()))                                                     // want `V029 SELECT DISTINCT needs its ORDER BY expressions in the select list, and Users.ID.Asc\(\) is not selected`
	use(q.Select(Users.Email, Users.ID).From(Users).Distinct().OrderBy(Users.ID.Desc()))                                          // fine
	use(q.Select(Users.Email.As("e")).From(Users).Distinct().OrderBy(Users.Email.Asc()))                                          // fine: the expression is selected, whatever its alias
	use(q.Select(q.CountAll()).From(Users).Distinct().OrderBy(Users.ID.Asc()))                                                    // want `V029 SELECT DISTINCT needs its ORDER BY expressions`
	use(q.Select(Users.Email).From(Users).DistinctOn(Users.Email).OrderBy(Users.Email.Asc(), Users.ID.Asc()))                     // fine
	use(q.Select(Users.Email).From(Users).DistinctOn(Users.Email).OrderBy(Users.ID.Asc()))                                        // want `V029 DISTINCT ON expressions must match the leading ORDER BY expressions`
	use(q.Select(Users.Email).From(Users).DistinctOn(Users.Email))                                                                // fine: no ORDER BY
	use(q.Select(Users.Email, Users.ID).From(Users).DistinctOn(Users.Email, Users.ID).OrderBy(Users.ID.Asc(), Users.Email.Asc())) // want `V029 .*Users\.ID\.Asc\(\) is not the DISTINCT ON` `V029 .*Users\.Email\.Asc\(\) is not the DISTINCT ON`
	use(q.Select(Users.Email, Users.ID).From(Users).DistinctOn(Users.Email, Users.ID).OrderBy(Users.Email.Asc()))                 // want `V029 .*shorter than the DISTINCT ON list`
	use(q.Select(Users.ID).From(Users).Distinct().DistinctOn(Users.Email))                                                        // want `V013 Distinct and DistinctOn cannot be combined`
	use(q.InsertInto(Users).Row(Users.Email.To("a")).OnConflict(Users.Email).DoNothing().ForUpdate())                             // want `V013 ForUpdate applies to ON CONFLICT DO SELECT only`
	use(q.InsertInto(Users).Row(Users.Email.To("a")).ForShare())                                                                  // want `V013 ForShare on INSERT requires OnConflict`
	use(q.JSONArray(Users.ID).OrderBy(Users.ID.Asc()).Expr())                                                                     // want `V013 OrderBy applies to JSONArrayAgg only`
	use(q.JSONArrayAgg(Users.ID).OrderBy(Users.ID.Asc()).Expr())                                                                  // fine
	use(q.ArrayFromQuery(q.Select(Users.ID, Users.Email).From(Users), Users.Email))                                               // want `V013 ArrayFromQuery subquery selects 2 columns`
}

// Spread DistinctOn / OrderBy arguments are unknown: no V013/V029.
func distinctSpreads() {
	ons := []q.Value{Users.Email}
	terms := []q.OrderTerm{Users.Email.Asc(), Users.ID.Asc()}
	use(q.Select(Users.ID).From(Users).Distinct().DistinctOn(ons...))                                    // fine: the spread may expand to nothing
	use(q.Select(Users.ID, Users.Email).From(Users).DistinctOn(Users.Email, Users.ID).OrderBy(terms...)) // fine: the spread may start with the DistinctOn columns
	use(q.Select(Users.Email).From(Users).Distinct().OrderBy(terms...))                                  // fine: spread order, unknown
}

// ONLY in a position whose grammar has none: the renderer refuses it.
func onlyRefusals() {
	use(q.CopyIn(Users.Only()))                                            // want `V013 COPY does not accept ONLY`
	use(q.CopyTableOut(Users.Only()))                                      // want `V013 COPY does not accept ONLY`
	use(q.Cluster(Users.Only(), "users_pkey"))                             // want `V013 CLUSTER does not accept ONLY`
	use(q.Vacuum(nil, q.Target(Users.Only())))                             // want `V013 VACUUM/ANALYZE target does not accept ONLY`
	use(q.Truncate(Users.Only()))                                          // want `V013 TRUNCATE does not accept ONLY`
	use(q.Grant(q.PrivSelect).OnTables(Users.Only()).To(q.NewRole("app"))) // want `V013 GRANT/REVOKE does not accept ONLY`
	use(q.Truncate(Users).Only())                                          // fine: the statement's own Only
	use(q.Vacuum(nil, q.Target(Users).Only()))                             // fine: the target's own Only

	onlyU := Users.Only()
	use(q.InsertInto(onlyU).Row(Users.Email.To("a"))) // want `V013 INSERT does not accept ONLY`
}

// ---- NULL assignments ----

func nulls() {
	use(q.Update(Users).Set(Users.Nickname.ToNull()).Where(Users.ID.Eq(1)))                                     // fine: nullable column
	use(q.Update(Users).Set(Users.Email.ToNull()).Where(Users.ID.Eq(1)))                                        // want `V030 Users.Email is declared NOT NULL`
	use(q.InsertInto(Users).Row(Users.Email.To("a"), Users.Balance.ToNull()))                                   // want `V030 Users.Balance is declared NOT NULL`
	use(q.Update(Users).Set(Users.Nickname.ToNull(), Users.Tier.ToNull()).Where(Users.ID.Eq(1)))                // want `V030 Users.Tier is declared NOT NULL`
	use(q.InsertInto(Users).Row(Users.Email.To("a")).OnConflict(Users.Email).DoUpdate(Users.Nickname.ToNull())) // fine
}

// An alias whose name is not a constant is not resolved to a table: the
// grouping check must stay silent for it, not dereference a missing table.
func dynamicAlias(name string) {
	use(q.Select(Users.As(name).Email, q.CountAll()).From(Users).GroupBy(Users.As(name).Tier)) // fine: unknown table, silence
	use(q.Select(Users.As(name).Email, q.CountAll()).From(Users).GroupBy(Orders.Status))       // want `V006`
}

// ---- bulk inserts, RowValues, SelectExists, pgxexec.Exists ----

func customBulkWrapper(base q.InsertQuery, rows []q.RowAssigner) {}

func bulkAndErgonomics(cl *pgxexec.Client, tx *pgxexec.Tx, rows []q.RowAssigner) {
	// Concrete InsertQuery base passed to bulk helpers or Chunks: no V012.
	_ = pgxexec.InsertMany(nil, nil, nil, q.InsertInto(Users), rows)
	_, _ = pgxexec.InsertManyReturning[int64](nil, nil, nil, q.InsertInto(Users).Returning(Users.ID), rows)
	_ = cl.InsertMany(nil, q.InsertInto(Users).OnConflict(Users.Email).DoNothing(), rows)
	_, _ = tx.InsertManyReturning(nil, q.InsertInto(Users).Returning(Users.ID), rows)
	customBulkWrapper(q.InsertInto(Users).Returning(Users.ID), rows)
	use(q.InsertInto(Users).Returning(Users.ID).Chunks(rows, 0))

	// Base already carrying rows / DefaultValues: V013.
	_ = pgxexec.InsertMany(nil, nil, nil, q.InsertInto(Users).Row(Users.Email.To("a")), rows)           // want `V013 InsertMany needs an insert without rows`
	_, _ = pgxexec.InsertManyReturning[int64](nil, nil, nil, q.InsertInto(Users).DefaultValues(), rows) // want `V013 InsertManyReturning needs an insert without rows` `V008 INSERT INTO users does not set required`
	use(q.InsertInto(Users).Row(Users.Email.To("a")).Chunks(rows, 0))                                   // want `V013 Chunks needs an insert without rows`

	// Broken DoUpdate inside a bulk base still reports V012.
	_ = cl.InsertMany(nil, q.InsertInto(Users).OnConflict(Users.Email).DoUpdate(), rows) // want `V012 DoUpdate needs at least one assignment`

	// RowValues checks: V012, V013, V008.
	use(q.RowValues())                                         // want `V012 RowValues needs at least one assignment`
	use(q.RowValues(Users.Email.To("a"), Users.Email.To("b"))) // want `V013 column Users.Email is assigned twice in this row`
	var tierOpt qt.Opt[string]
	use(q.RowValues(Users.Email.To("a"), Users.Tier.ToIf(qt.Of("pro"))))              // fine: qt.Of is certainly set
	use(q.RowValues(Users.Email.To("a"), Users.Tier.ToIf(tierOpt)))                   // want `V013 ToIf can leave a column out`
	use(q.RowValues(Users.Tier.To("pro")))                                            // want `V008 INSERT INTO users does not set required column\(s\) email`
	use(q.RowValues(Users.Email.ToOrDefault(qt.Of("a"))))                             // fine: qt.Of is certainly set
	use(q.RowValues(Users.Email.To("a"), Users.Tier.ToOrDefault(qt.Unset[string]()))) // fine

	// SelectExists & pgxexec.Exists V006 scope checks and V013 width checks.
	use(q.SelectExists(Users, Users.ID.Eq(1)))                                                                  // fine
	use(q.SelectExists(Users, Orders.ID.Eq(1)))                                                                 // want `V006`
	use(q.SelectExists(Users).Where(Users.ID.Eq(1)))                                                            // want `V006`
	use(q.Union(q.SelectExists(Users), q.Select(Users.ID, Users.Email).From(Users)))                            // want `V013 Union operands have 1 and 2 columns`
	use(q.InsertInto(Users).Columns(Users.Email, Users.Tier).FromQuery(q.SelectExists(Users)))                  // want `V013 INSERT names 2 columns but the query produces 1`
	_, _ = pgxexec.Exists(nil, nil, nil, Users, Users.ID.Eq(1))                                                 // fine
	_, _ = pgxexec.Exists(nil, nil, nil, Users, Orders.ID.Eq(1))                                                // want `V006`
	_, _ = cl.Exists(nil, Users, Orders.ID.Eq(1))                                                               // want `V006`
	_, _ = cl.Exists(nil, Users, q.Exists(q.Select(Orders.ID).From(Orders).Where(Orders.UserID.EqX(Users.ID)))) // fine: correlated subquery
}

// ---- V007 exemptions that are not exemptions ----

func groupChecks() {
	use(q.Select(Users.Email, q.CountAll().Filter(Users.ID.Gt(0))).From(Users))                // want `V007`
	use(q.Select(Users.Email, q.CountAll()).From(Users).Windows(q.NewWindow("g", q.Window()))) // want `V007`
	use(q.Select(Users.Email, q.CountAll()).From(Users).GroupBy(Users.Email))                  // fine
	use(q.Select(q.RowNumber().Over(q.Window())).From(Users))                                  // fine: window functions are not aggregates
	use(q.Select(q.SumBig(Users.Balance).Over(q.Window())).From(Users))                        // fine: OVER exempts
	// Aggregates recognised by type, not by name: AggCall, GroupingFn, a
	// catalog-style wrapper returning AggExpr, and WithinGroup completions.
	use(q.Select(Users.Email, q.AggCall[int64](0, 0, "public", "my_agg", Users.Balance)).From(Users))                      // want `V007`
	use(q.Select(Users.Email, q.GroupingFn(Users.Email)).From(Users))                                                      // want `V007`
	use(q.Select(Users.Email, customAgg(Users.Balance)).From(Users))                                                       // want `V007`
	use(q.Select(Users.Email, q.PercentileCont(0.5).WithinGroup(Users.Balance.Asc())).From(Users))                         // want `V007`
	use(q.Select(Users.Email, q.AggCall[int64](0, 0, "public", "my_agg", Users.Balance)).From(Users).GroupBy(Users.Email)) // fine
}

// customAgg stands for a pgcat catalog aggregate: another package's function
// returning q.AggExpr.
func customAgg(o q.Value) q.AggExpr[int64] {
	return q.AggCall[int64](0, 0, "public", "custom_agg", o)
}

// Parentheses around a handed-on chain do not stop it being handed on.
func parenHanded() {
	use((q.InsertInto(Users))) // want `V012 INSERT has no row`
}

// Subquery width for the quantified / IN forms, like Scalar.
func subqueryWidths() {
	use(q.Select(Users.ID).From(Users).Where(q.AnySelect(Users.ID, q.OpEq, q.Select(Users.ID, Users.Email).From(Users)))) // want `V013 AnySelect subquery selects 2 columns`
	use(q.Select(Users.ID).From(Users).Where(q.AllSelect(Users.ID, q.OpEq, q.Select(Users.ID).From(Users))))              // fine
	use(q.Select(Users.ID).From(Users).Where(q.InSelect(q.Expr[int64]{}, q.Select(Users.ID, Users.Email).From(Users))))   // want `V013 InSelect subquery selects 2 columns`
}

// Checkpoint(opts...) may expand to nothing: spread is unknown, silent.
func checkpointSpread(opts []q.CheckpointOption) {
	use(q.Checkpoint(opts...))          // fine: may be empty (plain CHECKPOINT)
	use(q.Checkpoint(q.CheckpointFast)) // want `V009 Checkpoint options requires PostgreSQL 19`
	use(q.Checkpoint())                 // fine
}

func reviewRegressionShapes(cond bool, cl *pgxexec.Client) {
	var tierOpt qt.Opt[string]

	// SetPatch consumes a RowValues variable cleanly (ToIf + subscript allowed; V008 skipped).
	patch := q.RowValues(tags.At(1).To("a"), Users.Tier.ToIf(tierOpt))
	use(q.Update(Users).SetPatch(patch).Where(Users.ID.Eq(1)))

	// Single-row InsertInto.Values accepts ToIf without V013.
	use(q.InsertInto(Users).Values(q.RowValues(Users.Email.To("a"), Users.Tier.ToIf(tierOpt))))

	// Chunks validates each row against target scope (V026) and required columns (V008).
	use(q.InsertInto(Users).Chunks([]q.RowAssigner{q.RowValues(Orders.Total.To(1))}, 10))   // want `V026`
	use(q.InsertInto(Users).Chunks([]q.RowAssigner{q.RowValues(Users.Tier.To("pro"))}, 10)) // want `V008 INSERT INTO users does not set required column\(s\) email`
	_ = cl

	// Multiple DistinctOn calls all contribute to the ORDER BY prefix check.
	use(q.Select(Users.ID, Users.Email).From(Users).DistinctOn(Users.ID).DistinctOn(Users.Email).OrderBy(Users.ID.Asc())) // want `V029`

	// Column-width mismatch follows a Select held in a variable.
	oneCol := q.Select(Users.ID).From(Users)
	use(q.InsertInto(Users).Columns(Users.Email, Users.Tier).FromQuery(oneCol)) // want `V013 INSERT names 2 columns but the query produces 1`
}
