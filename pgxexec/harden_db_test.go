package pgxexec_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	q "github.com/noobmaisfier/qlx"
	fx "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/pgxexec"
	"github.com/noobmaisfier/qlx/qt"
)

// inGuardedTx is inRollbackTx on a connection whose type map knows the
// catalog and range types (the plain test pool has no AfterConnect hook).
func inGuardedTx(t *testing.T, f func(ctx context.Context, tx pgx.Tx)) {
	t.Helper()
	p := pool(t)
	ctx := context.Background()
	c, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	pgxexec.RegisterRangeTypes(c.Conn().TypeMap())
	tx, err := c.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	f(ctx, tx)
}

// COPY always uses the binary format. A column of a text-only type must make
// it fail with an error, never store text bytes as if they were binary.
func TestCopyInRefusesTextOnlyBinary(t *testing.T) {
	inGuardedTx(t, func(ctx context.Context, tx pgx.Tx) {
		if _, err := tx.Exec(ctx, "CREATE TEMP TABLE copy_textonly (m money, s text) ON COMMIT DROP"); err != nil {
			t.Fatal(err)
		}
		tbl := q.TableRef{Name: "copy_textonly"}
		mCol := q.NewCol[qt.Money](tbl, "m")
		sCol := q.NewCol[string](tbl, "s")

		// A binary-capable column still copies.
		if n, err := pgxexec.CopyIn(ctx, tx, q.CopyIn(tbl, sCol), pgxexec.CopyRows([][]any{{"keep"}})); err != nil || n != 1 {
			t.Fatalf("text column: n=%d err=%v", n, err)
		}

		if _, err := tx.Exec(ctx, "SAVEPOINT before_money_copy"); err != nil {
			t.Fatal(err)
		}
		n, err := pgxexec.CopyIn(ctx, tx, q.CopyIn(tbl, mCol), pgxexec.CopyRows([][]any{{qt.Money("$1234.56")}}))
		if err == nil {
			var stored string
			_ = tx.QueryRow(ctx, "SELECT m::text FROM copy_textonly WHERE m IS NOT NULL").Scan(&stored)
			t.Fatalf("money through binary COPY succeeded: n=%d, stored %q", n, stored)
		}
		if !strings.Contains(err.Error(), "binary") && !strings.Contains(err.Error(), "encode") {
			t.Errorf("error does not explain the binary-format refusal: %v", err)
		}
		t.Logf("money COPY error: %v", err)
		if _, rbErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT before_money_copy"); rbErr != nil {
			t.Fatalf("rollback to savepoint after the failed COPY: %v", rbErr)
		}
		var stored int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM copy_textonly WHERE m IS NOT NULL").Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if stored != 0 {
			t.Errorf("%d money values stored despite the error", stored)
		}
	})
}

type byteCodes []uint8

// Byte-element slices used to bypass the array guard: dimensions and lower
// bounds were lost in binary, and []byte received the whole array literal in
// text. Named byte slices are guarded now; bytea keeps working.
func TestByteSlicesRefuseLostArrayShape(t *testing.T) {
	inGuardedTx(t, func(ctx context.Context, tx pgx.Tx) {
		var bs []byte
		if err := tx.QueryRow(ctx, `SELECT '\x0102'::bytea`).Scan(&bs); err != nil || !reflect.DeepEqual(bs, []byte{1, 2}) {
			t.Fatalf("bytea into []byte = %v, %v", bs, err)
		}

		refused := func(name, sql string, dst any) {
			t.Helper()
			if err := tx.QueryRow(ctx, sql).Scan(dst); err == nil {
				t.Errorf("%s: %s was accepted silently", name, sql)
			}
		}
		var bc byteCodes
		refused("named uint8 slice, lower bound", `SELECT '[0:1]={1,2}'::int4[]`, &bc)
		bc = nil
		refused("named uint8 slice, 2-D", `SELECT '{{1,2},{3,4}}'::int4[]`, &bc)
		bc = nil
		if err := tx.QueryRow(ctx, `SELECT '{1,2}'::int4[]`).Scan(&bc); err != nil || !reflect.DeepEqual(bc, byteCodes{1, 2}) {
			t.Errorf("1-D into named uint8 slice = %v, %v", bc, err)
		}

		var raw []byte
		refused("[]byte, lower bound", `SELECT '[0:1]={1,2}'::int4[]`, &raw)
		raw = nil
		refused("[]byte, 2-D", `SELECT '{{1,2},{3,4}}'::int4[]`, &raw)

		// In text format the guard still covers named byte slices. An exact
		// []byte is pgx's bytea-shaped special case and keeps receiving the
		// raw text (upstream behaviour, unchanged here).
		textRefused := func(name, sql string) {
			t.Helper()
			var dst byteCodes
			if err := tx.QueryRow(ctx, sql, pgx.QueryExecModeSimpleProtocol).Scan(&dst); err == nil {
				t.Errorf("%s: text-format %s was accepted silently", name, sql)
			}
		}
		textRefused("named uint8 slice, lower bound", `SELECT '[0:1]={1,2}'::int4[]`)
		textRefused("named uint8 slice, 2-D", `SELECT '{{1,2},{3,4}}'::int4[]`)
		var bcText byteCodes
		if err := tx.QueryRow(ctx, `SELECT '{1,2}'::int4[]`, pgx.QueryExecModeSimpleProtocol).Scan(&bcText); err != nil || !reflect.DeepEqual(bcText, byteCodes{1, 2}) {
			t.Errorf("text-format 1-D named uint8 slice = %v, %v", bcText, err)
		}
	})
}

