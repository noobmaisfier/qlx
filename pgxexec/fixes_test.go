package pgxexec_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	q "github.com/noobmaisfier/qlx"
	fx "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/pgxexec"
	"github.com/noobmaisfier/qlx/qt"
)

type rowAssign []q.Assignment

func (r rowAssign) Assignments() []q.Assignment { return r }

type countTracer struct{ n int }

func (c *countTracer) TraceQuery(ctx context.Context, _ pgxexec.QueryInfo) (context.Context, func(pgxexec.QueryResult)) {
	c.n++
	return ctx, func(pgxexec.QueryResult) {}
}

// InsertMany promises one transaction. Wrapping the pool for tracing or
// observation must not turn that into one statement per chunk.
func TestInsertManyStaysAtomicThroughWrappers(t *testing.T) {
	p := pool(t)
	ctx := context.Background()
	clean := func() { _, _ = p.Exec(ctx, "DELETE FROM users WHERE email LIKE 'zzatomic-%'") }
	clean()
	defer clean()
	rows := []q.RowAssigner{
		rowAssign{fx.Users.Email.To("zzatomic-1")},
		rowAssign{fx.Users.Email.To("zzatomic-2")},
		rowAssign{fx.Users.Email.To("zzatomic-1")}, // duplicate: the last chunk fails
	}
	tr := &countTracer{}
	var observed int
	wrapped := map[string]pgxexec.Querier{
		"pool":     p,
		"traced":   pgxexec.Traced(p, tr),
		"observed": pgxexec.Observed(p, func(context.Context, string, time.Duration, error) { observed++ }),
	}
	for name, db := range wrapped {
		clean()
		_, err := pgxexec.InsertMany(ctx, db, q.Dialect{Version: q.PG18}, q.InsertInto(fx.Users), rows, pgxexec.BulkOptions{MaxParams: 1})
		if err == nil {
			t.Fatalf("%s: expected the duplicate to fail", name)
		}
		var n int
		if err := p.QueryRow(ctx, "SELECT count(*) FROM users WHERE email LIKE 'zzatomic-%'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s: %d rows left behind by a failed InsertMany", name, n)
		}
	}
	if tr.n == 0 || observed == 0 {
		t.Errorf("statements inside the transaction were not traced (%d) or observed (%d)", tr.n, observed)
	}
}

func TestPipelineFuturesAfterFailure(t *testing.T) {
	p := pool(t)
	ctx := context.Background()

	// A server error: the later futures hold the batch error, not ErrNotRun.
	var pl pgxexec.Pipeline
	a := pgxexec.PipeOne[q.Tuple1[int32]](&pl, q.Stmt{SQL: "SELECT 1"})
	b := pgxexec.PipeOne[q.Tuple1[int32]](&pl, q.Stmt{SQL: "SELECT 1/0"})
	c := pgxexec.PipeOne[q.Tuple1[int32]](&pl, q.Stmt{SQL: "SELECT 3"})
	if err := pl.Run(ctx, p); err == nil {
		t.Fatal("expected the division error")
	}
	if _, err := a.Get(); err != nil {
		t.Errorf("a: %v", err)
	}
	if _, err := b.Get(); err == nil {
		t.Error("b should hold its error")
	}
	if _, err := c.Get(); err == nil || errors.Is(err, pgxexec.ErrNotRun) {
		t.Errorf("c: %v, want the batch error, not ErrNotRun", err)
	}

	// A client-side error (two rows for PipeOne): the server ran the rest and
	// their results are good.
	var p2 pgxexec.Pipeline
	x := pgxexec.PipeOne[q.Tuple1[int32]](&p2, q.Stmt{SQL: "SELECT 1 UNION ALL SELECT 2"})
	y := pgxexec.PipeOne[q.Tuple1[int32]](&p2, q.Stmt{SQL: "SELECT 7"})
	if err := p2.Run(ctx, p); err == nil {
		t.Fatal("expected too many rows")
	}
	if _, err := x.Get(); err == nil {
		t.Error("x should hold too many rows")
	}
	if v, err := y.Get(); err != nil || v.V1 != 7 {
		t.Errorf("y = %+v %v, want the real result 7", v, err)
	}
}

