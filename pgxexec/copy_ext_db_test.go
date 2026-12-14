package pgxexec_test

import (
	"bytes"
	"context"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	q "github.com/noobmaisfier/qlx"
	fx "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/pgxexec"
	"github.com/noobmaisfier/qlx/qt"
)

func TestCopyOutEndToEnd(t *testing.T) {
	p := pool(t)
	d := q.Dialect{Version: q.PG18}

	// Verify CopyOut through pgx.Tx, *pgx.Conn, *pgconn.PgConn, Traced and Observed.
	inRollbackTx(t, p, func(ctx context.Context, tx pgx.Tx) {
		U := fx.Users
		if _, err := pgxexec.CopyIn(ctx, tx, q.CopyIn(U, U.Email), pgxexec.CopyRows([][]any{
			{"co-a@example.com"},
			{"co-b@example.com"},
		})); err != nil {
			t.Fatalf("CopyIn setup: %v", err)
		}

		qOut := q.CopyQueryOut(
			q.Select(U.Email).From(U).Where(U.Email.HasPrefix("co-")).OrderBy(U.Email.Asc()),
		).With(q.WithFormat(q.CopyCSV), q.WithHeader(1)).InlineArgs()

		var tracedCalls atomic.Int32
		tracedDB := pgxexec.Traced(tx, tracerFunc(func(ctx context.Context, qi pgxexec.QueryInfo) (context.Context, func(pgxexec.QueryResult)) {
			return ctx, func(r pgxexec.QueryResult) {
				if r.Err == nil && r.Rows == 2 && strings.Contains(qi.SQL, "TO STDOUT") {
					tracedCalls.Add(1)
				}
			}
		}))
		var buf bytes.Buffer
		n, err := pgxexec.CopyOut(ctx, tracedDB, d, qOut, &buf)
		wantCSV := "email\nco-a@example.com\nco-b@example.com\n"
		if err != nil || n != 2 || buf.String() != wantCSV || tracedCalls.Load() != 1 {
			t.Fatalf("Traced CopyOut: n=%d err=%v traced=%d buf=%q", n, err, tracedCalls.Load(), buf.String())
		}

		var obsCalls atomic.Int32
		obsDB := pgxexec.Observed(tx, func(_ context.Context, sql string, _ time.Duration, err error) {
			if err == nil && strings.Contains(sql, "TO STDOUT") {
				obsCalls.Add(1)
			}
		})
		buf.Reset()
		if n, err = pgxexec.CopyOut(ctx, obsDB, d, qOut, &buf); err != nil || n != 2 || obsCalls.Load() != 1 {
			t.Fatalf("Observed CopyOut: n=%d err=%v obs=%d", n, err, obsCalls.Load())
		}

		buf.Reset()
		if n, err = pgxexec.CopyOut(ctx, tx.Conn(), d, qOut, &buf); err != nil || n != 2 || buf.String() != wantCSV {
			t.Fatalf("*pgx.Conn CopyOut: n=%d err=%v buf=%q", n, err, buf.String())
		}

		buf.Reset()
		if n, err = pgxexec.CopyOut(ctx, tx.Conn().PgConn(), d, qOut, &buf); err != nil || n != 2 || buf.String() != wantCSV {
			t.Fatalf("*pgconn.PgConn CopyOut: n=%d err=%v buf=%q", n, err, buf.String())
		}
	})

	// Verify Client.CopyOut, Tx.CopyOut, CopyTableOut, and *pgxpool.Pool directly
	// using a temporary isolated table created outside a rollback-only tx.
	ctx := context.Background()
	cl, err := pgxexec.Connect(ctx, os.Getenv("QLX_TEST_DSN"), pgxexec.ConnectOptions{})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer cl.Close()

	if _, err := cl.Pool.Exec(ctx, `CREATE TEMP TABLE IF NOT EXISTS copy_out_dummy (id int)`); err != nil {
		t.Fatal(err)
	}
	tbl := fx.Users
	email := "co-client-" + time.Now().UTC().Format("150405.000000000") + "@example.com"
	defer func() { _, _ = cl.Pool.Exec(ctx, `DELETE FROM public.users WHERE email = $1`, email) }()

	if _, err := cl.CopyIn(ctx, q.CopyIn(tbl, tbl.Email), pgxexec.CopyRows([][]any{{email}})); err != nil {
		t.Fatalf("Client.CopyIn: %v", err)
	}

	var clBuf bytes.Buffer
	qOut := q.CopyQueryOut(q.Select(tbl.Email).From(tbl).Where(tbl.Email.Eq(email))).InlineArgs()
	if n, err := cl.CopyOut(ctx, qOut, &clBuf); err != nil || n != 1 || clBuf.String() != email+"\n" {
		t.Fatalf("Client.CopyOut: n=%d err=%v buf=%q", n, err, clBuf.String())
	}

	var poolBuf bytes.Buffer
	if n, err := pgxexec.CopyOut(ctx, cl.Pool, cl.Dialect, qOut, &poolBuf); err != nil || n != 1 || poolBuf.String() != email+"\n" {
		t.Fatalf("Pool CopyOut: n=%d err=%v buf=%q", n, err, poolBuf.String())
	}

	if err := cl.InTx(ctx, pgx.TxOptions{}, pgxexec.Retry{}, func(ctx context.Context, tx *pgxexec.Tx) error {
		var txBuf bytes.Buffer
		n, err := tx.CopyOut(ctx, q.CopyTableOut(tbl, tbl.Email), &txBuf)
		if err != nil {
			return err
		}
		if n < 1 || !strings.Contains(txBuf.String(), email) {
			t.Errorf("Tx.CopyOut(CopyTableOut): n=%d buf=%q", n, txBuf.String())
		}
		return nil
	}); err != nil {
		t.Fatalf("InTx CopyOut: %v", err)
	}
}

