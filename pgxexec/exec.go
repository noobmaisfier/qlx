// Package pgxexec runs QLX statements on pgx v5.
//
// Entry points:
//
//   - Connect returns a Client: a pool plus the server's Dialect, with an
//     optional Tracer and a version check against the generated Targets.
//     Go 1.27 generic methods give client.All[User](ctx, st) and friends.
//   - All, One, Maybe, Each scan rows into structs, scalars or tuples; the
//     scan plan is cached per (type, column list) and uses no per-row
//     reflection. Exec runs statements without rows.
//   - NewStatic0..4 are typed prepared handles that render once.
//   - Pipeline and Batch send several statements in one round trip; InTx
//     retries serialization failures; CopyFrom uses the binary protocol.
//   - ListenChan is a LISTEN loop that reconnects with backoff.
//   - Traced, Stats and StatsTracer observe every statement by its Tagged
//     name or fingerprint, never by SQL text or argument values.
//
// The package is verified by the integration tests in this directory against
// PostgreSQL 18 and 19 (scripts/with_pg.sh).
package pgxexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/noobmaisfier/qlx"
)

// Querier is satisfied by *pgxpool.Pool, pgx.Tx and *pgx.Conn. It is not
// generic, so any of them can be passed without adapters.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// Exec runs a statement that returns no rows.
func Exec(ctx context.Context, db Querier, st qlx.Stmt, binds ...qlx.Binding) (pgconn.CommandTag, error) {
	args, err := st.Args(binds...)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return db.Exec(ctx, st.SQL, withExecArgs(st.SQL, args)...)
}

// isExecuteSQL reports whether sql is an EXECUTE command (ignoring leading
// /* ... */ tag comments added by qlx.Tagged).
func isExecuteSQL(sql string) bool {
	s := strings.TrimSpace(sql)
	for strings.HasPrefix(s, "/*") {
		end := strings.Index(s[2:], "*/")
		if end < 0 {
			break
		}
		s = strings.TrimSpace(s[end+4:])
	}
	return len(s) >= 8 && strings.EqualFold(s[:8], "EXECUTE ")
}

// withExecArgs switches PostgreSQL EXECUTE statements with parameters to
// pgx's simple protocol, because PostgreSQL's extended protocol Describe
// reports zero parameters for utility EXECUTE.
func withExecArgs(sql string, args []any) []any {
	if len(args) > 0 && isExecuteSQL(sql) {
		out := make([]any, len(args)+1)
		out[0] = pgx.QueryExecModeSimpleProtocol
		copy(out[1:], args)
		return out
	}
	return args
}

