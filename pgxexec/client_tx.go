package pgxexec

import (
	"context"
	"io"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/noobmaisfier/qlx"
)

// The operations below put on Client (and on the Tx it hands to InTx) what the
// package-level functions already do, so a program holds one value and writes
//
//	err := client.InTx(ctx, pgx.TxOptions{}, pgxexec.Retry{}, func(ctx context.Context, tx *pgxexec.Tx) error {
//	    if _, err := tx.Exec(ctx, debit); err != nil {
//	        return err
//	    }
//	    _, err := tx.InsertMany(ctx, q.InsertInto(Ledger), rows, pgxexec.BulkOptions{})
//	    return err
//	})
//
// instead of passing client.Pool, client.Dialect and a hand-rendered statement
// to each package-level function. The package-level functions stay: they take
// any Querier, which is what a test or a custom executor passes. The methods
// that read rows into a type parameter (All, One, Maybe, Each,
// InsertManyReturning) are in client_tx_generic.go.

// Tx is a transaction started by Client.InTx. It runs statements with the
// client's dialect, shape cache and tracer, like Client does, and it is the
// same transaction for every call: commit and rollback belong to InTx.
type Tx struct {
	tx pgx.Tx
	c  *Client
}

// Pgx returns the underlying pgx transaction, for anything qlx does not wrap
// (LargeObjects, SendBatch, raw SQL). Do not commit or roll it back: InTx does.
func (t *Tx) Pgx() pgx.Tx { return t.tx }

// InTx runs fn in a transaction, retrying the whole function on a
// serialization failure or deadlock (see the package-level InTx). The
// statements fn runs through tx are traced when the client has a tracer.
func (c *Client) InTx(ctx context.Context, opts pgx.TxOptions, r Retry, fn func(ctx context.Context, tx *Tx) error) error {
	var starter TxStarter = c.Pool
	if s, ok := c.db.(TxStarter); ok {
		starter = s // keeps the tracer on the statements inside the transaction
	}
	return InTx(ctx, starter, opts, r, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &Tx{tx: tx, c: c})
	})
}

// Exec runs a statement that returns no rows inside the transaction.
func (t *Tx) Exec(ctx context.Context, st qlx.Statement, binds ...qlx.Binding) (pgconn.CommandTag, error) {
	sql, args, err := t.c.Shapes.Resolve(t.c.Dialect, st, binds...)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return t.tx.Exec(ctx, sql, withExecArgs(sql, args)...)
}

// ExecAffected runs st inside the transaction and reports how many rows
// PostgreSQL affected.
func (t *Tx) ExecAffected(ctx context.Context, st qlx.Statement, binds ...qlx.Binding) (int64, error) {
	tag, err := t.Exec(ctx, st, binds...)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ExecOne runs st inside the transaction and requires exactly one affected row
// (pgx.ErrNoRows when zero, pgx.ErrTooManyRows when more than one). Returning
// the error from InTx rolls back a multi-row match.
func (t *Tx) ExecOne(ctx context.Context, st qlx.Statement, binds ...qlx.Binding) error {
	n, err := t.ExecAffected(ctx, st, binds...)
	if err != nil {
		return err
	}
	return checkAffectedOne(n)
}

// Exists reports whether any row matches where in from inside the transaction.
func (t *Tx) Exists(ctx context.Context, from qlx.FromItem, where ...qlx.Pred) (bool, error) {
	return oneR[bool](ctx, t.tx, t.c.resolver(qlx.SelectExists(from, where...)), nil)
}

// InsertMany inserts rows in the transaction, in as many statements as the
// parameter limit needs (see the package-level InsertMany).
func (t *Tx) InsertMany(ctx context.Context, base qlx.InsertQuery, rows []qlx.RowAssigner, opt BulkOptions) (int64, error) {
	return InsertMany(ctx, t.tx, t.c.Dialect, base, rows, opt)
}

// CopyIn copies rows into the table of st with binary COPY, inside the
// transaction.
func (t *Tx) CopyIn(ctx context.Context, st qlx.CopyFromStdin, rows pgx.CopyFromSource) (int64, error) {
	return CopyIn(ctx, t.tx, st, rows)
}

// CopyOut streams COPY (... | table) TO STDOUT into w inside the transaction.
func (t *Tx) CopyOut(ctx context.Context, st qlx.CopyOut, w io.Writer) (int64, error) {
	return CopyOut(ctx, t.tx, t.c.Dialect, st, w)
}

// RunPipeline sends the pipeline's statements in one round trip inside the transaction.
func (t *Tx) RunPipeline(ctx context.Context, p *Pipeline) error {
	return p.Run(ctx, t.tx)
}

// Savepoint runs fn in a savepoint: if fn fails its work is rolled back and
// the error returned, and the transaction stays usable (see WithSavepoint).
func (t *Tx) Savepoint(ctx context.Context, name string, fn func(ctx context.Context) error) error {
	return WithSavepoint(ctx, t.tx, name, fn)
}

// ExecAffected runs st and reports how many rows PostgreSQL affected.
func (c *Client) ExecAffected(ctx context.Context, st qlx.Statement, binds ...qlx.Binding) (int64, error) {
	tag, err := c.Exec(ctx, st, binds...)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ExecOne runs st and requires exactly one affected row (pgx.ErrNoRows when
// zero, pgx.ErrTooManyRows when more than one). Outside a transaction,
// PostgreSQL has already committed before pgx.ErrTooManyRows is returned.
func (c *Client) ExecOne(ctx context.Context, st qlx.Statement, binds ...qlx.Binding) error {
	n, err := c.ExecAffected(ctx, st, binds...)
	if err != nil {
		return err
	}
	return checkAffectedOne(n)
}

// Exists reports whether any row matches where in from, using
// SELECT EXISTS (SELECT 1 FROM ... WHERE ...).
func (c *Client) Exists(ctx context.Context, from qlx.FromItem, where ...qlx.Pred) (bool, error) {
	return oneR[bool](ctx, c.db, c.resolver(qlx.SelectExists(from, where...)), nil)
}

// InsertMany inserts rows, splitting them to respect the parameter limit and
// running the statements in one transaction when more than one is needed.
func (c *Client) InsertMany(ctx context.Context, base qlx.InsertQuery, rows []qlx.RowAssigner, opt BulkOptions) (int64, error) {
	return InsertMany(ctx, c.db, c.Dialect, base, rows, opt)
}

// CopyIn copies rows into the table of st with binary COPY, the fastest bulk
// path.
func (c *Client) CopyIn(ctx context.Context, st qlx.CopyFromStdin, rows pgx.CopyFromSource) (int64, error) {
	return CopyIn(ctx, c.Pool, st, rows)
}

// CopyOut streams COPY (... | table) TO STDOUT into w.
func (c *Client) CopyOut(ctx context.Context, st qlx.CopyOut, w io.Writer) (int64, error) {
	return CopyOut(ctx, c.db, c.Dialect, st, w)
}

// RunPipeline sends the pipeline's statements in one round trip (see Pipeline).
func (c *Client) RunPipeline(ctx context.Context, p *Pipeline) error {
	if bs, ok := c.db.(BatchSender); ok {
		return p.Run(ctx, bs)
	}
	return p.Run(ctx, c.Pool)
}
