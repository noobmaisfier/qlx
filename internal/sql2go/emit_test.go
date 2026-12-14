package sql2go

import (
	"encoding/json"
	"errors"
	"slices"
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
func not(a any) m    { return m{"BoolExpr": m{"boolop": "NOT_EXPR", "args": []any{a}}} }
func countStar() m {
	return m{"FuncCall": m{"funcname": []any{s("count")}, "agg_star": true}}
}
func coalesce2(a, b any) m { return m{"CoalesceExpr": m{"args": []any{a, b}}} }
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

	rUsing := must(t, m{"SelectStmt": m{
		"targetList": []any{target(col("u", "id"), ""), target(col("o", "total"), "")},
		"fromClause": []any{m{"JoinExpr": m{
			"jointype": "JOIN_LEFT", "larg": rv("users", "u"), "rarg": rv("orders", "o"),
			"usingClause": []any{s("id")},
		}}},
	}})
	wantUsing := `u := Users.As("u") o := Orders.As("o") stmt := q.Select(u.ID, o.Total). From(u). LeftJoin(o).Using("id")`
	if norm(rUsing.Code) != wantUsing {
		t.Fatalf("USING:\ngot:\n%s\nwant:\n%s", rUsing.Code, wantUsing)
	}

	sch2 := []codegen.TableName{
		{Schema: "public", SQL: "users", Symbol: "Users", Columns: []codegen.ColumnName{
			{SQL: "id", Field: "ID", Family: "num", GoType: "int64"},
			{SQL: "tenant_id", Field: "TenantID", Family: "num", GoType: "int64"}}},
		{Schema: "public", SQL: "orders", Symbol: "Orders", Columns: []codegen.ColumnName{
			{SQL: "id", Field: "ID", Family: "num", GoType: "int64"},
			{SQL: "tenant_id", Field: "TenantID", Family: "num", GoType: "int64"},
			{SQL: "total", Field: "Total", Family: "num", GoType: "int64"}}},
	}
	rUsing2, err := Convert(tree(m{"SelectStmt": m{
		"targetList": []any{target(col("*"), "")},
		"fromClause": []any{m{"JoinExpr": m{
			"jointype": "JOIN_LEFT", "larg": rv("users", "u"), "rarg": rv("orders", "o"),
			"usingClause": []any{s("id"), s("tenant_id")},
		}}},
	}}), sch2, Options{})
	if err != nil {
		t.Fatal(err)
	}
	wantUsing2 := `u := Users.As("u") o := Orders.As("o") stmt := q.Select(u.ID, u.TenantID, o.Total). From(u). LeftJoin(o).Using("id", "tenant_id")`
	if norm(rUsing2.Code) != wantUsing2 {
		t.Fatalf("multi-col USING:\ngot:\n%s\nwant:\n%s", rUsing2.Code, wantUsing2)
	}

	rNat := must(t, m{"SelectStmt": m{
		"targetList": []any{target(col("u", "id"), ""), target(col("o", "total"), "")},
		"fromClause": []any{m{"JoinExpr": m{
			"jointype": "JOIN_RIGHT", "isNatural": true, "larg": rv("users", "u"), "rarg": rv("orders", "o"),
		}}},
	}})
	wantNat := `u := Users.As("u") o := Orders.As("o") stmt := q.Select(u.ID, o.Total). From(u). NaturalRightJoin(o)`
	if norm(rNat.Code) != wantNat {
		t.Fatalf("NATURAL:\ngot:\n%s\nwant:\n%s", rNat.Code, wantNat)
	}

	// SELECT * and unqualified references to merged USING/NATURAL columns.
	rStarRight := must(t, m{"SelectStmt": m{
		"targetList": []any{target(col("*"), "")},
		"fromClause": []any{m{"JoinExpr": m{
			"jointype": "JOIN_RIGHT", "larg": rv("users", "u"), "rarg": rv("orders", "o"),
			"usingClause": []any{s("id")},
		}}},
	}})
	wantStarRight := `u := Users.As("u") o := Orders.As("o") stmt := q.Select(o.ID, u.Email, u.Nickname, u.Tier, u.Balance, u.CreatedAt, o.UserID, o.Total, o.Status). From(u). RightJoin(o).Using("id")`
	if norm(rStarRight.Code) != wantStarRight {
		t.Fatalf("RIGHT JOIN USING star:\ngot:\n%s\nwant:\n%s", rStarRight.Code, wantStarRight)
	}

	rUnqualNat := must(t, m{"SelectStmt": m{
		"targetList": []any{target(col("id"), ""), target(col("total"), "")},
		"fromClause": []any{m{"JoinExpr": m{
			"jointype": "JOIN_LEFT", "isNatural": true, "larg": rv("users", "u"), "rarg": rv("orders", "o"),
		}}},
		"whereClause": op("=", col("id"), ival(5)),
		"sortClause":  []any{m{"SortBy": m{"node": col("id")}}},
	}})
	wantUnqualNat := `u := Users.As("u") o := Orders.As("o") stmt := q.Select(u.ID, o.Total). From(u). NaturalLeftJoin(o). Where(u.ID.Eq(5)). OrderBy(u.ID.Asc())`
	if norm(rUnqualNat.Code) != wantUnqualNat {
		t.Fatalf("NATURAL LEFT unqualified:\ngot:\n%s\nwant:\n%s", rUnqualNat.Code, wantUnqualNat)
	}

	// Qualified u.* on NATURAL RIGHT still expands all of u's columns.
	rQualStar := must(t, m{"SelectStmt": m{
		"targetList": []any{target(col("u", "*"), "")},
		"fromClause": []any{m{"JoinExpr": m{
			"jointype": "JOIN_RIGHT", "isNatural": true, "larg": rv("users", "u"), "rarg": rv("orders", "o"),
		}}},
	}})
	wantQualStar := `u := Users.As("u") o := Orders.As("o") stmt := q.Select(u.ID, u.Email, u.Nickname, u.Tier, u.Balance, u.CreatedAt). From(u). NaturalRightJoin(o)`
	if norm(rQualStar.Code) != wantQualStar {
		t.Fatalf("u.* on NATURAL RIGHT:\ngot:\n%s\nwant:\n%s", rQualStar.Code, wantQualStar)
	}

	// FULL JOIN USING/NATURAL cannot emit uncoalesced merged columns via * or unqualified name.
	if _, err := conv1(t, m{"SelectStmt": m{
		"targetList": []any{target(col("*"), "")},
		"fromClause": []any{m{"JoinExpr": m{
			"jointype": "JOIN_FULL", "isNatural": true, "larg": rv("users", "u"), "rarg": rv("orders", "o"),
		}}},
	}}); err == nil || strings.Contains(err.Error(), "PostgreSQL rejects it too") {
		t.Fatalf("FULL NATURAL *: got err=%v, want unsupported without false PG claim", err)
	}
	if _, err := conv1(t, m{"SelectStmt": m{
		"targetList": []any{target(col("id"), "")},
		"fromClause": []any{m{"JoinExpr": m{
			"jointype": "JOIN_FULL", "larg": rv("users", "u"), "rarg": rv("orders", "o"),
			"usingClause": []any{s("id")},
		}}},
	}}); err == nil || strings.Contains(err.Error(), "PostgreSQL rejects it too") {
		t.Fatalf("FULL USING unqualified id: got err=%v, want unsupported without false PG claim", err)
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

// A schema-qualified column that resolves in an outer scope is only emittable
// when no inner binding carries the same name: the Go value points at the
// outer table, but the SQL text (t.id) would resolve to the inner one.
func TestSchemaQualifiedColumnShadowedInSubquery(t *testing.T) {
	sch := []codegen.TableName{
		{Schema: "public", SQL: "t", Symbol: "T", Columns: []codegen.ColumnName{
			{SQL: "id", Field: "ID", Family: "num", GoType: "int64"}}},
		{Schema: "other", SQL: "t", Symbol: "OtherT", Columns: []codegen.ColumnName{
			{SQL: "id", Field: "ID", Family: "num", GoType: "int64"}}},
	}
	stmt := func(innerAlias string) m {
		return m{"SelectStmt": m{
			"targetList": []any{target(col("id"), "")},
			"fromClause": []any{rvS("public", "t", "")},
			"whereClause": m{"SubLink": m{"subLinkType": "EXISTS_SUBLINK", "subselect": m{"SelectStmt": m{
				"targetList":  []any{target(ival(1), "")},
				"fromClause":  []any{rvS("other", "t", innerAlias)},
				"whereClause": op("=", col("public", "t", "id"), ival(1)),
			}}}},
		}}
	}
	_, err := Convert(tree(stmt("")), sch, Options{})
	var u *Unsupported
	if !errors.As(err, &u) || !strings.Contains(err.Error(), "outer scope") {
		t.Fatalf("shadowed schema-qualified column: got %v, want an Unsupported", err)
	}
	// An alias on the inner table removes the shadow: the outer table is
	// then the only binding named t, so the emitted T.ID is unambiguous.
	r, err := Convert(tree(stmt("y")), sch, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(norm(r.Code), "T.ID.Eq(1)") {
		t.Fatalf("aliased inner table:\n%s\nlacks T.ID.Eq(1)", r.Code)
	}
}

// Under EXISTS a literal select item is replaced by a column, but the list is
// not irrelevant under DISTINCT: SELECT DISTINCT 1 yields one row while
// SELECT DISTINCT col yields one per value, and OFFSET can then flip EXISTS.
func TestExistsDistinctOffsetRefused(t *testing.T) {
	sub := func(extra m) m {
		f := m{"targetList": []any{target(ival(1), "")}, "fromClause": []any{rv("orders", "")}}
		for k, v := range extra {
			f[k] = v
		}
		return m{"SelectStmt": f}
	}
	exists := func(s m) m {
		return m{"SelectStmt": m{"targetList": []any{target(col("id"), "")}, "fromClause": []any{rv("users", "")},
			"whereClause": m{"SubLink": m{"subLinkType": "EXISTS_SUBLINK", "subselect": s}}}}
	}
	distinct := []any{m{}}
	_, err := conv1(t, exists(sub(m{"distinctClause": distinct, "limitCount": ival(1), "limitOffset": ival(1)})))
	var u *Unsupported
	if !errors.As(err, &u) || !strings.Contains(err.Error(), "DISTINCT with OFFSET") {
		t.Fatalf("EXISTS DISTINCT OFFSET: got %v, want an Unsupported", err)
	}
	// Each alone still leaves the select list irrelevant.
	for name, s := range map[string]m{
		"distinct without offset": sub(m{"distinctClause": distinct}),
		"offset without distinct": sub(m{"limitOffset": ival(1)}),
	} {
		if _, err := conv1(t, exists(s)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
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
	// libpg_query puts a single subscript in uidx (gram.y: '[' a_expr ']'
	// builds A_Indices{uidx}); lidx is only a slice's lower bound.
	idx := func(i int) m { return m{"A_Indices": m{"uidx": m{"A_Const": m{"ival": m{"ival": i}}}}} }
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

// upsertTree builds INSERT ... ON CONFLICT (email) DO UPDATE SET <setCol> =
// <setVal> [WHERE <where>] for the chaining tests below.
func upsertTree(setCol string, setVal, where any) m {
	oc := m{"action": "ONCONFLICT_UPDATE",
		"infer":      m{"indexElems": []any{m{"IndexElem": m{"name": "email"}}}},
		"targetList": []any{m{"ResTarget": m{"name": setCol, "val": setVal}}}}
	if where != nil {
		oc["whereClause"] = where
	}
	return m{"InsertStmt": m{
		"relation":         flat(rv("users", "")),
		"cols":             []any{m{"ResTarget": m{"name": "email"}}},
		"selectStmt":       m{"SelectStmt": m{"valuesLists": []any{m{"List": m{"items": []any{sval("a")}}}}}},
		"onConflictClause": oc,
	}}
}

// Family-method chaining on an AggExpr or a bare Expr (Excluded(),
// Coalesce(...)) emits calls that do not compile (AggExpr has no Add/
// Lower/GtX, Expr[T] has no Gt/Add/Lower/...), so it must be refused.
// The literal Eq..Lte comparisons on an aggregate are the exception:
// AggExpr provides them as AggPred, accepted at the top of HAVING only.
func TestBareAndAggChainingRefused(t *testing.T) {
	sel := func(extra m) m {
		base := m{"targetList": []any{target(col("id"), "")}, "fromClause": []any{rv("users", "")}}
		for k, v := range extra {
			base[k] = v
		}
		return m{"SelectStmt": base}
	}
	cases := []struct {
		name string
		stmt m
	}{
		{"count(*)+1 in select list", sel(m{"targetList": []any{target(op("+", countStar(), ival(1)), "")}})},
		{"count(*)+1 in having", sel(m{"havingClause": op(">", op("+", countStar(), ival(1)), ival(5))})},
		{"lower(excluded.email) in set", upsertTree("email", fn("lower", col("excluded", "email")), nil)},
		{"excluded.balance > 100 guard", upsertTree("tier", col("excluded", "tier"), op(">", col("excluded", "balance"), ival(100)))},
		{"excluded arith in set", upsertTree("balance", op("+", col("excluded", "balance"), ival(1)), nil)},
		{"lower(coalesce(...))", sel(m{"whereClause": op("=", fn("lower", coalesce2(col("nickname"), sval("x"))), sval("y"))})},
		{"count(count(id))", sel(m{"targetList": []any{target(fn("count", fn("count", col("id"))), "")}})},
		{"agg col-to-col in having", sel(m{"havingClause": op(">", countStar(), col("id"))})},
		{"agg literal in where", sel(m{"whereClause": op(">", countStar(), ival(5))})},
		{"agg literal under NOT in having", sel(m{"havingClause": not(op(">", countStar(), ival(5)))})},
		{"agg literal under OR in having", sel(m{"havingClause": or(op(">", countStar(), ival(5)), op("=", col("id"), ival(1)))})},
		{"lower(max(email))", sel(m{"targetList": []any{target(fn("lower", fn("max", col("email"))), "")}})},
		{"excluded.email || 'x' in set", upsertTree("email", op("||", col("excluded", "email"), sval("x")), nil)},
		{"excluded.email LIKE in guard", upsertTree("tier", col("excluded", "tier"), m{"A_Expr": m{"kind": "AEXPR_LIKE", "name": []any{s("~~")}, "lexpr": col("excluded", "email"), "rexpr": sval("%x")}})},
		{"excluded.balance BETWEEN in guard", upsertTree("tier", col("excluded", "tier"), m{"A_Expr": m{"kind": "AEXPR_BETWEEN", "name": []any{s("BETWEEN")}, "lexpr": col("excluded", "balance"), "rexpr": m{"List": m{"items": []any{ival(1), ival(9)}}}}})},
	}
	for _, c := range cases {
		_, err := conv1(t, c.stmt)
		var u *Unsupported
		if !errors.As(err, &u) {
			t.Errorf("%s: got %v, want an Unsupported", c.name, err)
		}
	}
	// length(excluded.email) direct.
	_, err := conv1(t, upsertTree("email", fn("length", col("excluded", "email")), nil))
	var u *Unsupported
	if !errors.As(err, &u) {
		t.Errorf("length(excluded.email): got %v, want an Unsupported", err)
	}
}

// The chains that do compile on those wrappers stay emitted: literal
// Eq..Lte on an aggregate in HAVING (AggPred), Eq/EqX on a bare Expr.
func TestBareAndAggValidChainingStillEmitted(t *testing.T) {
	// HAVING count(*) = 0
	r := must(t, m{"SelectStmt": m{
		"targetList":   []any{target(col("id"), ""), target(countStar(), "")},
		"fromClause":   []any{rv("users", "")},
		"groupClause":  []any{col("id")},
		"havingClause": op("=", countStar(), ival(0)),
	}})
	if w := "Having(q.CountAll().Eq(0))"; !strings.Contains(norm(r.Code), w) {
		t.Errorf("having count(*) = 0:\n%s\nlacks %s", r.Code, w)
	}

	// A top-level AND in HAVING flattens into separate Having terms, so
	// an AggPred and a plain Pred side by side both compile.
	r = must(t, m{"SelectStmt": m{
		"targetList":   []any{target(col("id"), "")},
		"fromClause":   []any{rv("users", "")},
		"groupClause":  []any{col("id")},
		"havingClause": and(op(">", countStar(), ival(5)), op(">", col("id"), ival(0))),
	}})
	if w := "Having(q.CountAll().Gt(5), Users.ID.Gt(0))"; !strings.Contains(norm(r.Code), w) {
		t.Errorf("having AND flatten:\n%s\nlacks %s", r.Code, w)
	}

	// WHERE coalesce(nickname, 'anon') = 'anon' (Expr.Eq)
	r = must(t, m{"SelectStmt": m{
		"targetList":  []any{target(col("id"), "")},
		"fromClause":  []any{rv("users", "")},
		"whereClause": op("=", coalesce2(col("nickname"), sval("anon")), sval("anon")),
	}})
	if w := `Where(q.Coalesce(Users.Nickname, "anon").Eq("anon"))`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("coalesce Eq:\n%s\nlacks %s", r.Code, w)
	}

	// ON CONFLICT ... WHERE excluded.tier = 'pro' (Expr.Eq on Excluded)
	r = must(t, upsertTree("tier", col("excluded", "tier"), op("=", col("excluded", "tier"), sval("pro"))))
	if w := `DoUpdateWhere(Users.Tier.Excluded().Eq("pro"), Users.Tier.ToX(Users.Tier.Excluded()))`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("excluded Eq guard:\n%s\nlacks %s", r.Code, w)
	}

	// ON CONFLICT ... WHERE excluded.tier = tier (Expr.EqX)
	r = must(t, upsertTree("tier", col("excluded", "tier"), op("=", col("excluded", "tier"), col("tier"))))
	if w := "Users.Tier.Excluded().EqX(Users.Tier)"; !strings.Contains(norm(r.Code), w) {
		t.Errorf("excluded EqX guard:\n%s\nlacks %s", r.Code, w)
	}
}

// A boolean column used as a condition is Eq(true), never IsTrue(): under
// NOT, IsTrue would turn a join NULL into false before the negation and
// change the meaning. An explicit IS TRUE keeps .IsTrue() (its own path,
// not asPred).
func TestBoolConditionEmitsEqTrueNotIsTrue(t *testing.T) {
	sch := schema()
	sch[0].Columns = append(sch[0].Columns,
		codegen.ColumnName{SQL: "active", Field: "Active", Family: "bool", GoType: "bool", Nullable: false},
		codegen.ColumnName{SQL: "archived", Field: "Archived", Family: "bool", GoType: "qt.Null[bool]", Nullable: true})
	selWhere := func(pred any) m {
		return m{"SelectStmt": m{"targetList": []any{target(col("id"), "")},
			"fromClause": []any{rv("users", "")}, "whereClause": pred}}
	}
	conv := func(stmt m) *Result {
		r, err := Convert(tree(stmt), sch, Options{})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := conv(selWhere(col("active"))); !strings.Contains(norm(r.Code), "Where(Users.Active.Eq(true))") || strings.Contains(r.Code, "IsTrue") {
		t.Errorf("bare bool col:\n%s", r.Code)
	}
	if r := conv(selWhere(not(col("active")))); !strings.Contains(norm(r.Code), "Where(q.Not(Users.Active.Eq(true)))") || strings.Contains(r.Code, "IsTrue") {
		t.Errorf("NOT bool col:\n%s", r.Code)
	}
	isTrue := m{"BooleanTest": m{"arg": col("active"), "booltesttype": "IS_TRUE"}}
	if r := conv(selWhere(isTrue)); !strings.Contains(norm(r.Code), "Where(Users.Active.IsTrue())") {
		t.Errorf("IS TRUE:\n%s", r.Code)
	}
	if r := conv(selWhere(not(isTrue))); !strings.Contains(norm(r.Code), "q.Not(Users.Active.IsTrue())") {
		t.Errorf("NOT IS TRUE:\n%s", r.Code)
	}
	if r := conv(selWhere(col("archived"))); !strings.Contains(norm(r.Code), "Users.Archived.Eq(qt.Some[bool](true))") {
		t.Errorf("nullable bool col:\n%s", r.Code)
	}
}

// A qualified function/operator must not lose its schema, and a quoted
// (uppercase) function name must not be folded to lower case.
func TestQualifiedNamesAreRefused(t *testing.T) {
	selWhere := func(pred any) m {
		return m{"SelectStmt": m{"targetList": []any{target(col("id"), "")},
			"fromClause": []any{rv("users", "")}, "whereClause": pred}}
	}
	qualifiedFn := func(parts ...string) m {
		var ns []any
		for _, p := range parts {
			ns = append(ns, s(p))
		}
		return m{"FuncCall": m{"funcname": ns, "args": []any{col("email")}}}
	}
	for _, c := range []struct {
		name string
		pred any
		sub  string
	}{
		{"other.lower", op("=", qualifiedFn("other", "lower"), sval("a")), "qualified function other.lower"},
		{"quoted Lower", op("=", qualifiedFn("Lower"), sval("a")), "quoted function name Lower"},
		{"OPERATOR(other.=)", m{"A_Expr": m{"kind": "AEXPR_OP", "name": []any{s("other"), s("=")}, "lexpr": col("id"), "rexpr": ival(1)}}, "qualified operator other.="},
	} {
		_, err := conv1(t, selWhere(c.pred))
		var u *Unsupported
		if !errors.As(err, &u) || !strings.Contains(err.Error(), c.sub) {
			t.Errorf("%s: got %v, want an Unsupported containing %q", c.name, err, c.sub)
		}
	}
	// pg_catalog qualification is the built-in one: it stays converted.
	r := must(t, selWhere(op("=", qualifiedFn("pg_catalog", "lower"), sval("a"))))
	if w := `Users.Email.Lower().Eq("a")`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("pg_catalog.lower:\n%s\nlacks %s", r.Code, w)
	}
	opCat := m{"A_Expr": m{"kind": "AEXPR_OP", "name": []any{s("pg_catalog"), s("=")}, "lexpr": col("id"), "rexpr": ival(1)}}
	r = must(t, selWhere(opCat))
	if w := "Users.ID.Eq(1)"; !strings.Contains(norm(r.Code), w) {
		t.Errorf("OPERATOR(pg_catalog.=):\n%s\nlacks %s", r.Code, w)
	}
}

// ON CONFLICT (email text_ops) / COLLATE / opclass options target a
// specific index: reading only IndexElem.name would silently drop them.
func TestOnConflictOpclassCollationRefused(t *testing.T) {
	for field, val := range map[string]any{
		"opclass":     []any{s("text_ops")},
		"collation":   []any{s("en_US")},
		"opclassopts": []any{s("x")},
	} {
		elem := m{"name": "email", field: val}
		stmt := m{"InsertStmt": m{
			"relation":   flat(rv("users", "")),
			"cols":       []any{m{"ResTarget": m{"name": "email"}}},
			"selectStmt": m{"SelectStmt": m{"valuesLists": []any{m{"List": m{"items": []any{sval("a")}}}}}},
			"onConflictClause": m{"action": "ONCONFLICT_NOTHING",
				"infer": m{"indexElems": []any{m{"IndexElem": elem}}}},
		}}
		_, err := conv1(t, stmt)
		var u *Unsupported
		if !errors.As(err, &u) || !strings.Contains(err.Error(), field) {
			t.Errorf("%s: got %v, want an Unsupported naming %s", field, err, field)
		}
	}
	// The parser may wrap the name list in a List node: a populated one
	// is refused, an empty one is not a collation/opclass at all.
	mk := func(elem m) m {
		return m{"InsertStmt": m{
			"relation":   flat(rv("users", "")),
			"cols":       []any{m{"ResTarget": m{"name": "email"}}},
			"selectStmt": m{"SelectStmt": m{"valuesLists": []any{m{"List": m{"items": []any{sval("a")}}}}}},
			"onConflictClause": m{"action": "ONCONFLICT_NOTHING",
				"infer": m{"indexElems": []any{m{"IndexElem": elem}}}},
		}}
	}
	_, err := conv1(t, mk(m{"name": "email", "opclass": m{"List": m{"items": []any{s("text_ops")}}}}))
	var u *Unsupported
	if !errors.As(err, &u) {
		t.Errorf("wrapped opclass list: got %v, want an Unsupported", err)
	}
	if _, err := conv1(t, mk(m{"name": "email", "opclass": m{"List": m{"items": []any{}}}})); err != nil {
		t.Errorf("empty opclass list: got %v, want conversion", err)
	}
}

// COALESCE fallback types must match the first argument exactly:
// CoalesceOp[T] needs both operands qt.Null[T], CoalesceOpDefault[T]
// needs the fallback to be exactly T = inner(a).
func TestCoalesceTypeMismatchRefused(t *testing.T) {
	sch := schema()
	sch[0].Columns = append(sch[0].Columns,
		codegen.ColumnName{SQL: "score", Field: "Score", Family: "num", GoType: "qt.Null[int32]", Nullable: true},
		codegen.ColumnName{SQL: "big", Field: "Big", Family: "num", GoType: "qt.Null[int64]", Nullable: true})
	selTarget := func(v any) m {
		return m{"SelectStmt": m{"targetList": []any{target(v, "")}, "fromClause": []any{rv("users", "")}}}
	}
	for _, c := range []struct {
		name string
		v    any
	}{
		{"int4 nullable, int8 not null", coalesce2(col("score"), col("balance"))},
		{"int4 nullable, int8 nullable", coalesce2(col("score"), col("big"))},
	} {
		_, err := Convert(tree(selTarget(c.v)), sch, Options{})
		var u *Unsupported
		if !errors.As(err, &u) || !strings.Contains(err.Error(), "mismatched types") {
			t.Errorf("%s: got %v, want a mismatched-types Unsupported", c.name, err)
		}
	}
	for _, c := range []struct {
		v    any
		want string
	}{
		{coalesce2(col("score"), ival(5)), "q.Coalesce(Users.Score, 5)"},
		{coalesce2(col("score"), col("score")), "q.CoalesceOp(Users.Score, Users.Score)"},
		{coalesce2(col("nickname"), col("email")), "q.CoalesceOpDefault(Users.Nickname, Users.Email)"},
	} {
		r, err := Convert(tree(selTarget(c.v)), sch, Options{})
		if err != nil {
			t.Errorf("%s: %v", c.want, err)
			continue
		}
		if !strings.Contains(norm(r.Code), c.want) {
			t.Errorf("lacks %s in:\n%s", c.want, r.Code)
		}
	}
}

// Types emitted in qt.Some[...]/qt.None[...] take Options.Pkg when they
// belong to the generated package, and their external qualifiers register
// the imports (time, uuid, ...).
func TestEmittedTypeQualificationAndImports(t *testing.T) {
	sch := schema()
	sch[0].Columns = append(sch[0].Columns,
		codegen.ColumnName{SQL: "mood", Field: "Mood", Family: "col", GoType: "qt.Null[Mood]", Nullable: true},
		codegen.ColumnName{SQL: "starts_at", Field: "StartsAt", Family: "time", GoType: "qt.Null[time.Time]", Nullable: true},
		codegen.ColumnName{SQL: "external_id", Field: "ExternalID", Family: "col", GoType: "qt.Null[uuid.UUID]", Nullable: true})
	isnull := m{"A_Const": m{"isnull": true}}
	updNull := func(colName string) m {
		return m{"UpdateStmt": m{"relation": flat(rv("users", "")),
			"targetList":  []any{m{"ResTarget": m{"name": colName, "val": isnull}}},
			"whereClause": op("=", col("id"), ival(1))}}
	}

	// Enum (generated-package type) with Pkg="db": db.Mood in Some[...]
	r, err := Convert(tree(m{"SelectStmt": m{
		"targetList":  []any{target(col("id"), "")},
		"fromClause":  []any{rv("users", "")},
		"whereClause": op("=", col("mood"), sval("happy")),
	}}), sch, Options{Pkg: "db"})
	if err != nil {
		t.Fatal(err)
	}
	if w := `qt.Some[db.Mood]("happy")`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("enum Some:\n%s\nlacks %s", r.Code, w)
	}
	// ... and in None[...] on assignment.
	r, err = Convert(tree(updNull("mood")), sch, Options{Pkg: "db"})
	if err != nil {
		t.Fatal(err)
	}
	if w := "db.Users.Mood.To(qt.None[db.Mood]())"; !strings.Contains(norm(r.Code), w) {
		t.Errorf("enum None:\n%s\nlacks %s", r.Code, w)
	}
	// Nullable timestamptz (stdlib): the emitted time.Time needs "time".
	r, err = Convert(tree(updNull("starts_at")), sch, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if w := "Users.StartsAt.To(qt.None[time.Time]())"; !strings.Contains(norm(r.Code), w) {
		t.Errorf("timestamptz None:\n%s\nlacks %s", r.Code, w)
	}
	if !slices.Contains(r.Imports, "time") {
		t.Errorf("timestamptz None imports = %v, want time present", r.Imports)
	}
	// Nullable uuid: likewise.
	r, err = Convert(tree(updNull("external_id")), sch, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if w := "Users.ExternalID.To(qt.None[uuid.UUID]())"; !strings.Contains(norm(r.Code), w) {
		t.Errorf("uuid None:\n%s\nlacks %s", r.Code, w)
	}
	if !slices.Contains(r.Imports, "uuid") {
		t.Errorf("uuid None imports = %v, want uuid present", r.Imports)
	}
	if slices.Contains(r.Imports, "github.com/google/uuid") {
		t.Errorf("uuid None imports = %v, must not name the module's old uuid dependency", r.Imports)
	}
}

// -( -5 ) is 5, not --5; and code gofmt cannot parse is an error from
// tidy/Convert, never a silent pass-through.
func TestDoubleNegationAndTidyError(t *testing.T) {
	r := must(t, m{"SelectStmt": m{
		"targetList":  []any{target(col("id"), "")},
		"fromClause":  []any{rv("users", "")},
		"whereClause": op("=", col("balance"), op("-", nil, op("-", nil, ival(5)))),
	}})
	if !strings.Contains(r.Code, "Users.Balance.Eq(5)") || strings.Contains(r.Code, "--") {
		t.Errorf("double negation:\n%s", r.Code)
	}
	r = must(t, m{"SelectStmt": m{
		"targetList":  []any{target(col("id"), "")},
		"fromClause":  []any{rv("users", "")},
		"whereClause": op("=", col("balance"), op("-", nil, fval("-5"))),
	}})
	if !strings.Contains(r.Code, "Users.Balance.Eq(5)") {
		t.Errorf("negated negative token:\n%s", r.Code)
	}
	if _, err := tidy("stmt := q.Select("); err == nil {
		t.Error("tidy of unparseable code must return an error")
	}
	if _, err := tidy("stmt := q.Select(Users.ID)"); err != nil {
		t.Errorf("tidy of valid code: %v", err)
	}
}

// Degenerate boolean trees (no operands) are Unsupported, not a panic on
// ps[0] in boolExpr, a JOIN condition or an ON CONFLICT WHERE.
func TestDegenerateBoolTreesRefused(t *testing.T) {
	selWhere := func(pred any) m {
		return m{"SelectStmt": m{"targetList": []any{target(col("id"), "")},
			"fromClause": []any{rv("users", "")}, "whereClause": pred}}
	}
	cases := []struct {
		name string
		stmt m
	}{
		{"empty AND in where", selWhere(and())},
		{"empty OR in where", selWhere(or())},
		{"empty NOT in where", selWhere(m{"BoolExpr": m{"boolop": "NOT_EXPR", "args": []any{}}})},
		{"empty AND in join quals", m{"SelectStmt": m{
			"targetList": []any{target(col("id"), "")},
			"fromClause": []any{m{"JoinExpr": m{"jointype": "JOIN_INNER", "larg": rv("users", ""), "rarg": rv("orders", ""), "quals": and()}}}}}},
		{"empty AND in conflict where", upsertTree("tier", col("excluded", "tier"), and())},
	}
	for _, c := range cases {
		_, err := conv1(t, c.stmt)
		var u *Unsupported
		if !errors.As(err, &u) {
			t.Errorf("%s: got %v, want an Unsupported", c.name, err)
		}
	}
}

// Searched CASE converts to q.Case[T](): literal branches against the
// inferred type, operand branches via WhenX, no ELSE via End(). Simple
// CASE (with operand) and mismatched branch types are refused.
func TestCaseExprEmission(t *testing.T) {
	cw := func(cond, res any) m { return m{"CaseWhen": m{"expr": cond, "result": res}} }
	cs := func(args []any, def any) m {
		f := m{"args": args}
		if def != nil {
			f["defresult"] = def
		}
		return m{"CaseExpr": f}
	}
	sel := func(e any) m {
		return m{"SelectStmt": m{"targetList": []any{target(e, "x")}, "fromClause": []any{rv("users", "")}}}
	}
	// WHEN tier='pro' THEN 1 (inferred int64 from balance) ELSE balance.
	// balance is int64 in the fixture schema; use id (int64?) branches on
	// balance for both-typed, and a literal branch coded to int64.
	r, err := conv1(t, sel(cs([]any{
		cw(op("=", col("tier"), sval("pro")), ival(1)),
	}, col("balance"))))
	if err != nil {
		t.Fatal(err)
	}
	if w := `q.Case[int64]().When(Users.Tier.Eq("pro"), 1).ElseX(Users.Balance)`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("searched CASE:\n%s\nlacks %s", r.Code, w)
	}
	// No ELSE: End() and the result type is qt.Null[T].
	r, err = conv1(t, sel(cs([]any{
		cw(op("=", col("tier"), sval("pro")), col("balance")),
	}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if w := `q.Case[int64]().WhenX(Users.Tier.Eq("pro"), Users.Balance).End()`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("CASE without ELSE:\n%s\nlacks %s", r.Code, w)
	}
	// Simple CASE and mismatched branch types are refused.
	simple := m{"CaseExpr": m{"arg": col("tier"), "args": []any{cw(sval("pro"), ival(1))}}}
	if _, err := conv1(t, sel(simple)); err == nil {
		t.Error("simple CASE was converted")
	}
	mismatch := cs([]any{cw(op("=", col("tier"), sval("pro")), col("balance"))}, col("email"))
	if _, err := conv1(t, sel(mismatch)); err == nil {
		t.Error("CASE with mismatched branch types was converted")
	}
}

// CAST to a pg_catalog builtin converts to q.Cast/q.CastN, a non-NULL
// literal operand via q.Val; typmods, user-schema types, a NULL literal
// and aggregates are refused.
func TestCastEmission(t *testing.T) {
	// The real parser emits TypeName flat (an embedded struct).
	tname := func(parts ...string) m {
		var ns []any
		for _, p := range parts {
			ns = append(ns, m{"String": m{"sval": p}})
		}
		return m{"names": ns}
	}
	cast := func(arg any, tn m) m { return m{"TypeCast": m{"arg": arg, "typeName": tn}} }
	sel := func(e any) m {
		return m{"SelectStmt": m{"targetList": []any{target(e, "x")}, "fromClause": []any{rv("users", "")}}}
	}
	r, err := conv1(t, sel(cast(col("balance"), tname("int8"))))
	if err != nil {
		t.Fatal(err)
	}
	if w := `q.Cast(Users.Balance, q.PgInt8)`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("cast:\n%s\nlacks %s", r.Code, w)
	}
	// Nullable source column -> CastN.
	r, err = conv1(t, sel(cast(col("nickname"), tname("pg_catalog", "text"))))
	if err != nil {
		t.Fatal(err)
	}
	if w := `q.CastN(Users.Nickname, q.PgText)`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("castN:\n%s\nlacks %s", r.Code, w)
	}
	// Array cast.
	tn := tname("int8")
	tn["arrayBounds"] = []any{m{"A_Const": m{"ival": m{"ival": -1}}}}
	r, err = conv1(t, sel(cast(col("balance"), tn)))
	if err != nil {
		t.Fatal(err)
	}
	if w := `q.Cast(Users.Balance, q.ArrayOf(q.PgInt8))`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("array cast:\n%s\nlacks %s", r.Code, w)
	}
	// A non-NULL literal operand goes through q.Val.
	for _, tc := range []struct {
		e    m
		want string
	}{
		{cast(ival(5), tname("int8")), `q.Cast(q.Val(5), q.PgInt8)`},
		{cast(sval("x"), tname("text")), `q.Cast(q.Val("x"), q.PgText)`},
		{cast(m{"A_Const": m{"boolval": m{"boolval": true}}}, tname("bool")), `q.Cast(q.Val(true), q.PgBool)`},
		// A decimal literal bound for numeric keeps its exact text: Val(0.1)
		// would bind a float64 approximation and lose the scale.
		{cast(fval("0.1"), tname("numeric")), `q.Cast(q.Val(qt.Numeric("0.1")), q.PgNumeric)`},
		{cast(fval("1.50"), tname("numeric")), `q.Cast(q.Val(qt.Numeric("1.50")), q.PgNumeric)`},
	} {
		r, err := conv1(t, sel(tc.e))
		if err != nil {
			t.Fatalf("literal cast: %v", err)
		}
		if !strings.Contains(norm(r.Code), tc.want) {
			t.Errorf("literal cast:\n%s\nlacks %s", r.Code, tc.want)
		}
	}
	for name, e := range map[string]m{
		"typmod":       {"TypeCast": m{"arg": col("email"), "typeName": m{"names": []any{m{"String": m{"sval": "pg_catalog"}}, m{"String": m{"sval": "varchar"}}}, "typmods": []any{m{"A_Const": m{"ival": m{"ival": 10}}}}}}},
		"user schema":  cast(col("balance"), tname("app", "mood")),
		"null literal": cast(m{"A_Const": m{"isnull": true}}, tname("text")),
		"unknownpg":    cast(col("balance"), tname("money")),
		"float range":  cast(fval("1e400"), tname("float8")),
	} {
		if _, err := conv1(t, sel(e)); err == nil {
			t.Errorf("%s cast was converted", name)
		}
	}
}

// Subscript reads convert to col.At(i).Expr() / col.Slice(lo, hi).Expr()
// (single subscript in uidx, as the real parser builds it); composite
// field indirection stays refused.
func TestSubscriptReadEmission(t *testing.T) {
	sch := schema()
	sch[0].Columns = append(sch[0].Columns,
		codegen.ColumnName{SQL: "tags", Field: "Tags", Family: "array", GoType: "[]string", Nullable: true})
	aconst := func(i int) m { return m{"A_Const": m{"ival": m{"ival": i}}} }
	elem := func(i int) m {
		return m{"A_Indirection": m{"arg": col("tags"), "indirection": []any{m{"A_Indices": m{"uidx": aconst(i)}}}}}
	}
	slice := m{"A_Indirection": m{"arg": col("tags"), "indirection": []any{m{"A_Indices": m{"is_slice": true, "lidx": aconst(1), "uidx": aconst(2)}}}}}
	field := m{"A_Indirection": m{"arg": col("tags"), "indirection": []any{m{"String": m{"sval": "f"}}}}}
	sel := func(e any) m {
		return m{"SelectStmt": m{"targetList": []any{target(e, "x")}, "fromClause": []any{rv("users", "")}}}
	}
	for name, tc := range map[string]struct {
		stmt m
		want string
	}{
		"element": {sel(elem(2)), `Users.Tags.At(2).Expr()`},
		"slice":   {sel(slice), `Users.Tags.Slice(1, 2).Expr()`},
		"element where": {m{"SelectStmt": m{"targetList": []any{target(col("id"), "")}, "fromClause": []any{rv("users", "")}, "whereClause": op("=", elem(1), sval("x"))}},
			`Users.Tags.At(1).Expr().Eq(qt.Some[string]("x"))`},
	} {
		r, err := Convert(tree(tc.stmt), sch, Options{})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !strings.Contains(norm(r.Code), tc.want) {
			t.Errorf("%s:\n%s\nlacks %s", name, r.Code, tc.want)
		}
	}
	if _, err := Convert(tree(sel(field)), sch, Options{}); err == nil {
		t.Error("composite field indirection was converted")
	}
}

// B1: a subscript read on EXCLUDED is refused with a precise message:
// Excluded() is a bare Expr[T] with no At/Slice method.
func TestExcludedSubscriptRefused(t *testing.T) {
	sch := schema()
	sch[0].Columns = append(sch[0].Columns,
		codegen.ColumnName{SQL: "tags", Field: "Tags", Family: "array", GoType: "[]string", Nullable: true})
	ind := m{"A_Indirection": m{"arg": col("excluded", "tags"),
		"indirection": []any{m{"A_Indices": m{"uidx": ival(1)}}}}}
	stmt := m{"InsertStmt": m{
		"relation":   flat(rv("users", "")),
		"cols":       []any{m{"ResTarget": m{"name": "email"}}},
		"selectStmt": m{"SelectStmt": m{"valuesLists": []any{m{"List": m{"items": []any{sval("a")}}}}}},
		"onConflictClause": m{"action": "ONCONFLICT_UPDATE",
			"infer":       m{"indexElems": []any{m{"IndexElem": m{"name": "email"}}}},
			"targetList":  []any{m{"ResTarget": m{"name": "tier", "val": sval("pro")}}},
			"whereClause": op("=", ind, sval("x"))},
	}}
	_, err := Convert(tree(stmt), sch, Options{})
	var u *Unsupported
	if !errors.As(err, &u) || !strings.Contains(err.Error(), "EXCLUDED") || !strings.Contains(err.Error(), "Excluded()") {
		t.Fatalf("excluded.tags[1]: got %v, want an EXCLUDED Unsupported naming Excluded()", err)
	}
}

// B5: a bare subscript read is an Operand/Expr like its family column for
// the forms Expr[T] supports: COALESCE first argument, IN left side and
// a bare boolean condition.
func TestBareSubscriptAcceptedForms(t *testing.T) {
	sch := schema()
	sch[0].Columns = append(sch[0].Columns,
		codegen.ColumnName{SQL: "tags", Field: "Tags", Family: "array", GoType: "[]string", Nullable: true},
		codegen.ColumnName{SQL: "flags", Field: "Flags", Family: "array", GoType: "[]bool", Nullable: true})
	conv := func(stmt m) (*Result, error) { return Convert(tree(stmt), sch, Options{}) }
	elem := func(name string, i int) m {
		return m{"A_Indirection": m{"arg": col(name), "indirection": []any{m{"A_Indices": m{"uidx": ival(i)}}}}}
	}
	sel := func(e any) m {
		return m{"SelectStmt": m{"targetList": []any{target(e, "")}, "fromClause": []any{rv("users", "")}}}
	}
	selWhere := func(pred any) m {
		return m{"SelectStmt": m{"targetList": []any{target(col("id"), "")},
			"fromClause": []any{rv("users", "")}, "whereClause": pred}}
	}
	// COALESCE(tags[1], 'x')
	r, err := conv(sel(coalesce2(elem("tags", 1), sval("x"))))
	if err != nil {
		t.Fatalf("coalesce(tags[1]): %v", err)
	}
	if w := `q.Coalesce(Users.Tags.At(1).Expr(), "x")`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("coalesce(tags[1]):\n%s\nlacks %s", r.Code, w)
	}
	// tags[1] IN ('x', 'y')
	in := m{"A_Expr": m{"kind": "AEXPR_IN", "name": []any{s("=")}, "lexpr": elem("tags", 1),
		"rexpr": m{"List": m{"items": []any{sval("x"), sval("y")}}}}}
	r, err = conv(selWhere(in))
	if err != nil {
		t.Fatalf("tags[1] IN: %v", err)
	}
	if w := `Users.Tags.At(1).Expr().In(qt.Some[string]("x"), qt.Some[string]("y"))`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("tags[1] IN:\n%s\nlacks %s", r.Code, w)
	}
	// WHERE flags[1], also under NOT.
	r, err = conv(selWhere(elem("flags", 1)))
	if err != nil {
		t.Fatalf("flags[1] condition: %v", err)
	}
	if w := `Where(Users.Flags.At(1).Expr().Eq(qt.Some[bool](true)))`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("flags[1] condition:\n%s\nlacks %s", r.Code, w)
	}
	r, err = conv(selWhere(not(elem("flags", 1))))
	if err != nil {
		t.Fatalf("NOT flags[1]: %v", err)
	}
	if w := `q.Not(Users.Flags.At(1).Expr().Eq(qt.Some[bool](true)))`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("NOT flags[1]:\n%s\nlacks %s", r.Code, w)
	}
}