// ExecAffected runs a statement that returns no rows and reports how many rows
// PostgreSQL affected (tag.RowsAffected()).
func ExecAffected(ctx context.Context, db Querier, st qlx.Stmt, binds ...qlx.Binding) (int64, error) {
	tag, err := Exec(ctx, db, st, binds...)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ExecOne runs a statement that returns no rows and requires exactly one
// affected row. It returns pgx.ErrNoRows when zero rows were affected and
// pgx.ErrTooManyRows when more than one row was affected.
//
// Outside an explicit transaction, PostgreSQL has already committed the
// statement before pgx.ErrTooManyRows is returned; run the statement inside
// InTx when a multi-row match must be rolled back.
func ExecOne(ctx context.Context, db Querier, st qlx.Stmt, binds ...qlx.Binding) error {
	n, err := ExecAffected(ctx, db, st, binds...)
	if err != nil {
		return err
	}
	return checkAffectedOne(n)
}

func checkAffectedOne(n int64) error {
	switch n {
	case 0:
		return pgx.ErrNoRows
	case 1:
		return nil
	default:
		return pgx.ErrTooManyRows
	}
}

// Exists reports whether any row matches where in from, using
// SELECT EXISTS (SELECT 1 FROM ... WHERE ...).
func Exists(ctx context.Context, db Querier, d qlx.Dialect, from qlx.FromItem, where ...qlx.Pred) (bool, error) {
	st, err := qlx.Render(d, qlx.SelectExists(from, where...))
	if err != nil {
		return false, err
	}
	return One[bool](ctx, db, st)
}

// TxStarter is satisfied by *pgxpool.Pool and *pgx.Conn.
type TxStarter interface {
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
}

// Retry controls InTx retries on serialization failure (40001) and
// deadlock (40P01).
type Retry struct {
	Attempts int           // total tries; 0 means 5
	Base     time.Duration // first backoff; 0 means 10ms
	Max      time.Duration // longest backoff; 0 means 5s (or Base, if larger)
	// OnRetry, when set, is called before each retry with the attempt that
	// failed (1-based) and its error; use it to count retries as a metric.
	OnRetry func(attempt int, err error)
}

// InTx runs fn in a transaction, retrying the whole function when the server
// reports a serialization failure or deadlock. fn must be safe to run again.
func InTx(ctx context.Context, db TxStarter, opts pgx.TxOptions, r Retry, fn func(ctx context.Context, tx pgx.Tx) error) error {
	attempts, base := r.Attempts, r.Base
	if attempts <= 0 {
		attempts = 5
	}
	if base <= 0 {
		base = 10 * time.Millisecond
	}
	maxWait := r.Max
	if maxWait <= 0 {
		maxWait = 5 * time.Second
	}
	if maxWait < base {
		maxWait = base
	}
	var err error
	for i := 0; i < attempts; i++ {
		err = runTx(ctx, db, opts, fn)
		if err == nil || !retryable(err) {
			return err
		}
		if i == attempts-1 {
			break // out of attempts: no point sleeping before returning
		}
		if r.OnRetry != nil {
			r.OnRetry(i+1, err)
		}
		sleep := base
		for j := 0; j < i && sleep < maxWait; j++ {
			sleep *= 2
		}
		sleep = jitteredWait(min(sleep, maxWait), maxWait)
		select {
		case <-ctx.Done():
			// keep the error that caused the retry: it says why we were waiting
			return errors.Join(ctx.Err(), err)
		case <-time.After(sleep):
		}
	}
	return err
}

func runTx(ctx context.Context, db TxStarter, opts pgx.TxOptions, fn func(ctx context.Context, tx pgx.Tx) error) error {
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	// Whatever way fn leaves (error, panic, runtime.Goexit), the transaction
	// ends and its connection goes back to the pool. The rollback does not
	// depend on ctx: a cancelled context must not leave the transaction open.
	finished := false
	defer func() {
		if !finished {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = tx.Rollback(rctx)
		}
	}()
	if err := fn(ctx, tx); err != nil {
		return err
	}
	finished = true
	return tx.Commit(ctx)
}

func jitteredWait(wait, maxWait time.Duration) time.Duration {
	if wait <= 0 {
		return 0
	}
	jitter := time.Duration(rand.Int64N(int64(wait)/2 + 1))
	if maxWait > 0 && jitter > maxWait-wait {
		return maxWait
	}
	return wait + jitter
}

func retryable(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code == "40001" || pg.Code == "40P01"
	}
	return false
}

// IsUnique reports a unique-violation (23505), optionally on one constraint.
func IsUnique(err error, constraint string) bool {
	pg := pgErr(err)
	return pg != nil && pg.Code == "23505" && (constraint == "" || pg.ConstraintName == constraint)
}

// ---------------------------------------------------------------------------
// Error classification
// ---------------------------------------------------------------------------

func pgErr(err error) *pgconn.PgError {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg
	}
	return nil
}

// IsForeignKey reports a foreign-key violation (23503), optionally on one constraint.
func IsForeignKey(err error, constraint string) bool {
	pg := pgErr(err)
	return pg != nil && pg.Code == "23503" && (constraint == "" || pg.ConstraintName == constraint)
}

// IsNotNull reports a not-null violation (23502) on a column.
func IsNotNull(err error, column string) bool {
	pg := pgErr(err)
	return pg != nil && pg.Code == "23502" && (column == "" || pg.ColumnName == column)
}

// IsCheck reports a check-constraint violation (23514).
func IsCheck(err error, constraint string) bool {
	pg := pgErr(err)
	return pg != nil && pg.Code == "23514" && (constraint == "" || pg.ConstraintName == constraint)
}

