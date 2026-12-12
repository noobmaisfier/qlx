package codegen

import (
	"fmt"
	"sort"
	"strings"
	"unicode"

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
	// quals maps each import path to the package qualifier the expression
	// actually uses for it (a resolver's package name, or the heuristic's):
	// the qualifier need not be the path's last segment (".../foo/v2" is
	// referred to as foo), so collision and shadowing checks must not
	// re-derive it from the path. Nil when no resolver/heuristic leaf named
	// it (built-ins), where the path-derived qualifier is right.
	quals  map[string]string
	nullOK bool // can be wrapped in qt.Null (false for slices and raw JSON)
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
	// resolvePkg is Config.ResolvePackage, carried here so type-ref
	// resolution (overrides, json_types) can ask the real toolchain.
	// Nil means the heuristic fallback.
	resolvePkg func(importPath string) (pkgName string, typeNames map[string]bool, ok bool)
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
			return goType{expr: "[]" + el, fam: famArray, elem: el, imports: e.imports, quals: e.quals}
		}
		out := goType{expr: "[]" + e.expr, fam: famArray, elem: e.expr, imports: e.imports, quals: e.quals}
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
		return goType{expr: "qt.Range[" + e.expr + "]", fam: famCol, imports: e.imports, quals: e.quals}
	case t.Kind == "m":
		r := m.resolve(t.MultiOf)
		return goType{expr: "qt.Multirange[" + elemOfRange(r.expr) + "]", fam: famCol, imports: r.imports, quals: r.quals}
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
		name, imports, quals, ok := m.resolveTypeRefQ(o.Type)
		if !ok {
			name, imports = o.Type, nil
		}
		// A slice or map is already nil-able: like the built-in arrays it
		// stays unwrapped, and a nullable column holds nil for NULL.
		sliceLike := strings.HasPrefix(o.Type, "[]") || strings.HasPrefix(o.Type, "map[")
		g := goType{expr: name, fam: familyOf(o.Family), nullOK: !sliceLike, imports: imports, quals: quals}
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

