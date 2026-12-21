package pgxexec

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/noobmaisfier/qlx"
)

// ---------------------------------------------------------------------------
// Tracing and metrics
// ---------------------------------------------------------------------------

// QueryInfo describes a statement about to run. It carries the shape and the
// number of arguments, never the argument values.
type QueryInfo struct {
	Name        string // from qlx.Tagged, or ""
	Fingerprint string // shape hash, stable across calls of one shape
	SQL         string // rendered text with $n placeholders
	NumArgs     int
}

// QueryResult is what a Tracer learns when the statement finishes. For Query
// the duration runs until the rows are closed, so it covers reading them.
type QueryResult struct {
	Duration time.Duration
	// Rows is rows read (Query) or affected (Exec). For a batch it counts
	// results read through the BatchResults returned by SendBatch; see Traced
	// for the pgx QueuedQuery callback (Fn) statements that are not counted.
	Rows int64
	Err  error
}

// Tracer observes statements. TraceQuery runs before the statement and may
// return a derived context (for a span); the function it returns runs after.
// Core stays on pgx only: an OpenTelemetry adapter is the separate otelqlx
// module.
type Tracer interface {
	TraceQuery(ctx context.Context, info QueryInfo) (context.Context, func(QueryResult))
}

// Traced wraps a Querier so every Query and Exec goes through t.
//
// Batch limitation: results read through the BatchResults returned by
// SendBatch (Exec, Query, QueryRow) are counted in QueryResult.Rows.
// Statements queued with a pgx callback (QueuedQuery.Query, QueryRow or Exec,
// i.e. its Fn) are not: pgx invokes those callbacks itself, during the
// underlying batch's Close (or Exec/Query), with its own internal
// BatchResults, so they bypass this wrapper. There is no way to intercept
// them without changing pgx's callback semantics. The batch's duration and
// error are still reported when Close completes.
var errNilQuerier = errors.New("pgxexec: nil Querier")

type nilQuerier struct{}

func (nilQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errNilQuerier
}

func (nilQuerier) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errNilQuerier
}

func Traced(db Querier, t Tracer) Querier {
	if db == nil {
		return traced{nilQuerier{}, t}
	}
	if t == nil {
		return db
	}
	d := traced{db, t}
	s, isTx := db.(TxStarter)
	bs, isBatch := db.(BatchSender)
	switch {
	case isTx && isBatch:
		return tracedStarterBatch{tracedStarter{d, s}, bs}
	case isTx:
		return tracedStarter{d, s}
	case isBatch:
		return tracedBatch{d, bs}
	}
	return d
}

// tracedStarter keeps BeginTx visible through the wrapper, so code that looks
// for a TxStarter (InsertMany, InTx) still gets its transaction, and the
// statements inside it are traced too.
type tracedStarter struct {
	traced
	s TxStarter
}

func (d tracedStarter) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := d.s.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return tracedTx{tx, traced{tx, d.t}}, nil
}

type tracedBatch struct {
	traced
	bs BatchSender
}

func (d tracedBatch) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	ctx, done := d.trace(ctx, QueryInfo{Name: "batch", SQL: "/* qlx: batch */", NumArgs: batchNumArgs(b)})
	return &tracedBatchResults{BatchResults: d.bs.SendBatch(ctx, b), done: done, start: time.Now()}
}

type tracedStarterBatch struct {
	tracedStarter
	bs BatchSender
}

// batchNumArgs is the total number of arguments queued in b. b.Len() is the
// number of statements, not arguments, so it must not be reported as NumArgs.
func batchNumArgs(b *pgx.Batch) int {
	if b == nil {
		return 0
	}
	n := 0
	for _, q := range b.QueuedQueries {
		if q != nil {
			n += len(q.Arguments)
		}
	}
	return n
}

func (d tracedStarterBatch) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	ctx, done := d.trace(ctx, QueryInfo{Name: "batch", SQL: "/* qlx: batch */", NumArgs: batchNumArgs(b)})
	return &tracedBatchResults{BatchResults: d.bs.SendBatch(ctx, b), done: done, start: time.Now()}
}

