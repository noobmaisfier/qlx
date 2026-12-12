package pgxexec

import (
	"context"
	"fmt"
	"reflect"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noobmaisfier/qlx/qt"
)

// RegisterRangeTypes teaches a pgx type map to encode and decode qt.Range[T]
// and qt.Multirange[T] for every standard range and multirange type the map
// knows (int4range, tstzrange, daterange, ...). Custom range types defined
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
// MultirangeSetter/Getter interfaces; not compiled yet (see package doc).
func RegisterRangeTypes(m *pgtype.Map) {
	registerCatalogTypes(m)
	registerRangeCodecs(m)
	m.TryWrapEncodePlanFuncs = append([]pgtype.TryWrapEncodePlanFunc{tryWrapRangeEncode, tryWrapMultirangeEncode, tryWrapIntervalEncode}, m.TryWrapEncodePlanFuncs...)
	m.TryWrapEncodePlanFuncs = append(m.TryWrapEncodePlanFuncs, tryWrapArrayLiteral) // last resort: text form, for the simple protocol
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
	return p.next.Encode(intervalValuer{value.(qt.Interval)}, buf)
}

func tryWrapIntervalEncode(value any) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
	if v, ok := value.(qt.Interval); ok {
		return &intervalEncodePlan{}, intervalValuer{v}, true
	}
	return nil, nil, false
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
// unbounded one, silently dropping the contradiction.
func validateRangeReader(r qt.RangeReader) error {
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

// isNullOfNonWriter reports whether target is a *qt.Null[T] whose *T does not
// implement the writer interface of type iface.
func isNullOfNonWriter(target any, iface reflect.Type) bool {
	t := reflect.TypeOf(target)
	if t == nil || t.Kind() != reflect.Pointer {
		return false
	}
	e := t.Elem()
	if e.Kind() != reflect.Struct || e.PkgPath() != qtPkgPath || e.Name() != "Null" {
		return false
	}
	vf, ok := e.FieldByName("V")
	if !ok {
		return false
	}
	return !reflect.PointerTo(vf.Type).Implements(iface)
}

// ---- range/multirange codecs that reach Null[Range] scans ----
//
// *Null[Range[T]] implements sql.Scanner (through Null[T].Scan), and pgx's
// Map.PlanScan consults sql.Scanner before any TryWrapScanPlanFunc, so
// tryWrapRangeScan alone never sees it: the codec's PlanScan runs earlier
// still, which is why the standard range codecs are wrapped to claim a
// qt.RangeWriter target (a *Range, a *Null[Range], or a custom writer)
// before the embedded codec's sql.Scanner fallback can. The trywrap
// functions remain the fallback for range types registered by hand with a
// plain RangeCodec, bypassing LoadTypes (which registers database-defined
// custom ranges with wrapped codecs).

type qtRangeCodec struct{ *pgtype.RangeCodec }

func (c qtRangeCodec) PlanScan(m *pgtype.Map, oid uint32, format int16, target any) pgtype.ScanPlan {
	if w, ok := rangeWriterTarget(target); ok {
		next := m.PlanScan(oid, format, rangeScanner{w})
		if next == nil {
			return nil
		}
		p := &rangeScanPlan{}
		p.SetNext(next)
		return p
	}
	return c.RangeCodec.PlanScan(m, oid, format, target)
}

type qtMultirangeCodec struct{ *pgtype.MultirangeCodec }

func (c qtMultirangeCodec) PlanScan(m *pgtype.Map, oid uint32, format int16, target any) pgtype.ScanPlan {
	if w, ok := multirangeWriterTarget(target); ok {
		next := m.PlanScan(oid, format, multirangeSetter{w})
		if next == nil {
			return nil
		}
		p := &multirangeScanPlan{}
		p.SetNext(next)
		return p
	}
	return c.MultirangeCodec.PlanScan(m, oid, format, target)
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
func (p *rangeEncodePlan) Encode(value any, buf []byte) ([]byte, error) {
	r := value.(qt.RangeReader)
	if err := validateRangeReader(r); err != nil {
		return nil, err
	}
	return p.next.Encode(rangeValuer{r: r}, buf)
}

func tryWrapRangeEncode(value any) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
	if r, ok := value.(qt.RangeReader); ok {
		return &rangeEncodePlan{}, rangeValuer{r}, true
	}
	return nil, nil, false
}

type rangeScanPlan struct{ next pgtype.ScanPlan }

func (p *rangeScanPlan) SetNext(n pgtype.ScanPlan) { p.next = n }
func (p *rangeScanPlan) nextPlan() pgtype.ScanPlan { return p.next }
func (p *rangeScanPlan) Scan(src []byte, target any) error {
	return p.next.Scan(src, rangeScanner{target.(qt.RangeWriter)})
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
func (p *multirangeEncodePlan) Encode(value any, buf []byte) ([]byte, error) {
	m := value.(qt.MultirangeReader)
	if err := validateMultirangeReader(m); err != nil {
		return nil, err
	}
	return p.next.Encode(multirangeGetter{m: m}, buf)
}

func tryWrapMultirangeEncode(value any) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
	if m, ok := value.(qt.MultirangeReader); ok {
		return &multirangeEncodePlan{}, multirangeGetter{m}, true
	}
	return nil, nil, false
}

type multirangeScanPlan struct{ next pgtype.ScanPlan }

func (p *multirangeScanPlan) SetNext(n pgtype.ScanPlan) { p.next = n }
func (p *multirangeScanPlan) nextPlan() pgtype.ScanPlan { return p.next }
func (p *multirangeScanPlan) Scan(src []byte, target any) error {
	return p.next.Scan(src, multirangeSetter{target.(qt.MultirangeWriter)})
}

func tryWrapMultirangeScan(target any) (pgtype.WrappedScanPlanNextSetter, any, bool) {
	if w, ok := multirangeWriterTarget(target); ok {
		return &multirangeScanPlan{}, multirangeSetter{w}, true
	}
	return nil, nil, false
}
