package pgxexec

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"reflect"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// pgx knows the types of the standard catalog it has a codec for. For every
// other type it falls back to text, which works for a single value but not for
// an array of them: scanning {a,b} needs the element type registered, and an
// unknown OID inside an array fails with "cannot scan unknown type (OID n) in
// text format". Three groups of types are affected, and each has a fix here:
//
//   - catalog types pgx has no codec for (money, timetz, tsquery, int2vector,
//     ...) and the array types of multiranges: registered statically by
//     RegisterRangeTypes, since their OIDs never change;
//   - enums, domains and extension types (hstore, ltree, citext, vector,
//     geometry, ...): their OIDs are assigned by the database, so LoadTypes
//     reads them from pg_type, and AfterConnect calls it on each connection.
//
// A type is registered with a text-only codec: values travel and arrive in text
// form and are handed to the Go type's Scan and Value methods (every qt type
// has them), or to a string. It must be text only. pgx's own TextCodec claims
// the binary format too, because for text the two are the same; for money,
// timetz, ltree or hstore they are not, and an array would be requested in
// binary and arrive as bytes the Go type cannot read.
type textOnlyCodec struct{ pgtype.TextCodec }

func (textOnlyCodec) FormatSupported(format int16) bool { return format == pgtype.TextFormatCode }
func (textOnlyCodec) PreferredFormat() int16            { return pgtype.TextFormatCode }

// The embedded TextCodec treats text and binary alike ("for text the two are
// the same"), which is false here: a value of a text-only type written in the
// binary format is text bytes the server reads as a binary representation
// (money '$1234.56' became $26,079,208,547,243,922.46 through COPY), and
// binary input read as text is garbage. Every format-aware method therefore
// refuses anything but text. pgx asks for the preferred format on normal
// queries, so only a caller that forces binary (pgx.CopyFrom) is stopped.

func binaryRefused(oid uint32) error {
	return fmt.Errorf("pgxexec: type OID %d only has a text codec: the binary format is not supported (COPY always uses binary; use a column type pgx has a binary codec for, or copy through text)", oid)
}

func (c textOnlyCodec) PlanEncode(m *pgtype.Map, oid uint32, format int16, value any) pgtype.EncodePlan {
	if format != pgtype.TextFormatCode {
		return refusedEncode{oid: oid}
	}
	return c.TextCodec.PlanEncode(m, oid, format, value)
}

func (c textOnlyCodec) PlanScan(m *pgtype.Map, oid uint32, format int16, target any) pgtype.ScanPlan {
	if format != pgtype.TextFormatCode {
		return refusedScan{oid: oid}
	}
	return c.TextCodec.PlanScan(m, oid, format, target)
}

// refusedEncode and refusedScan are the binary-format answer of a text-only
// codec: a plan that fails with binaryRefused when used. Returning nil instead
// let pgx fall through to its driver.Valuer fallback (which wrote the text form
// as binary) or to "cannot find encode plan", hiding the real reason.
type refusedEncode struct{ oid uint32 }

func (p refusedEncode) Encode(value any, buf []byte) ([]byte, error) {
	// NULL has no format: keep what the driver.Valuer fallback did for a
	// NULL wrapper (qt.Null, pgtype.Text, ...), so only actual values fail.
	// Guard typed-nil pointers before calling Value() (e.g. (*qt.Null[T])(nil)
	// has a value-receiver Value() that would dereference nil).
	if value == nil || isTypedNilPointer(value) {
		return nil, nil
	}
	if v, ok := value.(driver.Valuer); ok {
		if dv, err := v.Value(); err == nil && dv == nil {
			return nil, nil
		}
	}
	return nil, binaryRefused(p.oid)
}

type refusedScan struct{ oid uint32 }

func (p refusedScan) Scan(src []byte, target any) error {
	// SQL NULL has no format: a nil source scans as NULL in binary too,
	// exactly as DecodeValue/DecodeDatabaseSQLValue pass it through.
	// Only a present value in binary is refused.
	if src == nil {
		if sc, ok := target.(sql.Scanner); ok {
			return sc.Scan(nil)
		}
		if rv := reflect.ValueOf(target); rv.Kind() == reflect.Pointer && !rv.IsNil() {
			switch rv.Elem().Kind() {
			case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
				rv.Elem().Set(reflect.Zero(rv.Type().Elem()))
				return nil
			}
			return fmt.Errorf("pgxexec: cannot scan NULL into %T", target)
		}
		return nil
	}
	return binaryRefused(p.oid)
}

