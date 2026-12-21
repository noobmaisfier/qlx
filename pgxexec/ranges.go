package pgxexec

import (
	"context"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noobmaisfier/qlx/qt"
)

var (
	registeredRangeMapsMu sync.Mutex
	registeredRangeMaps   = map[weak.Pointer[pgtype.Map]]struct{}{}
)

// RegisterRangeTypes teaches a pgx type map to encode and decode qt.Range[T]
// and qt.Multirange[T] for every standard range and multirange type the map
// knows (int4range, tstzrange, daterange, ...). It is idempotent per map. Custom
// range types defined
// in the database are registered (with wrapped codecs) by LoadTypes; a
// custom codec registered by hand keeps its own codec unless LoadTypes
// wraps it on an already-registered OID. It rides on pgx's own RangeCodec:
// the element bounds are scanned
// and encoded by the element type's codec, so T can be anything pgx handles
// (int32, int64, time.Time, qt.Numeric through its codec, ...).
//
// Use it when you build connections:
//
//	cfg.AfterConnect = pgxexec.AfterConnect
//
// Written from pgx v5's documented RangeScanner/RangeValuer and
// MultirangeSetter/Getter interfaces; the scan/encode tests in this package
// cover both formats, including qt.Null forms.
func RegisterRangeTypes(m *pgtype.Map) {
	if m == nil {
		return
	}
	wp := weak.Make(m)
	registeredRangeMapsMu.Lock()
	if _, ok := registeredRangeMaps[wp]; ok {
		registeredRangeMapsMu.Unlock()
		return
	}
	for k := range registeredRangeMaps {
		if k.Value() == nil {
			delete(registeredRangeMaps, k)
		}
	}
	registeredRangeMaps[wp] = struct{}{}
	registeredRangeMapsMu.Unlock()

	registerCatalogTypes(m)
	registerRangeCodecs(m)
	m.TryWrapEncodePlanFuncs = append([]pgtype.TryWrapEncodePlanFunc{
		tryWrapRangeEncode,
		tryWrapMultirangeEncode,
		tryWrapIntervalEncode,
		tryWrapTimestamptzEncode,
		tryWrapDateEncode,
		tryWrapLocalTimeEncode,
		tryWrapNumericEncode,
		tryWrapMultiDimSliceEncode,
	}, m.TryWrapEncodePlanFuncs...)
	m.TryWrapEncodePlanFuncs = append(m.TryWrapEncodePlanFuncs, tryWrapArrayLiteral, tryWrapMultiDimArrayLiteral) // last resort: text form, for the simple protocol
	m.TryWrapScanPlanFuncs = append([]pgtype.TryWrapScanPlanFunc{tryWrapRangeScan, tryWrapMultirangeScan, tryWrapArrayGuard}, m.TryWrapScanPlanFuncs...)
}

// AfterConnect is a pgxpool.Config.AfterConnect hook. On each new connection it
// registers the range types (RegisterRangeTypes) and loads the database's
// enums, domains and extension types with their arrays (LoadTypes), so arrays
// of those can be scanned and written.
func AfterConnect(ctx context.Context, c *pgx.Conn) error {
	RegisterRangeTypes(c.TypeMap())
	return LoadTypes(ctx, c)
}

// ---- intervals ----

// intervalValuer adapts a qt.Interval for encoding (pgtype.IntervalValuer).
// Without it pgx treats the struct as something else in the binary protocol
// and writes only the Days field: months and microseconds would be lost
// without an error.
type intervalValuer struct{ v qt.Interval }

func (a intervalValuer) IntervalValue() (pgtype.Interval, error) {
	return pgtype.Interval{Months: a.v.Months, Days: a.v.Days, Microseconds: a.v.Micros, Valid: true}, nil
}

type intervalEncodePlan struct{ next pgtype.EncodePlan }

func (p *intervalEncodePlan) SetNext(n pgtype.EncodePlan) { p.next = n }
func (p *intervalEncodePlan) Encode(value any, buf []byte) ([]byte, error) {
	if inner, valid, isNull := unwrapNullEncode(value); isNull {
		if !valid {
			// SQL NULL: a nil return is the null signal array framing
			// checks for (an empty buffer would be a zero-length value).
			return nil, nil
		}
		v, ok := inner.(qt.Interval)
		if !ok {
			return nil, fmt.Errorf("pgxexec: cannot encode %T as qt.Interval", value)
		}
		return p.next.Encode(intervalValuer{v}, buf)
	}
	v, ok := value.(qt.Interval)
	if !ok {
		return nil, fmt.Errorf("pgxexec: cannot encode %T as qt.Interval", value)
	}
	return p.next.Encode(intervalValuer{v}, buf)
}

