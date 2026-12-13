package qt

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"
)

func ip(v int) *int { return &v }

// 1. TimeOfDay.On must place wall-clock components, not add a duration to
// midnight (which shifts across a DST transition).
func TestTimeOfDayOnDST(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// 2024-03-10 springs forward 02:00 -> 03:00.
	got := TimeOfDayOf(4, 30, 15, 123000).On(DateOf(2024, time.March, 10), loc)
	if got.Hour() != 4 || got.Minute() != 30 || got.Second() != 15 || got.Nanosecond() != 123000000 {
		t.Fatalf("On across spring-forward = %v, want 04:30:15.123", got)
	}
	// 24:00:00 normalises to the next midnight.
	end := TimeOfDayOf(24, 0, 0, 0).On(DateOf(2024, time.March, 10), loc)
	want := time.Date(2024, time.March, 11, 0, 0, 0, 0, loc)
	if !end.Equal(want) || end.Day() != 11 || end.Hour() != 0 {
		t.Fatalf("24:00 On = %v, want %v", end, want)
	}
	// Fall-back day likewise keeps the wall clock.
	got = TimeOfDayOf(4, 30, 0, 0).On(DateOf(2024, time.November, 3), loc)
	if got.Hour() != 4 || got.Minute() != 30 {
		t.Fatalf("On across fall-back = %v, want 04:30", got)
	}
}

// 1b. TimeOfDay.On follows PostgreSQL for nonexistent and ambiguous wall
// times, where Go's time.Date diverges.
func TestTimeOfDayOnPGDSTSemantics(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// Spring-forward gap: 02:30 does not exist on 2024-03-10; PostgreSQL
	// shifts it forward past the gap to 03:30 -04:00 (Go gives 01:30 -05:00).
	gap := TimeOfDayOf(2, 30, 0, 0).On(DateOf(2024, time.March, 10), loc)
	if gap.Hour() != 3 || gap.Minute() != 30 {
		t.Fatalf("gap 02:30 On = %v, want 03:30", gap)
	}
	if _, off := gap.Zone(); off != -4*3600 {
		t.Fatalf("gap 02:30 offset = %d, want -14400 (-04:00)", off)
	}
	if want := time.Date(2024, time.March, 10, 7, 30, 0, 0, time.UTC); !gap.Equal(want) {
		t.Fatalf("gap 02:30 instant = %v, want %v", gap, want)
	}
	// Fall-back ambiguity: 01:30 occurs twice on 2024-11-03; PostgreSQL
	// chooses the second (standard) occurrence, 01:30 -05:00 (Go gives -04:00).
	amb := TimeOfDayOf(1, 30, 0, 0).On(DateOf(2024, time.November, 3), loc)
	if amb.Hour() != 1 || amb.Minute() != 30 {
		t.Fatalf("ambiguous 01:30 On = %v, want 01:30", amb)
	}
	if _, off := amb.Zone(); off != -5*3600 {
		t.Fatalf("ambiguous 01:30 offset = %d, want -18000 (-05:00, second occurrence)", off)
	}
	if want := time.Date(2024, time.November, 3, 6, 30, 0, 0, time.UTC); !amb.Equal(want) {
		t.Fatalf("ambiguous 01:30 instant = %v, want %v", amb, want)
	}
	// Unambiguous times are unchanged.
	if got := TimeOfDayOf(4, 30, 0, 0).On(DateOf(2024, time.March, 10), loc); got.Hour() != 4 || got.Minute() != 30 {
		t.Fatalf("unambiguous 04:30 On = %v, want 04:30", got)
	}
	if got := TimeOfDayOf(4, 30, 0, 0).On(DateOf(2024, time.November, 3), loc); got.Hour() != 4 || got.Minute() != 30 {
		t.Fatalf("unambiguous fall 04:30 On = %v, want 04:30", got)
	}
	// Lord Howe: 30-minute DST shifts.
	lh, err := time.LoadLocation("Australia/Lord_Howe")
	if err != nil {
		t.Fatal(err)
	}
	// Spring forward 2024-10-06 02:00 -> 02:30; 02:15 shifts to 02:45 +11:00.
	gapLH := TimeOfDayOf(2, 15, 0, 0).On(DateOf(2024, time.October, 6), lh)
	if gapLH.Hour() != 2 || gapLH.Minute() != 45 {
		t.Fatalf("Lord Howe gap 02:15 On = %v, want 02:45", gapLH)
	}
	if _, off := gapLH.Zone(); off != 11*3600 {
		t.Fatalf("Lord Howe gap offset = %d, want 39600 (+11:00)", off)
	}
	// Fall back 2024-04-07 02:00 -> 01:30; 01:45 is ambiguous and resolves
	// to the second occurrence at +10:30.
	ambLH := TimeOfDayOf(1, 45, 0, 0).On(DateOf(2024, time.April, 7), lh)
	if ambLH.Hour() != 1 || ambLH.Minute() != 45 {
		t.Fatalf("Lord Howe ambiguous 01:45 On = %v, want 01:45", ambLH)
	}
	if _, off := ambLH.Zone(); off != 10*3600+1800 {
		t.Fatalf("Lord Howe ambiguous offset = %d, want 37800 (+10:30, second occurrence)", off)
	}
	// Infinite dates have no instant.
	if got := TimeOfDayOf(1, 0, 0, 0).On(DateInfinity, loc); !got.IsZero() {
		t.Errorf("On(DateInfinity) = %v, want zero time", got)
	}
	if got := TimeOfDayOf(1, 0, 0, 0).On(DateNegInfinity, loc); !got.IsZero() {
		t.Errorf("On(DateNegInfinity) = %v, want zero time", got)
	}
}