// caseTree helpers shared by the CASE tests below.
func caseHelpers() (cw func(cond, res any) m, cs func(args []any, def any) m, sel func(e any) m) {
	cw = func(cond, res any) m { return m{"CaseWhen": m{"expr": cond, "result": res}} }
	cs = func(args []any, def any) m {
		f := m{"args": args}
		if def != nil {
			f["defresult"] = def
		}
		return m{"CaseExpr": f}
	}
	sel = func(e any) m {
		return m{"SelectStmt": m{"targetList": []any{target(e, "x")}, "fromClause": []any{rv("users", "")}}}
	}
	return cw, cs, sel
}

// B2: a NULL branch is wrapped as q.Val(qt.None[T]()), an Operand for
// WhenX/ElseX — a bare qt.None[T]() value is not one.
func TestCaseNullBranchesWrapped(t *testing.T) {
	cw, cs, sel := caseHelpers()
	sch := schema()
	sch[0].Columns = append(sch[0].Columns,
		codegen.ColumnName{SQL: "external_id", Field: "ExternalID", Family: "col", GoType: "qt.Null[uuid.UUID]", Nullable: true})
	cond := op("=", col("tier"), sval("pro"))
	nullLit := m{"A_Const": m{"isnull": true}}
	// THEN NULL ELSE nickname
	r, err := Convert(tree(sel(cs([]any{cw(cond, nullLit)}, col("nickname")))), sch, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if w := `q.Case[qt.Null[string]]().WhenX(Users.Tier.Eq("pro"), q.Val(qt.None[string]())).ElseX(Users.Nickname)`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("THEN NULL:\n%s\nlacks %s", r.Code, w)
	}
	// THEN nickname ELSE NULL
	r, err = Convert(tree(sel(cs([]any{cw(cond, col("nickname"))}, nullLit))), sch, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if w := `q.Case[qt.Null[string]]().WhenX(Users.Tier.Eq("pro"), Users.Nickname).ElseX(q.Val(qt.None[string]()))`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("ELSE NULL:\n%s\nlacks %s", r.Code, w)
	}
	// The NULL operand's element type goes through emitType too.
	r, err = Convert(tree(sel(cs([]any{cw(cond, nullLit)}, col("external_id")))), sch, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if w := `q.Val(qt.None[uuid.UUID]())`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("THEN NULL uuid:\n%s\nlacks %s", r.Code, w)
	}
	if !slices.Contains(r.Imports, "uuid") || !slices.Contains(r.Imports, "github.com/noobmaisfier/qlx/qt") {
		t.Errorf("THEN NULL uuid imports = %v, want uuid and qt present", r.Imports)
	}
}