func nullElemType(value any) (reflect.Type, bool) {
	t := reflect.TypeOf(value)
	if t == nil {
		return nil, false
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return nullVType(t)
}

func tryWrapIntervalEncode(value any) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
	if v, ok := value.(qt.Interval); ok {
		return &intervalEncodePlan{}, intervalValuer{v}, true
	}
	// A qt.Null[qt.Interval] (valid or not): claim it here, since the
	// standard interval codec has no plan for the Null wrapper in binary.
	// Guard on the exact element type so an unset qt.Null[U] (U != qt.Interval)
	// never poisons pgx's encode plan cache for that type.
	if vt, isNull := nullElemType(value); isNull && vt == reflect.TypeFor[qt.Interval]() {
		if inner, valid, ok := unwrapNullEncode(value); ok {
			if !valid {
				return &intervalEncodePlan{}, intervalValuer{}, true
			}
			if v, ok := inner.(qt.Interval); ok {
				return &intervalEncodePlan{}, intervalValuer{v}, true
			}
		}
	}
	return nil, nil, false
}

// ---- qt scalar wrappers for binary protocol / COPY ----

type qtEncodePlan[T any] struct {
	next  pgtype.EncodePlan
	adapt func(T, bool) (any, error)
	name  string
}

func (p *qtEncodePlan[T]) SetNext(n pgtype.EncodePlan) { p.next = n }

func (p *qtEncodePlan[T]) Encode(value any, buf []byte) ([]byte, error) {
	v, valid, ok := unwrapQTValue[T](value)
	if !ok {
		return nil, fmt.Errorf("pgxexec: cannot encode %T as %s", value, p.name)
	}
	if !valid {
		return nil, nil
	}
	adapted, err := p.adapt(v, true)
	if err != nil {
		return nil, err
	}
	return p.next.Encode(adapted, buf)
}

func unwrapQTValue[T any](value any) (v T, valid bool, ok bool) {
	if vt, isNull := nullElemType(value); isNull {
		if vt != reflect.TypeFor[T]() {
			return v, false, false
		}
		if inner, vld, okNull := unwrapNullEncode(value); okNull {
			if !vld {
				return v, false, true
			}
			tv, tok := inner.(T)
			return tv, true, tok
		}
		return v, false, false
	}
	if isTypedNilPointer(value) {
		if _, isPtr := value.(*T); isPtr {
			return v, false, true
		}
		return v, false, false
	}
	switch x := value.(type) {
	case T:
		return x, true, true
	case *T:
		return *x, true, true
	}
	return v, false, false
}

func tryWrapQT[T any](value any, name string, adapt func(T, bool) (any, error)) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
	v, valid, ok := unwrapQTValue[T](value)
	if !ok {
		return nil, nil, false
	}
	// Plan against a valid representative so pgtype finds the codec plan even
	// when the sample is NULL/zero.
	sample, err := adapt(v, valid)
	if err != nil {
		var zero T
		sample, _ = adapt(zero, false)
	}
	return &qtEncodePlan[T]{adapt: adapt, name: name}, sample, true
}

type timestamptzValuer struct{ v pgtype.Timestamptz }

func (a timestamptzValuer) TimestamptzValue() (pgtype.Timestamptz, error) { return a.v, nil }

func tryWrapTimestamptzEncode(value any) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
	return tryWrapQT(value, "qt.Timestamptz", func(v qt.Timestamptz, valid bool) (any, error) {
		if !valid {
			return timestamptzValuer{}, nil
		}
		switch v.Sign() {
		case 1:
			return timestamptzValuer{pgtype.Timestamptz{InfinityModifier: pgtype.Infinity, Valid: true}}, nil
		case -1:
			return timestamptzValuer{pgtype.Timestamptz{InfinityModifier: pgtype.NegativeInfinity, Valid: true}}, nil
		}
		return timestamptzValuer{pgtype.Timestamptz{Time: v.Time(), Valid: true}}, nil
	})
}

type dateValuer struct{ v pgtype.Date }

func (a dateValuer) DateValue() (pgtype.Date, error) { return a.v, nil }

func tryWrapDateEncode(value any) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
	return tryWrapQT(value, "qt.Date", func(v qt.Date, valid bool) (any, error) {
		if !valid {
			return dateValuer{}, nil
		}
		switch {
		case v == qt.DateInfinity:
			return dateValuer{pgtype.Date{InfinityModifier: pgtype.Infinity, Valid: true}}, nil
		case v == qt.DateNegInfinity:
			return dateValuer{pgtype.Date{InfinityModifier: pgtype.NegativeInfinity, Valid: true}}, nil
		}
		return dateValuer{pgtype.Date{Time: v.Time(), Valid: true}}, nil
	})
}

type localTimeValuer struct{ v pgtype.Timestamp }

func (a localTimeValuer) TimestampValue() (pgtype.Timestamp, error) { return a.v, nil }