// heuristicSplitLeaf is the historical splitImport heuristic: it turns
// "github.com/google/uuid.UUID" into the import path and the qualified Go
// expression "uuid.UUID", guessing the package/type separator.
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
// It is the fallback for resolveTypeRef: used for a whole string by
// splitImport (kept for existing tests and single-leaf refs) and per leaf
// by the parser when no resolver is configured or none resolves a leaf.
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
func heuristicSplitLeaf(s string) (path, expr string) {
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

// splitImport is the historical single-import heuristic, kept for existing
// tests: it returns at most one import path. New call sites use
// resolveTypeRef, which understands every leaf of a compound type.
func splitImport(s string) (path, expr string) {
	return heuristicSplitLeaf(s)
}

// resolveTypeRef parses a type reference from an override or json_types
// entry and renders it as a Go type expression plus every import path it
// needs.
//
// Grammar (whitespace tolerated around tokens):
//
//	Type := ("*" | "[]" | "[" size "]")* (MapType | GenericOrLeaf)
//	MapType := "map[" Type "]" Type
//	Leaf := importpath "." Ident ("[" TypeList "]")?
//
// Each leaf is resolved independently (see resolveLeaf): with a resolver
// the actual package name is used; without one (or when no candidate
// resolves) the heuristicSplitLeaf guess is used for that leaf, so a
// qualified map key or generic argument at least gets its heuristic
// import instead of none. ok is false only when the string does not parse
// as a type at all; callers then fall back to the raw string.
func (m *mapper) resolveTypeRef(s string) (expr string, imports []string, ok bool) {
	expr, imports, _, ok = m.resolveTypeRefQ(s)
	return expr, imports, ok
}

// resolveTypeRefQ is resolveTypeRef plus, per import path, the qualifier
// the rendered expression uses for that package.
func (m *mapper) resolveTypeRefQ(s string) (expr string, imports []string, quals map[string]string, ok bool) {
	var resolve func(string) (string, map[string]bool, bool)
	if m != nil {
		resolve = m.resolvePkg
	}
	p := &typeRefParser{s: s, resolve: resolve, seen: map[string]bool{}, quals: map[string]string{}}
	expr, ok = p.parseType(0)
	if !ok {
		return "", nil, nil, false
	}
	p.skipSpace()
	if p.pos != len(p.s) {
		return "", nil, nil, false
	}
	return expr, p.imports, p.quals, true
}

type typeRefParser struct {
	s       string
	pos     int
	resolve func(importPath string) (pkgName string, typeNames map[string]bool, ok bool)
	imports []string
	quals   map[string]string
	seen    map[string]bool
}

const maxTypeRefDepth = 100

func (p *typeRefParser) skipSpace() {
	for p.pos < len(p.s) && (p.s[p.pos] == ' ' || p.s[p.pos] == '\t') {
		p.pos++
	}
}

func (p *typeRefParser) addImport(path, qual string) {
	if path == "" {
		return
	}
	if qual != "" {
		if p.quals == nil {
			p.quals = map[string]string{}
		}
		p.quals[path] = qual
	}
	if p.seen[path] {
		return
	}
	p.seen[path] = true
	p.imports = append(p.imports, path)
}

func (p *typeRefParser) parseType(depth int) (string, bool) {
	if depth > maxTypeRefDepth {
		return "", false
	}
	p.skipSpace()
	var prefix strings.Builder
	for {
		switch {
		case p.pos < len(p.s) && p.s[p.pos] == '*':
			prefix.WriteByte('*')
			p.pos++
		case strings.HasPrefix(p.s[p.pos:], "[]"):
			prefix.WriteString("[]")
			p.pos += 2
		case p.pos < len(p.s) && p.s[p.pos] == '[':
			// A sized array, "[16]byte": the size is kept verbatim.
			end := strings.IndexByte(p.s[p.pos:], ']')
			if end < 0 {
				return "", false
			}
			prefix.WriteString(p.s[p.pos : p.pos+end+1])
			p.pos += end + 1
		default:
			goto prefixesDone
		}
		p.skipSpace()
	}
prefixesDone:
	p.skipSpace()
	if strings.HasPrefix(p.s[p.pos:], "map[") {
		p.pos += len("map[")
		key, ok := p.parseType(depth + 1)
		if !ok {
			return "", false
		}
		p.skipSpace()
		if p.pos >= len(p.s) || p.s[p.pos] != ']' {
			return "", false
		}
		p.pos++
		val, ok := p.parseType(depth + 1)
		if !ok {
			return "", false
		}
		return prefix.String() + "map[" + key + "]" + val, true
	}
	// A leaf: a (possibly qualified) identifier, stopping at the bracket
	// that opens generic arguments, a closing bracket or comma, or a
	// prefix separator.
	start := p.pos
	for p.pos < len(p.s) {
		switch p.s[p.pos] {
		case '[', ']', ',', '*', ' ', '\t':
			goto leafDone
		}
		p.pos++
	}
leafDone:
	token := p.s[start:p.pos]
	if token == "" {
		return "", false
	}
	if p.pos < len(p.s) && p.s[p.pos] == '[' {
		// Resolve the outer leaf before its arguments so imports are
		// collected in the order the leaves appear in the string.
		leafExpr := p.resolveLeaf(token)
		p.pos++ // consume '[' opening the type arguments
		var args []string
		for {
			arg, ok := p.parseType(depth + 1)
			if !ok {
				return "", false
			}
			args = append(args, arg)
			p.skipSpace()
			if p.pos < len(p.s) && p.s[p.pos] == ',' {
				p.pos++
				continue
			}
			break
		}
		if p.pos >= len(p.s) || p.s[p.pos] != ']' {
			return "", false
		}
		p.pos++
		return prefix.String() + leafExpr + "[" + strings.Join(args, ", ") + "]", true
	}
	return prefix.String() + p.resolveLeaf(token), true
}

// leafCandidate is one (importPath, typeName) split of a leaf token.
type leafCandidate struct {
	importPath string
	typeName   string
}

// leafCandidates returns every plausible split of token, longest import
// path first: each '.' whose suffix is a single valid identifier (no
// slash, dot or bracket — a valid identifier contains none), plus the
// heuristic split (version-segment aware) when it cuts differently.
func leafCandidates(token string) []leafCandidate {
	var out []leafCandidate
	seen := map[leafCandidate]bool{}
	add := func(importPath, typeName string) {
		c := leafCandidate{importPath: importPath, typeName: typeName}
		if importPath == "" || !isValidIdent(typeName) || seen[c] {
			return
		}
		seen[c] = true
		out = append(out, c)
	}
	for i := 0; i < len(token); i++ {
		if token[i] == '.' {
			add(token[:i], token[i+1:])
		}
	}
	if path, expr := heuristicSplitLeaf(token); path != "" {
		if i := strings.LastIndexByte(expr, '.'); i >= 0 {
			add(path, expr[i+1:])
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if len(out[i].importPath) != len(out[j].importPath) {
			return len(out[i].importPath) > len(out[j].importPath)
		}
		if out[i].importPath != out[j].importPath {
			return out[i].importPath < out[j].importPath
		}
		return out[i].typeName < out[j].typeName
	})
	return out
}

func isValidIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if r == '_' || unicode.IsLetter(r) || (i > 0 && unicode.IsDigit(r)) {
			continue
		}
		return false
	}
	return true
}

// resolveLeaf renders one leaf token ("example.com/app/model.Settings",
// "string", "v2" in "example.com/pkg.v2") as a Go expression, recording
// its import.
//
// With a resolver, candidates are tried longest import path first; a
// candidate counts only when the resolver knows the package AND its type
// set contains the type name, and the emitted qualifier is the resolver's
// actual package name. Without a resolver — or when no candidate
// resolves — the heuristic guess for this leaf is used (which may mean
// no split at all, leaving the token verbatim).
func (p *typeRefParser) resolveLeaf(token string) string {
	if !strings.Contains(token, ".") {
		return token
	}
	if p.resolve != nil {
		for _, c := range leafCandidates(token) {
			pkgName, typeNames, ok := p.resolve(c.importPath)
			if !ok || pkgName == "" || !typeNames[c.typeName] {
				continue
			}
			p.addImport(c.importPath, pkgName)
			return pkgName + "." + c.typeName
		}
	}
	if path, expr := heuristicSplitLeaf(token); path != "" {
		p.addImport(path, importQualifier(path))
		return expr
	}
	return token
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
