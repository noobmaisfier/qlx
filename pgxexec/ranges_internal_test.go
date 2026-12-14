package pgxexec

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noobmaisfier/qlx/qt"
)

func rangeTestMap() *pgtype.Map {
	m := pgtype.NewMap()
	RegisterRangeTypes(m)
	return m
}

func p32(v int32) *int32 { return &v }

// The binary/text encode plans must refuse the states Range.Value refuses
// (NULL or empty with bounds, inclusive on an unbounded side) instead of
// reinterpreting them, for ranges and for every multirange element.
func TestRangeEncodeValidation(t *testing.T) {
	bad := map[string]struct {
		v    any
		oid  uint32
		want string
	}{
		"null with bounds":   {qt.Range[int32]{Null: true, Lower: p32(1)}, pgtype.Int4rangeOID, "range is null but has bounds"},
		"empty with bounds":  {qt.Range[int32]{Empty: true, Upper: p32(5)}, pgtype.Int4rangeOID, "range is empty but has bounds"},
		"lower inc unbound":  {qt.Range[int32]{LowerInc: true}, pgtype.Int4rangeOID, "lower bound is inclusive but unbounded"},
		"upper inc unbound":  {qt.Range[int32]{UpperInc: true}, pgtype.Int4rangeOID, "upper bound is inclusive but unbounded"},
		"multi bad element":  {qt.Multirange[int32]{{Lower: p32(1), LowerInc: true}, {UpperInc: true}}, pgtype.Int4multirangeOID, "multirange element 1: qt: range upper bound is inclusive but unbounded"},
		"multi null element": {qt.Multirange[int32]{{Null: true}}, pgtype.Int4multirangeOID, "multirange element 0 is NULL"},
	}
	for name, c := range bad {
		for _, format := range []int16{pgtype.BinaryFormatCode, pgtype.TextFormatCode} {
			m := rangeTestMap()
			_, err := m.Encode(c.oid, format, c.v, nil)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s format=%d: err = %v, want containing %q", name, format, err, c.want)
			}
			// The plan itself (rangeValuer path) must refuse too.
			plan := m.PlanEncode(c.oid, format, c.v)
			if plan == nil {
				t.Fatalf("%s format=%d: nil encode plan", name, format)
			}
			if _, err := plan.Encode(c.v, nil); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s format=%d: plan.Encode err = %v, want containing %q", name, format, err, c.want)
			}
		}
	}
	// Valid values still encode in both formats, and a bad Null[Range]
	// (which travels through its Value) is refused as well.
	m := rangeTestMap()
	good := qt.Multirange[int32]{{Lower: p32(1), Upper: p32(5), LowerInc: true}}
	for _, format := range []int16{pgtype.BinaryFormatCode, pgtype.TextFormatCode} {
		if _, err := m.Encode(pgtype.Int4multirangeOID, format, good, nil); err != nil {
			t.Errorf("valid multirange format=%d: %v", format, err)
		}
		if _, err := m.Encode(pgtype.Int4rangeOID, format, qt.Range[int32]{Lower: p32(1), Upper: p32(5), LowerInc: true}, nil); err != nil {
			t.Errorf("valid range format=%d: %v", format, err)
		}
	}
	if _, err := m.Encode(pgtype.Int4rangeOID, pgtype.BinaryFormatCode, qt.Some(qt.Range[int32]{LowerInc: true}), nil); err == nil || !strings.Contains(err.Error(), "inclusive but unbounded") {
		t.Errorf("bad Null[Range] encode: err = %v", err)
	}
	if b, err := m.Encode(pgtype.Int4rangeOID, pgtype.BinaryFormatCode, qt.None[qt.Range[int32]](), nil); err != nil || b != nil {
		t.Errorf("NULL Null[Range] encode = %q %v, want SQL NULL", b, err)
	}
}

