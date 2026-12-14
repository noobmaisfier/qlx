package pgxexec

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	q "github.com/noobmaisfier/qlx"
	"github.com/noobmaisfier/qlx/qt"
)

func TestFloat16ConversionBoundaries(t *testing.T) {
	cases := []struct {
		in   float32
		bits uint16
		back float32
	}{
		{0, 0x0000, 0},
		{float32(math.Copysign(0, -1)), 0x8000, float32(math.Copysign(0, -1))},
		{1, 0x3c00, 1},
		{-2, 0xc000, -2},
		{65504, 0x7bff, 65504},
		{float32(math.Ldexp(1, -14)), 0x0400, float32(math.Ldexp(1, -14))},
		{float32(math.Ldexp(1, -15)), 0x0200, float32(math.Ldexp(1, -15))},
		{float32(math.Ldexp(1, -24)), 0x0001, float32(math.Ldexp(1, -24))},
		{float32(math.Ldexp(1, -25)), 0x0000, 0}, // tie rounds to even (0)
	}
	for _, c := range cases {
		h, err := float32ToFloat16(c.in)
		if err != nil {
			t.Fatalf("float32ToFloat16(%v): %v", c.in, err)
		}
		if h != c.bits {
			t.Errorf("float32ToFloat16(%v) = 0x%04x, want 0x%04x", c.in, h, c.bits)
		}
		f, err := float16ToFloat32(h)
		if err != nil {
			t.Fatalf("float16ToFloat32(0x%04x): %v", h, err)
		}
		if math.Float32bits(f) != math.Float32bits(c.back) {
			t.Errorf("float16ToFloat32(0x%04x) = %v (0x%08x), want %v (0x%08x)", h, f, math.Float32bits(f), c.back, math.Float32bits(c.back))
		}
	}
	for _, bad := range []float32{65520, -65520, float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1))} {
		if _, err := float32ToFloat16(bad); err == nil {
			t.Errorf("float32ToFloat16(%v): expected error", bad)
		}
	}
	if _, err := float16ToFloat32(0x7c00); err == nil {
		t.Error("float16ToFloat32(Inf): expected error")
	}
}

func TestHalfVectorAndSparseVectorBinaryCodecs(t *testing.T) {
	m := pgtype.NewMap()
	RegisterRangeTypes(m)
	const (
		hvOID    = 91001
		hvArrOID = 91002
		svOID    = 91003
		svArrOID = 91004
	)
	RegisterHalfVectorType(m, hvOID, hvArrOID)
	RegisterSparseVectorType(m, svOID, svArrOID)

	// HalfVector binary & text round-trip, NULL, arrays.
	hvIn := qt.HalfVector{1.5, -2.25, 0}
	for _, fmtCode := range []int16{pgtype.BinaryFormatCode, pgtype.TextFormatCode} {
		buf, err := m.Encode(hvOID, fmtCode, hvIn, nil)
		if err != nil {
			t.Fatalf("halfvec encode (%d): %v", fmtCode, err)
		}
		var out qt.HalfVector
		if err := m.Scan(hvOID, fmtCode, buf, &out); err != nil || !reflect.DeepEqual(out, hvIn) {
			t.Fatalf("halfvec scan (%d): got=%v err=%v", fmtCode, out, err)
		}
		var nout qt.Null[qt.HalfVector]
		if err := m.Scan(hvOID, fmtCode, nil, &nout); err != nil || nout.Valid {
			t.Fatalf("halfvec NULL scan (%d): %+v %v", fmtCode, nout, err)
		}
	}
	hv2D := [][]qt.HalfVector{{{1, 2}, {3, 4}}, {{5, 6}, {7, 8}}}
	buf2D, err := m.Encode(hvArrOID, pgtype.BinaryFormatCode, hv2D, nil)
	if err != nil {
		t.Fatalf("halfvec[][] encode: %v", err)
	}
	var hv2DOut [][]qt.HalfVector
	if err := m.Scan(hvArrOID, pgtype.BinaryFormatCode, buf2D, &hv2DOut); err != nil || !reflect.DeepEqual(hv2DOut, hv2D) {
		t.Fatalf("halfvec[][] scan: got=%v err=%v", hv2DOut, err)
	}

	// SparseVector binary & text round-trip, zero drop, sorting, NULL, arrays.
	svIn := qt.SparseVector("{3:2,1:0.5,2:0}/5")
	for _, fmtCode := range []int16{pgtype.BinaryFormatCode, pgtype.TextFormatCode} {
		buf, err := m.Encode(svOID, fmtCode, svIn, nil)
		if err != nil {
			t.Fatalf("sparsevec encode (%d): %v", fmtCode, err)
		}
		var out qt.SparseVector
		if err := m.Scan(svOID, fmtCode, buf, &out); err != nil || out != "{1:0.5,3:2}/5" {
			t.Fatalf("sparsevec scan (%d): got=%q err=%v", fmtCode, out, err)
		}
		if err := m.Scan(svOID, fmtCode, nil, &out); err == nil {
			t.Errorf("sparsevec NULL into non-null (%d): expected error", fmtCode)
		}
		var nout qt.Null[qt.SparseVector]
		if err := m.Scan(svOID, fmtCode, nil, &nout); err != nil || nout.Valid {
			t.Fatalf("sparsevec NULL into Null (%d): %+v %v", fmtCode, nout, err)
		}
	}
	svEmpty := qt.SparseVector("{}/4")
	bufE, err := m.Encode(svOID, pgtype.BinaryFormatCode, svEmpty, nil)
	if err != nil {
		t.Fatalf("sparsevec empty encode: %v", err)
	}
	var svEmptyOut qt.SparseVector
	if err := m.Scan(svOID, pgtype.BinaryFormatCode, bufE, &svEmptyOut); err != nil || svEmptyOut != "{}/4" {
		t.Fatalf("sparsevec empty scan: got=%q err=%v", svEmptyOut, err)
	}
	sv2D := [][]qt.SparseVector{{"{1:1}/2", "{2:3}/2"}}
	svBuf2D, err := m.Encode(svArrOID, pgtype.BinaryFormatCode, sv2D, nil)
	if err != nil {
		t.Fatalf("sparsevec[][] encode: %v", err)
	}
	var sv2DOut [][]qt.SparseVector
	if err := m.Scan(svArrOID, pgtype.BinaryFormatCode, svBuf2D, &sv2DOut); err != nil || !reflect.DeepEqual(sv2DOut, sv2D) {
		t.Fatalf("sparsevec[][] scan: got=%v err=%v", sv2DOut, err)
	}

	for _, bad := range []qt.SparseVector{"bad", "{0:1}/2", "{3:1}/2", "{1:1,1:2}/2", "{1:NaN}/2", "{1:1}/0", "{1:1_0}/2"} {
		if _, err := m.Encode(svOID, pgtype.BinaryFormatCode, bad, nil); err == nil {
			t.Errorf("sparsevec bad %q: expected error", bad)
		}
	}
}

