package qt

import (
	"strings"
	"testing"
)

// fill plays the part of a driver: the sequence of calls pgx's codec makes
// when decoding a range value.
func fill(w RangeWriter, null, empty, hasLo, hasUp, loInc, upInc bool, lo, up any) {
	if null {
		w.RangeSetNull()
		return
	}
	l, u := w.RangeScanTargets()
	if hasLo {
		*(l.(*int32)) = lo.(int32)
	}
	if hasUp {
		*(u.(*int32)) = up.(int32)
	}
	w.RangeSet(hasLo, hasUp, loInc, upInc, empty)
}

func TestRangeDecodeSequences(t *testing.T) {
	var r Range[int32]
	fill(&r, false, false, true, true, true, false, int32(1), int32(10))
	if r.Lower == nil || *r.Lower != 1 || *r.Upper != 10 || !r.LowerInc || r.UpperInc || r.Empty || r.Null {
		t.Fatalf("[1,10): %+v", r)
	}
	fill(&r, false, false, true, false, true, true, int32(5), nil)
	if r.Upper != nil || r.UpperInc || r.Lower == nil {
		t.Fatalf("[5,): upper must be unbounded and exclusive: %+v", r)
	}
	fill(&r, false, true, false, false, false, false, nil, nil)
	if !r.Empty || r.Lower != nil || r.Upper != nil {
		t.Fatalf("empty: %+v", r)
	}
	fill(&r, true, false, false, false, false, false, nil, nil)
	if !r.Null || r.Empty {
		t.Fatalf("null: %+v", r)
	}
	fill(&r, false, false, false, false, false, false, nil, nil)
	if r.Null || r.Lower != nil || r.Upper != nil {
		t.Fatalf("(,): a decoded unbounded range is not NULL: %+v", r)
	}
}

func TestRangeEncodeView(t *testing.T) {
	lo, up := int32(3), int32(8)
	var rd RangeReader = Range[int32]{Lower: &lo, Upper: &up, LowerInc: true}
	l, u := rd.RangeBounds()
	if l.(int32) != 3 || u.(int32) != 8 {
		t.Fatalf("bounds %v %v", l, u)
	}
	if li, ui := rd.RangeInclusive(); !li || ui {
		t.Fatal("inclusivity")
	}
	var open RangeReader = Range[int32]{Upper: &up}
	if l, _ := open.RangeBounds(); l != nil {
		t.Fatal("an unbounded side must come out as nil")
	}
	if !(Range[int32]{Null: true}).RangeIsNull() || !(Range[int32]{Empty: true}).RangeIsEmpty() {
		t.Fatal("null/empty flags")
	}
}

func TestMultirangeDecode(t *testing.T) {
	var m Multirange[int32]
	var w MultirangeWriter = &m
	w.MultirangeSetLen(2)
	for i, v := range []int32{1, 7} {
		r := w.MultirangeScanIndex(i).(*Range[int32])
		l, u := r.RangeScanTargets()
		*(l.(*int32)), *(u.(*int32)) = v, v+2
		r.RangeSet(true, true, true, false, false)
	}
	if len(m) != 2 || *m[0].Lower != 1 || *m[1].Upper != 9 {
		t.Fatalf("%+v", m)
	}
	var rd MultirangeReader = m
	if rd.MultirangeLen() != 2 || rd.MultirangeIndex(1).(Range[int32]).Upper == nil {
		t.Fatal("reader view")
	}
	w.MultirangeSetLen(0)
	if m == nil || len(m) != 0 {
		t.Fatal("an empty multirange must be non-nil (nil is NULL)")
	}
	w.MultirangeSetNull()
	if !m.MultirangeIsNull() {
		t.Fatal("null")
	}
	if _, ok := rd.MultirangeIndexType().(Range[int32]); !ok {
		t.Fatal("index type must be a Range value")
	}
	if _, ok := w.MultirangeScanIndexType().(*Range[int32]); !ok {
		t.Fatal("scan index type must be a *Range")
	}
}