// B3: the CASE type argument (and a NULL branch's element type) pass
// through emitType: generated-package types take Options.Pkg, qualified
// types register their import, unknown qualifiers are refused.
func TestCaseTypeEmissionThroughEmitType(t *testing.T) {
	cw, cs, sel := caseHelpers()
	sch := schema()
	sch[0].Columns = append(sch[0].Columns,
		codegen.ColumnName{SQL: "mood", Field: "Mood", Family: "col", GoType: "Mood"},
		codegen.ColumnName{SQL: "weird", Field: "Weird", Family: "col", GoType: "model.Mood"},
		codegen.ColumnName{SQL: "external_id", Field: "ExternalID", Family: "col", GoType: "uuid.UUID"})
	cond := op("=", col("tier"), sval("pro"))
	both := func(name string) m { return cs([]any{cw(cond, col(name))}, col(name)) }

	r, err := Convert(tree(sel(both("mood"))), sch, Options{Pkg: "db"})
	if err != nil {
		t.Fatal(err)
	}
	if w := `q.Case[db.Mood]()`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("enum CASE:\n%s\nlacks %s", r.Code, w)
	}

	r, err = Convert(tree(sel(both("external_id"))), sch, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if w := `q.Case[uuid.UUID]()`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("uuid CASE:\n%s\nlacks %s", r.Code, w)
	}
	if !slices.Contains(r.Imports, "uuid") {
		t.Errorf("uuid CASE imports = %v, want uuid present", r.Imports)
	}

	r, err = Convert(tree(sel(both("created_at"))), sch, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if w := `q.Case[time.Time]()`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("time CASE:\n%s\nlacks %s", r.Code, w)
	}
	if !slices.Contains(r.Imports, "time") {
		t.Errorf("time CASE imports = %v, want time present", r.Imports)
	}

	r, err = Convert(tree(sel(both("nickname"))), sch, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if w := `q.Case[qt.Null[string]]()`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("nullable CASE:\n%s\nlacks %s", r.Code, w)
	}
	if !slices.Contains(r.Imports, "github.com/noobmaisfier/qlx/qt") {
		t.Errorf("nullable CASE imports = %v, want qt present", r.Imports)
	}

	_, err = Convert(tree(sel(both("weird"))), sch, Options{})
	var u *Unsupported
	if !errors.As(err, &u) || !strings.Contains(err.Error(), "model") {
		t.Fatalf("unknown CASE type qualifier: got %v, want an Unsupported naming model", err)
	}
}