type tracedTx struct {
	pgx.Tx
	q traced
}

func (x tracedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return x.q.Query(ctx, sql, args...)
}

func (x tracedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return x.q.Exec(ctx, sql, args...)
}

func (x tracedTx) copyTo(ctx context.Context, w io.Writer, sql string) (pgconn.CommandTag, error) {
	ctx, done := x.q.trace(ctx, info(sql, 0))
	start := time.Now()
	tag, err := copyOutExec(ctx, x.Tx, w, sql)
	done(QueryResult{Duration: time.Since(start), Rows: tag.RowsAffected(), Err: err})
	return tag, err
}

func (x tracedTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	ctx, done := x.q.trace(ctx, QueryInfo{Name: "batch", SQL: "/* qlx: batch */", NumArgs: batchNumArgs(b)})
	start := time.Now()
	return &tracedBatchResults{BatchResults: x.Tx.SendBatch(ctx, b), done: done, start: start}
}

func (x tracedTx) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := x.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return tracedTx{tx, traced{tx, x.q.t}}, nil
}

type tracedBatchResults struct {
	pgx.BatchResults
	done  func(QueryResult)
	start time.Time
	rows  atomic.Int64 // rows read (Query/QueryRow) or affected (Exec), counted as results are read
	fin   atomic.Bool
}

func (r *tracedBatchResults) Exec() (pgconn.CommandTag, error) {
	tag, err := r.BatchResults.Exec()
	if err == nil {
		r.rows.Add(tag.RowsAffected())
	}
	return tag, err
}

func (r *tracedBatchResults) Query() (pgx.Rows, error) {
	rows, err := r.BatchResults.Query()
	if err != nil || rows == nil {
		return rows, err
	}
	return &tracedBatchRows{Rows: rows, parent: r}, nil
}

func (r *tracedBatchResults) QueryRow() pgx.Row {
	row := r.BatchResults.QueryRow()
	if row == nil {
		return row
	}
	return &tracedBatchRow{Row: row, parent: r}
}

type tracedBatchRows struct {
	pgx.Rows
	parent *tracedBatchResults
}

func (r *tracedBatchRows) Next() bool {
	ok := r.Rows.Next()
	if ok {
		r.parent.rows.Add(1)
	}
	return ok
}

type tracedBatchRow struct {
	pgx.Row
	parent *tracedBatchResults
	once   sync.Once // count each QueryRow result once, however often it is scanned
}

func (r *tracedBatchRow) Scan(dest ...any) error {
	err := r.Row.Scan(dest...)
	if err == nil {
		r.once.Do(func() { r.parent.rows.Add(1) })
	}
	return err
}

func (r *tracedBatchResults) Close() error {
	err := r.BatchResults.Close()
	if r.fin.CompareAndSwap(false, true) {
		r.done(QueryResult{Duration: time.Since(r.start), Rows: r.rows.Load(), Err: err})
	}
	return err
}

type traced struct {
	Querier
	t Tracer
}

func info(sql string, nargs int) QueryInfo {
	return QueryInfo{Name: qlx.QueryName(sql), Fingerprint: qlx.Stmt{SQL: sql}.Fingerprint(), SQL: sql, NumArgs: nargs}
}

func countBindArgs(args []any) int {
	n := 0
	for _, a := range args {
		if _, ok := a.(pgx.QueryExecMode); ok {
			continue
		}
		n++
	}
	return n
}

func (d traced) trace(ctx context.Context, qi QueryInfo) (context.Context, func(QueryResult)) {
	if d.t == nil {
		return ctx, func(QueryResult) {}
	}
	ctx, done := d.t.TraceQuery(ctx, qi)
	if done == nil {
		return ctx, func(QueryResult) {}
	}
	return ctx, done
}

