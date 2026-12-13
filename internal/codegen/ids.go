package codegen

import (
	"fmt"
	"sort"
	"strings"

	"github.com/noobmaisfier/qlx/internal/catalog"
	"github.com/noobmaisfier/qlx/internal/fpkey"
)

// idInfo names the ID type of one table: the marker that identifies its id
// space and the alias applications use.
type idInfo struct {
	owner  string // "schema.table" whose primary key defines the space
	space  string // the string qt.IDSpace returns
	marker string // Go name of the marker type
	alias  string // Go name of the ID alias
}

func newMapper(s *catalog.Schema, cfg Config, warn func(string)) *mapper {
	m := &mapper{s: s, over: cfg.Overrides, uuidBytes: cfg.UUID == "bytes", packTypes: newPackTypes(cfg.Extensions),
		enumNames: map[uint32]string{}, warn: warn, ids: cfg.IDs == "string", dateStd: cfg.Date == "stdlib", tsQT: cfg.Timestamptz != "stdlib", arrayNull: cfg.ArrayNulls,
		exclude: map[string]bool{}, idInfos: map[string]*idInfo{}, resolvePkg: cfg.ResolvePackage}
	for _, e := range cfg.Exclude {
		m.exclude[e] = true
	}
	m.notNull = viewNotNull(s, cfg.NotNull)
	return m
}