func (c textOnlyCodec) DecodeDatabaseSQLValue(m *pgtype.Map, oid uint32, format int16, src []byte) (driver.Value, error) {
	// NULL has no format: a nil source decodes to SQL NULL whatever format
	// was asked for, exactly as refusedEncode already preserves NULL on the
	// way out. Only a present value in binary is refused.
	if src == nil {
		return nil, nil
	}
	if format != pgtype.TextFormatCode {
		return nil, binaryRefused(oid)
	}
	return c.TextCodec.DecodeDatabaseSQLValue(m, oid, format, src)
}

func (c textOnlyCodec) DecodeValue(m *pgtype.Map, oid uint32, format int16, src []byte) (any, error) {
	if src == nil {
		return nil, nil
	}
	if format != pgtype.TextFormatCode {
		return nil, binaryRefused(oid)
	}
	return c.TextCodec.DecodeValue(m, oid, format, src)
}

type textType struct {
	name       string
	oid, array uint32
}

// builtinTextTypes are the catalog types without a pgx codec. The OIDs are
// fixed in PostgreSQL's catalog (pg_type.dat). macaddr8 is known to pgx, only
// its array type is not.
var builtinTextTypes = []textType{
	{"int2vector", 22, 1006},
	{"regproc", 24, 1008},
	{"oidvector", 30, 1013},
	{"pg_node_tree", 194, 0},
	{"money", 790, 791},
	{"aclitem", 1033, 1034},
	{"timetz", 1266, 1270},
	{"refcursor", 1790, 2201},
	{"regprocedure", 2202, 2207},
	{"regoper", 2203, 2208},
	{"regoperator", 2204, 2209},
	{"regclass", 2205, 2210},
	{"regtype", 2206, 2211},
	{"txid_snapshot", 2970, 2949},
	{"pg_lsn", 3220, 3221},
	{"pg_ndistinct", 3361, 0},
	{"pg_dependencies", 3402, 0},
	{"tsvector", 3614, 3643},
	{"tsquery", 3615, 3645},
	{"regconfig", 3734, 3735},
	{"regdictionary", 3769, 3770},
	{"jsonpath", 4072, 4073},
	{"regnamespace", 4089, 4090},
	{"regrole", 4096, 4097},
	{"regcollation", 4191, 4192},
	{"pg_mcv_list", 5017, 0},
	{"pg_snapshot", 5038, 5039},
	{"xid8", 5069, 271},
	{"macaddr8", 774, 775},
}

// multirangeArrays are the array types of the multiranges pgx registers
// without their arrays: name, multirange OID, array OID.
var multirangeArrays = []textType{
	{"int4multirange", 4451, 6150},
	{"nummultirange", 4532, 6151},
	{"tsmultirange", 4533, 6152},
	{"tstzmultirange", 4534, 6153},
	{"datemultirange", 4535, 6155},
	{"int8multirange", 4536, 6157},
}

// registerCatalogTypes adds what pgx lacks for the standard catalog.
func registerCatalogTypes(m *pgtype.Map) {
	for _, t := range builtinTextTypes {
		registerTextWithArray(m, t.name, t.oid, t.array)
	}
	for _, t := range multirangeArrays {
		if el, ok := m.TypeForOID(t.oid); ok {
			registerArray(m, t.name, el, t.array)
		}
	}
}

func registerArray(m *pgtype.Map, elemName string, el *pgtype.Type, arrayOID uint32) {
	if _, ok := m.TypeForOID(arrayOID); ok {
		return
	}
	m.RegisterType(&pgtype.Type{Name: "_" + elemName, OID: arrayOID, Codec: &pgtype.ArrayCodec{ElementType: el}})
}

// registerTextWithArray registers a text-codec type and its array type, unless
// pgx already knows them.
func registerTextWithArray(m *pgtype.Map, name string, oid, arrayOID uint32) {
	el, ok := m.TypeForOID(oid)
	if !ok {
		el = &pgtype.Type{Name: name, OID: oid, Codec: textOnlyCodec{}}
		m.RegisterType(el)
	}
	if arrayOID != 0 {
		registerArray(m, name, el, arrayOID)
	}
}

