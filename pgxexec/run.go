package pgxexec

import (
	"context"
	"database/sql"
	"errors"
	"iter"
	"reflect"
	"strings"
	"sync"
	"unsafe"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noobmaisfier/qlx"
	"github.com/noobmaisfier/qlx/qt"
)

// ---------------------------------------------------------------------------
// Result scanning: three paths, chosen once per result type
// ---------------------------------------------------------------------------
//
//  1. Positional: *R implements ScanTargets (generated rows, qlx.Tuple1..8,
//     structs marked //qlx:row). One pgx Scan call, no reflection.
//  2. Scalar: R is not a struct and the query has one column.
//  3. Plan: any other struct. Column-to-field offsets are resolved once with
//     reflection per (type, column list) and cached; per row there is only
//     pointer arithmetic, no reflection. A column with no field, or a field
//     with no column, is an error on the first row of that shape.

// targeter is what Scannable requires, without the type parameters.
type targeter interface{ ScanTargets() []any }

type scanMode uint8

const (
	modePositional scanMode = iota
	modeScalar
	modePlan
)

type rowScanner[R any] struct {
	mode scanMode
	plan *scanPlan
	buf  []any
}

// guardTypeMap is the shared fallback type map for checkByteSliceGuard:
// built once (RegisterRangeTypes mutates it during construction only),
// read-only afterwards.
var guardTypeMap = sync.OnceValue(func() *pgtype.Map {
	m := pgtype.NewMap()
	RegisterRangeTypes(m)
	return m
})

// checkByteSliceGuard is checkArrayIntoByteSlice over a live rows: the
// guard only needs the rows' type map when a destination actually is a
// byte slice, so fakes and drivers whose TypeMap is unavailable keep the
// old path for every other destination type.
func checkByteSliceGuard(rows pgx.Rows, fds []pgconn.FieldDescription, dstTypes []reflect.Type) error {
	if !hasByteSliceDest(dstTypes) {
		return nil
	}
	// pgx.Rows.TypeMap exists only in newer pgx (the CI "min" job builds
	// against v5.7.0). Reach it through an interface when present; else
	// the connection's map when the rows expose Conn() (real pgx rows do
	// in both versions, and it knows LoadTypes-registered array OIDs);
	// else one shared freshly registered map for the standard array OIDs.
	var m *pgtype.Map
	if tm, ok := rows.(interface{ TypeMap() *pgtype.Map }); ok {
		m = tm.TypeMap()
	}
	if m == nil {
		if cr, ok := rows.(interface{ Conn() *pgx.Conn }); ok && cr.Conn() != nil {
			m = cr.Conn().TypeMap()
		}
	}
	if m == nil {
		m = guardTypeMap()
	}
	return checkArrayIntoByteSlice(m, fds, dstTypes)
}

func newRowScanner[R any](rows pgx.Rows) (*rowScanner[R], error) {
	var zero R
	fds := rows.FieldDescriptions()
	if t, ok := any(&zero).(targeter); ok {
		// Positional destinations are only known from a zero value's
		// ScanTargets, but that is enough for the []byte guard: derive
		// the destination types exactly as VerifyRow does.
		if err := checkByteSliceGuard(rows, fds, dstTypesFromTargets(t.ScanTargets())); err != nil {
			return nil, err
		}
		return &rowScanner[R]{mode: modePositional}, nil
	}
	rt := reflect.TypeFor[R]()
	if rt.Kind() != reflect.Struct {
		if len(fds) != 1 {
			return nil, errors.New("pgxexec: result type " + rt.String() + " is not a struct, so the query must select exactly one column")
		}
		if err := checkByteSliceGuard(rows, fds, []reflect.Type{rt}); err != nil {
			return nil, err
		}
		return &rowScanner[R]{mode: modeScalar}, nil
	}
	if len(fds) == 1 && implementsValueCodec(&zero) {
		// One value carried by a struct (qt.Null[T], a range, ...): the
		// destination is R itself, so a Null[[]byte] is checked through
		// its V like any other byte-slice destination.
		if err := checkByteSliceGuard(rows, fds, []reflect.Type{rt}); err != nil {
			return nil, err
		}
		return &rowScanner[R]{mode: modeScalar}, nil
	}
	cols := make([]string, len(fds))
	for i, fd := range fds {
		cols[i] = fd.Name
	}
	plan, err := planFor(rt, cols)
	if err != nil {
		if len(cols) == 1 && !errors.Is(err, errAmbiguousField) && isSingleValueStruct(&zero, rt) {
			// A struct that is really one value (time.Time, qt.Null[T],
			// netip.Addr): scan the single column into it directly.
			if err := checkByteSliceGuard(rows, fds, []reflect.Type{rt}); err != nil {
				return nil, err
			}
			return &rowScanner[R]{mode: modeScalar}, nil
		}
		return nil, err
	}
	if hasByteSliceDest(plan.ft) {
		if err := checkByteSliceGuard(rows, fds, plan.ft); err != nil {
			return nil, err
		}
	}
	return &rowScanner[R]{mode: modePlan, plan: plan, buf: make([]any, len(cols))}, nil
}

