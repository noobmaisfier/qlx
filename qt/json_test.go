package qt_test

import (
	"encoding/json"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/noobmaisfier/qlx/qt"
)

// The JSON forms quoted in docs/dtos.md. These are a public contract: a
// change here is a breaking change for every API that returns a qt value.

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("%T: %v", v, err)
	}
	return string(b)
}

func TestJSONScalarForms(t *testing.T) {
	ptr := func(v int) *int { return &v }
	cases := []struct {
		name string
		v    any
		want string
	}{
		{"null value", qt.Null[string]{}, `null`},
		{"null set", qt.Some("x"), `"x"`},
		{"date", qt.DateOf(2024, time.February, 29), `"2024-02-29"`},
		{"date infinity", qt.DateInfinity, `"infinity"`},
		{"timestamptz", qt.TimestamptzOf(time.Date(2024, 2, 29, 1, 2, 3, 0, time.UTC)), `"2024-02-29T01:02:03Z"`},
		{"timestamptz infinity", qt.TimestamptzInfinity, `"infinity"`},
		{"local time", qt.LocalTime(time.Date(2024, 2, 29, 1, 2, 3, 123456000, time.UTC)), `"2024-02-29T01:02:03.123456"`},
		{"local time infinity", qt.LocalTimeInfinity, `"infinity"`},
		{"local time -infinity", qt.LocalTimeNegInfinity, `"-infinity"`},
		{"null local time", qt.Some(qt.LocalTimeInfinity), `"infinity"`},
		{"numeric", qt.Numeric("1.50"), `"1.50"`},
		{"time of day", qt.TimeOfDayOf(1, 0, 0, 0), `"01:00:00"`},
		{"interval", qt.Interval{Months: 14, Days: 3, Micros: 3600e6}, `"P1Y2M3DT1H"`},
		{"range", qt.Range[int]{Lower: ptr(1), Upper: ptr(5), LowerInc: true}, `{"lower":1,"upper":5,"lower_inc":true,"upper_inc":false}`},
		{"empty range", qt.Range[int]{Empty: true}, `{"empty":true}`},
		{"null range", qt.Range[int]{Null: true}, `null`},
		{"multirange", qt.Multirange[int]{{Lower: ptr(1), Upper: ptr(2), LowerInc: true}}, `[{"lower":1,"upper":2,"lower_inc":true,"upper_inc":false}]`},
		{"empty multirange", qt.Multirange[int]{}, `[]`},
		{"null multirange", qt.Multirange[int](nil), `null`},
		{"jsonb", qt.RawJSON{V: json.RawMessage(`{"a":1}`)}, `{"a":1}`},
		{"addr", netip.MustParseAddr("10.0.0.1"), `"10.0.0.1"`},
		{"vector", qt.Vector{1, 2}, `[1,2]`},
		{"char", qt.Char(97), `97`},
	}
	for _, c := range cases {
		if got := mustJSON(t, c.v); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestJSONScalarFormsBack(t *testing.T) {
	var d qt.Date
	if err := json.Unmarshal([]byte(`"2024-02-29"`), &d); err != nil || d != qt.DateOf(2024, 2, 29) {
		t.Errorf("date: %v %v", d, err)
	}
	var ts qt.Timestamptz
	if err := json.Unmarshal([]byte(`"2024-02-29T01:02:03Z"`), &ts); err != nil || !ts.Time().Equal(time.Date(2024, 2, 29, 1, 2, 3, 0, time.UTC)) {
		t.Errorf("timestamptz: %v %v", ts, err)
	}
	if err := json.Unmarshal([]byte(`"infinity"`), &ts); err != nil || !ts.IsInfinite() {
		t.Errorf("timestamptz infinity: %v %v", ts, err)
	}
	var lt qt.LocalTime
	wantLT := qt.LocalTime(time.Date(2024, 2, 29, 1, 2, 3, 123456000, time.UTC))
	if err := json.Unmarshal([]byte(`"2024-02-29T01:02:03.123456"`), &lt); err != nil || lt != wantLT {
		t.Errorf("local time: %v %v", lt, err)
	}
	if err := json.Unmarshal([]byte(`"2024-02-29 01:02:03.123456"`), &lt); err != nil || lt != wantLT {
		t.Errorf("local time, space form: %v %v", lt, err)
	}
	if err := json.Unmarshal([]byte(`"infinity"`), &lt); err != nil || !lt.IsInfinite() || lt.Sign() != 1 {
		t.Errorf("local time infinity: %v %v", lt, err)
	}
	var nlt qt.Null[qt.LocalTime]
	if err := json.Unmarshal([]byte(`"2024-02-29T01:02:03.123456"`), &nlt); err != nil || !nlt.Valid || nlt.V != wantLT {
		t.Errorf("null local time: %+v %v", nlt, err)
	}
	var n qt.Null[netip.Addr]
	if err := json.Unmarshal([]byte(`null`), &n); err != nil || n.Valid {
		t.Errorf("null addr: %v %v", n, err)
	}
	if err := json.Unmarshal([]byte(`"10.0.0.1"`), &n); err != nil || !n.Valid || n.V != netip.MustParseAddr("10.0.0.1") {
		t.Errorf("addr: %v %v", n, err)
	}
}

func TestJSONIntervalBack(t *testing.T) {
	for in, want := range map[string]qt.Interval{
		`"P1Y2M3DT1H"`:                    {Months: 14, Days: 3, Micros: 3600e6},
		`"1 year 2 mons 3 days 01:00:00"`: {Months: 14, Days: 3, Micros: 3600e6},
		`"PT0S"`:                          {},
	} {
		var got qt.Interval
		if err := json.Unmarshal([]byte(in), &got); err != nil || got != want {
			t.Errorf("%s: %+v %v, want %+v", in, got, err, want)
		}
	}
	// A round trip must preserve the components, which are not
	// interconvertible.
	for _, v := range []qt.Interval{
		{Months: -14, Days: 3, Micros: -3600e6},
		{Months: 0, Days: 0, Micros: 1_500_000},
	} {
		var back qt.Interval
		if err := json.Unmarshal([]byte(mustJSON(t, v)), &back); err != nil || back != v {
			t.Errorf("round trip %+v: %+v %v", v, back, err)
		}
	}
}

func TestJSONRangeBack(t *testing.T) {
	var r qt.Range[int]
	if err := json.Unmarshal([]byte(`{"lower":1,"upper":5,"lower_inc":true,"upper_inc":false}`), &r); err != nil {
		t.Fatal(err)
	}
	if r.Lower == nil || *r.Lower != 1 || r.Upper == nil || *r.Upper != 5 || !r.LowerInc || r.UpperInc || r.Empty || r.Null {
		t.Errorf("range: %+v", r)
	}
	if err := json.Unmarshal([]byte(`{"empty":true}`), &r); err != nil || !r.Empty {
		t.Errorf("empty: %+v %v", r, err)
	}
	if err := json.Unmarshal([]byte(`null`), &r); err != nil || !r.Null {
		t.Errorf("null: %+v %v", r, err)
	}
	for _, bad := range []string{
		`{"lower_inc":true}`,
		`{"upper_inc":true}`,
	} {
		if err := json.Unmarshal([]byte(bad), &r); err == nil {
			t.Errorf("%s: inclusive bound on an unbounded side accepted", bad)
		}
	}
	var m qt.Multirange[int]
	if err := json.Unmarshal([]byte(`[{"lower":1,"upper":2,"lower_inc":true}]`), &m); err != nil || len(m) != 1 || *m[0].Lower != 1 {
		t.Errorf("multirange: %+v %v", m, err)
	}
	if err := json.Unmarshal([]byte(`null`), &m); err != nil || m != nil {
		t.Errorf("null multirange: %+v %v", m, err)
	}
	if err := json.Unmarshal([]byte(`[]`), &m); err != nil || m == nil || len(m) != 0 {
		t.Errorf("empty multirange: %+v %v", m, err)
	}
}

func TestJSONOpt(t *testing.T) {
	type body struct {
		Text qt.Opt[string]          `json:"text,omitzero"`
		Nick qt.Opt[qt.Null[string]] `json:"nick,omitzero"`
		Keep qt.Opt[int]             `json:"keep,omitzero"`
	}
	var b body
	if err := json.Unmarshal([]byte(`{"text":"x","nick":null,"keep":null}`), &b); err != nil {
		t.Fatal(err)
	}
	if !b.Text.Set || b.Text.V != "x" {
		t.Errorf("text: %+v", b.Text)
	}
	if !b.Nick.Set || b.Nick.V.Valid {
		t.Errorf("an explicit null must set the option: %+v", b.Nick)
	}
	if b.Keep.Set {
		t.Errorf("null on a plain int must leave the option unset: %+v", b.Keep)
	}
	if got, want := mustJSON(t, b), `{"text":"x","nick":null}`; got != want {
		t.Errorf("omitzero: %s, want %s", got, want)
	}
	if !qt.Of(1).IsSet() || qt.Of(1).IsZero() {
		t.Error("a set option is set")
	}
	if qt.Unset[int]().IsSet() || !qt.Unset[int]().IsZero() {
		t.Error("an unset option is not set")
	}
	if got := mustJSON(t, qt.Unset[int]()); got != `null` {
		t.Errorf("unset without omitzero: %s", got)
	}
}

func TestOptNullUnsetWithoutOmitzeroIsAnError(t *testing.T) {
	type bad struct {
		Nick qt.Opt[qt.Null[string]] `json:"nick"` //qlx:ignore the point of this test: no omitzero
	}
	if _, err := json.Marshal(bad{}); !errors.Is(err, qt.ErrUnsetOptNull) {
		t.Fatalf("want ErrUnsetOptNull, got %v", err)
	}
	type ok struct {
		Nick qt.Opt[qt.Null[string]] `json:"nick,omitzero"`
	}
	if b, err := json.Marshal(ok{}); err != nil || string(b) != `{}` {
		t.Errorf("omitzero must leave the key out: %s %v", b, err)
	}
	// An explicit NULL still round-trips, and a plain Opt keeps writing null.
	if b, err := json.Marshal(ok{Nick: qt.Opt[qt.Null[string]]{Set: true}}); err != nil || string(b) != `{"nick":null}` {
		t.Errorf("set NULL: %s %v", b, err)
	}
	type plain struct {
		S qt.Opt[string] `json:"s"`
	}
	if b, err := json.Marshal(plain{}); err != nil || string(b) != `{"s":null}` {
		t.Errorf("plain Opt: %s %v", b, err)
	}
}

// JSONKeys is the hint qjson uses to refuse unknown keys inside a range; it
// must list exactly the keys MarshalJSON can emit.
func TestRangeJSONKeysMatchTheMarshaledForm(t *testing.T) {
	one, five := 1, 5
	r := qt.Range[int]{Lower: &one, Upper: &five, LowerInc: true}
	forms := []qt.Range[int]{r, {Empty: true}}
	for _, f := range forms {
		b, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		for k := range m {
			known := false
			for _, hint := range f.JSONKeys() {
				if hint == k {
					known = true
				}
			}
			if !known {
				t.Errorf("Range marshals %q, which JSONKeys does not list", k)
			}
		}
	}
}

// Range and Multirange can hold a JSON null (Range.Null, a nil Multirange),
// so — like Null[T] — an explicit null must set an Opt of them, and an unset
// one must refuse to marshal as null (it would read back as an explicit NULL).
func TestJSONOptRangeNull(t *testing.T) {
	one, five := 1, 5
	// Opt[Range] holding an explicit NULL range round-trips through "null".
	o := qt.Opt[qt.Range[int]]{V: qt.Range[int]{Null: true}, Set: true}
	if got := mustJSON(t, o); got != `null` {
		t.Fatalf("Opt[Range{Null}] marshals as %s, want null", got)
	}
	var back qt.Opt[qt.Range[int]]
	if err := json.Unmarshal([]byte(`null`), &back); err != nil || !back.Set || !back.V.Null {
		t.Fatalf("Opt[Range] from null: %+v %v, want Set with V.Null", back, err)
	}
	// A non-null range keeps its bounds through the option.
	o2 := qt.Of(qt.Range[int]{Lower: &one, Upper: &five, LowerInc: true})
	var back2 qt.Opt[qt.Range[int]]
	if err := json.Unmarshal([]byte(mustJSON(t, o2)), &back2); err != nil || !back2.Set ||
		back2.V.Lower == nil || *back2.V.Lower != 1 || back2.V.Upper == nil || *back2.V.Upper != 5 || !back2.V.LowerInc {
		t.Fatalf("Opt[Range] round trip: %+v %v", back2, err)
	}
	// Opt[Multirange] holding NULL (a nil multirange) likewise.
	om := qt.Opt[qt.Multirange[int]]{V: nil, Set: true}
	if got := mustJSON(t, om); got != `null` {
		t.Fatalf("Opt[Multirange nil] marshals as %s, want null", got)
	}
	var backM qt.Opt[qt.Multirange[int]]
	if err := json.Unmarshal([]byte(`null`), &backM); err != nil || !backM.Set || backM.V != nil {
		t.Fatalf("Opt[Multirange] from null: %+v %v, want Set with nil V", backM, err)
	}
	// Unset Opt[Range]/Opt[Multirange] without omitzero is an error, as for
	// Opt[Null[T]]: null would read back as the explicit NULL above.
	if _, err := json.Marshal(qt.Opt[qt.Range[int]]{}); !errors.Is(err, qt.ErrUnsetOptNull) {
		t.Fatalf("unset Opt[Range]: want ErrUnsetOptNull, got %v", err)
	}
	if _, err := json.Marshal(qt.Opt[qt.Multirange[int]]{}); !errors.Is(err, qt.ErrUnsetOptNull) {
		t.Fatalf("unset Opt[Multirange]: want ErrUnsetOptNull, got %v", err)
	}
	// Text has no NULL, so these options cannot be read from text either.
	var ot qt.Opt[qt.Range[int]]
	if err := ot.UnmarshalText([]byte("[1,5)")); err == nil {
		t.Fatal("Opt[Range] read from text")
	}
	var omt qt.Opt[qt.Multirange[int]]
	if err := omt.UnmarshalText([]byte("{[1,5)}")); err == nil {
		t.Fatal("Opt[Multirange] read from text")
	}
}

func TestOptUnmarshalText(t *testing.T) {
	var s qt.Opt[string]
	if err := s.UnmarshalText([]byte("x")); err != nil || !s.Set || s.V != "x" {
		t.Fatalf("string: %+v %v", s, err)
	}
	var n qt.Opt[int32]
	if err := n.UnmarshalText([]byte("-12")); err != nil || !n.Set || n.V != -12 {
		t.Fatalf("int32: %+v %v", n, err)
	}
	if err := n.UnmarshalText([]byte("99999999999")); err == nil {
		t.Fatal("int32 overflow accepted")
	}
	var b qt.Opt[bool]
	if err := b.UnmarshalText([]byte("true")); err != nil || !b.V {
		t.Fatalf("bool: %+v %v", b, err)
	}
	var d qt.Opt[qt.Date]
	if err := d.UnmarshalText([]byte("2026-03-04")); err != nil || !d.Set {
		t.Fatalf("date: %+v %v", d, err)
	}
	var p qt.Opt[*int]
	if err := p.UnmarshalText([]byte("5")); err != nil || !p.Set || *p.V != 5 {
		t.Fatalf("*int: %+v %v", p, err)
	}
	var bad qt.Opt[int]
	bad = qt.Of(3)
	if err := bad.UnmarshalText([]byte("x")); err == nil || !bad.Set || bad.V != 3 {
		t.Fatalf("a failed parse must leave the option as it was: %+v %v", bad, err)
	}
	var nn qt.Opt[qt.Null[string]]
	if err := nn.UnmarshalText([]byte("x")); err == nil {
		t.Fatal("qt.Opt[qt.Null[T]] read from text")
	}
}

// Scanning the JSON null document into a typed JSONB zeroes it: encoding/json
// ignores null for a struct/scalar, which would otherwise leak the fields the
// receiver already held. The raw form keeps "null" as its document.
func TestJSONBScanNullZeroesTyped(t *testing.T) {
	type settings struct {
		Theme string `json:"theme"`
		Level int    `json:"level"`
	}
	j := qt.JSONOf(settings{Theme: "dark", Level: 3})
	if err := j.Scan("null"); err != nil {
		t.Fatal(err)
	}
	if j.V != (settings{}) {
		t.Errorf("JSONB[settings].Scan(\"null\") = %+v, want zero", j.V)
	}
	j = qt.JSONOf(settings{Theme: "dark", Level: 3})
	if err := j.Scan([]byte(" null ")); err != nil || j.V != (settings{}) {
		t.Errorf("JSONB[settings].Scan([]byte(\" null \")) = %+v %v, want zero", j.V, err)
	}
	// A non-null document still decodes over the old value.
	j = qt.JSONOf(settings{Theme: "dark", Level: 3})
	if err := j.Scan(`{"theme":"light"}`); err != nil || j.V.Theme != "light" {
		t.Errorf("JSONB[settings].Scan(object) = %+v %v", j.V, err)
	}
	// Scalars and slices are zeroed too (json.Unmarshal would leave an int).
	n := qt.JSONOf(42)
	if err := n.Scan("null"); err != nil || n.V != 0 {
		t.Errorf("JSONB[int].Scan(\"null\") = %+v %v, want 0", n.V, err)
	}
	// RawJSON keeps "null" as the document text, unchanged.
	var r qt.RawJSON
	if err := r.Scan("null"); err != nil || string(r.V) != "null" {
		t.Errorf("RawJSON.Scan(\"null\") = %q %v, want the null document", r.V, err)
	}
	// A type with its own UnmarshalJSON keeps its null meaning: zeroing
	// would erase it (Range becomes Null, Opt[Null[T]] set-to-NULL).
	one := 5
	rj := qt.JSONOf(qt.Range[int]{Lower: &one, LowerInc: true})
	if err := rj.Scan("null"); err != nil || !rj.V.Null {
		t.Errorf("JSONB[Range].Scan(\"null\") = %+v %v, want Null range", rj.V, err)
	}
	oj := qt.JSONOf(qt.OptSome(qt.Of(qt.None[int]())))
	if err := oj.Scan("null"); err != nil || !oj.V.Set || oj.V.V.Valid {
		t.Errorf("JSONB[Opt[Null[int]]].Scan(\"null\") = %+v %v, want set-to-NULL", oj.V, err)
	}
}

// Scanning a copied JSONB must not overwrite the original's bytes: the
// backing array is shared by a struct copy, so Scan installs a fresh slice.
func TestJSONBScanDoesNotAliasCopies(t *testing.T) {
	var a qt.RawJSON
	if err := a.Scan([]byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	cp := a
	if err := cp.Scan([]byte(`{"b":2}`)); err != nil {
		t.Fatal(err)
	}
	if got := string(a.V); got != `{"a":1}` {
		t.Fatalf("the original changed through a copy: %s", got)
	}
}
