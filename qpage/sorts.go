package qpage

import (
	"crypto/sha256"
	"encoding"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"unsafe"

	q "github.com/noobmaisfier/qlx"
	"github.com/noobmaisfier/qlx/qt"
)

// Key is one column of a sort, with its direction.
type Key struct {
	schema string
	table  string
	col    string
	desc   bool
	typ    reflect.Type
	def    q.KeyDef
	decode func(json.RawMessage) (q.Key, error)
}

func formatQual(schema, table, col string) string {
	switch {
	case schema != "" && table != "":
		return schema + "." + table + "." + col
	case table != "":
		return table + "." + col
	default:
		return col
	}
}

func (k Key) qualName() string { return formatQual(k.schema, k.table, k.col) }
func (k Key) id() string       { return k.schema + "\x00" + k.table + "\x00" + k.col }

// Asc and Desc declare a key column. The column must be NOT NULL; its Go type
// is the type of the matching field of the row.
func Asc[T any](col q.Operand[T]) Key { return newKey(q.KeyAsc(col), false) }

// Desc declares a key ordered descending.
func Desc[T any](col q.Operand[T]) Key { return newKey(q.KeyDesc(col), true) }

func newKey[T any](kc q.KeyCol[T], desc bool) Key {
	schema, table, col := kc.ColumnSource()
	return Key{
		schema: schema, table: table, col: col, desc: desc,
		typ: reflect.TypeFor[T](), def: kc,
		decode: func(raw json.RawMessage) (q.Key, error) {
			var v T
			// A literal null is never emitted for a (NOT NULL) key: Page
			// refuses null key values before sealing. json.Unmarshal into
			// &v would silently leave v zeroed, paging from a bogus value.
			if strings.TrimSpace(string(raw)) == "null" {
				return q.Key{}, errors.New("qpage: cursor key is null")
			}
			// Non-finite floats are encoded as a JSON string sentinel
			// ("+Inf"/"-Inf"/"NaN") because they are not valid JSON numbers.
			// Only those three exact forms marshalKeyValue emits are read
			// back; strconv.ParseFloat would also accept "Infinity",
			// "1_000.5", "0x1p4" and finite numbers as strings, none of
			// which sealCursor ever produces.
			// A float type with its own JSON/Text pair mints its own
			// string form ("pct:1.5"), which the sentinel branch must
			// not intercept: the pair round-trips through
			// json.Unmarshal below, sentinels only for plain floats.
			if isFloatKind(reflect.TypeFor[T]().Kind()) && !hasMarshaler(reflect.TypeFor[T](), reflect.PointerTo(reflect.TypeFor[T]())) && len(raw) > 0 && raw[0] == '"' {
				var s string
				if err := json.Unmarshal(raw, &s); err != nil {
					return q.Key{}, err
				}
				var f float64
				switch s {
				case "+Inf":
					f = math.Inf(1)
				case "-Inf":
					f = math.Inf(-1)
				case "NaN":
					f = math.NaN()
				default:
					return q.Key{}, fmt.Errorf("qpage: cursor key %q is not a canonical non-finite float sentinel", s)
				}
				reflect.ValueOf(&v).Elem().SetFloat(f)
				return kc.After(v), nil
			}
			// A nil *inner embed of an unexported type cannot be set by
			// encoding/json ("cannot set embedded pointer to unexported
			// struct type"); keyRoundTrips accepts such embeds by their
			// exported subtree, so allocate them here (unsafe alias, as
			// in qjson.DecodeQuery) before decoding.
			allocateEmbeddedPointers(reflect.ValueOf(&v).Elem())
			if err := json.Unmarshal(raw, &v); err != nil {
				return q.Key{}, err
			}
			return kc.After(v), nil
		},
	}
}

func isFloatKind(k reflect.Kind) bool { return k == reflect.Float32 || k == reflect.Float64 }

func floatBitSize(k reflect.Kind) int {
	if k == reflect.Float32 {
		return 32
	}
	return 64
}

