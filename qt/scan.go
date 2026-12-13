package qt

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// errIntervalRange reports an interval field that does not fit its Go type.
// The parsers reject it instead of wrapping around.
var errIntervalRange = errors.New("qt: interval out of range")

// addInt64 adds two counts, failing instead of overflowing.
func addInt64(a, b int64) (int64, error) {
	if b > 0 && a > math.MaxInt64-b || b < 0 && a < math.MinInt64-b {
		return 0, errIntervalRange
	}
	return a + b, nil
}

// scaleInt64 multiplies a count by a positive factor, failing instead of
// overflowing.
func scaleInt64(n, factor int64) (int64, error) {
	if n > math.MaxInt64/factor || n < math.MinInt64/factor {
		return 0, errIntervalRange
	}
	return n * factor, nil
}

// intervalInt32 narrows a count to the int32 fields of Interval, failing
// instead of truncating.
func intervalInt32(n int64) (int32, error) {
	if n < math.MinInt32 || n > math.MaxInt32 {
		return 0, errIntervalRange
	}
	return int32(n), nil
}

// intervalFloat converts a fractional count to int64, rounding when asked,
// and fails instead of producing an implementation-defined value. Rounding is
// ties-to-even, as PostgreSQL's rint does: 0.5 rounds to 0, 1.5 to 2, 2.5 to 2.
func intervalFloat(f, scale float64, round bool) (int64, error) {
	v := f * scale
	if round {
		v = math.RoundToEven(v)
	}
	if math.IsNaN(v) || v < float64(math.MinInt64) || v >= float64(math.MaxInt64) {
		return 0, errIntervalRange
	}
	return int64(v), nil
}

// intervalISOTime converts a fractional ISO 8601 time component (hours,
// minutes or seconds) to microseconds the way PostgreSQL's ISO interval
// parser does (AdjustMicroseconds/AdjustFractMicroseconds in datetime.c):
// the value is split into integer and fractional parts, the integer part is
// scaled exactly, and the fractional part is scaled, truncated toward zero,
// and rounded up only when the remainder is strictly greater than 0.5. An
// exact half microsecond therefore rounds toward zero (PT0.0000015S is 1
// microsecond), unlike the PostgreSQL-style clock form, whose fractional
// seconds go through rint (ties-to-even: 01:00:00.0000015 is 2 microseconds).
// math.RoundToEven on the whole value cannot reproduce the ISO result: the
// double nearest 0.0000015 times 1e6 is exactly 1.5, which would round to 2.
func intervalISOTime(f float64, scale int64) (int64, error) {
	whole, frac := math.Modf(f)
	ipart, err := intervalFloat(whole, 1, false)
	if err != nil {
		return 0, err
	}
	scaled, err := scaleInt64(ipart, scale)
	if err != nil {
		return 0, err
	}
	return addInt64(scaled, isoFracMicros(frac, scale))
}

// isoFracMicros converts a fractional part (|frac| < 1) scaled by scale to
// microseconds the way PostgreSQL's AdjustFractMicroseconds/AdjustFractDays
// do: truncate toward zero, then round away from zero only when the
// remainder is strictly greater than 0.5 in magnitude. An exact half
// microsecond therefore stays toward zero, unlike ties-to-even (rint).
// int64(v) cannot overflow: |frac| < 1, so |v| < scale.
func isoFracMicros(frac float64, scale int64) int64 {
	v := frac * float64(scale)
	usec := int64(v) // truncates toward zero
	rem := v - float64(usec)
	switch {
	case rem > 0.5:
		usec++
	case rem < -0.5:
		usec--
	}
	return usec
}

// Scan and Value for the value types whose PostgreSQL form is not a plain Go
// scalar. They implement sql.Scanner and driver.Valuer, which pgx honors, so
// these types work with pgx without registering codecs.

// Scan implements sql.Scanner. Numeric accepts text, bytes and Go numbers.
func (n *Numeric) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		return fmt.Errorf("qt: NULL scanned into Numeric; use qt.Null[qt.Numeric]")
	case string:
		*n = Numeric(v)
	case []byte:
		*n = Numeric(v)
	case int64:
		*n = Numeric(strconv.FormatInt(v, 10))
	case float64:
		*n = Numeric(strconv.FormatFloat(v, 'f', -1, 64))
	default:
		return fmt.Errorf("qt: cannot scan %T into Numeric", src)
	}
	return nil
}

// Value implements driver.Valuer; the decimal travels as its text.
func (n Numeric) Value() (driver.Value, error) { return string(n), nil }