// B6 (CASE): branches that are all literals of one string or boolean
// kind infer the result type; numeric-only and NULL-only cases cannot.
func TestCaseAllLiteralBranches(t *testing.T) {
	cw, cs, sel := caseHelpers()
	cond := op("=", col("tier"), sval("pro"))
	boolLit := func(b bool) m { return m{"A_Const": m{"boolval": m{"boolval": b}}} }
	nullLit := m{"A_Const": m{"isnull": true}}
	for _, tc := range []struct {
		e    m
		want string
	}{
		{cs([]any{cw(cond, sval("pro"))}, sval("standard")),
			`q.Case[string]().When(Users.Tier.Eq("pro"), "pro").Else("standard")`},
		{cs([]any{cw(cond, boolLit(true))}, boolLit(false)),
			`q.Case[bool]().When(Users.Tier.Eq("pro"), true).Else(false)`},
		{cs([]any{cw(cond, sval("pro"))}, nullLit),
			`q.Case[qt.Null[string]]().When(Users.Tier.Eq("pro"), qt.Some[string]("pro")).ElseX(q.Val(qt.None[string]()))`},
		{cs([]any{cw(cond, sval("pro"))}, nil),
			`q.Case[string]().When(Users.Tier.Eq("pro"), "pro").End()`},
	} {
		r, err := conv1(t, sel(tc.e))
		if err != nil {
			t.Fatalf("all-literal CASE: %v", err)
		}
		if !strings.Contains(norm(r.Code), tc.want) {
			t.Errorf("all-literal CASE:\n%s\nlacks %s", r.Code, tc.want)
		}
	}
	for name, e := range map[string]m{
		"numeric only": cs([]any{cw(cond, ival(1))}, ival(2)),
		"null only":    cs([]any{cw(cond, nullLit)}, nullLit),
	} {
		_, err := conv1(t, sel(e))
		var u *Unsupported
		if !errors.As(err, &u) || !strings.Contains(err.Error(), "only literal branches") {
			t.Errorf("%s: got %v, want an only-literal-branches Unsupported", name, err)
		}
	}
}

