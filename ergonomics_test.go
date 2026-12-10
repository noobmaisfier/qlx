package qlx_test

import (
	"errors"
	"reflect"
	"testing"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
)

func TestRowValues(t *testing.T) {
	rows := []q.RowAssigner{
		q.RowValues(
			Users.Email.To("a@example.com"),
			Users.Tier.ToOrDefault(qt.Unset[string]()),
			Users.Balance.To(10),
		),
		q.RowValues(
			Users.Email.To("b@example.com"),
			Users.Tier.ToOrDefault(qt.Of("pro")),
			Users.Balance.To(20),
		),
	}

	sql, args, err := q.SQL(q.Dialect{Version: q.PG18}, q.InsertInto(Users).Values(rows...))
	if err != nil {
		t.Fatalf("Values(RowValues): %v", err)
	}
	wantSQL := `INSERT INTO "public"."users" ("email", "tier", "balance") VALUES ($1, DEFAULT, $2), ($3, $4, $5)`
	if sql != wantSQL {
		t.Fatalf("sql = %s, want %s", sql, wantSQL)
	}
	wantArgs := []any{"a@example.com", int64(10), "b@example.com", "pro", int64(20)}
	if !reflect.DeepEqual(args, wantArgs) {
		t.Fatalf("args = %#v, want %#v", args, wantArgs)
	}

	chunks, err := q.InsertInto(Users).Returning(Users.ID).Chunks(rows, 0)
	if err != nil {
		t.Fatalf("Chunks(RowValues): %v", err)
	}
	if len(chunks) != 1 {
		t.Fatalf("len(chunks) = %d, want 1", len(chunks))
	}
	csql, cargs, err := q.SQL(q.Dialect{Version: q.PG18}, chunks[0])
	if err != nil {
		t.Fatalf("SQL(chunk): %v", err)
	}
	wantChunkSQL := wantSQL + ` RETURNING "users"."id"`
	if csql != wantChunkSQL {
		t.Fatalf("chunk sql = %s, want %s", csql, wantChunkSQL)
	}
	if !reflect.DeepEqual(cargs, wantArgs) {
		t.Fatalf("chunk args = %#v, want %#v", cargs, wantArgs)
	}

	// Empty RowValues is refused by Chunks with ErrShape.
	//qlx:ignore empty RowValues tested intentionally for ErrShape
	if _, err := q.InsertInto(Users).Chunks([]q.RowAssigner{q.RowValues()}, 0); !errors.Is(err, q.ErrShape) {
		t.Fatalf("empty RowValues error = %v, want ErrShape", err)
	}
}

func TestCols(t *testing.T) {
	cols := q.Cols(Users.ID, Users.Email, Users.Nickname.As("nick"))
	if cols.Len() != 3 {
		t.Fatalf("Len = %d, want 3", cols.Len())
	}

	selSQL, _, err := q.SQL(q.Dialect{Version: q.PG18}, q.Select(cols.Select()...).From(Users))
	if err != nil {
		t.Fatalf("Select(cols): %v", err)
	}
	wantSel := `SELECT "users"."id", "users"."email", "users"."nickname" AS "nick" FROM "public"."users"`
	if selSQL != wantSel {
		t.Fatalf("selSQL = %s, want %s", selSQL, wantSel)
	}

	insSQL, _, err := q.SQL(q.Dialect{Version: q.PG18},
		q.InsertInto(Users).Row(Users.Email.To("a@example.com")).Returning(cols.Returning()...))
	if err != nil {
		t.Fatalf("Returning(cols): %v", err)
	}
	wantIns := `INSERT INTO "public"."users" ("email") VALUES ($1) RETURNING "users"."id", "users"."email", "users"."nickname" AS "nick"`
	if insSQL != wantIns {
		t.Fatalf("insSQL = %s, want %s", insSQL, wantIns)
	}

	// Appending to the returned slice must not mutate the ColList backing array.
	_ = append(cols.Select(), Users.Tier)
	_ = append(cols.Returning(), Users.Tier)
	if cols.Len() != 3 {
		t.Fatalf("ColList mutated: Len = %d", cols.Len())
	}

	// Nil item surfaces as ErrShape during render.
	bad := q.Cols(Users.ID, nil)
	if _, _, err := q.SQL(q.Dialect{Version: q.PG18}, q.Select(bad.Select()...).From(Users)); !errors.Is(err, q.ErrShape) {
		t.Fatalf("nil item in Select error = %v, want ErrShape", err)
	}
	if _, _, err := q.SQL(q.Dialect{Version: q.PG18}, q.InsertInto(Users).Row(Users.Email.To("a")).Returning(bad.Returning()...)); !errors.Is(err, q.ErrShape) {
		t.Fatalf("nil item in Returning error = %v, want ErrShape", err)
	}
}

func TestSelectExists(t *testing.T) {
	sql, args, err := q.SQL(q.Dialect{Version: q.PG18},
		q.SelectExists(Users, Users.ID.Eq(42), Users.Tier.Eq("pro")))
	if err != nil {
		t.Fatalf("SelectExists: %v", err)
	}
	wantSQL := `SELECT EXISTS (SELECT 1 FROM "public"."users" WHERE "users"."id" = $1 AND "users"."tier" = $2)`
	if sql != wantSQL {
		t.Fatalf("sql = %s, want %s", sql, wantSQL)
	}
	if !reflect.DeepEqual(args, []any{int64(42), "pro"}) {
		t.Fatalf("args = %#v, want [42 pro]", args)
	}

	// Absent optional predicate drops WHERE cleanly.
	sql2, args2, err := q.SQL(q.Dialect{Version: q.PG18},
		q.SelectExists(Users, Users.Tier.EqIf(qt.Unset[string]())))
	if err != nil {
		t.Fatalf("SelectExists no where: %v", err)
	}
	if sql2 != `SELECT EXISTS (SELECT 1 FROM "public"."users")` || len(args2) != 0 {
		t.Fatalf("got %s %#v", sql2, args2)
	}

	// Nil FromItem fails with ErrShape.
	if _, _, err := q.SQL(q.Dialect{Version: q.PG18}, q.SelectExists(nil)); !errors.Is(err, q.ErrShape) {
		t.Fatalf("SelectExists(nil) error = %v, want ErrShape", err)
	}

	// Out-of-scope column fails with ErrScope.
	//qlx:ignore out-of-scope column tested intentionally for ErrScope
	if _, _, err := q.SQL(q.Dialect{Version: q.PG18}, q.SelectExists(Users, Orders.ID.Eq(1))); !errors.Is(err, q.ErrScope) {
		t.Fatalf("SelectExists wrong table error = %v, want ErrScope", err)
	}
}