// Scan implements sql.Scanner for timestamp without time zone.
func (t *LocalTime) Scan(src any) error {
	switch v := src.(type) {
	case time.Time:
		*t = LocalTime(v)
	case string:
		return t.parse(v)
	case []byte:
		return t.parse(string(v))
	default:
		return fmt.Errorf("qt: cannot scan %T into LocalTime", src)
	}
	return nil
}

func (t *LocalTime) parse(s string) error {
	switch s {
	case "infinity":
		*t = LocalTimeInfinity
		return nil
	case "-infinity":
		*t = LocalTimeNegInfinity
		return nil
	}
	p, err := parseTimestamp(s)
	if err != nil {
		return err
	}
	*t = LocalTime(p)
	return nil
}

func parseTimestamp(s string) (time.Time, error) {
	for _, layout := range []string{"2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05.999999999", "2006-01-02"} {
		if t, err := parseWithPGYear(s, func(in string) (time.Time, error) {
			return time.Parse(layout, in)
		}); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("qt: bad timestamp %q", s)
}

// Value implements driver.Valuer. The wall-clock time is sent without a zone.
//
// Precision: the text carries up to nanoseconds (9 digits), but a PostgreSQL
// timestamp has microsecond precision. PostgreSQL rounds to microseconds on
// text input, while the pgx binary path truncates, so the two paths can
// differ by a microsecond — even across a second boundary (…59.999999500
// rounds up to the next second as text, and truncates to …59.999999 in
// binary). Nanoseconds beyond the sixth digit are not preserved by the
// database; that divergence is inherent to the timestamp precision and
// cannot be fixed from here.
func (t LocalTime) Value() (driver.Value, error) {
	switch t.Sign() {
	case 1:
		return "infinity", nil
	case -1:
		return "-infinity", nil
	}
	tm := time.Time(t)
	d, bc := formatPGDate(tm)
	// Nine digits, as String and UnmarshalText use: PostgreSQL rounds to
	// microseconds on input, but truncating here would lose the round trip.
	return d + " " + tm.Format("15:04:05.999999999") + bc, nil
}

// Value implements driver.Valuer using units PostgreSQL always accepts.
func (i Interval) Value() (driver.Value, error) {
	return fmt.Sprintf("%d months %d days %d microseconds", i.Months, i.Days, i.Micros), nil
}

// Scan implements sql.Scanner for the "postgres" and "iso_8601" interval
// output styles (the default is "postgres").
func (i *Interval) Scan(src any) error {
	var s string
	switch v := src.(type) {
	case string:
		s = v
	case []byte:
		s = string(v)
	default:
		return fmt.Errorf("qt: cannot scan %T into Interval", src)
	}
	p, err := ParseInterval(s)
	if err != nil {
		return err
	}
	*i = p
	return nil
}

// ParseInterval parses PostgreSQL's text output of an interval in the
// "postgres" style (1 year 2 mons 3 days -04:05:06.5) and ISO 8601 (P1Y2M3DT4H).
func ParseInterval(s string) (Interval, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Interval{}, fmt.Errorf("qt: bad interval %q", s)
	}
	if strings.HasPrefix(s, "P") {
		return parseISOInterval(s)
	}
	var out Interval
	var months, days int64
	fields := strings.Fields(s)
	for k := 0; k < len(fields); k++ {
		f := fields[k]
		if strings.Contains(f, ":") { // [-+]HH:MM:SS[.ffffff]
			us, err := parseClock(f)
			if err != nil {
				return Interval{}, err
			}
			out.Micros, err = addInt64(out.Micros, us)
			if err != nil {
				return Interval{}, fmt.Errorf("%w in %q", errIntervalRange, s)
			}
			continue
		}
		n, err := strconv.ParseInt(f, 10, 64)
		if err != nil || k+1 >= len(fields) {
			return Interval{}, fmt.Errorf("qt: bad interval %q", s)
		}
		k++
		var add int64
		switch strings.TrimSuffix(strings.ToLower(fields[k]), "s") {
		case "year", "yr":
			add, err = scaleInt64(n, 12)
			if err == nil {
				months, err = addInt64(months, add)
			}
		case "mon", "month":
			months, err = addInt64(months, n)
		case "week":
			add, err = scaleInt64(n, 7)
			if err == nil {
				days, err = addInt64(days, add)
			}
		case "day":
			days, err = addInt64(days, n)
		case "hour", "hr":
			add, err = scaleInt64(n, 3600_000_000)
			if err == nil {
				out.Micros, err = addInt64(out.Micros, add)
			}
		case "minute", "min":
			add, err = scaleInt64(n, 60_000_000)
			if err == nil {
				out.Micros, err = addInt64(out.Micros, add)
			}
		case "second", "sec":
			add, err = scaleInt64(n, 1_000_000)
			if err == nil {
				out.Micros, err = addInt64(out.Micros, add)
			}
		case "millisecond", "m":
			if strings.HasPrefix(strings.ToLower(fields[k]), "milli") || strings.ToLower(fields[k]) == "ms" {
				add, err = scaleInt64(n, 1_000)
				if err == nil {
					out.Micros, err = addInt64(out.Micros, add)
				}
			} else {
				return Interval{}, fmt.Errorf("qt: unknown interval unit %q in %q", fields[k], s)
			}
		case "microsecond", "u":
			if strings.HasPrefix(strings.ToLower(fields[k]), "micro") || strings.ToLower(fields[k]) == "us" {
				out.Micros, err = addInt64(out.Micros, n)
			} else {
				return Interval{}, fmt.Errorf("qt: unknown interval unit %q in %q", fields[k], s)
			}
		default:
			return Interval{}, fmt.Errorf("qt: unknown interval unit %q in %q", fields[k], s)
		}
		if err != nil {
			return Interval{}, fmt.Errorf("%w in %q", errIntervalRange, s)
		}
	}
	var err error
	if out.Months, err = intervalInt32(months); err != nil {
		return Interval{}, fmt.Errorf("%w in %q", errIntervalRange, s)
	}
	if out.Days, err = intervalInt32(days); err != nil {
		return Interval{}, fmt.Errorf("%w in %q", errIntervalRange, s)
	}
	return out, nil
}

