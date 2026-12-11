package pgxexec_test

import (
	"context"
	"errors"
	"net/url"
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

	// qt.JSONB[struct{ V string }] when SQL column is named "v" must still use JSONB.Scan.
	type doc struct{ V string }
	jrows := &exhaustRows{fds: []pgconn.FieldDescription{{Name: "v"}}}
	if _, err := pgxexec.All[qt.JSONB[doc]](ctx, exhaustDB{jrows}, q.Stmt{SQL: "SELECT '{}'::jsonb AS v"}); err != nil {
		t.Errorf("JSONB single-col named v: unexpected %v", err)
	}

	// All-ignored struct must fail with a field mapping error, not fall back to modeScalar.
	type allIgnored struct {
		Skip int64 `db:"-"`
	}
	if _, err := pgxexec.All[allIgnored](ctx, oneCol(), st); err == nil || !strings.Contains(err.Error(), "has no field for column") {
		t.Errorf("allIgnored struct: got %v, want missing field error", err)
	}
}

func TestHardeningPgxexec(t *testing.T) {
	ctx := context.Background()

	// Pipeline refuses queuing after Run.
	var pl pgxexec.Pipeline
	f1 := pgxexec.PipeExec(&pl, q.Stmt{SQL: "SELECT 1"})
	_ = f1
	_ = pl.Run(ctx, noopBatchSenderErr{})
	fAfter := pgxexec.PipeExec(&pl, q.Stmt{SQL: "SELECT 1"})
	if _, err := fAfter.Get(); err == nil {
		t.Error("queuing after Pipeline.Run must return an error on Future.Get")
	}
}

type noopBatchSenderErr struct{}

func (noopBatchSenderErr) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return errBatchResults{}
}

type errBatchResults struct{ pgx.BatchResults }

func (errBatchResults) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, nil }
func (errBatchResults) Query() (pgx.Rows, error)         { return &exhaustRows{}, nil }
func (errBatchResults) QueryRow() pgx.Row                { return nil }
func (errBatchResults) Close() error                     { return nil }

func TestVerifyRowAndConnectHardening(t *testing.T) {
	p := pool(t)
	ctx := context.Background()

	inRollbackTx(t, p, func(ctx context.Context, tx pgx.Tx) {
		type doc struct{ V string }
		gotJ, err := pgxexec.One[qt.JSONB[doc]](ctx, tx, render(t, q.Select(q.Val(qt.JSONOf(doc{V: "ok"})).As("v"))))
		if err != nil || gotJ.V.V != "ok" {
			t.Fatalf("JSONB real-PG scan named v: %+v (%v)", gotJ, err)
		}
		// VerifyRow unwraps arrayGuardPlan/rangeScanPlan so incompatible targets fail.
		stText := render(t, q.Select(q.Val("hello").As("s")))
		if err := pgxexec.VerifyRow[[]int32](ctx, tx, stText); err == nil {
			t.Error("VerifyRow[[]int32] on text column must fail")
		}
		if err := pgxexec.VerifyRow[qt.Range[int32]](ctx, tx, stText); err == nil {
			t.Error("VerifyRow[qt.Range[int32]] on text column must fail")
		}

		// VerifyRow catches nullable column scanned into non-null qt types (like qt.Date).
		if _, err := tx.Exec(ctx, "CREATE TEMP TABLE vr_dates (d date) ON COMMIT DROP"); err != nil {
			t.Fatal(err)
		}
		dTbl := q.TableRef{Name: "vr_dates"}
		dCol := q.NewDateCol[qt.Date](dTbl, "d")
		stDate := render(t, q.Select(dCol).From(dTbl))
		if err := pgxexec.VerifyRow[qt.Date](ctx, tx, stDate); err == nil {
			t.Error("VerifyRow[qt.Date] on nullable date column must fail")
		}
		if err := pgxexec.VerifyRow[qt.Null[qt.Date]](ctx, tx, stDate); err != nil {
			t.Errorf("VerifyRow[qt.Null[qt.Date]]: %v", err)
		}

		// VerifyRow resolves user enum arrays via loadTypesInto.
		if _, err := tx.Exec(ctx, "CREATE TYPE vr_mood AS ENUM ('sad', 'ok')"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "CREATE TEMP TABLE vr_moods (ms vr_mood[] NOT NULL) ON COMMIT DROP"); err != nil {
			t.Fatal(err)
		}
		mTbl := q.TableRef{Name: "vr_moods"}
		mCol := q.NewArrayCol[string](mTbl, "ms")
		if err := pgxexec.VerifyRow[[]string](ctx, tx, render(t, q.Select(mCol).From(mTbl))); err != nil {
			t.Errorf("VerifyRow[[]string] on custom enum array: %v", err)
		}

		// WithSavepoint recovers transaction after panic inside fn.
		func() {
			defer func() { _ = recover() }()
			_ = pgxexec.WithSavepoint(ctx, tx, "sp_panic", func(context.Context) error {
				panic("boom")
			})
		}()
		var one int
		if err := tx.QueryRow(ctx, "SELECT 1").Scan(&one); err != nil || one != 1 {
			t.Fatalf("outer tx broken after savepoint panic: %v", err)
		}
	})

	// ListenChan closes immediately on 0 channels.
	ch := pgxexec.ListenChan(ctx, p, pgxexec.ListenOptions{})
	if _, ok := <-ch; ok {
		t.Error("ListenChan with 0 channels must close immediately")
	}

	// Client.RunPipeline flows through Tracer.
	tr := &countTracer{}
	dsn := p.Config().ConnString()
	if strings.Contains(dsn, "://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		qv := u.Query()
		qv.Set("default_query_exec_mode", "cache_describe")
		u.RawQuery = qv.Encode()
		dsn = u.String()
	} else {
		dsn += " default_query_exec_mode=cache_describe"
	}
	cl, err := pgxexec.Connect(ctx, dsn, pgxexec.ConnectOptions{Tracer: tr})
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	if cl.Pool.Config().ConnConfig.DefaultQueryExecMode != pgx.QueryExecModeCacheDescribe {
		t.Errorf("Connect overwrote DSN DefaultQueryExecMode: got %v", cl.Pool.Config().ConnConfig.DefaultQueryExecMode)
	}
	var pipe pgxexec.Pipeline
	pgxexec.PipeExec(&pipe, render(t, q.Select(q.Val(1))))
	if err := cl.RunPipeline(ctx, &pipe); err != nil {
		t.Fatalf("Client.RunPipeline: %v", err)
	}
	if tr.n == 0 {
		t.Error("Client.RunPipeline did not invoke Tracer")
	}
}