func tryWrapLocalTimeEncode(value any) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
	return tryWrapQT(value, "qt.LocalTime", func(v qt.LocalTime, valid bool) (any, error) {
		if !valid {
			return localTimeValuer{}, nil
		}
		switch v.Sign() {
		case 1:
			return localTimeValuer{pgtype.Timestamp{InfinityModifier: pgtype.Infinity, Valid: true}}, nil
		case -1:
			return localTimeValuer{pgtype.Timestamp{InfinityModifier: pgtype.NegativeInfinity, Valid: true}}, nil
		}
		return localTimeValuer{pgtype.Timestamp{Time: time.Time(v), Valid: true}}, nil
	})
}

type numericValuer struct{ v pgtype.Numeric }

func (a numericValuer) NumericValue() (pgtype.Numeric, error) { return a.v, nil }

func tryWrapNumericEncode(value any) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
	return tryWrapQT(value, "qt.Numeric", func(v qt.Numeric, valid bool) (any, error) {
		if !valid {
			return numericValuer{}, nil
		}
		n, err := parsePGNumeric(string(v))
		if err != nil {
			return nil, err
		}
		return numericValuer{n}, nil
	})
}

func parsePGNumeric(s string) (pgtype.Numeric, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return pgtype.Numeric{}, fmt.Errorf("qt: invalid numeric %q", s)
	}
	switch strings.ToLower(s) {
	case "nan":
		return pgtype.Numeric{NaN: true, Valid: true}, nil
	case "infinity", "+infinity", "inf", "+inf":
		return pgtype.Numeric{InfinityModifier: pgtype.Infinity, Valid: true}, nil
	case "-infinity", "-inf":
		return pgtype.Numeric{InfinityModifier: pgtype.NegativeInfinity, Valid: true}, nil
	}
	orig := s
	neg := false
	switch s[0] {
	case '+':
		s = s[1:]
	case '-':
		neg = true
		s = s[1:]
	}
	mant := s
	var expDelta int64
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		mant = s[:idx]
		e, err := strconv.ParseInt(s[idx+1:], 10, 32)
		if err != nil {
			return pgtype.Numeric{}, fmt.Errorf("qt: invalid numeric %q: %w", orig, err)
		}
		expDelta = e
	}
	intPart, fracPart, hasDot := strings.Cut(mant, ".")
	if hasDot && strings.Contains(fracPart, ".") {
		return pgtype.Numeric{}, fmt.Errorf("qt: invalid numeric %q", orig)
	}
	if intPart == "" && fracPart == "" {
		return pgtype.Numeric{}, fmt.Errorf("qt: invalid numeric %q", orig)
	}
	digits := intPart + fracPart
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return pgtype.Numeric{}, fmt.Errorf("qt: invalid numeric %q", orig)
		}
	}
	bi, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		return pgtype.Numeric{}, fmt.Errorf("qt: invalid numeric %q", orig)
	}
	if neg {
		bi.Neg(bi)
	}
	exp := expDelta - int64(len(fracPart))
	if exp < math.MinInt32 || exp > math.MaxInt32 {
		return pgtype.Numeric{}, fmt.Errorf("qt: numeric exponent out of range in %q", orig)
	}
	return pgtype.Numeric{Int: bi, Exp: int32(exp), Valid: true}, nil
}

// ---- ranges ----

func boundType(has, inc bool) pgtype.BoundType {
	switch {
	case !has:
		return pgtype.Unbounded
	case inc:
		return pgtype.Inclusive
	}
	return pgtype.Exclusive
}

// validateRangeReader mirrors qt's checkRange (the validation Range.Value
// applies in the simple protocol) over the RangeReader view, so the binary
// and text-with-OID paths refuse the same states instead of reinterpreting
// them: pgx's RangeCodec turns a NULL-with-bounds into a plain NULL, an
// empty-with-bounds into 'empty', and an inclusive unbounded bound into an
// unbounded one, silently dropping the contradiction. The mirror is kept
// rather than calling Range.Value for validation: Value exists only on
// qt.Range[T] (a custom RangeReader has no Value), and it also formats the
// bounds as text, which can fail for a bound the binary codec handles fine.
func validateRangeReader(r qt.RangeReader) error {
	if r.RangeIsNull() && r.RangeIsEmpty() {
		return fmt.Errorf("qt: range is both null and empty")
	}
	lo, up := r.RangeBounds()
	li, ui := r.RangeInclusive()
	if lo == nil && li {
		return fmt.Errorf("qt: range lower bound is inclusive but unbounded")
	}
	if up == nil && ui {
		return fmt.Errorf("qt: range upper bound is inclusive but unbounded")
	}
	if (r.RangeIsNull() || r.RangeIsEmpty()) && (lo != nil || up != nil) {
		if r.RangeIsNull() {
			return fmt.Errorf("qt: range is null but has bounds")
		}
		return fmt.Errorf("qt: range is empty but has bounds")
	}
	return nil
}