func parseClock(f string) (int64, error) {
	if f == "" {
		return 0, fmt.Errorf("qt: bad interval time %q", f)
	}
	orig := f
	sign := int64(1)
	switch f[0] {
	case '-':
		sign, f = -1, f[1:]
	case '+':
		f = f[1:]
	}
	parts := strings.Split(f, ":")
	if len(parts) != 3 {
		return 0, fmt.Errorf("qt: bad interval time %q", orig)
	}
	if !isUnsignedDigits(parts[0]) || !isUnsignedDigits(parts[1]) || parts[2] == "" || parts[2][0] < '0' || parts[2][0] > '9' {
		return 0, fmt.Errorf("qt: bad interval time %q", orig)
	}
	h, err1 := strconv.ParseInt(parts[0], 10, 64)
	m, err2 := strconv.ParseInt(parts[1], 10, 64)
	// PostgreSQL parses the seconds integer and the fractional part
	// separately, rounding the fraction with rint (ties-to-even). Rounding
	// the whole seconds value instead would let binary representation shift
	// a tie (01.0000015s must give 1000002 microseconds, not 1000001).
	secIntStr, fracStr, hasFrac := strings.Cut(parts[2], ".")
	secInt, err3 := strconv.ParseInt(secIntStr, 10, 64)
	var frac float64
	if err3 == nil && hasFrac && fracStr != "" {
		if !isUnsignedDigits(fracStr) {
			err3 = strconv.ErrSyntax
		} else {
			frac, err3 = strconv.ParseFloat("."+fracStr, 64)
		}
	}
	if err1 != nil || err2 != nil || err3 != nil || h < 0 || m < 0 || m > 59 || secInt < 0 || secInt >= 60 {
		return 0, fmt.Errorf("qt: bad interval time %q", orig)
	}
	fracUs, err := intervalFloat(frac, 1e6, true)
	if err != nil || fracUs < 0 {
		return 0, fmt.Errorf("%w in %q", errIntervalRange, orig)
	}
	maxMag := uint64(math.MaxInt64)
	if sign < 0 {
		maxMag = uint64(math.MaxInt64) + 1
	}
	uh := uint64(h)
	if uh > maxMag/3600_000_000 {
		return 0, fmt.Errorf("%w in %q", errIntervalRange, orig)
	}
	mag := uh * 3600_000_000
	mus := uint64(m) * 60_000_000
	if mus > maxMag-mag {
		return 0, fmt.Errorf("%w in %q", errIntervalRange, orig)
	}
	mag += mus
	sus := uint64(secInt)*1_000_000 + uint64(fracUs)
	if sus > maxMag-mag {
		return 0, fmt.Errorf("%w in %q", errIntervalRange, orig)
	}
	mag += sus
	if sign < 0 {
		if mag == uint64(math.MaxInt64)+1 {
			return math.MinInt64, nil
		}
		return -int64(mag), nil
	}
	return int64(mag), nil
}

func isUnsignedDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func addISOInt(num string, scale int64) (int64, bool, error) {
	if strings.ContainsAny(num, ".eE") {
		return 0, false, nil
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil {
		return 0, false, errIntervalRange
	}
	scaled, err := scaleInt64(n, scale)
	return scaled, true, err
}

// addDaysFloat adds a fractional day count (directly, or the spillover of a
// fractional week/month): whole days to days, and the fraction to
// microseconds. PostgreSQL's AdjustFractDays uses the same trunc-then-
// round-up-only-past-0.5 rule as the ISO time components (isoFracMicros),
// not ties-to-even as fractional years do — a fractional day landing exactly
// on a half microsecond therefore rounds toward zero (1µs, not 2µs).
func addDaysFloat(days, micros *int64, f float64) error {
	whole, frac := math.Modf(f)
	d, err := intervalFloat(whole, 1, false)
	if err != nil {
		return err
	}
	*days, err = addInt64(*days, d)
	if err != nil || frac == 0 {
		return err
	}
	*micros, err = addInt64(*micros, isoFracMicros(frac, 86400e6))
	return err
}

func parseISOInterval(s string) (Interval, error) {
	var out Interval
	var months, days int64
	inTime := false
	hadUnit := false
	hadTimeUnit := false
	num := ""
	for _, r := range s[1:] {
		switch {
		case r == 'T':
			if inTime || num != "" {
				return Interval{}, fmt.Errorf("qt: bad ISO interval %q", s)
			}
			inTime = true
		case r >= '0' && r <= '9' || r == '.' || r == '-':
			num += string(r)
		default:
			f, err := strconv.ParseFloat(num, 64)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				return Interval{}, fmt.Errorf("qt: bad ISO interval %q", s)
			}
			rawNum := num
			num = ""
			hadUnit = true
			if inTime {
				hadTimeUnit = true
			}
			var add int64
			switch {
			case r == 'Y' && !inTime:
				// PostgreSQL rounds fractional years x12 to whole months
				// (rint, ties-to-even): P0.05Y is 0.6 months, i.e. 1 month,
				// and P0.55Y is 7 months with no day spillover.
				add, err = intervalFloat(f, 12, true)
				if err == nil {
					months, err = addInt64(months, add)
				}
			case r == 'M' && !inTime:
				whole, frac := math.Modf(f)
				add, err = intervalFloat(whole, 1, false)
				if err == nil {
					months, err = addInt64(months, add)
				}
				if err == nil && frac != 0 {
					err = addDaysFloat(&days, &out.Micros, frac*30)
				}
			case r == 'W' && !inTime:
				err = addDaysFloat(&days, &out.Micros, f*7)
			case r == 'D' && !inTime:
				err = addDaysFloat(&days, &out.Micros, f)
			case r == 'H' && inTime:
				var exact bool
				if add, exact, err = addISOInt(rawNum, 3600_000_000); !exact {
					add, err = intervalISOTime(f, 3600_000_000)
				}
				if err == nil {
					out.Micros, err = addInt64(out.Micros, add)
				}
			case r == 'M' && inTime:
				var exact bool
				if add, exact, err = addISOInt(rawNum, 60_000_000); !exact {
					add, err = intervalISOTime(f, 60_000_000)
				}
				if err == nil {
					out.Micros, err = addInt64(out.Micros, add)
				}
			case r == 'S' && inTime:
				var exact bool
				if add, exact, err = addISOInt(rawNum, 1_000_000); !exact {
					add, err = intervalISOTime(f, 1_000_000)
				}
				if err == nil {
					out.Micros, err = addInt64(out.Micros, add)
				}
			default:
				return Interval{}, fmt.Errorf("qt: bad ISO interval %q", s)
			}
			if err != nil {
				return Interval{}, fmt.Errorf("%w in %q", errIntervalRange, s)
			}
		}
	}
	if !hadUnit || (inTime && !hadTimeUnit) || num != "" {
		return Interval{}, fmt.Errorf("qt: bad ISO interval %q", s)
	}
	var err error
	if out.Months, err = intervalInt32(months); err != nil {
		return Interval{}, fmt.Errorf("%w in %q", errIntervalRange, s)
	}
	if out.Days, err = intervalInt32(days); err != nil {
		return Interval{}, fmt.Errorf("%w in %q", errIntervalRange, s)
	}
	return out, nil
}