// marshalKeyValue encodes a cursor key value. Non-finite floats (±Inf, NaN),
// which PostgreSQL accepts but encoding/json refuses, are encoded as a JSON
// string sentinel via strconv.FormatFloat; finite floats keep plain numbers.
func marshalKeyValue(v any) ([]byte, error) {
	rv := reflect.ValueOf(v)
	if rv.IsValid() && isFloatKind(rv.Kind()) {
		f := rv.Float()
		if math.IsInf(f, 0) || math.IsNaN(f) {
			return json.Marshal(strconv.FormatFloat(f, 'g', -1, floatBitSize(rv.Kind())))
		}
	}
	return json.Marshal(v)
}

// Option declares a sort, a tiebreak or the sizes.
type Option interface{ apply(*decl) }

type decl struct {
	sorts    []namedSort
	tiebreak []Key
	def, max int
}

type namedSort struct {
	name string
	keys []Key
}

type optFunc func(*decl)

func (f optFunc) apply(d *decl) { f(d) }

// Sort declares a sort a client may ask for by name. The first one declared is
// the default.
func Sort(name string, keys ...Key) Option {
	return optFunc(func(d *decl) { d.sorts = append(d.sorts, namedSort{name, keys}) })
}

// Tiebreak adds keys at the end of every sort (a sort that already has the
// column keeps its own), which makes the order total. Use the primary key.
func Tiebreak(keys ...Key) Option {
	return optFunc(func(d *decl) { d.tiebreak = append(d.tiebreak, keys...) })
}

// Sizes sets the default and the maximum page size (20 and 100 otherwise).
func Sizes(def, max int) Option {
	return optFunc(func(d *decl) { d.def, d.max = def, max })
}

type sortDef struct {
	sig    string
	name   string
	keys   []Key
	fields [][]int        // by name: index path of each key's field in the row
	cols   []reflect.Type // by position: the type of each scanned column of the row; nil when by name
}

// targeter is what a row scanned by position implements: generated rows, qlx.Tuple1..8
// and the structs marked //qlx:row.
type targeter interface{ ScanTargets() []any }

// SortSet is a set of sorts over one row type. It is safe for concurrent use.
type SortSet[R any] struct {
	sorts    []*sortDef
	byName   map[string]*sortDef
	def, max int
}

// Sorts declares the sorts over the row type R. A declaration that cannot work
// panics, as regexp.MustCompile does: no sort, a duplicate name, a key that is
// an expression, a key with no field in R or of another type, a nullable key.
func Sorts[R any](opts ...Option) *SortSet[R] {
	s, err := newSorts[R](opts)
	if err != nil {
		panic(err)
	}
	return s
}

// isNilOption reports whether o is nil, including a typed nil (a nil func,
// pointer, map, slice or chan wrapped in the Option interface), which an
// o == nil check misses and whose apply would panic with a nil dereference.
func isNilOption(o Option) bool {
	if o == nil {
		return true
	}
	v := reflect.ValueOf(o)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice, reflect.UnsafePointer:
		return v.IsNil()
	}
	return false
}

