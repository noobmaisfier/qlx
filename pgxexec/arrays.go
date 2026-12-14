package pgxexec

import (
	"database/sql"
	"database/sql/driver"
	"encoding"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noobmaisfier/qlx/internal/pgtext"
	"github.com/noobmaisfier/qlx/qt"
)

// isByteSliceDest reports whether a scan destination type is a byte slice
// that pgx would feed the raw wire bytes of an array column: any slice type
// whose element kind is uint8 — []byte itself, a named []byte, a slice of a
// named uint8 — after unwrapping value wrappers a destination can hide
// behind, *T and qt.Null[T].V (so *[]byte, *namedBytes and Null[[]byte] all
// count). pgx's underlying-type plan converts every slice-of-uint8 target to
// *[]byte, so named spellings are not exempt. A [][]T destination is a slice
// of slices, not a slice of uint8, and is not refused.
func isByteSliceDest(t reflect.Type) bool {
	for t != nil {
		switch t.Kind() {
		case reflect.Slice:
			return t.Elem().Kind() == reflect.Uint8
		case reflect.Pointer:
			t = t.Elem()
			continue
		}
		if inner, ok := nullVType(t); ok {
			t = inner
			continue
		}
		return false
	}
	return false
}

func hasByteSliceDest(ts []reflect.Type) bool {
	for _, t := range ts {
		if isByteSliceDest(t) {
			return true
		}
	}
	return false
}

// dstTypesFromTargets derives each scan target's destination type (the elem
// of a pointer target) for checkArrayIntoByteSlice. Non-pointer and nil
// targets yield nil, which the check skips. Shared by the positional mode
// (ScanTargets of a zero value), VerifyRow and the Batch*Scan readers, which
// all meet destinations as target pointers rather than field types.
func dstTypesFromTargets(targets []any) []reflect.Type {
	ts := make([]reflect.Type, len(targets))
	for i, t := range targets {
		if rt := reflect.TypeOf(t); rt != nil && rt.Kind() == reflect.Pointer {
			ts[i] = rt.Elem()
		}
	}
	return ts
}

// checkArrayIntoByteSlice refuses a byte-slice destination (see
// isByteSliceDest) for a column whose type is a PostgreSQL array. pgx has an
// early plan for *[]byte that bypasses the array codec: in text format it
// receives the whole array literal ("{1,2}"), in binary format the elements'
// bytes ([1 2]), both without an error; named slices of uint8 reach the same
// plan through pgx's underlying-type conversion. bytea and text are not
// arrays and keep working, and a [][]T or pgtype.Array[T] destination is not
// a byte slice, so it is not checked here.
func checkArrayIntoByteSlice(m *pgtype.Map, fds []pgconn.FieldDescription, dstTypes []reflect.Type) error {
	if m == nil {
		return nil
	}
	var errs []error
	for i, fd := range fds {
		if i >= len(dstTypes) || !isByteSliceDest(dstTypes[i]) {
			continue
		}
		dt, ok := m.TypeForOID(fd.DataTypeOID)
		if !ok {
			continue
		}
		if _, isArray := dt.Codec.(*pgtype.ArrayCodec); !isArray {
			continue
		}
		errs = append(errs, fmt.Errorf("pgxexec: column %q has array type OID %d and cannot be read into []byte (destination %s; text format would give it the array literal, binary format the elements' bytes): read it into []T, [][]T or pgtype.Array[T]", fd.Name, fd.DataTypeOID, dstTypes[i]))
	}
	return errors.Join(errs...)
}

// ---- arrays ----

