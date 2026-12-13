package pgxexec

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	qlx "github.com/noobmaisfier/qlx"
	"github.com/noobmaisfier/qlx/qt"
)

// fakeLoadRows is a pgx.Rows over canned []any rows, for loadTypesInto's
// two catalog queries (int64/string columns only) and VerifyRow's fake DB.
type fakeLoadRows struct {
	pgx.Rows
	rows [][]any
	idx  int
	cur  []any
}

func (r *fakeLoadRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.cur = r.rows[r.idx]
	r.idx++
	return true
}

func (r *fakeLoadRows) Scan(dest ...any) error {
	for i, d := range dest {
		switch p := d.(type) {
		case *int64:
			*p = r.cur[i].(int64)
		case *string:
			*p = r.cur[i].(string)
		default:
			return fmt.Errorf("fakeLoadRows.Scan: unsupported destination %T", d)
		}
	}
	return nil
}

func (r *fakeLoadRows) Err() error { return nil }
func (r *fakeLoadRows) Close()     {}
func (r *fakeLoadRows) CommandTag() pgconn.CommandTag {
	return pgconn.CommandTag{}
}

// fakeLoadDB answers loadTypesInto's queries by content (the ranges query
// mentions pg_range) and Prepare for VerifyRow.
type fakeLoadDB struct {
	fields []pgconn.FieldDescription
	types  [][]any
	ranges [][]any
}

func (db fakeLoadDB) Prepare(context.Context, string, string) (*pgconn.StatementDescription, error) {
	return &pgconn.StatementDescription{Fields: db.fields}, nil
}

func (db fakeLoadDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "pg_range") {
		return &fakeLoadRows{rows: db.ranges}, nil
	}
	return &fakeLoadRows{rows: db.types}, nil
}