func newSorts[R any](opts []Option) (*SortSet[R], error) {
	var d decl
	for _, o := range opts {
		if isNilOption(o) {
			return nil, errors.New("qpage: a nil Option was passed to Sorts")
		}
		o.apply(&d)
	}
	if len(d.sorts) == 0 {
		return nil, errors.New("qpage: declare at least one Sort")
	}
	rt := reflect.TypeFor[R]()
	if rt.Kind() != reflect.Struct {
		return nil, fmt.Errorf("qpage: the row type %s is not a struct", rt)
	}
	// A row that implements ScanTargets is scanned by position, so its keys are
	// found by position; any other struct is scanned by name (db tag or field
	// name). qpage follows the rule pgxexec follows for the same type.
	var cols []reflect.Type
	var fields map[string][]int
	if tg, ok := any(new(R)).(targeter); ok {
		for i, ptr := range tg.ScanTargets() {
			rv := reflect.ValueOf(ptr)
			if !rv.IsValid() || rv.Kind() != reflect.Pointer || rv.IsNil() {
				return nil, fmt.Errorf("qpage: %s.ScanTargets()[%d] is not a non-nil pointer", rt, i)
			}
			cols = append(cols, rv.Type().Elem())
		}
	} else {
		var err error
		fields, err = rowFields(rt)
		if err != nil {
			return nil, err
		}
	}
	if d.def <= 0 {
		d.def = DefaultSize
	}
	if d.max <= 0 {
		d.max = DefaultMax
	}
	if int64(d.max) >= math.MaxInt64 {
		d.max = math.MaxInt - 1
	}
	if d.def > d.max {
		d.def = d.max
	}
	seenTie := map[string]bool{}
	for _, k := range d.tiebreak {
		if k.col == "" {
			return nil, errors.New("qpage: tiebreak: a key must be a plain column, not an expression")
		}
		if seenTie[k.id()] {
			return nil, fmt.Errorf("qpage: tiebreak: column %s is a key twice", k.col)
		}
		seenTie[k.id()] = true
	}
	s := &SortSet[R]{byName: map[string]*sortDef{}, def: d.def, max: d.max}
	for _, ns := range d.sorts {
		if ns.name == "" || strings.ContainsAny(ns.name, ", ") {
			return nil, fmt.Errorf("qpage: sort name %q is empty or contains a comma or a space", ns.name)
		}
		if s.byName[ns.name] != nil {
			return nil, fmt.Errorf("qpage: sort %q declared twice", ns.name)
		}
		if len(ns.keys) == 0 {
			return nil, fmt.Errorf("qpage: sort %q has no key", ns.name)
		}
		sd := &sortDef{name: ns.name, cols: cols}
		seen := map[string]bool{}
		addKey := func(k Key, fromTiebreak bool) error {
			if k.col == "" {
				return fmt.Errorf("qpage: sort %q: a key must be a plain column, not an expression", ns.name)
			}
			if seen[k.id()] {
				if fromTiebreak {
					return nil // the tiebreak column is already a key of this sort
				}
				return fmt.Errorf("qpage: sort %q: column %s is a key twice", ns.name, k.col)
			}
			seen[k.id()] = true
			if isNullType(k.typ) {
				return fmt.Errorf("qpage: sort %q: %s is nullable (%s); a key must be NOT NULL", ns.name, k.col, k.typ)
			}
			if !keyRoundTrips(k.typ) {
				return fmt.Errorf("qpage: sort %q: %s does not survive the cursor round-trip as declared (an unexported or `json:\"-\"` struct field, a map key encoding/json cannot use, an interface, or a Marshal/Unmarshal method without its usable pair); use a scalar key or a type with a complete MarshalJSON/UnmarshalJSON or MarshalText/UnmarshalText pair", ns.name, k.typ)
			}
			if cols != nil {
				sd.keys = append(sd.keys, k) // the position is known once the SELECT is
				return nil
			}
			idx, ok := fields[strings.ToLower(k.col)]
			if !ok {
				return fmt.Errorf("qpage: sort %q: %s has no field for column %s (tag a field with `db:\"%s\"`)", ns.name, rt, k.col, k.col)
			}
			if ft := rt.FieldByIndex(idx).Type; ft != k.typ {
				return fmt.Errorf("qpage: sort %q: column %s is %s but the field of %s is %s", ns.name, k.col, k.typ, rt, ft)
			}
			sd.keys = append(sd.keys, k)
			sd.fields = append(sd.fields, idx)
			return nil
		}
		for _, k := range ns.keys {
			if err := addKey(k, false); err != nil {
				return nil, err
			}
		}
		for _, k := range d.tiebreak {
			if err := addKey(k, true); err != nil {
				return nil, err
			}
		}
		s.sorts = append(s.sorts, sd)
		s.byName[sd.name] = sd
	}
	sig := sortSetSig(s.sorts)
	for _, sd := range s.sorts {
		sd.sig = sig
	}
	return s, nil
}

func sortSetSig(sorts []*sortDef) string {
	h := sha256.New()
	for _, sd := range sorts {
		h.Write([]byte(sd.name))
		h.Write([]byte{0})
		for _, k := range sd.keys {
			dir := byte('a')
			if k.desc {
				dir = 'd'
			}
			h.Write([]byte{dir, 0})
			h.Write([]byte(k.id()))
			h.Write([]byte{0})
			h.Write([]byte(k.typ.String()))
			h.Write([]byte{0})
		}
		h.Write([]byte{1})
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8])
}