// Reading an array into a plain Go slice is only faithful for a one-dimensional
// array whose first index is 1. pgx flattens anything else without a word: the
// array {{1,2},{3,4}} arrives as [1 2 3 4], and [0:1]={5,6} loses its bounds.
// PostgreSQL does not put the number of dimensions in the column type, so the
// generator cannot see it; the executor can, on the value. This wrapper
// refuses such a value with an error that says what to use instead.
//
// It applies to *[]T targets that pgx would otherwise hand to its own slice
// wrapper, including named slice types and byte slices (bytea is claimed by
// its codec first). A [][]T target for a multi-dimensional column keeps its
// shape, but its lower bounds are checked too. A pgtype.Array /
// pgtype.FlatArray target, or a type with its own scan path, is not touched.

type sliceArrayGuard struct{ rv reflect.Value } // rv is the slice, addressable

func (g sliceArrayGuard) SetDimensions(dims []pgtype.ArrayDimension) error {
	if dims == nil {
		g.rv.Set(reflect.Zero(g.rv.Type()))
		return nil
	}
	if len(dims) > 1 {
		return fmt.Errorf("pgxexec: a %d-dimensional array cannot be read into %s (it would be flattened and lose its shape): scan into pgtype.Array[T] or a [][]T", len(dims), g.rv.Type())
	}
	if len(dims) == 1 && dims[0].LowerBound != 1 {
		return fmt.Errorf("pgxexec: an array with lower bound %d cannot be read into %s (the bound would be lost): scan into pgtype.Array[T]", dims[0].LowerBound, g.rv.Type())
	}
	n := 0
	if len(dims) == 1 {
		if dims[0].Length < 0 {
			return fmt.Errorf("pgxexec: invalid negative array length %d", dims[0].Length)
		}
		n = int(dims[0].Length)
	}
	g.rv.Set(reflect.MakeSlice(g.rv.Type(), n, n))
	return nil
}

func (g sliceArrayGuard) ScanIndex(i int) any { return g.rv.Index(i).Addr().Interface() }
func (g sliceArrayGuard) ScanIndexType() any  { return reflect.New(g.rv.Type().Elem()).Interface() }

type arrayGuardPlan struct{ next pgtype.ScanPlan }

func (p *arrayGuardPlan) SetNext(n pgtype.ScanPlan) { p.next = n }
func (p *arrayGuardPlan) nextPlan() pgtype.ScanPlan { return p.next }
func (p *arrayGuardPlan) Scan(src []byte, target any) error {
	rv := reflect.ValueOf(target)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return fmt.Errorf("pgxexec: cannot scan an array into %T", target)
	}
	return p.next.Scan(src, sliceArrayGuard{rv.Elem()})
}

// multiDimArrayGuard scans into multi-dimensional slices ([][]T, [][][]T,
// [][][]byte) with bounds checking: it refuses any dimension whose lower bound
// is not 1, computes true strides across 3+ dimensions, and treats scalar
// byte/Valuer/Scanner slices ([]byte, qt.Vector, qt.Multirange) as leaf
// elements rather than extra dimensions.
type multiDimArrayGuard struct {
	target    reflect.Value // addressable slice
	leafSlice reflect.Value // flat slice populated by ScanIndex
	typ       reflect.Type
}

func arrayCardinality(dims []pgtype.ArrayDimension) int {
	if len(dims) == 0 {
		return 0
	}
	n := 1
	for _, d := range dims {
		n *= int(d.Length)
	}
	return n
}

func multiDimLeafSliceType(rt reflect.Type) (reflect.Type, int) {
	dims := 1
	for rt.Elem().Kind() == reflect.Slice && !sliceElemIsScalar(rt.Elem()) {
		dims++
		rt = rt.Elem()
	}
	return rt, dims
}

func buildMultiDimSlice(sliceType reflect.Type, dims []pgtype.ArrayDimension, flat reflect.Value, offset int) reflect.Value {
	if len(dims) == 1 {
		end := offset + int(dims[0].Length)
		return flat.Slice3(offset, end, end)
	}
	n := int(dims[0].Length)
	stride := arrayCardinality(dims[1:])
	out := reflect.MakeSlice(sliceType, n, n)
	for i := range n {
		out.Index(i).Set(buildMultiDimSlice(sliceType.Elem(), dims[1:], flat, offset+i*stride))
	}
	return out
}

