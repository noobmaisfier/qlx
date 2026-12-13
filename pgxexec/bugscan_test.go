package pgxexec_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noobmaisfier/qlx/pgxexec"
	"github.com/noobmaisfier/qlx/qt"
)

type txOnlyQuerier struct{}

func (txOnlyQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) { return nil, nil }
func (txOnlyQuerier) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (txOnlyQuerier) QueryRow(context.Context, string, ...any) pgx.Row       { return nil }
func (txOnlyQuerier) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) { return nil, nil }

func TestTracedAndObservedPreserveBatchSenderCapability(t *testing.T) {
	tr := pgxexec.Traced(txOnlyQuerier{}, pgxexec.StatsTracer{})
	if _, ok := tr.(pgxexec.BatchSender); ok {
		t.Fatal("Traced exposed BatchSender on non-BatchSender TxStarter")
	}
	if _, ok := tr.(pgxexec.TxStarter); !ok {
		t.Fatal("Traced lost TxStarter")
	}
	ob := pgxexec.Observed(txOnlyQuerier{}, func(context.Context, string, time.Duration, error) {})
	if _, ok := ob.(pgxexec.BatchSender); ok {
		t.Fatal("Observed exposed BatchSender on non-BatchSender TxStarter")
	}
	if _, ok := ob.(pgxexec.TxStarter); !ok {
		t.Fatal("Observed lost TxStarter")
	}
}

func TestBinaryCopyEncodePlansForQTScalarsAndInfinity(t *testing.T) {
	m := pgtype.NewMap()
	pgxexec.RegisterRangeTypes(m)
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		oid uint32
		val any
	}{
		{pgtype.TimestamptzOID, qt.TimestamptzInfinity},
		{pgtype.TimestamptzArrayOID, []qt.Timestamptz{qt.TimestamptzInfinity, qt.TimestamptzOf(t0)}},
		{pgtype.DateArrayOID, []qt.Date{qt.DateInfinity, qt.DateNegInfinity}},
		{pgtype.TimestampArrayOID, []qt.LocalTime{qt.LocalTimeInfinity}},
		{pgtype.NumericOID, qt.Numeric("1e20")},
		{pgtype.NumericArrayOID, []qt.Numeric{"1e20", "1.50", "NaN"}},
		{pgtype.TstzrangeOID, qt.Range[qt.Timestamptz]{Lower: &[]qt.Timestamptz{qt.TimestamptzOf(t0)}[0], Upper: &[]qt.Timestamptz{qt.TimestamptzInfinity}[0]}},
	}
	for _, tc := range cases {
		buf, err := m.Encode(tc.oid, pgtype.BinaryFormatCode, tc.val, nil)
		if err != nil || len(buf) == 0 {
			t.Errorf("oid=%d val=%T: binary encode failed: buf=%v err=%v", tc.oid, tc.val, buf, err)
		}
	}
}
