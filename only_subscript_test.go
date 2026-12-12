package qlx_test

import (
	"errors"
	"strings"
	"testing"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
)

var (
	docs = q.TableRef{Name: "docs", PK: []string{"id"}}
	doc  = q.NewNumCol[int64](docs, "id")
	tags = q.NewArrayCol[string](docs, "tags")
	nums = q.NewArrayCol[qt.Null[int32]](docs, "nums")
)

// ONLY is part of the relation reference, and the scope key stays the table so
// its columns still resolve.
func TestOnlyRendersWherePostgreSQLAcceptsIt(t *testing.T) {
	d := q.Dialect{Version: q.PG18}
	cases := []struct {
		name string
		st   q.Statement
		want string
	}{
		{"from", q.Select(Users.ID).From(Users.Only()), `FROM ONLY "public"."users"`},
		{"from aliased", q.Select(Users.As("u").ID).From(Users.As("u").Only()), `FROM ONLY "public"."users" AS "u"`},
		{"join", q.Select(Users.ID).From(Users).Join(Orders.Only()).On(Orders.UserID.EqX(Users.ID)), `JOIN ONLY "public"."orders"`},
		{"update", q.Update(Users.Only()).Set(Users.Email.To("x")).Where(Users.ID.Eq(1)), `UPDATE ONLY "public"."users"`},
		{"delete", q.DeleteFrom(Users.Only()).Where(Users.ID.Eq(1)), `DELETE FROM ONLY "public"."users"`},
		{"merge", q.Merge(Users.Only()).Using(Orders).On(Orders.UserID.EqX(Users.ID)).WhenMatched().ThenDelete(), `MERGE INTO ONLY "public"."users"`},
		{"lock", q.LockTable(q.LockShare, false, Users.Only()), `LOCK TABLE ONLY "public"."users"`},
		{"tablesample", q.Select(Users.ID).From(Users.Only().TableSample(q.System(10))), `FROM ONLY "public"."users" TABLESAMPLE SYSTEM`},
		{"tablesample aliased", q.Select(Users.As("u").ID).From(Users.As("u").Only().TableSample(q.System(10))), `FROM ONLY "public"."users" AS "u" TABLESAMPLE SYSTEM`},
	}
	for _, c := range cases {
		sql, _, err := q.SQL(d, c.st)
		if err != nil || !strings.Contains(sql, c.want) {
			t.Errorf("%s: %q %v, want %q", c.name, sql, err, c.want)
		}
	}
}

// The statements whose grammar has no ONLY refuse it instead of writing it
// (COPY, INSERT) or dropping it.
func TestOnlyRefusedWherePostgreSQLDoesNotAcceptIt(t *testing.T) {
	d := q.Dialect{Version: q.PG18}
	for _, st := range []q.Statement{
		q.InsertInto(Users.Only()).Row(Users.Email.To("x")),
		q.CopyIn(Users.Only()),
		q.CopyTableOut(Users.Only()),
		q.Cluster(Users.Only(), "users_pkey"),
		q.Grant(q.PrivSelect).OnTables(Users.Only()).To(q.PublicRole),
		q.Vacuum(nil, q.Target(Users.Only())),
		q.Truncate(Users.Only()),
		q.Select(Users.ID).From(Users).ForUpdate().Of(Users.Only()),
	} {
		if _, err := q.Render(d, st); !errors.Is(err, q.ErrShape) {
			t.Errorf("%T: got %v, want ErrShape", st, err)
		}
	}
}