func (g *multiDimArrayGuard) SetDimensions(dims []pgtype.ArrayDimension) error {
	for i, d := range dims {
		if d.LowerBound != 1 {
			return fmt.Errorf("pgxexec: array dimension %d has lower bound %d, not 1, and cannot be read into %s (the bound would be lost): scan into pgtype.Array[T]", i+1, d.LowerBound, g.typ)
		}
		if d.Length < 0 {
			return fmt.Errorf("pgxexec: invalid negative array length %d", d.Length)
		}
	}
	if dims == nil {
		g.target.Set(reflect.Zero(g.typ))
		return nil
	}
	if len(dims) == 0 || (len(dims) == 1 && dims[0].Length == 0) {
		g.target.Set(reflect.MakeSlice(g.typ, 0, 0))
		return nil
	}
	lowestSliceType, sliceDims := multiDimLeafSliceType(g.typ)
	if len(dims) != sliceDims {
		return fmt.Errorf("pgxexec: PostgreSQL array has %d dimensions but %s has %d dimensions", len(dims), g.typ, sliceDims)
	}
	count := arrayCardinality(dims)
	flat := reflect.MakeSlice(lowestSliceType, count, count)
	g.target.Set(buildMultiDimSlice(g.typ, dims, flat, 0))
	g.leafSlice = flat
	return nil
}

func (g *multiDimArrayGuard) ScanIndex(i int) any { return g.leafSlice.Index(i).Addr().Interface() }
func (g *multiDimArrayGuard) ScanIndexType() any {
	lowestSliceType, _ := multiDimLeafSliceType(g.typ)
	return reflect.New(lowestSliceType.Elem()).Interface()
}

// multiDimGuardPlan is the [][]T counterpart of arrayGuardPlan: it keeps the
// multi-dimensional shape while checking bounds and preserving 3+D strides.
type multiDimGuardPlan struct{ next pgtype.ScanPlan }

func (p *multiDimGuardPlan) SetNext(n pgtype.ScanPlan) { p.next = n }
func (p *multiDimGuardPlan) nextPlan() pgtype.ScanPlan { return p.next }
func (p *multiDimGuardPlan) Scan(src []byte, target any) error {
	rv := reflect.ValueOf(target)
	if rv.Kind() != reflect.Pointer || rv.IsNil() || !isMultiDimSlice(rv.Type().Elem()) {
		return fmt.Errorf("pgxexec: cannot scan a multidimensional array into %T", target)
	}
	return p.next.Scan(src, &multiDimArrayGuard{target: rv.Elem(), typ: rv.Type().Elem()})
}

var (
	sqlScannerType      = reflect.TypeFor[sql.Scanner]()
	driverValuerType    = reflect.TypeFor[driver.Valuer]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// sliceElemIsScalar reports whether an element type that is itself a slice
// is one array element, not one dimension of a nested slice: a byte slice is
// a byte-ish value (bytea, net.IP, json.RawMessage), and a type with its own
// scan/value/text story (qt.Multirange, qt.Vector) is scanned as one element.
func sliceElemIsScalar(et reflect.Type) bool {
	if et.Elem().Kind() == reflect.Uint8 {
		return true
	}
	pt := reflect.PointerTo(et)
	return pt.Implements(sqlScannerType) || pt.Implements(driverValuerType) || pt.Implements(textUnmarshalerType)
}

func tryWrapArrayGuard(target any) (pgtype.WrappedScanPlanNextSetter, any, bool) {
	rv := reflect.ValueOf(target)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return nil, nil, false
	}
	st := rv.Type().Elem()
	if st.Kind() != reflect.Slice {
		return nil, nil, false
	}
	// Types with their own scan handling: pgx's ArraySetter (pgtype.Array,
	// FlatArray), sql.Scanner (qt.Vector, []byte-style text types), and the
	// multiranges, whose named slice type is claimed by their own wrapper
	// before this guard is consulted.
	if _, ok := target.(pgtype.ArraySetter); ok {
		return nil, nil, false
	}
	if _, ok := target.(sql.Scanner); ok {
		return nil, nil, false
	}
	if _, ok := target.(qt.MultirangeWriter); ok {
		return nil, nil, false
	}
	// A slice of slices is pgx's multi-dimensional form, unless the element
	// is really one value ([]byte is bytea, qt.Multirange and qt.Vector are
	// named slices with their own scan path, net.IP is a byte slice with a
	// text form): those are a one-dimensional array of composite elements
	// and must not be interpreted as nested dimensions.
	if isMultiDimSlice(st) {
		return &multiDimGuardPlan{}, &multiDimArrayGuard{target: rv.Elem(), typ: st}, true
	}
	return &arrayGuardPlan{}, sliceArrayGuard{rv.Elem()}, true
}