// validateMultirangeReader validates every element, mirroring
// Multirange.Value (a NULL element has no form inside a multirange either).
func validateMultirangeReader(m qt.MultirangeReader) error {
	if m.MultirangeIsNull() {
		return nil
	}
	for i := range m.MultirangeLen() {
		el, ok := m.MultirangeIndex(i).(qt.RangeReader)
		if !ok {
			return fmt.Errorf("pgxexec: multirange element %d is %T, not a qt.RangeReader", i, m.MultirangeIndex(i))
		}
		if el.RangeIsNull() {
			return fmt.Errorf("qt: multirange element %d is NULL", i)
		}
		if el.RangeIsEmpty() {
			return fmt.Errorf("qt: multirange element %d is empty", i)
		}
		if err := validateRangeReader(el); err != nil {
			return fmt.Errorf("qt: multirange element %d: %w", i, err)
		}
	}
	return nil
}

const qtPkgPath = "github.com/noobmaisfier/qlx/qt"

var (
	rangeWriterType      = reflect.TypeFor[qt.RangeWriter]()
	multirangeWriterType = reflect.TypeFor[qt.MultirangeWriter]()
	rangeReaderType      = reflect.TypeFor[qt.RangeReader]()
	multirangeReaderType = reflect.TypeFor[qt.MultirangeReader]()
)

// rangeWriterTarget reports whether target is a scan target for a qt range:
// a *Range[T] (or a custom RangeWriter), or a *Null[Range[T]]. The Null case
// needs the inner check because *Null[T] carries the RangeWriter methods
// for every T, and claiming a *Null[string] here would steal a scan pgx's
// sql.Scanner path handles.
func rangeWriterTarget(target any) (qt.RangeWriter, bool) {
	w, ok := target.(qt.RangeWriter)
	if !ok {
		return nil, false
	}
	if isNullOfNonWriter(target, rangeWriterType) {
		return nil, false
	}
	return w, true
}

// multirangeWriterTarget is rangeWriterTarget for multiranges.
func multirangeWriterTarget(target any) (qt.MultirangeWriter, bool) {
	w, ok := target.(qt.MultirangeWriter)
	if !ok {
		return nil, false
	}
	if isNullOfNonWriter(target, multirangeWriterType) {
		return nil, false
	}
	return w, true
}

// nullVType returns the type of the V field of a qt.Null[T] struct type
// (the destination type behind the wrapper), or false for any other type.
// An instantiated generic's reflect Name is "Null[T]", not "Null".
func nullVType(t reflect.Type) (reflect.Type, bool) {
	if t == nil || t.Kind() != reflect.Struct || t.PkgPath() != qtPkgPath ||
		(t.Name() != "Null" && !strings.HasPrefix(t.Name(), "Null[")) {
		return nil, false
	}
	vf, ok := t.FieldByName("V")
	if !ok {
		return nil, false
	}
	return vf.Type, true
}

// isNullOfNonWriter reports whether target is a *qt.Null[T] whose *T does not
// implement the writer interface of type iface.
func isNullOfNonWriter(target any, iface reflect.Type) bool {
	t := reflect.TypeOf(target)
	if t == nil || t.Kind() != reflect.Pointer {
		return false
	}
	v, ok := nullVType(t.Elem())
	if !ok {
		return false
	}
	return !reflect.PointerTo(v).Implements(iface)
}

// ---- range/multirange codecs that reach Null[Range] scans ----
//
// *Null[Range[T]] implements sql.Scanner (through Null[T].Scan), and pgx's
// Map.PlanScan consults sql.Scanner before any TryWrapScanPlanFunc, so
// tryWrapRangeScan alone never sees it: the codec's PlanScan runs earlier
// still, which is why the standard range codecs are wrapped to claim a
// qt.RangeWriter target (a *Range, a *Null[Range], or a custom writer)
// before the embedded codec's sql.Scanner fallback can. Registering a range
// type by hand with a plain *pgtype.RangeCodec is therefore NOT enough for
// Null[Range] (or any RangeWriter that also implements sql.Scanner): the
// codec must be wrapped — database-defined ranges get that from LoadTypes,
// and RegisterRangeTypes wraps the standard ones. The trywrap functions
// still help a plain *Range[T] target (it has no sql.Scanner method, so the
// wrap is reachable), but they cannot rescue an unwrapped Null[Range] scan;
// VerifyRow refuses that plan instead of passing it (see
// unwrappedRangeSQLScannerPlan).

type qtRangeCodec struct{ *pgtype.RangeCodec }