func TestLTreeBinaryAndArraysAgainstServer(t *testing.T) {
	ctx := context.Background()
	p := pool(t)
	if _, err := p.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS ltree"); err != nil {
		t.Skipf("ltree extension not available: %v", err)
	}
	cl, err := pgxexec.Connect(ctx, os.Getenv("QLX_TEST_DSN"), pgxexec.ConnectOptions{})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer cl.Close()

	// Create a persistent test table inside a dedicated temp connection or clean up after.
	const tblName = "qlx_ltree_test_tbl"
	if _, err := cl.Pool.Exec(ctx, "DROP TABLE IF EXISTS "+tblName); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Pool.Exec(ctx, "CREATE TABLE "+tblName+" (id int4, path ltree NOT NULL, opt_path ltree, paths ltree[][])"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = cl.Pool.Exec(ctx, "DROP TABLE IF EXISTS "+tblName) }()

	ltTbl := q.TableRef{Schema: "public", Name: tblName}
	idCol := q.NewNumCol[int32](ltTbl, "id")
	pathCol := q.NewCol[qt.LTree](ltTbl, "path")
	optCol := q.NewCol[qt.Null[qt.LTree]](ltTbl, "opt_path")
	arrCol := q.NewCol[[][]qt.LTree](ltTbl, "paths")

	grid := [][]qt.LTree{{"a.b", "c.d"}, {"e.f", "g.h"}}
	if n, err := cl.CopyIn(ctx, q.CopyIn(ltTbl, idCol, pathCol, optCol, arrCol), pgxexec.CopyRows([][]any{
		{int32(1), qt.LTree("Top.Science"), qt.None[qt.LTree](), grid},
		{int32(2), qt.LTree("Top.Art"), qt.Some(qt.LTree("Top.Art.Music")), grid},
	})); err != nil || n != 2 {
		t.Fatalf("CopyIn ltree: n=%d err=%v", n, err)
	}

	type ltreeRow struct {
		ID      int32             `db:"id"`
		Path    qt.LTree          `db:"path"`
		OptPath qt.Null[qt.LTree] `db:"opt_path"`
		Paths   [][]qt.LTree      `db:"paths"`
	}
	got, err := cl.All[ltreeRow](ctx, q.Select(idCol, pathCol, optCol, arrCol).From(ltTbl).OrderBy(idCol.Asc()))
	if err != nil || len(got) != 2 {
		t.Fatalf("Select ltree: got=%+v err=%v", got, err)
	}
	if got[0].Path != "Top.Science" || got[0].OptPath.Valid || !reflect.DeepEqual(got[0].Paths, grid) {
		t.Fatalf("row 0 mismatch: %+v", got[0])
	}
	if got[1].Path != "Top.Art" || !got[1].OptPath.Valid || got[1].OptPath.V != "Top.Art.Music" {
		t.Fatalf("row 1 mismatch: %+v", got[1])
	}

	// Simple protocol 1D/2D ltree[] + lquery / ltxtquery round-trips.
	clSimple, err := pgxexec.Connect(ctx, os.Getenv("QLX_TEST_DSN"), pgxexec.ConnectOptions{Mode: pgxexec.Simple})
	if err != nil {
		t.Fatalf("Connect simple: %v", err)
	}
	defer clSimple.Close()

	ltQ := q.NewPgType[qt.LQuery]("public", "lquery")
	lxQ := q.NewPgType[qt.LTxtQuery]("public", "ltxtquery")
	lqOut, err := clSimple.One[qt.LQuery](ctx, q.Select(q.Cast(q.Val(qt.LQuery("Top.*")), ltQ)))
	if err != nil || lqOut != "Top.*" {
		t.Fatalf("lquery simple: %q err=%v", lqOut, err)
	}
	lxOut, err := clSimple.One[qt.LTxtQuery](ctx, q.Select(q.Cast(q.Val(qt.LTxtQuery("Top & Science")), lxQ)))
	if err != nil || lxOut != "Top & Science" {
		t.Fatalf("ltxtquery simple: %q err=%v", lxOut, err)
	}

	var binBuf bytes.Buffer
	n, err := cl.CopyOut(ctx, q.CopyQueryOut(q.Select(idCol, pathCol).From(ltTbl).OrderBy(idCol.Asc())).With(q.WithFormat(q.CopyBinary)).InlineArgs(), &binBuf)
	if err != nil || n != 2 || !bytes.HasPrefix(binBuf.Bytes(), []byte("PGCOPY\n\xff\r\n\x00")) {
		t.Fatalf("CopyOut binary ltree: n=%d err=%v header=%x", n, err, binBuf.Bytes())
	}
}