// checkConfigNames refuses a dotted config entry that names more than one
// relation (or more than one column, including two different columns of
// the same relation): a quoted identifier may itself contain a dot, so
// "a.b.c" is both schema "a.b" table "c" and schema "a" table "b.c", and
// a qualified and a bare reading can name different columns of one
// relation (schema and table both "a": "a.a.x" is column "x" qualified
// and column "a.x" bare). The entry is one string, so it cannot say which
// was meant, and applying it to both would silently give one of them the
// wrong type or nullability. Bare "table" and "table.column" forms are
// left alone: matching several schemas is their documented meaning.
// Overrides keys get the same protection against types: a key matching
// more than one type — qualified ("a.b.c" for both schema "a.b" type "c"
// and schema "a" type "b.c") or bare (one type name in several schemas)
// — is refused rather than applied to all of them by the mapper's
// first-hit lookup.
func checkConfigNames(s *catalog.Schema, cfg Config) error {
	// An entry reads two ways: qualified ("schema.table[.column]") and bare
	// ("table[.column]", matching that table in every schema). Each helper
	// returns what each reading names, keyed by the relation's schema and
	// name kept apart (a quoted identifier may contain a dot).
	tableTargets := func(e string) (qualified, bare map[tableOwner]bool) {
		qualified, bare = map[tableOwner]bool{}, map[tableOwner]bool{}
		for _, t := range s.Tables {
			o := tableOwner{t.Schema, t.Name}
			if e == t.Schema+"."+t.Name {
				qualified[o] = true
			}
			if e == t.Name {
				bare[o] = true
			}
		}
		return qualified, bare
	}
	// A column target is a (relation, column) pair, kept apart: keying by
	// relation alone would collapse a qualified and a bare reading that
	// name two different columns of the same relation into one target.
	type colTarget struct {
		owner  tableOwner
		column string
	}
	columnTargets := func(e string) (qualified, bare map[colTarget]bool) {
		qualified, bare = map[colTarget]bool{}, map[colTarget]bool{}
		for _, t := range s.Tables {
			o := tableOwner{t.Schema, t.Name}
			for _, c := range t.Columns {
				if e == t.Schema+"."+t.Name+"."+c.Name {
					qualified[colTarget{o, c.Name}] = true
				}
				if e == t.Name+"."+c.Name {
					bare[colTarget{o, c.Name}] = true
				}
			}
		}
		return qualified, bare
	}
	// unionCols is the deduplicated union of both readings, in a
	// deterministic order (relation, then column).
	unionCols := func(qualified, bare map[colTarget]bool) []colTarget {
		all := map[colTarget]bool{}
		for ct := range qualified {
			all[ct] = true
		}
		for ct := range bare {
			all[ct] = true
		}
		out := make([]colTarget, 0, len(all))
		for ct := range all {
			out = append(out, ct)
		}
		sort.Slice(out, func(i, j int) bool {
			if a, b := out[i].owner.String(), out[j].owner.String(); a != b {
				return a < b
			}
			return out[i].column < out[j].column
		})
		return out
	}
	union := func(qualified, bare map[tableOwner]bool) []string {
		all := map[tableOwner]bool{}
		for o := range qualified {
			all[o] = true
		}
		for o := range bare {
			all[o] = true
		}
		out := make([]string, 0, len(all))
		for o := range all {
			out = append(out, o.String())
		}
		sort.Strings(out)
		return out
	}
	// ambiguous is the dotted-entry ambiguity: when both readings name
	// something and together more than one relation, one string cannot say
	// which was meant. A bare name matching several schemas alone is not
	// ambiguous: matching every schema is the documented meaning of the
	// bare form.
	ambiguous := func(qualified, bare map[tableOwner]bool) bool {
		return len(qualified) > 0 && len(union(qualified, bare)) > 1
	}
	for _, e := range cfg.Exclude {
		qualified, bare := tableTargets(e)
		if ambiguous(qualified, bare) {
			return fmt.Errorf("config: exclude %q matches %s: a quoted name contains a dot, so one entry cannot say which; rename one of them", e, strings.Join(union(qualified, bare), " and "))
		}
	}
	checkColumnEntry := func(what, e string) error {
		qualified, bare := columnTargets(e)
		targets := unionCols(qualified, bare)
		if len(targets) <= 1 {
			return nil
		}
		// Refuse when a qualified reading exists (e.g. schema.table.col vs
		// table.col with a dot in a name) OR when a bare entry matches
		// different (table, column) pairs (e.g. public."a.b".c and
		// public.a."b.c" in the same schema). A bare-only match of the
		// exact same (table, column) across distinct schemas is the
		// documented bare meaning and passes.
		ambig := len(qualified) > 0
		if !ambig {
			first := targets[0]
			for _, ct := range targets[1:] {
				if ct.owner.table != first.owner.table || ct.column != first.column || ct.owner.schema == first.owner.schema {
					ambig = true
					break
				}
			}
		}
		if ambig {
			hits := make([]string, 0, len(targets))
			for _, ct := range targets {
				hits = append(hits, ct.owner.String()+"."+ct.column)
			}
			return fmt.Errorf("config: %s %q matches several columns (%s): a quoted name contains a dot, so one entry cannot say which; rename one of them", what, e, strings.Join(hits, ", "))
		}
		return nil
	}
	for _, e := range cfg.NotNull {
		if err := checkColumnEntry("not_null", e); err != nil {
			return err
		}
	}
	tables := map[tableOwner]*catalog.Table{}
	for i := range s.Tables {
		t := &s.Tables[i]
		tables[tableOwner{t.Schema, t.Name}] = t
	}
	excluded := func(schema, name string) bool {
		for _, e := range cfg.Exclude {
			if e == schema+"."+name || e == name {
				return true
			}
		}
		return false
	}
	for e := range cfg.JSONTypes {
		if err := checkColumnEntry("json_types", e); err != nil {
			return err
		}
		// A json_types entry that names nothing (a typo), a non-JSON column,
		// or an array of documents is silently ignored by the generator:
		// newTableGen only applies it to a scalar json/jsonb column. Refuse
		// it instead, so a typo cannot leave the column as RawMessage.
		qualified, bare := columnTargets(e)
		matched := 0
		for _, ct := range unionCols(qualified, bare) {
			t := tables[ct.owner]
			if t == nil || excluded(t.Schema, t.Name) {
				continue
			}
			matched++
			colOID := columnTypeOID(*t, ct.column)
			kind, typeName := jsonColumnKind(s, colOID)
			switch kind {
			case "json":
				// An override on the column's type (or on the base
				// of its domain chain, which resolve reaches the
				// same way) wins in resolve, so the column would
				// never take the json_types document type: refuse
				// the combination instead of ignoring one entry.
				if ov, ok := overrideOnDomainChain(s, cfg, colOID); ok {
					return fmt.Errorf("config: json_types %q names %s.%s.%s, whose type %s.%s also has an override: an override wins over json_types when the column type is resolved, so one of the two entries would be silently ignored; keep only one of them", e, t.Schema, t.Name, ct.column, ov.Schema, ov.Name)
				}
			case "array":
				return fmt.Errorf("config: json_types %q names %s.%s.%s, which is an array of json/jsonb: json_types sets the document type of one json/jsonb column, not of an array; use an override for the element type", e, t.Schema, t.Name, ct.column)
			default:
				return fmt.Errorf("config: json_types %q names %s.%s.%s, which is not a json/jsonb column (type %s): a json_types entry only types a json/jsonb document", e, t.Schema, t.Name, ct.column, typeName)
			}
		}
		if matched == 0 {
			return fmt.Errorf("config: json_types %q names no generated json/jsonb column (use table.column or schema.table.column, and do not exclude the table)", e)
		}
	}
	// Overrides keys, in sorted order so the refusal is deterministic. A
	// key matches a type the way mapper.override looks it up: qualified
	// ("schema.type") or bare (the type name alone).
	keys := make([]string, 0, len(cfg.Overrides))
	for k := range cfg.Overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		seen := map[string]bool{}
		var hits []string
		for _, t := range s.Types {
			if k != t.Schema+"."+t.Name && k != t.Name {
				continue
			}
			id := fpkey.Key(t.Schema, t.Name)
			if seen[id] {
				continue
			}
			seen[id] = true
			hits = append(hits, t.Schema+"."+t.Name)
		}
		if len(hits) > 1 {
			return fmt.Errorf("config: overrides %q matches several types (%s): a quoted name contains a dot, so one entry cannot say which, or a bare name matches a type in several schemas; qualify it as schema.type or rename one of them", k, strings.Join(hits, ", "))
		}
	}
	return nil
}