func (s *rowScanner[R]) scan(rows pgx.Rows, dst *R) error {
	switch s.mode {
	case modePositional:
		return rows.Scan(any(dst).(targeter).ScanTargets()...)
	case modeScalar:
		return rows.Scan(dst)
	}
	return rows.Scan(s.plan.targets(unsafe.Pointer(dst), s.buf)...)
}

// scanPlan maps result columns to struct fields.
func implementsValueCodec(target any) bool {
	switch target.(type) {
	case sql.Scanner, qt.RangeWriter, pgtype.ArraySetter, pgtype.RangeScanner, pgtype.MultirangeSetter:
		return true
	}
	return false
}

func hasExportedField(rt reflect.Type) bool {
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if f.Anonymous && f.Type.Kind() == reflect.Struct && f.Tag.Get("db") == "" {
			if hasExportedField(f.Type) {
				return true
			}
			continue
		}
		if f.IsExported() {
			return true
		}
	}
	return false
}

func isSingleValueStruct(target any, rt reflect.Type) bool {
	if implementsValueCodec(target) {
		return true
	}
	return !hasExportedField(rt)
}

type scanPlan struct {
	offs []uintptr
	typs []unsafe.Pointer // the *T type word for each field's T
	ft   []reflect.Type   // each field's T, for checks that need the type itself
}

type planKey struct {
	rt   reflect.Type
	cols string
}

// maxPlanCacheEntries bounds the scan-plan cache: without a bound every
// distinct (result type, column list) shape a process ever queries is
// retained for its lifetime. Eviction is deliberately crude — when the
// cache is full it is cleared wholesale and rebuilt on demand; plans are
// immutable and cheap to rebuild (one field walk per shape, and planFor is
// called once per query, not per row), so correctness never depends on a
// plan still being cached.
const maxPlanCacheEntries = 256

var (
	planCacheMu sync.Mutex
	planCache   = map[planKey]*scanPlan{}
)

func planFor(rt reflect.Type, cols []string) (*scanPlan, error) {
	key := planKey{rt, strings.Join(cols, "\x00")}
	planCacheMu.Lock()
	p, ok := planCache[key]
	planCacheMu.Unlock()
	if ok {
		return p, nil
	}
	p, err := buildPlan(rt, cols)
	if err != nil {
		return nil, err
	}
	storePlan(key, p)
	return p, nil
}

func storePlan(key planKey, p *scanPlan) {
	planCacheMu.Lock()
	defer planCacheMu.Unlock()
	if len(planCache) >= maxPlanCacheEntries {
		planCache = map[planKey]*scanPlan{}
	}
	planCache[key] = p
}

type fieldInfo struct {
	name string // lower-cased match key
	off  uintptr
	typ  reflect.Type
}

func collectFields(rt reflect.Type, base uintptr, out *[]fieldInfo) {
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if f.Anonymous && f.Type.Kind() == reflect.Struct && f.Tag.Get("db") == "" {
			collectFields(f.Type, base+f.Offset, out)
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
		*out = append(*out, fieldInfo{strings.ToLower(name), base + f.Offset, f.Type})
	}
}

var errAmbiguousField = errors.New("ambiguous struct field")

type ambiguousError string

func (e ambiguousError) Error() string { return string(e) }
func (e ambiguousError) Unwrap() error { return errAmbiguousField }

func buildPlan(rt reflect.Type, cols []string) (*scanPlan, error) {
	var fields []fieldInfo
	collectFields(rt, 0, &fields)
	byName := make(map[string]fieldInfo, len(fields))
	for _, f := range fields {
		if _, dup := byName[f.name]; dup {
			return nil, ambiguousError("pgxexec: " + rt.String() + ": two struct fields map to column " + f.name + " (tag one `db:\"-\"` or give it a distinct `db:\"...\"` tag)")
		}
		byName[f.name] = f
	}
	p := &scanPlan{offs: make([]uintptr, len(cols)), typs: make([]unsafe.Pointer, len(cols)), ft: make([]reflect.Type, len(cols))}
	used := map[string]bool{}
	for i, c := range cols {
		f, ok := byName[strings.ToLower(c)]
		if !ok {
			return nil, errors.New("pgxexec: " + rt.String() + " has no field for column " + c + " (tag a field with `db:\"" + c + "\"`)")
		}
		if used[f.name] {
			return nil, errors.New("pgxexec: " + rt.String() + ": two result columns are called " + c + ", and both would be read into one field (give one an alias with .As(\"...\"))")
		}
		used[f.name] = true
		p.offs[i] = f.off
		p.typs[i] = typeWord(reflect.PointerTo(f.typ))
		p.ft[i] = f.typ
	}
	for _, f := range fields {
		if !used[f.name] {
			return nil, errors.New("pgxexec: field " + rt.String() + "." + f.name + " has no column in the result (tag it `db:\"-\"` to skip it)")
		}
	}
	return p, nil
}