// isNullType reports whether a key type can hold SQL NULL: a pointer, a qt
// Null/Opt, a database/sql Null*, or a pgtype with a Valid field.
func isNullType(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer {
		return true
	}
	pkg, name := t.PkgPath(), t.Name()
	if pkg == "github.com/noobmaisfier/qlx/qt" && (strings.HasPrefix(name, "Null[") || strings.HasPrefix(name, "Opt[")) {
		return true
	}
	if pkg == "database/sql" && strings.HasPrefix(name, "Null") {
		return true
	}
	if strings.HasPrefix(pkg, "github.com/jackc/pgx/") && strings.HasSuffix(pkg, "/pgtype") && t.Kind() == reflect.Struct {
		if f, ok := t.FieldByName("Valid"); ok && f.Type.Kind() == reflect.Bool {
			return true
		}
	}
	return false
}

var (
	jsonMarshaler   = reflect.TypeFor[json.Marshaler]()
	jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()
	textMarshaler   = reflect.TypeFor[encoding.TextMarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// keyRoundTrips reports whether a value of t survives the cursor: Page stores
// each key value with json.Marshal (marshalKeyValue) and Window decodes it with
// json.Unmarshal into the same type. A struct field encoding/json does not
// carry — an unexported non-embedded field, or an exported field tagged
// `json:"-"` (embedded fields included) — would come back zeroed, and the
// keyset predicate would then page from a value that is not the last row's.
// A type with its own JSON or text methods is trusted only when the pair
// encoding/json will actually use in this type's context is complete and
// usable: Marshal on the value as encountered (a *T field can use a
// pointer-receiver Marshal, a T field cannot — the cursor stores values
// in an any) with a pointer-receiver Unmarshal on the terminal base type
// (a value-receiver Unmarshal mutates only a copy). Half a pair —
// MarshalJSON alone, MarshalText alone, an Unmarshal with no usable
// Marshal, or a JSON half paired with a text half — refuses the type here
// instead of falling through to its underlying fields, whose default form
// is not the custom form. An unexported *struct embed is judged only
// where the cursor's pre-allocation walk can reach it (along value
// structs and value embeds from the root); anywhere the decoder creates
// the container (a slice/map element, behind a named or exported
// pointer) it would be accepted at declaration and then fail every
// reopen, so it is refused here instead. Scalars and containers of
// round-tripping types are fine; anything else (an interface, a func...)
// is not. Map keys follow encoding/json's own rule in map-key context
// (see validMapKeyType).
func keyRoundTrips(t reflect.Type) bool {
	return keyRoundTripsSeen(t, map[roundTripSeen]bool{}, true)
}

// validMapKeyType reports whether kt survives as a JSON map key. Keys are
// copied out of the map, so a pointer-receiver MarshalText cannot be used
// to mint the cursor: the marshal side is kt's value method set (or the
// builtin string/integer form), while the decode side allocates the key
// and can use a pointer TextUnmarshaler — which also means a pointer
// TextUnmarshaler hijacks the decode of an otherwise builtin key.
func validMapKeyType(kt reflect.Type) bool {
	textPair := kt.Implements(textMarshaler) &&
		reflect.PointerTo(kt).Implements(textUnmarshaler) && !kt.Implements(textUnmarshaler)
	switch kt.Kind() {
	case reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		if kt.Implements(textMarshaler) {
			return textPair
		}
		return !reflect.PointerTo(kt).Implements(textUnmarshaler)
	default:
		return textPair
	}
}

// jsonInnerShaper is qt's transparent-wrapper hint (see qjson's strict
// walker): JSONInner() names the type the wrapper's UnmarshalJSON
// decodes into a fresh variable.
type jsonInnerShaper interface{ JSONInner() reflect.Type }

// jsonInnerOf returns the JSONInner type of t (value or pointer
// receiver), if t declares one.
func jsonInnerOf(t reflect.Type) (reflect.Type, bool) {
	if s, ok := reflect.Zero(t).Interface().(jsonInnerShaper); ok {
		if in := s.JSONInner(); in != nil {
			return in, true
		}
	}
	if s, ok := reflect.New(t).Interface().(jsonInnerShaper); ok {
		if in := s.JSONInner(); in != nil {
			return in, true
		}
	}
	return nil, false
}

// hasMarshaler reports whether t or *t implements any of the four
// Marshal/Unmarshal (JSON or text) interfaces.
func hasMarshaler(t, pt reflect.Type) bool {
	return pt.Implements(jsonMarshaler) || pt.Implements(jsonUnmarshaler) ||
		pt.Implements(textMarshaler) || pt.Implements(textUnmarshaler) ||
		t.Implements(jsonMarshaler) || t.Implements(jsonUnmarshaler) ||
		t.Implements(textMarshaler) || t.Implements(textUnmarshaler)
}

// keyRoundTripsSeen is keyRoundTrips with the set of types on the current
// recursion path. A recursive type (type Node struct{ Next *Node }) without
// its own marshalers would otherwise recurse forever and overflow the stack
// at Sorts time. A back-edge to a type already being checked counts as
// round-tripping (coinductive reading): a finite JSON value cannot nest
// infinitely, so the cycle can only be closed by a finite value whose other
// fields are checked on the way down — an unexported or unround-trippable
// sibling field still makes the whole type fail.
type roundTripSeen struct {
	t     reflect.Type
	alloc bool
}

func keyRoundTripsSeen(t reflect.Type, seen map[roundTripSeen]bool, allocOK bool) bool {
	keySeen := roundTripSeen{t: t, alloc: allocOK}
	if seen[keySeen] {
		return true
	}
	// The pair encoding/json will use in this type's context. Marshal is
	// called on the value as encountered (a *T field's *T method set, a
	// plain T field's value method set). Decode always ends at *base —
	// the decoder allocates through any pointer chain and calls the
	// pointer-receiver Unmarshal there — so unmarshal is usable exactly
	// when *base has it and base does not (a value-receiver Unmarshal
	// mutates only a copy). JSON takes precedence over text per side.
	base := t
	for base.Kind() == reflect.Pointer {
		base = base.Elem()
	}
	ptBase := reflect.PointerTo(base)
	marshalJSON := t.Implements(jsonMarshaler)
	marshalText := !marshalJSON && t.Implements(textMarshaler)
	unmarshalJSON := ptBase.Implements(jsonUnmarshaler) && !base.Implements(jsonUnmarshaler)
	unmarshalText := !unmarshalJSON &&
		ptBase.Implements(textUnmarshaler) && !base.Implements(textUnmarshaler)
	if marshalJSON && unmarshalJSON || marshalText && unmarshalText {
		// A transparent wrapper (qt.JSONB/Opt/Null/Range/Multirange, and
		// embeds promoting them) decodes its inner type into a fresh
		// variable inside its own UnmarshalJSON, beyond the reach of
		// the cursor's pre-allocation walk — which also stops at any
		// marshaler. Judge the inner type with allocOK=false instead
		// of trusting the pair, exactly as a plain field's contents
		// are judged. A custom pair with no JSONInner keeps the trust.
		if inner, ok := jsonInnerOf(base); ok {
			seen[keySeen] = true
			defer delete(seen, keySeen)
			return keyRoundTripsSeen(inner, seen, false)
		}
		return true
	}
	// Half a pair (any of the four methods in either method set, including
	// a JSON half facing a text half) must not fall through to the
	// structural check below — the default form is not the custom form.
	if hasMarshaler(t, reflect.PointerTo(t)) {
		return false
	}
	switch t.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return true
	case reflect.Slice, reflect.Array, reflect.Pointer:
		seen[keySeen] = true
		defer delete(seen, keySeen)
		// Only a pointer preserves pre-allocation reachability (the
		// parent context already decided whether this pointer may be
		// followed); slice/array elements are created by the decoder.
		return keyRoundTripsSeen(t.Elem(), seen, allocOK && t.Kind() == reflect.Pointer)
	case reflect.Map:
		seen[keySeen] = true
		defer delete(seen, keySeen)
		if !validMapKeyType(t.Key()) {
			return false
		}
		return keyRoundTripsSeen(t.Elem(), seen, false)
	case reflect.Struct:
		seen[keySeen] = true
		defer delete(seen, keySeen)
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.Anonymous {
				if f.Tag.Get("json") == "-" {
					// encoding/json discards the field (and, for an
					// embed, everything it would have promoted).
					return false
				}
				if !f.IsExported() {
					// An anonymous field of an unexported struct type
					// is flattened by encoding/json: its exported
					// fields carry. Judge the exported subtree
					// (deref a *inner embed) instead of refusing
					// the embed itself; an unexported non-struct
					// embed carries nothing and is lost. A *inner
					// embed is only settable when this context is
					// reachable by the cursor's pre-allocation walk.
					ft := f.Type
					for ft.Kind() == reflect.Pointer {
						ft = ft.Elem()
					}
					if ft.Kind() != reflect.Struct || (f.Type.Kind() == reflect.Pointer && !allocOK) || !keyRoundTripsSeen(ft, seen, allocOK) {
						return false
					}
					continue
				}
				// An exported value embed keeps reachability; a
				// pointer embed breaks it for anything nested inside
				// (the decoder allocates the embed, then cannot set
				// an unexported *inner inside it).
				if !keyRoundTripsSeen(f.Type, seen, allocOK && f.Type.Kind() != reflect.Pointer) {
					return false
				}
				continue
			}
			// A named value struct field keeps reachability (the
			// pre-allocation walk follows it); every other field kind
			// (pointer, slice, map, array) breaks it.
			if !f.IsExported() || f.Tag.Get("json") == "-" || !keyRoundTripsSeen(f.Type, seen, allocOK && f.Type.Kind() == reflect.Struct) {
				return false
			}
		}
		return true
	}
	return false
}

