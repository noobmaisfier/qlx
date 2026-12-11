package qlx

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/noobmaisfier/qlx/qt"
)

// ABI1 is referenced by generated code. A generator that emits a newer ABI
// references a symbol this runtime does not have, so a mismatched generator
// and runtime fail to compile instead of misbehaving.
const ABI1 = 1

// Supported dialect versions.
const (
	PG16 = 16
	PG17 = 17
	PG18 = 18
	PG19 = 19
)

// Dialect selects the PostgreSQL major version the SQL is rendered for.
// The zero value targets the newest supported version.
type Dialect struct{ Version int }

func (d Dialect) version() int {
	if d.Version == 0 {
		return PG19
	}
	return d.Version
}

// node is the internal AST. It is sealed: callers cannot create nodes, so
// no code path can inject SQL text.
type node interface{ render(b *builder) }

type slot struct {
	value any
	param int // > 0: bound later through Binding
}

type builder struct {
	sb       strings.Builder
	slots    []slot
	paramPos map[int]int
	version  int
	err      error
	scopes   [][]string
	// noWindow > 0 while rendering a clause that forbids window functions.
	colHook  func(colRef) // set on probe builders (grouping check)
	aggDepth int          // > 0 inside a grouping aggregate call
	sawAgg   bool
	winCall  bool     // the next aggNode is a window function call
	windows  []string // named windows of the SELECT being rendered
	noWindow int
	// hash mode: instead of building SQL text the builder hashes it (the
	// bytes that would have been written) and collects the argument slots.
	// This is how a statement finds its cached rendering without rendering.
	hash   bool
	h1, h2 uint64
	// inline > 0: arguments are written into the text as literals (COPY).
	inline int
}

func newBuilder(d Dialect) *builder {
	return &builder{version: d.version(), paramPos: map[int]int{}}
}

func (b *builder) fail(err error) {
	if b.err == nil {
		b.err = err
	}
}

func (b *builder) write(s string) {
	if b.hash {
		b.mix(s)
		return
	}
	b.sb.WriteString(s)
}

func (b *builder) ident(name string) {
	if b.hash {
		if name == "" || len(name) > maxIdentBytes || !utf8.ValidString(name) || strings.IndexByte(name, 0) >= 0 {
			b.fail(fmt.Errorf("%w: %q", ErrInvalidIdent, name))
			return
		}
		b.mixByte('"')
		if strings.IndexByte(name, '"') < 0 {
			b.mix(name)
		} else {
			for i := 0; i < len(name); i++ {
				if name[i] == '"' {
					b.mix(`""`)
				} else {
					b.mixByte(name[i])
				}
			}
		}
		b.mixByte('"')
		return
	}
	q, err := quoteIdent(name)
	if err != nil {
		b.fail(err)
		return
	}
	b.sb.WriteString(q)
}

type argValuer interface{ QLXArg() any }

func normalizeArg(v any) any {
	// A wrapper (qt.Null[qt.ID[T]]) hands back another argValuer; two hops
	// reach every value type this library defines.
	for i := 0; i < 3; i++ {
		a, ok := v.(argValuer)
		if !ok {
			break
		}
		if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return nil
		}
		v = a.QLXArg()
	}
	return v
}

// isTypedNil reports whether v is nil or a non-nil interface holding a typed
// nil (a (*T)(nil), a nil map/slice/func/chan, ...). Such a value slips past
// == nil checks, and calling a value-receiver method through it panics, so
// every entry point that receives a caller-supplied interface must test for
// it before invoking any method on it.
func isTypedNil(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice, reflect.UnsafePointer:
		return rv.IsNil()
	}
	return false
}

const qtPkgPath = "github.com/noobmaisfier/qlx/qt"

// maxArgGraphDepth bounds argument-graph traversal in cloneValue and
// domainErrValue. Every hop (pointer, interface, slice/array element, map
// key or value, struct field) charges one level, so pointer/interface/
// container cycles reach the bound quickly instead of recursing forever.
// cloneValue shares values beyond the bound; domainErrValue reports an
// error beyond it (a cyclic graph is never a legitimate argument).
const maxArgGraphDepth = 64

