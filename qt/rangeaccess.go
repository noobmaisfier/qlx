package qt

import (
	"database/sql/driver"
	"fmt"
	"reflect"
	"strings"

	"github.com/noobmaisfier/qlx/internal/pgtext"
)

// Range and Multirange are generic, but a driver codec has to handle them
// without knowing T. These methods are that bridge: the value is read and
// filled through small non-generic interfaces, so a driver adapter (see
// pgxexec) needs no reflection and qt still imports no driver.
//
// The bound objects exchanged are *T (scan targets) and T (values to encode);
// the driver's own codec for the element type does the conversion.

// RangeReader is implemented by Range[T] values (encoding side).
type RangeReader interface {
	RangeIsNull() bool
	RangeIsEmpty() bool
	// RangeBounds returns the bounds as values; nil means unbounded.
	RangeBounds() (lower, upper any)
	RangeInclusive() (lower, upper bool)
}

// RangeWriter is implemented by *Range[T] (decoding side), and by delegation
// *Null[Range[T]] (or *Null of a custom RangeWriter). The driver calls
// RangeScanTargets, scans into the targets when the bounds exist, then calls
// RangeSet with what the wire said. Note *Null[T] carries these methods for
// every T (Go cannot restrict methods to one instantiation); on a Null that
// does not wrap a range type they panic rather than pretend a decode
// happened, so a driver must check the wrapped type before claiming a
// *Null[T] target (as pgxexec does).
type RangeWriter interface {
	RangeSetNull()
	RangeScanTargets() (lower, upper any)
	RangeSet(hasLower, hasUpper, lowerInc, upperInc, empty bool)
}

func (r Range[T]) RangeIsNull() bool  { return r.Null }
func (r Range[T]) RangeIsEmpty() bool { return r.Empty }
func (r Range[T]) RangeBounds() (lower, upper any) {
	if r.Lower != nil {
		lower = *r.Lower
	}
	if r.Upper != nil {
		upper = *r.Upper
	}
	return
}
func (r Range[T]) RangeInclusive() (lower, upper bool) { return r.LowerInc, r.UpperInc }

func (r *Range[T]) RangeSetNull() { *r = Range[T]{Null: true} }
func (r *Range[T]) RangeScanTargets() (lower, upper any) {
	*r = Range[T]{Lower: new(T), Upper: new(T)}
	return r.Lower, r.Upper
}
func (r *Range[T]) RangeSet(hasLower, hasUpper, lowerInc, upperInc, empty bool) {
	if empty {
		*r = Range[T]{Empty: true}
		return
	}
	if !hasLower {
		r.Lower, lowerInc = nil, false
	}
	if !hasUpper {
		r.Upper, upperInc = nil, false
	}
	r.LowerInc, r.UpperInc, r.Empty, r.Null = lowerInc, upperInc, false, false
}

// MultirangeReader is implemented by Multirange[T] values.
type MultirangeReader interface {
	MultirangeIsNull() bool
	MultirangeLen() int
	// MultirangeIndex returns element i as a Range[T] value.
	MultirangeIndex(i int) any
	// MultirangeIndexType returns a zero Range[T], for codec planning.
	MultirangeIndexType() any
}

// MultirangeWriter is implemented by *Multirange[T], and by delegation
// *Null[Multirange[T]] (or *Null of a custom MultirangeWriter). As with
// RangeWriter, *Null[T] carries the methods for every T but they panic on a
// Null that does not wrap a multirange type.
type MultirangeWriter interface {
	MultirangeSetNull()
	MultirangeSetLen(n int)
	// MultirangeScanIndex returns a *Range[T] pointing into element i.
	MultirangeScanIndex(i int) any
	// MultirangeScanIndexType returns a zero *Range[T], for codec planning.
	MultirangeScanIndexType() any
}

