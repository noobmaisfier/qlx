package qt_test

import (
	"math"
	"testing"

	"github.com/noobmaisfier/qlx/qt"
)

func TestIntervalMinInt64AndValueScanRoundTrip(t *testing.T) {
	iv := qt.Interval{Months: 14, Days: -3, Micros: math.MinInt64}
	v, err := iv.Value()
	if err != nil {
		t.Fatal(err)
	}
	var got qt.Interval
	if err := got.Scan(v); err != nil {
		t.Fatalf("Scan(Value()=%q) failed: %v", v, err)
	}
	if got != iv {
		t.Fatalf("got %+v, want %+v", got, iv)
	}

	gotClock, err := qt.ParseInterval("-2562047788:00:54.775808")
	if err != nil {
		t.Fatalf("ParseInterval(MinInt64 clock) failed: %v", err)
	}
	if gotClock.Micros != math.MinInt64 {
		t.Fatalf("got Micros=%d, want MinInt64", gotClock.Micros)
	}
}

func TestVectorAndHstoreScanDoNotMutateOnError(t *testing.T) {
	v := qt.Vector{1, 2}
	if err := v.Scan("[bad]"); err == nil {
		t.Fatal("expected error for malformed vector")
	}
	if len(v) != 2 || v[0] != 1 || v[1] != 2 {
		t.Fatalf("Vector mutated on parse error: %v", v)
	}
	if err := v.Scan(12345); err == nil {
		t.Fatal("expected error for wrong type")
	}
	if len(v) != 2 || v[0] != 1 || v[1] != 2 {
		t.Fatalf("Vector mutated on type error: %v", v)
	}

	h := qt.Hstore{"a": qt.Some("1")}
	if err := h.Scan(12345); err == nil {
		t.Fatal("expected error for wrong type")
	}
	if len(h) != 1 || h["a"] != qt.Some("1") {
		t.Fatalf("Hstore mutated on error: %v", h)
	}
	if err := h.Scan(`"a"=>"1",`); err == nil {
		t.Fatal("expected error for trailing comma in hstore")
	}
}

func TestNullCharValueEncodesAsCharNotASCII(t *testing.T) {
	v, err := qt.Some(qt.Char('r')).Value()
	if err != nil {
		t.Fatal(err)
	}
	if v != "r" {
		t.Fatalf("got %#v, want \"r\"", v)
	}
	vz, err := qt.Some(qt.Char(0)).Value()
	if err != nil || vz != "" {
		t.Fatalf("got %#v err=%v, want \"\"", vz, err)
	}
}