// allocateEmbeddedPointers allocates nil anonymous embedded pointers to
// structs under v (an addressable struct value) that encoding/json cannot
// set itself: a *inner embed of an unexported type. It walks anonymous
// embeds (value or pointer) and exported named struct fields, never follows
// a nil named pointer (the decoder allocates those itself when the field is
// present), and stops at a type already on the path so a recursive embed
// does not allocate forever. Same unsafe-alias allocation as
// qjson.queryFieldValue for DecodeQuery.
func allocateEmbeddedPointers(v reflect.Value) {
	allocateEmbeddedPointersSeen(v, map[reflect.Type]bool{})
}

func allocateEmbeddedPointersSeen(v reflect.Value, seen map[reflect.Type]bool) {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct || !v.CanAddr() {
		return
	}
	t := v.Type()
	if hasMarshaler(t, reflect.PointerTo(t)) {
		return // a custom Marshal/Unmarshal pair owns this value's form
	}
	if seen[t] {
		return
	}
	seen[t] = true
	defer delete(seen, t)
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Tag.Get("json") == "-" {
			continue
		}
		fv := v.Field(i)
		if f.Anonymous {
			ft := f.Type
			if fv.Kind() == reflect.Pointer {
				et := ft
				for et.Kind() == reflect.Pointer {
					et = et.Elem()
				}
				if et.Kind() != reflect.Struct {
					continue
				}
				if fv.IsNil() {
					if f.IsExported() {
						continue // the decoder allocates exported embeds itself
					}
					nv := reflect.New(et)
					switch {
					case fv.CanSet():
						fv.Set(nv)
					case fv.CanAddr():
						reflect.NewAt(ft, unsafe.Pointer(fv.UnsafeAddr())).Elem().Set(nv)
					default:
						continue
					}
				}
				allocateEmbeddedPointersSeen(fv, seen)
				continue
			}
			if ft.Kind() == reflect.Struct {
				allocateEmbeddedPointersSeen(fv, seen)
			}
			continue
		}
		if !f.IsExported() {
			continue
		}
		switch f.Type.Kind() {
		case reflect.Struct:
			allocateEmbeddedPointersSeen(fv, seen)
		case reflect.Pointer:
			if f.Type.Elem().Kind() == reflect.Struct && !fv.IsNil() {
				allocateEmbeddedPointersSeen(fv, seen)
			}
		}
	}
}

