package qlx_test

import (
	"errors"
	"strings"
	"testing"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
)

// Columns names the target list of INSERT ... SELECT. With Row, Values or
// DefaultValues the columns are named by the rows themselves, so the list
// would otherwise be silently ignored.
func TestInsertColumnsOnlyForFromQuery(t *testing.T) {
	d := q.Dialect{Version: q.PG19}
	// A table with no required column, so DefaultValues would otherwise render.
	bare := q.TableRef{Schema: "public", Name: "users"}
	bad := map[string]q.Statement{
		"Row":           q.InsertInto(Users).Columns(Users.Email).Row(Users.Email.To("a@b.c")),
		"Values":        q.InsertInto(Users).Columns(Users.Email).Values(q.RowValues(Users.Email.To("a@b.c"))),
		"DefaultValues": q.InsertInto(bare).Columns(q.NewNumCol[int64](bare, "id")).DefaultValues(),
	}
	for name, st := range bad {
		if _, err := q.Render(d, st); !errors.Is(err, q.ErrShape) {
			t.Errorf("%s: want ErrShape, got %v", name, err)
		}
	}

	sql, _, err := q.SQL(d, q.InsertInto(Users).Columns(Users.Email).FromQuery(q.Select(Users.Email).From(Users)))
	if err != nil {
		t.Fatalf("FromQuery: %v", err)
	}
	if !strings.Contains(sql, `INSERT INTO "public"."users" ("email") SELECT`) {
		t.Errorf("FromQuery SQL: %s", sql)
	}
}
