package pgxexec_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/noobmaisfier/qlx"
	"github.com/noobmaisfier/qlx/pgxexec"
)

type realErrRows struct {
	pgx.Rows
	fds    []pgconn.FieldDescription
	err    error
	closed bool
}

func (r *realErrRows) FieldDescriptions() []pgconn.FieldDescription { return r.fds }
func (r *realErrRows) Close()                                       { r.closed = true }
func (r *realErrRows) Err() error {
	if !r.closed {
		return nil
	}
	return r.err
}

type realErrQuerier struct {
	newRows func() pgx.Rows
}

func (q realErrQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return q.newRows(), nil
}

func (q realErrQuerier) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func TestRealErrSurfacesServerErrorOnEmptyRowDescription(t *testing.T) {
	ctx := context.Background()
	st := qlx.Stmt{SQL: "INSERT INTO users VALUES ($1) RETURNING id"}
	pgErr := &pgconn.PgError{Code: "23505", Message: "duplicate key value"}
	db := realErrQuerier{newRows: func() pgx.Rows { return &realErrRows{err: pgErr} }}

	type row struct {
		ID string `db:"id"`
	}

	assertPG := func(name string, err error) {
		t.Helper()
		var got *pgconn.PgError
		if !errors.As(err, &got) || got.Code != "23505" {
			t.Fatalf("%s: got %v, want *pgconn.PgError with code 23505", name, err)
		}
	}

	_, err := pgxexec.All[row](ctx, db, st)
	assertPG("All", err)

	_, err = pgxexec.One[row](ctx, db, st)
	assertPG("One(struct)", err)

	_, err = pgxexec.One[string](ctx, db, st)
	assertPG("One(scalar)", err)

	_, err = pgxexec.Maybe[row](ctx, db, st)
	assertPG("Maybe", err)

	var eachErr error
	for _, err := range pgxexec.Each[row](ctx, db, st) {
		eachErr = err
	}
	assertPG("Each", eachErr)

	// When the server reported no error, the mapping error itself must still surface.
	noServerErr := realErrQuerier{newRows: func() pgx.Rows { return &realErrRows{} }}
	if _, err := pgxexec.One[row](ctx, noServerErr, st); err == nil {
		t.Fatal("expected mapping error when rows.Err() is nil")
	}
}