// arrayLiteral carries a slice as PostgreSQL's array text form. It is the last
// resort of the encode plans: used only when nothing else could plan the slice,
// which is what happens without a type OID (the simple protocol) for a slice of
// qt types, such as []qt.Null[int32] or []qt.Date. With an OID the element
// codecs do the work in binary and this is never reached.
//
// The fallback is bounded to elements pgx has no plan of its own for (see
// elementHasRegisteredPgType): an element pgx handles natively (int32,
// string, time.Time, ...) must not be planned through this literal against
// a scalar OID. That is what happens while pgx plans the element of a
// [][]T against the array OID: its slice wrapper asks for a plan for []T
// against the scalar element OID, this fallback used to "succeed" there
// (as a driver.Valuer text), and the flattened 1-D wrapper won over pgx's
// own multi-dimensional slice plan — binary encoding then failed (or
// double-encoded in text). Declining here lets that element plan fail, so
// the multi-dimensional wrapper is reached instead.
func isMultiDimSlice(rt reflect.Type) bool {
	return rt != nil && rt.Kind() == reflect.Slice && rt.Elem().Kind() == reflect.Slice && !sliceElemIsScalar(rt.Elem())
}

func checkMultiDimSlice(rv reflect.Value) error {
	if !rv.IsValid() || !isMultiDimSlice(rv.Type()) || rv.IsNil() || rv.Len() == 0 {
		return nil
	}
	var dims []int
	v := rv
	for {
		n := v.Len()
		if len(dims) > 0 && n == 0 {
			return fmt.Errorf("pgxexec: cannot encode %s with empty inner slice", rv.Type())
		}
		dims = append(dims, n)
		if !isMultiDimSlice(v.Type()) {
			break
		}
		v = v.Index(0)
	}
	return checkMultiDimRect(rv, dims, 0, rv.Type())
}

func checkMultiDimRect(v reflect.Value, dims []int, depth int, rootType reflect.Type) error {
	if depth > 0 && v.Len() == 0 {
		return fmt.Errorf("pgxexec: cannot encode %s with empty inner slice", rootType)
	}
	if v.Len() != dims[depth] {
		return fmt.Errorf("pgxexec: cannot encode ragged %s", rootType)
	}
	if depth+1 == len(dims) {
		return nil
	}
	for i := 0; i < v.Len(); i++ {
		if err := checkMultiDimRect(v.Index(i), dims, depth+1, rootType); err != nil {
			return err
		}
	}
	return nil
}

type multiDimSliceGetter struct {
	slice reflect.Value
	dims  []pgtype.ArrayDimension
}

func (a *multiDimSliceGetter) Dimensions() []pgtype.ArrayDimension {
	if a.slice.IsNil() {
		return nil
	}
	a.dims = a.dims[:0]
	s := a.slice
	for {
		a.dims = append(a.dims, pgtype.ArrayDimension{Length: int32(s.Len()), LowerBound: 1})
		if s.Len() == 0 {
			break
		}
		s = s.Index(0)
		if s.Kind() != reflect.Slice || sliceElemIsScalar(s.Type()) {
			break
		}
	}
	return a.dims
}