// IsSerialization reports a serialization failure (40001) or deadlock (40P01).
func IsSerialization(err error) bool { return retryable(err) }

// IsNoRows reports pgx.ErrNoRows, which One and ExecOne return when zero rows match.
func IsNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// ---------------------------------------------------------------------------
// Batch: several statements in one round trip
// ---------------------------------------------------------------------------

// Batch queues rendered statements and sends them together. Results come back
// in queue order through the typed readers below.
type Batch struct {
	b    pgx.Batch
	errs []error
}

// Queue adds a statement. A binding error is kept and returned by Send, so
// building a batch never needs error handling at every step.
func (b *Batch) Queue(st qlx.Stmt, binds ...qlx.Binding) *Batch {
	args, err := st.Args(binds...)
	if err != nil {
		b.errs = append(b.errs, err)
		return b
	}
	if len(args) > 0 && isExecuteSQL(st.SQL) {
		b.errs = append(b.errs, errors.New("pgxexec: Batch cannot run EXECUTE with bound arguments (use qlx.ExecuteInline or Exec)"))
		return b
	}
	b.b.Queue(st.SQL, args...)
	return b
}

// Len is the number of queued statements.
func (b *Batch) Len() int { return b.b.Len() }

// BatchSender is satisfied by *pgxpool.Pool, pgx.Tx and *pgx.Conn.
type BatchSender interface {
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// Send sends the batch. The caller must Close the results; Close reports the
// first error not already returned by a reader.
func (b *Batch) Send(ctx context.Context, db BatchSender) (pgx.BatchResults, error) {
	if len(b.errs) > 0 {
		return nil, errors.Join(b.errs...)
	}
	return db.SendBatch(ctx, &b.b), nil
}

// BatchAllScan reads the next result of a batch as a list of T, scanning each
// row through ScanTargets (generated row types and qlx.Tuple1..8). Columns
// are matched by position, so a projection such as count(*) works with a
// tuple; BatchAll matches by column name and suits structs whose fields are
// named like the columns. Like BatchAll it returns the rows scanned so far
// alongside a rows error instead of discarding them.
func BatchAllScan[T any, PT Scannable[T]](res pgx.BatchResults) ([]T, error) {
	rows, err := res.Query()
	if err != nil {
		if rows != nil {
			rows.Close()
		}
		return nil, err
	}
	defer rows.Close()
	// Through scanAllRows like BatchAll: the positional scanner runs the
	// []byte guard on the zero value's ScanTargets and counts Stats.rows.
	out, err := scanAllRows[T](rows)
	if err == nil && out == nil {
		out = []T{} // CollectRows (the previous reader) returned a non-nil empty slice
	}
	return out, err
}

// BatchOneScan reads the next result of a batch as exactly one T, by position.
// A rows error takes priority over the too-many-rows check, as in One.
func BatchOneScan[T any, PT Scannable[T]](res pgx.BatchResults) (T, error) {
	var zero T
	rows, err := res.Query()
	if err != nil {
		if rows != nil {
			rows.Close()
		}
		return zero, err
	}
	defer rows.Close()
	return scanOneRows[T](rows)
}

// BatchAll reads the next result of a batch as a list of R, through the same
// scanner as All: if *R implements ScanTargets (generated row types, //qlx:row
// structs, qlx.Tuple1..8), it scans by position; otherwise struct fields match
// columns by name (and an ambiguous field or a column with no field is an
// error). Use BatchAllScan to require ScanTargets at compile time.
func BatchAll[R any](res pgx.BatchResults) ([]R, error) {
	rows, err := res.Query()
	if err != nil {
		if rows != nil {
			rows.Close()
		}
		return nil, err
	}
	defer rows.Close()
	return scanAllRows[R](rows)
}

// BatchOne reads the next result of a batch as exactly one R, through the
// same scan plan as One (see BatchAll). For tuples and other positional
// projections use BatchOneScan.
func BatchOne[R any](res pgx.BatchResults) (R, error) {
	var zero R
	rows, err := res.Query()
	if err != nil {
		if rows != nil {
			rows.Close()
		}
		return zero, err
	}
	defer rows.Close()
	return scanOneRows[R](rows)
}

// ---------------------------------------------------------------------------
// COPY FROM through the binary protocol
// ---------------------------------------------------------------------------

// CopyFromer is satisfied by *pgx.Conn and pgx.Tx.
type CopyFromer interface {
	CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error)
}