// A multirange is one array element even though it is a slice: a 2x1 array of
// them is 2-D and must be refused, not flattened into two elements. A [][]int32
// keeps its shape for bounds 1..n and refuses other lower bounds.
func TestArrayShapeAndBoundsAgainstServer(t *testing.T) {
	inGuardedTx(t, func(ctx context.Context, tx pgx.Tx) {
		var mrs []qt.Multirange[int32]
		if err := tx.QueryRow(ctx, `SELECT ARRAY[ARRAY['{[1,3)}'::int4multirange], ARRAY['{[5,7)}'::int4multirange]]`).Scan(&mrs); err == nil {
			t.Errorf("2x1 multirange array accepted as %v", mrs)
		}
		mrs = nil
		if err := tx.QueryRow(ctx, `SELECT ARRAY['{[1,3)}'::int4multirange, '{[5,7)}'::int4multirange]`).Scan(&mrs); err != nil || len(mrs) != 2 {
			t.Errorf("1-D multirange array = %v, %v", mrs, err)
		}

		var grid [][]int32
		if err := tx.QueryRow(ctx, `SELECT '{{1,2},{3,4}}'::int4[]`).Scan(&grid); err != nil || !reflect.DeepEqual(grid, [][]int32{{1, 2}, {3, 4}}) {
			t.Errorf("2-D int array = %v, %v", grid, err)
		}
		grid = nil
		if err := tx.QueryRow(ctx, `SELECT '[0:1][0:1]={{1,2},{3,4}}'::int4[]`).Scan(&grid); err == nil {
			t.Errorf("array with lower bounds accepted silently as %v", grid)
		}
	})
}

type oneResultBatch struct{ rows pgx.Rows }

func (b oneResultBatch) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, nil }
func (b oneResultBatch) Query() (pgx.Rows, error)         { return b.rows, nil }
func (b oneResultBatch) QueryRow() pgx.Row                { return nil }
func (b oneResultBatch) Close() error                     { return nil }
func (b oneResultBatch) Tx() pgx.Tx                       { return nil }

// BatchAll/BatchOne used to let pgx.RowToStructByName pick one of two embedded
// fields for the same column; they now use the same plan as All/One, which
// refuses the ambiguity.
func TestBatchAllRefusesAmbiguousEmbeddedFields(t *testing.T) {
	type A struct{ ID int64 }
	type B struct{ ID int64 }
	type R struct {
		A
		B
	}
	readers := map[string]func(pgx.BatchResults) error{
		"BatchAll": func(res pgx.BatchResults) error { _, err := pgxexec.BatchAll[R](res); return err },
		"BatchOne": func(res pgx.BatchResults) error { _, err := pgxexec.BatchOne[R](res); return err },
	}
	for name, read := range readers {
		t.Run(name, func(t *testing.T) {
			rows := &exhaustRows{fds: []pgconn.FieldDescription{{Name: "id"}}}
			err := read(oneResultBatch{rows: rows})
			if err == nil || !strings.Contains(err.Error(), "two struct fields") {
				t.Fatalf("err = %v, want the duplicate-field error", err)
			}
		})
	}
}

// The plan path still reads ordinary structs from a batch.
func TestBatchAllAndOneScanStructs(t *testing.T) {
	type u struct {
		ID    int64  `db:"id"`
		Email string `db:"email"`
	}
	inRollbackTx(t, pool(t), func(ctx context.Context, tx pgx.Tx) {
		var b pgxexec.Batch
		b.Queue(render(t, q.Select(q.Val(int64(1)).As("id"), q.Val("a@example.com").As("email")).UnionAll(
			q.Select(q.Val(int64(2)), q.Val("b@example.com")))))
		b.Queue(render(t, q.Select(fx.Users.ID, fx.Users.Email).From(fx.Users).Limit(1)))
		res, err := b.Send(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Close()
		all, err := pgxexec.BatchAll[u](res)
		if err != nil || len(all) != 2 || all[1].Email != "b@example.com" {
			t.Fatalf("BatchAll = %+v, %v", all, err)
		}
		if _, err := pgxexec.BatchOne[u](res); err != nil && !pgxexec.IsNoRows(err) {
			t.Fatalf("BatchOne = %v", err)
		}
	})
}