type fakeTx struct{ begins int }

func (f *fakeTx) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	f.begins++
	return nil, &pgconn.PgError{Code: "40001"}
}

// Out of attempts, InTx returns at once instead of sleeping first.
func TestInTxDoesNotSleepAfterLastAttempt(t *testing.T) {
	f := &fakeTx{}
	start := time.Now()
	err := pgxexec.InTx(context.Background(), f, pgx.TxOptions{}, pgxexec.Retry{Attempts: 2, Base: 300 * time.Millisecond, Max: 300 * time.Millisecond},
		func(context.Context, pgx.Tx) error { return nil })
	if !pgxexec.IsSerialization(err) {
		t.Fatalf("err = %v", err)
	}
	// one sleep (300-450ms) between the two attempts, none after the second
	if d := time.Since(start); d > 700*time.Millisecond {
		t.Errorf("took %v: slept after the last attempt", d)
	}
	if f.begins != 2 {
		t.Errorf("attempts = %d", f.begins)
	}
}

// When the context ends during the backoff, the error that caused the retry is
// not lost.
func TestInTxKeepsServerErrorWhenContextEnds(t *testing.T) {
	f := &fakeTx{}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := pgxexec.InTx(ctx, f, pgx.TxOptions{}, pgxexec.Retry{Attempts: 5, Base: time.Second},
		func(context.Context, pgx.Tx) error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) || !pgxexec.IsSerialization(err) {
		t.Fatalf("err = %v: want both the deadline and the serialization failure", err)
	}
}

type fakePreparerDB struct {
	names []string
}

func (f *fakePreparerDB) Prepare(_ context.Context, name, _ string) (*pgconn.StatementDescription, error) {
	for _, prev := range f.names {
		if prev == name && name != "" {
			return nil, &pgconn.PgError{Code: "42P05", Message: "prepared statement already exists"}
		}
	}
	f.names = append(f.names, name)
	return &pgconn.StatementDescription{}, nil
}

func TestPreparerUsesUnnamedStatement(t *testing.T) {
	db := &fakePreparerDB{}
	prep := pgxexec.Preparer(db)
	ctx := context.Background()
	if err := prep(ctx, "q1", "SELECT 1"); err != nil {
		t.Fatalf("first prepare: %v", err)
	}
	if err := prep(ctx, "q2", "SELECT 2"); err != nil {
		t.Fatalf("second prepare: %v", err)
	}
}

type exhaustRows struct {
	pgx.Rows
	fds       []pgconn.FieldDescription
	left      int
	closed    bool
	serverErr error
}

func (r *exhaustRows) FieldDescriptions() []pgconn.FieldDescription { return r.fds }
func (r *exhaustRows) Close()                                       { r.closed = true }
func (r *exhaustRows) Err() error {
	if !r.closed {
		return nil
	}
	return r.serverErr
}
func (r *exhaustRows) Next() bool {
	if r.left > 0 {
		r.left--
		return true
	}
	r.Close()
	return false
}

type exhaustDB struct{ rows pgx.Rows }

