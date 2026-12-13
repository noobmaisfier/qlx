package pgxexec

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noobmaisfier/qlx/qt"
)

// VerifyRow's unwrapped-array check must consult the map's effective
// element codec, not the array codec's snapshot: standard range arrays
// keep a plain snapshot after wrapping, yet scan through the wrapped
// codec and must pass. Custom plain arrays must be refused in every
// container shape a []Null[Range] can arrive in.
func TestUnwrappedRangeArrayTargetEffectiveCodec(t *testing.T) {
	m := pgtype.NewMap()
	RegisterRangeTypes(m)

	var stdRanges []qt.Null[qt.Range[int32]]
	if unwrappedRangeArrayTarget(m, pgtype.Int4rangeArrayOID, &stdRanges) {
		t.Error("standard int4range[] into []Null[Range]: flagged unwrapped, want pass")
	}
	var stdMultis []qt.Null[qt.Multirange[int32]]
	if unwrappedRangeArrayTarget(m, pgtype.Int4multirangeArrayOID, &stdMultis) {
		t.Error("standard int4multirange[] into []Null[Multirange]: flagged unwrapped, want pass")
	}

	int4t, _ := m.TypeForOID(pgtype.Int4OID)
	rangeT, _ := m.TypeForOID(pgtype.Int4rangeOID)
	const plainRangeOID, plainRangeArrayOID = 900200, 900201
	const plainMultiOID, plainMultiArrayOID = 900210, 900211
	m.RegisterType(&pgtype.Type{Name: "app.plain_range", OID: plainRangeOID, Codec: &pgtype.RangeCodec{ElementType: int4t}})
	plainRangeT, _ := m.TypeForOID(plainRangeOID)
	m.RegisterType(&pgtype.Type{Name: "app.plain_range_array", OID: plainRangeArrayOID, Codec: &pgtype.ArrayCodec{ElementType: plainRangeT}})
	m.RegisterType(&pgtype.Type{Name: "app.plain_multi", OID: plainMultiOID, Codec: &pgtype.MultirangeCodec{ElementType: rangeT}})
	plainMultiT, _ := m.TypeForOID(plainMultiOID)
	m.RegisterType(&pgtype.Type{Name: "app.plain_multi_array", OID: plainMultiArrayOID, Codec: &pgtype.ArrayCodec{ElementType: plainMultiT}})

	cases := []struct {
		name   string
		oid    uint32
		target any
		want   bool
	}{
		{"slice Null[Range]", plainRangeArrayOID, &stdRanges, true},
		{"slice Null[Multirange]", plainMultiArrayOID, &stdMultis, true},
	}
	var nested [][]qt.Null[qt.Range[int32]]
	cases = append(cases, struct {
		name   string
		oid    uint32
		target any
		want   bool
	}{"nested Null[Range]", plainRangeArrayOID, &nested, true})
	var parr pgtype.Array[qt.Null[qt.Range[int32]]]
	cases = append(cases, struct {
		name   string
		oid    uint32
		target any
		want   bool
	}{"pgtype.Array Null[Range]", plainRangeArrayOID, &parr, true})
	var plain []qt.Range[int32]
	cases = append(cases, struct {
		name   string
		oid    uint32
		target any
		want   bool
	}{"plain Range elements", plainRangeArrayOID, &plain, false})
	for _, c := range cases {
		if got := unwrappedRangeArrayTarget(m, c.oid, c.target); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// Encoding slices of pointer ranges must not panic on typed-nil
// elements (or on a typed-nil planning sample): a nil element is SQL
// NULL, and the element plan must be built for the right T.
func TestEncodePointerRangeSlices(t *testing.T) {
	m := pgtype.NewMap()
	RegisterRangeTypes(m)
	one, five := int32(1), int32(5)
	rng := qt.Range[int32]{Lower: &one, Upper: &five, LowerInc: true}
	multi := qt.Multirange[int32]{rng}

	for _, format := range []int16{pgtype.TextFormatCode, pgtype.BinaryFormatCode} {
		vals := []*qt.Multirange[int32]{nil, &multi}
		buf, err := m.Encode(pgtype.Int4multirangeArrayOID, format, vals, nil)
		if err != nil {
			t.Fatalf("format %d []*Multirange: %v", format, err)
		}
		var got []*qt.Multirange[int32]
		if err := m.Scan(pgtype.Int4multirangeArrayOID, format, buf, &got); err != nil {
			t.Fatalf("format %d scan []*Multirange: %v", format, err)
		}
		if len(got) != 2 || got[0] != nil || got[1] == nil || len(*got[1]) != 1 {
			t.Errorf("format %d roundtrip: %v", format, got)
		}

		rvals := []*qt.Range[int32]{nil, &rng}
		buf, err = m.Encode(pgtype.Int4rangeArrayOID, format, rvals, nil)
		if err != nil {
			t.Fatalf("format %d []*Range: %v", format, err)
		}
		var rgot []*qt.Range[int32]
		if err := m.Scan(pgtype.Int4rangeArrayOID, format, buf, &rgot); err != nil {
			t.Fatalf("format %d scan []*Range: %v", format, err)
		}
		if len(rgot) != 2 || rgot[0] != nil || rgot[1] == nil {
			t.Errorf("format %d roundtrip: %v", format, rgot)
		}
	}

	// A direct plan built from a typed-nil sample encodes nil as NULL.
	plan := m.PlanEncode(pgtype.Int4rangeOID, pgtype.BinaryFormatCode, (*qt.Range[int32])(nil))
	if plan == nil {
		t.Fatal("plan for typed-nil *Range is nil")
	}
	if _, err := plan.Encode((*qt.Range[int32])(nil), nil); err != nil {
		t.Errorf("encode typed-nil *Range: %v", err)
	}
	plan = m.PlanEncode(pgtype.Int4multirangeOID, pgtype.BinaryFormatCode, (*qt.Multirange[int32])(nil))
	if plan == nil {
		t.Fatal("plan for typed-nil *Multirange is nil")
	}
	if _, err := plan.Encode((*qt.Multirange[int32])(nil), nil); err != nil {
		t.Errorf("encode typed-nil *Multirange: %v", err)
	}
}

// qt.Null[qt.Interval] encodes in binary, valid (its value) and invalid
// (SQL NULL), scalar and as an array element.
func TestNullIntervalBinaryEncode(t *testing.T) {
	m := pgtype.NewMap()
	RegisterRangeTypes(m)
	iv := qt.Interval{Months: 1, Days: 2, Micros: 3}

	buf, err := m.Encode(pgtype.IntervalOID, pgtype.BinaryFormatCode, qt.Some(iv), nil)
	if err != nil {
		t.Fatalf("Null[Interval] valid binary: %v", err)
	}
	var got qt.Interval
	if err := m.Scan(pgtype.IntervalOID, pgtype.BinaryFormatCode, buf, &got); err != nil {
		t.Fatalf("scan back: %v", err)
	}
	if got != iv {
		t.Errorf("roundtrip: got %+v, want %+v", got, iv)
	}
	buf, err = m.Encode(pgtype.IntervalOID, pgtype.BinaryFormatCode, qt.None[qt.Interval](), nil)
	if err != nil {
		t.Fatalf("Null[Interval] invalid binary: %v", err)
	}
	if len(buf) != 0 {
		t.Errorf("invalid interval encoded %d bytes, want SQL NULL (empty)", len(buf))
	}

	arr := []qt.Null[qt.Interval]{{V: iv, Valid: true}, {}}
	buf, err = m.Encode(pgtype.IntervalArrayOID, pgtype.BinaryFormatCode, arr, nil)
	if err != nil {
		t.Fatalf("[]Null[Interval] binary: %v", err)
	}
	var gotArr []qt.Null[qt.Interval]
	if err := m.Scan(pgtype.IntervalArrayOID, pgtype.BinaryFormatCode, buf, &gotArr); err != nil {
		t.Fatalf("scan array back: %v", err)
	}
	if len(gotArr) != 2 || !gotArr[0].Valid || gotArr[0].V != iv || gotArr[1].Valid {
		t.Errorf("array roundtrip: %+v", gotArr)
	}
}

// A text-only codec scans SQL NULL in binary as NULL, but still refuses
// a present binary value.
func TestTextOnlyScanNullBinary(t *testing.T) {
	m := pgtype.NewMap()
	RegisterRangeTypes(m)
	target := qt.Null[string]{V: "x", Valid: true}
	plan := m.PlanScan(790, pgtype.BinaryFormatCode, &target) // money OID
	if err := plan.Scan(nil, &target); err != nil {
		t.Fatalf("binary NULL scan: %v", err)
	}
	if target.Valid {
		t.Error("binary NULL scan left target Valid")
	}
	var s string
	if err := plan.Scan([]byte{0, 1}, &s); err == nil {
		t.Error("present binary value scanned without error")
	}
}
