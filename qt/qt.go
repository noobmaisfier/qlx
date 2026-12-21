// Package qt holds the small value types shared by generated code and the
// query builder: Null[T] for nullable columns and Opt[T] for optional
// patch fields and dynamic filters.
package qt

import (
	"database/sql"
	"database/sql/driver"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"strconv"
	"strings"

	"github.com/noobmaisfier/qlx/internal/pgtext"
)

// Null is a nullable value. The zero value is NULL.
//
// A Valid Null holding a nil slice or map binds as SQL NULL, not as an
// empty value: that is the usual Go/pgx convention (a nil []byte is
// NULL, an empty non-nil one is {}), so use an empty non-nil slice for
// an empty-but-present value.
type Null[T any] struct {
	V     T
	Valid bool
}

// Some returns a non-NULL Null.
func Some[T any](v T) Null[T] { return Null[T]{V: v, Valid: true} }

// None returns NULL.
func None[T any]() Null[T] { return Null[T]{} }

// IsNull reports whether the value is SQL NULL. It is the inverse of Valid and
// lets a validation rule treat Null like Opt's IsSet: a rule can test
// interface{ IsNull() bool } without knowing T.
func (n Null[T]) IsNull() bool { return !n.Valid }

// QLXArg lets the renderer bind Null[T] as nil or the plain value, so any
// driver sees a standard argument.
func (n Null[T]) QLXArg() any {
	if !n.Valid {
		return nil
	}
	return n.V
}

// Ptr returns nil for NULL, otherwise a pointer to a copy of the value.
func (n Null[T]) Ptr() *T {
	if !n.Valid {
		return nil
	}
	v := n.V
	return &v
}

// Scan implements sql.Scanner so Null[T] works with database/sql and with pgx,
// which both accept it. Conversions are the standard library's (sql.Null[T]),
// with one extension: when that cannot convert a text source (pgx hands
// inet, cidr and uuid columns over as strings) and *T implements
// encoding.TextUnmarshaler (netip.Addr, netip.Prefix), the text is parsed
// with it; a [16]byte target accepts the canonical uuid text form.
func (n *Null[T]) Scan(src any) error {
	var s sql.Null[T]
	err := s.Scan(src)
	if err == nil {
		n.V, n.Valid = s.V, s.Valid
		return nil
	}
	var text string
	switch x := src.(type) {
	case string:
		text = x
	case []byte:
		text = string(x)
	case int64, uint64:
		var v T
		if rv := reflect.ValueOf(&v).Elem(); rv.Kind() == reflect.String {
			if i, ok := x.(int64); ok {
				rv.SetString(strconv.FormatInt(i, 10))
			} else {
				rv.SetString(strconv.FormatUint(x.(uint64), 10))
			}
			n.V, n.Valid = v, true
			return nil
		}
		return err
	default:
		return err
	}
	var v T
	switch p := any(&v).(type) {
	case *[16]byte:
		u, perr := parseUUIDText(text)
		if perr != nil {
			return perr
		}
		*p = u
	case *netip.Addr:
		// inet text form carries a mask: a host address comes as "10.0.0.1/32".
		if i := strings.IndexByte(text, '/'); i >= 0 {
			pf, perr := netip.ParsePrefix(text)
			if perr != nil || pf.Bits() != pf.Addr().BitLen() {
				return fmt.Errorf("qt: inet %q has a network mask, scan into netip.Prefix", text)
			}
			*p = pf.Addr()
			break
		}
		a, perr := netip.ParseAddr(text)
		if perr != nil {
			return perr
		}
		*p = a
	case *Char:
		if len(text) == 0 {
			*p = 0
		} else if len(text) == 1 {
			*p = Char(text[0])
		} else {
			return err
		}
	case encoding.TextUnmarshaler:
		if perr := p.UnmarshalText([]byte(text)); perr != nil {
			return perr
		}
	default:
		return err
	}
	n.V, n.Valid = v, true
	return nil
}

func parseUUIDText(s string) ([16]byte, error) {
	var u [16]byte
	h := make([]byte, 0, 32)
	for i := 0; i < len(s); i++ {
		if s[i] != '-' {
			h = append(h, s[i])
		}
	}
	if len(h) != 32 {
		return u, fmt.Errorf("qt: invalid uuid %q", s)
	}
	if _, err := hex.Decode(u[:], h); err != nil {
		return u, fmt.Errorf("qt: invalid uuid %q", s)
	}
	return u, nil
}