// CopyIn copies rows into the table named by a CopyIn statement using pgx's
// binary COPY, the fastest bulk path. Options in the statement (format,
// header, ...) do not apply: the binary protocol has its own framing. rows
// yields one []any per row in the order of the statement's columns.
//
// Every column needs a codec with a binary format. LoadTypes registers
// vectorCodec (supporting binary format for qt.Vector); extension types
// registered only with textOnlyCodec fail with an error because binary COPY
// cannot carry their text form.
func CopyIn(ctx context.Context, db CopyFromer, st qlx.CopyFromStdin, rows pgx.CopyFromSource) (int64, error) {
	schema, table, cols, err := st.Target()
	if err != nil {
		return 0, err
	}
	if len(cols) == 0 {
		return 0, errors.New("pgxexec.CopyIn: name the columns in qlx.CopyIn(table, cols...)")
	}
	ident := pgx.Identifier{table}
	if schema != "" {
		ident = pgx.Identifier{schema, table}
	}
	return db.CopyFrom(ctx, ident, cols, rows)
}

// CopyRows adapts a slice of rows to pgx.CopyFromSource.
func CopyRows(rows [][]any) pgx.CopyFromSource { return pgx.CopyFromRows(rows) }

// CopyToer is satisfied by *pgconn.PgConn or any connection wrapper exposing
// CopyTo for COPY ... TO STDOUT.
type CopyToer interface {
	CopyTo(ctx context.Context, w io.Writer, sql string) (pgconn.CommandTag, error)
}

type copyOutWrapper interface {
	copyTo(ctx context.Context, w io.Writer, sql string) (pgconn.CommandTag, error)
}

func isNilAny(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice, reflect.UnsafePointer:
		return rv.IsNil()
	}
	return false
}

func copyOutExec(ctx context.Context, db any, w io.Writer, sql string) (pgconn.CommandTag, error) {
	if isNilAny(db) {
		return pgconn.CommandTag{}, errNilQuerier
	}
	switch x := db.(type) {
	case copyOutWrapper:
		return x.copyTo(ctx, w, sql)
	case CopyToer:
		return x.CopyTo(ctx, w, sql)
	case interface{ PgConn() *pgconn.PgConn }:
		pg := x.PgConn()
		if pg == nil {
			return pgconn.CommandTag{}, errNilQuerier
		}
		return pg.CopyTo(ctx, w, sql)
	case interface{ Conn() *pgx.Conn }:
		c := x.Conn()
		if c == nil || c.PgConn() == nil {
			return pgconn.CommandTag{}, errNilQuerier
		}
		return c.PgConn().CopyTo(ctx, w, sql)
	case interface {
		Acquire(context.Context) (*pgxpool.Conn, error)
	}:
		ac, err := x.Acquire(ctx)
		if err != nil {
			return pgconn.CommandTag{}, err
		}
		defer ac.Release()
		c := ac.Conn()
		if c == nil || c.PgConn() == nil {
			return pgconn.CommandTag{}, errNilQuerier
		}
		return c.PgConn().CopyTo(ctx, w, sql)
	default:
		return pgconn.CommandTag{}, fmt.Errorf("pgxexec.CopyOut: %T does not support CopyTo", db)
	}
}