// [][]int32 against the _int4 array OID must go through pgx's own
// multi-dimensional plan (2-D binary, {{1,2},{3,4}} text), not through the
// array-literal fallback taken for the []int32 element against int4.
func TestMultiDimSliceEncodeInt4Array(t *testing.T) {
	m := rangeTestMap()
	in := [][]int32{{1, 2}, {3, 4}}

	// Text form.
	b, err := m.Encode(pgtype.Int4ArrayOID, pgtype.TextFormatCode, in, nil)
	if err != nil || string(b) != "{{1,2},{3,4}}" {
		t.Fatalf("text encode = %q %v", b, err)
	}

	// Binary form: ndims=2, flags=0, elem OID 23, dims (2,1) (2,1), then
	// length-prefixed elements.
	var want bytes.Buffer
	put32 := func(v int32) { _ = binary.Write(&want, binary.BigEndian, v) }
	put32(2)
	put32(0)
	put32(int32(pgtype.Int4OID))
	put32(2)
	put32(1)
	put32(2)
	put32(1)
	for _, v := range []int32{1, 2, 3, 4} {
		put32(4)
		put32(v)
	}
	b, err = m.Encode(pgtype.Int4ArrayOID, pgtype.BinaryFormatCode, in, nil)
	if err != nil || !bytes.Equal(b, want.Bytes()) {
		t.Fatalf("binary encode = %x %v, want %x", b, err, want.Bytes())
	}

	// Round trip in both formats.
	for _, format := range []int16{pgtype.BinaryFormatCode, pgtype.TextFormatCode} {
		b, err := m.Encode(pgtype.Int4ArrayOID, format, in, nil)
		if err != nil {
			t.Fatal(err)
		}
		var out [][]int32
		if err := m.Scan(pgtype.Int4ArrayOID, format, b, &out); err != nil || !reflect.DeepEqual(out, in) {
			t.Errorf("format=%d round trip = %v %v", format, out, err)
		}
	}

	// The bounded fallback still serves the simple protocol (unknown OID)
	// for element types pgx has no plan of its own for.
	b, err = m.Encode(0, pgtype.TextFormatCode, []qt.Null[int32]{qt.Some(int32(1)), qt.None[int32]()}, nil)
	if err != nil || string(b) != `{"1",NULL}` {
		t.Errorf("[]Null[int32] vs OID 0 = %q %v", b, err)
	}
	b, err = m.Encode(0, pgtype.TextFormatCode, []qt.Date{qt.DateOf(2024, 1, 1)}, nil)
	if err != nil || !strings.Contains(string(b), "2024-01-01") {
		t.Errorf("[]Date vs OID 0 = %q %v", b, err)
	}

	// W3-4: 2-D [][]qt.Null[string] and [][]Mood must take pgx's multi-dim plan,
	// never the 1-D arrayLiteral fallback.
	type mood string
	m.RegisterType(&pgtype.Type{Name: "mood", OID: 90001, Codec: &pgtype.EnumCodec{}})
	m.RegisterType(&pgtype.Type{Name: "_mood", OID: 90002, Codec: &pgtype.ArrayCodec{ElementType: &pgtype.Type{Name: "mood", OID: 90001, Codec: &pgtype.EnumCodec{}}}})

	inNulls := [][]qt.Null[string]{
		{qt.Some("a"), qt.None[string]()},
		{qt.Some("b"), qt.Some("c")},
	}
	for _, format := range []int16{pgtype.BinaryFormatCode, pgtype.TextFormatCode} {
		b, err := m.Encode(pgtype.TextArrayOID, format, inNulls, nil)
		if err != nil {
			t.Fatalf("format=%d encode [][]Null[string]: %v", format, err)
		}
		var out [][]qt.Null[string]
		if err := m.Scan(pgtype.TextArrayOID, format, b, &out); err != nil || !reflect.DeepEqual(out, inNulls) {
			t.Errorf("format=%d [][]Null[string] round trip = %v %v (encoded %q)", format, out, err, b)
		}
	}

	inMoods := [][]mood{{"happy", "sad"}, {"calm", "bold"}}
	for _, format := range []int16{pgtype.BinaryFormatCode, pgtype.TextFormatCode} {
		b, err := m.Encode(90002, format, inMoods, nil)
		if err != nil {
			t.Fatalf("format=%d encode [][]mood: %v", format, err)
		}
		var out [][]mood
		if err := m.Scan(90002, format, b, &out); err != nil || !reflect.DeepEqual(out, inMoods) {
			t.Errorf("format=%d [][]mood round trip = %v %v (encoded %q)", format, out, err, b)
		}
	}

	// Simple protocol (OID 0) multi-dimensional slices, 3-D slices, ragged / empty-inner errors.
	b, err = m.Encode(0, pgtype.TextFormatCode, [][]int32{{1, 2}, {3, 4}}, nil)
	if err != nil || string(b) != `{{"1","2"},{"3","4"}}` {
		t.Errorf("[][]int32 vs OID 0 = %q %v", b, err)
	}
	b, err = m.Encode(0, pgtype.TextFormatCode, inNulls, nil)
	if err != nil || string(b) != `{{"a",NULL},{"b","c"}}` {
		t.Errorf("[][]Null[string] vs OID 0 = %q %v", b, err)
	}
	b, err = m.Encode(0, pgtype.TextFormatCode, inMoods, nil)
	if err != nil || string(b) != `{{"happy","sad"},{"calm","bold"}}` {
		t.Errorf("[][]mood vs OID 0 = %q %v", b, err)
	}
	if b, err = m.Encode(0, pgtype.TextFormatCode, [][]int32{}, nil); err != nil || string(b) != `{}` {
		t.Errorf("empty [][]int32 vs OID 0 = %q %v", b, err)
	}
	if _, err = m.Encode(0, pgtype.TextFormatCode, [][]int32{{1}, {2, 3}}, nil); err == nil {
		t.Errorf("ragged [][]int32 vs OID 0: expected error")
	}
	if _, err = m.Encode(0, pgtype.TextFormatCode, [][]int32{{}}, nil); err == nil {
		t.Errorf("[][]int32{{}} vs OID 0: expected error")
	}
	// Ragged slice first must not poison plan cache or fall back to 1-D.
	if _, err = m.Encode(pgtype.TextArrayOID, pgtype.BinaryFormatCode, [][]qt.Null[string]{{qt.Some("a")}, {qt.Some("b"), qt.Some("c")}}, nil); err == nil {
		t.Errorf("ragged [][]Null[string] binary: expected error")
	}
	b, err = m.Encode(pgtype.TextArrayOID, pgtype.BinaryFormatCode, inNulls, nil)
	if err != nil {
		t.Fatalf("rectangular [][]Null[string] after ragged: %v", err)
	}
	var outNullsAfter [][]qt.Null[string]
	if err := m.Scan(pgtype.TextArrayOID, pgtype.BinaryFormatCode, b, &outNullsAfter); err != nil || !reflect.DeepEqual(outNullsAfter, inNulls) {
		t.Errorf("round trip after ragged = %v %v", outNullsAfter, err)
	}
	// 3-D slice and 2-D bytea slice ([][][]byte).
	in3D := [][][]int32{{{1, 2}, {3, 4}}, {{5, 6}, {7, 8}}}
	b, err = m.Encode(pgtype.Int4ArrayOID, pgtype.BinaryFormatCode, in3D, nil)
	if err != nil {
		t.Fatalf("3D encode: %v", err)
	}
	var out3D [][][]int32
	if err := m.Scan(pgtype.Int4ArrayOID, pgtype.BinaryFormatCode, b, &out3D); err != nil || !reflect.DeepEqual(out3D, in3D) {
		t.Errorf("3D round trip = %v %v", out3D, err)
	}
	inBytes2D := [][][]byte{{[]byte("a"), []byte("b")}, {[]byte("c"), nil}}
	b, err = m.Encode(pgtype.ByteaArrayOID, pgtype.BinaryFormatCode, inBytes2D, nil)
	if err != nil {
		t.Fatalf("2D bytea encode: %v", err)
	}
	var outBytes2D [][][]byte
	if err := m.Scan(pgtype.ByteaArrayOID, pgtype.BinaryFormatCode, b, &outBytes2D); err != nil || !reflect.DeepEqual(outBytes2D, inBytes2D) {
		t.Errorf("2D bytea round trip = %v %v", outBytes2D, err)
	}

	// Cross-branch ragged 3-D+ slices must be refused in binary and OID 0 without panicking.
	for _, bad3D := range [][][][]int32{
		{{{1, 2}}, {{3, 4, 5}}},
		{{{1, 2}}, {{3}}},
		{{{1, 2}}, {}},
		{{{1, 2}, nil}},
	} {
		if _, err := m.Encode(pgtype.Int4ArrayOID, pgtype.BinaryFormatCode, bad3D, nil); err == nil {
			t.Errorf("ragged 3D %v binary: expected error", bad3D)
		}
		if _, err := m.Encode(0, pgtype.TextFormatCode, bad3D, nil); err == nil {
			t.Errorf("ragged 3D %v vs OID 0: expected error", bad3D)
		}
	}
	if _, err := m.Encode(pgtype.Int4ArrayOID, pgtype.BinaryFormatCode, [][][][]int32{{{{1}}, {{2}}}, {{{3}}, {{4, 5}}}}, nil); err == nil {
		t.Errorf("ragged 4D binary: expected error")
	}
}