func (a *multiDimSliceGetter) Index(i int) any {
	if len(a.dims) == 1 {
		return a.slice.Index(i).Interface()
	}
	v := a.slice
	rem := i
	for d := 0; d < len(a.dims); d++ {
		stride := 1
		for k := d + 1; k < len(a.dims); k++ {
			stride *= int(a.dims[k].Length)
		}
		v = v.Index(rem / stride)
		rem %= stride
	}
	return v.Interface()
}

func (a *multiDimSliceGetter) IndexType() any {
	t := a.slice.Type()
	for t.Elem().Kind() == reflect.Slice && !sliceElemIsScalar(t.Elem()) {
		t = t.Elem()
	}
	return reflect.New(t.Elem()).Elem().Interface()
}

type multiDimSlicePlan struct{ next pgtype.EncodePlan }

func (p *multiDimSlicePlan) SetNext(n pgtype.EncodePlan) { p.next = n }
func (p *multiDimSlicePlan) Encode(value any, buf []byte) ([]byte, error) {
	rv := reflect.ValueOf(value)
	if err := checkMultiDimSlice(rv); err != nil {
		return nil, err
	}
	return p.next.Encode(&multiDimSliceGetter{slice: rv}, buf)
}

type arrayLiteral struct{ rv reflect.Value }

func (a arrayLiteral) Value() (driver.Value, error) {
	if a.rv.Kind() == reflect.Slice && a.rv.IsNil() {
		return nil, nil
	}
	if err := checkMultiDimSlice(a.rv); err != nil {
		return nil, err
	}
	return encodeArrayLiteralSlice(a.rv)
}

func encodeArrayLiteralSlice(rv reflect.Value) (string, error) {
	if isMultiDimSlice(rv.Type()) {
		if rv.Len() == 0 {
			return "{}", nil
		}
		firstLen := rv.Index(0).Len()
		if firstLen == 0 {
			return "", fmt.Errorf("pgxexec: cannot encode %s with empty inner slice", rv.Type())
		}
		parts := make([]string, rv.Len())
		for i := range parts {
			sub := rv.Index(i)
			if sub.Len() != firstLen {
				return "", fmt.Errorf("pgxexec: cannot encode ragged %s", rv.Type())
			}
			s, err := encodeArrayLiteralSlice(sub)
			if err != nil {
				return "", err
			}
			parts[i] = s
		}
		return "{" + strings.Join(parts, ",") + "}", nil
	}
	parts := make([]string, rv.Len())
	for i := range parts {
		s, err := pgtext.ArrayElem(rv.Index(i).Interface())
		if err != nil {
			return "", fmt.Errorf("array element %d: %w", i, err)
		}
		parts[i] = s
	}
	return "{" + strings.Join(parts, ",") + "}", nil
}

type arrayLiteralPlan struct{ next pgtype.EncodePlan }

func (p *arrayLiteralPlan) SetNext(n pgtype.EncodePlan) { p.next = n }
func (p *arrayLiteralPlan) Encode(value any, buf []byte) ([]byte, error) {
	return p.next.Encode(arrayLiteral{reflect.ValueOf(value)}, buf)
}

// tryWrapMultiDimSliceEncode plans non-scalar multi-dimensional slices before
// pgx's 1-D TryWrapSliceEncodePlan so inner slices (such as []qt.Null[string]
// or []MyEnum) do not hit tryWrapArrayLiteral, ragged inputs never poison the
// plan cache or fall back to 1-D flattening, and scalar slice elements such as
// [][]byte use their true leaf type.
func tryWrapMultiDimSliceEncode(value any) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
	if _, isValuer := value.(driver.Valuer); isValuer {
		return nil, nil, false
	}
	rv := reflect.ValueOf(value)
	if !rv.IsValid() || !isMultiDimSlice(rv.Type()) {
		return nil, nil, false
	}
	return &multiDimSlicePlan{}, &multiDimSliceGetter{slice: rv}, true
}