// rowFields maps a lower-cased column name to the index path of its field, the
// way pgxexec scans a row: the `db` tag or the field name; an embedded struct
// without a tag is flattened; unexported fields and "-" are skipped.
func rowFields(rt reflect.Type) (map[string][]int, error) {
	out := map[string][]int{}
	var walk func(t reflect.Type, path []int) error
	walk = func(t reflect.Type, path []int) error {
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			at := append(append([]int(nil), path...), i)
			if f.Anonymous && f.Type.Kind() == reflect.Struct && f.Tag.Get("db") == "" {
				if err := walk(f.Type, at); err != nil {
					return err
				}
				continue
			}
			if !f.IsExported() {
				continue
			}
			name := f.Name
			if tag, ok := f.Tag.Lookup("db"); ok {
				if tag == "-" {
					continue
				}
				name = tag
			}
			key := strings.ToLower(name)
			if _, dup := out[key]; dup {
				return fmt.Errorf("qpage: %s: two struct fields map to column %s (tag one `db:\"-\"` or give it a distinct `db:\"...\"` tag)", rt, key)
			}
			out[key] = at
		}
		return nil
	}
	if err := walk(rt, nil); err != nil {
		return nil, err
	}
	return out, nil
}

// Names lists the sorts a client may ask for, the default first.
func (s *SortSet[R]) Names() []string {
	if s == nil {
		return nil
	}
	out := make([]string, len(s.sorts))
	for i, sd := range s.sorts {
		out[i] = sd.name
	}
	return out
}

