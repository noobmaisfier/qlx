// Package pgxexec is a stand-in with the same generic entry points as the real
// one, so the analyzer's V018 can be tested without pgx.
package pgxexec

import q "github.com/noobmaisfier/qlx"

func All[R any](ctx any, db any, st q.Statement) ([]R, error) { return nil, nil }
func One[R any](ctx any, db any, st q.Statement) (R, error)   { var r R; return r, nil }
func Maybe[R any](ctx any, db any, st q.Statement) (R, error) { var r R; return r, nil }
func Exists(ctx any, db any, d any, from q.FromItem, where ...q.Pred) (bool, error) {
	return false, nil
}
func InsertMany(ctx any, db any, d any, base q.InsertQuery, rows []q.RowAssigner) error { return nil }
func InsertManyReturning[R any](ctx any, db any, d any, base q.InsertQuery, rows []q.RowAssigner) ([]R, error) {
	return nil, nil
}
func ExecAffected(ctx any, db any, st q.Stmt, binds ...q.Binding) (int64, error) { return 0, nil }
func ExecOne(ctx any, db any, st q.Stmt, binds ...q.Binding) error               { return nil }
func CopyIn(ctx any, db any, st q.CopyFromStdin, rows any) (int64, error)        { return 0, nil }

type Batch struct{}

func (b *Batch) Queue(st q.Stmt, binds ...q.Binding) *Batch { return b }

type Client struct{}

func NewStatic1[R any, A any](d any, s q.Statement, a A) R { var r R; return r }

// Page stands for the Go 1.27 generic methods Client.Page[R] and Tx.Page[R].
func (c *Client) Page(ctx any, base q.SelectQuery, sorts any, req any) (any, error) { return nil, nil }
func (c *Client) Exists(ctx any, from q.FromItem, where ...q.Pred) (bool, error)    { return false, nil }
func (c *Client) InsertMany(ctx any, base q.InsertQuery, rows []q.RowAssigner) error {
	return nil
}
func (c *Client) InsertManyReturning(ctx any, base q.InsertQuery, rows []q.RowAssigner) (any, error) {
	return nil, nil
}

type Tx struct{}

func (t *Tx) Page(ctx any, base q.SelectQuery, sorts any, req any) (any, error) { return nil, nil }
func (t *Tx) Exists(ctx any, from q.FromItem, where ...q.Pred) (bool, error)    { return false, nil }
func (t *Tx) InsertMany(ctx any, base q.InsertQuery, rows []q.RowAssigner) error {
	return nil
}
func (t *Tx) InsertManyReturning(ctx any, base q.InsertQuery, rows []q.RowAssigner) (any, error) {
	return nil, nil
}

func Page[R any](c *Client, ctx any, base q.SelectQuery, sorts any, req any) (any, error) {
	return nil, nil
}