func tryWrapArrayLiteral(value any) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
	rv := reflect.ValueOf(value)
	if _, isValuer := value.(driver.Valuer); isValuer || !rv.IsValid() || rv.Kind() != reflect.Slice {
		return nil, nil, false // a slice type with its own text form (qt.Multirange, qt.Vector)
	}
	if et := rv.Type().Elem(); et.Kind() == reflect.Uint8 ||
		et.Kind() == reflect.Slice && !et.Implements(driverValuerType) ||
		et.Kind() == reflect.Array && et.Elem().Kind() != reflect.Uint8 {
		// []byte, multi-dimensional shapes, and slice elements without a
		// text form are not ours. A slice element with its own Value form
		// (qt.Multirange, qt.Vector) is one array element, not a dimension.
		// This is deliberately not sliceElemIsScalar (the scan-side twin):
		// here the value is in hand, so only its own method set counts
		// (driver.Valuer on the value), while the scan side sees a *T and
		// asks about sql.Scanner/TextUnmarshaler on the pointer. Merging
		// them would also let []net.IP-style elements (byte slices with a
		// pointer text form but no Value) into the literal fallback.
		return nil, nil, false
	}
	if elementHasRegisteredPgType(rv.Type().Elem()) {
		return nil, nil, false // pgx plans this element itself; see arrayLiteral
	}
	return &arrayLiteralPlan{}, arrayLiteral{rv}, true
}

// tryWrapMultiDimArrayLiteral is the simple-protocol (OID 0) last resort for
// non-scalar multi-dimensional slices ([][]int32, [][]qt.Null[string], [][]Enum,
// [][][]byte). Extended-protocol calls (OID != 0) are claimed earlier by
// tryWrapMultiDimSliceEncode.
func tryWrapMultiDimArrayLiteral(value any) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
	if _, isValuer := value.(driver.Valuer); isValuer {
		return nil, nil, false
	}
	rv := reflect.ValueOf(value)
	if !rv.IsValid() || !isMultiDimSlice(rv.Type()) {
		return nil, nil, false
	}
	return &arrayLiteralPlan{}, arrayLiteral{rv}, true
}

// newProbePgMap builds the Map elementHasRegisteredPgType queries. The
// first TypeForValue call makes pgtype build its reflect-to-type index with
// plain map writes, which is not safe against concurrent callers; doing that
// call here, inside the OnceValue that publishes the Map, means every later
// TypeForValue only reads. Without it, concurrent array planning races on
// that index (go test -race).
func newProbePgMap() *pgtype.Map {
	m := pgtype.NewMap()
	m.TypeForValue(nil) // builds the index; nil matches no type
	return m
}

// probePgMap is the shared fresh Map elementHasRegisteredPgType queries:
// it is fully built before publication, so one Map serves every element
// type without a lock.
var probePgMap = sync.OnceValue(newProbePgMap)

// elementHasRegisteredPgType reports whether pgtype has the element type
// registered as a Go type of its own — int32, string, time.Time, the pgtype
// wrappers, pointers to them — i.e. whether pgx can plan the element without
// the arrayLiteral fallback. The TryWrap signature carries neither the
// caller's Map nor the OID, so a fresh Map answers: TypeForValue on it falls
// back to pgx's default registrations. qt wrappers (Null[T], Date, named
// string enums, ...) are not registered that way and keep the fallback,
// which is what the simple protocol needs for slices of them. The caller's
// Map memoises its encode plans, so this runs once per element type.
func elementHasRegisteredPgType(et reflect.Type) bool {
	if et == nil {
		return false
	}
	_, ok := probePgMap().TypeForValue(reflect.New(et).Elem().Interface())
	return ok
}
