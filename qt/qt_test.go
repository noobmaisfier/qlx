package qt_test

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/noobmaisfier/qlx/qt"
)

func TestNullScanValueJSON(t *testing.T) {
	var n qt.Null[int64]
	if err := n.Scan(nil); err != nil || n.Valid {
		t.Fatalf("nil must scan to NULL: %v %+v", err, n)
	}
	if err := n.Scan(int64(7)); err != nil || !n.Valid || n.V != 7 {
		t.Fatalf("value scan: %v %+v", err, n)
	}
	if v, _ := n.Value(); v != int64(7) {
		t.Fatalf("Value() = %v", v)
	}
	if v, _ := (qt.Null[string]{}).Value(); v != nil {
		t.Fatalf("NULL Value() = %v", v)
	}
	b, _ := json.Marshal(struct {
		A qt.Null[string]
		B qt.Null[string]
	}{B: qt.Some("x")})
	if string(b) != `{"A":null,"B":"x"}` {
		t.Fatalf("json: %s", b)
	}
	var back struct{ A, B qt.Null[string] }
	if err := json.Unmarshal(b, &back); err != nil || back.A.Valid || back.B.V != "x" || !back.B.Valid {
		t.Fatalf("round trip: %v %+v", err, back)
	}
}

func TestNullIsNull(t *testing.T) {
	if !(qt.Null[int]{}).IsNull() {
		t.Fatal("the zero Null is NULL")
	}
	if (qt.Some(1)).IsNull() {
		t.Fatal("Some(1) is not NULL")
	}
}

func TestIntervalParse(t *testing.T) {
	cases := map[string]qt.Interval{
		"1 year 2 mons 3 days 04:05:06.5": {Months: 14, Days: 3, Micros: 4*3600e6 + 5*60e6 + 6_500_000},
		"-1 days +02:03:04":               {Days: -1, Micros: 2*3600e6 + 3*60e6 + 4e6},
		"00:00:00":                        {},
		"P1Y2M3DT4H5M6S":                  {Months: 14, Days: 3, Micros: 4*3600e6 + 5*60e6 + 6e6},
		"P0.5D":                           {Micros: 12 * 3600e6},
		"P-0.5D":                          {Micros: -12 * 3600e6},
		"P1.5W":                           {Days: 10, Micros: 12 * 3600e6},
		"P0.5M":                           {Days: 15},
		"P1.5M":                           {Months: 1, Days: 15},
		"P-1.5M":                          {Months: -1, Days: -15},
		"P0.05M":                          {Days: 1, Micros: 12 * 3600e6},
		"P0.5Y":                           {Months: 6},
	}
	for in, want := range cases {
		got, err := qt.ParseInterval(in)
		if err != nil || got != want {
			t.Errorf("%q: got %+v, %v; want %+v", in, got, err, want)
		}
	}
	if _, err := qt.ParseInterval("3 fortnights"); err == nil {
		t.Error("unknown unit accepted")
	}
	for _, in := range []string{
		"2147483648 mons",
		"2147483648 days",
		"178956971 years",
		"P2147483648M",
		"P2147483648D",
		"P999999999999999999999999999999Y",
		"12:-1:00",
		"12:60:00",
		"12:00:-1",
		"12:00:60",
		"12:+1:00",
		"--1:00:00",
		"9223372036854775807:00:00",
		"0:0:1e300",
		"0:0:NaN",
		"0:0:Inf",
		"P1",
		"P1Y2",
		"P1T2H",
		"PT1T2H",
		"P",
		"PT",
		"P1YT",
	} {
		if _, err := qt.ParseInterval(in); err == nil {
			t.Errorf("%q: invalid or overflowing interval accepted", in)
		}
	}

	minIv := qt.Interval{Micros: math.MinInt64}
	s := minIv.String()
	if s != "PT-2562047788H-54.775808S" {
		t.Fatalf("MinInt64 Interval.String() = %q", s)
	}
	back, err := qt.ParseInterval(s)
	if err != nil || back != minIv {
		t.Fatalf("ParseInterval(%q) = %+v, %v; want %+v", s, back, err, minIv)
	}
	for _, blank := range []string{"", "   ", "\t\n"} {
		if _, err := qt.ParseInterval(blank); err == nil {
			t.Errorf("ParseInterval(%q) succeeded, want error", blank)
		}
	}
}

func TestNullCharScanAndJSONWhitespace(t *testing.T) {
	var c qt.Null[qt.Char]
	if err := c.Scan("r"); err != nil || !c.Valid || c.V != 'r' {
		t.Fatalf("Null[Char].Scan(\"r\"): %+v %v", c, err)
	}
	if err := c.Scan(""); err != nil || !c.Valid || c.V != 0 {
		t.Fatalf("Null[Char].Scan(\"\"): %+v %v", c, err)
	}

	type S struct {
		A int
		B string
	}
	n := qt.Some(S{A: 7, B: "stale"})
	if err := json.Unmarshal([]byte("  null  "), &n); err != nil || n.Valid {
		t.Fatalf("Null[S].UnmarshalJSON(whitespace null): %+v %v", n, err)
	}
	n2 := qt.Some(S{A: 7, B: "stale"})
	if err := json.Unmarshal([]byte(`{"A":1}`), &n2); err != nil || !n2.Valid || n2.V.A != 1 || n2.V.B != "" {
		t.Fatalf("Null[S].UnmarshalJSON must not leak stale fields: %+v %v", n2, err)
	}
}

func TestOptSome(t *testing.T) {
	if got := qt.OptSome(qt.Unset[int64]()); got.Set || got.V.Valid {
		t.Fatalf("OptSome(Unset) = %+v, want unset", got)
	}
	if got := qt.OptSome(qt.Of(int64(42))); !got.Set || !got.V.Valid || got.V.V != 42 {
		t.Fatalf("OptSome(Of(42)) = %+v, want set Some(42)", got)
	}
	if got := qt.OptSome(qt.Of(int64(0))); !got.Set || !got.V.Valid || got.V.V != 0 {
		t.Fatalf("OptSome(Of(0)) = %+v, want set Some(0)", got)
	}
	if got := qt.OptSome(qt.Of("")); !got.Set || !got.V.Valid || got.V.V != "" {
		t.Fatalf("OptSome(Of(\"\")) = %+v, want set Some(\"\")", got)
	}
}

func TestNullScanOid8(t *testing.T) {
	var o qt.Null[qt.Oid8]
	if err := o.Scan(int64(42)); err != nil || !o.Valid || o.V != "42" {
		t.Fatalf("Null[Oid8].Scan(int64(42)) = %+v, err=%v", o, err)
	}
	if err := o.Scan(uint64(18446744073709551615)); err != nil || !o.Valid || o.V != "18446744073709551615" {
		t.Fatalf("Null[Oid8].Scan(uint64 max) = %+v, err=%v", o, err)
	}
	if err := o.Scan("99"); err != nil || !o.Valid || o.V != "99" {
		t.Fatalf("Null[Oid8].Scan(\"99\") = %+v, err=%v", o, err)
	}
}
