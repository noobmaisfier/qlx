package codegen

import (
	"fmt"
	"strings"

	"github.com/noobmaisfier/qlx/internal/packs"

	"github.com/noobmaisfier/qlx/internal/catalog"
)

// family selects the column constructor and so the operators a column gets.
type family int

const (
	famCol family = iota
	famNum
	famText
	famTime
	famDate
	famBool
	famArray
	famJSON
)

// goType is a resolved Go type for a PostgreSQL type.
type goType struct {
	expr    string   // base Go type, without nullability: "int64", "qt.Numeric", "Tier"
	fam     family   //
	elem    string   // element type for arrays
	pg      string   // qlx.PgType expression, "" when none
	imports []string // import paths the expression needs
	nullOK  bool     // can be wrapped in qt.Null (false for slices and raw JSON)
}

// Overrides maps "schema.type" or a bare built-in type name to a Go type.
type Overrides map[string]Override

// Override replaces the default Go type of a PostgreSQL type.
type Override struct {
	Type   string `json:"type"`             // Go type expression, e.g. "github.com/google/uuid.UUID"
	Family string `json:"family,omitempty"` // col (default), num, text, time
}

type mapper struct {
	s         *catalog.Schema
	over      Overrides
	enumNames map[uint32]string
	warn      func(string)
	ids       bool // IDs mode "string": integer keys become qt.ID[Space]
	dateStd   bool // Date mode "stdlib": date is time.Time
	tsQT      bool // Timestamptz mode "qt": timestamptz is qt.Timestamptz
	arrayNull bool // array_nulls: array elements are qt.Null[T]
	exclude   map[string]bool
	idInfos   map[string]*idInfo
	uuidBytes bool                  // UUID mode "bytes": [16]byte instead of the standard library type
	packTypes map[string]packs.Type // extension types of the enabled packs, by typname
	notNull   map[string]bool       // "schema.view.column" of view columns declared never NULL
}

// newPackTypes collects the types of the named packs.
func newPackTypes(names []string) map[string]packs.Type {
	out := map[string]packs.Type{}
	for _, n := range names {
		if p, ok := packs.Lookup(n); ok {
			for _, t := range p.Types {
				out[t.Name] = t
			}
		}
	}
	return out
}

// KnownExtension reports whether name is an extension pack.
func KnownExtension(name string) bool { _, ok := packs.Lookup(name); return ok }

// ExtensionNames lists the extension packs.
func ExtensionNames() []string { return packs.Names() }