// A domain over a custom range only resolves after the range section runs,
// so LoadTypes registers domains a second time there — while keeping the
// first pass a range whose subtype is a domain relies on.
func TestLoadTypesDomainOverCustomRange(t *testing.T) {
	const (
		customRangeOID   = 900001
		customRangeArr   = 900002
		domainRangeOID   = 900003 // domain over the custom range
		domainRangeArr   = 900004
		domainRange2OID  = 900005 // domain over that domain
		domainIntOID     = 900010 // domain over int4, a range subtype
		domainIntArr     = 900011
		domainSubtypeOID = 900020 // range over the int4 domain
		domainSubtypeArr = 900021
	)
	db := fakeLoadDB{
		types: [][]any{
			{int64(domainRangeOID), "domrange", "d", int64(customRangeOID), int64(domainRangeArr)},
			{int64(domainRange2OID), "domrange2", "d", int64(domainRangeOID), int64(900006)},
			{int64(domainIntOID), "domint", "d", int64(pgtype.Int4OID), int64(domainIntArr)},
		},
		ranges: [][]any{
			{int64(customRangeOID), "myrange", "r", int64(pgtype.Int4OID), int64(0), int64(customRangeArr)},
			{int64(domainSubtypeOID), "domsubrange", "r", int64(domainIntOID), int64(0), int64(domainSubtypeArr)},
		},
	}
	m := pgtype.NewMap()
	RegisterRangeTypes(m)
	if err := loadTypesInto(context.Background(), db, m); err != nil {
		t.Fatal(err)
	}
	isWrappedRange := func(oid uint32) bool {
		dt, ok := m.TypeForOID(oid)
		if !ok {
			return false
		}
		_, wrapped := dt.Codec.(qtRangeCodec)
		return wrapped
	}
	if !isWrappedRange(customRangeOID) {
		t.Errorf("custom range OID %d: codec not qtRangeCodec", customRangeOID)
	}
	// First pass: the int4 domain exists before the ranges run, so the
	// range over it registered (with a wrapped codec).
	if _, ok := m.TypeForOID(domainIntOID); !ok {
		t.Errorf("domain over int4 OID %d not registered (first pass)", domainIntOID)
	}
	if !isWrappedRange(domainSubtypeOID) {
		t.Errorf("range over domain subtype OID %d: codec not qtRangeCodec (first domain pass missing?)", domainSubtypeOID)
	}
	// Second pass: domains over the custom range (and over such a domain)
	// resolve after the range section, inheriting its wrapped codec.
	if !isWrappedRange(domainRangeOID) {
		t.Errorf("domain over custom range OID %d: codec not qtRangeCodec (second domain pass missing?)", domainRangeOID)
	}
	if !isWrappedRange(domainRange2OID) {
		t.Errorf("domain over domain-over-range OID %d: codec not qtRangeCodec", domainRange2OID)
	}
	if dt, ok := m.TypeForOID(domainRangeArr); !ok {
		t.Errorf("domain array OID %d not registered", domainRangeArr)
	} else if _, isArray := dt.Codec.(*pgtype.ArrayCodec); !isArray {
		t.Errorf("domain array OID %d codec = %T, want ArrayCodec", domainRangeArr, dt.Codec)
	}

	// End to end: bytes encoded as the custom range scan back through the
	// domain-over-range OID into a Null[Range].
	good := qt.Range[int32]{Lower: p32(1), Upper: p32(5), LowerInc: true}
	wire, err := m.Encode(customRangeOID, pgtype.BinaryFormatCode, good, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got qt.Null[qt.Range[int32]]
	if err := m.Scan(domainRangeOID, pgtype.BinaryFormatCode, wire, &got); err != nil {
		t.Fatalf("scan through domain-over-range OID: %v", err)
	}
	if !got.Valid || !reflect.DeepEqual(got.V, good) {
		t.Errorf("scan through domain OID = %+v valid=%v, want %+v", got.V, got.Valid, good)
	}
}

// The same unwrapped plan VerifyRow refuses, seen directly: a plain
// *pgtype.RangeCodec/MultirangeCodec hands Null[Range]/Null[Multirange] to
// pgx's sql.Scanner plan, while a Null[string] legitimately takes it.
func TestUnwrappedRangeSQLScannerPlan(t *testing.T) {
	m := rangeTestMap()
	int4t, ok := m.TypeForOID(pgtype.Int4OID)
	if !ok {
		t.Fatal("int4 type missing")
	}
	rangeT, ok := m.TypeForOID(pgtype.Int4rangeOID)
	if !ok {
		t.Fatal("int4range type missing")
	}
	// Plain codecs on fresh custom OIDs — RegisterRangeTypes has wrapped
	// the standard ones, so use new OIDs and do not wrap these.
	const plainRangeOID, plainMultiOID = 900200, 900201
	m.RegisterType(&pgtype.Type{Name: "app.plain_range", OID: plainRangeOID, Codec: &pgtype.RangeCodec{ElementType: int4t}})
	m.RegisterType(&pgtype.Type{Name: "app.plain_multi", OID: plainMultiOID, Codec: &pgtype.MultirangeCodec{ElementType: rangeT}})

	var nr qt.Null[qt.Range[int32]]
	plan := m.PlanScan(plainRangeOID, pgtype.BinaryFormatCode, &nr)
	if got := reflect.TypeOf(plan).String(); got != "*pgtype.scanPlanCodecSQLScanner" {
		t.Fatalf("plain range into Null[Range] plan = %s, want *pgtype.scanPlanCodecSQLScanner", got)
	}
	if !unwrappedRangeSQLScannerPlan(plan, &nr) {
		t.Error("unwrappedRangeSQLScannerPlan(plain range, Null[Range]) = false, want true")
	}
	var nm qt.Null[qt.Multirange[int32]]
	plan = m.PlanScan(plainMultiOID, pgtype.BinaryFormatCode, &nm)
	if !unwrappedRangeSQLScannerPlan(plan, &nm) {
		t.Errorf("unwrappedRangeSQLScannerPlan(plain multirange, Null[Multirange]) = false, want true (plan %T)", plan)
	}
	var ns qt.Null[string]
	plan = m.PlanScan(plainRangeOID, pgtype.BinaryFormatCode, &ns)
	if unwrappedRangeSQLScannerPlan(plan, &ns) {
		t.Error("unwrappedRangeSQLScannerPlan(plain range, Null[string]) = true, want false: not a range destination")
	}
	// The wrapped standard codec never yields that plan for Null[Range].
	plan = m.PlanScan(pgtype.Int4rangeOID, pgtype.BinaryFormatCode, &nr)
	if unwrappedRangeSQLScannerPlan(plan, &nr) {
		t.Errorf("wrapped int4range into Null[Range] flagged unwrapped (plan %T)", plan)
	}
}

// VerifyRow must refuse the unwrapped-codec plan for a range destination
// instead of passing it, and still pass the wrapped standard range. The
// fake catalog registers the custom OID as a plain (text) type first, so
// the range section cannot wrap it — the state a hand-registered plain
// RangeCodec leaves, which loadTypesInto's wrapRangeCodec also leaves.
func TestVerifyRowRefusesUnwrappedRangeCodec(t *testing.T) {
	const customOID = 900100
	db := fakeLoadDB{
		fields: []pgconn.FieldDescription{fd("v", customOID)},
		types: [][]any{
			{int64(customOID), "myrange", "b", int64(0), int64(0)},
		},
		ranges: [][]any{
			{int64(customOID), "myrange", "r", int64(pgtype.Int4OID), int64(0), int64(0)},
		},
	}
	err := VerifyRow[qt.Null[qt.Range[int32]]](context.Background(), db, qlx.Stmt{SQL: "SELECT v"})
	if err == nil {
		t.Fatal("VerifyRow[Null[Range]] over an unwrapped range OID = nil, want refusal")
	}
	if !strings.Contains(err.Error(), "range codec is not qt-wrapped") || !strings.Contains(err.Error(), `"v"`) || !strings.Contains(err.Error(), "900100") {
		t.Errorf("VerifyRow unwrapped error = %v, want qt-wrapped refusal naming column and OID", err)
	}

	goodDB := fakeLoadDB{fields: []pgconn.FieldDescription{fd("v", pgtype.Int4rangeOID)}}
	if err := VerifyRow[qt.Null[qt.Range[int32]]](context.Background(), goodDB, qlx.Stmt{SQL: "SELECT v"}); err != nil {
		t.Errorf("VerifyRow[Null[Range]] over wrapped int4range = %v, want nil", err)
	}
}