// PlanEncode claims qt range values (a RangeReader or a qt.Null wrapping
// one) before the embedded codec's driver.Valuer fallback can take them:
// older pgx versions have no binary plan for that text form, so the claim
// cannot rely on the trywrap functions being registered on the map.
func (c qtRangeCodec) PlanEncode(m *pgtype.Map, oid uint32, format int16, value any) pgtype.EncodePlan {
	value = zeroElemOfTypedNil(value)
	if r, ok := rangeReaderOf(value); ok {
		next := c.RangeCodec.PlanEncode(m, oid, format, rangeValuer{r})
		if next == nil {
			return nil
		}
		p := &rangeEncodePlan{}
		p.SetNext(next)
		return p
	}
	return c.RangeCodec.PlanEncode(m, oid, format, value)
}

func (c qtRangeCodec) PlanScan(m *pgtype.Map, oid uint32, format int16, target any) pgtype.ScanPlan {
	if w, ok := rangeWriterTarget(target); ok {
		// Map.PlanScan never returns nil (an impossible scan is a failing
		// plan), so there is no nil branch to take here.
		p := &rangeScanPlan{}
		p.SetNext(m.PlanScan(oid, format, rangeScanner{w}))
		return p
	}
	return c.RangeCodec.PlanScan(m, oid, format, target)
}

type qtMultirangeCodec struct{ *pgtype.MultirangeCodec }

// PlanEncode claims qt multirange values (a MultirangeReader or a
// qt.Null wrapping one); see qtRangeCodec.PlanEncode.
func (c qtMultirangeCodec) PlanEncode(m *pgtype.Map, oid uint32, format int16, value any) pgtype.EncodePlan {
	value = zeroElemOfTypedNil(value)
	if mr, ok := multirangeReaderOf(value); ok {
		next := c.MultirangeCodec.PlanEncode(m, oid, format, multirangeGetter{m: mr})
		if next == nil {
			return nil
		}
		p := &multirangeEncodePlan{}
		p.SetNext(next)
		return p
	}
	return c.MultirangeCodec.PlanEncode(m, oid, format, value)
}

func (c qtMultirangeCodec) PlanScan(m *pgtype.Map, oid uint32, format int16, target any) pgtype.ScanPlan {
	if w, ok := multirangeWriterTarget(target); ok {
		p := &multirangeScanPlan{}
		p.SetNext(m.PlanScan(oid, format, multirangeSetter{w}))
		return p
	}
	return c.MultirangeCodec.PlanScan(m, oid, format, target)
}

// unwrappedRangeSQLScannerPlan reports whether plan is pgx's
// scanPlanCodecSQLScanner for a range/multirange writer target: the plan an
// unwrapped codec produces for a *Null[Range] (a sql.Scanner pgx consults
// before the trywrap functions), which would scan through Null.Scan and fail
// or misread instead of filling the range. VerifyRow refuses it; a wrapped
// codec never yields it (its plan wraps the rangeScanner adapter instead).
func unwrappedRangeSQLScannerPlan(plan pgtype.ScanPlan, target any) bool {
	if plan == nil {
		return false
	}
	switch reflect.TypeOf(plan).String() {
	case "*pgtype.scanPlanCodecSQLScanner", "*pgtype.scanPlanSQLScanner":
	default:
		return false
	}
	if _, ok := rangeWriterTarget(target); ok {
		return true
	}
	_, ok := multirangeWriterTarget(target)
	return ok
}

// unwrappedRangeArrayTarget reports whether target holds qt.Null[Range|
// Multirange] elements — a slice, nested slices, pgtype.Array[T], or
// pointers to any of those — over an array OID whose *effective* element
// codec (the one the map resolves for the element OID) is a plain
// (unwrapped) pgx range codec: the array form of the
// unwrappedRangeSQLScannerPlan hole, which the top-level plan shape
// alone cannot reveal. The array codec's ElementType snapshot is NOT
// consulted: standard range arrays keep pgx's default snapshot even
// after the element codec is wrapped, and at runtime the wrapped
// effective codec is what scans the elements (the snapshot codec
// declines qt targets and pgx falls back to the map).
func unwrappedRangeArrayTarget(m *pgtype.Map, oid uint32, target any) bool {
	dt, ok := m.TypeForOID(oid)
	if !ok {
		return false
	}
	ac, ok := dt.Codec.(*pgtype.ArrayCodec)
	if !ok || ac.ElementType.OID == 0 {
		return false
	}
	edt, ok := m.TypeForOID(ac.ElementType.OID)
	if !ok {
		return false
	}
	switch edt.Codec.(type) {
	case *pgtype.RangeCodec, *pgtype.MultirangeCodec:
	default:
		return false
	}
	tt := reflect.TypeOf(target)
	if tt == nil || tt.Kind() != reflect.Pointer {
		return false
	}
	elem := arrayElemType(tt.Elem())
	if elem == nil {
		return false
	}
	if _, isNull := nullVType(elem); !isNull {
		return false
	}
	sample := reflect.New(elem).Interface()
	if _, ok := rangeWriterTarget(sample); ok {
		return true
	}
	_, ok = multirangeWriterTarget(sample)
	return ok
}