// Window decodes the request into the pieces of the query. An unknown sort is
// an error wrapping ErrSort; a cursor that does not belong is ErrCursor; a
// missing SetSecret is ErrCursorKey, whatever the page.
func (s *SortSet[R]) Window(req Request) (Window, error) {
	if s == nil || len(s.sorts) == 0 {
		return Window{}, errors.New("qpage: SortSet has no sorts (build one with Sorts)")
	}
	if err := CheckSecret(); err != nil {
		return Window{}, err // on the first page too: a cursor is made only when a next page exists
	}
	sd := s.sorts[0]
	if req.Sort != "" {
		if sd = s.byName[req.Sort]; sd == nil {
			return Window{}, fmt.Errorf("%w: unknown sort %q (allowed: %s)", ErrSort, req.Sort, strings.Join(s.Names(), ", "))
		}
	}
	size := req.Size
	switch {
	case size <= 0:
		size = s.def
	case size > s.max:
		size = s.max
	}
	defs := make([]q.KeyDef, len(sd.keys))
	for i, k := range sd.keys {
		defs[i] = k.def
	}
	limit := int64(size) + 1
	if limit <= 0 {
		limit = math.MaxInt64
	}
	w := Window{Order: q.KeyOrder(defs...), Limit: limit, size: size, sort: sd}
	if req.Cursor == "" {
		return w, nil
	}
	raws, err := openCursor(req.Cursor, sd.sig, sd.name)
	if err != nil {
		return Window{}, err
	}
	if len(raws) != len(sd.keys) {
		return Window{}, ErrCursor
	}
	keys := make([]q.Key, len(raws))
	for i, raw := range raws {
		if keys[i], err = sd.keys[i].decode(raw); err != nil {
			return Window{}, ErrCursor
		}
	}
	w.After = q.After(keys...)
	return w, nil
}

