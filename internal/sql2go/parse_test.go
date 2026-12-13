//go:build sql2go

package sql2go

import (
	"errors"
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx/internal/codegen"
)

// These tests go through the real PostgreSQL parser (libpg_query), so they
// catch every mismatch between the parse-tree shapes the emitter expects and
// the ones the parser produces: the hand-built trees of emit_test.go cannot.
// Run: go test -tags sql2go ./internal/sql2go/

func fromSQL(t *testing.T, sql string) (*Result, error) {
	t.Helper()
	return FromSQL(sql, schema(), Options{})
}

func TestRealParserConversions(t *testing.T) {
	cases := []struct{ name, sql, want string }{
		{"select", `SELECT id FROM users WHERE id = 1`,
			`stmt := q.Select(Users.ID). From(Users). Where(Users.ID.Eq(1))`},
		{"insert returning", `INSERT INTO users (email, tier) VALUES ('a', 'pro') RETURNING id`,
			`stmt := q.InsertInto(Users). Row(Users.Email.To("a"), Users.Tier.To("pro")). Returning(Users.ID)`},
		{"multi-row insert", `INSERT INTO users (email, tier) VALUES ('a', 'x'), ('b', 'y')`,
			`stmt := q.InsertInto(Users). Row(Users.Email.To("a"), Users.Tier.To("x")). Row(Users.Email.To("b"), Users.Tier.To("y"))`},
		{"update", `UPDATE users SET balance = balance + 5 WHERE id = 7`,
			`stmt := q.Update(Users). Set(Users.Balance.ToX(Users.Balance.Add(5))). Where(Users.ID.Eq(7))`},
		{"update to null", `UPDATE users SET nickname = NULL WHERE id = 1`,
			`stmt := q.Update(Users). Set(Users.Nickname.To(qt.None[string]())). Where(Users.ID.Eq(1))`},
		{"delete", `DELETE FROM orders WHERE id = 1`,
			`stmt := q.DeleteFrom(Orders). Where(Orders.ID.Eq(1))`},
		{"delete with alias", `DELETE FROM orders o WHERE o.id = 1`,
			`o := Orders.As("o") stmt := q.DeleteFrom(o). Where(o.ID.Eq(1))`},
		{"upsert", `INSERT INTO users (email, tier) VALUES ('a', 'pro') ON CONFLICT (email) DO UPDATE SET tier = excluded.tier RETURNING id`,
			`stmt := q.InsertInto(Users). Row(Users.Email.To("a"), Users.Tier.To("pro")). OnConflict(Users.Email). DoUpdate(Users.Tier.ToX(Users.Tier.Excluded())). Returning(Users.ID)`},
		{"do nothing", `INSERT INTO users (email) VALUES ('a') ON CONFLICT DO NOTHING`,
			`stmt := q.InsertInto(Users). Row(Users.Email.To("a")). OnConflict(). DoNothing()`},
		{"join group having order limit", `SELECT u.id, u.email, count(o.id) AS order_count
			FROM users u LEFT JOIN orders o ON o.user_id = u.id
			WHERE u.tier = 'pro' AND u.nickname IS NOT NULL
			GROUP BY u.id HAVING count(o.id) > 5
			ORDER BY u.created_at DESC NULLS LAST LIMIT 50`,
			`u := Users.As("u") o := Orders.As("o") stmt := q.Select(u.ID, u.Email, q.Count(o.ID).As("order_count")). From(u). LeftJoin(o).On(o.UserID.EqX(u.ID)). Where(u.Tier.Eq("pro"), u.Nickname.IsNotNull()). GroupBy(u.ID). Having(q.Count(o.ID).Gt(5)). OrderBy(u.CreatedAt.Desc().NullsLast()). Limit(50)`},
		{"predicates", `SELECT id FROM users WHERE id IN (1, 2, 3) AND email NOT LIKE '%@x.io' AND balance BETWEEN 1 AND 9 AND NOT (tier = 'a' OR tier = 'b')`,
			`stmt := q.Select(Users.ID). From(Users). Where(Users.ID.In(1, 2, 3), q.Not(Users.Email.Like("%@x.io")), Users.Balance.Between(1, 9), q.Not(q.Or(Users.Tier.Eq("a"), Users.Tier.Eq("b"))))`},
		{"negative literal and zero", `SELECT id FROM users WHERE balance > -5 AND id <> 0`,
			`stmt := q.Select(Users.ID). From(Users). Where(Users.Balance.Gt(-5), Users.ID.Ne(0))`},
		{"exists", `SELECT u.id FROM users u WHERE EXISTS (SELECT 1 FROM orders o WHERE o.user_id = u.id)`,
			`u := Users.As("u") o := Orders.As("o") stmt := q.Select(u.ID). From(u). Where(q.Exists(q.Select(o.ID). From(o). Where(o.UserID.EqX(u.ID))))`},
		{"star", `SELECT * FROM orders`,
			`stmt := q.Select(Orders.ID, Orders.UserID, Orders.Total, Orders.Status). From(Orders)`},
		{"distinct limit offset", `SELECT DISTINCT tier FROM users ORDER BY tier LIMIT 10 OFFSET 20`,
			`stmt := q.Select(Users.Tier). Distinct(). From(Users). OrderBy(Users.Tier.Asc()). Limit(10). Offset(20)`},
		{"for update skip locked", `SELECT id FROM users WHERE id = 1 FOR UPDATE SKIP LOCKED`,
			`stmt := q.Select(Users.ID). From(Users). Where(Users.ID.Eq(1)). ForUpdate(). SkipLocked()`},
	}
	for _, c := range cases {
		r, err := fromSQL(t, c.sql)
		if err != nil {
			js, _ := ParseToJSON(c.sql)
			t.Errorf("%s: %v\ntree: %s", c.name, err, js)
			continue
		}
		if got := norm(r.Code); got != c.want {
			js, _ := ParseToJSON(c.sql)
			t.Errorf("%s:\n got  %s\n want %s\ntree: %s", c.name, got, c.want, js)
		}
	}
}