func (m Multirange[T]) MultirangeIsNull() bool         { return m == nil }
func (m Multirange[T]) MultirangeLen() int             { return len(m) }
func (m Multirange[T]) MultirangeIndex(i int) any      { return m[i] }
func (m Multirange[T]) MultirangeIndexType() any       { return Range[T]{} }
func (m *Multirange[T]) MultirangeSetNull()            { *m = nil }
func (m *Multirange[T]) MultirangeSetLen(n int)        { *m = make(Multirange[T], n) }
func (m *Multirange[T]) MultirangeScanIndex(i int) any { return &(*m)[i] }
func (m *Multirange[T]) MultirangeScanIndexType() any  { return &Range[T]{} }

// Null[Range[T]] and Null[Multirange[T]] also implement RangeWriter and
// MultirangeWriter, by delegation to the wrapped range: a NULL scan clears
// Valid, any other scan sets it and fills V through the inner range's
// writer. Go cannot define methods on the Null[Range[T]] instantiation, so
// the methods live on Null[T] for every T; the delegation asserts &n.V to
// the writer interface. When the assertion fails — T is not a range (resp.
// multirange) type, the phantom case — the methods panic instead of
// forging a decode: they must not set Valid=true (or hand out nil targets)
// for a value no range decode ever filled. Drivers reach these methods
// only after checking the wrapped type (pgxexec does), so the panic names
// a programming error, not a data error.
func (n *Null[T]) rangeWriter() RangeWriter {
	if n == nil {
		panic("qt: nil *Null[T] used as qt.RangeWriter")
	}
	w, ok := any(&n.V).(RangeWriter)
	if !ok {
		panic(fmt.Sprintf("qt: *Null[%T] used as qt.RangeWriter, but *%T is not a range type: RangeWriter on Null is only valid for Null[Range[T]] (or Null of a custom RangeWriter)", n.V, n.V))
	}
	return w
}

func (n *Null[T]) multirangeWriter() MultirangeWriter {
	if n == nil {
		panic("qt: nil *Null[T] used as qt.MultirangeWriter")
	}
	w, ok := any(&n.V).(MultirangeWriter)
	if !ok {
		panic(fmt.Sprintf("qt: *Null[%T] used as qt.MultirangeWriter, but *%T is not a multirange type: MultirangeWriter on Null is only valid for Null[Multirange[T]] (or Null of a custom MultirangeWriter)", n.V, n.V))
	}
	return w
}

func (n *Null[T]) RangeSetNull() {
	n.rangeWriter().RangeSetNull()
	n.Valid = false
}

func (n *Null[T]) RangeScanTargets() (lower, upper any) {
	lower, upper = n.rangeWriter().RangeScanTargets()
	n.Valid = true
	return
}

func (n *Null[T]) RangeSet(hasLower, hasUpper, lowerInc, upperInc, empty bool) {
	n.rangeWriter().RangeSet(hasLower, hasUpper, lowerInc, upperInc, empty)
	n.Valid = true
}

func (n *Null[T]) MultirangeSetNull() {
	n.multirangeWriter().MultirangeSetNull()
	n.Valid = false
}

func (n *Null[T]) MultirangeSetLen(count int) {
	n.multirangeWriter().MultirangeSetLen(count)
	n.Valid = true
}

func (n *Null[T]) MultirangeScanIndex(i int) any {
	return n.multirangeWriter().MultirangeScanIndex(i)
}

func (n *Null[T]) MultirangeScanIndexType() any {
	return n.multirangeWriter().MultirangeScanIndexType()
}

// checkRange is the single definition of a structurally impossible range
// state, shared by Value, the multirange text form and MarshalJSON (and
// UnmarshalJSON, which builds a candidate Range and checks it): an
// inclusive bound on an unbounded side, bounds on a NULL or empty range,
// and a range that is both NULL and empty. Those states have no text or
// JSON form, and emitting one would silently drop a flag or a bound.
func checkRange[T any](r Range[T]) error {
	if r.Lower == nil && r.LowerInc {
		return fmt.Errorf("qt: range lower bound is inclusive but unbounded")
	}
	if r.Upper == nil && r.UpperInc {
		return fmt.Errorf("qt: range upper bound is inclusive but unbounded")
	}
	if r.Null && r.Empty {
		return fmt.Errorf("qt: range is both null and empty")
	}
	if (r.Null || r.Empty) && (r.Lower != nil || r.Upper != nil) {
		if r.Null {
			return fmt.Errorf("qt: range is null but has bounds")
		}
		return fmt.Errorf("qt: range is empty but has bounds")
	}
	return nil
}

