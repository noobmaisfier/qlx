package qt

import (
	"database/sql/driver"
	"fmt"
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

// RangeWriter is implemented by *Range[T] (decoding side). The driver calls
// RangeScanTargets, scans into the targets when the bounds exist, then calls
// RangeSet with what the wire said.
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

// MultirangeWriter is implemented by *Multirange[T].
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
// the writer interface, which only succeeds when T really is a Range or a
// Multirange (for any other T the targets are nil and the scan fails in the
// driver, while Valid still tracks SQL NULL).
func (n *Null[T]) RangeSetNull() {
	if w, ok := any(&n.V).(RangeWriter); ok {
		w.RangeSetNull()
	}
	n.Valid = false
}

func (n *Null[T]) RangeScanTargets() (lower, upper any) {
	if w, ok := any(&n.V).(RangeWriter); ok {
		n.Valid = true
		return w.RangeScanTargets()
	}
	return nil, nil
}

func (n *Null[T]) RangeSet(hasLower, hasUpper, lowerInc, upperInc, empty bool) {
	if w, ok := any(&n.V).(RangeWriter); ok {
		w.RangeSet(hasLower, hasUpper, lowerInc, upperInc, empty)
	}
	n.Valid = true
}

func (n *Null[T]) MultirangeSetNull() {
	if w, ok := any(&n.V).(MultirangeWriter); ok {
		w.MultirangeSetNull()
	}
	n.Valid = false
}

func (n *Null[T]) MultirangeSetLen(count int) {
	if w, ok := any(&n.V).(MultirangeWriter); ok {
		w.MultirangeSetLen(count)
	}
	n.Valid = true
}

func (n *Null[T]) MultirangeScanIndex(i int) any {
	if w, ok := any(&n.V).(MultirangeWriter); ok {
		return w.MultirangeScanIndex(i)
	}
	return nil
}

func (n *Null[T]) MultirangeScanIndexType() any {
	if w, ok := any(&n.V).(MultirangeWriter); ok {
		return w.MultirangeScanIndexType()
	}
	return nil
}

// checkRange refuses the states with no text form, exactly as MarshalJSON (and
// UnmarshalJSON) does: an inclusive bound on an unbounded side, and bounds on a
// NULL or empty range. Value and the multirange text form would otherwise drop
// them silently.
func checkRange[T any](r Range[T]) error {
	if r.Lower == nil && r.LowerInc {
		return fmt.Errorf("qt: range lower bound is inclusive but unbounded")
	}
	if r.Upper == nil && r.UpperInc {
		return fmt.Errorf("qt: range upper bound is inclusive but unbounded")
	}
	if (r.Null || r.Empty) && (r.Lower != nil || r.Upper != nil) {
		if r.Null {
			return fmt.Errorf("qt: range is null but has bounds")
		}
		return fmt.Errorf("qt: range is empty but has bounds")
	}
	return nil
}

func rangeText[T any](r Range[T]) (string, error) {
	if err := checkRange(r); err != nil {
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
	if r.Null {
		return nil, nil
	}
	lo, up := r.RangeBounds()
	return pgtext.RangeLiteral(r.Empty, lo, up, r.LowerInc, r.UpperInc)
}

// Value implements driver.Valuer with the multirange's text form; a nil
// Multirange is NULL.
func (m Multirange[T]) Value() (driver.Value, error) {
	if m == nil {
		return nil, nil
	}
	parts := make([]string, len(m))
	for i, r := range m {
		// A NULL element (Range.Value returns SQL NULL for it, taking
		// precedence over Empty) has no text form inside a multirange.
		if r.Null {
			return nil, fmt.Errorf("qt: multirange element %d is NULL", i)
		}
		s, err := rangeText(r)
		if err != nil {
			return nil, fmt.Errorf("qt: multirange element %d: %w", i, err)
		}
		parts[i] = s
	}
	return "{" + strings.Join(parts, ",") + "}", nil
}
