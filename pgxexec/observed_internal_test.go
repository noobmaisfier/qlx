package pgxexec

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakeErrRows struct {
	pgx.Rows
	err    error
	closed bool
}

func (f *fakeErrRows) Next() bool { return false }
func (f *fakeErrRows) Close()     { f.closed = true }
func (f *fakeErrRows) Err() error { return f.err }

type fakeStreamQuerier struct {
	rows pgx.Rows
}

func (f fakeStreamQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return f.rows, nil
}
func (fakeStreamQuerier) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (fakeStreamQuerier) QueryRow(context.Context, string, ...any) pgx.Row { return nil }

func TestObservedQueryReportsRowsErrOnClose(t *testing.T) {
	wantErr := errors.New("division by zero on row 2")
	fr := &fakeErrRows{err: wantErr}
	called := 0
	var gotErr error
	ob := Observed(fakeStreamQuerier{rows: fr}, func(_ context.Context, _ string, _ time.Duration, err error) {
		called++
		gotErr = err
	})
	rows, err := ob.Query(context.Background(), "SELECT 1/x")
	if err != nil {
		t.Fatalf("unexpected Query error: %v", err)
	}
	if called != 0 {
		t.Fatalf("observer called before rows closed (called=%d)", called)
	}
	rows.Next()
	rows.Close()
	if called != 1 {
		t.Fatalf("observer called %d times, want 1", called)
	}
	if !errors.Is(gotErr, wantErr) {
		t.Fatalf("got observer err=%v, want %v", gotErr, wantErr)
	}
}

func TestRefusedScanNullIntoNonNullableErrors(t *testing.T) {
	rs := refusedScan{oid: 790} // money
	s := "keep"
	if err := rs.Scan(nil, &s); err == nil {
		t.Fatal("expected error scanning NULL into non-nullable *string")
	}
	if s != "keep" {
		t.Fatalf("non-nullable destination mutated: %q", s)
	}
	p := &s
	if err := rs.Scan(nil, &p); err != nil {
		t.Fatalf("unexpected error scanning NULL into **string: %v", err)
	}
	if p != nil {
		t.Fatalf("expected nil pointer, got %v", p)
	}
}