type errRowsDB struct{ rows *exhaustRows }

func (d errRowsDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return d.rows, errors.New("query failed")
}
func (d errRowsDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func TestQueryClosesRowsReturnedWithError(t *testing.T) {
	rows := &exhaustRows{left: 1}
	_, err := pgxexec.All[int64](context.Background(), errRowsDB{rows}, q.Stmt{SQL: "SELECT 1"})
	if err == nil {
		t.Fatal("want the query error")
	}
	if !rows.closed {
		t.Error("rows returned alongside an error must be closed by query()")
	}
}

type fakeBatchDB struct{ res pgx.BatchResults }

func (d fakeBatchDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &exhaustRows{}, nil
}
func (d fakeBatchDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (d fakeBatchDB) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	return nil, errors.New("no tx")
}
func (d fakeBatchDB) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults { return d.res }

type fakeRow struct{ err error }

func (r *fakeRow) Scan(...any) error { return r.err }

type fakeBatchResults struct {
	step   int
	rowErr error
}

func (r *fakeBatchResults) Exec() (pgconn.CommandTag, error) {
	r.step++
	return pgconn.NewCommandTag("UPDATE 4"), nil
}
func (r *fakeBatchResults) Query() (pgx.Rows, error) { return &exhaustRows{left: 2}, nil }
func (r *fakeBatchResults) QueryRow() pgx.Row        { return &fakeRow{err: r.rowErr} }
func (r *fakeBatchResults) Close() error             { return nil }
func (r *fakeBatchResults) Tx() pgx.Tx               { return nil }

func TestTracedBatchNumArgsAndRowsAreNotStatementCount(t *testing.T) {
	var info pgxexec.QueryInfo
	var result pgxexec.QueryResult
	done := false
	tr := tracerFunc(func(ctx context.Context, i pgxexec.QueryInfo) (context.Context, func(pgxexec.QueryResult)) {
		info = i
		return ctx, func(res pgxexec.QueryResult) { done = true; result = res }
	})
	db := pgxexec.Traced(fakeBatchDB{res: &fakeBatchResults{}}, tr)
	var b pgx.Batch
	b.Queue("UPDATE x SET a=$1, b=$2", 1, 2)
	b.Queue("SELECT 1")
	b.Queue("INSERT INTO y VALUES ($1,$2,$3)", 1, 2, 3)
	res := db.(pgxexec.BatchSender).SendBatch(context.Background(), &b)
	if info.NumArgs != 5 {
		t.Errorf("NumArgs = %d, want 5 (total arguments, not %d statements)", info.NumArgs, b.Len())
	}
	if _, err := res.Exec(); err != nil {
		t.Fatal(err)
	}
	rows, err := res.Query()
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
	}
	if err := res.Close(); err != nil {
		t.Fatal(err)
	}
	if !done {
		t.Fatal("tracer done not called")
	}
	if result.Rows != 6 {
		t.Errorf("Rows = %d, want 6 (4 affected + 2 read, not the statement count)", result.Rows)
	}
}