// CopyOut renders st for dialect d and streams COPY (... | table) TO STDOUT into
// w, returning the number of rows exported. db may be a *pgxpool.Pool,
// *pgxpool.Conn, pgx.Tx, *pgx.Conn, *pgconn.PgConn, CopyToer, or a Traced /
// Observed wrapper around one of them. Queries with arguments must call
// InlineArgs() because COPY cannot carry parameters.
func CopyOut(ctx context.Context, db any, d qlx.Dialect, st qlx.CopyOut, w io.Writer) (int64, error) {
	if w == nil {
		return 0, errors.New("pgxexec.CopyOut: nil writer")
	}
	if isNilAny(db) {
		return 0, errNilQuerier
	}
	sql, args, err := qlx.SQL(d, st)
	if err != nil {
		return 0, err
	}
	if len(args) > 0 {
		return 0, errors.New("pgxexec.CopyOut: COPY TO STDOUT cannot take parameters; call InlineArgs()")
	}
	tag, err := copyOutExec(ctx, db, w, sql)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ---------------------------------------------------------------------------
// LISTEN / NOTIFY
// ---------------------------------------------------------------------------

// Notification is one NOTIFY received.
type Notification struct {
	Channel string
	Payload string
	PID     uint32
}

// Listen subscribes to channels on a dedicated connection and calls handle
// for each notification until ctx ends or handle returns an error. The
// connection must not be shared: use pool.Acquire and pass conn.Conn().
// Channel names are quoted by the renderer, not concatenated here.
func Listen(ctx context.Context, conn *pgx.Conn, handle func(Notification) error, channels ...string) error {
	// Install cleanup before subscribing: a channel_n that fails after
	// earlier LISTENs must not leave partial subscriptions on the
	// connection. But only UNLISTEN when at least one LISTEN succeeded:
	// with zero channels, or a render/Exec failure before the first
	// subscription, the round trip would just stall for up to 2s on a
	// wedged connection for nothing. If the connection is broken the
	// cleanup error is ignored.
	subscribed := false
	defer func() {
		if !subscribed {
			return
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_, _ = conn.Exec(cctx, "UNLISTEN *")
	}()
	for _, ch := range channels {
		sql, _, err := qlx.SQL(qlx.Dialect{Version: qlx.PG18}, qlx.Listen(ch))
		if err != nil {
			return err
		}
		if _, err := conn.Exec(ctx, sql); err != nil {
			return err
		}
		subscribed = true
	}
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if err := handle(Notification{n.Channel, n.Payload, n.PID}); err != nil {
			return err
		}
	}
}

// ---------------------------------------------------------------------------
// Schema verification and qtest
// ---------------------------------------------------------------------------

// VerifySchema compares the live database with the fingerprints embedded in
// generated code. Name tables to check only those the program uses.
//
//	err := pgxexec.VerifySchema(ctx, pool, db.Spec, "public.users", "public.orders")
func VerifySchema(ctx context.Context, db Querier, spec qlx.SchemaSpec, tables ...string) error {
	rows, err := db.Query(ctx, spec.FingerprintSQL, spec.Schemas)
	if err != nil {
		if rows != nil {
			rows.Close()
		}
		return err
	}
	defer rows.Close()
	live := map[string]string{}
	for rows.Next() {
		var tbl, fp string
		if err := rows.Scan(&tbl, &fp); err != nil {
			rows.Close()
			return err
		}
		live[tbl] = fp
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return spec.Check(live, tables...)
}

// Preparer adapts a connection to qtest.VerifyPrepare: it prepares each
// statement on the server as the unnamed prepared statement (PostgreSQL
// replaces it each time without colliding on a name). Pass a *pgx.Conn or
// pgx.Tx.
func Preparer(db interface {
	Prepare(ctx context.Context, name, sql string) (*pgconn.StatementDescription, error)
}) func(ctx context.Context, name, sql string) error {
	return func(ctx context.Context, _, sql string) error {
		_, err := db.Prepare(ctx, "", sql)
		return err
	}
}

// ---------------------------------------------------------------------------
// Reflection-free scanning
// ---------------------------------------------------------------------------

// Scannable is implemented (on the pointer) by generated row types and by
// qlx.Tuple1..Tuple8: ScanTargets lists a pointer for each column, in the
// order the query selects them. Scanning through it uses no reflection, so a
// row costs one pgx Scan call and no per-row type lookups.
type Scannable[T any] interface {
	*T
	ScanTargets() []any
}

// ---------------------------------------------------------------------------
// Observability
// ---------------------------------------------------------------------------

// Observer is called after every statement run through an Observed Querier.
// sql is the statement text with $n placeholders: arguments are never passed,
// so nothing sensitive reaches logs or traces by accident.
type Observer func(ctx context.Context, sql string, took time.Duration, err error)

type observed struct {
	Querier
	obs Observer
}

func (o observed) copyTo(ctx context.Context, w io.Writer, sql string) (pgconn.CommandTag, error) {
	start := time.Now()
	tag, err := copyOutExec(ctx, o.Querier, w, sql)
	if o.obs != nil {
		o.obs(ctx, sql, time.Since(start), err)
	}
	return tag, err
}

// Observed wraps a Querier so each Query and Exec reports its text, duration
// and error to obs. If db is nil, queries fail cleanly with an error instead
// of panicking. If obs is nil and db is non-nil, db is returned unwrapped.
func Observed(db Querier, obs Observer) Querier {
	if db == nil {
		return observed{nilQuerier{}, obs}
	}
	if obs == nil {
		return db
	}
	o := observed{db, obs}
	s, isTx := db.(TxStarter)
	bs, isBatch := db.(BatchSender)
	switch {
	case isTx && isBatch:
		return observedStarterBatch{observedStarter{o, s}, bs}
	case isTx:
		return observedStarter{o, s}
	case isBatch:
		return observedBatch{o, bs}
	}
	return o
}

// observedStarter keeps BeginTx visible through the wrapper, so code that looks
// for a TxStarter (InsertMany, InTx) still gets its transaction, and the
// statements inside it are observed too.
type observedStarter struct {
	observed
	s TxStarter
}

func (d observedStarter) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := d.s.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return observedTx{tx, observed{tx, d.obs}}, nil
}

type observedBatch struct {
	observed
	bs BatchSender
}

func (d observedBatch) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	start := time.Now()
	return &observedBatchResults{BatchResults: d.bs.SendBatch(ctx, b), ctx: ctx, obs: d.obs, start: start}
}