func TestRealParserDeleteWithoutWhereWarns(t *testing.T) {
	r, err := fromSQL(t, `DELETE FROM orders`)
	if err != nil || norm(r.Code) != `stmt := q.DeleteFrom(Orders). All()` || len(r.Warnings) != 1 {
		t.Fatalf("%v %v %v", err, r, r.Warnings)
	}
}

// ONLY and subscripted assignments are emitted on real trees too: the
// parser omits "inh" for ONLY and puts the subscript in the ResTarget's
// indirection list.
func TestRealParserOnlyAndSubscript(t *testing.T) {
	names := schema()
	names[0].Columns = append(names[0].Columns,
		codegen.ColumnName{SQL: "tags", Field: "Tags", Family: "array", GoType: "[]string", Nullable: true})
	conv := func(sql string) (*Result, error) { return FromSQL(sql, names, Options{}) }
	for _, tc := range []struct{ sql, want string }{
		{`SELECT id FROM ONLY users`, `From(Users.Only())`},
		{`UPDATE ONLY users SET email = 'x' WHERE id = 1`, `Update(Users.Only())`},
		{`DELETE FROM ONLY users WHERE id = 1`, `DeleteFrom(Users.Only())`},
		{`UPDATE users SET tags[1] = 'x' WHERE id = 1`, `Users.Tags.At(1).To("x")`},
		{`UPDATE users SET tags[1] = NULL WHERE id = 1`, `Users.Tags.At(1).ToNull()`},
		{`UPDATE users SET tags[1:2] = tags WHERE id = 1`, `Users.Tags.Slice(1, 2).ToX(Users.Tags)`},
		{`SELECT CASE WHEN balance > 3 THEN email ELSE tier END FROM users`, `q.Case[string]().WhenX(Users.Balance.Gt(3), Users.Email).ElseX(Users.Tier)`},
		{`SELECT tags[1] FROM users`, `Users.Tags.At(1).Expr()`},
		{`SELECT tags[1:2] FROM users`, `Users.Tags.Slice(1, 2).Expr()`},
		{`SELECT CAST(balance AS int8) FROM users`, `q.Cast(Users.Balance, q.PgInt8)`},
		{`SELECT id FROM users u WHERE id = 1 FOR UPDATE OF u`, `Of(u)`},
	} {
		r, err := conv(tc.sql)
		if err != nil {
			t.Errorf("%s: %v", tc.sql, err)
			continue
		}
		if !strings.Contains(r.Code, tc.want) {
			t.Errorf("%s:\n%s\nlacks %s", tc.sql, r.Code, tc.want)
		}
	}
	// A subscript on a non-array column is not convertible.
	if _, err := conv(`UPDATE users SET email[1] = 'x' WHERE id = 1`); err == nil {
		t.Error("a subscript on a text column was converted")
	}
	// A CAST with a type modifier is not convertible (its length is meaning).
	if _, err := conv(`SELECT CAST(email AS varchar(10)) FROM users`); err == nil {
		t.Error("a typmod cast was converted")
	}
}

// A schema-qualified column resolving in an outer scope is refused when an
// inner table of the same name would capture the rendered t.id.
func TestRealParserSchemaQualifiedShadowed(t *testing.T) {
	names := []codegen.TableName{
		{Schema: "public", SQL: "t", Symbol: "T", Columns: []codegen.ColumnName{
			{SQL: "id", Field: "ID", Family: "num", GoType: "int64"}}},
		{Schema: "other", SQL: "t", Symbol: "OtherT", Columns: []codegen.ColumnName{
			{SQL: "id", Field: "ID", Family: "num", GoType: "int64"}}},
	}
	_, err := FromSQL(`SELECT id FROM public.t WHERE EXISTS (SELECT 1 FROM other.t WHERE public.t.id = 1)`, names, Options{})
	var u *Unsupported
	if !errors.As(err, &u) {
		t.Fatalf("shadowed reference: got %v, want an Unsupported", err)
	}
	r, err := FromSQL(`SELECT id FROM public.t WHERE EXISTS (SELECT 1 FROM other.t y WHERE public.t.id = 1)`, names, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Code, "T.ID.Eq(1)") {
		t.Fatalf("aliased inner table:\n%s", r.Code)
	}
}

func TestRealParserErrorsCarryPositions(t *testing.T) {
	_, err := fromSQL(t, "SELECT id\nFROM users\nWHERE zzz = 1")
	if err == nil || !strings.HasPrefix(err.Error(), "3:7:") {
		t.Fatalf("want a 3:7 position, got %v", err)
	}
	if _, err := fromSQL(t, "SELECT FROM WHERE"); err == nil {
		t.Fatal("a syntax error must be reported by the parser")
	}
}