// B4: EXISTS ... DISTINCT refuses only the combination that changes
// meaning — a replaced literal select item plus a non-zero OFFSET. A
// real column list (or OFFSET 0) keeps the select list irrelevant.
func TestExistsDistinctOffsetRealColumnAccepted(t *testing.T) {
	sub := func(tgt any, extra m) m {
		f := m{"targetList": []any{target(tgt, "")}, "fromClause": []any{rv("orders", "")}}
		for k, v := range extra {
			f[k] = v
		}
		return m{"SelectStmt": f}
	}
	exists := func(s m) m {
		return m{"SelectStmt": m{"targetList": []any{target(col("id"), "")}, "fromClause": []any{rv("users", "")},
			"whereClause": m{"SubLink": m{"subLinkType": "EXISTS_SUBLINK", "subselect": s}}}}
	}
	distinct := []any{m{}}
	r, err := conv1(t, exists(sub(col("id"), m{"distinctClause": distinct, "limitOffset": ival(1)})))
	if err != nil {
		t.Fatalf("real column + DISTINCT + OFFSET 1: %v", err)
	}
	if n := norm(r.Code); !strings.Contains(n, "Distinct()") || !strings.Contains(n, "Offset(1)") || !strings.Contains(n, "q.Select(Orders.ID)") {
		t.Errorf("real column + DISTINCT + OFFSET 1:\n%s", r.Code)
	}
	r, err = conv1(t, exists(sub(ival(1), m{"distinctClause": distinct, "limitOffset": ival(0)})))
	if err != nil {
		t.Fatalf("replaced literal + DISTINCT + OFFSET 0: %v", err)
	}
	if n := norm(r.Code); !strings.Contains(n, "Distinct()") || !strings.Contains(n, "Offset(0)") {
		t.Errorf("replaced literal + DISTINCT + OFFSET 0:\n%s", r.Code)
	}
}