type observedStarterBatch struct {
	observedStarter
	bs BatchSender
}

func (d observedStarterBatch) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	start := time.Now()
	return &observedBatchResults{BatchResults: d.bs.SendBatch(ctx, b), ctx: ctx, obs: d.obs, start: start}
}

type observedTx struct {
	pgx.Tx
	q observed
}

func (x observedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return x.q.Query(ctx, sql, args...)
}

func (x observedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return x.q.Exec(ctx, sql, args...)
}

func (x observedTx) copyTo(ctx context.Context, w io.Writer, sql string) (pgconn.CommandTag, error) {
	start := time.Now()
	tag, err := copyOutExec(ctx, x.Tx, w, sql)
	if x.q.obs != nil {
		x.q.obs(ctx, sql, time.Since(start), err)
	}
	return tag, err
}

func (x observedTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	start := time.Now()
	return &observedBatchResults{BatchResults: x.Tx.SendBatch(ctx, b), ctx: ctx, obs: x.q.obs, start: start}
}

func (x observedTx) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := x.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return observedTx{tx, observed{tx, x.q.obs}}, nil
}

type observedBatchResults struct {
	pgx.BatchResults
	ctx   context.Context
	obs   Observer
	start time.Time
	fin   atomic.Bool
}

func (r *observedBatchResults) Close() error {
	err := r.BatchResults.Close()
	if r.obs != nil && r.fin.CompareAndSwap(false, true) {
		r.obs(r.ctx, "/* qlx: batch */", time.Since(r.start), err)
	}
	return err
}

type observedRows struct {
	pgx.Rows
	ctx   context.Context
	sql   string
	obs   Observer
	start time.Time
	fin   atomic.Bool
}

func (r *observedRows) Next() bool {
	ok := r.Rows.Next()
	if !ok {
		r.Close()
	}
	return ok
}

func (r *observedRows) Close() {
	r.Rows.Close()
	if r.obs != nil && r.fin.CompareAndSwap(false, true) {
		r.obs(r.ctx, r.sql, time.Since(r.start), r.Rows.Err())
	}
}