// boundValueError asks v's driver.Valuer — possibly behind QLXArg
// unwrapping, as pgtext.Elem unwraps — whether it refuses v. QLXArg itself
// has no error channel and, for types like TimeOfDay and ID, deliberately
// passes an out-of-domain value through unchecked, so the Valuer is
// consulted first at every level: that is what lets a range carrying an
// out-of-domain bound fail locally instead of as unclamped text the server
// rejects. A type with neither (a plain scalar) cannot refuse.
func boundValueError(v any) error {
	for depth := 0; depth < 4; depth++ {
		if v == nil {
			return nil
		}
		if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return nil // a nil pointer bound renders as an unbounded side
		}
		if valuer, ok := v.(driver.Valuer); ok {
			_, err := valuer.Value()
			return err
		}
		if a, ok := v.(interface{ QLXArg() any }); ok {
			v = a.QLXArg()
			continue
		}
		return nil
	}
	return nil
}

// validateRangeBounds refuses a bound that its own driver.Valuer rejects
// (an out-of-domain TimeOfDay/TimeTZ/ID bound, say). pgtext would
// otherwise format it through QLXArg, which has no error channel, and the
// failure would surface only as a server rejection.
func validateRangeBounds[T any](r Range[T]) error {
	if r.Lower != nil {
		if err := boundValueError(*r.Lower); err != nil {
			return fmt.Errorf("qt: range lower bound: %w", err)
		}
	}
	if r.Upper != nil {
		if err := boundValueError(*r.Upper); err != nil {
			return fmt.Errorf("qt: range upper bound: %w", err)
		}
	}
	return nil
}

func rangeText[T any](r Range[T]) (string, error) {
	if err := checkRange(r); err != nil {
		return "", err
	}
	if err := validateRangeBounds(r); err != nil {
		return "", err
	}
	lo, up := r.RangeBounds()
	return pgtext.RangeLiteral(r.Empty, lo, up, r.LowerInc, r.UpperInc)
}

// Value implements driver.Valuer with the range's text form, which is what a
// connection without type information (pgx's simple protocol, database/sql)
// needs. A binary-protocol pgx connection never calls it: the codec for the
// range type is chosen from the server's OID.
func (r Range[T]) Value() (driver.Value, error) {
	if err := checkRange(r); err != nil {
		return nil, err
	}
	if err := validateRangeBounds(r); err != nil {
		return nil, err
	}
	if r.Null {
		return nil, nil
	}
	lo, up := r.RangeBounds()
	return pgtext.RangeLiteral(r.Empty, lo, up, r.LowerInc, r.UpperInc)
}

// Value implements driver.Valuer with the multirange's text form; a nil
// Multirange is NULL. A NULL or empty element is an error (see the loop).
func (m Multirange[T]) Value() (driver.Value, error) {
	if m == nil {
		return nil, nil
	}
	parts := make([]string, len(m))
	for i, r := range m {
		if err := checkRange(r); err != nil {
			return nil, fmt.Errorf("qt: multirange element %d: %w", i, err)
		}
		// A NULL or empty element has no text form inside a multirange:
		// PostgreSQL multiranges never contain either (canonicalisation
		// drops empty ranges and NULL is not a range), so refuse locally
		// instead of sending a literal the server rejects or silently
		// dropping the element.
		if r.Null {
			return nil, fmt.Errorf("qt: multirange element %d is NULL", i)
		}
		if r.Empty {
			return nil, fmt.Errorf("qt: multirange element %d is empty", i)
		}
		s, err := rangeText(r)
		if err != nil {
			return nil, fmt.Errorf("qt: multirange element %d: %w", i, err)
		}
		parts[i] = s
	}
	return "{" + strings.Join(parts, ",") + "}", nil
}