type eface struct {
	typ, data unsafe.Pointer
}

// typeWord returns the runtime type word of a pointer type, by asking
// reflection for a value of that type once.
func typeWord(pt reflect.Type) unsafe.Pointer {
	v := reflect.New(pt.Elem()).Interface()
	return (*eface)(unsafe.Pointer(&v)).typ
}

// targets fills buf with one pointer per column, aimed into the struct at
// base, and returns it. No allocation: the interface words are written
// directly.
func (p *scanPlan) targets(base unsafe.Pointer, buf []any) []any {
	for i := range p.offs {
		e := (*eface)(unsafe.Pointer(&buf[i]))
		e.typ = p.typs[i]
		e.data = unsafe.Add(base, p.offs[i])
	}
	return buf
}

// ---------------------------------------------------------------------------
// Executors
// ---------------------------------------------------------------------------

// resolver yields the SQL and arguments to run: from a statement rendered by
// hand (stmtResolver) or from a builder looked up by shape (Client).
type resolver func(binds []qlx.Binding) (string, []any, error)

func stmtResolver(st qlx.Stmt) resolver {
	return func(binds []qlx.Binding) (string, []any, error) {
		args, err := st.Args(binds...)
		return st.SQL, args, err
	}
}

func query(ctx context.Context, db Querier, r resolver, binds []qlx.Binding) (pgx.Rows, error) {
	sql, args, err := r(binds)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, sql, withExecArgs(sql, args)...)
	if err != nil {
		// pgx returns nil rows on error, but a non-pgx Querier may return
		// rows alongside the error; close them so callers do not leak the
		// underlying connection.
		if rows != nil {
			rows.Close()
		}
		return nil, err
	}
	return rows, nil
}

// All runs a statement and returns every row as an R. Types whose pointer
// implements ScanTargets (generated rows, //qlx:row structs, qlx.Tuple1..8)
// always scan positionally by column order; other structs match columns by
// name; scalars require one column (see the top of this file).
func All[R any](ctx context.Context, db Querier, st qlx.Stmt, binds ...qlx.Binding) ([]R, error) {
	return allR[R](ctx, db, stmtResolver(st), binds)
}