// *Null[Range[T]] / *Null[Multirange[T]] scan through Map.Scan in binary
// and text: Valid tracks SQL NULL, V carries the decoded range otherwise.
func TestNullRangeMultirangeMapScan(t *testing.T) {
	good := qt.Range[int32]{Lower: p32(1), Upper: p32(5), LowerInc: true}
	for _, format := range []int16{pgtype.BinaryFormatCode, pgtype.TextFormatCode} {
		m := rangeTestMap()
		b, err := m.Encode(pgtype.Int4rangeOID, format, good, nil)
		if err != nil {
			t.Fatal(err)
		}
		var nr qt.Null[qt.Range[int32]]
		if err := m.Scan(pgtype.Int4rangeOID, format, b, &nr); err != nil {
			t.Fatalf("format=%d scan Null[Range]: %v", format, err)
		}
		if !nr.Valid || nr.V.Lower == nil || *nr.V.Lower != 1 || nr.V.Upper == nil || *nr.V.Upper != 5 || !nr.V.LowerInc || nr.V.Null {
			t.Errorf("format=%d Null[Range] = %+v valid=%v", format, nr.V, nr.Valid)
		}
		var nn qt.Null[qt.Range[int32]]
		if err := m.Scan(pgtype.Int4rangeOID, format, nil, &nn); err != nil || nn.Valid {
			t.Errorf("format=%d NULL Null[Range] = %+v valid=%v %v, want Valid=false", format, nn.V, nn.Valid, err)
		}
		// Empty range is a value, not NULL.
		eb, err := m.Encode(pgtype.Int4rangeOID, format, qt.Range[int32]{Empty: true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var ne qt.Null[qt.Range[int32]]
		if err := m.Scan(pgtype.Int4rangeOID, format, eb, &ne); err != nil || !ne.Valid || !ne.V.Empty {
			t.Errorf("format=%d empty Null[Range] = %+v valid=%v %v", format, ne.V, ne.Valid, err)
		}
		// Plain Range still scans (regression).
		var r qt.Range[int32]
		if err := m.Scan(pgtype.Int4rangeOID, format, b, &r); err != nil || r.Lower == nil || *r.Lower != 1 {
			t.Errorf("format=%d plain Range scan = %+v %v", format, r, err)
		}

		// Multirange.
		mb, err := m.Encode(pgtype.Int4multirangeOID, format, qt.Multirange[int32]{good}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var nm qt.Null[qt.Multirange[int32]]
		if err := m.Scan(pgtype.Int4multirangeOID, format, mb, &nm); err != nil {
			t.Fatalf("format=%d scan Null[Multirange]: %v", format, err)
		}
		if !nm.Valid || len(nm.V) != 1 || nm.V[0].Lower == nil || *nm.V[0].Lower != 1 {
			t.Errorf("format=%d Null[Multirange] = %+v valid=%v", format, nm.V, nm.Valid)
		}
		var nnull qt.Null[qt.Multirange[int32]]
		if err := m.Scan(pgtype.Int4multirangeOID, format, nil, &nnull); err != nil || nnull.Valid || nnull.V != nil {
			t.Errorf("format=%d NULL Null[Multirange] = %+v valid=%v %v", format, nnull.V, nnull.Valid, err)
		}
		var pnm qt.Multirange[int32]
		if err := m.Scan(pgtype.Int4multirangeOID, format, mb, &pnm); err != nil || len(pnm) != 1 {
			t.Errorf("format=%d plain Multirange scan = %+v %v", format, pnm, err)
		}
	}

	// Arrays of Null[Range] through the array codec (element OID is the
	// range OID, so the wrapped codec must claim the element target).
	m := rangeTestMap()
	in := []qt.Null[qt.Range[int32]]{qt.Some(good), qt.None[qt.Range[int32]]()}
	b, err := m.Encode(pgtype.Int4rangeArrayOID, pgtype.BinaryFormatCode, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []qt.Null[qt.Range[int32]]
	if err := m.Scan(pgtype.Int4rangeArrayOID, pgtype.BinaryFormatCode, b, &out); err != nil {
		t.Fatalf("[]Null[Range] scan: %v", err)
	}
	if len(out) != 2 || !out[0].Valid || out[0].V.Lower == nil || *out[0].V.Lower != 1 || out[1].Valid {
		t.Errorf("[]Null[Range] = %+v", out)
	}
}

type namedInts []int32
type namedGrid [][]int32
type namedBytes []byte
type namedCode uint8
type namedCodes []namedCode

// The slice guard applies to named slice types too (unless they scan
// themselves), so a named []int32 refuses a 2-D column or a lower bound
// other than 1 like []int32 does, instead of being silently flattened.
func TestNamedSliceArrayGuard(t *testing.T) {
	claimed := func(target any) bool {
		_, _, ok := tryWrapArrayGuard(target)
		return ok
	}
	var ni namedInts
	if !claimed(&ni) {
		t.Error("named []int32 must be guarded")
	}
	var plain []int32
	if !claimed(&plain) {
		t.Error("[]int32 must be guarded")
	}
	var vec qt.Vector
	if claimed(&vec) {
		t.Error("qt.Vector (sql.Scanner) must be exempt")
	}
	var fa pgtype.FlatArray[int32]
	if claimed(&fa) {
		t.Error("pgtype.FlatArray (ArraySetter) must be exempt")
	}
	var mr qt.Multirange[int32]
	if claimed(&mr) {
		t.Error("Multirange must be exempt")
	}
	var nmr qt.Null[qt.Multirange[int32]]
	if claimed(&nmr) {
		t.Error("Null[Multirange] must be exempt")
	}
	var bs []byte
	if !claimed(&bs) {
		t.Error("[]byte must be guarded (bytea is claimed by its codec first)")
	}
	var nb namedBytes
	if !claimed(&nb) {
		t.Error("named []byte must be guarded")
	}
	var nc namedCodes
	if !claimed(&nc) {
		t.Error("named []uint8 must be guarded")
	}
	var grid namedGrid
	if !claimed(&grid) {
		t.Error("a slice of slices keeps its multi-dimensional shape, with a bounds guard")
	}
	var mrs []qt.Multirange[int32]
	if !claimed(&mrs) {
		t.Error("[]Multirange is 1-D: the multirange is one element, not a dimension")
	}
	var ips []net.IP
	if !claimed(&ips) {
		t.Error("[]net.IP is 1-D: net.IP is one element, not a dimension")
	}
	var vecs []qt.Vector
	if !claimed(&vecs) {
		t.Error("[]Vector is 1-D: Vector is one element, not a dimension")
	}

	// Behaviour on the named type: refuse 2-D and non-1 lower bounds.
	g := sliceArrayGuard{rv: reflect.ValueOf(&ni).Elem()}
	if err := g.SetDimensions([]pgtype.ArrayDimension{{Length: 2, LowerBound: 1}, {Length: 2, LowerBound: 1}}); err == nil || !strings.Contains(err.Error(), "2-dimensional") {
		t.Errorf("2-D into namedInts: err = %v", err)
	}
	g = sliceArrayGuard{rv: reflect.ValueOf(&ni).Elem()}
	if err := g.SetDimensions([]pgtype.ArrayDimension{{Length: 2, LowerBound: 0}}); err == nil || !strings.Contains(err.Error(), "lower bound 0") {
		t.Errorf("lower bound 0 into namedInts: err = %v", err)
	}

	// End to end through the Map: a 2-D _int4 value into a named []int32.
	m := rangeTestMap()
	b, err := m.Encode(pgtype.Int4ArrayOID, pgtype.BinaryFormatCode, [][]int32{{1, 2}, {3, 4}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var ni2 namedInts
	if err := m.Scan(pgtype.Int4ArrayOID, pgtype.BinaryFormatCode, b, &ni2); err == nil {
		t.Errorf("2-D column into namedInts scanned without error as %v", ni2)
	}
	// A 1-D value into the named type still scans.
	b, err = m.Encode(pgtype.Int4ArrayOID, pgtype.BinaryFormatCode, []int32{7, 8}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var ni3 namedInts
	if err := m.Scan(pgtype.Int4ArrayOID, pgtype.BinaryFormatCode, b, &ni3); err != nil || !reflect.DeepEqual([]int32(ni3), []int32{7, 8}) {
		t.Errorf("1-D into namedInts = %v %v", ni3, err)
	}

	// The multi-dimensional form keeps its shape for bounds 1..n ...
	encoded := func(dims []pgtype.ArrayDimension, elems ...int32) []byte {
		t.Helper()
		b, err := m.Encode(pgtype.Int4ArrayOID, pgtype.BinaryFormatCode, pgtype.Array[int32]{Elements: elems, Dims: dims, Valid: true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	b = encoded([]pgtype.ArrayDimension{{Length: 2, LowerBound: 1}, {Length: 2, LowerBound: 1}}, 1, 2, 3, 4)
	var grid2 [][]int32
	if err := m.Scan(pgtype.Int4ArrayOID, pgtype.BinaryFormatCode, b, &grid2); err != nil || !reflect.DeepEqual(grid2, [][]int32{{1, 2}, {3, 4}}) {
		t.Errorf("2-D bounds 1..n into [][]int32 = %v %v", grid2, err)
	}
	// ... and refuses a lower bound other than 1 instead of resetting it.
	b = encoded([]pgtype.ArrayDimension{{Length: 2, LowerBound: 0}, {Length: 2, LowerBound: 0}}, 1, 2, 3, 4)
	grid2 = nil
	if err := m.Scan(pgtype.Int4ArrayOID, pgtype.BinaryFormatCode, b, &grid2); err == nil || !strings.Contains(err.Error(), "lower bound 0") {
		t.Errorf("2-D bounds [0:1][0:1] into [][]int32: err = %v, grid = %v", err, grid2)
	}
	// A 1-D array with a lower bound other than 1 is refused too.
	b = encoded([]pgtype.ArrayDimension{{Length: 2, LowerBound: 0}}, 5, 6)
	grid2 = nil
	if err := m.Scan(pgtype.Int4ArrayOID, pgtype.BinaryFormatCode, b, &grid2); err == nil || !strings.Contains(err.Error(), "lower bound 0") {
		t.Errorf("1-D bounds [0:1] into [][]int32: err = %v, grid = %v", err, grid2)
	}
}

// The scan-plan cache is bounded: storing beyond the cap clears it instead
// of growing without limit, and plans are still rebuilt on demand.
func TestPlanCacheIsBounded(t *testing.T) {
	rt := reflect.TypeFor[int]()
	for i := range maxPlanCacheEntries + 5 {
		storePlan(planKey{rt: rt, cols: fmt.Sprint(i)}, &scanPlan{})
	}
	planCacheMu.Lock()
	n := len(planCache)
	planCacheMu.Unlock()
	if n > maxPlanCacheEntries {
		t.Fatalf("plan cache holds %d entries, want <= %d", n, maxPlanCacheEntries)
	}
	type cacheRow struct{ ID int64 }
	p, err := planFor(reflect.TypeFor[cacheRow](), []string{"id"})
	if err != nil || p == nil {
		t.Fatalf("planFor after eviction: %v %v", p, err)
	}
}

// A custom range OID registered with a plain pgx RangeCodec becomes
// scannable into Null[Range] once its codec is wrapped (LoadTypes does
// this for database-defined ranges).
func TestWrapRangeCodecCustomOID(t *testing.T) {
	m := pgtype.NewMap()
	int4t, ok := m.TypeForOID(pgtype.Int4OID)
	if !ok {
		t.Fatal("int4 type missing from a fresh Map")
	}
	const customOID = 999001
	m.RegisterType(&pgtype.Type{Name: "app.my_range", OID: customOID, Codec: &pgtype.RangeCodec{ElementType: int4t}})
	wrapRangeCodec(m, customOID)
	dt, ok := m.TypeForOID(customOID)
	if !ok {
		t.Fatal("custom range type missing after wrap")
	}
	if _, wrapped := dt.Codec.(qtRangeCodec); !wrapped {
		t.Fatalf("custom range codec after wrap = %T, want qtRangeCodec", dt.Codec)
	}
	want := qt.Range[int32]{Lower: p32(1), Upper: p32(5), LowerInc: true}
	for _, format := range []int16{pgtype.BinaryFormatCode, pgtype.TextFormatCode} {
		wire, err := m.Encode(customOID, format, qt.Some(want), nil)
		if err != nil {
			t.Fatalf("format %d encode: %v", format, err)
		}
		var got qt.Null[qt.Range[int32]]
		if err := m.Scan(customOID, format, wire, &got); err != nil {
			t.Fatalf("format %d scan: %v", format, err)
		}
		if !got.Valid || !reflect.DeepEqual(got.V, want) {
			t.Errorf("format %d scan = %+v, want %v", format, got, want)
		}
	}
	// NULL round-trips as Valid=false.
	wire, err := m.Encode(customOID, pgtype.BinaryFormatCode, qt.None[qt.Range[int32]](), nil)
	if err != nil {
		t.Fatal(err)
	}
	var got qt.Null[qt.Range[int32]]
	if err := m.Scan(customOID, pgtype.BinaryFormatCode, wire, &got); err != nil {
		t.Fatal(err)
	}
	if got.Valid {
		t.Errorf("NULL scan = %+v, want Valid=false", got)
	}
}

func TestNullNonRangeReaderDoesNotMatchRangeHelpers(t *testing.T) {
	var v qt.Null[string]
	if _, ok := rangeReaderOf(v); ok {
		t.Error("rangeReaderOf(qt.Null[string]) = true, want false")
	}
	if _, ok := rangeReaderOf(&v); ok {
		t.Error("rangeReaderOf(*qt.Null[string]) = true, want false")
	}
	if _, ok := multirangeReaderOf(v); ok {
		t.Error("multirangeReaderOf(qt.Null[string]) = true, want false")
	}
	if _, ok := multirangeReaderOf(&v); ok {
		t.Error("multirangeReaderOf(*qt.Null[string]) = true, want false")
	}
}
