package pgxexec_test

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/pgcat/ext/ltree"
	"github.com/noobmaisfier/qlx/pgxexec"
	"github.com/noobmaisfier/qlx/qt"
)

type auditTracer struct{ infos []pgxexec.QueryInfo }

func (tr *auditTracer) TraceQuery(ctx context.Context, qi pgxexec.QueryInfo) (context.Context, func(pgxexec.QueryResult)) {
	tr.infos = append(tr.infos, qi)
	return ctx, nil
}

type fakeQuerier struct{}

func (fakeQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) { return nil, nil }
func (fakeQuerier) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func TestRegisterRangeTypesIdempotent(t *testing.T) {
	m := pgtype.NewMap()
	pgxexec.RegisterRangeTypes(m)
	enc1 := len(m.TryWrapEncodePlanFuncs)
	scan1 := len(m.TryWrapScanPlanFuncs)
	for range 5 {
		pgxexec.RegisterRangeTypes(m)
	}
	if len(m.TryWrapEncodePlanFuncs) != enc1 {
		t.Fatalf("TryWrapEncodePlanFuncs grew: %d -> %d", enc1, len(m.TryWrapEncodePlanFuncs))
	}
	if len(m.TryWrapScanPlanFuncs) != scan1 {
		t.Fatalf("TryWrapScanPlanFuncs grew: %d -> %d", scan1, len(m.TryWrapScanPlanFuncs))
	}
	pgxexec.RegisterRangeTypes(nil)
}

func TestTracedAndObservedNilGuards(t *testing.T) {
	ctx := context.Background()
	for _, w := range []pgxexec.Querier{
		pgxexec.Traced(nil, nil),
		pgxexec.Traced(nil, &auditTracer{}),
		pgxexec.Observed(nil, nil),
		pgxexec.Observed(nil, func(context.Context, string, time.Duration, error) {}),
	} {
		if _, err := w.Exec(ctx, "SELECT 1"); err == nil {
			t.Fatal("expected error from nil Querier wrapper Exec")
		}
		if _, err := w.Query(ctx, "SELECT 1"); err == nil {
			t.Fatal("expected error from nil Querier wrapper Query")
		}
	}
	if _, err := pgxexec.Traced(fakeQuerier{}, nil).Exec(ctx, "SELECT 1"); err != nil {
		t.Fatalf("Traced(db, nil).Exec: %v", err)
	}
	if _, err := pgxexec.Observed(fakeQuerier{}, nil).Exec(ctx, "SELECT 1"); err != nil {
		t.Fatalf("Observed(db, nil).Exec: %v", err)
	}
}

func TestVectorBinaryAndArrayCodec(t *testing.T) {
	m := pgtype.NewMap()
	const vecOID, vecArrOID = 50001, 50002
	pgxexec.RegisterVectorType(m, vecOID, vecArrOID)

	// Binary encode/decode round-trip (used by pgxexec.CopyIn / COPY OUT / queries).
	in := qt.Vector{1, 2.5, -3}
	ep := m.PlanEncode(vecOID, pgtype.BinaryFormatCode, in)
	if ep == nil {
		t.Fatal("no binary encode plan for qt.Vector")
	}
	wire, err := ep.Encode(in, nil)
	if err != nil {
		t.Fatalf("binary encode: %v", err)
	}
	wantLen := 4 + 4*len(in)
	if len(wire) != wantLen {
		t.Fatalf("wire len=%d, want %d", len(wire), wantLen)
	}
	if binary.BigEndian.Uint16(wire[0:2]) != 3 || binary.BigEndian.Uint16(wire[2:4]) != 0 {
		t.Fatalf("unexpected header: %x", wire[:4])
	}
	var out qt.Vector
	sp := m.PlanScan(vecOID, pgtype.BinaryFormatCode, &out)
	if sp == nil {
		t.Fatal("no binary scan plan for *qt.Vector")
	}
	if err := sp.Scan(wire, &out); err != nil {
		t.Fatalf("binary scan: %v", err)
	}
	if !reflect.DeepEqual(out, in) {
		t.Fatalf("round-trip got %v, want %v", out, in)
	}

	// Null qt.Vector and qt.Null[qt.Vector] encode as SQL NULL (nil, nil) in binary.
	for _, nv := range []any{qt.Vector(nil), qt.Null[qt.Vector]{}} {
		p := m.PlanEncode(vecOID, pgtype.BinaryFormatCode, nv)
		if p == nil {
			t.Fatalf("no binary encode plan for %T", nv)
		}
		b, err := p.Encode(nv, nil)
		if err != nil || b != nil {
			t.Fatalf("encode NULL %T: got=%v err=%v", nv, b, err)
		}
	}

	// Invalid values fail cleanly instead of writing malformed binary wire bytes.
	for _, bad := range []qt.Vector{
		{},
		{float32(math.NaN())},
		{float32(math.Inf(1))},
	} {
		if _, err := ep.Encode(bad, nil); err == nil {
			t.Errorf("expected binary encode error for %v", bad)
		}
	}

	// Binary encode/scan for []qt.Vector array (= ANY($1)).
	arr := []qt.Vector{{1, 0}, {0, 2}}
	aep := m.PlanEncode(vecArrOID, pgtype.BinaryFormatCode, arr)
	if aep == nil {
		t.Fatal("no binary encode plan for []qt.Vector")
	}
	awire, err := aep.Encode(arr, nil)
	if err != nil {
		t.Fatalf("array binary encode: %v", err)
	}
	var aout []qt.Vector
	asp := m.PlanScan(vecArrOID, pgtype.BinaryFormatCode, &aout)
	if asp == nil {
		t.Fatal("no binary scan plan for *[]qt.Vector")
	}
	if err := asp.Scan(awire, &aout); err != nil {
		t.Fatalf("array binary scan: %v", err)
	}
	if !reflect.DeepEqual(aout, arr) {
		t.Fatalf("array round-trip got %v, want %v", aout, arr)
	}
}