func TestSubscriptAssignments(t *testing.T) {
	d := q.Dialect{Version: q.PG18}

	sql, args, err := q.SQL(d, q.Update(docs).Set(tags.At(2).To("x")).Where(doc.Eq(1)))
	if err != nil {
		t.Fatal(err)
	}
	if want := `UPDATE "docs" SET "tags"[$1::int4] = $2 WHERE "docs"."id" = $3`; sql != want {
		t.Errorf("sql = %q, want %q", sql, want)
	}
	if len(args) != 3 || args[0] != int32(2) || args[1] != "x" || args[2] != int64(1) {
		t.Errorf("args = %v", args)
	}

	sql, _, err = q.SQL(d, q.Update(docs).Set(nums.At(1).ToNull()).Where(doc.Eq(1)))
	if err != nil || !strings.Contains(sql, `"nums"[$1::int4] = NULL`) {
		t.Errorf("element NULL: %q %v", sql, err)
	}

	sql, _, err = q.SQL(d, q.Update(docs).Set(tags.Slice(1, 2).To([]string{"a", "b"})).Where(doc.Eq(1)))
	if err != nil || !strings.Contains(sql, `"tags"[$1::int4:$2::int4] = $3`) {
		t.Errorf("slice: %q %v", sql, err)
	}

	// Several assignments to elements of one column are allowed; mixing an
	// element and the whole column, or assigning the column twice, is not.
	if _, err := q.Render(d, q.Update(docs).Set(tags.At(1).To("a"), tags.At(2).To("b")).Where(doc.Eq(1))); err != nil {
		t.Errorf("two elements: %v", err)
	}
	for name, st := range map[string]q.Statement{
		"element then whole": q.Update(docs).Set(tags.At(1).To("a"), tags.To([]string{"b"})).Where(doc.Eq(1)),
		"whole then element": q.Update(docs).Set(tags.To([]string{"b"}), tags.At(1).To("a")).Where(doc.Eq(1)),
		"whole twice":        q.Update(docs).Set(tags.To([]string{"a"}), tags.To([]string{"b"})).Where(doc.Eq(1)),
		"insert row":         q.InsertInto(docs).Row(tags.At(1).To("a")),
	} {
		if _, err := q.Render(d, st); !errors.Is(err, q.ErrShape) {
			t.Errorf("%s: got %v, want ErrShape", name, err)
		}
	}

	// ToIf drops the element assignment when the option is unset.
	if sql, _, err := q.SQL(d, q.Update(docs).Set(tags.At(1).ToIf(qt.Of("x"))).Where(doc.Eq(1))); err != nil || !strings.Contains(sql, `"tags"[$1::int4] = $2`) {
		t.Errorf("ToIf set: %q %v", sql, err)
	}
	if _, err := q.Render(d, q.Update(docs).Set(tags.At(1).ToIf(qt.Unset[string]())).Where(doc.Eq(1))); !errors.Is(err, q.ErrShape) {
		t.Errorf("ToIf unset leaves no assignment: got %v, want ErrShape", err)
	}

	// Element and slice expressions, and a slice set conditionally.
	label := q.NewTextCol[string](docs, "label")
	if sql, _, err := q.SQL(d, q.Update(docs).Set(tags.At(1).ToX(label)).Where(doc.Eq(1))); err != nil || !strings.Contains(sql, `"tags"[$1::int4] = "docs"."label"`) {
		t.Errorf("element ToX: %q %v", sql, err)
	}
	if sql, _, err := q.SQL(d, q.Update(docs).Set(tags.Slice(1, 2).ToX(tags)).Where(doc.Eq(1))); err != nil || !strings.Contains(sql, `"tags"[$1::int4:$2::int4] = "docs"."tags"`) {
		t.Errorf("slice ToX: %q %v", sql, err)
	}
	if sql, _, err := q.SQL(d, q.Update(docs).Set(tags.Slice(1, 2).ToIf(qt.Of([]string{"a"}))).Where(doc.Eq(1))); err != nil || !strings.Contains(sql, `"tags"[$1::int4:$2::int4] = $3`) {
		t.Errorf("slice ToIf set: %q %v", sql, err)
	}
	// A nil slice is SQL NULL, which PostgreSQL ignores for a slice
	// assignment: refused rather than silently doing nothing.
	if _, err := q.Render(d, q.Update(docs).Set(tags.Slice(1, 2).To(nil)).Where(doc.Eq(1))); !errors.Is(err, q.ErrShape) {
		t.Errorf("slice To(nil): got %v, want ErrShape", err)
	}

	// The other assignment lists accept it too.
	conflict := q.InsertInto(docs).Row(doc.To(1), tags.To([]string{"a"})).
		OnConflict(doc).DoUpdate(tags.At(1).To("b"))
	if sql, _, err := q.SQL(d, conflict); err != nil || !strings.Contains(sql, `DO UPDATE SET "tags"[$3::int4] = $4`) {
		t.Errorf("on conflict: %q %v", sql, err)
	}
	merged := q.Merge(docs).Using(q.Subquery(q.Select(doc).From(docs), "s")).On(doc.EqX(doc)).
		WhenMatched().ThenUpdate(tags.At(1).To("b"))
	if sql, _, err := q.SQL(d, merged); err != nil || !strings.Contains(sql, `UPDATE SET "tags"[$1::int4] = $2`) {
		t.Errorf("merge: %q %v", sql, err)
	}
}