// Page cuts the rows the query returned (at most Window.Limit of them) into
// the items of the page and the next cursor.
func (s *SortSet[R]) Page(w Window, rows []R) (Page[R], error) {
	if s == nil || len(s.sorts) == 0 {
		return Page[R]{}, errors.New("qpage: SortSet has no sorts (build one with Sorts)")
	}
	if w.sort == nil || s.byName[w.sort.name] != w.sort {
		return Page[R]{}, errors.New("qpage: Window not made by this SortSet")
	}
	if len(rows) <= w.size {
		if rows == nil {
			rows = []R{}
		}
		return Page[R]{Items: rows}, nil
	}
	items := rows[:w.size:w.size]
	vals := make([]json.RawMessage, len(w.sort.keys))
	var last reflect.Value
	var targets []any
	if w.sort.cols != nil {
		if w.pos == nil {
			return Page[R]{}, errors.New("qpage: Window.Apply was not called on this Window")
		}
		targets = any(&items[len(items)-1]).(targeter).ScanTargets()
		if len(targets) != len(w.sort.cols) {
			return Page[R]{}, fmt.Errorf("qpage: ScanTargets returned %d pointers, then %d", len(w.sort.cols), len(targets))
		}
	} else {
		last = reflect.ValueOf(&items[len(items)-1]).Elem()
	}
	for i := range w.sort.keys {
		var v any
		if targets != nil {
			v = reflect.ValueOf(targets[w.pos[i]]).Elem().Interface()
		} else {
			v = last.FieldByIndex(w.sort.fields[i]).Interface()
		}
		if isNullKeyValue(v) {
			return Page[R]{}, fmt.Errorf("qpage: key %s is NULL; a key must be NOT NULL", w.sort.keys[i].col)
		}
		b, err := marshalKeyValue(v)
		if err != nil {
			return Page[R]{}, fmt.Errorf("qpage: key %s is not encodable: %w", w.sort.keys[i].col, err)
		}
		if string(b) == "null" {
			// A custom marshaler can still encode a null-ish value that
			// isNullKeyValue did not recognise; never seal a cursor the
			// next request must refuse.
			return Page[R]{}, fmt.Errorf("qpage: key %s is NULL; a key must be NOT NULL", w.sort.keys[i].col)
		}
		vals[i] = b
	}
	next, err := sealCursor(w.sort.sig, w.sort.name, vals)
	if err != nil {
		return Page[R]{}, err
	}
	return Page[R]{Items: items, Next: next}, nil
}

func isNullKeyValue(v any) bool {
	if v == nil {
		return true
	}
	if o, ok := v.(interface{ IsSet() bool }); ok && !o.IsSet() {
		return true
	}
	switch x := v.(type) {
	case interface{ IsNull() bool }:
		return x.IsNull()
	case qt.RangeReader:
		return x.RangeIsNull()
	case qt.MultirangeReader:
		return x.MultirangeIsNull()
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map,
		reflect.Pointer, reflect.Slice, reflect.UnsafePointer:
		return rv.IsNil()
	}
	return false
}

// The cursor is base64url(version | JSON{s: sort set sig, n: sort name, k: key values} | MAC):
// signed, so a client cannot forge key values, and bound to its SortSet and
// sort name, so it cannot be replayed against another.
const version = 1

type cursorBody struct {
	S string            `json:"s,omitempty"`
	N string            `json:"n"`
	K []json.RawMessage `json:"k"`
}

func sealCursor(sig, sortName string, vals []json.RawMessage) (string, error) {
	body, err := json.Marshal(cursorBody{S: sig, N: sortName, K: vals})
	if err != nil {
		return "", err
	}
	out := append([]byte{version}, body...)
	tag, err := sign(out)
	if err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(append(out, tag...))
	if len(encoded) > maxCursorLen {
		// openCursor rejects anything over maxCursorLen, so sealing a
		// longer cursor would hand the client a token the next request
		// must refuse: fail here, where the sort key is still in hand.
		return "", fmt.Errorf("qpage: cursor exceeds %d bytes encoded (the sort key values are too large to page by cursor)", maxCursorLen)
	}
	return encoded, nil
}

// maxCursorLen bounds the encoded cursor length to prevent unbounded memory
// allocation on untrusted requests.
const maxCursorLen = 16384

func openCursor(s, sig, sortName string) ([]json.RawMessage, error) {
	if len(s) > maxCursorLen {
		return nil, ErrCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(raw) < 1+macLen || raw[0] != version {
		return nil, ErrCursor
	}
	signed, tag := raw[:len(raw)-macLen], raw[len(raw)-macLen:]
	ok, err := verify(signed, tag)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrCursor
	}
	var b cursorBody
	if json.Unmarshal(signed[1:], &b) != nil || b.N != sortName || b.S != sig {
		return nil, ErrCursor
	}
	for _, k := range b.K {
		if strings.TrimSpace(string(k)) == "null" {
			// Never emitted for a valid key (see Page); decoding it
			// would leave the key zeroed instead of failing.
			return nil, ErrCursor
		}
	}
	return b.K, nil
}