// overrideOnDomainChain reports whether an override applies to the type
// oid or to a base reached by following domains, in the order mapper.resolve
// checks them (the type itself first, then each domain's base). It returns
// the type carrying the matching override.
func overrideOnDomainChain(s *catalog.Schema, cfg Config, oid uint32) (catalog.Type, bool) {
	seen := map[uint32]bool{}
	for oid != 0 && !seen[oid] {
		seen[oid] = true
		t, ok := s.TypeByOID(oid)
		if !ok {
			return catalog.Type{}, false
		}
		for _, k := range []string{t.Schema + "." + t.Name, t.Name} {
			if _, ok := cfg.Overrides[k]; ok {
				return t, true
			}
		}
		if t.Kind != "d" {
			return catalog.Type{}, false
		}
		oid = t.Base
	}
	return catalog.Type{}, false
}

// columnTypeOID is the PostgreSQL type OID of a table column, 0 when the
// table has no such column.
func columnTypeOID(t catalog.Table, name string) uint32 {
	for _, c := range t.Columns {
		if c.Name == name {
			return c.TypeOID
		}
	}
	return 0
}

// isBuiltinJSONType mirrors resolve's identity gate for the builtin
// json/jsonb types: a user type merely NAMED json/jsonb (an enum, a
// composite, a range in some schema) is not the builtin, and a
// json_types entry naming a column of it must refuse instead of being
// silently ignored by the generator.
func isBuiltinJSONType(t catalog.Type) bool {
	if t.Name != "json" && t.Name != "jsonb" {
		return false
	}
	return t.Schema == "pg_catalog" || t.Schema == "" || t.Kind == "b"
}