func (d exhaustDB) Query(context.Context, string, ...any) (pgx.Rows, error) { return d.rows, nil }
func (d exhaustDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func TestTracedRowsCompletesOnExhaustion(t *testing.T) {
	var doneCalls int
	var got pgxexec.QueryResult
	tr := tracerFunc(func(ctx context.Context, _ pgxexec.QueryInfo) (context.Context, func(pgxexec.QueryResult)) {
		return ctx, func(res pgxexec.QueryResult) {
			doneCalls++
			got = res
		}
	})
	raw := &exhaustRows{left: 2}
	db := pgxexec.Traced(exhaustDB{raw}, tr)
	rows, err := db.Query(context.Background(), "SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
	}
	if doneCalls != 1 || got.Rows != 2 {
		t.Fatalf("after exhaustion without Close: doneCalls=%d rows=%d", doneCalls, got.Rows)
	}
	rows.Close()
	if doneCalls != 1 {
		t.Fatalf("Close after exhaustion fired done %d times, want 1", doneCalls)
	}
}

func TestDuplicateFieldErrorThroughAllOnSingleColumn(t *testing.T) {
	type innerA struct{ ID int64 }
	type innerB struct{ ID int64 }
	type dupStruct struct {
		innerA
		innerB
	}
	raw := &exhaustRows{fds: []pgconn.FieldDescription{{Name: "id"}}}
	_, err := pgxexec.All[dupStruct](context.Background(), exhaustDB{raw}, q.Stmt{SQL: "SELECT 1 AS id"})
	if err == nil || !strings.Contains(err.Error(), "two struct fields") {
		t.Fatalf("want duplicate field error, got %v", err)
	}
}

func TestIsUniqueWildcard(t *testing.T) {
	err := &pgconn.PgError{Code: "23505", ConstraintName: "users_email_key"}
	if !pgxexec.IsUnique(err, "") {
		t.Error("IsUnique(err, \"\") must match any unique constraint")
	}
	if !pgxexec.IsUnique(err, "users_email_key") {
		t.Error("IsUnique(err, constraint) must match the named constraint")
	}
	if pgxexec.IsUnique(err, "other_key") {
		t.Error("IsUnique(err, other) must not match")
	}
}

type noopBatchSender struct{}

func (noopBatchSender) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	panic("SendBatch must not be called when binding fails")
}

func TestPipelineBindingErrorFailsFutures(t *testing.T) {
	id := q.NewParam[int64]()
	st, err := q.Render(q.Dialect{Version: q.PG18}, q.Select(fx.Users.ID).From(fx.Users).Where(fx.Users.ID.EqX(id)))
	if err != nil {
		t.Fatal(err)
	}
	var pl pgxexec.Pipeline
	f1 := pgxexec.PipeOne[q.Tuple1[int64]](&pl, st) // missing bind for id
	f2 := pgxexec.PipeExec(&pl, q.Stmt{SQL: "SELECT 1"})

	runErr := pl.Run(context.Background(), noopBatchSender{})
	if runErr == nil {
		t.Fatal("expected binding error from Run")
	}
	if _, err := f1.Get(); err == nil || errors.Is(err, pgxexec.ErrNotRun) {
		t.Errorf("f1.Get() = %v, want binding error (not ErrNotRun)", err)
	}
	if _, err := f2.Get(); err == nil || errors.Is(err, pgxexec.ErrNotRun) {
		t.Errorf("f2.Get() = %v, want binding error (not ErrNotRun)", err)
	}
}

func TestSingleColumnStructMappingError(t *testing.T) {
	ctx := context.Background()
	st := q.Stmt{SQL: "SELECT id FROM users"}
	oneCol := func() pgxexec.Querier {
		return exhaustDB{&exhaustRows{fds: []pgconn.FieldDescription{{Name: "id"}}}}
	}

	type two struct {
		ID    int64  `db:"id"`
		Email string `db:"email"`
	}
	if _, err := pgxexec.All[two](ctx, oneCol(), st); err == nil || !strings.Contains(err.Error(), "email") {
		t.Fatalf("missing column for field: got %v, want error naming email", err)
	}

	type other struct {
		Nope int64 `db:"nope"`
	}
	if _, err := pgxexec.All[other](ctx, oneCol(), st); err == nil || !strings.Contains(err.Error(), "id") {
		t.Fatalf("missing field for column: got %v, want error naming id", err)
	}

	// Genuine single-value structs still scan the single column directly.
	if _, err := pgxexec.All[time.Time](ctx, oneCol(), st); err != nil {
		t.Errorf("time.Time: unexpected %v", err)
	}
	if _, err := pgxexec.All[qt.Null[int64]](ctx, oneCol(), st); err != nil {
		t.Errorf("qt.Null[int64]: unexpected %v", err)
	}
	if _, err := pgxexec.All[pgtype.Array[int32]](ctx, oneCol(), st); err != nil {
		t.Errorf("pgtype.Array[int32]: unexpected %v", err)
	}
}