func allR[R any](ctx context.Context, db Querier, r resolver, binds []qlx.Binding) ([]R, error) {
	rows, err := query(ctx, db, r, binds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAllRows[R](rows)
}

// scanAllRows collects every row of rows into an R slice: the shared
// rows -> (scanner, collect) step behind All and the batch readers. The
// caller owns rows (and closes it); the []byte guard and scanner setup run
// here via newRowScanner, and Stats.rows grows by the rows scanned, as All
// has always counted them.
func scanAllRows[R any](rows pgx.Rows) ([]R, error) {
	sc, err := newRowScanner[R](rows)
	if err != nil {
		return nil, realErr(rows, err)
	}
	var out []R
	for rows.Next() {
		var r R
		if err := sc.scan(rows, &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	Stats.rows.Add(int64(len(out)))
	return out, rows.Err()
}

// first reads at most two rows: one is the answer, a second means the query
// matched more than it should.
func first[R any](ctx context.Context, db Querier, rs resolver, binds []qlx.Binding) (r R, n int, err error) {
	rows, err := query(ctx, db, rs, binds)
	if err != nil {
		return r, 0, err
	}
	defer rows.Close()
	return firstRows[R](rows)
}

// firstRows is first over an already-obtained rows (the batch readers):
// at most two rows are read, only the first is scanned, and Stats.rows
// grows by that one row. The caller owns (and closes) rows.
func firstRows[R any](rows pgx.Rows) (r R, n int, err error) {
	sc, err := newRowScanner[R](rows)
	if err != nil {
		return r, 0, realErr(rows, err)
	}
	for n < 2 && rows.Next() {
		if n == 0 {
			if err := sc.scan(rows, &r); err != nil {
				return r, 0, err
			}
		}
		n++
	}
	if err := rows.Err(); err != nil {
		return r, 0, err
	}
	Stats.rows.Add(int64(min(n, 1)))
	return r, n, nil
}

// scanOneRows collects exactly one row from rows, or pgx.ErrNoRows /
// pgx.ErrTooManyRows: One over batch rows, via firstRows.
func scanOneRows[R any](rows pgx.Rows) (R, error) {
	r, n, err := firstRows[R](rows)
	var zero R
	switch {
	case err != nil:
		return zero, err
	case n == 0:
		return zero, pgx.ErrNoRows
	case n > 1:
		return zero, pgx.ErrTooManyRows
	}
	return r, nil
}

// One runs a statement that must return exactly one row. It reads at most two
// rows and reports pgx.ErrNoRows for none and pgx.ErrTooManyRows for more.
func One[R any](ctx context.Context, db Querier, st qlx.Stmt, binds ...qlx.Binding) (R, error) {
	return oneR[R](ctx, db, stmtResolver(st), binds)
}

func oneR[R any](ctx context.Context, db Querier, rs resolver, binds []qlx.Binding) (R, error) {
	r, n, err := first[R](ctx, db, rs, binds)
	switch {
	case err != nil:
		var z R
		return z, err
	case n == 0:
		var z R
		return z, pgx.ErrNoRows
	case n > 1:
		var z R
		return z, pgx.ErrTooManyRows
	}
	return r, nil
}

// Maybe runs a statement that returns zero or one row: an unset Opt for none,
// a set one for one, pgx.ErrTooManyRows for more.
func Maybe[R any](ctx context.Context, db Querier, st qlx.Stmt, binds ...qlx.Binding) (qt.Opt[R], error) {
	return maybeR[R](ctx, db, stmtResolver(st), binds)
}

func maybeR[R any](ctx context.Context, db Querier, rs resolver, binds []qlx.Binding) (qt.Opt[R], error) {
	r, n, err := first[R](ctx, db, rs, binds)
	switch {
	case err != nil:
		return qt.Opt[R]{}, err
	case n == 0:
		return qt.Opt[R]{}, nil
	case n > 1:
		return qt.Opt[R]{}, pgx.ErrTooManyRows
	}
	return qt.Of(r), nil
}

// Each streams rows through a range-over-func loop without holding them all
// in memory. The connection is released when the loop ends or breaks.
func Each[R any](ctx context.Context, db Querier, st qlx.Stmt, binds ...qlx.Binding) iter.Seq2[R, error] {
	return eachR[R](ctx, db, stmtResolver(st), binds)
}

func eachR[R any](ctx context.Context, db Querier, rs resolver, binds []qlx.Binding) iter.Seq2[R, error] {
	return func(yield func(R, error) bool) {
		var zero R
		rows, err := query(ctx, db, rs, binds)
		if err != nil {
			yield(zero, err)
			return
		}
		defer rows.Close()
		sc, err := newRowScanner[R](rows)
		if err != nil {
			yield(zero, realErr(rows, err))
			return
		}
		for rows.Next() {
			var r R
			if err := sc.scan(rows, &r); err != nil {
				yield(zero, err)
				return
			}
			Stats.rows.Add(1)
			if !yield(r, nil) {
				return
			}
		}
		if err := rows.Err(); err != nil {
			yield(zero, err)
		}
	}
}

// AllScan, OneScan and EachScan enforce at compile time that R implements
// ScanTargets (so passing a struct without ScanTargets is a compile error,
// whereas All/One/Each switch to name-based matching for those structs).
func AllScan[T any, PT Scannable[T]](ctx context.Context, db Querier, st qlx.Stmt, binds ...qlx.Binding) ([]T, error) {
	return All[T](ctx, db, st, binds...)
}

// OneScan is One for a type with ScanTargets.
func OneScan[T any, PT Scannable[T]](ctx context.Context, db Querier, st qlx.Stmt, binds ...qlx.Binding) (T, error) {
	return One[T](ctx, db, st, binds...)
}

// EachScan is Each for a type with ScanTargets.
func EachScan[T any, PT Scannable[T]](ctx context.Context, db Querier, st qlx.Stmt, binds ...qlx.Binding) iter.Seq2[T, error] {
	return Each[T](ctx, db, st, binds...)
}

// realErr returns the server error when column mapping failed only because
// PostgreSQL aborted before sending field descriptions (for example, a unique
// violation inside an INSERT/CTE). pgx only exposes that error once the rows
// are closed.
func realErr(rows pgx.Rows, mapErr error) error {
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	return mapErr
}