// *Null[Range[T]] and *Null[Multirange[T]] implement the writers by
// delegation: a non-null decode sets Valid and fills the inner range, a
// NULL decode clears Valid.
func TestNullRangeAndMultirangeWriters(t *testing.T) {
	var n Null[Range[int32]]
	var w RangeWriter = &n
	fill(w, false, false, true, true, true, false, int32(1), int32(10))
	if !n.Valid || n.V.Lower == nil || *n.V.Lower != 1 || n.V.Upper == nil || *n.V.Upper != 10 || !n.V.LowerInc || n.V.Null {
		t.Fatalf("Null[Range] non-null: %+v valid=%v", n.V, n.Valid)
	}
	fill(w, false, true, false, false, false, false, nil, nil)
	if !n.Valid || !n.V.Empty {
		t.Fatalf("Null[Range] empty: %+v valid=%v", n.V, n.Valid)
	}
	fill(w, true, false, false, false, false, false, nil, nil)
	if n.Valid {
		t.Fatalf("Null[Range] null: %+v valid=%v, want Valid=false", n.V, n.Valid)
	}

	var nm Null[Multirange[int32]]
	var mw MultirangeWriter = &nm
	mw.MultirangeSetLen(1)
	if !nm.Valid || len(nm.V) != 1 {
		t.Fatalf("Null[Multirange] setlen: %+v valid=%v", nm.V, nm.Valid)
	}
	r := mw.MultirangeScanIndex(0).(*Range[int32])
	l, u := r.RangeScanTargets()
	*(l.(*int32)), *(u.(*int32)) = 2, 9
	r.RangeSet(true, true, true, false, false)
	if !nm.Valid || len(nm.V) != 1 || nm.V[0].Lower == nil || *nm.V[0].Lower != 2 || *nm.V[0].Upper != 9 {
		t.Fatalf("Null[Multirange] element: %+v valid=%v", nm.V, nm.Valid)
	}
	mw.MultirangeSetNull()
	if nm.Valid || nm.V != nil {
		t.Fatalf("Null[Multirange] null: %+v valid=%v, want Valid=false and nil V", nm.V, nm.Valid)
	}
}

// *Null[T] carries the range/multirange writer methods for every T, but on
// a Null that does not wrap a range type they must panic clearly instead of
// forging Valid=true (or nil targets) for a decode that never happened.
func TestNullNonRangeWriterPanics(t *testing.T) {
	mustPanic := func(name string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Errorf("%s: expected a panic", name)
				return
			}
			if msg := r.(string); !strings.Contains(msg, "not a ") || !strings.Contains(msg, "type") {
				t.Errorf("%s: panic %q does not name the wrapped type problem", name, msg)
			}
		}()
		fn()
	}
	var s Null[string]
	mustPanic("Null[string].RangeSetNull", func() { s.RangeSetNull() })
	mustPanic("Null[string].RangeScanTargets", func() { s.RangeScanTargets() })
	mustPanic("Null[string].RangeSet", func() { s.RangeSet(true, true, true, false, false) })
	mustPanic("Null[string].MultirangeSetNull", func() { s.MultirangeSetNull() })
	mustPanic("Null[string].MultirangeSetLen", func() { s.MultirangeSetLen(1) })
	mustPanic("Null[string].MultirangeScanIndex", func() { s.MultirangeScanIndex(0) })
	mustPanic("Null[string].MultirangeScanIndexType", func() { s.MultirangeScanIndexType() })
	if s.Valid {
		t.Error("Null[string] forged Valid=true")
	}
	// The mirror phantoms: a Null[Range] is not a multirange writer, and a
	// Null[Multirange] is not a range writer.
	var nr Null[Range[int32]]
	mustPanic("Null[Range].MultirangeSetLen", func() { nr.MultirangeSetLen(1) })
	mustPanic("Null[Range].MultirangeSetNull", func() { nr.MultirangeSetNull() })
	if nr.Valid {
		t.Error("Null[Range] forged Valid=true through the multirange writer")
	}
	var nm Null[Multirange[int32]]
	mustPanic("Null[Multirange].RangeSet", func() { nm.RangeSet(false, false, false, false, true) })
	if nm.Valid {
		t.Error("Null[Multirange] forged Valid=true through the range writer")
	}
	// The genuine delegations still work (covered in depth above).
	nr.RangeSetNull()
	if nr.Valid {
		t.Error("Null[Range].RangeSetNull must clear Valid")
	}
}

// Value refuses the same states MarshalJSON refuses instead of dropping them.
func TestRangeValueRefusesUnrepresentableStates(t *testing.T) {
	lo := int32(1)
	for _, r := range []Range[int32]{
		{Null: true, Lower: &lo},
		{Empty: true, Upper: &lo},
		{LowerInc: true},
		{UpperInc: true},
	} {
		if v, err := r.Value(); err == nil {
			t.Errorf("%+v.Value() = %v, want an error", r, v)
		}
	}
	if v, err := (Range[int32]{Lower: &lo, LowerInc: true}).Value(); err != nil || v != `["1",)` {
		t.Errorf("valid range: %v %v", v, err)
	}
	if _, err := (Multirange[int32]{{LowerInc: true}}).Value(); err == nil {
		t.Error("multirange with an unbounded inclusive bound must be refused")
	}
}