// 1c. 24:00:00 is 00:00:00 of the next day through the same PostgreSQL
// gap/ambiguous logic, not Go's time.Date normalisation of the following
// midnight (which disagrees at transitions that fall exactly on midnight).
func TestTimeOfDayOn24MidnightTransitions(t *testing.T) {
	cases := []struct {
		locName string
		day     Date
		next    Date
		wantUTC time.Time // the PostgreSQL result for 00:00:00 on next
	}{
		// Santiago springs forward at midnight: 00:00-01:00 on Sep 3 does
		// not exist, so PG shifts it forward past the gap to 01:00 -03:00.
		{"America/Santiago", DateOf(2023, time.September, 2), DateOf(2023, time.September, 3),
			time.Date(2023, time.September, 3, 4, 0, 0, 0, time.UTC)},
		// Havana falls back at midnight: 00:00 on Nov 5 occurs twice, and
		// PG chooses the second, standard-time occurrence (-05:00).
		{"America/Havana", DateOf(2023, time.November, 4), DateOf(2023, time.November, 5),
			time.Date(2023, time.November, 5, 5, 0, 0, 0, time.UTC)},
		// Apia skipped 2011-12-30 entirely (-10:00 -> +14:00): 24:00 on
		// Dec 29 is 00:00 on Dec 31 +14:00.
		{"Pacific/Apia", DateOf(2011, time.December, 29), DateOf(2011, time.December, 30),
			time.Date(2011, time.December, 30, 10, 0, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		loc, err := time.LoadLocation(c.locName)
		if err != nil {
			t.Fatal(err)
		}
		got := TimeOfDay(microsPerDay).On(c.day, loc)
		if ref := TimeOfDay(0).On(c.next, loc); !got.Equal(ref) {
			t.Errorf("%s: 24:00 On(%v) = %v, want 00:00 On(%v) = %v", c.locName, c.day, got, c.next, ref)
		}
		if !got.Equal(c.wantUTC) {
			t.Errorf("%s: 24:00 On(%v) = %v (%v), want instant %v", c.locName, c.day, got, got.Format("2006-01-02 15:04:05 -0700 MST"), c.wantUTC)
		}
		if got.Location() != loc {
			t.Errorf("%s: 24:00 On(%v) location = %v, want %v", c.locName, c.day, got.Location(), loc)
		}
	}
	// The ordinary (non-transition) case is still the next midnight.
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	got := TimeOfDay(microsPerDay).On(DateOf(2024, time.March, 10), loc)
	if want := time.Date(2024, time.March, 11, 0, 0, 0, 0, loc); !got.Equal(want) {
		t.Errorf("ordinary 24:00 On = %v, want %v", got, want)
	}
	// Infinite dates stay infinite through the 24:00 route.
	if got := TimeOfDay(microsPerDay).On(DateInfinity, loc); !got.IsZero() {
		t.Errorf("24:00 On(DateInfinity) = %v, want zero time", got)
	}
}

// 2. PostgreSQL emits zone offsets with seconds, e.g. -04:56:02.
func TestTimestamptzOffsetWithSeconds(t *testing.T) {
	want := time.Date(2024, 1, 1, 4, 56, 2, 0, time.UTC)
	for _, in := range []string{
		"2024-01-01 00:00:00-04:56:02",
		"2024-01-01T00:00:00-04:56:02",
	} {
		var x Timestamptz
		if err := x.Scan(in); err != nil {
			t.Fatalf("Scan(%q): %v", in, err)
		}
		if !x.Time().Equal(want) {
			t.Fatalf("Scan(%q) = %v, want %v", in, x.Time(), want)
		}
		var y Timestamptz
		if err := y.UnmarshalText([]byte(in)); err != nil || !y.Time().Equal(want) {
			t.Fatalf("UnmarshalText(%q) = %v %v", in, y, err)
		}
		var b Timestamptz
		if err := b.Scan([]byte(in)); err != nil || !b.Time().Equal(want) {
			t.Fatalf("Scan([]byte(%q)) = %v %v", in, b, err)
		}
	}
	var x Timestamptz
	if err := x.Scan("2024-01-01 12:00:00.123456789+05:30:15"); err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2024, 1, 1, 6, 29, 45, 123456789, time.UTC); !x.Time().Equal(want) {
		t.Fatalf("fractional offset-seconds = %v, want %v", x.Time(), want)
	}
}

// 3. PostgreSQL has no year 0, AD or BC.
func TestYearZeroRejected(t *testing.T) {
	for _, in := range []string{"0000-01-01", "0000-01-01 BC"} {
		if _, err := ParseDate(in); err == nil {
			t.Errorf("ParseDate(%q) accepted", in)
		}
	}
	var lt LocalTime
	for _, in := range []string{"0000-01-01 00:00:00", "0000-01-01T00:00:00 BC"} {
		if err := lt.Scan(in); err == nil {
			t.Errorf("LocalTime.Scan(%q) accepted", in)
		}
		if err := lt.UnmarshalText([]byte(in)); err == nil {
			t.Errorf("LocalTime.UnmarshalText(%q) accepted", in)
		}
	}
	var ts Timestamptz
	for _, in := range []string{"0000-01-01 00:00:00+00", "0000-01-01 00:00:00+00 BC"} {
		if err := ts.Scan(in); err == nil {
			t.Errorf("Timestamptz.Scan(%q) accepted", in)
		}
		if err := ts.UnmarshalText([]byte(in)); err == nil {
			t.Errorf("Timestamptz.UnmarshalText(%q) accepted", in)
		}
	}
	// 1 BC is a real PostgreSQL date and still parses.
	if _, err := ParseDate("0001-01-01 BC"); err != nil {
		t.Errorf("ParseDate(0001 BC): %v", err)
	}
}

// 4. Range JSON: marshaling must not emit what unmarshaling rejects, and the
// inclusive-unbounded check runs before the empty early return.
func TestRangeJSONInclusiveUnbounded(t *testing.T) {
	for name, r := range map[string]Range[int]{
		"lower":                {LowerInc: true},
		"upper":                {UpperInc: true},
		"empty lower":          {Empty: true, LowerInc: true},
		"empty upper":          {Empty: true, UpperInc: true},
		"null lower":           {Null: true, LowerInc: true},
		"null upper":           {Null: true, UpperInc: true},
		"null and empty lower": {Null: true, Empty: true, LowerInc: true},
		"null and empty":       {Null: true, Empty: true},
		// Bounds on a Null/Empty range must not be silently dropped either:
		// {"empty":true} cannot carry them back.
		"empty with lower":        {Empty: true, Lower: ip(1)},
		"empty with upper":        {Empty: true, Upper: ip(5)},
		"empty with both bounds":  {Empty: true, Lower: ip(1), Upper: ip(5)},
		"null with lower":         {Null: true, Lower: ip(1)},
		"null with upper":         {Null: true, Upper: ip(5)},
		"null with both bounds":   {Null: true, Lower: ip(1), Upper: ip(5)},
		"null and empty w/ lower": {Null: true, Empty: true, Lower: ip(1)},
	} {
		if _, err := json.Marshal(r); err == nil {
			t.Errorf("%s: MarshalJSON of inclusive unbounded bound accepted", name)
		}
	}
	// The same states via a multirange element are errors too.
	mBad := Multirange[int]{{Empty: true, Lower: ip(1)}}
	if _, err := json.Marshal(mBad); err == nil {
		t.Error("Multirange MarshalJSON with empty-with-bounds element accepted")
	}
	// And plain (boundless) Null/Empty still marshal as before.
	if b, err := json.Marshal(Range[int]{Empty: true}); err != nil || string(b) != `{"empty":true}` {
		t.Errorf("empty MarshalJSON = %s %v", b, err)
	}
	if b, err := json.Marshal(Range[int]{Null: true}); err != nil || string(b) != `null` {
		t.Errorf("null MarshalJSON = %s %v", b, err)
	}
	m := Multirange[int]{{Lower: ip(1), Upper: ip(2), LowerInc: true}, {LowerInc: true}}
	if _, err := json.Marshal(m); err == nil {
		t.Error("Multirange MarshalJSON with bad element accepted")
	}
	for _, in := range []string{
		`{"empty":true,"lower_inc":true}`,
		`{"empty":true,"upper_inc":true}`,
		`{"empty":true,"lower":1}`,
		`{"empty":true,"upper":5}`,
		`{"empty":true,"lower":1,"upper":5,"lower_inc":true}`,
		`{"empty":true,"lower":null,"upper":5}`,
		`[{"empty":true,"lower_inc":true}]`,
		`[{"empty":true,"lower":1}]`,
	} {
		var r Range[int]
		if err := json.Unmarshal([]byte(in), &r); err == nil {
			t.Errorf("%s accepted as Range", in)
		}
		var mm Multirange[int]
		if err := json.Unmarshal([]byte(in), &mm); err == nil && in[0] == '[' {
			t.Errorf("%s accepted as Multirange", in)
		}
	}
	// Valid forms still round-trip.
	r := Range[int]{Lower: ip(1), Upper: ip(5), LowerInc: true}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var back Range[int]
	if err := json.Unmarshal(b, &back); err != nil || *back.Lower != 1 || *back.Upper != 5 || !back.LowerInc {
		t.Fatalf("round trip: %s %+v %v", b, back, err)
	}
	var empty Range[int]
	if err := json.Unmarshal([]byte(`{"empty":true}`), &empty); err != nil || !empty.Empty {
		t.Fatalf("empty: %+v %v", empty, err)
	}
}

// 5. A NULL or empty element inside a multirange has no text form, and
// Range.Value / MarshalJSON refuse the Null&&Empty state outright.
func TestMultirangeValueNullElement(t *testing.T) {
	good := Range[int]{Lower: ip(1), Upper: ip(2), LowerInc: true}
	for name, m := range map[string]Multirange[int]{
		"null element":           {good, {Null: true}},
		"null and empty element": {good, {Null: true, Empty: true}},
		"only null and empty":    {{Null: true, Empty: true}},
	} {
		if v, err := m.Value(); err == nil {
			t.Errorf("%s: Value() = %v, want error", name, v)
		}
	}
	// Range.Value itself now refuses Null&&Empty (checkRange), as
	// MarshalJSON does; String stays a tolerant display (Null wins).
	if v, err := (Range[int]{Null: true, Empty: true}).Value(); err == nil {
		t.Fatalf("Range Null+Empty Value = %v, want an error", v)
	}
	if s := (Range[int]{Null: true, Empty: true}).String(); s != "NULL" {
		t.Fatalf("Range Null+Empty String = %q, want NULL", s)
	}
	// An empty element is refused too: a PostgreSQL multirange never
	// contains one, and the text form must not silently drop it.
	for name, m := range map[string]Multirange[int]{
		"empty element":       {good, {Empty: true}},
		"only empty elements": {{Empty: true}, {Empty: true}},
	} {
		if v, err := m.Value(); err == nil {
			t.Errorf("%s: Value() = %v, want error", name, v)
		}
	}
	// Ordinary elements still encode.
	v, err := Multirange[int]{good, {Lower: ip(3), Upper: ip(4)}}.Value()
	if err != nil || v == nil {
		t.Fatalf("valid multirange Value = %v %v", v, err)
	}
	if s, _ := v.(string); s == "{(,)}" || s == "" {
		t.Fatalf("valid multirange Value = %q", s)
	}
}

// 6. RawJSON: invalid documents are rejected by Value and Scan; the zero
// (nil) RawMessage keeps its JSON-null meaning.
func TestRawJSONValidation(t *testing.T) {
	for _, bad := range []string{`{`, `{"a":}`, `not json`, `{"a":1} trailing`} {
		if _, err := (RawJSON{V: json.RawMessage(bad)}).Value(); err == nil {
			t.Errorf("Value(%q) accepted", bad)
		}
		var r RawJSON
		if err := r.Scan(bad); err == nil {
			t.Errorf("Scan(string %q) accepted", bad)
		}
		if err := r.Scan([]byte(bad)); err == nil {
			t.Errorf("Scan([]byte %q) accepted", bad)
		}
	}
	// Empty wire data is not a JSON document either.
	var r RawJSON
	if err := r.Scan(""); err == nil {
		t.Error("Scan(empty string) accepted")
	}
	if err := r.Scan([]byte{}); err == nil {
		t.Error("Scan(empty []byte) accepted")
	}
	// Nil / zero keeps JSON-null semantics in Value and zero in Scan (SQL NULL).
	if v, err := (RawJSON{}).Value(); err != nil || v != "null" {
		t.Fatalf("zero RawJSON Value = %v %v, want \"null\"", v, err)
	}
	if v, err := (RawJSON{V: json.RawMessage{}}).Value(); err != nil || v != "null" {
		t.Fatalf("empty RawJSON Value = %v %v, want \"null\" (zero-value semantics)", v, err)
	}
	r = RawJSON{V: json.RawMessage(`{"a":1}`)}
	if err := r.Scan(nil); err != nil || r.V != nil {
		t.Fatalf("Scan(nil) = %+v %v, want zero", r, err)
	}
	// Error quoting is truncated for long documents: a multi-megabyte
	// invalid input must not produce a multi-megabyte error. (json.Valid
	// still scans the whole document.)
	longBad := strings.Repeat("x", 1<<20)
	if _, err := (RawJSON{V: json.RawMessage(longBad)}).Value(); err == nil || len(err.Error()) > 200 || !strings.Contains(err.Error(), "truncated") || !strings.Contains(err.Error(), "1048576") {
		t.Errorf("Value(long invalid) error not truncated: %v", err)
	}
	var rl RawJSON
	if err := rl.Scan(longBad); err == nil || len(err.Error()) > 200 || !strings.Contains(err.Error(), "truncated") {
		t.Errorf("Scan(long invalid) error not truncated: %v", err)
	}
	if err := rl.Scan([]byte(longBad)); err == nil || len(err.Error()) > 200 {
		t.Errorf("Scan([]byte long invalid) error not truncated: %v", err)
	}
	// Valid documents pass through unchanged, spacing included.
	var ok RawJSON
	if err := ok.Scan(`{ "a" : 1 }`); err != nil || string(ok.V) != `{ "a" : 1 }` {
		t.Fatalf("Scan valid = %q %v", ok.V, err)
	}
	if v, err := ok.Value(); err != nil || v != `{ "a" : 1 }` {
		t.Fatalf("Value valid = %v %v", v, err)
	}
	// Non-raw JSONB[T] still validates through encoding/json.
	var typed JSONB[map[string]int]
	if err := typed.Scan(`{bad`); err == nil {
		t.Error("JSONB[map] Scan(invalid) accepted")
	}
}

// 7. Interval rounding is ties-to-even (PostgreSQL's rint), and fractional
// years round x12 to whole months with no spillover.
func TestIntervalTiesToEvenAndFractionalYears(t *testing.T) {
	// The PostgreSQL-style clock path rounds fractional seconds with rint
	// (ties-to-even), on the fraction alone.
	for in, want := range map[string]int64{ // microseconds past the hour / total
		"01:00:00.0000005":  3600_000_000,
		"01:00:00.0000015":  3600_000_000 + 2,
		"01:00:00.0000025":  3600_000_000 + 2,
		"00:00:01.0000015":  1_000_002,
		"-00:00:00.0000005": 0,
		"-00:00:00.0000015": -2,
	} {
		got, err := ParseInterval(in)
		if err != nil || got.Micros != want {
			t.Errorf("ParseInterval(%q) = %+v %v, want %d micros", in, got, err, want)
		}
	}
	// The ISO 8601 path differs (verified against PostgreSQL): it splits
	// integer/fraction, truncates the scaled fraction toward zero and only
	// rounds up past 0.5, so an exact half microsecond stays down:
	// 1.5->1, 3.5->3, 5.5->5, 7.5->7, 9.5->9 (even halves agree with rint).
	for in, want := range map[string]int64{
		"PT0.0000005S":  0,
		"PT0.0000015S":  1,
		"PT0.0000025S":  2,
		"PT0.0000035S":  3,
		"PT0.0000045S":  4,
		"PT0.0000055S":  5,
		"PT0.0000075S":  7,
		"PT0.0000095S":  9,
		"PT1.0000015S":  1_000_001,
		"PT2.0000015S":  2_000_002,
		"PT-0.0000015S": -1,
		"PT-0.0000025S": -2,
	} {
		got, err := ParseInterval(in)
		if err != nil || got.Micros != want {
			t.Errorf("ParseInterval(%q) = %+v %v, want %d micros", in, got, err, want)
		}
	}
	for in, want := range map[string]Interval{
		"P0.05Y":                {Months: 1},  // 0.6 months rounds up
		"P0.04Y":                {},           // 0.48 rounds down
		"P0.55Y":                {Months: 7},  // 6.6 -> 7, no day spillover
		"P0.533333333333333Y":   {Months: 6},  // 6.4 -> 6, no spillover
		"P1.05Y":                {Months: 13}, // 12.6 -> 13
		"P-0.05Y":               {Months: -1},
		"P0.5416666666666666Y":  {Months: 6}, // exactly 6.5 -> even 6
		"P0.4583333333333333Y":  {Months: 6}, // exactly 5.5 -> even 6
		"P-0.5416666666666666Y": {Months: -6},
		// Fractional months keep spilling into days, as before.
		"P0.05M": {Days: 1, Micros: 12 * 3600_000_000},
		"P1.5M":  {Months: 1, Days: 15},
		"P0.5M":  {Days: 15},
		// Fractional days (and week/month spillover through the same path)
		// use AdjustFractDays' trunc-then-round-past-0.5 rule, not rint:
		// the crafted tie below is exactly 1.5µs, so PG gives 1µs where
		// ties-to-even would give 2µs. Exact fractions are unchanged.
		"P0.000000000017361111111111111111D":  {Micros: 1},
		"P-0.000000000017361111111111111111D": {Micros: -1},
		"P1.5D":                               {Days: 1, Micros: 12 * 3600_000_000},
		"P0.5D":                               {Micros: 12 * 3600_000_000},
		"P-0.5D":                              {Micros: -12 * 3600_000_000},
		"P1.5W":                               {Days: 10, Micros: 12 * 3600_000_000},
	} {
		got, err := ParseInterval(in)
		if err != nil || got != want {
			t.Errorf("ParseInterval(%q) = %+v %v, want %+v", in, got, err, want)
		}
	}
}

// 8. AddMonths saturates by sign for extreme shifts instead of overflowing
// inside time.AddDate.
func TestDateAddMonthsSaturation(t *testing.T) {
	d := DateOf(2024, time.January, 15)
	if got := d.AddMonths(math.MaxInt); got != DateInfinity {
		t.Fatalf("AddMonths(MaxInt) = %v, want infinity", got)
	}
	if got := d.AddMonths(math.MinInt); got != DateNegInfinity {
		t.Fatalf("AddMonths(MinInt) = %v, want -infinity", got)
	}
	if got := d.AddMonths(200_000_001); got != DateInfinity {
		t.Fatalf("AddMonths(200M+1) = %v", got)
	}
	if got := d.AddMonths(-200_000_001); got != DateNegInfinity {
		t.Fatalf("AddMonths(-200M-1) = %v", got)
	}
	if DateInfinity.AddMonths(math.MinInt) != DateInfinity || DateNegInfinity.AddMonths(math.MaxInt) != DateNegInfinity {
		t.Fatal("infinite dates must stay infinite")
	}
	if got := d.AddMonths(14); got.String() != "2025-03-15" {
		t.Fatalf("ordinary AddMonths = %v", got)
	}
}

// 9. TimeOfDay.Scan(int64) rejects out-of-domain values; the constructor
// saturates (and the parser still rejects, rather than saturating).
func TestTimeOfDayScanInt64AndConstructor(t *testing.T) {
	var tod TimeOfDay
	for _, ok := range []int64{0, 1, 7 * 3600_000_000, microsPerDay} {
		if err := tod.Scan(ok); err != nil || int64(tod) != ok {
			t.Fatalf("Scan(%d) = %v %v", ok, tod, err)
		}
	}
	tod = TimeOfDayOf(1, 2, 3, 0)
	for _, bad := range []int64{-1, -3600_000_000, microsPerDay + 1, math.MaxInt64, math.MinInt64} {
		if err := tod.Scan(bad); err == nil {
			t.Errorf("Scan(%d) accepted", bad)
		}
		if tod != TimeOfDayOf(1, 2, 3, 0) {
			t.Errorf("Scan(%d) mutated receiver to %v", bad, tod)
		}
	}
	if got := TimeOfDayOf(25, 0, 0, 0); got != TimeOfDay(microsPerDay) {
		t.Errorf("TimeOfDayOf(25h) = %v, want saturated 24:00:00", got)
	}
	if got := TimeOfDayOf(-1, 0, 0, 0); got != 0 {
		t.Errorf("TimeOfDayOf(-1h) = %v, want saturated 00:00:00", got)
	}
	if got := TimeOfDayOf(math.MaxInt, 0, 0, 0); got != TimeOfDay(microsPerDay) {
		t.Errorf("TimeOfDayOf(MaxInt h) = %v, want saturated max", got)
	}
	if got := TimeOfDayOf(math.MinInt, 0, 0, 0); got != 0 {
		t.Errorf("TimeOfDayOf(MinInt h) = %v, want saturated 0", got)
	}
	// Mixed-sign extremes cancel exactly before saturating: per-term
	// clamping would return 00:00:00 for the first of these (true total
	// ~6e16 microseconds, past the end of the day).
	if got := TimeOfDayOf(3000000000, -179000000000, 0, 0); got != TimeOfDay(microsPerDay) {
		t.Errorf("TimeOfDayOf(3e9, -179e9, 0, 0) = %v, want saturated 24:00:00", got)
	}
	if got := TimeOfDayOf(-3000000000, 179000000000, 0, 0); got != 0 {
		t.Errorf("TimeOfDayOf(-3e9, 179e9, 0, 0) = %v, want saturated 00:00:00", got)
	}
	// Exact cancellation to an ordinary time of day.
	if got := TimeOfDayOf(1_000_000_000, -59_999_999_940, 0, 0); got != TimeOfDayOf(1, 0, 0, 0) {
		t.Errorf("TimeOfDayOf exact cancellation = %v, want 01:00:00", got)
	}
	// Fast path (all components within ±1e7): exact and allocation-free, and
	// the boundary values saturate exactly as the big.Int path does. The
	// mixed-sign extremes above exceed 1e7 and exercise the big.Int path.
	if a := testing.AllocsPerRun(1000, func() { _ = TimeOfDayOf(12, 34, 56, 789012) }); a != 0 {
		t.Errorf("TimeOfDayOf ordinary input allocates %v times per run, want 0 (fast path)", a)
	}
	if got := TimeOfDayOf(9_999_999, 0, 0, 0); got != TimeOfDay(microsPerDay) {
		t.Errorf("TimeOfDayOf(9999999h) = %v, want saturated 24:00:00", got)
	}
	if got := TimeOfDayOf(-9_999_999, 0, 0, 0); got != 0 {
		t.Errorf("TimeOfDayOf(-9999999h) = %v, want saturated 00:00:00", got)
	}
	for _, bad := range []string{"25:00:00", "99:00:00", "24:00:01", "24:01:00", "24:00:00.000001", "23:59:60.000001", "23:59:60.5", "23:59:60.1", "23:59:61"} {
		if _, err := ParseTimeOfDay(bad); err == nil {
			t.Errorf("ParseTimeOfDay(%q) accepted (saturation must not mask it)", bad)
		}
	}
	if v, err := ParseTimeOfDay("24:00:00"); err != nil || v != TimeOfDay(microsPerDay) {
		t.Errorf("ParseTimeOfDay(24:00:00) = %v %v", v, err)
	}
	// A leap second is accepted whenever the total stays within the day:
	// PostgreSQL normalises 12:00:60.5 to 12:01:00.5 (it rejects only totals
	// past 24:00:00, tested above), and 23:59:60 with a zero fraction is
	// exactly 24:00:00.
	for in, want := range map[string]TimeOfDay{
		"23:59:60":        TimeOfDay(microsPerDay),
		"23:59:60.000000": TimeOfDay(microsPerDay),
		"12:00:60.5":      TimeOfDayOf(12, 1, 0, 500_000),
		"12:00:60":        TimeOfDayOf(12, 1, 0, 0),
		"00:00:60.000001": TimeOfDayOf(0, 1, 0, 1),
		"00:00:60.000000": TimeOfDayOf(0, 1, 0, 0),
		"01:02:60.123456": TimeOfDayOf(1, 3, 0, 123_456),
		"12:00:60.000001": TimeOfDayOf(12, 1, 0, 1),
		"23:58:60.999999": TimeOfDayOf(23, 59, 0, 999_999),
	} {
		if v, err := ParseTimeOfDay(in); err != nil || v != want {
			t.Errorf("ParseTimeOfDay(%q) = %v %v, want %v", in, v, err, want)
		}
	}
	if v, err := ParseTimeOfDay("12:00:60.5"); err != nil || v.String() != "12:01:00.5" {
		t.Errorf("ParseTimeOfDay(12:00:60.5) = %v %v, want 12:01:00.5", v, err)
	}
	if v, err := ParseTimeOfDay("00:00:60.000001"); err != nil || v.String() != "00:01:00.000001" {
		t.Errorf("ParseTimeOfDay(00:00:60.000001) = %v %v, want 00:01:00.000001", v, err)
	}
}

// 10. ID domain 0 <= n < 2^48 is enforced by Value and Scan (ints and integer
// strings); QLXArg stays unchecked by design.
func TestIDDomainEnforced(t *testing.T) {
	const maxID = int64(1) << 48
	for _, n := range []int64{-1, -100, maxID, maxID + 1, math.MaxInt64, math.MinInt64} {
		if _, err := IDOf[spaceA](n).Value(); !errors.Is(err, ErrIDRange) {
			t.Errorf("IDOf(%d).Value error = %v, want ErrIDRange", n, err)
		}
		id := IDOf[spaceA](7)
		if err := id.Scan(n); !errors.Is(err, ErrIDRange) {
			t.Errorf("Scan(int64 %d) error = %v, want ErrIDRange", n, err)
		}
		if id.Int64() != 7 {
			t.Errorf("Scan(int64 %d) mutated receiver to %d", n, id.Int64())
		}
	}
	for _, n := range []int64{0, 1, maxID - 1} {
		if v, err := IDOf[spaceA](n).Value(); err != nil || v != n {
			t.Errorf("IDOf(%d).Value = %v %v", n, v, err)
		}
	}
	var id ID[spaceA]
	if err := id.Scan(int32(-1)); !errors.Is(err, ErrIDRange) {
		t.Errorf("Scan(int32 -1) = %v, want ErrIDRange", err)
	}
	if err := id.Scan(int(42)); err != nil || id.Int64() != 42 {
		t.Errorf("Scan(int 42) = %v %v", id, err)
	}
	// "999999999999999999" fits int64 but exceeds the domain;
	// "99999999999999999999" overflows int64 entirely and must still be
	// ErrIDRange, not a wrapped strconv range error.
	for _, s := range []string{"-1", "281474976710656", "999999999999999999", "99999999999999999999", "-99999999999999999999", "9223372036854775807", "9223372036854775808"} {
		if err := id.Scan(s); !errors.Is(err, ErrIDRange) {
			t.Errorf("Scan(%q) = %v, want ErrIDRange", s, err)
		}
		if err := id.Scan([]byte(s)); !errors.Is(err, ErrIDRange) {
			t.Errorf("Scan([]byte %q) = %v, want ErrIDRange", s, err)
		}
	}
	// A long malformed numeric string must not produce an unbounded %q error:
	// the preview is truncated (first 80 bytes plus total length) while still
	// wrapping ErrIDRange, for both string and []byte sources.
	longNumeric := strings.Repeat("9", 10000)
	for name, src := range map[string]any{"string": longNumeric, "[]byte": []byte(longNumeric)} {
		id = IDOf[spaceA](7)
		err := id.Scan(src)
		if !errors.Is(err, ErrIDRange) {
			t.Errorf("Scan(long numeric %s) = %v, want ErrIDRange", name, err)
		}
		if err != nil && (len(err.Error()) > 200 || !strings.Contains(err.Error(), "truncated") || !strings.Contains(err.Error(), "10000")) {
			t.Errorf("Scan(long numeric %s) error not truncated/bounded: %q...", name, err.Error()[:min(60, len(err.Error()))])
		}
		if id.Int64() != 7 {
			t.Errorf("Scan(long numeric %s) mutated receiver to %d", name, id.Int64())
		}
	}
	// The syntax-error branch truncates too (its wrapped strconv error is
	// bounded as well, so the total stays well under 500 bytes for a
	// 10000-byte input).
	id = IDOf[spaceA](7)
	if err := id.Scan(strings.Repeat("x", 10000)); err == nil || len(err.Error()) > 500 || !strings.Contains(err.Error(), "truncated") {
		t.Errorf("Scan(long non-numeric) error not truncated/bounded (len %d): %v", len(err.Error()), err)
	}
	if err := id.Scan("42"); err != nil || id.Int64() != 42 {
		t.Errorf("Scan(\"42\") = %v %v", id, err)
	}
	if err := id.Scan([]byte("43")); err != nil || id.Int64() != 43 {
		t.Errorf("Scan([]byte \"43\") = %v %v", id, err)
	}
	// QLXArg has no error channel: unchecked, and must not panic.
	if got := IDOf[spaceA](-5).QLXArg(); got != int64(-5) {
		t.Errorf("QLXArg out-of-domain = %v, want raw -5", got)
	}
	// Null[ID].Value propagates the range error.
	if _, err := Some(IDOf[spaceA](maxID)).Value(); !errors.Is(err, ErrIDRange) {
		t.Errorf("Null[ID].Value out-of-domain = %v, want ErrIDRange", err)
	}
}

// 11. LocalTime.Value keeps nanoseconds (9 digits) so it agrees with String.
func TestLocalTimeValueNanoseconds(t *testing.T) {
	lt := LocalTime(time.Date(2024, time.February, 29, 1, 2, 3, 123456789, time.UTC))
	v, err := lt.Value()
	if err != nil || v != "2024-02-29 01:02:03.123456789" {
		t.Fatalf("Value = %v %v", v, err)
	}
	var back LocalTime
	if err := back.Scan(v.(string)); err != nil || back != lt {
		t.Fatalf("Value round trip: %v %v (was %v)", back, err, lt)
	}
	// Microsecond-exact values still trim to 6 digits via the .999 form;
	// no existing test asserted the old truncation itself (see
	// localtime_inf_test.go, whose input is microsecond-exact).
	lt6 := LocalTime(time.Date(2024, time.February, 29, 23, 59, 59, 999999000, time.UTC))
	if v, _ := lt6.Value(); v != "2024-02-29 23:59:59.999999" {
		t.Fatalf("micro Value = %v", v)
	}
}

// TimeOfDay.Value and TimeTZ.Value enforce the parsers' domain: a value
// built by raw conversion outside it is rejected instead of being sent as
// garbage text. TimeOfDay.String clamps its display to the domain, and
// TimeTZ.String negates the offset in int64 (math.MinInt32 must not wrap).
func TestTimeOfDayAndTimeTZValueDomain(t *testing.T) {
	for _, bad := range []TimeOfDay{-1, -3600_000_000, microsPerDay + 1, math.MaxInt64, math.MinInt64} {
		if v, err := bad.Value(); err == nil {
			t.Errorf("TimeOfDay(%d).Value() = %v, want an error", int64(bad), v)
		}
	}
	for _, ok := range []TimeOfDay{0, 1, microsPerDay} {
		if v, err := ok.Value(); err != nil || v != ok.String() {
			t.Errorf("TimeOfDay(%d).Value() = %v %v", int64(ok), v, err)
		}
	}
	if got := TimeOfDay(-3600_000_000).String(); got != "00:00:00" {
		t.Errorf("negative String = %q, want clamped 00:00:00", got)
	}
	if got := TimeOfDay(microsPerDay + 999).String(); got != "24:00:00" {
		t.Errorf("over-domain String = %q, want clamped 24:00:00", got)
	}
	if got := TimeOfDay(math.MaxInt64).String(); got != "24:00:00" {
		t.Errorf("huge String = %q, want clamped 24:00:00", got)
	}
	if got := TimeOfDay(math.MinInt64).String(); got != "00:00:00" {
		t.Errorf("huge negative String = %q, want clamped 00:00:00", got)
	}

	tz := TimeTZ{Time: TimeOfDayOf(12, 0, 0, 0), Offset: math.MinInt32}
	if got, want := tz.String(), "12:00:00-596523:14:08"; got != want {
		t.Errorf("TimeTZ MinInt32 offset String = %q, want %q (int64 negation)", got, want)
	}
	for name, bad := range map[string]TimeTZ{
		"offset overflow":  tz,
		"offset too large": {Time: TimeOfDayOf(12, 0, 0, 0), Offset: 57600},
		"offset too small": {Time: TimeOfDayOf(12, 0, 0, 0), Offset: -57600},
		"clock negative":   {Time: TimeOfDay(-1), Offset: 3600},
		"clock past 24:00": {Time: TimeOfDay(microsPerDay + 1), Offset: 3600},
	} {
		if v, err := bad.Value(); err == nil {
			t.Errorf("%s: TimeTZ.Value() = %v, want an error", name, v)
		}
	}
	good, err := ParseTimeTZ("12:00:00+15:59:59")
	if err != nil {
		t.Fatal(err)
	}
	if v, err := good.Value(); err != nil || v != "12:00:00+15:59:59" {
		t.Errorf("valid TimeTZ Value = %v %v", v, err)
	}
	// Null[TimeOfDay] propagates the domain error like Null[ID] does.
	if _, err := Some(TimeOfDay(-1)).Value(); err == nil {
		t.Error("Null[TimeOfDay(-1)].Value accepted")
	}
}

// QLXArg has no error channel, so an out-of-domain value (only by raw
// conversion) must go out unclamped — text PostgreSQL refuses — rather
// than as the clamped valid time String() displays.
func TestTimeOfDayQLXArgOutOfDomain(t *testing.T) {
	if got := TimeOfDay(-1).QLXArg(); got == "00:00:00" {
		t.Errorf("TimeOfDay(-1).QLXArg = %v, want unclamped invalid text", got)
	}
	if got := TimeOfDay(2 * 86400_000000).QLXArg(); got == "24:00:00" {
		t.Errorf("oversized TimeOfDay.QLXArg = %v, want unclamped invalid text", got)
	}
	wantTZ := TimeTZ{Time: 0, Offset: 3600}.String()
	if got := (TimeTZ{Time: TimeOfDay(-1), Offset: 3600}).QLXArg(); got == wantTZ {
		t.Errorf("TimeTZ negative clock QLXArg = %v, want unclamped invalid text", got)
	}
	// In-domain values are unchanged.
	if got := TimeOfDay(3600_000000).QLXArg(); got != "01:00:00" {
		t.Errorf("in-domain QLXArg = %v, want 01:00:00", got)
	}
}

// 12. Infinite dates have no instant in any location.
func TestDateInInfinite(t *testing.T) {
	loc := time.FixedZone("x", -5*3600)
	if got := DateInfinity.In(loc); !got.IsZero() {
		t.Errorf("DateInfinity.In = %v, want zero time", got)
	}
	if got := DateNegInfinity.In(loc); !got.IsZero() {
		t.Errorf("DateNegInfinity.In = %v, want zero time", got)
	}
	if DateInfinity.Time().IsZero() != true || DateNegInfinity.Time().IsZero() != true {
		t.Error("Time() of infinities must stay zero (unchanged)")
	}
	d := DateOf(2024, time.March, 10)
	got := d.In(loc)
	if got.Day() != 10 || got.Hour() != 0 || got.Location() != loc {
		t.Fatalf("finite In = %v", got)
	}
}

// 13. Date.In follows PostgreSQL for midnights that a DST transition skips or
// repeats, exactly as TimeOfDay.On does: Go's time.Date returns the previous
// day 23:00 for a skipped midnight and the first occurrence for an ambiguous
// one, where PostgreSQL shifts forward past the gap and takes the second
// (standard-time) occurrence.
func TestDateInPGDSTSemantics(t *testing.T) {
	cases := []struct {
		locName string
		day     Date
		want    time.Time // the PostgreSQL result, as an instant
		why     string
	}{
		// Havana springs forward at midnight on 2024-03-10 (00:00 -> 01:00):
		// time.Date gives 2024-03-09 23:00 -05:00, PostgreSQL 01:00 -04:00.
		{"America/Havana", DateOf(2024, time.March, 10), time.Date(2024, time.March, 10, 5, 0, 0, 0, time.UTC), "skipped midnight"},
		// Havana falls back at 01:00 on 2024-11-03 (01:00 -> 00:00): midnight
		// occurs twice, and PostgreSQL takes the second, -05:00 occurrence
		// (time.Date gives the first, -04:00).
		{"America/Havana", DateOf(2024, time.November, 3), time.Date(2024, time.November, 3, 5, 0, 0, 0, time.UTC), "ambiguous midnight"},
		// Santiago springs forward at midnight on 2023-09-03: 01:00 -03:00.
		{"America/Santiago", DateOf(2023, time.September, 3), time.Date(2023, time.September, 3, 4, 0, 0, 0, time.UTC), "skipped midnight"},
		// Apia skipped 2011-12-30 entirely (-10:00 -> +14:00). PostgreSQL
		// applies the pre-gap offset, so midnight of the skipped day is
		// 2011-12-31 00:00 +14:00 (time.Date lands on 2011-12-29 00:00 -10).
		// Midday on the skipped day resolves the same way (see
		// TestTimeOfDayOnLargeTransitions).
		{"Pacific/Apia", DateOf(2011, time.December, 30), time.Date(2011, time.December, 30, 10, 0, 0, 0, time.UTC), "skipped day"},
		// An ordinary midnight is unchanged.
		{"America/New_York", DateOf(2024, time.March, 10), time.Date(2024, time.March, 10, 5, 0, 0, 0, time.UTC), "ordinary"},
	}
	for _, c := range cases {
		loc, err := time.LoadLocation(c.locName)
		if err != nil {
			t.Fatal(err)
		}
		got := c.day.In(loc)
		if !got.Equal(c.want) {
			t.Errorf("%s In(%v) [%s] = %v (%s), want instant %v (%s)", c.locName, c.day, c.why,
				got, got.Format("2006-01-02 15:04:05 -0700 MST"), c.want, c.want.In(loc).Format("2006-01-02 15:04:05 -0700 MST"))
		}
		if got.Location() != loc {
			t.Errorf("%s In(%v) location = %v, want %v", c.locName, c.day, got.Location(), loc)
		}
	}
}

// 14. AddMonths clamps the day to the target month's last day, as PostgreSQL
// does, instead of letting time.AddDate normalise it into the next month.
func TestDateAddMonthsClamps(t *testing.T) {
	cases := []struct {
		from Date
		n    int
		want Date
	}{
		{DateOf(2024, time.January, 31), 1, DateOf(2024, time.February, 29)},   // leap year
		{DateOf(2023, time.January, 31), 1, DateOf(2023, time.February, 28)},   // common year
		{DateOf(2005, time.June, 30), 8, DateOf(2006, time.February, 28)},      // the reported case
		{DateOf(2024, time.March, 31), -1, DateOf(2024, time.February, 29)},    // backwards into a leap February
		{DateOf(2024, time.February, 29), 12, DateOf(2025, time.February, 28)}, // leap day into a common year
		{DateOf(2024, time.January, 30), 1, DateOf(2024, time.February, 29)},   // overflow by one day
		{DateOf(2024, time.January, 15), 1, DateOf(2024, time.February, 15)},   // no clamp when the day exists
		{DateOf(2024, time.March, 31), 2, DateOf(2024, time.May, 31)},          // no clamp when the target has the day
		{DateOf(2024, time.December, 31), 2, DateOf(2025, time.February, 28)},  // across a year boundary
		{DateOf(2024, time.January, 31), 0, DateOf(2024, time.January, 31)},    // zero shift
	}
	for _, c := range cases {
		if got := c.from.AddMonths(c.n); got != c.want {
			t.Errorf("%v.AddMonths(%d) = %v, want %v", c.from, c.n, got, c.want)
		}
	}
}

// 15. TimeOfDay/TimeTZ MarshalText (hence JSON) rejects an out-of-domain
// value built by raw conversion instead of emitting the clamped display;
// a range or multirange carrying such a bound fails Value and MarshalJSON
// locally through the bound's driver.Valuer.
func TestTimeOfDayMarshalTextDomain(t *testing.T) {
	for _, bad := range []TimeOfDay{-1, -3600_000_000, microsPerDay + 1, math.MaxInt64} {
		if _, err := bad.MarshalText(); err == nil {
			t.Errorf("TimeOfDay(%d).MarshalText accepted", int64(bad))
		}
		if _, err := json.Marshal(bad); err == nil {
			t.Errorf("json.Marshal(TimeOfDay(%d)) accepted", int64(bad))
		}
		if _, err := json.Marshal(struct{ T TimeOfDay }{bad}); err == nil {
			t.Errorf("json.Marshal(struct with TimeOfDay(%d)) accepted", int64(bad))
		}
	}
	for _, tc := range []struct {
		name string
		v    TimeTZ
	}{
		{"clock negative", TimeTZ{Time: TimeOfDay(-1), Offset: 3600}},
		{"clock past 24:00", TimeTZ{Time: TimeOfDay(microsPerDay + 1), Offset: 3600}},
		{"offset too large", TimeTZ{Time: TimeOfDayOf(12, 0, 0, 0), Offset: 57600}},
		{"offset MinInt32", TimeTZ{Time: TimeOfDayOf(12, 0, 0, 0), Offset: math.MinInt32}},
	} {
		if _, err := tc.v.MarshalText(); err == nil {
			t.Errorf("%s: MarshalText accepted", tc.name)
		}
		if _, err := json.Marshal(tc.v); err == nil {
			t.Errorf("%s: json.Marshal accepted", tc.name)
		}
	}
	// In-domain values still marshal as before.
	if b, err := json.Marshal(TimeOfDayOf(1, 2, 3, 400000)); err != nil || string(b) != `"01:02:03.4"` {
		t.Errorf("valid TimeOfDay JSON = %s %v", b, err)
	}
	if b, err := json.Marshal(TimeTZ{Time: TimeOfDayOf(12, 0, 0, 0), Offset: -18000}); err != nil || string(b) != `"12:00:00-05:00"` {
		t.Errorf("valid TimeTZ JSON = %s %v", b, err)
	}
	// Range bounds are validated through their Valuer, locally.
	badLo := TimeOfDay(-3600_000_000)
	r := Range[TimeOfDay]{Lower: &badLo, LowerInc: true}
	if v, err := r.Value(); err == nil {
		t.Errorf("Range[TimeOfDay] with out-of-domain lower bound Value = %v, want error", v)
	}
	if _, err := json.Marshal(r); err == nil {
		t.Error("Range[TimeOfDay] with out-of-domain lower bound marshaled")
	}
	goodLo := TimeOfDayOf(1, 0, 0, 0)
	if v, err := (Range[TimeOfDay]{Lower: &goodLo, LowerInc: true}).Value(); err != nil {
		t.Errorf("valid Range[TimeOfDay] Value = %v %v", v, err)
	}
	m := Multirange[TimeOfDay]{{Lower: &badLo, LowerInc: true}}
	if v, err := m.Value(); err == nil {
		t.Errorf("Multirange[TimeOfDay] with bad bound Value = %v, want error", v)
	}
	if _, err := json.Marshal(m); err == nil {
		t.Error("Multirange[TimeOfDay] with bad bound marshaled")
	}
	badTZ := TimeTZ{Time: TimeOfDayOf(12, 0, 0, 0), Offset: 57600}
	rtz := Range[TimeTZ]{Upper: &badTZ, UpperInc: true}
	if _, err := rtz.Value(); err == nil {
		t.Error("Range[TimeTZ] with out-of-range offset bound Value accepted")
	}
	if _, err := json.Marshal(rtz); err == nil {
		t.Error("Range[TimeTZ] with out-of-range offset bound marshaled")
	}
	// The wrapped error still unwraps to the bound's own error (ID).
	setTestKey(t)
	badID := IDOf[spaceA](int64(1) << 48)
	rid := Range[ID[spaceA]]{Lower: &badID, LowerInc: true}
	if _, err := rid.Value(); !errors.Is(err, ErrIDRange) {
		t.Errorf("Range[ID] out-of-domain bound Value error = %v, want ErrIDRange", err)
	}
}

// 16. Candidate-offset selection for transitions longer than 3 hours:
// a repeated dateline day is ambiguous (last occurrence wins) and a
// skipped dateline day is a gap (pre-transition offset), at midnight and
// midday alike. The ≤3h DST cases stay in the tests above.
func TestTimeOfDayOnLargeTransitions(t *testing.T) {
	// Ambiguous: a whole day repeated. Apia 1892-07-04 (+12:33:04 →
	// -11:26:56). Midnight = second occurrence, 1892-07-04 11:26:56 UTC.
	apia, err := time.LoadLocation("Pacific/Apia")
	if err != nil {
		t.Fatal(err)
	}
	got := DateOf(1892, time.July, 4).In(apia)
	want := time.Date(1892, time.July, 4, 11, 26, 56, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("Apia 1892-07-04 In = %v (%s), want second occurrence %v (%s)", got, got.Format("2006-01-02 15:04:05 -0700 MST"), want, want.In(apia).Format("2006-01-02 15:04:05 -0700 MST"))
	}
	if _, off := got.Zone(); off != -41216 {
		t.Errorf("Apia 1892-07-04 In offset = %d, want -41216 (second occurrence)", off)
	}
	// Midday the same day also occurs twice; the second wins.
	got = TimeOfDayOf(12, 0, 0, 0).On(DateOf(1892, time.July, 4), apia)
	want = time.Date(1892, time.July, 4, 23, 26, 56, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("Apia 1892-07-04 12:00 On = %v (%s), want %v", got, got.Format("2006-01-02 15:04:05 -0700 MST"), want)
	}
	// Juneau 1867: another repeated day (+15:02:19 → -08:57:41 on
	// 1867-10-19, repeating wall times from Oct 18 16:02 to Oct 19 15:02).
	// Oct 19 noon occurs twice; the second occurrence wins.
	juneau, err := time.LoadLocation("America/Juneau")
	if err != nil {
		t.Fatal(err)
	}
	got = TimeOfDayOf(12, 0, 0, 0).On(DateOf(1867, time.October, 19), juneau)
	want = time.Date(1867, time.October, 19, 20, 57, 41, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("Juneau 1867-10-19 12:00 On = %v (%s), want %v", got, got.Format("2006-01-02 15:04:05 -0700 MST"), want)
	}
	// Gap: a whole day skipped. Apia 2011-12-30 midday (-10:00 → +14:00)
	// uses the pre-transition offset: 2011-12-30 22:00 UTC, shown as
	// 2011-12-31 12:00 +14:00. (Midnight already resolved this way.)
	got = TimeOfDayOf(12, 0, 0, 0).On(DateOf(2011, time.December, 30), apia)
	want = time.Date(2011, time.December, 30, 22, 0, 0, 0, time.UTC)
	if !got.Equal(want) || got.Day() != 31 || got.Hour() != 12 {
		t.Errorf("Apia 2011-12-30 12:00 On = %v (%s), want %v (2011-12-31 12:00 +14:00)", got, got.Format("2006-01-02 15:04:05 -0700 MST"), want)
	}
	// Kiritimati 1994-12-31 skipped (-10:00 → +14:00), midday.
	kiritimati, err := time.LoadLocation("Pacific/Kiritimati")
	if err != nil {
		t.Fatal(err)
	}
	got = TimeOfDayOf(12, 0, 0, 0).On(DateOf(1994, time.December, 31), kiritimati)
	want = time.Date(1994, time.December, 31, 22, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("Kiritimati 1994-12-31 12:00 On = %v (%s), want %v", got, got.Format("2006-01-02 15:04:05 -0700 MST"), want)
	}
	// Kwajalein 1993-08-21 skipped (-12:00 → +12:00), midnight.
	kwajalein, err := time.LoadLocation("Pacific/Kwajalein")
	if err != nil {
		t.Fatal(err)
	}
	got = DateOf(1993, time.August, 21).In(kwajalein)
	want = time.Date(1993, time.August, 21, 12, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("Kwajalein 1993-08-21 In = %v (%s), want %v", got, got.Format("2006-01-02 15:04:05 -0700 MST"), want)
	}
	// Manila 1844-12-31 skipped (-15:56:08 → +08:03:08), midday:
	// naive − (−57368s) = 1845-01-01 03:56:08 UTC.
	manila, err := time.LoadLocation("Asia/Manila")
	if err != nil {
		t.Fatal(err)
	}
	got = TimeOfDayOf(12, 0, 0, 0).On(DateOf(1844, time.December, 31), manila)
	want = time.Date(1845, time.January, 1, 3, 56, 8, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("Manila 1844-12-31 12:00 On = %v (%s), want %v", got, got.Format("2006-01-02 15:04:05 -0700 MST"), want)
	}
}

// 17. Fractions longer than 6 digits round to microseconds ties-to-even.
func TestParseTimeOfDayLongFractionRounding(t *testing.T) {
	for in, want := range map[string]TimeOfDay{
		"12:00:00.1234564":   TimeOfDayOf(12, 0, 0, 123456), // below half: down
		"12:00:00.1234567":   TimeOfDayOf(12, 0, 0, 123457), // above half: up
		"12:00:00.1234565":   TimeOfDayOf(12, 0, 0, 123456), // exact tie, even stays
		"12:00:00.1234575":   TimeOfDayOf(12, 0, 0, 123458), // exact tie, odd rounds up to even
		"12:00:00.0000005":   TimeOfDayOf(12, 0, 0, 0),      // tie to even zero
		"12:00:00.0000015":   TimeOfDayOf(12, 0, 0, 2),      // tie, 1 is odd
		"12:00:00.00000150":  TimeOfDayOf(12, 0, 0, 2),      // trailing zeros keep the tie
		"12:00:00.00000151":  TimeOfDayOf(12, 0, 0, 2),      // just above half
		"12:00:00.9999995":   TimeOfDayOf(12, 0, 1, 0),      // carry into the next second
		"23:59:59.9999995":   TimeOfDay(microsPerDay),       // carry to exactly 24:00:00
		"23:59:60.0000005":   TimeOfDay(microsPerDay),       // leap second, tie stays at 24:00:00
		"01:02:03.123456789": TimeOfDayOf(1, 2, 3, 123457),  // nanosecond-grade input
	} {
		got, err := ParseTimeOfDay(in)
		if err != nil || got != want {
			t.Errorf("ParseTimeOfDay(%q) = %v %v, want %v", in, got, err, want)
		}
	}
	// Rounded totals past 24:00:00 are still rejected.
	for _, in := range []string{"24:00:00.0000006", "24:00:00.0000015"} {
		if _, err := ParseTimeOfDay(in); err == nil {
			t.Errorf("ParseTimeOfDay(%q) accepted, want rejection past 24:00:00", in)
		}
	}
	// The same rounding reaches TimeTZ, which shares the clock parser.
	tz, err := ParseTimeTZ("12:00:00.0000015+02")
	if err != nil || tz.Time != TimeOfDayOf(12, 0, 0, 2) {
		t.Errorf("ParseTimeTZ(long fraction) = %+v %v, want 2 microseconds", tz, err)
	}
	// And a long fraction in a leap-second form carries through the total.
	if v, err := ParseTimeOfDay("12:00:60.9999995"); err != nil || v != TimeOfDayOf(12, 1, 1, 0) {
		t.Errorf("ParseTimeOfDay(12:00:60.9999995) = %v %v, want 12:01:01", v, err)
	}
}