// jsonColumnKind classifies a column type for json_types: "json" for a scalar
// json/jsonb (a domain over one included), "array" for an array of them, and
// "other" for everything else. typeName describes the type for the refusal
// message.
func jsonColumnKind(s *catalog.Schema, oid uint32) (kind, typeName string) {
	t, ok := s.TypeByOID(oid)
	if !ok {
		return "other", fmt.Sprintf("oid %d", oid)
	}
	seen := map[uint32]bool{}
	// Follow domains to the type carrying the array/document shape.
	for t.Kind == "d" && t.Base != 0 && !seen[t.OID] {
		seen[t.OID] = true
		base, ok := s.TypeByOID(t.Base)
		if !ok {
			break
		}
		t = base
	}
	typeName = t.Name
	if t.Schema != "" {
		typeName = t.Schema + "." + t.Name
	}
	if t.Category == "A" {
		if e, ok := s.TypeByOID(t.Elem); ok {
			eseen := map[uint32]bool{}
			for e.Kind == "d" && e.Base != 0 && !eseen[e.OID] {
				eseen[e.OID] = true
				b, ok := s.TypeByOID(e.Base)
				if !ok {
					break
				}
				e = b
			}
			if isBuiltinJSONType(e) {
				return "array", typeName
			}
		}
		return "other", typeName
	}
	if isBuiltinJSONType(t) {
		return "json", typeName
	}
	return "other", typeName
}

// viewNotNull resolves the not_null entries to "schema.view.column" keys of
// the view and materialized-view columns they name. Entries that match
// nothing are left out here; checkNotNull reports them.
func viewNotNull(s *catalog.Schema, entries []string) map[string]bool {
	want := map[string]bool{}
	for _, e := range entries {
		want[e] = true
	}
	out := map[string]bool{}
	for _, t := range s.Tables {
		if t.Kind != "v" && t.Kind != "m" {
			continue
		}
		for _, c := range t.Columns {
			if want[t.Schema+"."+t.Name+"."+c.Name] || want[t.Name+"."+c.Name] {
				out[t.Schema+"."+t.Name+"."+c.Name] = true
			}
		}
	}
	return out
}

// checkNotNull refuses a not_null entry that does not name a generated view
// column, so a typo or a renamed column cannot leave a column nullable without
// notice. Excluded views are skipped, matching json_types.
func checkNotNull(s *catalog.Schema, entries, exclude []string) error {
	excluded := map[string]bool{}
	for _, e := range exclude {
		excluded[e] = true
	}
	for _, e := range entries {
		var viewCol, tableCol bool
		for _, t := range s.Tables {
			if excluded[t.Schema+"."+t.Name] || excluded[t.Name] {
				continue
			}
			for _, c := range t.Columns {
				if e != t.Schema+"."+t.Name+"."+c.Name && e != t.Name+"."+c.Name {
					continue
				}
				if t.Kind == "v" || t.Kind == "m" {
					viewCol = true
				} else {
					tableCol = true
				}
			}
		}
		switch {
		case viewCol:
		case tableCol:
			return fmt.Errorf("config: not_null %q names a table column: its nullability comes from the schema (NOT NULL); not_null is for views and materialized views", e)
		default:
			return fmt.Errorf("config: not_null %q names no view or materialized-view column (use view.column or schema.view.column)", e)
		}
	}
	return nil
}

func (m *mapper) table(schema, name string) (catalog.Table, bool) {
	for _, t := range m.s.Tables {
		if t.Schema == schema && t.Name == name {
			return t, true
		}
	}
	return catalog.Table{}, false
}

func isIntType(name string) bool { return name == "int2" || name == "int4" || name == "int8" }

// idColumn identifies one column on the foreign-key path being followed.
type idColumn struct{ schema, table, column string }

// maxIDDepth bounds a foreign-key chain. A cycle is cut earlier by the path
// set, so this only guards a pathologically long acyclic chain; reaching it
// is reported as an error, never silently answered with a fresh ID space.
const maxIDDepth = 64