// Value implements driver.Valuer.
func (n Null[T]) Value() (driver.Value, error) {
	if !n.Valid {
		return nil, nil
	}
	if valuer, ok := any(n.V).(driver.Valuer); ok {
		if rv := reflect.ValueOf(n.V); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return nil, nil
		}
		return valuer.Value()
	}
	// A nil slice or map is SQL NULL (the convention the Null doc states):
	// the default converter returns a typed nil []byte for []byte(nil),
	// which reads as a present empty bytea to a caller comparing against
	// nil, and refuses maps outright, so normalise both here. A non-nil
	// empty slice or map falls through and keeps its present meaning.
	if rv := reflect.ValueOf(n.V); (rv.Kind() == reflect.Slice || rv.Kind() == reflect.Map) && rv.IsNil() {
		return nil, nil
	}
	if c, ok := any(n.V).(Char); ok {
		if c == 0 {
			return "", nil
		}
		return string([]byte{byte(c)}), nil
	}
	if dv, err := driver.DefaultParameterConverter.ConvertValue(n.V); err == nil {
		return dv, nil
	}
	switch x := any(n.V).(type) {
	case netip.Addr:
		if !x.IsValid() {
			return nil, errors.New("qt: invalid netip.Addr")
		}
		return x.String(), nil
	case netip.Prefix:
		if !x.IsValid() {
			return nil, errors.New("qt: invalid netip.Prefix")
		}
		return x.String(), nil
	case [16]byte:
		h := hex.EncodeToString(x[:])
		return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
	}
	// (A nil slice already returned SQL NULL above.)
	if rv := reflect.ValueOf(n.V); rv.Kind() == reflect.Slice {
		parts := make([]string, rv.Len())
		for i := range parts {
			s, err := pgtext.ArrayElem(rv.Index(i).Interface())
			if err != nil {
				return nil, fmt.Errorf("qt: Null[%T].Value element %d: %w", n.V, i, err)
			}
			parts[i] = s
		}
		return "{" + strings.Join(parts, ",") + "}", nil
	}
	return sql.Null[T]{V: n.V, Valid: true}.Value()
}

// MarshalJSON encodes NULL as null and a value as the value itself.
func (n Null[T]) MarshalJSON() ([]byte, error) {
	if !n.Valid {
		return []byte("null"), nil
	}
	return json.Marshal(n.V)
}

// UnmarshalJSON decodes null as NULL and anything else as a value.
func (n *Null[T]) UnmarshalJSON(b []byte) error {
	if isJSONNull(b) {
		*n = Null[T]{}
		return nil
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*n = Null[T]{V: v, Valid: true}
	return nil
}

// holdsNull marks Null as a type that can represent a JSON null, so an
// Opt[Null[T]] sets itself when the key is present with a null.
func (Null[T]) holdsNull() {}

// Opt is an optional value: unset means "leave out". It is distinct from
// Null so that "do not touch this column" and "set it to NULL" cannot be
// confused.
type Opt[T any] struct {
	V   T
	Set bool
}

// Of returns a set Opt.
func Of[T any](v T) Opt[T] { return Opt[T]{V: v, Set: true} }

// Unset returns an absent Opt.
func Unset[T any]() Opt[T] { return Opt[T]{} }

// OptSome lifts an Opt[T] into an Opt[Null[T]], holding Some(V) when set and
// staying unset otherwise. It bridges an optional non-null input (a query
// filter, or an assignment without NULL clearing) to a nullable column's EqIf,
// GtIf, BetweenIf, ToIf, and ToOrDefault methods.
func OptSome[T any](o Opt[T]) Opt[Null[T]] {
	if !o.Set {
		return Opt[Null[T]]{}
	}
	return Opt[Null[T]]{V: Some(o.V), Set: true}
}

// FromPtr turns a pointer into a Null: nil is NULL, otherwise a copy of the
// pointed-to value. It is the bridge from APIs that model optionality with
// pointers (JSON payloads, protobuf) to QLX's explicit Null[T].
func FromPtr[T any](p *T) Null[T] {
	if p == nil {
		return Null[T]{}
	}
	return Null[T]{V: *p, Valid: true}
}

// Parse decodes text into T via (*T).UnmarshalText. For generated ID aliases
// such as db.UserID, qt.Parse[db.UserID](s) infers the pointer constraint
// automatically without naming the underlying IDSpace marker, while preserving
// cross-table validation (ErrBadID). It also works for any other type whose
// pointer implements encoding.TextUnmarshaler (Date, TimeOfDay, Interval,
// netip.Addr, ...).
func Parse[T any, PT interface {
	*T
	encoding.TextUnmarshaler
}](s string) (T, error) {
	var v T
	if err := PT(&v).UnmarshalText([]byte(s)); err != nil {
		var zero T
		return zero, err
	}
	return v, nil
}
