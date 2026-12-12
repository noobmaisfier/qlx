package sql2go

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx/internal/codegen"
)

// The trees below follow libpg_query's JSON output (PostgreSQL 16/17 shape).
// They are built with small helpers so the tests read like the SQL they stand
// for; the real-parser round trip lives in parse_test.go (build tag sql2go).

type m = map[string]any

func s(v string) m { return m{"String": m{"sval": v}} }
func col(p ...string) m {
	var fs []any
	for _, x := range p {
		if x == "*" {
			fs = append(fs, m{"A_Star": m{}})
		} else {
			fs = append(fs, s(x))
		}
	}
	return m{"ColumnRef": m{"fields": fs, "location": 7}}
}
func ival(n int) m    { return m{"A_Const": m{"ival": m{"ival": n}}} }
func sval(v string) m { return m{"A_Const": m{"sval": m{"sval": v}}} }
func op(o string, l, r any) m {
	return m{"A_Expr": m{"kind": "AEXPR_OP", "name": []any{s(o)}, "lexpr": l, "rexpr": r}}
}
func and(a ...any) m { return m{"BoolExpr": m{"boolop": "AND_EXPR", "args": a}} }
func or(a ...any) m  { return m{"BoolExpr": m{"boolop": "OR_EXPR", "args": a}} }
func target(v any, alias string) m {
	t := m{"val": v}
	if alias != "" {
		t["name"] = alias
	}
	return m{"ResTarget": t}
}
func rv(name, alias string) m {
	r := m{"schemaname": "public", "relname": name, "inh": true}
	if alias != "" {
		r["alias"] = m{"aliasname": alias}
	}
	return m{"RangeVar": r}
}

// flat is how libpg_query writes the RangeVar of INSERT/UPDATE/DELETE: the
// fields directly, without the {"RangeVar": ...} wrapper a FROM item has.
func flat(n m) m { return n["RangeVar"].(m) }

func fn(name string, args ...any) m {
	return m{"FuncCall": m{"funcname": []any{s(name)}, "args": args}}
}
func fval(v string) m { return m{"A_Const": m{"fval": m{"fval": v}}} }
func rvS(schema, name, alias string) m {
	r := rv(name, alias)["RangeVar"].(m)
	r["schemaname"] = schema
	return m{"RangeVar": r}
}
func tree(stmt m) string {
	b, _ := json.Marshal(m{"stmts": []any{m{"stmt": stmt}}})
	return string(b)
}

func schema() []codegen.TableName {
	c := func(sql, field, fam, goT string, null bool) codegen.ColumnName {
		return codegen.ColumnName{SQL: sql, Field: field, Family: fam, GoType: goT, Nullable: null}
	}
	return []codegen.TableName{
		{Schema: "public", SQL: "users", Symbol: "Users", Columns: []codegen.ColumnName{
			c("id", "ID", "num", "int64", false), c("email", "Email", "text", "string", false),
			c("nickname", "Nickname", "text", "qt.Null[string]", true), c("tier", "Tier", "text", "string", false),
			c("balance", "Balance", "num", "int64", false), c("created_at", "CreatedAt", "time", "time.Time", false)}},
		{Schema: "public", SQL: "orders", Symbol: "Orders", Columns: []codegen.ColumnName{
			c("id", "ID", "num", "int64", false), c("user_id", "UserID", "num", "int64", false),
			c("total", "Total", "num", "int64", false), c("status", "Status", "text", "string", false)}},
	}
}

func conv1(t *testing.T, stmt m) (*Result, error) {
	t.Helper()
	return Convert(tree(stmt), schema(), Options{})
}