// B7: IndexElem ordering/nulls_ordering (libpg_query proto JSON keys,
// verified in pg_query.pb.go). The real parser always emits both fields
// with DEFAULT values for a plain target, so only a non-default value
// (a different index) is refused.
func TestOnConflictOrderingRefused(t *testing.T) {
	mk := func(elem m) m {
		return m{"InsertStmt": m{
			"relation":   flat(rv("users", "")),
			"cols":       []any{m{"ResTarget": m{"name": "email"}}},
			"selectStmt": m{"SelectStmt": m{"valuesLists": []any{m{"List": m{"items": []any{sval("a")}}}}}},
			"onConflictClause": m{"action": "ONCONFLICT_NOTHING",
				"infer": m{"indexElems": []any{m{"IndexElem": elem}}}},
		}}
	}
	for field, val := range map[string]string{
		"ordering":       "SORTBY_DESC",
		"nulls_ordering": "SORTBY_NULLS_FIRST",
	} {
		_, err := conv1(t, mk(m{"name": "email", field: val}))
		var u *Unsupported
		if !errors.As(err, &u) || !strings.Contains(err.Error(), field) {
			t.Errorf("%s=%s: got %v, want an Unsupported naming %s", field, val, err, field)
		}
	}
	// The defaults the real parser emits for a plain target convert.
	r, err := conv1(t, mk(m{"name": "email", "ordering": "SORTBY_DEFAULT", "nulls_ordering": "SORTBY_NULLS_DEFAULT"}))
	if err != nil {
		t.Fatalf("default ordering/nulls_ordering: %v", err)
	}
	if w := "OnConflict(Users.Email)"; !strings.Contains(norm(r.Code), w) {
		t.Errorf("default ordering/nulls_ordering:\n%s\nlacks %s", r.Code, w)
	}
}