func TestExecuteAndArrayEmptyLivePG(t *testing.T) {
	p := pool(t)
	inRollbackTx(t, p, func(ctx context.Context, tx pgx.Tx) {
		// R7: Execute with bound parameters works via pgxexec (simple protocol),
		// and ExecuteInline works even inside pgxexec.Batch.
		pid := q.NewParam[int64]()
		if _, err := tx.Exec(ctx, "INSERT INTO users (email, balance) VALUES ('prep@test.local', 7)"); err != nil {
			t.Fatal(err)
		}
		prep := q.Prepare("audit_exec_stmt", q.Select(Users.Email).From(Users).Where(Users.Balance.EqX(pid)), q.Declare(pid, q.PgInt8))
		if _, err := pgxexec.Exec(ctx, tx, render(t, prep)); err != nil {
			t.Fatalf("PREPARE: %v", err)
		}
		tr := &auditTracer{}
		got, err := pgxexec.One[string](ctx, pgxexec.Traced(tx, tr), render(t, q.Execute("audit_exec_stmt", int64(7))))
		if err != nil || got != "prep@test.local" {
			t.Fatalf("Execute via pgxexec.One: got=%q err=%v", got, err)
		}
		if len(tr.infos) == 0 || tr.infos[len(tr.infos)-1].NumArgs != 1 {
			t.Fatalf("Traced NumArgs mismatch for Execute: %+v", tr.infos)
		}

		var batch pgxexec.Batch
		batch.Queue(render(t, q.ExecuteInline("audit_exec_stmt", int64(7))))
		br, err := batch.Send(ctx, tx)
		if err != nil {
			t.Fatalf("Batch.Send ExecuteInline: %v", err)
		}
		bGot, bErr := pgxexec.BatchOne[string](br)
		_ = br.Close()
		if bErr != nil || bGot != "prep@test.local" {
			t.Fatalf("Batch ExecuteInline: got=%q err=%v", bGot, bErr)
		}

		// Batch refuses bound Execute with a clear error instead of server mismatch.
		var badBatch pgxexec.Batch
		badBatch.Queue(render(t, q.Execute("audit_exec_stmt", int64(7))))
		if _, err := badBatch.Send(ctx, tx); err == nil {
			t.Fatal("expected error queuing bound Execute in Batch")
		}

		// R2: empty ArrayExpr.Contains / ContainedBy / Overlaps bind '{}' not NULL.
		arrLit := q.Cast(q.Val([]string{"a", "b"}), q.ArrayOf(q.PgText))
		arrExpr := q.ArrayExpr[string]{Expr: arrLit}
		if ok, err := pgxexec.One[bool](ctx, tx, render(t, q.Select(q.Test(arrExpr.Contains())))); err != nil || !ok {
			t.Fatalf("arr @> '{}': ok=%v err=%v", ok, err)
		}
		if ok, err := pgxexec.One[bool](ctx, tx, render(t, q.Select(q.Test(arrExpr.Overlaps())))); err != nil || ok {
			t.Fatalf("arr && '{}': ok=%v err=%v", ok, err)
		}
		// Ensure Users table column ArrayCol works too:
		if _, err := tx.Exec(ctx, "INSERT INTO users (email, balance) VALUES ('arr@test.local', 0)"); err != nil {
			t.Fatal(err)
		}
		if cnt, err := pgxexec.One[int64](ctx, tx, render(t, q.Select(q.CountAll()).From(Users).Where(Users.Email.Eq("arr@test.local"), Users.Email.IsNotNull()))); err != nil || cnt != 1 {
			t.Fatalf("sanity count: cnt=%d err=%v", cnt, err)
		}
	})
}

func TestLTreeQueryArrayLivePG(t *testing.T) {
	p := pool(t)
	ctx := context.Background()
	c, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS ltree"); err != nil {
		t.Skipf("ltree not available: %v", err)
	}
	cl, err := pgxexec.Connect(ctx, os.Getenv("QLX_TEST_DSN"), pgxexec.ConnectOptions{})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer cl.Close()
	ok, err := cl.One[bool](ctx, q.Select(ltree.OpQLtreeLquery(
		q.Cast(q.Val("Top.Science.Physics"), q.NewPgType[qt.LTree]("public", "ltree")),
		q.Val([]qt.LQuery{"*.Science.*"}),
	)))
	if err != nil || !ok {
		t.Fatalf("ltree ? []qt.LQuery via Connect: ok=%v err=%v", ok, err)
	}
}
