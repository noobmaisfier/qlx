package qlx

import (
	"encoding/hex"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/noobmaisfier/qlx/qt"
)

// Inline arguments.
//
// PostgreSQL accepts $n placeholders in few utility statements, and COPY is
// not one of them. For COPY (query) and COPY ... FROM ... WHERE, InlineArgs
// writes each argument into the SQL text instead. That is only safe because
// the text of a literal is made from the typed value alone, and because the
// accepted set is small enough to check:
//
//   - integers, bools and finite or NaN/Infinity floats: formatted from the
//     number, nothing else can appear;
//   - time.Time: formatted in UTC from its fields;
//   - [16]byte (uuid) and []byte: formatted as hex;
//   - strings: only printable ASCII without a quote or a backslash, as for the
//     other literals the renderer writes (the string is refused, not escaped);
//   - NULL (nil, an unset qt.Null);
//   - slices of the above, as ARRAY[...] (a slice with no element is refused).
//
// Anything else, and an argument bound later through a Binding, is an
// ErrParams error that names the type.

// inlineLiteral returns the SQL text of v, or an error.
func inlineLiteral(v any) (string, error) {
	if err := domainErr(v); err != nil {
		return "", err
	}
	if v == nil {
		return "NULL", nil
	}
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return "NULL", nil
		}
	}
	switch x := v.(type) {
	case qt.Date:
		if x.IsInfinite() {
			return "'" + x.String() + "'::date", nil
		}
		t := x.Time()
		if t.Year() < 1 {
			return "", fmt.Errorf("%w: a date before year 1 cannot be written as a literal", ErrParams)
		}
		return "'" + t.Format("2006-01-02") + "'::date", nil
	case qt.Null[qt.Date]:
		if !x.Valid {
			return "NULL", nil
		}
		return inlineLiteral(x.V)
	case qt.Timestamptz:
		if x.IsInfinite() {
			return "'" + x.String() + "'::timestamptz", nil
		}
		return inlineLiteral(x.Time())
	case qt.Null[qt.Timestamptz]:
		if !x.Valid {
			return "NULL", nil
		}
		return inlineLiteral(x.V)
	case qt.LocalTime:
		if x == qt.LocalTimeInfinity {
			return "'infinity'::timestamp", nil
		}
		if x == qt.LocalTimeNegInfinity {
			return "'-infinity'::timestamp", nil
		}
		t := time.Time(x)
		if t.Year() < 1 {
			return "", fmt.Errorf("%w: a time before year 1 cannot be written as a literal", ErrParams)
		}
		return "'" + t.Format("2006-01-02T15:04:05.999999999") + "'::timestamp", nil
	case qt.Null[qt.LocalTime]:
		if !x.Valid {
			return "NULL", nil
		}
		return inlineLiteral(x.V)
	}
	v = normalizeArg(v)
	if v == nil {
		return "NULL", nil
	}
	if x, ok := v.(time.Time); ok {
		x = x.UTC()
		if x.Year() < 1 { // Go counts a year 0 and negative years; PostgreSQL writes BC dates differently
			return "", fmt.Errorf("%w: a time before year 1 cannot be written as a literal", ErrParams)
		}
		return "'" + x.Format("2006-01-02T15:04:05.999999999Z") + "'::timestamptz", nil
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Array && rv.Len() == 16 && rv.Type().Elem().Kind() == reflect.Uint8 {
		var b [16]byte
		reflect.Copy(reflect.ValueOf(b[:]), rv)
		h := hex.EncodeToString(b[:])
		return "'" + h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:] + "'::uuid", nil
	}
	if rv.Kind() == reflect.Slice && rv.Type().Elem().Kind() == reflect.Uint8 {
		if rv.IsNil() {
			// A nil []byte is NULL, as it is when bound as a parameter;
			// only a non-nil empty slice is the empty bytea.
			return "NULL", nil
		}
		// decode(..., 'hex') has no backslash, which a string with
		// standard_conforming_strings off would read as an escape
		return "decode('" + hex.EncodeToString(rv.Bytes()) + "', 'hex')", nil
	}
	switch rv.Kind() {
	case reflect.Bool:
		if rv.Bool() {
			return "TRUE", nil
		}
		return "FALSE", nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return parenNeg(strconv.FormatInt(rv.Int(), 10)), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(rv.Uint(), 10), nil
	case reflect.Float32, reflect.Float64:
		f := rv.Float()
		bits, cast := 64, "::float8"
		if rv.Kind() == reflect.Float32 {
			bits, cast = 32, "::float4"
		}
		switch {
		case math.IsNaN(f):
			return "'NaN'" + cast, nil
		case math.IsInf(f, 1):
			return "'Infinity'" + cast, nil
		case math.IsInf(f, -1):
			return "'-Infinity'" + cast, nil
		}
		if f == 0 && math.Signbit(f) { // (-0)::float8 would be an integer 0, which has no sign
			return "'-0'" + cast, nil
		}
		return parenNeg(strconv.FormatFloat(f, 'g', -1, bits)) + cast, nil
	case reflect.String:
		s := rv.String()
		if !safeLit.MatchString(s) || strings.ContainsAny(s, `'\`) {
			return "", fmt.Errorf("%w: the string %q cannot be written as a literal (printable ASCII without quote or backslash only)", ErrParams, s)
		}
		return "'" + s + "'", nil
	case reflect.Slice, reflect.Array:
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			// A nil slice of any element type is SQL NULL, as a nil
			// []byte already is above; only a non-nil empty slice is
			// the empty array (refused below).
			return "NULL", nil
		}
		if rv.Len() == 0 {
			return "", fmt.Errorf("%w: an empty array cannot be written as a literal", ErrParams)
		}
		parts := make([]string, rv.Len())
		for i := range parts {
			p, err := inlineLiteral(rv.Index(i).Interface())
			if err != nil {
				return "", err
			}
			parts[i] = p
		}
		return "ARRAY[" + strings.Join(parts, ", ") + "]", nil
	}
	return "", fmt.Errorf("%w: a value of type %T cannot be written as a literal", ErrParams, v)
}

func parenNeg(s string) string {
	if strings.HasPrefix(s, "-") {
		return "(" + s + ")"
	}
	return s
}

func inlineAlreadyCast(v any) bool {
	switch x := v.(type) {
	case qt.Date, qt.Timestamptz, qt.LocalTime:
		return true
	case qt.Null[qt.Date]:
		return x.Valid
	case qt.Null[qt.Timestamptz]:
		return x.Valid
	case qt.Null[qt.LocalTime]:
		return x.Valid
	}
	v = normalizeArg(v)
	if v == nil {
		return true
	}
	if _, ok := v.(time.Time); ok {
		return true
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Array && rv.Len() == 16 && rv.Type().Elem().Kind() == reflect.Uint8 {
		return true
	}
	return rv.Kind() == reflect.Float32 || rv.Kind() == reflect.Float64
}
