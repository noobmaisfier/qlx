package qt

import (
	"math"
	"reflect"
	"testing"
)

func TestVectorRoundTrip(t *testing.T) {
	v := Vector{1, 2.5, -3}
	val, err := v.Value()
	if err != nil || val != "[1,2.5,-3]" {
		t.Fatalf("%v %v", val, err)
	}
	var back Vector
	if err := back.Scan("[1, 2.5, -3]"); err != nil || !reflect.DeepEqual(back, v) {
		t.Fatalf("%v %v", back, err)
	}
	var null Vector
	if err := null.Scan(nil); err != nil || null != nil {
		t.Fatalf("null: %v %v", null, err)
	}
	for _, bad := range []string{"1,2", "[]", "[ ]", "[1_000]", "[1_0.5]", "[+Inf]", "[-Inf]", "[Inf]", "[Infinity]", "[-Infinity]", "[NaN]", "[nan]", "[inf]", "[1e999]", "[3.5e38]", "[0x]"} {
		prev := Vector{9}
		if err := prev.Scan(bad); err == nil {
			t.Errorf("Scan(%q): expected error, got %v", bad, prev)
		} else if !reflect.DeepEqual(prev, Vector{9}) {
			t.Errorf("Scan(%q) mutated receiver on error: %v", bad, prev)
		}
	}
	for tc, want := range map[string]Vector{
		"[0x10]":  {16},
		"[0x1p4]": {16},
		"[-0x10]": {-16},
		"[.5]":    {0.5},
		"[5.]":    {5},
	} {
		var got Vector
		if err := got.Scan(tc); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Scan(%q): got=%v err=%v, want=%v", tc, got, err, want)
		}
	}
	for _, badVal := range []Vector{
		{},
		{float32(math.Inf(1))},
		{float32(math.Inf(-1))},
		{float32(math.NaN())},
	} {
		if v, err := badVal.Value(); err == nil {
			t.Errorf("Value(%v): expected error, got %v", badVal, v)
		}
	}
}

func TestHstoreRoundTrip(t *testing.T) {
	h := Hstore{"a": Some("1"), "q\"k": Some(`x\y`), "n": None[string]()}
	val, err := h.Value()
	if err != nil {
		t.Fatal(err)
	}
	var back Hstore
	if err := back.Scan(val); err != nil {
		t.Fatalf("scan %q: %v", val, err)
	}
	if !reflect.DeepEqual(back, h) {
		t.Fatalf("%q -> %v", val, back)
	}
	// What PostgreSQL itself prints.
	if err := back.Scan(`"a"=>"1", "b"=>NULL`); err != nil || len(back) != 2 || back["b"].Valid || back["a"].V != "1" {
		t.Fatalf("%v %v", back, err)
	}
	for _, bad := range []string{`a=>1`, `"a"="1"`, `"a"=>"1" "b"=>"2"`, `"a`} {
		if err := back.Scan(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

func TestExtStringTypesScanValue(t *testing.T) {
	check := func(name string, scan func(any) error, val func() (any, error), want string) {
		t.Helper()
		if err := scan(want); err != nil {
			t.Fatalf("%s Scan(string): %v", name, err)
		}
		got, err := val()
		if err != nil || got != want {
			t.Fatalf("%s Value: got %v err=%v, want %q", name, got, err, want)
		}
		if err := scan([]byte(want + "_b")); err != nil {
			t.Fatalf("%s Scan([]byte): %v", name, err)
		}
		if err := scan(nil); err == nil {
			t.Errorf("%s Scan(nil): expected error for non-nullable type", name)
		}
		if err := scan(42); err == nil {
			t.Errorf("%s Scan(int): expected error", name)
		}
	}

	var sv SparseVector
	check("SparseVector", sv.Scan, func() (any, error) { return sv.Value() }, "{1:0.5,3:2}/5")
	var geo Geometry
	check("Geometry", geo.Scan, func() (any, error) { return geo.Value() }, "010100000000000000000000000000000000000000")
	var gg Geography
	check("Geography", gg.Scan, func() (any, error) { return gg.Value() }, "0101000020E610000000000000000000000000000000000000")
	var lt LTree
	check("LTree", lt.Scan, func() (any, error) { return lt.Value() }, "Top.Science.Astronomy")
	var lq LQuery
	check("LQuery", lq.Scan, func() (any, error) { return lq.Value() }, "*.Science.*")
	var lx LTxtQuery
	check("LTxtQuery", lx.Scan, func() (any, error) { return lx.Value() }, "Science & Astronomy")

	var nsv Null[SparseVector]
	if err := nsv.Scan(nil); err != nil || nsv.Valid {
		t.Fatalf("Null[SparseVector].Scan(nil): %+v %v", nsv, err)
	}
	if err := nsv.Scan("{1:1}/2"); err != nil || !nsv.Valid || nsv.V != "{1:1}/2" {
		t.Fatalf("Null[SparseVector].Scan(val): %+v %v", nsv, err)
	}
}