// cloneArg snapshots an argument value so a built statement cannot change
// when the caller later mutates the value it passed (In(vals...), array
// operators, Stmt.Args results), which would break the documented
// immutability of a built statement.
//
// Exactly what is deep-cloned: scalars (nil, bool, string, ints, uints,
// floats, complex) are returned as-is with no reflection. Slices and arrays
// are copied element by element (a []byte, and any slice whose element is a
// scalar, is copied with one reflect.Copy). Maps are copied with cloned
// keys and values. Pointers are replaced by a pointer to a cloned pointee.
// Structs are only recursed into when their type belongs to package qt
// (Range[T] pointer bounds, JSONB[T].V, Null[T].V, ...): the whole struct
// is shallow-copied first and its exported fields are then replaced with
// clones; every other struct (time.Time, user structs, ...) is returned
// as-is, so unexported-only structs keep working. Recursion stops at
// depth 64 (maxArgGraphDepth, charged one per hop: pointer, interface,
// slice/array element, map key/value, struct field), beyond which values
// are shared shallowly rather than cloned. Pointer/interface cycles
// therefore terminate at the bound instead of recursing forever. Nil and
// empty slices/maps are preserved as nil/empty, and named slice/map types
// keep their type.
func cloneArg(v any) any {
	switch v.(type) {
	case nil, bool, string,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, uintptr,
		float32, float64, complex64, complex128:
		return v
	}
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return nil
	}
	return cloneValue(rv, 0).Interface()
}

// cloneSlice is cloneArg for a typed slice held by a constructor.
func cloneSlice[T any](vs []T) []T {
	if vs == nil {
		return nil
	}
	if cp, ok := cloneArg(vs).([]T); ok {
		return cp
	}
	cp := make([]T, len(vs))
	copy(cp, vs)
	return cp
}

func isScalarKind(k reflect.Kind) bool {
	switch k {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128:
		return true
	}
	return false
}

func cloneValue(rv reflect.Value, depth int) reflect.Value {
	if !rv.IsValid() || depth >= maxArgGraphDepth {
		return rv
	}
	switch rv.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128,
		reflect.Chan, reflect.Func, reflect.UnsafePointer:
		return rv
	case reflect.Pointer:
		if rv.IsNil() {
			return rv
		}
		cp := reflect.New(rv.Type().Elem())
		cp.Elem().Set(cloneValue(rv.Elem(), depth+1))
		return cp
	case reflect.Interface:
		if rv.IsNil() {
			return rv
		}
		out := reflect.New(rv.Type()).Elem()
		out.Set(cloneValue(rv.Elem(), depth+1))
		return out
	case reflect.Slice:
		if rv.IsNil() {
			return rv
		}
		cp := reflect.MakeSlice(rv.Type(), rv.Len(), rv.Len())
		if isScalarKind(rv.Type().Elem().Kind()) {
			reflect.Copy(cp, rv)
			return cp
		}
		for i := 0; i < rv.Len(); i++ {
			cp.Index(i).Set(cloneValue(rv.Index(i), depth+1))
		}
		return cp
	case reflect.Array:
		if isScalarKind(rv.Type().Elem().Kind()) {
			return rv // the caller's copy of the array already copies the elements
		}
		cp := reflect.New(rv.Type()).Elem()
		for i := 0; i < rv.Len(); i++ {
			cp.Index(i).Set(cloneValue(rv.Index(i), depth+1))
		}
		return cp
	case reflect.Map:
		if rv.IsNil() {
			return rv
		}
		cp := reflect.MakeMapWithSize(rv.Type(), rv.Len())
		it := rv.MapRange()
		for it.Next() {
			cp.SetMapIndex(cloneValue(it.Key(), depth+1), cloneValue(it.Value(), depth+1))
		}
		return cp
	case reflect.Struct:
		t := rv.Type()
		if t.PkgPath() != qtPkgPath {
			return rv
		}
		needs := false
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			switch f.Type.Kind() {
			case reflect.Slice, reflect.Array, reflect.Map, reflect.Pointer, reflect.Struct, reflect.Interface:
				needs = true
			}
		}
		if !needs {
			return rv // scalar fields only (or none): the value copy is already a snapshot
		}
		cp := reflect.New(t).Elem()
		cp.Set(rv)
		for i := 0; i < t.NumField(); i++ {
			if !t.Field(i).IsExported() {
				continue
			}
			cp.Field(i).Set(cloneValue(rv.Field(i), depth+1))
		}
		return cp
	}
	return rv
}

// domainErr reports whether v is (or contains) a qt ID outside its domain
// (0 <= n < 2^48). qt.ID's QLXArg returns the raw integer with no error
// channel, so the renderer validates here, before normalizeArg unwraps
// the ID. The check recurses through every hop of the argument graph:
// pointers, interfaces, slice/array elements, map keys and values, and
// the exported fields of every struct (qt containers such as Range,
// JSONB and Multirange, and user structs alike). Only an actual qt.ID
// value (package qt, type name starting "ID[") can fail the check, so a
// user type that merely offers an Int64 method never triggers it. The V
// field of a qt.Null[...] or qt.Opt[...] is only checked when it holds a
// value (Valid/Set), as before. Traversal is bounded by
// maxArgGraphDepth with one level charged per hop, so a cyclic argument
// graph fails here with ErrParams instead of hanging.
func domainErr(v any) error {
	switch v.(type) {
	case nil, bool, string,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, uintptr,
		float32, float64, complex64, complex128:
		return nil
	}
	return domainErrValue(reflect.ValueOf(v), 0)
}