func (o observed) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q := o.Querier
	if q == nil {
		q = nilQuerier{}
	}
	start := time.Now()
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		if o.obs != nil {
			o.obs(ctx, sql, time.Since(start), err)
		}
		// Mirror traced.Query: pgx returns nil rows on error, but a
		// non-pgx Querier may return rows alongside it; we drop them for
		// the caller, so close them here rather than leak the connection.
		if rows != nil {
			rows.Close()
		}
		return nil, err
	}
	if o.obs == nil {
		return rows, nil
	}
	return &observedRows{Rows: rows, ctx: ctx, sql: sql, obs: o.obs, start: start}, nil
}

func (o observed) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q := o.Querier
	if q == nil {
		q = nilQuerier{}
	}
	start := time.Now()
	tag, err := q.Exec(ctx, sql, args...)
	if o.obs != nil {
		o.obs(ctx, sql, time.Since(start), err)
	}
	return tag, err
}

// ---------------------------------------------------------------------------
// Server version, pool modes, savepoints
// ---------------------------------------------------------------------------

// DetectDialect asks the server for its version and returns the matching
// Dialect, so constructs newer than the server fail at render time with
// ErrUnsupportedByServer instead of at run time with a syntax error. Call it
// once at startup and reuse the result.
func DetectDialect(ctx context.Context, db Querier) (qlx.Dialect, error) {
	rows, err := db.Query(ctx, "SHOW server_version_num")
	if err != nil {
		if rows != nil {
			rows.Close()
		}
		return qlx.Dialect{}, err
	}
	defer rows.Close()
	var s string
	if rows.Next() {
		if err := rows.Scan(&s); err != nil {
			return qlx.Dialect{}, err
		}
	}
	if err := rows.Err(); err != nil {
		return qlx.Dialect{}, err
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return qlx.Dialect{}, fmt.Errorf("pgxexec: unexpected server_version_num %q", s)
	}
	return qlx.Dialect{Version: n / 10000}, nil
}

// PoolMode chooses how statements reach the server.
type PoolMode int

const (
	// CacheStatements prepares each statement once per connection (pgx's default).
	CacheStatements PoolMode = iota
	// CacheDescribe uses unnamed statements with a cached description: safe
	// behind PgBouncer in transaction mode.
	CacheDescribe
	// Simple uses the simple protocol: parameters are interpolated client-side
	// by pgx. Needed only by poolers that support nothing else.
	Simple
)

// Configure sets the query execution mode on a connection config.
func (m PoolMode) Configure(cfg *pgx.ConnConfig) {
	switch m {
	case CacheDescribe:
		cfg.DefaultQueryExecMode = pgx.QueryExecModeCacheDescribe
	case Simple:
		cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	default:
		cfg.DefaultQueryExecMode = pgx.QueryExecModeCacheStatement
	}
}

// SavepointRunner is satisfied by pgx.Tx.
type SavepointRunner interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// WithSavepoint runs fn inside a savepoint: if fn fails the work since the
// savepoint is rolled back and the error returned, and the enclosing
// transaction stays usable. The name is validated and quoted by the renderer.
func WithSavepoint(ctx context.Context, tx SavepointRunner, name string, fn func(ctx context.Context) error) error {
	run := func(rctx context.Context, c qlx.Command) error {
		sql, _, err := qlx.SQL(qlx.Dialect{Version: qlx.PG18}, c)
		if err != nil {
			return err
		}
		_, err = tx.Exec(rctx, sql)
		return err
	}
	if err := run(ctx, qlx.Savepoint(name)); err != nil {
		return err
	}
	finished := false
	defer func() {
		if !finished {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = run(rctx, qlx.RollbackToSavepoint(name))
		}
	}()
	if err := fn(ctx); err != nil {
		finished = true
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if rbErr := run(rctx, qlx.RollbackToSavepoint(name)); rbErr != nil {
			return errors.Join(err, rbErr)
		}
		return err
	}
	finished = true
	return run(ctx, qlx.ReleaseSavepoint(name))
}