func must(t *testing.T, stmt m) *Result {
	t.Helper()
	r, err := conv1(t, stmt)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func norm(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestGroupedSelect(t *testing.T) {
	// SELECT u.id, u.email, count(o.id) AS order_count
	// FROM users u LEFT JOIN orders o ON o.user_id = u.id
	// WHERE u.tier = 'pro' AND u.nickname IS NOT NULL
	// GROUP BY u.id HAVING count(o.id) > 5 ORDER BY u.created_at DESC NULLS LAST LIMIT 50
	r := must(t, m{"SelectStmt": m{
		"targetList": []any{target(col("u", "id"), ""), target(col("u", "email"), ""),
			target(fn("count", col("o", "id")), "order_count")},
		"fromClause": []any{m{"JoinExpr": m{"jointype": "JOIN_LEFT", "larg": rv("users", "u"), "rarg": rv("orders", "o"),
			"quals": op("=", col("o", "user_id"), col("u", "id"))}}},
		"whereClause": and(op("=", col("u", "tier"), sval("pro")),
			m{"NullTest": m{"arg": col("u", "nickname"), "nulltesttype": "IS_NOT_NULL"}}),
		"groupClause":  []any{col("u", "id")},
		"havingClause": op(">", fn("count", col("o", "id")), ival(5)),
		"sortClause": []any{m{"SortBy": m{"node": col("u", "created_at"), "sortby_dir": "SORTBY_DESC",
			"sortby_nulls": "SORTBY_NULLS_LAST"}}},
		"limitCount": ival(50),
	}})
	want := `u := Users.As("u") o := Orders.As("o") stmt := q.Select(u.ID, u.Email, q.Count(o.ID).As("order_count")). From(u). LeftJoin(o).On(o.UserID.EqX(u.ID)). Where(u.Tier.Eq("pro"), u.Nickname.IsNotNull()). GroupBy(u.ID). Having(q.Count(o.ID).Gt(5)). OrderBy(u.CreatedAt.Desc().NullsLast()). Limit(50)`
	if norm(r.Code) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", r.Code, want)
	}
}

func TestPredicates(t *testing.T) {
	cases := []struct {
		name string
		pred m
		want string
	}{
		{"flipped literal", op("<", ival(100), col("balance")), `Where(Users.Balance.Gt(100))`},
		{"or inside and", and(or(op("=", col("tier"), sval("a")), op("=", col("tier"), sval("b"))), op(">", col("id"), ival(0))),
			`Where(q.Or(Users.Tier.Eq("a"), Users.Tier.Eq("b")), Users.ID.Gt(0))`},
		{"nullable literal", op("=", col("nickname"), sval("x")), `Where(Users.Nickname.Eq(qt.Some[string]("x")))`},
		{"negative literal", op(">", col("balance"), op("-", nil, ival(5))), `Where(Users.Balance.Gt(-5))`},
		{"arith", op(">", op("+", col("balance"), ival(1)), ival(10)), `Where(Users.Balance.Add(1).Gt(10))`},
		{"in", m{"A_Expr": m{"kind": "AEXPR_IN", "name": []any{s("=")}, "lexpr": col("id"),
			"rexpr": m{"List": m{"items": []any{ival(1), ival(2), ival(3)}}}}}, `Where(Users.ID.In(1, 2, 3))`},
		{"not like", m{"A_Expr": m{"kind": "AEXPR_LIKE", "name": []any{s("!~~")}, "lexpr": col("email"), "rexpr": sval("%@x.io")}},
			`Where(q.Not(Users.Email.Like("%@x.io")))`},
		{"between", m{"A_Expr": m{"kind": "AEXPR_BETWEEN", "name": []any{s("BETWEEN")}, "lexpr": col("balance"),
			"rexpr": m{"List": m{"items": []any{ival(1), ival(9)}}}}}, `Where(Users.Balance.Between(1, 9))`},
		{"lower", op("=", fn("lower", col("email")), sval("a@x.io")), `Where(Users.Email.Lower().Eq("a@x.io"))`},
	}
	for _, c := range cases {
		r := must(t, m{"SelectStmt": m{"targetList": []any{target(col("id"), "")},
			"fromClause": []any{rv("users", "")}, "whereClause": c.pred}})
		if !strings.Contains(norm(r.Code), c.want) {
			t.Errorf("%s:\n%s\nlacks %s", c.name, r.Code, c.want)
		}
	}
}

func TestInsertUpdateDelete(t *testing.T) {
	// INSERT INTO users (email, tier) VALUES ('a', 'pro')
	// ON CONFLICT (email) DO UPDATE SET tier = excluded.tier RETURNING id
	ins := must(t, m{"InsertStmt": m{
		"relation":   flat(rv("users", "")),
		"cols":       []any{m{"ResTarget": m{"name": "email"}}, m{"ResTarget": m{"name": "tier"}}},
		"selectStmt": m{"SelectStmt": m{"valuesLists": []any{m{"List": m{"items": []any{sval("a"), sval("pro")}}}}}},
		"onConflictClause": m{"action": "ONCONFLICT_UPDATE",
			"infer":      m{"indexElems": []any{m{"IndexElem": m{"name": "email"}}}},
			"targetList": []any{m{"ResTarget": m{"name": "tier", "val": col("excluded", "tier")}}}},
		"returningList": []any{target(col("id"), "")},
	}})
	want := `stmt := q.InsertInto(Users). Row(Users.Email.To("a"), Users.Tier.To("pro")). OnConflict(Users.Email). DoUpdate(Users.Tier.ToX(Users.Tier.Excluded())). Returning(Users.ID)`
	if norm(ins.Code) != want {
		t.Fatalf("insert:\n%s\nwant\n%s", ins.Code, want)
	}

	// An unqualified name in DO UPDATE SET is the target row, not EXCLUDED
	// (PostgreSQL resolves it that way; only excluded.col is the proposed row).
	insUnqual := must(t, m{"InsertStmt": m{
		"relation":   flat(rv("users", "")),
		"cols":       []any{m{"ResTarget": m{"name": "email"}}},
		"selectStmt": m{"SelectStmt": m{"valuesLists": []any{m{"List": m{"items": []any{sval("a")}}}}}},
		"onConflictClause": m{"action": "ONCONFLICT_UPDATE",
			"infer":      m{"indexElems": []any{m{"IndexElem": m{"name": "email"}}}},
			"targetList": []any{m{"ResTarget": m{"name": "tier", "val": col("tier")}}}},
	}})
	if w := `DoUpdate(Users.Tier.ToX(Users.Tier))`; !strings.Contains(norm(insUnqual.Code), w) {
		t.Fatalf("unqualified DO UPDATE:\n%s\nlacks %s", insUnqual.Code, w)
	}

	upd := must(t, m{"UpdateStmt": m{"relation": flat(rv("users", "")),
		"targetList":  []any{m{"ResTarget": m{"name": "balance", "val": op("+", col("balance"), ival(5))}}},
		"whereClause": op("=", col("id"), ival(7))}})
	if w := `stmt := q.Update(Users). Set(Users.Balance.ToX(Users.Balance.Add(5))). Where(Users.ID.Eq(7))`; norm(upd.Code) != w {
		t.Fatalf("update:\n%s", upd.Code)
	}

	del := must(t, m{"DeleteStmt": m{"relation": flat(rv("orders", ""))}})
	if norm(del.Code) != `stmt := q.DeleteFrom(Orders). All()` || len(del.Warnings) != 1 {
		t.Fatalf("delete:\n%s\n%v", del.Code, del.Warnings)
	}

	nul := must(t, m{"UpdateStmt": m{"relation": flat(rv("users", "")),
		"targetList":  []any{m{"ResTarget": m{"name": "nickname", "val": m{"A_Const": m{"isnull": true}}}}},
		"whereClause": op("=", col("id"), ival(1))}})
	if !strings.Contains(nul.Code, "Users.Nickname.To(qt.None[string]())") {
		t.Fatalf("null assign:\n%s", nul.Code)
	}
}

func TestExistsAndStar(t *testing.T) {
	// SELECT * FROM users u WHERE EXISTS (SELECT o.id FROM orders o WHERE o.user_id = u.id)
	sub := m{"SelectStmt": m{"targetList": []any{target(col("o", "id"), "")},
		"fromClause": []any{rv("orders", "o")}, "whereClause": op("=", col("o", "user_id"), col("u", "id"))}}
	r := must(t, m{"SelectStmt": m{"targetList": []any{target(col("*"), "")}, "fromClause": []any{rv("users", "u")},
		"whereClause": m{"SubLink": m{"subLinkType": "EXISTS_SUBLINK", "subselect": sub}}}})
	n := norm(r.Code)
	for _, w := range []string{"q.Select(u.ID, u.Email, u.Nickname, u.Tier, u.Balance, u.CreatedAt)", "Where(q.Exists(q.Select(o.ID). From(o). Where(o.UserID.EqX(u.ID))))"} {
		if !strings.Contains(n, w) {
			t.Errorf("lacks %q in:\n%s", w, r.Code)
		}
	}
}

func TestUnsupportedIsReported(t *testing.T) {
	cases := []struct {
		name string
		stmt m
		sub  string
	}{
		{"unknown table", m{"SelectStmt": m{"targetList": []any{target(col("id"), "")}, "fromClause": []any{rv("nope", "")}}}, "relation public.nope"},
		{"unknown column", m{"SelectStmt": m{"targetList": []any{target(col("zzz"), "")}, "fromClause": []any{rv("users", "")}}}, "unknown column zzz"},
		{"ambiguous", m{"SelectStmt": m{"targetList": []any{target(col("id"), "")},
			"fromClause": []any{m{"JoinExpr": m{"jointype": "JOIN_INNER", "larg": rv("users", ""), "rarg": rv("orders", ""),
				"quals": op("=", col("users", "id"), col("orders", "user_id"))}}}}}, "ambiguous column id"},
		{"null compare", m{"SelectStmt": m{"targetList": []any{target(col("id"), "")}, "fromClause": []any{rv("users", "")},
			"whereClause": op("=", col("nickname"), m{"A_Const": m{"isnull": true}})}}, "comparison with NULL"},
		{"time literal", m{"SelectStmt": m{"targetList": []any{target(col("id"), "")}, "fromClause": []any{rv("users", "")},
			"whereClause": op(">", col("created_at"), sval("2024-01-01"))}}, "string literal for a time.Time"},
		{"union", m{"SelectStmt": m{"op": "SETOP_UNION"}}, "set operation"},
		{"unknown func", m{"SelectStmt": m{"targetList": []any{target(fn("md5", col("email")), "")},
			"fromClause": []any{rv("users", "")}}}, "pgcat"},
		{"param", m{"SelectStmt": m{"targetList": []any{target(col("id"), "")}, "fromClause": []any{rv("users", "")},
			"whereClause": op("=", col("id"), m{"ParamRef": m{"number": 1}})}}, "NewParam"},
	}
	for _, c := range cases {
		_, err := conv1(t, c.stmt)
		var u *Unsupported
		if !errors.As(err, &u) || !strings.Contains(err.Error(), c.sub) {
			t.Errorf("%s: got %v, want an Unsupported containing %q", c.name, err, c.sub)
		}
	}
}

func TestPositionInError(t *testing.T) {
	sql := "SELECT id\nFROM users\nWHERE zzz = 1"
	stmt := m{"SelectStmt": m{"targetList": []any{target(col("id"), "")}, "fromClause": []any{rv("users", "")},
		"whereClause": op("=", m{"ColumnRef": m{"fields": []any{s("zzz")}, "location": 27}}, ival(1))}}
	_, err := Convert(tree(stmt), schema(), Options{SQL: sql})
	if err == nil || !strings.HasPrefix(err.Error(), "3:7:") {
		t.Fatalf("want a 3:7 position, got %v", err)
	}
}

func TestPkgQualifier(t *testing.T) {
	r, err := Convert(tree(m{"DeleteStmt": m{"relation": flat(rv("orders", "o")), "whereClause": op("=", col("o", "id"), ival(1))}}),
		schema(), Options{Pkg: "db", Q: "qlx"})
	if err != nil {
		t.Fatal(err)
	}
	if norm(r.Code) != `o := db.Orders.As("o") stmt := qlx.DeleteFrom(o). Where(o.ID.Eq(1))` {
		t.Fatal(r.Code)
	}
}

// A wrapped relation is still accepted (older libpg_query shapes, hand-built
// trees), and a flat struct is never mistaken for a node wrapper.
func TestRelationShapes(t *testing.T) {
	for name, rel := range map[string]any{"flat": flat(rv("orders", "")), "wrapped": rv("orders", "")} {
		r, err := conv1(t, m{"DeleteStmt": m{"relation": rel, "whereClause": op("=", col("id"), ival(1))}})
		if err != nil || norm(r.Code) != `stmt := q.DeleteFrom(Orders). Where(Orders.ID.Eq(1))` {
			t.Errorf("%s: %v\n%v", name, err, r)
		}
	}
	for _, v := range []any{
		m{"relname": "x"},                  // flat fields
		m{"aliasname": "u"},                // flat, single lower-case key
		m{"RangeVar": m{}, "relname": "x"}, // two keys: not a wrapper
		nil,
	} {
		if k, f := kindOf(v); k != "" || f != nil {
			t.Errorf("kindOf(%v) = %q, want not a wrapper", v, k)
		}
	}
	if k, _ := kindOf(m{"A_Star": m{}}); k != "A_Star" {
		t.Error("an empty node body is still a wrapper")
	}
}

// EXISTS (SELECT 1 ...) is the usual spelling: the literal select item is
// replaced by a column, since the list does not affect the result.
func TestExistsWithLiteralSelectList(t *testing.T) {
	sub := m{"SelectStmt": m{"targetList": []any{target(ival(1), "")},
		"fromClause": []any{rv("orders", "o")}, "whereClause": op("=", col("o", "user_id"), col("u", "id"))}}
	r := must(t, m{"SelectStmt": m{"targetList": []any{target(col("u", "id"), "")}, "fromClause": []any{rv("users", "u")},
		"whereClause": m{"SubLink": m{"subLinkType": "EXISTS_SUBLINK", "subselect": sub}}}})
	want := `u := Users.As("u") o := Orders.As("o") stmt := q.Select(u.ID). From(u). Where(q.Exists(q.Select(o.ID). From(o). Where(o.UserID.EqX(u.ID))))`
	if norm(r.Code) != want {
		t.Fatalf("got\n%s", r.Code)
	}
	// Outside EXISTS a literal select item is still refused.
	_, err := conv1(t, m{"SelectStmt": m{"targetList": []any{target(ival(1), "")}, "fromClause": []any{rv("users", "")}}})
	if err == nil {
		t.Fatal("literal select item outside EXISTS must be refused")
	}
}

// pg_query gives -1 as the location of nodes it invents, and offsets past the
// end for nodes it rewrites. Neither may panic: the regression-suite ledger
// hit this on real input.
func TestLineColClampsOutOfRangeOffsets(t *testing.T) {
	cases := []struct {
		off       int
		line, col int
	}{
		{-1, 1, 1},
		{-1000, 1, 1},
		{0, 1, 1},
		{3, 1, 4},
		{1000, 1, 5},
	}
	for _, c := range cases {
		line, col := lineCol("abcd", c.off)
		if line != c.line || col != c.col {
			t.Errorf("lineCol(%d) = (%d,%d), want (%d,%d)", c.off, line, col, c.line, c.col)
		}
	}
	if line, col := lineCol("a\nbc", 3); line != 2 || col != 2 {
		t.Errorf("lineCol across a newline = (%d,%d), want (2,2)", line, col)
	}
}

func TestUpdateFromAndDistinctOnLiteral(t *testing.T) {
	// UPDATE users SET email = orders.status FROM orders WHERE users.id = orders.user_id
	r := must(t, m{"UpdateStmt": m{
		"relation":    flat(rv("users", "")),
		"targetList":  []any{m{"ResTarget": m{"name": "email", "val": col("orders", "status")}}},
		"fromClause":  []any{rv("orders", "")},
		"whereClause": op("=", col("users", "id"), col("orders", "user_id")),
	}})
	want := `stmt := q.Update(Users). Set(Users.Email.ToX(Orders.Status)). From(Orders). Where(Users.ID.EqX(Orders.UserID))`
	if norm(r.Code) != want {
		t.Fatalf("UPDATE FROM:\n got  %s\n want %s", norm(r.Code), want)
	}

	// SELECT DISTINCT ON (1) id FROM users -> unsupported rather than DistinctOn()
	_, err := conv1(t, m{"SelectStmt": m{
		"distinctClause": []any{ival(1)},
		"targetList":     []any{target(col("id"), "")},
		"fromClause":     []any{rv("users", "")},
	}})
	var u *Unsupported
	if !errors.As(err, &u) {
		t.Fatalf("DISTINCT ON literal: got %v, want Unsupported", err)
	}
}

func TestHardeningEmit(t *testing.T) {
	// 1. Multi-statement Convert shares variable names across statements so aliases don't collide.
	stmtA := m{"SelectStmt": m{
		"targetList": []any{target(col("u", "id"), "")},
		"fromClause": []any{rv("users", "u")},
	}}
	stmtB := m{"SelectStmt": m{
		"targetList": []any{target(col("u", "email"), "")},
		"fromClause": []any{rv("users", "u")},
	}}
	js, _ := json.Marshal(m{"stmts": []any{m{"stmt": stmtA}, m{"stmt": stmtB}}})
	res, err := Convert(string(js), schema(), Options{Q: "q"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Code, "u := Users.As") || !strings.Contains(res.Code, "u_ := Users.As") {
		t.Fatalf("expected distinct alias vars across statements:\n%s", res.Code)
	}

	// 2. Date/Time column comparison >= uses GteX, and qt.Timestamptz uses NowTZ().
	schTZ := schema()
	schTZ[0].Columns[5].GoType = "qt.Timestamptz"
	jsTZ := tree(m{"SelectStmt": m{
		"targetList":  []any{target(col("id"), "")},
		"fromClause":  []any{rv("users", "")},
		"whereClause": op(">=", col("created_at"), fn("now")),
	}})
	resTZ, err := Convert(jsTZ, schTZ, Options{Q: "q"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resTZ.Code, "Users.CreatedAt.GteX(q.NowTZ())") {
		t.Fatalf("expected GteX(q.NowTZ()):\n%s", resTZ.Code)
	}
}

func TestMinMaxOnNullableColumn(t *testing.T) {
	// nickname is qt.Null[string]: q.Max(nickname) would infer
	// AggExpr[qt.Null[qt.Null[string]]], so a nullable operand goes
	// through q.MaxN/q.MinN, which keep qt.Null[T].
	sch := schema()
	sch[0].Columns = append(sch[0].Columns,
		codegen.ColumnName{SQL: "updated_at", Field: "UpdatedAt", Family: "time", GoType: "qt.Null[time.Time]", Nullable: true},
		codegen.ColumnName{SQL: "mood", Field: "Mood", Family: "col", GoType: "qt.Null[Tier]", Nullable: true},
	)
	r, err := Convert(tree(m{"SelectStmt": m{
		"targetList": []any{target(fn("max", col("nickname")), ""), target(fn("min", col("nickname")), ""), target(fn("max", col("balance")), ""),
			target(fn("max", col("updated_at")), ""), target(fn("min", col("mood")), "")},
		"fromClause": []any{rv("users", "")},
	}}), sch, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`q.MaxN(Users.Nickname)`,
		`q.MinN(Users.Nickname)`,
		`q.Max(Users.Balance)`,
		`q.MaxN(Users.UpdatedAt)`,
		`q.MinN(Users.Mood)`,
	} {
		if !strings.Contains(norm(r.Code), want) {
			t.Errorf("lacks %q in:\n%s", want, r.Code)
		}
	}
	if strings.Contains(r.Code, "AggCall") {
		t.Errorf("nullable min/max must not emit AggCall:\n%s", r.Code)
	}
	if len(r.Imports) != 1 || r.Imports[0] != "github.com/noobmaisfier/qlx" {
		t.Errorf("MinN/MaxN need no imports beyond q, got %v", r.Imports)
	}
	// DISTINCT is still refused for a nullable operand.
	_, err = Convert(tree(m{"SelectStmt": m{
		"targetList": []any{target(m{"FuncCall": m{"funcname": []any{s("max")}, "args": []any{col("nickname")}, "agg_distinct": true}}, "")},
		"fromClause": []any{rv("users", "")},
	}}), sch, Options{})
	var u *Unsupported
	if !errors.As(err, &u) || !strings.Contains(err.Error(), "DISTINCT") {
		t.Fatalf("max(DISTINCT nickname): got %v, want a DISTINCT Unsupported", err)
	}
}

func TestIntegralFvalLiterals(t *testing.T) {
	// pg_query spells integers beyond int32 as an fval; they are not
	// fractional and must be accepted for integer columns.
	for _, lit := range []string{"2147483647", "2147483648", "9007199254740993", "9223372036854775807"} {
		r := must(t, m{"SelectStmt": m{
			"targetList":  []any{target(col("id"), "")},
			"fromClause":  []any{rv("users", "")},
			"whereClause": op("=", col("id"), fval(lit)),
		}})
		if !strings.Contains(r.Code, "Users.ID.Eq("+lit+")") {
			t.Errorf("%s: got\n%s", lit, r.Code)
		}
	}
	// Leading zeros are decimal on the PostgreSQL side, not Go octal:
	// the emitted text must be canonicalised ("010" would mean 8 in Go).
	for token, want := range map[string]string{
		"02147483648": "2147483648", "010": "10", "0007": "7", "-010": "-10",
	} {
		r := must(t, m{"SelectStmt": m{
			"targetList":  []any{target(col("id"), "")},
			"fromClause":  []any{rv("users", "")},
			"whereClause": op("=", col("id"), fval(token)),
		}})
		if !strings.Contains(r.Code, "Users.ID.Eq("+want+")") {
			t.Errorf("%s: got\n%s, want Eq(%s)", token, r.Code, want)
		}
	}
	// The legacy {"val":{"Float":...}} shape canonicalises the same way.
	r := must(t, m{"SelectStmt": m{
		"targetList":  []any{target(col("id"), "")},
		"fromClause":  []any{rv("users", "")},
		"whereClause": op("=", col("id"), m{"A_Const": m{"val": m{"Float": m{"fval": "010"}}}}),
	}})
	if !strings.Contains(r.Code, "Users.ID.Eq(10)") {
		t.Errorf("legacy Float 010: got\n%s, want Eq(10)", r.Code)
	}
	// LIMIT goes through intLit, which consumes the same litv text.
	r = must(t, m{"SelectStmt": m{
		"targetList": []any{target(col("id"), "")},
		"fromClause": []any{rv("users", "")},
		"limitCount": fval("010"),
	}})
	if !strings.Contains(r.Code, "Limit(10)") || strings.Contains(r.Code, "Limit(010)") {
		t.Errorf("LIMIT 010: got\n%s, want Limit(10)", r.Code)
	}
	// A genuinely fractional literal into an integer column still fails.
	_, err := conv1(t, m{"SelectStmt": m{
		"targetList":  []any{target(col("id"), "")},
		"fromClause":  []any{rv("users", "")},
		"whereClause": op("=", col("id"), fval("1.5")),
	}})
	var u *Unsupported
	if !errors.As(err, &u) || !strings.Contains(err.Error(), "fractional") {
		t.Fatalf("1.5 into int64: got %v, want a fractional-literal Unsupported", err)
	}
}

func TestVarNameUnicodeDigit(t *testing.T) {
	for alias, want := range map[string]string{
		"٠x": "t٠x", "١": "t١", "२foo": "t२foo", "1abc": "t1abc", "abc": "abc", "_x": "_x",
	} {
		c := &conv{used: map[string]bool{"q": true}}
		if got := c.varName(alias); got != want {
			t.Errorf("varName(%q) = %q, want %q", alias, got, want)
		}
	}
}

func TestSchemaQualifiedColumns(t *testing.T) {
	sch := []codegen.TableName{
		{Schema: "public", SQL: "users", Symbol: "Users", Columns: []codegen.ColumnName{
			{SQL: "id", Field: "ID", Family: "num", GoType: "int64"}}},
		{Schema: "other", SQL: "users", Symbol: "OtherUsers", Columns: []codegen.ColumnName{
			{SQL: "id", Field: "ID", Family: "num", GoType: "int64"}}},
	}
	r, err := Convert(tree(m{"SelectStmt": m{
		"targetList": []any{target(col("public", "users", "id"), ""), target(col("other", "users", "id"), "")},
		"fromClause": []any{rvS("public", "users", ""), rvS("other", "users", "")},
	}}), sch, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(norm(r.Code), "q.Select(Users.ID, OtherUsers.ID)") {
		t.Fatalf("got:\n%s", r.Code)
	}
	// Unqualified, the same reference is still ambiguous.
	_, err = Convert(tree(m{"SelectStmt": m{
		"targetList": []any{target(col("id"), "")},
		"fromClause": []any{rvS("public", "users", ""), rvS("other", "users", "")},
	}}), sch, Options{})
	var u *Unsupported
	if !errors.As(err, &u) || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("unqualified id: got %v, want an ambiguous Unsupported", err)
	}
	// Schema-qualified star: public.users.* expands only that schema's
	// users, other.users.* only the other's.
	rStar, err := Convert(tree(m{"SelectStmt": m{
		"targetList": []any{target(col("public", "users", "*"), ""), target(col("other", "users", "*"), "")},
		"fromClause": []any{rvS("public", "users", ""), rvS("other", "users", "")},
	}}), sch, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(norm(rStar.Code), "q.Select(Users.ID, OtherUsers.ID)") {
		t.Fatalf("schema-qualified star:\n%s", rStar.Code)
	}
	// And on its own, public.users.* does not pull in the other schema's.
	rStar, err = Convert(tree(m{"SelectStmt": m{
		"targetList": []any{target(col("public", "users", "*"), "")},
		"fromClause": []any{rvS("public", "users", ""), rvS("other", "users", "")},
	}}), sch, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if n := norm(rStar.Code); !strings.Contains(n, "q.Select(Users.ID)") || strings.Contains(n, "OtherUsers.ID") {
		t.Fatalf("public.users.* alone:\n%s", rStar.Code)
	}
}

// ONLY is part of the table reference: it must be emitted, never dropped.
// libpg_query's JSON omits "inh" for ONLY (protobuf omits false), so both the
// absent and the explicit-false shapes mean ONLY.
func TestOnlyIsEmitted(t *testing.T) {
	for name, mutate := range map[string]func(m){"absent": func(r m) { delete(r, "inh") }, "false": func(r m) { r["inh"] = false }} {
		rng := rv("users", "")["RangeVar"].(m)
		mutate(rng)
		r, err := conv1(t, m{"SelectStmt": m{"targetList": []any{target(col("id"), "")}, "fromClause": []any{m{"RangeVar": rng}}}})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(norm(r.Code), "From(Users.Only())") {
			t.Errorf("%s:\n%s\nlacks From(Users.Only())", name, r.Code)
		}
	}
	// UPDATE/DELETE targets go through the same binding.
	rng := rv("users", "")["RangeVar"].(m)
	delete(rng, "inh")
	r := must(t, m{"UpdateStmt": m{"relation": rng, "targetList": []any{m{"ResTarget": m{"name": "tier", "val": sval("x")}}}}})
	if !strings.Contains(norm(r.Code), "Update(Users.Only())") {
		t.Errorf("update target:\n%s\nlacks Update(Users.Only())", r.Code)
	}
	// An alias keeps ONLY on the table: From(u.Only()), columns still u.X.
	rngA := rv("users", "u")["RangeVar"].(m)
	delete(rngA, "inh")
	r = must(t, m{"SelectStmt": m{"targetList": []any{target(col("id"), "")}, "fromClause": []any{m{"RangeVar": rngA}}}})
	if !strings.Contains(norm(r.Code), "From(u.Only())") {
		t.Errorf("aliased ONLY:\n%s\nlacks From(u.Only())", r.Code)
	}
	// INSERT has no ONLY in PostgreSQL's grammar.
	_, err := conv1(t, m{"InsertStmt": m{"relation": rng,
		"cols":       []any{m{"ResTarget": m{"name": "email"}}},
		"selectStmt": m{"SelectStmt": m{"valuesLists": []any{m{"List": m{"items": []any{sval("a")}}}}}}}})
	var u *Unsupported
	if !errors.As(err, &u) || !strings.Contains(err.Error(), "ONLY") {
		t.Errorf("insert target: got %v, want an ONLY Unsupported", err)
	}
}

// Subscripted assignment (SET arr[1] = x, SET arr[1] = NULL, SET arr[1:2] = xs)
// keeps its target instead of degrading into a whole-column assignment.
func TestSubscriptedAssignment(t *testing.T) {
	sch := schema()
	sch[0].Columns = append(sch[0].Columns,
		codegen.ColumnName{SQL: "tags", Field: "Tags", Family: "array", GoType: "[]string", Nullable: true},
		codegen.ColumnName{SQL: "payload", Field: "Payload", Family: "col", GoType: "[]byte", Nullable: true})
	setCol := func(name string, ind []any, v any) m {
		return m{"UpdateStmt": m{"relation": flat(rv("users", "")),
			"targetList":  []any{m{"ResTarget": m{"name": name, "indirection": ind, "val": v}}},
			"whereClause": op("=", col("id"), ival(1))}}
	}
	set := func(ind []any, v any) m { return setCol("tags", ind, v) }
	conv := func(stmt m) (*Result, error) { return Convert(tree(stmt), sch, Options{}) }
	idx := func(i int) m { return m{"A_Indices": m{"lidx": m{"A_Const": m{"ival": m{"ival": i}}}}} }
	slice := m{"A_Indices": m{"is_slice": true,
		"lidx": m{"A_Const": m{"ival": m{"ival": 1}}},
		"uidx": m{"A_Const": m{"ival": m{"ival": 2}}}}}

	for _, tc := range []struct {
		name string
		ind  []any
		v    any
		want string
	}{
		{"element value", []any{idx(2)}, sval("x"), `Users.Tags.At(2).To("x")`},
		{"negative index", []any{idx(-1)}, sval("x"), `Users.Tags.At(-1).To("x")`},
		{"element null", []any{idx(1)}, m{"A_Const": m{"isnull": true}}, `Users.Tags.At(1).ToNull()`},
		{"element from a column", []any{idx(1)}, col("email"), `Users.Tags.At(1).ToX(Users.Email)`},
		{"slice from a column", []any{slice}, col("tags"), `Users.Tags.Slice(1, 2).ToX(Users.Tags)`},
	} {
		r, err := conv(set(tc.ind, tc.v))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !strings.Contains(norm(r.Code), tc.want) {
			t.Errorf("%s:\n%s\nlacks %s", tc.name, r.Code, tc.want)
		}
	}

	// What the API cannot express stays refused: a non-literal subscript,
	// a composite field target, a slice set to NULL (a server no-op), and a
	// subscript on a non-array column (bytea is []byte but not an array).
	if _, err := conv(set([]any{m{"A_Indices": m{"lidx": col("id")}}}, sval("x"))); err == nil {
		t.Error("a non-literal subscript was converted")
	}
	if _, err := conv(set([]any{m{"String": m{"sval": "x"}}}, sval("x"))); err == nil {
		t.Error("a composite field target was converted")
	}
	if _, err := conv(set([]any{slice}, m{"A_Const": m{"isnull": true}})); err == nil {
		t.Error("a slice set to NULL was converted")
	}
	if _, err := conv(setCol("payload", []any{idx(1)}, ival(65))); err == nil {
		t.Error("a subscript on bytea was converted")
	}
}

// FOR UPDATE OF public.users must lock public.users, not the first
// same-named table in scope.
func TestLockingOfIsSchemaQualified(t *testing.T) {
	sch := []codegen.TableName{
		{Schema: "public", SQL: "users", Symbol: "Users", Columns: []codegen.ColumnName{
			{SQL: "id", Field: "ID", Family: "num", GoType: "int64"}}},
		{Schema: "other", SQL: "users", Symbol: "OtherUsers", Columns: []codegen.ColumnName{
			{SQL: "id", Field: "ID", Family: "num", GoType: "int64"}}},
	}
	lock := m{"LockingClause": m{"strength": "LCS_FORUPDATE",
		"lockedRels": []any{rvS("other", "users", "")}}}
	r, err := Convert(tree(m{"SelectStmt": m{
		"targetList":    []any{target(col("public", "users", "id"), "")},
		"fromClause":    []any{rvS("public", "users", ""), rvS("other", "users", "")},
		"lockingClause": []any{lock},
	}}), sch, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(norm(r.Code), "Of(OtherUsers)") || strings.Contains(norm(r.Code), "Of(Users)") {
		t.Fatalf("schema-qualified lock picked the wrong table:\n%s", r.Code)
	}
}

// Type-mismatched operands must be refused instead of emitting calls
// whose Go types do not line up (ConcatX/AddX/ToX are exact-typed).
func TestTypeMismatchesAreRefused(t *testing.T) {
	sch := schema()
	sch[0].Columns = append(sch[0].Columns,
		codegen.ColumnName{SQL: "small", Field: "Small", Family: "num", GoType: "int32", Nullable: false})
	cases := []struct {
		name string
		stmt m
	}{
		{"concat nullable", m{"SelectStmt": m{"targetList": []any{target(op("||", col("email"), col("nickname")), "")},
			"fromClause": []any{rv("users", "")}}}},
		{"arith widths", m{"SelectStmt": m{"targetList": []any{target(op("+", col("id"), col("small")), "")},
			"fromClause": []any{rv("users", "")}}}},
		{"assign int to text", m{"UpdateStmt": m{"relation": flat(rv("users", "")),
			"targetList":  []any{m{"ResTarget": m{"name": "email", "val": col("id")}}},
			"whereClause": op("=", col("id"), ival(1))}}},
		{"assign narrow to wide", m{"UpdateStmt": m{"relation": flat(rv("users", "")),
			"targetList":  []any{m{"ResTarget": m{"name": "balance", "val": col("small")}}},
			"whereClause": op("=", col("id"), ival(1))}}},
	}
	for _, tc := range cases {
		_, err := Convert(tree(tc.stmt), sch, Options{})
		var u *Unsupported
		if !errors.As(err, &u) {
			t.Errorf("%s: got %v, want an Unsupported", tc.name, err)
		}
	}
}

func TestNullAssignmentForNilableColumns(t *testing.T) {
	sch := schema()
	sch[0].Columns = append(sch[0].Columns,
		codegen.ColumnName{SQL: "blob", Field: "Blob", Family: "col", GoType: "[]byte", Nullable: true},
		codegen.ColumnName{SQL: "tags", Field: "Tags", Family: "array", GoType: "[]string", Nullable: true},
		codegen.ColumnName{SQL: "attrs", Field: "Attrs", Family: "json", GoType: "map[string]string", Nullable: true},
		codegen.ColumnName{SQL: "labels", Field: "Labels", Family: "array", GoType: "model.Tags", Nullable: true},
		codegen.ColumnName{SQL: "req", Field: "Req", Family: "col", GoType: "[]byte", Nullable: false},
	)
	isnull := m{"A_Const": m{"isnull": true}}
	for _, tc := range []struct{ colField, want string }{
		{"blob", "Users.Blob.ToNull()"},
		{"tags", "Users.Tags.ToNull()"},
		{"attrs", "Users.Attrs.ToNull()"},
		{"labels", "Users.Labels.ToNull()"},
	} {
		r, err := Convert(tree(m{"UpdateStmt": m{
			"relation":    flat(rv("users", "")),
			"targetList":  []any{m{"ResTarget": m{"name": tc.colField, "val": isnull}}},
			"whereClause": op("=", col("id"), ival(1)),
		}}), sch, Options{})
		if err != nil {
			t.Fatalf("%s=NULL: %v", tc.colField, err)
		}
		if !strings.Contains(r.Code, tc.want) {
			t.Errorf("%s=NULL: got\n%s, want %s", tc.colField, r.Code, tc.want)
		}
	}
	// NOT NULL is still refused.
	_, err := Convert(tree(m{"UpdateStmt": m{
		"relation":    flat(rv("users", "")),
		"targetList":  []any{m{"ResTarget": m{"name": "req", "val": isnull}}},
		"whereClause": op("=", col("id"), ival(1)),
	}}), sch, Options{})
	var u *Unsupported
	if !errors.As(err, &u) || !strings.Contains(err.Error(), "NOT NULL") {
		t.Fatalf("req=NULL: got %v, want a NOT NULL Unsupported", err)
	}
}