var builtin = map[string]goType{
	"bool":        {expr: "bool", fam: famBool, pg: "qlx.PgBool", nullOK: true},
	"int2":        {expr: "int16", fam: famNum, pg: "qlx.PgInt2", nullOK: true},
	"int4":        {expr: "int32", fam: famNum, pg: "qlx.PgInt4", nullOK: true},
	"int8":        {expr: "int64", fam: famNum, pg: "qlx.PgInt8", nullOK: true},
	"float4":      {expr: "float32", fam: famNum, pg: "qlx.PgFloat4", nullOK: true},
	"float8":      {expr: "float64", fam: famNum, pg: "qlx.PgFloat8", nullOK: true},
	"numeric":     {expr: "qt.Numeric", fam: famCol, pg: "qlx.PgNumeric", nullOK: true},
	"money":       {expr: "qt.Money", fam: famCol, nullOK: true},
	"text":        {expr: "string", fam: famText, pg: "qlx.PgText", nullOK: true},
	"varchar":     {expr: "string", fam: famText, pg: "qlx.PgText", nullOK: true},
	"bpchar":      {expr: "string", fam: famText, nullOK: true},
	"name":        {expr: "string", fam: famText, nullOK: true},
	"citext":      {expr: "string", fam: famText, nullOK: true},
	"char":        {expr: "string", fam: famText, nullOK: true},
	"bytea":       {expr: "[]byte", fam: famCol, pg: "qlx.PgBytea"},
	"uuid":        {expr: "uuid.UUID", fam: famCol, pg: "qlx.PgUUID", imports: []string{"uuid"}, nullOK: true},
	"date":        {expr: "qt.Date", fam: famDate, pg: "qlx.PgDate", nullOK: true},
	"timestamp":   {expr: "qt.LocalTime", fam: famTime, pg: "qlx.PgTimestamp", nullOK: true},
	"timestamptz": {expr: "time.Time", fam: famTime, pg: "qlx.PgTimestamptz", imports: []string{"time"}, nullOK: true},
	"time":        {expr: "qt.TimeOfDay", fam: famCol, nullOK: true},
	"timetz":      {expr: "qt.TimeTZ", fam: famCol, nullOK: true},
	"interval":    {expr: "qt.Interval", fam: famCol, pg: "qlx.PgInterval", nullOK: true},
	"json":        {expr: "qt.JSONB[json.RawMessage]", fam: famJSON, pg: "qlx.PgJSON", imports: []string{"encoding/json"}, nullOK: true},
	"jsonb":       {expr: "qt.JSONB[json.RawMessage]", fam: famJSON, pg: "qlx.PgJSONB", imports: []string{"encoding/json"}, nullOK: true},
	"inet":        {expr: "netip.Addr", fam: famCol, pg: "qlx.PgInet", imports: []string{"net/netip"}, nullOK: true},
	"cidr":        {expr: "netip.Prefix", fam: famCol, imports: []string{"net/netip"}, nullOK: true},
	"bit":         {expr: "qt.Bit", fam: famCol, nullOK: true},
	"varbit":      {expr: "qt.Bit", fam: famCol, nullOK: true},
	"point":       {expr: "qt.Point", fam: famCol, nullOK: true},
	"box":         {expr: "qt.Box", fam: famCol, nullOK: true},
	"circle":      {expr: "qt.Circle", fam: famCol, nullOK: true},
	"polygon":     {expr: "qt.Polygon", fam: famCol, nullOK: true},
	"path":        {expr: "qt.Path", fam: famCol, nullOK: true},
	"line":        {expr: "qt.Line", fam: famCol, nullOK: true},
	"lseg":        {expr: "qt.Lseg", fam: famCol, nullOK: true},
	"macaddr":     {expr: "qt.MacAddr", fam: famCol, nullOK: true},
	"macaddr8":    {expr: "qt.MacAddr8", fam: famCol, nullOK: true},
	"pg_lsn":      {expr: "qt.LSN", fam: famCol, nullOK: true},
	"oid":         {expr: "uint32", fam: famCol, nullOK: true},
	"xml":         {expr: "qt.XML", fam: famCol, nullOK: true},
	"tsvector":    {expr: "qt.TSVector", fam: famCol, nullOK: true},
	"tsquery":     {expr: "qt.TSQuery", fam: famCol, nullOK: true},
}