var errArgGraphTooDeep = fmt.Errorf("%w: argument graph too deep or cyclic", ErrParams)

func domainErrValue(rv reflect.Value, depth int) error {
	if !rv.IsValid() {
		return nil
	}
	if depth > maxArgGraphDepth {
		return errArgGraphTooDeep
	}
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface:
		if rv.IsNil() {
			return nil
		}
		return domainErrValue(rv.Elem(), depth+1)
	case reflect.Slice, reflect.Array:
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			return nil
		}
		if isScalarKind(rv.Type().Elem().Kind()) {
			return nil
		}
		for i := 0; i < rv.Len(); i++ {
			if err := domainErrValue(rv.Index(i), depth+1); err != nil {
				return err
			}
		}
		return nil
	case reflect.Map:
		if rv.IsNil() {
			return nil
		}
		it := rv.MapRange()
		for it.Next() {
			if err := domainErrValue(it.Key(), depth+1); err != nil {
				return err
			}
			if err := domainErrValue(it.Value(), depth+1); err != nil {
				return err
			}
		}
		return nil
	case reflect.Struct:
		t := rv.Type()
		name := t.Name()
		if t.PkgPath() == qtPkgPath && strings.HasPrefix(name, "ID[") {
			if !rv.CanInterface() {
				return nil
			}
			iv, ok := rv.Interface().(interface{ Int64() int64 })
			if !ok {
				return nil
			}
			if n := iv.Int64(); n < 0 || n >= int64(1)<<48 {
				return fmt.Errorf("%w: %w: id %d outside [0, 2^48)", ErrParams, qt.ErrIDRange, n)
			}
			return nil
		}
		if t.PkgPath() == qtPkgPath && (strings.HasPrefix(name, "Null[") || strings.HasPrefix(name, "Opt[")) && rv.NumField() >= 2 {
			if valid := rv.Field(1); valid.Kind() == reflect.Bool && !valid.Bool() {
				return nil // a NULL/unset renders as nil, whatever V holds
			}
			return domainErrValue(rv.Field(0), depth+1)
		}
		// Every other struct, qt or user-defined: search its exported
		// fields for a qt.ID value. Recursing all structs is safe
		// against false positives because the check above gates on
		// the value's own type (pkgpath qt, name prefix "ID["): a
		// user type with an Int64 method is never treated as an ID.
		for i := 0; i < t.NumField(); i++ {
			if !t.Field(i).IsExported() {
				continue
			}
			if err := domainErrValue(rv.Field(i), depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return nil
}

func (b *builder) arg(v any) {
	if err := domainErr(v); err != nil {
		b.fail(err)
		return
	}
	if b.inline > 0 {
		lit, err := inlineLiteral(v)
		if err != nil {
			b.fail(err)
			return
		}
		b.write(lit)
		return
	}
	b.slots = append(b.slots, slot{value: cloneArg(normalizeArg(v))})
	if b.hash {
		b.mixByte('$')
		b.mixInt(len(b.slots))
		return
	}
	b.sb.WriteByte('$')
	b.sb.WriteString(strconv.Itoa(len(b.slots)))
}

func (b *builder) param(id int) {
	if id <= 0 {
		b.fail(fmt.Errorf("%w: uninitialized parameter (use NewParam)", ErrParams))
		return
	}
	if b.inline > 0 {
		b.fail(fmt.Errorf("%w: a parameter bound later cannot be written as a literal", ErrParams))
		return
	}
	if b.hash {
		pos := 0
		for i, sl := range b.slots {
			if sl.param > 0 && sl.param == id {
				pos = i + 1
				break
			}
		}
		if pos == 0 {
			b.slots = append(b.slots, slot{param: id})
			pos = len(b.slots)
		}
		b.mixByte('$')
		b.mixInt(pos)
		return
	}
	pos, ok := b.paramPos[id]
	if !ok {
		b.slots = append(b.slots, slot{param: id})
		pos = len(b.slots)
		b.paramPos[id] = pos
	}
	b.sb.WriteByte('$')
	b.sb.WriteString(strconv.Itoa(pos))
}

func (b *builder) need(version int, what string) {
	if b.version < version {
		b.fail(fmt.Errorf("%w: %s requires PostgreSQL %d, target is %d", ErrUnsupportedByServer, what, version, b.version))
	}
}

func (b *builder) pushScope(keys ...string) { b.scopes = append(b.scopes, keys) }
func (b *builder) popScope()                { b.scopes = b.scopes[:len(b.scopes)-1] }

func (b *builder) withoutWindow(f func()) {
	b.noWindow++
	defer func() { b.noWindow-- }()
	f()
}

// renderFromItem renders one FROM, JOIN, USING item. A LATERAL subquery or
// implicitly lateral item (table function, JSON_TABLE, XMLTABLE) may refer
// only to the items before it, so while it renders the innermost scope is cut
// to visible (PostgreSQL refuses the others with "invalid reference to
// FROM-clause entry"; the check here gives ErrScope instead of a server error).
func (b *builder) renderFromItem(it FromItem, visible []string) {
	b.withVisible(visible, func() { it.renderFrom(b) })
}

// withVisible runs f with the innermost scope cut to visible.
func (b *builder) withVisible(visible []string, f func()) {
	if len(b.scopes) == 0 {
		f()
		return
	}
	top := len(b.scopes) - 1
	full := b.scopes[top]
	b.scopes[top] = visible
	defer func() { b.scopes[top] = full }()
	f()
}

func (b *builder) inScope(key string) bool {
	for i := len(b.scopes) - 1; i >= 0; i-- {
		for _, k := range b.scopes[i] {
			if k == key {
				return true
			}
		}
	}
	return false
}

// Stmt is a rendered statement: SQL text plus the argument layout. It is
// immutable and safe to share between goroutines, so static queries are
// rendered once at startup and reused.
type Stmt struct {
	SQL   string
	slots []slot
}

// NumParams reports how many bound parameters Args expects.
func (s Stmt) NumParams() int {
	seen := map[int]struct{}{}
	for _, sl := range s.slots {
		if sl.param > 0 {
			seen[sl.param] = struct{}{}
		}
	}
	return len(seen)
}

// Args resolves the argument list, filling typed parameters from binds.
func (s Stmt) Args(binds ...Binding) ([]any, error) {
	// Statements have a handful of parameters, so a linear scan beats a map.
	// The cost per call is the result slice plus one cloneArg copy per
	// slice/map/struct argument (scalar arguments are not copied); the
	// copies are what keep the returned arguments from aliasing the
	// statement, so they are paid on every call for composite arguments.
	for i := range binds {
		for j := 0; j < i; j++ {
			if binds[j].id == binds[i].id {
				return nil, fmt.Errorf("%w: parameter bound twice", ErrParams)
			}
		}
	}
	out := make([]any, len(s.slots))
	for i, sl := range s.slots {
		if sl.param == 0 {
			// A fresh copy per call: the caller owns the returned slice and
			// must not be able to mutate the statement through it.
			out[i] = cloneArg(sl.value)
			continue
		}
		found := false
		for k := range binds {
			if binds[k].id == sl.param {
				if err := domainErr(binds[k].value); err != nil {
					return nil, err
				}
				out[i] = cloneArg(normalizeArg(binds[k].value))
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("%w: parameter %d is not bound", ErrParams, sl.param)
		}
	}
	if want := s.NumParams(); len(binds) != want {
		return nil, fmt.Errorf("%w: %d bindings for %d parameters", ErrParams, len(binds), want)
	}
	return out, nil
}

// Binding is a value for a Param.
type Binding struct {
	id    int
	value any
}

var paramSeq atomic.Int64

// Param is a typed placeholder for static queries: declare it once, use it in
// the query, bind a value on every call. Types are checked by the compiler.
type Param[T any] struct{ id int }

// NewParam allocates a new parameter.
func NewParam[T any]() Param[T] { return Param[T]{id: int(paramSeq.Add(1))} }

// Bind pairs the parameter with a value.
func (p Param[T]) Bind(v T) Binding { return Binding{id: p.id, value: v} }

func (p Param[T]) exprNode() node { return paramNode{p.id} }
func (Param[T]) typ() (z T)       { return }

type paramNode struct{ id int }

func (n paramNode) render(b *builder) { b.param(n.id) }

// Statement is anything that renders to SQL.
type Statement interface {
	render(b *builder)
}

// Render renders a statement once for the dialect.
func Render(d Dialect, s Statement) (Stmt, error) {
	if isTypedNil(s) {
		return Stmt{}, fmt.Errorf("%w: nil statement", ErrShape)
	}
	b := newBuilder(d)
	s.render(b)
	if b.err != nil {
		return Stmt{}, b.err
	}
	return Stmt{SQL: b.sb.String(), slots: b.slots}, nil
}

// SQL renders a statement that has no typed parameters and returns the SQL
// and its arguments, ready for any pgx call.
func SQL(d Dialect, s Statement) (string, []any, error) {
	st, err := Render(d, s)
	if err != nil {
		return "", nil, err
	}
	args, err := st.Args()
	if err != nil {
		return "", nil, err
	}
	return st.SQL, args, nil
}

func (b *builder) hasWindow(name string) bool {
	for _, w := range b.windows {
		if w == name {
			return true
		}
	}
	return false
}
