package qt

import (
	"database/sql/driver"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Date
// ---------------------------------------------------------------------------

// Date is a calendar date: PostgreSQL's date. It has no time of day and no
// time zone, which is why it is not a time.Time (a time.Time invents a
// midnight and a zone, and a date round-tripped through the wrong zone moves by
// a day). It is stored as the number of days since 1970-01-01, so it is
// comparable with == and < and costs four bytes.
type Date struct{ days int32 }

const (
	dateInf    = math.MaxInt32
	dateNegInf = math.MinInt32
)

// Infinity and NegInfinity are PostgreSQL's 'infinity' and '-infinity' dates.
var (
	DateInfinity    = Date{dateInf}
	DateNegInfinity = Date{dateNegInf}
)

// DateOf builds a date; out-of-range months and days normalise like time.Date.
func DateOf(year int, month time.Month, day int) Date {
	return DateFromTime(time.Date(year, month, day, 0, 0, 0, 0, time.UTC))
}

// DateFromTime takes the calendar date t shows in its own location.
// Out-of-range dates saturate to DateInfinity / DateNegInfinity.
func DateFromTime(t time.Time) Date {
	y, m, d := t.Date()
	u := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	return dateFromDays(u.Unix() / 86400)
}

func dateFromDays(days int64) Date {
	if days >= dateInf {
		return DateInfinity
	}
	if days <= dateNegInf {
		return DateNegInfinity
	}
	return Date{int32(days)}
}

// Today is the current date in loc.
func Today(loc *time.Location) Date { return DateFromTime(time.Now().In(loc)) }

// ParseDate parses YYYY-MM-DD (including years > 9999 and " BC", plus
// "infinity" / "-infinity").
func ParseDate(s string) (Date, error) {
	switch s {
	case "infinity":
		return DateInfinity, nil
	case "-infinity":
		return DateNegInfinity, nil
	}
	t, err := parseWithPGYear(s, func(in string) (time.Time, error) {
		return time.Parse("2006-01-02", in)
	})
	if err != nil {
		return Date{}, fmt.Errorf("qt: invalid date %q", s)
	}
	return DateFromTime(t), nil
}

func isLeapYear(y int) bool {
	return y%4 == 0 && (y%100 != 0 || y%400 == 0)
}

func formatPGDate(t time.Time) (string, string) {
	y := t.Year()
	bc := ""
	if y <= 0 {
		y = 1 - y
		bc = " BC"
	}
	return fmt.Sprintf("%04d-%02d-%02d", y, t.Month(), t.Day()), bc
}

func parseWithPGYear(s string, parse func(string) (time.Time, error)) (time.Time, error) {
	orig := s
	bc := false
	if rest, ok := strings.CutSuffix(s, " BC"); ok {
		bc = true
		s = rest
	}
	dash := strings.IndexByte(s, '-')
	if dash < 4 || dash > 9 {
		return time.Time{}, fmt.Errorf("invalid date prefix in %q", orig)
	}
	yStr := s[:dash]
	for i := 0; i < len(yStr); i++ {
		if yStr[i] < '0' || yStr[i] > '9' {
			return time.Time{}, fmt.Errorf("invalid year in %q", orig)
		}
	}
	y, err := strconv.Atoi(yStr)
	if err != nil || y == 0 { // PostgreSQL has no year 0, AD or BC
		return time.Time{}, fmt.Errorf("invalid year in %q", orig)
	}
	goYear := y
	if bc {
		goYear = 1 - y
	}
	dummy := "2001"
	if isLeapYear(goYear) {
		dummy = "2000"
	}
	t, err := parse(dummy + s[dash:])
	if err != nil {
		return time.Time{}, err
	}
	return time.Date(goYear, t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location()), nil
}

// IsInfinite reports whether d is infinity or -infinity.
func (d Date) IsInfinite() bool { return d.days == dateInf || d.days == dateNegInf }

// Time is midnight UTC on d. Infinite dates have no Time; the zero Time is returned.
func (d Date) Time() time.Time {
	if d.IsInfinite() {
		return time.Time{}
	}
	return time.Unix(int64(d.days)*86400, 0).UTC()
}

// In is midnight on d in loc, the instant a person in loc means by "that day".
// It goes through TimeOfDay.On, so a midnight that a DST transition skips or
// repeats follows PostgreSQL like any other wall time: a nonexistent midnight
// shifts forward past the gap (Havana 2024-03-10 is 01:00 -04:00, where
// time.Date returns the previous day 23:00), an ambiguous one is the second,
// standard-time occurrence (Havana 2024-11-03 is 00:00 -05:00, where time.Date
// returns the first -04:00), and a skipped dateline day resolves like the
// following midnight (Apia 2011-12-30 is 2011-12-31 00:00 +14:00). On's
// candidate-offset selection covers transitions longer than 3 hours too —
// a repeated dateline day (Apia 1892-07-04) resolves to its second
// occurrence — subject to the residual limitation documented there
// (offset regimes shorter than its 15-minute sampling step).
// Infinite dates have no such instant; the zero Time is returned, as Time does.
func (d Date) In(loc *time.Location) time.Time {
	return TimeOfDay(0).On(d, loc)
}

// Year, Month, Day and Weekday read the calendar fields.
func (d Date) Year() int             { return d.Time().Year() }
func (d Date) Month() time.Month     { return d.Time().Month() }
func (d Date) Day() int              { return d.Time().Day() }
func (d Date) Weekday() time.Weekday { return d.Time().Weekday() }

// AddDays moves by n days; infinite dates stay infinite and overflow saturates.
func (d Date) AddDays(n int) Date {
	if d.IsInfinite() {
		return d
	}
	if n > 0 && int64(n) >= int64(dateInf)-int64(d.days) {
		return DateInfinity
	}
	if n < 0 && int64(n) <= int64(dateNegInf)-int64(d.days) {
		return DateNegInfinity
	}
	return Date{d.days + int32(n)}
}

// AddMonths moves by n calendar months with PostgreSQL's normalisation:
// the day is clamped to the last day of the target month, so
// 2024-01-31 + 1 month is 2024-02-29 (time.AddDate would give 2024-03-02).
// A finite Date is within about ±70M months of the epoch, so a shift beyond
// 200M months saturates in the direction of n for every finite Date; checking
// it here keeps extreme n (math.MaxInt) from overflowing inside AddDate.
func (d Date) AddMonths(n int) Date {
	if d.IsInfinite() {
		return d
	}
	if n > 200_000_000 {
		return DateInfinity
	}
	if n < -200_000_000 {
		return DateNegInfinity
	}
	t := d.Time()
	r := t.AddDate(0, n, 0)
	if r.Day() != t.Day() {
		// AddDate normalised an overflowing day into the next month. The
		// target month is the one before r's: clamp to its last day.
		last := time.Date(r.Year(), r.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
		day := t.Day()
		if day > last.Day() {
			day = last.Day()
		}
		r = time.Date(last.Year(), last.Month(), day, 0, 0, 0, 0, time.UTC)
	}
	return DateFromTime(r)
}

// Sub is the number of days from o to d.
func (d Date) Sub(o Date) int { return int(d.days) - int(o.days) }

// Before, After, Equal and Compare order dates; infinity sorts last, -infinity first.
func (d Date) Before(o Date) bool { return d.days < o.days }
func (d Date) After(o Date) bool  { return d.days > o.days }
func (d Date) Equal(o Date) bool  { return d.days == o.days }
func (d Date) Compare(o Date) int {
	switch {
	case d.days < o.days:
		return -1
	case d.days > o.days:
		return 1
	}
	return 0
}

// IsZero is the Unix epoch day, 1970-01-01. Use Null[Date] for "no date".
func (d Date) IsZero() bool { return d.days == 0 }

// String is the ISO form PostgreSQL accepts.
func (d Date) String() string {
	switch d.days {
	case dateInf:
		return "infinity"
	case dateNegInf:
		return "-infinity"
	}
	s, bc := formatPGDate(d.Time())
	return s + bc
}

// MarshalText and UnmarshalText make Date a JSON string "2006-01-02".
func (d Date) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

// UnmarshalText parses the ISO form.
func (d *Date) UnmarshalText(b []byte) error {
	v, err := ParseDate(string(b))
	if err != nil {
		return err
	}
	*d = v
	return nil
}

// Value implements driver.Valuer: a time.Time at midnight UTC, which the
// date codec of pgx and database/sql both accept; infinity as its text.
func (d Date) Value() (driver.Value, error) {
	if d.IsInfinite() {
		return d.String(), nil
	}
	return d.Time(), nil
}

// QLXArg is the argument form pgx sees.
func (d Date) QLXArg() any {
	v, _ := d.Value()
	return v
}

// Scan implements sql.Scanner for time.Time, string and []byte sources.
func (d *Date) Scan(src any) error {
	switch v := src.(type) {
	case time.Time:
		*d = DateFromTime(v)
	case string:
		x, err := ParseDate(v)
		if err != nil {
			return err
		}
		*d = x
	case []byte:
		x, err := ParseDate(string(v))
		if err != nil {
			return err
		}
		*d = x
	case nil:
		return fmt.Errorf("qt: NULL into Date (use Null[Date])")
	default:
		return fmt.Errorf("qt: cannot scan %T into Date", src)
	}
	return nil
}

// ---------------------------------------------------------------------------
// TimeOfDay
// ---------------------------------------------------------------------------

// TimeOfDay is PostgreSQL's time (without time zone): microseconds since
// midnight, 0 up to and including 24:00:00. Comparable and ordered with the
// built-in operators.
type TimeOfDay int64

const microsPerDay = 86400 * 1_000_000

// TimeOfDayOf builds a time of day from its parts. The result saturates to
// the domain [0, 24:00:00]: a total below midnight becomes 00:00:00 and a total
// past it becomes 24:00:00, so extreme parts cannot wrap into a malformed
// time. Parsers that must reject (rather than saturate) out-of-range input
// validate the parts themselves before calling this.
//
// The total is computed exactly (math/big) before saturating: clamping each
// term to int64 first would destroy cancellation between mixed-sign extremes
// (e.g. a huge hour and a huge negative minute count that nearly cancel).
func TimeOfDayOf(hour, min, sec, micro int) TimeOfDay {
	// Fast path for ordinary inputs: with each component within ±1e7 the
	// absolute total is at most 1e7*(3.6e9+6e7+1e6+1) ≈ 3.7e16, far below
	// math.MaxInt64 (≈9.2e18), so int64 arithmetic cannot overflow and no
	// big.Int allocation is needed. Larger components (where mixed-sign
	// extremes may nearly cancel) take the exact big.Int path below.
	const fastLimit = 10_000_000
	if hour >= -fastLimit && hour <= fastLimit &&
		min >= -fastLimit && min <= fastLimit &&
		sec >= -fastLimit && sec <= fastLimit &&
		micro >= -fastLimit && micro <= fastLimit {
		total := int64(hour)*3600_000_000 + int64(min)*60_000_000 +
			int64(sec)*1_000_000 + int64(micro)
		if total < 0 {
			return 0
		}
		if total > microsPerDay {
			return TimeOfDay(microsPerDay)
		}
		return TimeOfDay(total)
	}
	total := new(big.Int).SetInt64(int64(hour))
	total.Mul(total, big.NewInt(3600_000_000))
	term := new(big.Int).SetInt64(int64(min))
	term.Mul(term, big.NewInt(60_000_000))
	total.Add(total, term)
	term.SetInt64(int64(sec))
	term.Mul(term, big.NewInt(1_000_000))
	total.Add(total, term)
	total.Add(total, big.NewInt(int64(micro)))
	if total.Sign() < 0 {
		return 0
	}
	if total.Cmp(big.NewInt(microsPerDay)) > 0 {
		return TimeOfDay(microsPerDay)
	}
	return TimeOfDay(total.Int64())
}

// TimeOfDayFromTime takes the clock reading t shows in its own location.
func TimeOfDayFromTime(t time.Time) TimeOfDay {
	return TimeOfDayOf(t.Hour(), t.Minute(), t.Second(), t.Nanosecond()/1000)
}

// Hour, Minute, Second and Micro read the parts.
func (t TimeOfDay) Hour() int   { return int(int64(t) / 3600_000_000) }
func (t TimeOfDay) Minute() int { return int(int64(t) / 60_000_000 % 60) }
func (t TimeOfDay) Second() int { return int(int64(t) / 1_000_000 % 60) }
func (t TimeOfDay) Micro() int  { return int(int64(t) % 1_000_000) }

// Duration is the time since midnight.
func (t TimeOfDay) Duration() time.Duration { return time.Duration(t) * time.Microsecond }

// On combines the time with a date in loc. The wall-clock components are
// placed directly, not added as a duration to midnight, so a DST transition
// between midnight and t does not shift the reading (04:30 stays 04:30 on a
// spring-forward day). 24:00:00 is midnight at the end of the day: it is
// defined as 00:00:00 on the following date and goes through exactly the
// same nonexistent/ambiguous handling as that 00:00:00 (so a transition at
// midnight — Santiago springing forward, Havana falling back — is handled
// as PostgreSQL handles the following midnight, not as Go's time.Date
// normalises it).
//
// Nonexistent (spring-forward) and ambiguous (fall-back) wall times follow
// PostgreSQL, which differs from Go's time.Date: a nonexistent time shifts
// forward past the gap (2024-03-10 02:30 in America/New_York is 03:30 -04:00,
// where time.Date gives 01:30 -05:00), and an ambiguous time resolves to the
// second, standard-time occurrence (01:30 -05:00, where time.Date gives the
// first -04:00). Infinite dates have no such instant; the zero Time is
// returned, as Date.In does.
//
// The handling is by candidate offsets, not by probing for a nearby
// transition: every UTC offset observed in loc over ±48 hours around
// the wall time (sampled every 15 minutes) gives a candidate instant
// (naive − offset). Candidates showing the requested wall time are real
// occurrences and the last one wins, so an ambiguous time created by a
// transition of any size — a repeated dateline day such as Pacific/Apia
// 1892-07-04 (+12:33 → −11:26, 24 hours) resolves to its second
// occurrence. When no candidate matches, the wall time is nonexistent and
// the transition whose gap contains it supplies the pre-transition offset
// (naive − pre-transition offset), again for a gap of any size: Apia
// 2011-12-30 midday (skipped day −10:00 → +14:00) resolves to the same
// time on 2011-12-31. Shifts that are not multiples of 15 minutes are
// exact, because offsets are taken from Zone() to the second; the
// 15-minute sampling only bounds which offset regimes are discovered.
// Residual limitation: an offset regime shorter than the sampling step
// that contains a candidate instant, or two transitions inside one
// sampling interval, can be missed; a crafted TZif zone with two
// transitions inside the ±48h fast-path window that cancel out (net-zero
// offset change) would also defeat the fast path — no real tzdb zone
// changes offset twice within 96h (the minimum gap is ~6.9 days). The
// older ≤3-hour probing and then Go's time.Date normalisation remain as
// fallbacks for the missed-regime cases.
func (t TimeOfDay) On(d Date, loc *time.Location) time.Time {
	if d.IsInfinite() {
		return time.Time{}
	}
	if t.Duration() == 24*time.Hour { // exactly 24:00:00
		// Route through 00:00:00 of the next day so it gets the full
		// PostgreSQL gap/ambiguous handling below, rather than Go's
		// time.Date normalisation for a nonexistent or ambiguous midnight.
		return TimeOfDay(0).On(d.AddDays(1), loc)
	}
	b := d.Time()
	y, mo, day := b.Year(), b.Month(), b.Day()
	dur := t.Duration()
	hour := int(dur / time.Hour)
	rem := dur % time.Hour
	min := int(rem / time.Minute)
	rem %= time.Minute
	sec := int(rem / time.Second)
	nsec := int(rem % time.Second)
	matches := func(x time.Time) bool {
		return x.Year() == y && x.Month() == mo && x.Day() == day &&
			x.Hour() == hour && x.Minute() == min && x.Second() == sec &&
			x.Nanosecond() == nsec
	}
	instGo := time.Date(y, mo, day, hour, min, sec, nsec, loc)
	// Candidate-offset resolution (see the doc above). Guarded to ordinary
	// clock components: an out-of-domain TimeOfDay (only by raw conversion)
	// decomposes into components time.Date normalises, and keeps the legacy
	// handling below exactly as before.
	if hour >= 0 && hour <= 23 && min >= 0 && min <= 59 && sec >= 0 && sec <= 59 &&
		nsec >= 0 && nsec <= 999_999_999 {
		naive := time.Date(y, mo, day, hour, min, sec, nsec, time.UTC)
		if resolved, ok := resolveWallTime(naive, loc, instGo, matches); ok {
			return resolved
		}
	}
	if !matches(instGo) {
		// Nonexistent wall time. PostgreSQL prefers the "before"
		// interpretation: the naive wall time minus the pre-transition
		// offset. Go usually returns the pre-transition instant for a gap
		// (so its offset is the pre-transition one), but for some zones
		// (Lord Howe's 30-minute shift) it returns the post-transition
		// instant instead; probe backwards for the offset change to find
		// the pre-transition offset either way.
		_, offset := instGo.Zone()
		before := offset
		for step := 15 * time.Minute; step <= 3*time.Hour; step += 15 * time.Minute {
			if _, poff := instGo.Add(-step).Zone(); poff != offset {
				before = poff
				break
			}
		}
		naive := time.Date(y, mo, day, hour, min, sec, nsec, time.UTC)
		return naive.Add(-time.Duration(before) * time.Second).In(loc)
	}
	// Ambiguous wall time: PostgreSQL prefers the second occurrence. Probe
	// forward in 15-minute steps (covering 30-minute DST shifts such as
	// Lord Howe) for an instant showing the same wall components.
	for step := 15 * time.Minute; step <= 3*time.Hour; step += 15 * time.Minute {
		if probe := instGo.Add(step); matches(probe) {
			return probe
		}
	}
	return instGo
}

// resolveWallTime resolves naive (the requested wall time read as UTC) in
// loc by candidate offsets: every offset observed in loc over ±48h of naive
// (sampled every 15 minutes, plus instGo's) yields a candidate
// naive−offset. The latest candidate whose wall components match wins —
// PostgreSQL's last occurrence for an ambiguous time, of any shift size.
// With no match the time is nonexistent, and the transition whose gap
// contains naive (located by bisecting the sampling interval where the
// offset changes) supplies the pre-transition offset. ok=false leaves the
// caller to its legacy probing.
func resolveWallTime(naive time.Time, loc *time.Location, instGo time.Time, matches func(time.Time) bool) (time.Time, bool) {
	const (
		window = 48 * time.Hour
		step   = 15 * time.Minute
	)
	offsetAt := func(t time.Time) int {
		_, off := t.In(loc).Zone()
		return off
	}
	// Fast path: the wall time exists at Go's chosen instant and no
	// transition falls in the window around it (same offset at both
	// ends), so the occurrence is unique and already PostgreSQL's.
	// Real zone regimes last days at minimum (the tzdb minimum is
	// about a week), so an ordinary day never reaches the sampling.
	if matches(instGo) {
		if _, goOff := instGo.Zone(); offsetAt(naive.Add(-window)) == goOff && offsetAt(naive.Add(window)) == goOff {
			return instGo, true
		}
	}
	type sample struct {
		at  time.Time
		off int
	}
	steps := int(window / step)
	samples := make([]sample, 0, 2*steps+1)
	offsets := map[int]bool{}
	start := naive.Add(-window)
	for i := 0; i <= 2*steps; i++ {
		at := start.Add(time.Duration(i) * step)
		off := offsetAt(at)
		samples = append(samples, sample{at, off})
		offsets[off] = true
	}
	_, goOff := instGo.Zone()
	offsets[goOff] = true
	var best time.Time
	found := false
	for off := range offsets {
		cand := naive.Add(-time.Duration(off) * time.Second).In(loc)
		if matches(cand) && (!found || cand.After(best)) {
			best, found = cand, true
		}
	}
	if found {
		return best, true
	}
	// Nonexistent: find the spring-forward transition whose gap
	// [T+offBefore, T+offAfter) contains naive, and apply offBefore.
	for i := 1; i < len(samples); i++ {
		lo, hi := samples[i-1], samples[i]
		if lo.off == hi.off {
			continue
		}
		a, b := lo.at, hi.at
		for b.Sub(a) > time.Nanosecond {
			mid := a.Add(b.Sub(a) / 2)
			if offsetAt(mid) == lo.off {
				a = mid
			} else {
				b = mid
			}
		}
		offAfter := offsetAt(b)
		if offAfter <= lo.off {
			continue // an overlap would have matched a candidate above
		}
		base := b.In(time.UTC)
		wallBefore := base.Add(time.Duration(lo.off) * time.Second)
		wallAfter := base.Add(time.Duration(offAfter) * time.Second)
		if !naive.Before(wallBefore) && naive.Before(wallAfter) {
			return naive.Add(-time.Duration(lo.off) * time.Second).In(loc), true
		}
	}
	return time.Time{}, false
}

// String is HH:MM:SS with fractional seconds only when present. A value
// outside the domain [0, 24:00:00] — only constructible by a raw conversion
// such as TimeOfDay(-1), since the constructors saturate and the parsers
// reject — displays clamped to the domain rather than as garbage like
// "-01:00:00" or "2562047:47:16". MarshalText and Value are the boundaries
// that reject such a value with an error; QLXArg, which has no error
// channel, sends the unclamped text instead, which the server refuses
// rather than silently binding a clamped valid time.
func (t TimeOfDay) String() string { return t.format(true) }

// format renders the clock; with clamp=false an out-of-domain value renders
// as-is (negative or oversized components), which PostgreSQL rejects.
func (t TimeOfDay) format(clamp bool) string {
	v := t
	if clamp {
		if v < 0 {
			v = 0
		}
		if v > microsPerDay {
			v = microsPerDay
		}
	}
	s := fmt.Sprintf("%02d:%02d:%02d", v.Hour(), v.Minute(), v.Second())
	if us := v.Micro(); us != 0 {
		s += strings.TrimRight(fmt.Sprintf(".%06d", us), "0")
	}
	return s
}

// ParseTimeOfDay parses HH:MM[:SS[.ffffff]].
func ParseTimeOfDay(s string) (TimeOfDay, error) {
	v, rest, err := parseClockOfDay(s)
	if err != nil || rest != "" {
		return 0, fmt.Errorf("qt: invalid time %q", s)
	}
	return v, nil
}

// fracMicrosRounded converts a fractional-second digit string to whole
// microseconds, rounding digits past the sixth ties-to-even (PostgreSQL's
// rint): a dropped part above half a microsecond rounds up, below half
// rounds down, and an exact half rounds to the even microsecond. The
// result may be 1_000_000 (e.g. ".9999995"); callers add it into a total,
// which carries it into the next second. Pure digit arithmetic, so a
// fraction of any length is handled exactly with no float error.
func fracMicrosRounded(frac string) int {
	head := frac
	if len(head) > 6 {
		head = head[:6]
	}
	head = (head + "000000")[:6]
	us, err := strconv.Atoi(head)
	if err != nil {
		return 0 // unreachable: head is all digits, at most 6 of them
	}
	if len(frac) <= 6 {
		return us
	}
	dropped := frac[6:]
	switch {
	case dropped[0] > '5':
		us++
	case dropped[0] == '5':
		aboveHalf := false
		for i := 1; i < len(dropped); i++ {
			if dropped[i] != '0' {
				aboveHalf = true
				break
			}
		}
		if aboveHalf || us%2 != 0 {
			us++
		}
	}
	return us
}

func parseTwoDigits(p string) (int, bool) {
	if len(p) != 2 || p[0] < '0' || p[0] > '9' || p[1] < '0' || p[1] > '9' {
		return 0, false
	}
	return int(p[0]-'0')*10 + int(p[1]-'0'), true
}

func parseClockOfDay(s string) (TimeOfDay, string, error) {
	bad := fmt.Errorf("qt: invalid time %q", s)
	if len(s) < 5 || s[2] != ':' {
		return 0, "", bad
	}
	h, ok1 := parseTwoDigits(s[0:2])
	m, ok2 := parseTwoDigits(s[3:5])
	if !ok1 || !ok2 || m > 59 {
		return 0, "", bad
	}
	rest := s[5:]
	sec, us := 0, 0
	if strings.HasPrefix(rest, ":") {
		if len(rest) < 3 {
			return 0, "", bad
		}
		var ok3 bool
		if sec, ok3 = parseTwoDigits(rest[1:3]); !ok3 || sec > 60 {
			return 0, "", bad
		}
		rest = rest[3:]
		if strings.HasPrefix(rest, ".") {
			i := 1
			for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
				i++
			}
			frac := rest[1:i]
			if frac == "" {
				return 0, "", bad
			}
			// Fractions longer than 6 digits are rounded to microseconds
			// ties-to-even (PostgreSQL's rint on the dropped digits), as
			// PostgreSQL parses them, rather than rejected.
			us = fracMicrosRounded(frac)
			rest = rest[i:]
		}
	}
	// PostgreSQL judges the total, not the parts: a leap second (sec == 60)
	// is accepted with any fraction as long as the total does not pass
	// 24:00:00 (12:00:60.5 is 12:01:00.5, 23:59:60 is 24:00:00), and rejected
	// when it does (23:59:60.000001). TimeOfDayOf saturates, so it must not
	// be allowed to mask an over-large total as 24:00:00; compute the total
	// here instead. The components are parser-bounded (h and m are two
	// digits, sec two digits capped at 60 above, us at most 1_000_000 after
	// rounding), so this int64 total cannot overflow: at most
	// 99h + 59m + 60s + 1000000us. Note TimeOfDayOf below is fed the rounded
	// us, which may be 1_000_000; it saturates only past the day, and the
	// total check above has already rejected any total past 24:00:00.
	total := int64(h)*3600_000_000 + int64(m)*60_000_000 + int64(sec)*1_000_000 + int64(us)
	if total > microsPerDay {
		return 0, "", bad
	}
	v := TimeOfDayOf(h, m, sec, us)
	if v < 0 || v > microsPerDay {
		return 0, "", bad
	}
	return v, rest, nil
}

// MarshalText and UnmarshalText make TimeOfDay a JSON string. MarshalText
// fails for a value outside the domain [0, 24:00:00] (only constructible by
// raw conversion) instead of emitting the clamped display String:
// encoding/json, YAML and other text protocols then report the error
// locally rather than silently writing a different time.
func (t TimeOfDay) MarshalText() ([]byte, error) {
	v, err := t.Value()
	if err != nil {
		return nil, err
	}
	return []byte(v.(string)), nil
}

// UnmarshalText parses HH:MM:SS[.ffffff].
func (t *TimeOfDay) UnmarshalText(b []byte) error {
	v, err := ParseTimeOfDay(string(b))
	if err != nil {
		return err
	}
	*t = v
	return nil
}

// Value implements driver.Valuer as PostgreSQL's text form. A value outside
// the domain [0, 24:00:00], constructible only by raw conversion, is rejected
// here — the same domain Scan and ParseTimeOfDay enforce — instead of being
// sent as a text form PostgreSQL cannot mean.
func (t TimeOfDay) Value() (driver.Value, error) {
	if t < 0 || t > microsPerDay {
		return nil, fmt.Errorf("qt: time of day out of range %d", int64(t))
	}
	return t.String(), nil
}

// QLXArg is the argument form pgx sees. An out-of-domain value (only by raw
// conversion) goes out unclamped, so the server refuses it instead of
// silently binding a different, valid time.
func (t TimeOfDay) QLXArg() any {
	// Domain check inline rather than via Value: Value would format the
	// text once just to discard it here.
	if t < 0 || t > microsPerDay {
		return t.format(false)
	}
	return t.String()
}

// Scan implements sql.Scanner for string, []byte and time.Time sources.
func (t *TimeOfDay) Scan(src any) error {
	switch v := src.(type) {
	case string:
		x, err := ParseTimeOfDay(v)
		if err != nil {
			return err
		}
		*t = x
	case []byte:
		x, err := ParseTimeOfDay(string(v))
		if err != nil {
			return err
		}
		*t = x
	case time.Time:
		*t = TimeOfDayFromTime(v)
	case int64:
		// The integer form is microseconds since midnight; a driver handing
		// over anything outside the domain would produce a malformed String.
		if v < 0 || v > microsPerDay {
			return fmt.Errorf("qt: time of day out of range %d", v)
		}
		*t = TimeOfDay(v)
	default:
		return fmt.Errorf("qt: cannot scan %T into TimeOfDay", src)
	}
	return nil
}

// ---------------------------------------------------------------------------
// TimeTZ
// ---------------------------------------------------------------------------

// TimeTZ is PostgreSQL's timetz: a time of day with a UTC offset. PostgreSQL
// itself discourages the type (offsets without a date are ambiguous); it is
// carried faithfully for schemas that have it.
type TimeTZ struct {
	Time TimeOfDay
	// Offset is seconds east of UTC.
	Offset int32
}

// maxTimeTZOffset is the largest UTC offset ParseTimeTZ accepts, in seconds
// (15:59:59): the parsers cap the hour at 15 and the minute/second at 59.
const maxTimeTZOffset = 15*3600 + 59*60 + 59

// String is HH:MM:SS[.ffffff]±HH:MM. The offset is negated in int64 so a
// raw Offset of math.MinInt32 negates to 2147483648 instead of overflowing
// int32 and staying negative (which printed a second minus sign). Like
// TimeOfDay.String the clock part displays clamped; MarshalText and Value
// reject an out-of-domain value, while QLXArg sends the unclamped form so
// the server refuses it.
func (t TimeTZ) String() string { return t.format(true) }

// format renders the value; with clamp=false the clock part renders
// unclamped, which PostgreSQL rejects for an out-of-domain clock.
func (t TimeTZ) format(clamp bool) string {
	off := int64(t.Offset)
	sign := '+'
	if off < 0 {
		sign, off = '-', -off
	}
	s := fmt.Sprintf("%s%c%02d:%02d", t.Time.format(clamp), sign, off/3600, off%3600/60)
	if off%60 != 0 {
		s += fmt.Sprintf(":%02d", off%60)
	}
	return s
}

// ParseTimeTZ parses HH:MM:SS[.ffffff] followed by ±HH[:MM[:SS]] or Z.
func ParseTimeTZ(s string) (TimeTZ, error) {
	bad := fmt.Errorf("qt: invalid timetz %q", s)
	clock, rest, err := parseClockOfDay(s)
	if err != nil {
		return TimeTZ{}, bad
	}
	if rest == "Z" || rest == "z" {
		return TimeTZ{Time: clock}, nil
	}
	if len(rest) < 3 || (rest[0] != '+' && rest[0] != '-') {
		return TimeTZ{}, bad
	}
	sign := int32(1)
	if rest[0] == '-' {
		sign = -1
	}
	parts := strings.Split(rest[1:], ":")
	if len(parts) > 3 {
		return TimeTZ{}, bad
	}
	var secs int64
	mult := []int64{3600, 60, 1}
	for i, p := range parts {
		if p == "" {
			return TimeTZ{}, bad
		}
		for j := 0; j < len(p); j++ {
			if p[j] < '0' || p[j] > '9' {
				return TimeTZ{}, bad
			}
		}
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil || n < 0 || (i == 0 && n > 15) || (i > 0 && n > 59) {
			return TimeTZ{}, bad
		}
		secs += n * mult[i]
	}
	if secs > math.MaxInt32 {
		return TimeTZ{}, bad
	}
	return TimeTZ{Time: clock, Offset: sign * int32(secs)}, nil
}

// MarshalText and UnmarshalText make TimeTZ a JSON string. MarshalText
// fails when the clock or the offset is outside the parsers' domain (only
// constructible by raw conversion), instead of emitting the clamped
// display String, so encoding/json and other text protocols report the
// error locally.
func (t TimeTZ) MarshalText() ([]byte, error) {
	v, err := t.Value()
	if err != nil {
		return nil, err
	}
	return []byte(v.(string)), nil
}

// UnmarshalText parses the text form.
func (t *TimeTZ) UnmarshalText(b []byte) error {
	v, err := ParseTimeTZ(string(b))
	if err != nil {
		return err
	}
	*t = v
	return nil
}

// Value implements driver.Valuer as PostgreSQL's text form. Both parts must
// be in the domain the parsers enforce — the clock within [0, 24:00:00] and
// the offset within ±15:59:59 — since a raw conversion can put either
// outside it and String alone would then print a form PostgreSQL rejects.
func (t TimeTZ) Value() (driver.Value, error) {
	if t.Time < 0 || t.Time > microsPerDay {
		return nil, fmt.Errorf("qt: time of day out of range %d", int64(t.Time))
	}
	if off := int64(t.Offset); off < -maxTimeTZOffset || off > maxTimeTZOffset {
		return nil, fmt.Errorf("qt: timetz offset out of range %d", t.Offset)
	}
	return t.String(), nil
}

// QLXArg is the argument form pgx sees. An out-of-domain clock or offset
// (only by raw conversion) goes out unclamped, so the server refuses it
// instead of silently binding a different, valid time.
func (t TimeTZ) QLXArg() any {
	// Domain check inline rather than via Value: Value would format the
	// text once just to discard it here.
	off := int64(t.Offset)
	if t.Time < 0 || t.Time > microsPerDay || off < -maxTimeTZOffset || off > maxTimeTZOffset {
		return t.format(false)
	}
	return t.String()
}

// Scan implements sql.Scanner.
func (t *TimeTZ) Scan(src any) error {
	var s string
	switch v := src.(type) {
	case string:
		s = v
	case []byte:
		s = string(v)
	default:
		return fmt.Errorf("qt: cannot scan %T into TimeTZ", src)
	}
	x, err := ParseTimeTZ(s)
	if err != nil {
		return err
	}
	*t = x
	return nil
}