// Reading an element or a slice: a qualified subscript in value position.
// The element is NULL when the array is NULL or the subscript is out of
// range, hence the qt.Null[E] type; a slice reads as the array itself.
func TestSubscriptReads(t *testing.T) {
	d := q.Dialect{Version: q.PG18}

	sql, args, err := q.SQL(d, q.Select(tags.At(2).Expr()).From(docs))
	if err != nil {
		t.Fatal(err)
	}
	if want := `SELECT "docs"."tags"[$1::int4] FROM "docs"`; sql != want {
		t.Errorf("element Expr: sql = %q, want %q", sql, want)
	}
	if len(args) != 1 || args[0] != int32(2) {
		t.Errorf("element Expr: args = %v, want [2]", args)
	}
	// The element itself is selectable and a usable operand.
	if sql, _, err := q.SQL(d, q.Select(tags.At(2)).From(docs)); err != nil || !strings.Contains(sql, `"docs"."tags"[$1::int4]`) {
		t.Errorf("element selectable: %q %v", sql, err)
	}
	nick := q.NewTextCol[qt.Null[string]](docs, "nick")
	if sql, _, err := q.SQL(d, q.Update(docs).Set(nick.ToX(tags.At(1))).Where(doc.Eq(1))); err != nil || !strings.Contains(sql, `"nick" = "docs"."tags"[$1::int4]`) {
		t.Errorf("element as operand: %q %v", sql, err)
	}
	if sql, _, err := q.SQL(d, q.Select(doc).From(docs).Where(tags.At(1).Expr().Eq(qt.Some("x")))); err != nil || !strings.Contains(sql, `"docs"."tags"[$1::int4] = $2`) {
		t.Errorf("element in WHERE: %q %v", sql, err)
	}
	// Slice read.
	if sql, args, err := q.SQL(d, q.Select(tags.Slice(1, 2).Expr()).From(docs)); err != nil || !strings.Contains(sql, `"docs"."tags"[$1::int4:$2::int4]`) || len(args) != 2 {
		t.Errorf("slice Expr: %q %v %v", sql, args, err)
	}
	// The grouping probe sees the subscripted column like a plain column.
	label := q.NewTextCol[string](docs, "label")
	if _, err := q.Render(d, q.Select(tags.At(1).Expr(), q.CountAll().As("c")).From(docs).GroupBy(tags)); err != nil {
		t.Errorf("element grouped by its column: %v", err)
	}
	if _, err := q.Render(d, q.Select(tags.At(1).Expr(), q.CountAll().As("c")).From(docs).GroupBy(label)); !errors.Is(err, q.ErrShape) {
		t.Errorf("element grouped by another column: got %v, want ErrShape", err)
	}
	// Out of scope is refused like any column reference.
	if _, err := q.Render(d, q.Select(tags.At(1).Expr()).From(q.TableRef{Name: "other"})); !errors.Is(err, q.ErrScope) {
		t.Errorf("element out of scope: got %v, want ErrScope", err)
	}
	// Zero values fail with ErrShape, never a panic.
	var zeroElem q.ArrayElem[string]
	if _, err := q.Render(d, q.Select(zeroElem.Expr()).From(docs)); !errors.Is(err, q.ErrShape) {
		t.Errorf("zero element read: got %v, want ErrShape", err)
	}
	var zeroSlice q.ArraySlice[string]
	if _, err := q.Render(d, q.Select(zeroSlice.Expr()).From(docs)); !errors.Is(err, q.ErrShape) {
		t.Errorf("zero slice read: got %v, want ErrShape", err)
	}
}