// Float32 slots range-check at 32 bits (1e39 is a fine float64 but an
// uncompilable Go constant for float32); leading zeros on a beyond-int64
// integer token are canonicalised out of Go octal; a string literal for
// a map-typed json column refuses; and a table alias never shadows an
// import qualifier.
func TestLitCodeRangesAndAliasShadowing(t *testing.T) {
	names := schema()
	names[0].Columns = append(names[0].Columns,
		codegen.ColumnName{SQL: "score4", Field: "Score4", Family: "num", GoType: "float32"},
		codegen.ColumnName{SQL: "ratio", Field: "Ratio", Family: "num", GoType: "float64"},
		codegen.ColumnName{SQL: "attrs", Field: "Attrs", Family: "json", GoType: "map[string]string"},
	)
	where := func(pred any) m {
		return m{"SelectStmt": m{
			"targetList":  []any{target(col("id"), "")},
			"fromClause":  []any{rv("users", "")},
			"whereClause": pred,
		}}
	}
	for _, tc := range []struct {
		name string
		pred any
		want string // substring of emitted code; "" means want an error
	}{
		{"float32 in range", op("=", col("score4"), fval("1.5")), "Score4.Eq(1.5)"},
		{"float32 overflow exp", op("=", col("score4"), fval("1e39")), ""},
		{"float32 overflow digits", op("=", col("score4"), fval("340282366920938463463374607431768211457")), ""},
		{"float64 leading zeros", op("=", col("ratio"), fval("0007777777777777777777777")), "Ratio.Eq(7777777777777777777777)"},
		{"string for map column", op("=", col("attrs"), sval(`{"a":"b"}`)), ""},
	} {
		r, err := Convert(tree(where(tc.pred)), names, Options{})
		if tc.want == "" {
			if err == nil {
				t.Errorf("%s: emitted %q, want refusal", tc.name, r.Code)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !strings.Contains(r.Code, tc.want) {
			t.Errorf("%s:\n%s\nlacks %s", tc.name, r.Code, tc.want)
		}
	}

	c := &conv{used: map[string]bool{}}
	for _, alias := range []string{"uuid", "time", "netip", "json"} {
		if got := c.varName(alias); got == alias {
			t.Errorf("varName(%q) = %q, shadows an import qualifier", alias, got)
		}
	}
	if got := c.varName("users"); got != "users" {
		t.Errorf("varName(users) = %q, want users", got)
	}
}

func TestElemFamExtended(t *testing.T) {
	for goT, want := range map[string]string{
		"uint32": "num", "uint64": "num", "int": "num", "byte": "num",
		"qt.TimeOfDay": "time", "qt.TimeTZ": "time",
		"uuid.UUID": "col", "Mood": "col", "model.Mood": "col", "db.Mood": "col",
		"qt.Null[uint32]": "num", "qt.Null[Mood]": "col",
		"string": "text", "bool": "bool", "qt.Date": "date",
		"[]string": "", "map[string]string": "",
	} {
		if got := elemFam(goT); got != want {
			t.Errorf("elemFam(%q) = %q, want %q", goT, got, want)
		}
	}
}

func TestReviewFixesEmission(t *testing.T) {
	sch := schema()
	sch[0].Columns = append(sch[0].Columns,
		codegen.ColumnName{SQL: "birthday", Field: "Birthday", Family: "date", GoType: "CustomDate"},
		codegen.ColumnName{SQL: "nullable_tags", Field: "NullableTags", Family: "array", GoType: "[]qt.Null[string]"},
	)
	cw, cs, _ := caseHelpers()

	// 1. CASE branch with a string literal checks the column family via litCodeFam:
	// even with a named Go type sql2go cannot classify by name, fam="date" refuses it.
	cond := op("=", col("tier"), sval("pro"))
	caseStmt := m{"SelectStmt": m{
		"targetList": []any{target(cs([]any{cw(cond, sval("2025-01-01"))}, col("birthday")), "b")},
		"fromClause": []any{rv("users", "")},
	}}
	if _, err := Convert(tree(caseStmt), sch, Options{}); err == nil || !strings.Contains(err.Error(), "CustomDate") {
		t.Errorf("CASE custom date-family literal = %v, want Unsupported mentioning CustomDate", err)
	}

	// 2. Schema-qualified excluded (e.g. public.excluded.tier) is not resolved as EXCLUDED.
	ins := m{"InsertStmt": m{
		"relation": flat(rv("users", "")),
		"cols":     []any{m{"ResTarget": m{"name": "email"}}},
		"selectStmt": m{"SelectStmt": m{
			"valuesLists": []any{m{"List": m{"items": []any{sval("a")}}}},
		}},
		"onConflictClause": m{
			"action": "ONCONFLICT_UPDATE",
			"infer":  m{"indexElems": []any{m{"IndexElem": m{"name": "email"}}}},
			"targetList": []any{m{"ResTarget": m{
				"name": "tier",
				"val":  col("public", "excluded", "tier"),
			}}},
		},
	}}
	if _, err := Convert(tree(ins), sch, Options{}); err == nil {
		t.Error("public.excluded.tier resolved as EXCLUDED; expected unsupported error")
	}

	// 3. []qt.Null[string] subscript produces qt.Null[qt.Null[string]] literals wrapped twice.
	elem := m{"A_Indirection": m{
		"arg":         col("nullable_tags"),
		"indirection": []any{m{"A_Indices": m{"uidx": ival(1)}}},
	}}
	inNullArr := m{"SelectStmt": m{
		"targetList": []any{target(col("id"), "")},
		"fromClause": []any{rv("users", "")},
		"whereClause": m{"A_Expr": m{
			"kind":  "AEXPR_IN",
			"name":  []any{s("=")},
			"lexpr": elem,
			"rexpr": m{"List": m{"items": []any{sval("x")}}},
		}},
	}}
	r, err := Convert(tree(inNullArr), sch, Options{})
	if err != nil {
		t.Fatalf("[]qt.Null[string] subscript IN: %v", err)
	}
	if w := `Users.NullableTags.At(1).Expr().In(qt.Some[qt.Null[string]](qt.Some[string]("x")))`; !strings.Contains(norm(r.Code), w) {
		t.Errorf("[]qt.Null[string] subscript IN:\n%s\nlacks %s", r.Code, w)
	}

	// 4. Computed family expression (Lower) works in IN and COALESCE.
	lowerNick := fn("lower", col("nickname"))
	computed := m{"SelectStmt": m{
		"targetList": []any{target(coalesce2(lowerNick, sval("fallback")), "e")},
		"fromClause": []any{rv("users", "")},
		"whereClause": m{"A_Expr": m{
			"kind":  "AEXPR_IN",
			"name":  []any{s("=")},
			"lexpr": lowerNick,
			"rexpr": m{"List": m{"items": []any{sval("a"), sval("b")}}},
		}},
	}}
	r, err = Convert(tree(computed), sch, Options{})
	if err != nil {
		t.Fatalf("computed IN / COALESCE: %v", err)
	}
	for _, w := range []string{`q.Coalesce(Users.Nickname.Lower(), "fallback")`, `Users.Nickname.Lower().In(qt.Some[string]("a"), qt.Some[string]("b"))`} {
		if !strings.Contains(norm(r.Code), w) {
			t.Errorf("computed IN / COALESCE:\n%s\nlacks %s", r.Code, w)
		}
	}
}