// resolve maps a type OID to a Go type. Unknown types become string and a
// warning is recorded, so a schema never fails to generate; the user can add
// an override.
func (m *mapper) resolve(oid uint32) goType {
	t, ok := m.s.TypeByOID(oid)
	if !ok {
		m.warn(fmt.Sprintf("type oid %d not in catalog; using string", oid))
		return goType{expr: "string", fam: famCol, nullOK: true}
	}
	if ov, ok := m.override(t); ok {
		return ov
	}
	switch {
	case t.Category == "A" && t.Elem != 0:
		e := m.resolve(t.Elem)
		if m.arrayNull && e.nullOK && e.fam != famArray {
			el := "qt.Null[" + e.expr + "]"
			return goType{expr: "[]" + el, fam: famArray, elem: el, imports: e.imports}
		}
		out := goType{expr: "[]" + e.expr, fam: famArray, elem: e.expr, imports: e.imports}
		if e.pg != "" {
			out.pg = "qlx.ArrayOf(" + e.pg + ")"
		}
		return out
	case t.Kind == "d":
		return m.resolve(t.Base)
	case t.Kind == "e":
		n := m.enumNames[t.OID]
		return goType{expr: n, fam: famCol, pg: n + "Type", nullOK: true}
	case t.Kind == "r":
		e := m.resolve(t.RangeSubtype)
		return goType{expr: "qt.Range[" + e.expr + "]", fam: famCol, imports: e.imports}
	case t.Kind == "m":
		r := m.resolve(t.MultiOf)
		return goType{expr: "qt.Multirange[" + elemOfRange(r.expr) + "]", fam: famCol, imports: r.imports}
	}
	// Built-ins match in pg_catalog (or an empty schema, kept for hand-built
	// catalogs in tests and old locks), and also for a base type (Kind "b")
	// in any schema: some built-ins by name do not live in pg_catalog —
	// citext is created by its extension, usually in public — and a base type
	// cannot be shadowed by a user composite with the same name. A user
	// composite (Kind "c") named int4, say, is a different type and must not
	// resolve to int32. Enum/range/domain (and array-of-them) kinds were
	// already handled above, so only base and composite kinds reach here.
	if g, ok := builtin[t.Name]; ok && (t.Schema == "pg_catalog" || t.Schema == "" || t.Kind == "b") {
		if t.Schema == "pg_catalog" || t.Schema == "" {
			if t.Name == "date" && m.dateStd {
				return goType{expr: "time.Time", fam: famDate, pg: "qlx.NewPgType[time.Time](\"pg_catalog\", \"date\")", imports: []string{"time"}, nullOK: true}
			}
			if t.Name == "timestamptz" && m.tsQT {
				return goType{expr: "qt.Timestamptz", fam: famTime, pg: "qlx.NewPgType[qt.Timestamptz](\"pg_catalog\", \"timestamptz\")", nullOK: true}
			}
			if t.Name == "uuid" && m.uuidBytes {
				return goType{expr: "[16]byte", fam: famCol, pg: `qlx.NewPgType[[16]byte]("pg_catalog", "uuid")`, nullOK: true}
			}
		}
		return g
	}
	if pt, ok := m.packTypes[t.Name]; ok {
		return goType{expr: pt.Expr, fam: familyOf(pt.Family), nullOK: pt.NullOK, imports: pt.Imports}
	}
	m.warn(fmt.Sprintf("type %s.%s has no Go mapping; using string (add an override or enable its extension pack)", t.Schema, t.Name))
	return goType{expr: "string", fam: famCol, nullOK: true}
}

func elemOfRange(r string) string {
	const p = "qt.Range["
	if len(r) > len(p) && r[:len(p)] == p {
		return r[len(p) : len(r)-1]
	}
	return r
}

func (m *mapper) override(t catalog.Type) (goType, bool) {
	for _, k := range []string{t.Schema + "." + t.Name, t.Name} {
		o, ok := m.over[k]
		if !ok {
			continue
		}
		path, name := splitImport(o.Type)
		// A slice or map is already nil-able: like the built-in arrays it
		// stays unwrapped, and a nullable column holds nil for NULL.
		sliceLike := strings.HasPrefix(o.Type, "[]") || strings.HasPrefix(o.Type, "map[")
		g := goType{expr: name, fam: familyOf(o.Family), nullOK: !sliceLike}
		if path != "" {
			g.imports = []string{path}
		}
		return g, true
	}
	return goType{}, false
}

func familyOf(name string) family {
	switch name {
	case "num":
		return famNum
	case "text":
		return famText
	case "time":
		return famTime
	case "date":
		return famDate
	default:
		return famCol
	}
}