func TestLTreeBinaryCodecs(t *testing.T) {
	m := pgtype.NewMap()
	RegisterRangeTypes(m)
	RegisterLTreeType(m, "ltree", 92001, 92002)
	RegisterLTreeType(m, "lquery", 92003, 92004)
	RegisterLTreeType(m, "ltxtquery", 92005, 92006)

	buf, err := m.Encode(92001, pgtype.BinaryFormatCode, qt.LTree("Top.Science"), nil)
	if err != nil || len(buf) == 0 || buf[0] != ltreeBinaryVersion || string(buf[1:]) != "Top.Science" {
		t.Fatalf("ltree binary encode: %x err=%v", buf, err)
	}
	var lt qt.LTree
	if err := m.Scan(92001, pgtype.BinaryFormatCode, buf, &lt); err != nil || lt != "Top.Science" {
		t.Fatalf("ltree binary scan: %q err=%v", lt, err)
	}
	if err := m.Scan(92001, pgtype.BinaryFormatCode, nil, &lt); err == nil {
		t.Error("ltree NULL into non-null: expected error")
	}
	var nlt qt.Null[qt.LTree]
	if err := m.Scan(92001, pgtype.BinaryFormatCode, nil, &nlt); err != nil || nlt.Valid {
		t.Fatalf("ltree NULL into Null: %+v err=%v", nlt, err)
	}

	grid := [][]qt.LTree{{"a.b", "c.d"}, {"e.f", "g.h"}}
	gbuf, err := m.Encode(92002, pgtype.BinaryFormatCode, grid, nil)
	if err != nil {
		t.Fatalf("ltree[][] binary encode: %v", err)
	}
	var gout [][]qt.LTree
	if err := m.Scan(92002, pgtype.BinaryFormatCode, gbuf, &gout); err != nil || !reflect.DeepEqual(gout, grid) {
		t.Fatalf("ltree[][] binary scan: %v err=%v", gout, err)
	}
}

type mockCopyToer struct {
	sql  string
	data string
	rows int64
	err  error
}

func (m *mockCopyToer) CopyTo(_ context.Context, w io.Writer, sql string) (pgconn.CommandTag, error) {
	m.sql = sql
	if m.err != nil {
		return pgconn.CommandTag{}, m.err
	}
	if _, err := io.WriteString(w, m.data); err != nil {
		return pgconn.CommandTag{}, err
	}
	return pgconn.NewCommandTag("COPY " + string(rune('0'+m.rows))), nil
}

func TestCopyOutGuardsAndMock(t *testing.T) {
	d := q.Dialect{Version: q.PG18}
	st := q.CopyTableOut(q.TableRef{Schema: "public", Name: "users"})
	var buf bytes.Buffer

	if _, err := CopyOut(context.Background(), nil, d, st, &buf); !errors.Is(err, errNilQuerier) {
		t.Fatalf("nil db: want errNilQuerier, got %v", err)
	}
	if _, err := CopyOut(context.Background(), (*pgx.Conn)(nil), d, st, &buf); !errors.Is(err, errNilQuerier) {
		t.Fatalf("typed nil *pgx.Conn: want errNilQuerier, got %v", err)
	}
	if _, err := CopyOut(context.Background(), &mockCopyToer{}, d, st, nil); err == nil {
		t.Fatal("nil writer: expected error")
	}
	if _, err := CopyOut(context.Background(), "bad-db", d, st, &buf); err == nil {
		t.Fatal("unsupported db: expected error")
	}
	badStmt := q.CopyQueryOut(q.Select(q.Val("x")).From(q.TableRef{Name: "users"})) // no InlineArgs
	if _, err := CopyOut(context.Background(), &mockCopyToer{}, d, badStmt, &buf); !errors.Is(err, q.ErrParams) {
		t.Fatalf("non-inlined args: want ErrParams, got %v", err)
	}

	m := &mockCopyToer{data: "row1\nrow2\n", rows: 2}
	n, err := CopyOut(context.Background(), m, d, st, &buf)
	if err != nil || n != 2 || buf.String() != "row1\nrow2\n" || !strings.Contains(m.sql, `COPY "public"."users" TO STDOUT`) {
		t.Fatalf("CopyOut mock: n=%d err=%v buf=%q sql=%q", n, err, buf.String(), m.sql)
	}
}