// userTypesQuery lists the enums, domains and base types (extension types
// among them) that have an array type, outside the system schemas. Types the
// catalog list above covers are skipped by the registration, which does not
// replace a type pgx already knows.
const userTypesQuery = `
SELECT t.oid::int8, t.typname::text, t.typtype::text, t.typbasetype::int8, t.typarray::int8
FROM pg_catalog.pg_type t
WHERE (
    (t.typtype IN ('e', 'd', 'b')
      AND t.typnamespace NOT IN ('pg_catalog'::regnamespace, 'information_schema'::regnamespace, 'pg_toast'::regnamespace))
    OR (t.typtype = 'c'
      AND t.typnamespace NOT IN ('pg_catalog'::regnamespace, 'information_schema'::regnamespace, 'pg_toast'::regnamespace)
      AND EXISTS (SELECT 1 FROM pg_catalog.pg_class c WHERE c.oid = t.typrelid AND c.relkind = 'c'))
    OR (t.typnamespace = 'pg_catalog'::regnamespace AND t.typname IN ('oid8', 'regdatabase'))
)
  AND t.typarray <> 0
ORDER BY t.oid`

// userRangesQuery lists the database's own range and multirange types
// (outside the system schemas) with their subtype and, for a multirange,
// its range type (a multirange codec's element is the range type, a range
// codec's element is the subtype).
const userRangesQuery = `
SELECT t.oid::int8, t.typname::text, t.typtype::text,
       COALESCE(r.rngsubtype, mr.rngsubtype)::int8,
       COALESCE(r.rngtypid, mr.rngtypid)::int8, t.typarray::int8
FROM pg_catalog.pg_type t
LEFT JOIN pg_catalog.pg_range r ON r.rngtypid = t.oid
LEFT JOIN pg_catalog.pg_range mr ON mr.rngmultitypid = t.oid
WHERE t.typtype IN ('r', 'm')
  AND t.typnamespace NOT IN ('pg_catalog'::regnamespace, 'information_schema'::regnamespace, 'pg_toast'::regnamespace)
ORDER BY t.oid`

// LoadTypes registers, on this connection, the enums, domains and extension
// types of the database together with their array types, so that arrays of
// them can be read and written (see the note above). It also registers the
// database's own range and multirange types with qt-wrapped codecs, so
// qt.Range/qt.Multirange (including their qt.Null forms) scan and encode
// for custom OIDs too. AfterConnect does it for every pooled connection;
// call it yourself on a connection you opened another way, or after a
// migration created types the connection has not seen.
//
// It costs two queries. Domains are resolved before the ranges (a range
// subtype may be a domain) and again after them (a domain may be over a
// custom range). A domain whose base type pgx still cannot resolve is
// skipped (its scalar values still work through text), as is a range whose
// subtype cannot be resolved.
func LoadTypes(ctx context.Context, c *pgx.Conn) error {
	return loadTypesInto(ctx, c, c.TypeMap())
}