func TestTracedQueryClosesRowsReturnedWithError(t *testing.T) {
	rows := &exhaustRows{left: 1}
	var got pgxexec.QueryResult
	done := false
	tr := tracerFunc(func(ctx context.Context, _ pgxexec.QueryInfo) (context.Context, func(pgxexec.QueryResult)) {
		return ctx, func(res pgxexec.QueryResult) { done = true; got = res }
	})
	db := pgxexec.Traced(errRowsDB{rows}, tr)
	gotRows, err := db.Query(context.Background(), "SELECT 1")
	if err == nil {
		t.Fatal("want the query error")
	}
	if gotRows != nil {
		t.Error("traced Query must return nil rows on error")
	}
	if !rows.closed {
		t.Error("rows returned alongside an error must be closed by the traced wrapper")
	}
	if !done || got.Err == nil {
		t.Errorf("tracer done = %v result.Err = %v, want done with the error", done, got.Err)
	}
}

func TestObservedQueryClosesRowsReturnedWithError(t *testing.T) {
	rows := &exhaustRows{left: 1}
	calls := 0
	var gotErr error
	db := pgxexec.Observed(errRowsDB{rows}, func(_ context.Context, _ string, _ time.Duration, err error) {
		calls++
		gotErr = err
	})
	gotRows, err := db.Query(context.Background(), "SELECT 1")
	if err == nil {
		t.Fatal("want the query error")
	}
	if gotRows != nil {
		t.Error("observed Query must return nil rows on error")
	}
	if !rows.closed {
		t.Error("rows returned alongside an error must be closed by the observed wrapper")
	}
	if calls != 1 || gotErr == nil {
		t.Errorf("observer calls = %d err = %v, want one call with the error", calls, gotErr)
	}
}

type tracedErrTx struct {
	pgx.Tx
	rows *exhaustRows
}

func (x tracedErrTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return x.rows, errors.New("tx query failed")
}
func (x tracedErrTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

type tracedErrStarter struct{ tx pgx.Tx }

func (s tracedErrStarter) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	return s.tx, nil
}
func (s tracedErrStarter) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return s.tx.Query(ctx, sql, args...)
}
func (s tracedErrStarter) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return s.tx.Exec(ctx, sql, args...)
}

func TestTracedTxQueryClosesRowsReturnedWithError(t *testing.T) {
	rows := &exhaustRows{left: 1}
	tr := tracerFunc(func(ctx context.Context, _ pgxexec.QueryInfo) (context.Context, func(pgxexec.QueryResult)) {
		return ctx, func(pgxexec.QueryResult) {}
	})
	db := pgxexec.Traced(tracedErrStarter{tx: tracedErrTx{rows: rows}}, tr)
	tx, err := db.(pgxexec.TxStarter).BeginTx(context.Background(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	gotRows, err := tx.Query(context.Background(), "SELECT 1")
	if err == nil {
		t.Fatal("want the query error")
	}
	if gotRows != nil {
		t.Error("traced Tx.Query must return nil rows on error")
	}
	if !rows.closed {
		t.Error("rows returned alongside an error must be closed by the traced Tx wrapper")
	}
}

func TestVerifySchemaAndDetectDialectCloseRowsOnError(t *testing.T) {
	ctx := context.Background()
	rows := &exhaustRows{left: 1}
	if err := pgxexec.VerifySchema(ctx, errRowsDB{rows}, q.SchemaSpec{}); err == nil {
		t.Fatal("VerifySchema: want the query error")
	}
	if !rows.closed {
		t.Error("VerifySchema must close rows returned alongside an error")
	}
	rows = &exhaustRows{left: 1}
	if _, err := pgxexec.DetectDialect(ctx, errRowsDB{rows}); err == nil {
		t.Fatal("DetectDialect: want the query error")
	}
	if !rows.closed {
		t.Error("DetectDialect must close rows returned alongside an error")
	}
}

func TestTracedBatchQueryRowCounting(t *testing.T) {
	scanErr := errors.New("scan failed")
	for _, tc := range []struct {
		name  string
		err   error
		scans int
		want  int64
	}{
		{"successful scan counts one row", nil, 1, 1},
		{"failed scan counts nothing", scanErr, 1, 0},
		{"scanning one QueryRow twice counts once", nil, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var result pgxexec.QueryResult
			done := false
			tr := tracerFunc(func(ctx context.Context, _ pgxexec.QueryInfo) (context.Context, func(pgxexec.QueryResult)) {
				return ctx, func(res pgxexec.QueryResult) { done = true; result = res }
			})
			db := pgxexec.Traced(fakeBatchDB{res: &fakeBatchResults{rowErr: tc.err}}, tr)
			var b pgx.Batch
			b.Queue("SELECT 1")
			res := db.(pgxexec.BatchSender).SendBatch(context.Background(), &b)
			row := res.QueryRow()
			if row == nil {
				t.Fatal("QueryRow returned nil")
			}
			var v int64
			for i := 0; i < tc.scans; i++ {
				_ = row.Scan(&v)
			}
			if err := res.Close(); err != nil {
				t.Fatal(err)
			}
			if !done {
				t.Fatal("tracer done not called")
			}
			if result.Rows != tc.want {
				t.Errorf("Rows = %d, want %d", result.Rows, tc.want)
			}
		})
	}
}