// idFor reports the ID type of column col of the table, or nil when the column
// is not an integer key. A primary key defines its table's id space; a
// foreign key (or a primary key that is itself a foreign key, as in a 1:1
// extension table) takes the space of the column it references.
func (m *mapper) idFor(nm *namer, t catalog.Table, col string, depth int) *idInfo {
	return m.idForPath(nm, t, col, depth, &idPath{seen: map[idColumn]bool{}})
}

// idPath is the foreign-key path being followed: the set for lookup and the
// ordered list to recover the cycle when a key repeats.
type idPath struct {
	seen  map[idColumn]bool
	order []idColumn
}

// primaryID is the ID space a single-column integer primary key owns,
// created once per relation (a foreign key to it reuses it).
func (m *mapper) primaryID(nm *namer, t catalog.Table, col string) *idInfo {
	if len(t.PrimaryKey) != 1 || t.PrimaryKey[0] != col {
		return nil
	}
	// The injective relation key, not "schema.table": a quoted name may
	// contain a dot, and two relations must never share an ID space.
	key := fpkey.Key(t.Schema, t.Name)
	if info, ok := m.idInfos[key]; ok {
		return info
	}
	info := &idInfo{owner: key, space: key}
	info.marker = nm.take(nm.local(t.Schema, t.Name)+"IDSpace", camel(t.Schema))
	info.alias = nm.take(nm.localSingular(t.Schema, t.Name)+"ID", camel(t.Schema))
	m.idInfos[key] = info
	return info
}

// resolveCycle anchors a foreign-key cycle on its smallest relation that owns
// an ID space, so every table of the cycle resolves to the same space
// whichever one is visited first.
func (m *mapper) resolveCycle(nm *namer, path *idPath, repeated idColumn) *idInfo {
	start := 0
	for i, k := range path.order {
		if k == repeated {
			start = i
			break
		}
	}
	cycle := append([]idColumn(nil), path.order[start:]...)
	sort.Slice(cycle, func(i, j int) bool {
		a, b := cycle[i], cycle[j]
		if a.schema != b.schema {
			return a.schema < b.schema
		}
		if a.table != b.table {
			return a.table < b.table
		}
		return a.column < b.column
	})
	for _, k := range cycle {
		if t, ok := m.table(k.schema, k.table); ok {
			if info := m.primaryID(nm, t, k.column); info != nil {
				return info
			}
		}
	}
	return nil
}

// cycleAhead looks for a foreign-key cycle reachable from (t, col) without
// a depth ceiling: it is the depth-cap counterpart of the path.seen test in
// idForPath. A ring longer than maxIDDepth repeats a path node only beyond
// the cap, so at the cap the walk continues (with its own seen set) until
// it either repeats a node — a cycle, anchored exactly as resolveCycle
// anchors an in-path repeat — or terminates, proving the chain acyclic.
// found reports whether a cycle was reached at all (even one no member of
// which owns a primary key to anchor on, which idForPath below the cap
// also answers with nil rather than an error).
func (m *mapper) cycleAhead(nm *namer, t catalog.Table, col string, path *idPath) (info *idInfo, found bool) {
	stack := append([]idColumn(nil), path.order...)
	inStack := make(map[idColumn]bool, len(path.seen))
	for k := range path.seen {
		inStack[k] = true
	}
	done := map[idColumn]bool{}
	var walk func(t catalog.Table, col string) (*idInfo, bool)
	walk = func(t catalog.Table, col string) (*idInfo, bool) {
		if !m.ids || t.Kind != "r" && t.Kind != "p" || m.exclude[t.Schema+"."+t.Name] || m.exclude[t.Name] {
			return nil, false
		}
		key := idColumn{t.Schema, t.Name, col}
		if inStack[key] {
			p := &idPath{order: stack}
			return m.resolveCycle(nm, p, key), true
		}
		if done[key] {
			return nil, false
		}
		var c *catalog.Column
		for i := range t.Columns {
			if t.Columns[i].Name == col {
				c = &t.Columns[i]
			}
		}
		if c == nil {
			done[key] = true
			return nil, false
		}
		ty, ok := m.s.TypeByOID(c.TypeOID)
		if !ok || ty.Schema != "pg_catalog" || !isIntType(ty.Name) {
			done[key] = true
			return nil, false
		}
		if _, over := m.override(ty); over {
			done[key] = true
			return nil, false
		}
		inStack[key] = true
		stack = append(stack, key)
		foundCycle := false
		for _, k := range t.Constraints {
			if k.Type == "f" && len(k.Columns) == 1 && k.Columns[0] == col && len(k.RefColumns) == 1 {
				if rt, ok := m.table(k.RefSchema, k.RefTable); ok {
					if info, cyc := walk(rt, k.RefColumns[0]); info != nil {
						return info, true
					} else if cyc {
						foundCycle = true
					}
				}
			}
		}
		stack = stack[:len(stack)-1]
		delete(inStack, key)
		done[key] = true
		return nil, foundCycle
	}
	return walk(t, col)
}