func loadTypesInto(ctx context.Context, q queryer, m *pgtype.Map) error {
	registerCatalogTypes(m)
	rows, err := q.Query(ctx, userTypesQuery, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		if rows != nil {
			rows.Close()
		}
		return fmt.Errorf("pgxexec: loading types: %w", err)
	}
	defer rows.Close()
	type row struct {
		oid        uint32
		name, kind string
		base       uint32
		array      uint32
	}
	var all []row
	for rows.Next() {
		var oid, base, arr int64
		var r row
		if err := rows.Scan(&oid, &r.name, &r.kind, &base, &arr); err != nil {
			rows.Close()
			return fmt.Errorf("pgxexec: loading types: %w", err)
		}
		r.oid, r.base, r.array = uint32(oid), uint32(base), uint32(arr)
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("pgxexec: loading types: %w", err)
	}
	// enums, composites and base types first: a domain may be over one of them
	for _, r := range all {
		switch r.kind {
		case "e":
			if _, ok := m.TypeForOID(r.oid); !ok {
				m.RegisterType(&pgtype.Type{Name: r.name, OID: r.oid, Codec: &pgtype.EnumCodec{}})
			}
			if el, ok := m.TypeForOID(r.oid); ok {
				registerArray(m, r.name, el, r.array)
			}
		case "b", "c":
			if r.kind == "b" {
				switch r.name {
				case "vector":
					registerVectorWithArray(m, r.name, r.oid, r.array)
					continue
				case "halfvec":
					registerHalfVectorWithArray(m, r.name, r.oid, r.array)
					continue
				case "sparsevec":
					registerSparseVectorWithArray(m, r.name, r.oid, r.array)
					continue
				case "ltree", "lquery", "ltxtquery":
					registerLTreeWithArray(m, r.name, r.oid, r.array)
					continue
				}
			}
			registerTextWithArray(m, r.name, r.oid, r.array)
		}
	}
	// Domains, repeated until nothing more resolves (a domain over a
	// domain). Run twice: now, because a range's subtype may be a domain
	// and the range section below needs it registered; and again after the
	// ranges, because a domain may equally be over a custom range type
	// that only the range section registers.
	registerDomains := func() {
		for pending := all; len(pending) > 0; {
			var next []row
			for _, r := range pending {
				if r.kind != "d" {
					continue
				}
				base, ok := m.TypeForOID(r.base)
				if !ok {
					next = append(next, r)
					continue
				}
				if _, known := m.TypeForOID(r.oid); !known {
					m.RegisterType(&pgtype.Type{Name: r.name, OID: r.oid, Codec: base.Codec})
				}
				if el, ok := m.TypeForOID(r.oid); ok {
					registerArray(m, r.name, el, r.array)
				}
			}
			if len(next) == len(pending) {
				break
			}
			pending = next
		}
	}
	registerDomains()
	// The database's own range and multirange types, registered with the
	// qt-wrapped codecs (see registerRangeCodecs) so Null[Range] scans do
	// not fall through to the sql.Scanner path for custom OIDs. Ranges go
	// first: a multirange's codec elements are its range type, and the
	// multirange's OID precedes its range's, so OID order alone would
	// register the multirange first.
	rrows, err := q.Query(ctx, userRangesQuery, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		if rrows != nil {
			rrows.Close()
		}
		return fmt.Errorf("pgxexec: loading types: %w", err)
	}
	defer rrows.Close()
	type rangeRow struct {
		oid, subtype, rangeOID, array uint32
		name, kind                    string
	}
	var ranges []rangeRow
	for rrows.Next() {
		var oid, subtype, rangeOID, arr int64
		var rr rangeRow
		if err := rrows.Scan(&oid, &rr.name, &rr.kind, &subtype, &rangeOID, &arr); err != nil {
			rrows.Close()
			return fmt.Errorf("pgxexec: loading types: %w", err)
		}
		rr.oid, rr.subtype, rr.rangeOID, rr.array = uint32(oid), uint32(subtype), uint32(rangeOID), uint32(arr)
		ranges = append(ranges, rr)
	}
	if err := rrows.Err(); err != nil {
		return fmt.Errorf("pgxexec: loading types: %w", err)
	}
	for _, wantKind := range []string{"r", "m"} {
		for _, rr := range ranges {
			if rr.kind != wantKind {
				continue
			}
			var elem *pgtype.Type
			var ok bool
			if rr.kind == "m" {
				elem, ok = m.TypeForOID(rr.rangeOID) // the range type
			} else {
				elem, ok = m.TypeForOID(rr.subtype)
			}
			if !ok {
				continue // element type pgx cannot resolve: leave unregistered
			}
			el, known := m.TypeForOID(rr.oid)
			if !known {
				var codec pgtype.Codec
				if rr.kind == "m" {
					codec = qtMultirangeCodec{&pgtype.MultirangeCodec{ElementType: elem}}
				} else {
					codec = qtRangeCodec{&pgtype.RangeCodec{ElementType: elem}}
				}
				el = &pgtype.Type{Name: rr.name, OID: rr.oid, Codec: codec}
				m.RegisterType(el)
			} else {
				wrapRangeCodec(m, rr.oid)
				el, _ = m.TypeForOID(rr.oid)
			}
			if rr.array != 0 {
				registerArray(m, rr.name, el, rr.array)
			}
		}
	}
	// Second domain pass, now that custom ranges exist for a domain to be
	// over (see registerDomains above).
	registerDomains()
	return nil
}