func (d traced) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q := d.Querier
	if q == nil {
		q = nilQuerier{}
	}
	ctx, done := d.trace(ctx, info(sql, countBindArgs(args)))
	start := time.Now()
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		// Mirror run.go's query(): pgx returns nil rows on error, but a
		// non-pgx Querier may return rows alongside it; we drop them for
		// the caller, so close them here rather than leak the connection.
		if rows != nil {
			rows.Close()
		}
		done(QueryResult{Duration: time.Since(start), Err: err})
		return nil, err
	}
	return &tracedRows{Rows: rows, done: done, start: start}, nil
}

func (d traced) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q := d.Querier
	if q == nil {
		q = nilQuerier{}
	}
	ctx, done := d.trace(ctx, info(sql, countBindArgs(args)))
	start := time.Now()
	tag, err := q.Exec(ctx, sql, args...)
	done(QueryResult{Duration: time.Since(start), Rows: tag.RowsAffected(), Err: err})
	return tag, err
}

func (d traced) copyTo(ctx context.Context, w io.Writer, sql string) (pgconn.CommandTag, error) {
	q := d.Querier
	if q == nil {
		q = nilQuerier{}
	}
	ctx, done := d.trace(ctx, info(sql, 0))
	start := time.Now()
	tag, err := copyOutExec(ctx, q, w, sql)
	done(QueryResult{Duration: time.Since(start), Rows: tag.RowsAffected(), Err: err})
	return tag, err
}

type tracedRows struct {
	pgx.Rows
	done  func(QueryResult)
	start time.Time
	n     int64
	fin   atomic.Bool
}

func (r *tracedRows) Next() bool {
	ok := r.Rows.Next()
	if ok {
		r.n++
	} else {
		r.Close()
	}
	return ok
}

func (r *tracedRows) Close() {
	r.Rows.Close()
	if r.fin.CompareAndSwap(false, true) {
		r.done(QueryResult{Duration: time.Since(r.start), Rows: r.n, Err: r.Rows.Err()})
	}
}

// Stats are process-wide counters, cheap enough to leave on. The statement
// cache keeps its own (qlx.Cache.Stats).
var Stats counters

type counters struct {
	queries, errors, rows, retries atomic.Int64
	nanos                          atomic.Int64
}

// StatsSnapshot is a point-in-time copy of the counters.
type StatsSnapshot struct {
	Queries, Errors, RowsScanned, Retries int64
	TotalDuration                         time.Duration
}

// Snapshot copies the counters.
func (c *counters) Snapshot() StatsSnapshot {
	return StatsSnapshot{c.queries.Load(), c.errors.Load(), c.rows.Load(), c.retries.Load(), time.Duration(c.nanos.Load())}
}

// Reset zeroes the counters (for tests).
func (c *counters) Reset() {
	c.queries.Store(0)
	c.errors.Store(0)
	c.rows.Store(0)
	c.retries.Store(0)
	c.nanos.Store(0)
}

// CountRetry is a Retry.OnRetry that feeds Stats.
func CountRetry(int, error) { Stats.retries.Add(1) }

// StatsTracer is a Tracer that feeds Stats; combine it with another through
// Tracers.
type StatsTracer struct{}

// TraceQuery implements Tracer.
func (StatsTracer) TraceQuery(ctx context.Context, _ QueryInfo) (context.Context, func(QueryResult)) {
	return ctx, func(r QueryResult) {
		Stats.queries.Add(1)
		Stats.nanos.Add(int64(r.Duration))
		if r.Err != nil {
			Stats.errors.Add(1)
		}
	}
}

// Tracers fans one statement out to several tracers, in order.
type Tracers []Tracer

// TraceQuery implements Tracer.
func (ts Tracers) TraceQuery(ctx context.Context, i QueryInfo) (context.Context, func(QueryResult)) {
	dones := make([]func(QueryResult), 0, len(ts))
	for _, t := range ts {
		if t == nil {
			continue
		}
		var d func(QueryResult)
		ctx, d = t.TraceQuery(ctx, i)
		if d != nil {
			dones = append(dones, d)
		}
	}
	return ctx, func(r QueryResult) {
		for i := len(dones) - 1; i >= 0; i-- {
			dones[i](r)
		}
	}
}