func (m *mapper) idForPath(nm *namer, t catalog.Table, col string, depth int, path *idPath) *idInfo {
	if !m.ids || t.Kind != "r" && t.Kind != "p" {
		return nil
	}
	if m.exclude[t.Schema+"."+t.Name] || m.exclude[t.Name] {
		return nil
	}
	// A repeat on the current path is a cycle, and a cycle is resolved by
	// anchoring it (resolveCycle) however long the ring is: test it before
	// the depth ceiling, or a ring longer than maxIDDepth would be
	// reported as a too-deep chain instead of being anchored. A key is
	// only in seen once its column and type have been validated below on
	// the first visit, so checking the repeat here is sound.
	key := idColumn{t.Schema, t.Name, col}
	if path.seen[key] {
		return m.resolveCycle(nm, path, key)
	}
	if depth > maxIDDepth {
		// The repeat may lie beyond the cap (a ring longer than
		// maxIDDepth): look ahead for a cycle before refusing, so a
		// long ring anchors on one space instead of splitting at the
		// cap. When a PK-less cycle lies ahead, fall back to this
		// column's own PK if it owns one. An acyclic chain still gets
		// the depth refusal.
		if info, cyc := m.cycleAhead(nm, t, col, path); info != nil {
			return info
		} else if cyc {
			return m.primaryID(nm, t, col)
		}
		if nm.err == nil {
			nm.err = fmt.Errorf("id space: the foreign-key chain through %s.%s(%s) is deeper than %d relations; an ID space cannot be resolved past the limit", t.Schema, t.Name, col, maxIDDepth)
		}
		return nil
	}
	var c *catalog.Column
	for i := range t.Columns {
		if t.Columns[i].Name == col {
			c = &t.Columns[i]
		}
	}
	if c == nil {
		return nil
	}
	ty, ok := m.s.TypeByOID(c.TypeOID)
	if !ok || ty.Schema != "pg_catalog" || !isIntType(ty.Name) {
		return nil // domains over integers and overridden types stay as they are
	}
	if _, over := m.override(ty); over {
		return nil
	}
	path.seen[key] = true
	path.order = append(path.order, key)
	defer func() {
		delete(path.seen, key)
		path.order = path.order[:len(path.order)-1]
	}()
	for _, k := range t.Constraints {
		if k.Type == "f" && len(k.Columns) == 1 && k.Columns[0] == col && len(k.RefColumns) == 1 {
			if rt, ok := m.table(k.RefSchema, k.RefTable); ok {
				if info := m.idForPath(nm, rt, k.RefColumns[0], depth+1, path); info != nil {
					return info
				}
			}
		}
	}
	return m.primaryID(nm, t, col)
}

func idGoType(info *idInfo, pgName string) goType {
	e := "qt." + "ID[" + info.marker + "]"
	return goType{expr: e, fam: famCol, pg: `qlx.NewPgType[` + e + `]("pg_catalog", "` + pgName + `")`, nullOK: true}
}

func (m *mapper) intName(oid uint32) string {
	if t, ok := m.s.TypeByOID(oid); ok {
		return t.Name
	}
	return "int8"
}
