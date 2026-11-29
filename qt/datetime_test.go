package qt

import (
	"encoding/json"
	"math"
	"testing"
	"time"
)

func TestDate(t *testing.T) {
	d := DateOf(2026, time.October, 28)
	if d.String() != "2026-10-28" || d.Year() != 2026 || d.Month() != time.October || d.Day() != 28 {
		t.Fatalf("%v", d)
	}
	if d.AddDays(4).String() != "2026-11-01" || d.AddMonths(4).String() != "2027-02-28" {
		t.Fatalf("%v %v", d.AddDays(4), d.AddMonths(4))
	}
	// the date a zoned time shows, not its UTC date
	loc := time.FixedZone("x", 10*3600)
	if DateFromTime(time.Date(2026, 1, 1, 1, 0, 0, 0, loc)).String() != "2026-01-01" {
		t.Fatal("zone shifted the date")
	}
	if !d.Before(DateInfinity) || !DateNegInfinity.Before(d) || DateInfinity.String() != "infinity" {
		t.Fatal("infinity ordering")
	}
	var back Date
	if err := back.Scan(time.Date(2026, 10, 28, 0, 0, 0, 0, time.UTC)); err != nil || back != d {
		t.Fatal(back, err)
	}
	if err := back.Scan("infinity"); err != nil || back != DateInfinity {
		t.Fatal(back, err)
	}
	b, _ := json.Marshal(struct{ D Date }{d})
	if string(b) != `{"D":"2026-10-28"}` {
		t.Fatal(string(b))
	}
	var s struct{ D Date }
	if err := json.Unmarshal(b, &s); err != nil || s.D != d {
		t.Fatal(s, err)
	}
	if _, err := ParseDate("2026-13-40"); err == nil {
		t.Fatal("invalid date accepted")
	}
	if DateOf(1999, 12, 31).Sub(DateOf(1999, 1, 1)) != 364 {
		t.Fatal("Sub")
	}
}

func TestTimeOfDay(t *testing.T) {
	v := TimeOfDayOf(7, 5, 9, 120000)
	if v.String() != "07:05:09.12" || v.Hour() != 7 || v.Micro() != 120000 {
		t.Fatal(v.String())
	}
	for _, in := range []string{"00:00", "23:59:59.999999", "24:00:00", "07:05:09.12"} {
		p, err := ParseTimeOfDay(in)
		if err != nil {
			t.Fatal(in, err)
		}
		if in == "07:05:09.12" && p != v {
			t.Fatal(p)
		}
	}
	for _, in := range []string{
		"", "24:00:01", "12:60", "ab:cd", "12:00:00x",
		"12:-1", "12:00:-1", "-1:00", "12:+1",
		"12:00:00.", "12:00:00.1234567",
	} {
		if _, err := ParseTimeOfDay(in); err == nil {
			t.Fatalf("%q accepted", in)
		}
	}
	if !(TimeOfDayOf(1, 0, 0, 0) < TimeOfDayOf(2, 0, 0, 0)) {
		t.Fatal("ordering")
	}
	on := TimeOfDayOf(9, 30, 0, 0).On(DateOf(2026, 10, 28), time.UTC)
	if on.Format(time.RFC3339) != "2026-10-28T09:30:00Z" {
		t.Fatal(on)
	}
}

func TestTimeTZ(t *testing.T) {
	for in, want := range map[string]string{
		"12:00:00+02":       "12:00:00+02:00",
		"12:00:00.5-05:30":  "12:00:00.5-05:30",
		"01:02:03Z":         "01:02:03+00:00",
		"01:02:03+05:30:15": "01:02:03+05:30:15",
		"12:00:00+15:59:59": "12:00:00+15:59:59",
		"12:00:00-15:59:59": "12:00:00-15:59:59",
	} {
		v, err := ParseTimeTZ(in)
		if err != nil || v.String() != want {
			t.Fatalf("%s: %v %v", in, v, err)
		}
	}
	if _, err := ParseTimeTZ("12:00:00"); err == nil {
		t.Fatal("offset required")
	}
	for _, in := range []string{
		"12:00:00+2147483648",
		"12:00:00+596523:59:59",
		"12:00:00+99:00",
		"12:00:00+16:00",
		"12:00:00-16:00",
		"12:00:00++02",
	} {
		if _, err := ParseTimeTZ(in); err == nil {
			t.Errorf("%q: overflowing offset accepted", in)
		}
	}
}