// arrayElemType peels slice/array layers, pointers, and pgtype.Array[T]
// (whose Elements field carries T) down to the element type. It returns
// nil when the type is not one of those containers at all, so a scalar
// target is never mistaken for an array of itself.
func arrayElemType(t reflect.Type) reflect.Type {
	peeled := false
	for {
		switch {
		case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
			t = t.Elem()
			peeled = true
		case t.Kind() == reflect.Pointer:
			t = t.Elem()
			peeled = true
		case isPGXArrayType(t):
			f, ok := t.FieldByName("Elements")
			if !ok || f.Type.Kind() != reflect.Slice {
				return nil
			}
			t = f.Type.Elem()
			peeled = true
		default:
			if peeled {
				return t
			}
			return nil
		}
	}
}

func isPGXArrayType(t reflect.Type) bool {
	return t.Kind() == reflect.Struct &&
		t.PkgPath() == "github.com/jackc/pgx/v5/pgtype" &&
		strings.HasPrefix(t.Name(), "Array")
}

// standardRangeOIDs and standardMultirangeOIDs are the range types pgx
// registers by default; their codecs are wrapped above.
var (
	standardRangeOIDs = []uint32{
		pgtype.DaterangeOID, pgtype.Int4rangeOID, pgtype.Int8rangeOID,
		pgtype.NumrangeOID, pgtype.TsrangeOID, pgtype.TstzrangeOID,
	}
	standardMultirangeOIDs = []uint32{
		pgtype.DatemultirangeOID, pgtype.Int4multirangeOID, pgtype.Int8multirangeOID,
		pgtype.NummultirangeOID, pgtype.TsmultirangeOID, pgtype.TstzmultirangeOID,
	}
)

// registerRangeCodecs wraps the codecs of the standard range and multirange
// types already known to m (pgx registers them by default). A type already
// wrapped, or carrying a user-supplied codec, is left alone.
func registerRangeCodecs(m *pgtype.Map) {
	for _, oid := range standardRangeOIDs {
		wrapRangeCodec(m, oid)
	}
	for _, oid := range standardMultirangeOIDs {
		wrapRangeCodec(m, oid)
	}
}

// wrapRangeCodec replaces the plain pgx range/multirange codec registered
// for oid with its qt-wrapping counterpart, so *qt.Null[Range[T]] scans
// reach the RangeWriter delegation instead of the sql.Scanner fallback
// pgx consults first. Already-wrapped types and user-supplied codecs are
// left alone. It is a no-op for an unknown OID.
func wrapRangeCodec(m *pgtype.Map, oid uint32) {
	dt, ok := m.TypeForOID(oid)
	if !ok {
		return
	}
	switch c := dt.Codec.(type) {
	case qtRangeCodec, qtMultirangeCodec:
		// already wrapped
	case *pgtype.RangeCodec:
		m.RegisterType(&pgtype.Type{Name: dt.Name, OID: oid, Codec: qtRangeCodec{c}})
	case *pgtype.MultirangeCodec:
		m.RegisterType(&pgtype.Type{Name: dt.Name, OID: oid, Codec: qtMultirangeCodec{c}})
	}
}

// rangeValuer adapts a qt range for encoding (pgtype.RangeValuer).
type rangeValuer struct{ r qt.RangeReader }

func (a rangeValuer) IsNull() bool { return a.r.RangeIsNull() }
func (a rangeValuer) BoundTypes() (lower, upper pgtype.BoundType) {
	if a.r.RangeIsEmpty() {
		return pgtype.Empty, pgtype.Empty
	}
	lo, up := a.r.RangeBounds()
	li, ui := a.r.RangeInclusive()
	return boundType(lo != nil, li), boundType(up != nil, ui)
}
func (a rangeValuer) Bounds() (lower, upper any) { return a.r.RangeBounds() }

// rangeScanner adapts a *qt.Range for decoding (pgtype.RangeScanner).
type rangeScanner struct{ w qt.RangeWriter }

func (a rangeScanner) ScanNull() error                { a.w.RangeSetNull(); return nil }
func (a rangeScanner) ScanBounds() (lower, upper any) { return a.w.RangeScanTargets() }
func (a rangeScanner) SetBoundTypes(lower, upper pgtype.BoundType) error {
	if lower == pgtype.Empty || upper == pgtype.Empty {
		a.w.RangeSet(false, false, false, false, true)
		return nil
	}
	a.w.RangeSet(lower != pgtype.Unbounded, upper != pgtype.Unbounded,
		lower == pgtype.Inclusive, upper == pgtype.Inclusive, false)
	return nil
}