// splitImport turns "github.com/google/uuid.UUID" into the import path and
// the qualified Go expression "uuid.UUID".
//
// Leading [], * and map[K] prefixes (which overrides accept) are stripped
// first and reapplied to the expression, so they never leak into the
// import path.
// The package/type separator is the last '.' of the final path segment, with
// two complications:
//
//   - a version segment (".../uuid/v2.UUID"): the type follows the version,
//     and the package name is the segment before the version ("uuid");
//   - a version suffix in the final segment ("gopkg.in/yaml.v3.Node"): the
//     import path keeps ".v3" but the package name drops it ("yaml").
//
// The qualifier is therefore derived from the import path, not quoted from
// the input: the final import segment with any ".vN" suffix removed —
// except for a trailing version segment, where the previous segment is the
// qualifier.
//
// Known limits of this heuristic, by design (it never inspects the imported
// package, so it cannot do better):
//
//   - Qualified generic arguments are not understood: in
//     "example.com/pkg.Outer[example.com/pkg.Inner]" the last dot of the
//     final segment is taken as the package/type separator, so the import
//     is derived from the argument rather than the outer type.
//   - A qualified map key is not imported: splitTypePrefix preserves a
//     leading "map[K]" verbatim and only the value's import is extracted,
//     so "map[example.com/pkg.Key]example.com/pkg.Val" leaves the key
//     fully qualified in the expression with no import for it.
//   - A type or package literally named vN (a "v2" segment, or a ".v3"
//     suffix) is indistinguishable from a version segment/suffix: the
//     qualifier is derived from the preceding segment, which is wrong if
//     the package really is named v2.
func splitImport(s string) (path, expr string) {
	prefix, rest := splitTypePrefix(s)
	if rest == "" {
		return "", s
	}
	slash := strings.LastIndexByte(rest, '/')
	tail := rest
	if slash >= 0 {
		tail = rest[slash+1:]
	}
	versionSeg := versionSegment(tail) // e.g. "UUID" in "v2.UUID", "" otherwise
	var dot int
	if versionSeg != "" {
		// Separator is the dot after the version segment.
		dot = slash + 1 + strings.IndexByte(tail, '.')
	} else {
		dot = strings.LastIndexByte(tail, '.')
		if dot < 0 {
			// No separator in the final segment (".../app/model", "string").
			return "", s
		}
		if slash >= 0 {
			dot += slash + 1
		}
	}
	if dot < 0 {
		return "", s
	}
	typ := rest[dot+1:]
	if typ == "" || isVersionSuffix(typ) {
		// No type after the separator (".../yaml.v3"): not a qualified type.
		return "", s
	}
	path = rest[:dot]
	var pkg string
	switch {
	case versionSeg != "":
		// ".../uuid/v2" -> qualifier "uuid": the segment before "v2".
		pkg = ""
		if slash > 0 {
			if prev := strings.LastIndexByte(rest[:slash], '/'); prev >= 0 {
				pkg = rest[prev+1 : slash]
			} else {
				pkg = rest[:slash]
			}
		}
		if pkg == "" {
			pkg = tail[:strings.IndexByte(tail, '.')]
		}
	case slash >= 0:
		pkg = path[slash+1:]
	default:
		pkg = path
	}
	// Drop a ".vN" suffix from the qualifier ("yaml.v3" -> "yaml"). For the
	// version-segment case the qualifier is the previous segment, which can
	// itself carry such a suffix only in exotic paths; the same rule applies.
	if i := strings.LastIndexByte(pkg, '.'); i > 0 && isVersionSuffix(pkg[i+1:]) {
		pkg = pkg[:i]
	}
	if pkg == "" {
		return "", s
	}
	return path, prefix + pkg + "." + typ
}

// splitTypePrefix peels leading "[]", "*" and "map[K]" prefixes (possibly
// nested or combined, as in "map[string][]pkg.T", "[]*pkg.T" or
// "*pkg.T") off a type expression.
func splitTypePrefix(s string) (prefix, rest string) {
	for {
		switch {
		case strings.HasPrefix(s, "*"):
			prefix, s = prefix+"*", s[1:]
		case strings.HasPrefix(s, "[]"):
			prefix, s = prefix+"[]", s[2:]
		case strings.HasPrefix(s, "map["):
			// Find the ']' matching "map[", allowing nested brackets in the
			// key ("map[[16]byte]pkg.T", "map[qt.Null[string]]...").
			depth, end := 0, -1
			for i := 3; i < len(s); i++ {
				switch s[i] {
				case '[':
					depth++
				case ']':
					depth--
					if depth == 0 {
						end = i
					}
				}
				if end >= 0 {
					break
				}
			}
			if end < 0 {
				return prefix, s
			}
			prefix, s = prefix+s[:end+1], s[end+1:]
		default:
			return prefix, s
		}
	}
}

// versionSegment returns the type name when tail is a version segment
// followed by a type ("v2.UUID"), else "".
func versionSegment(tail string) string {
	dot := strings.IndexByte(tail, '.')
	if dot <= 0 || !isVersionSuffix(tail[:dot]) {
		return ""
	}
	typ := tail[dot+1:]
	if typ == "" || isVersionSuffix(typ) {
		return ""
	}
	return typ
}

// isVersionSuffix reports whether s is "v" followed by digits ("v2", "v3").
func isVersionSuffix(s string) bool {
	if len(s) < 2 || s[0] != 'v' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