func TestExtendedYearsBCAndOverflow(t *testing.T) {
	// Years > 9999 and BC round-trip across Date, LocalTime and Timestamptz.
	d10k := DateOf(10000, time.January, 1)
	if d10k.String() != "10000-01-01" {
		t.Fatalf("DateOf(10000): %q", d10k.String())
	}
	if got, err := ParseDate(d10k.String()); err != nil || got != d10k {
		t.Fatalf("ParseDate(10000): %v %v", got, err)
	}
	bc := DateOf(0, time.February, 29) // 0001-02-29 BC (astronomical year 0, leap)
	if bc.String() != "0001-02-29 BC" {
		t.Fatalf("BC date string = %q", bc.String())
	}
	if got, err := ParseDate("0001-02-29 BC"); err != nil || got != bc {
		t.Fatalf("ParseDate(BC): %v %v", got, err)
	}
	if _, err := ParseDate("0002-02-29 BC"); err == nil {
		t.Error("0002 BC is not a leap year")
	}
	if _, err := ParseDate("0000-01-01 BC"); err == nil {
		t.Error("0000 BC must be rejected")
	}

	lt10k := LocalTime(time.Date(10000, 1, 1, 12, 30, 0, 0, time.UTC))
	var ltBack LocalTime
	if err := ltBack.UnmarshalText([]byte(lt10k.String())); err != nil || !ltBack.Time().Equal(lt10k.Time()) {
		t.Fatalf("LocalTime 10000: %v %v", ltBack, err)
	}
	ltBC := LocalTime(time.Date(-1, 6, 15, 8, 0, 0, 0, time.UTC)) // 0002 BC
	if ltBC.String() != "0002-06-15T08:00:00 BC" {
		t.Fatalf("LocalTime BC String = %q", ltBC.String())
	}
	if err := ltBack.Scan(ltBC.String()); err != nil || !ltBack.Time().Equal(ltBC.Time()) {
		t.Fatalf("LocalTime BC Scan: %v %v", ltBack, err)
	}

	tz10k := TimestamptzOf(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC))
	var tzBack Timestamptz
	if err := tzBack.UnmarshalText([]byte(tz10k.String())); err != nil || !tzBack.Equal(tz10k) {
		t.Fatalf("Timestamptz 10000: %v %v", tzBack, err)
	}
	tzBC := TimestamptzOf(time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC))
	if err := tzBack.Scan("0001-01-01 00:00:00+00 BC"); err != nil || !tzBack.Equal(tzBC) {
		t.Fatalf("Timestamptz BC Scan: %v %v", tzBack, err)
	}

	// Overflow saturates instead of wrapping int32.
	if got := DateOf(10_000_000, 1, 1); got != DateInfinity {
		t.Fatalf("DateOf(10M) = %v, want DateInfinity", got)
	}
	if got := DateOf(-10_000_000, 1, 1); got != DateNegInfinity {
		t.Fatalf("DateOf(-10M) = %v, want DateNegInfinity", got)
	}
	if got := d10k.AddDays(math.MaxInt); got != DateInfinity {
		t.Fatalf("AddDays(MaxInt) = %v, want DateInfinity", got)
	}
	if got := d10k.AddDays(math.MinInt); got != DateNegInfinity {
		t.Fatalf("AddDays(MinInt) = %v, want DateNegInfinity", got)
	}
}
