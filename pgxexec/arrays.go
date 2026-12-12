package pgxexec

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"reflect"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noobmaisfier/qlx/internal/pgtext"
	"github.com/noobmaisfier/qlx/qt"
)

// ---- arrays ----

// Reading an array into a plain Go slice is only faithful for a one-dimensional
// array whose first index is 1. pgx flattens anything else without a word: the
// array {{1,2},{3,4}} arrives as [1 2 3 4], and [0:1]={5,6} loses its bounds.
// PostgreSQL does not put the number of dimensions in the column type, so the
// generator cannot see it; the executor can, on the value. This wrapper
// refuses such a value with an error that says what to use instead.
//
// It only applies to *[]T targets that pgx would otherwise hand to its own
// slice wrapper. A pgtype.Array / pgtype.FlatArray target, or a [][]T for a
// multi-dimensional column, is not touched.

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
	return p.next.Scan(src, sliceArrayGuard{reflect.ValueOf(target).Elem()})
}

var byteSliceType = reflect.TypeOf([]byte(nil))

func tryWrapArrayGuard(target any) (pgtype.WrappedScanPlanNextSetter, any, bool) {
	rv := reflect.ValueOf(target)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return nil, nil, false
	}
	st := rv.Type().Elem()
	// Skip non-slices and bytea ([]byte and named byte slices alike): a
	// named slice type is guarded like []T unless it has a scanning story
	// of its own (below), so a 2-D column or a lower bound other than 1
	// read into a named []T is refused instead of being silently flattened
	// by pgx, exactly as for an unnamed slice.
	if st.Kind() != reflect.Slice || st == byteSliceType {
		return nil, nil, false
	}
	if st.Elem().Kind() == reflect.Uint8 {
		return nil, nil, false // []byte forms (bytea), named or not
	}
	// A slice of slices (not bytea) is pgx's multi-dimensional form: leave it.
	if el := st.Elem(); el.Kind() == reflect.Slice && el != byteSliceType {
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
type arrayLiteral struct{ rv reflect.Value }

func (a arrayLiteral) Value() (driver.Value, error) {
	if a.rv.Kind() == reflect.Slice && a.rv.IsNil() {
		return nil, nil
	}
	parts := make([]string, a.rv.Len())
	for i := range parts {
		s, err := pgtext.ArrayElem(a.rv.Index(i).Interface())
		if err != nil {
			return nil, fmt.Errorf("array element %d: %w", i, err)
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

func tryWrapArrayLiteral(value any) (pgtype.WrappedEncodePlanNextSetter, any, bool) {
	rv := reflect.ValueOf(value)
	if _, isValuer := value.(driver.Valuer); isValuer || rv.Kind() != reflect.Slice {
		return nil, nil, false // a slice type with its own text form (qt.Multirange, qt.Vector)
	}
	if et := rv.Type().Elem(); et.Kind() == reflect.Uint8 || et.Kind() == reflect.Slice || et.Kind() == reflect.Array && et.Elem().Kind() != reflect.Uint8 {
		return nil, nil, false // []byte, and multi-dimensional shapes, are not ours
	}
	if elementHasRegisteredPgType(rv.Type().Elem()) {
		return nil, nil, false // pgx plans this element itself; see arrayLiteral
	}
	return &arrayLiteralPlan{}, arrayLiteral{rv}, true
}

// probePgMap is the shared fresh Map elementHasRegisteredPgType queries:
// TypeForValue only reads the default registrations, so one Map serves
// every element type instead of building a new Map per call.
var probePgMap = sync.OnceValue(pgtype.NewMap)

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