type rangeEncodePlan struct{ next pgtype.EncodePlan }

func (p *rangeEncodePlan) SetNext(n pgtype.EncodePlan) { p.next = n }

// nullRangeReader is the RangeReader of an unset qt.Null[Range[T]]: a
// NULL range, which the codec encodes as SQL NULL.
type nullRangeReader struct{}

func (nullRangeReader) RangeIsNull() bool            { return true }
func (nullRangeReader) RangeIsEmpty() bool           { return false }
func (nullRangeReader) RangeBounds() (any, any)      { return nil, nil }
func (nullRangeReader) RangeInclusive() (bool, bool) { return false, false }

// unwrapNullEncode unwraps a qt.Null[T] encode value (or a pointer to
// one): inner is the V field when Valid, ok reports the value was a
// Null wrapper at all, and valid=false means SQL NULL. It exists
// because qt.Null[Range[T]] is not a RangeReader, and older pgx
// versions have no binary encode plan for the text form its
// driver.Valuer produces — the wrap must claim it directly instead.
func unwrapNullEncode(value any) (inner any, valid bool, ok bool) {
	if value == nil {
		return nil, false, false
	}
	rv := reflect.ValueOf(value)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			_, isNull := nullVType(rv.Type().Elem())
			return nil, false, isNull
		}
		rv = rv.Elem()
	}
	if _, isNull := nullVType(rv.Type()); !isNull {
		return nil, false, false
	}
	if !rv.FieldByName("Valid").Bool() {
		return nil, false, true
	}
	vf := rv.FieldByName("V")
	if vf.Kind() == reflect.Pointer && vf.IsNil() {
		// A Valid Null holding a nil *Range: treat it as SQL NULL rather
		// than panicking inside the range's own methods.
		return nil, false, true
	}
	return vf.Interface(), true, true
}

// isTypedNilPointer reports whether value is a typed nil pointer. A nil
// *Range/*Multirange (an array element sample, or a nil slice element)
// still satisfies the reader interfaces through its value-receiver
// methods, and calling them panics; as an encode value it means SQL NULL.
func isTypedNilPointer(value any) bool {
	if value == nil {
		return false
	}
	rv := reflect.ValueOf(value)
	return rv.Kind() == reflect.Pointer && rv.IsNil()
}

// zeroElemOfTypedNil replaces a typed nil pointer with the zero value of
// its element type, for codec planning only: planning an array element
// codec from a *Multirange[T] sample must see a MultirangeIndexType of
// Range[T], which a nil pointer cannot answer. Encode paths never use
// the replacement — they re-derive the reader from the actual value.
func zeroElemOfTypedNil(value any) any {
	if isTypedNilPointer(value) {
		return reflect.New(reflect.TypeOf(value).Elem()).Elem().Interface()
	}
	return value
}

// isNullOfReader reports whether t (or *t) is a qt.Null[V] whose V
// implements reader interface iface.
func isNullOfReader(value any, iface reflect.Type) bool {
	t := reflect.TypeOf(value)
	if t == nil {
		return false
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	v, ok := nullVType(t)
	return ok && v.Implements(iface)
}

func rangeReaderOf(value any) (qt.RangeReader, bool) {
	if isTypedNilPointer(value) {
		if _, ok := value.(qt.RangeReader); ok {
			return nullRangeReader{}, true
		}
		if isNullOfReader(value, rangeReaderType) {
			return nullRangeReader{}, true
		}
		return nil, false
	}
	if r, ok := value.(qt.RangeReader); ok {
		return r, true
	}
	if !isNullOfReader(value, rangeReaderType) {
		return nil, false
	}
	inner, valid, isNull := unwrapNullEncode(value)
	if !isNull {
		return nil, false
	}
	if !valid {
		return nullRangeReader{}, true
	}
	r, ok := inner.(qt.RangeReader)
	return r, ok
}

func (p *rangeEncodePlan) Encode(value any, buf []byte) ([]byte, error) {
	r, ok := rangeReaderOf(value)
	if !ok {
		return nil, fmt.Errorf("pgxexec: cannot encode %T as qt.RangeReader", value)
	}
	if err := validateRangeReader(r); err != nil {
		return nil, err
	}
	return p.next.Encode(rangeValuer{r: r}, buf)
}

func tryWrapRangeEncode(value any) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
	if r, ok := rangeReaderOf(value); ok {
		return &rangeEncodePlan{}, rangeValuer{r}, true
	}
	return nil, nil, false
}

type rangeScanPlan struct{ next pgtype.ScanPlan }

func (p *rangeScanPlan) SetNext(n pgtype.ScanPlan) { p.next = n }
func (p *rangeScanPlan) nextPlan() pgtype.ScanPlan { return p.next }
func (p *rangeScanPlan) Scan(src []byte, target any) error {
	w, ok := target.(qt.RangeWriter)
	if !ok {
		return fmt.Errorf("pgxexec: cannot scan a range into %T, not a qt.RangeWriter", target)
	}
	return p.next.Scan(src, rangeScanner{w})
}

func tryWrapRangeScan(target any) (pgtype.WrappedScanPlanNextSetter, any, bool) {
	if w, ok := rangeWriterTarget(target); ok {
		return &rangeScanPlan{}, rangeScanner{w}, true
	}
	return nil, nil, false
}

// ---- multiranges ----

// multirangeGetter adapts a qt multirange for encoding (pgtype.MultirangeGetter).
type multirangeGetter struct{ m qt.MultirangeReader }

func (a multirangeGetter) IsNull() bool    { return a.m.MultirangeIsNull() }
func (a multirangeGetter) Len() int        { return a.m.MultirangeLen() }
func (a multirangeGetter) Index(i int) any { return a.m.MultirangeIndex(i) }
func (a multirangeGetter) IndexType() any  { return a.m.MultirangeIndexType() }

// multirangeSetter adapts a *qt.Multirange for decoding (pgtype.MultirangeSetter).
type multirangeSetter struct{ m qt.MultirangeWriter }

func (a multirangeSetter) ScanNull() error     { a.m.MultirangeSetNull(); return nil }
func (a multirangeSetter) SetLen(n int) error  { a.m.MultirangeSetLen(n); return nil }
func (a multirangeSetter) ScanIndex(i int) any { return a.m.MultirangeScanIndex(i) }
func (a multirangeSetter) ScanIndexType() any  { return a.m.MultirangeScanIndexType() }

type multirangeEncodePlan struct{ next pgtype.EncodePlan }

func (p *multirangeEncodePlan) SetNext(n pgtype.EncodePlan) { p.next = n }

// nullMultirangeReader is the MultirangeReader of an unset
// qt.Null[Multirange[T]]: a NULL multirange. IndexType only feeds codec
// planning (a NULL encodes no elements), so any RangeReader will do.
type nullMultirangeReader struct{}

func (nullMultirangeReader) MultirangeIsNull() bool   { return true }
func (nullMultirangeReader) MultirangeLen() int       { return 0 }
func (nullMultirangeReader) MultirangeIndex(int) any  { return nil }
func (nullMultirangeReader) MultirangeIndexType() any { return qt.Range[int64]{} }

func multirangeReaderOf(value any) (qt.MultirangeReader, bool) {
	if isTypedNilPointer(value) {
		if _, ok := value.(qt.MultirangeReader); ok {
			return nullMultirangeReader{}, true
		}
		if isNullOfReader(value, multirangeReaderType) {
			return nullMultirangeReader{}, true
		}
		return nil, false
	}
	if m, ok := value.(qt.MultirangeReader); ok {
		return m, true
	}
	if !isNullOfReader(value, multirangeReaderType) {
		return nil, false
	}
	inner, valid, isNull := unwrapNullEncode(value)
	if !isNull {
		return nil, false
	}
	if !valid {
		return nullMultirangeReader{}, true
	}
	m, ok := inner.(qt.MultirangeReader)
	return m, ok
}

func (p *multirangeEncodePlan) Encode(value any, buf []byte) ([]byte, error) {
	m, ok := multirangeReaderOf(value)
	if !ok {
		return nil, fmt.Errorf("pgxexec: cannot encode %T as qt.MultirangeReader", value)
	}
	if err := validateMultirangeReader(m); err != nil {
		return nil, err
	}
	return p.next.Encode(multirangeGetter{m: m}, buf)
}

func tryWrapMultirangeEncode(value any) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
	if m, ok := multirangeReaderOf(value); ok {
		return &multirangeEncodePlan{}, multirangeGetter{m}, true
	}
	return nil, nil, false
}

type multirangeScanPlan struct{ next pgtype.ScanPlan }

func (p *multirangeScanPlan) SetNext(n pgtype.ScanPlan) { p.next = n }
func (p *multirangeScanPlan) nextPlan() pgtype.ScanPlan { return p.next }
func (p *multirangeScanPlan) Scan(src []byte, target any) error {
	w, ok := target.(qt.MultirangeWriter)
	if !ok {
		return fmt.Errorf("pgxexec: cannot scan a multirange into %T, not a qt.MultirangeWriter", target)
	}
	return p.next.Scan(src, multirangeSetter{w})
}

func tryWrapMultirangeScan(target any) (pgtype.WrappedScanPlanNextSetter, any, bool) {
	if w, ok := multirangeWriterTarget(target); ok {
		return &multirangeScanPlan{}, multirangeSetter{w}, true
	}
	return nil, nil, false
}
