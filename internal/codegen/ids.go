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
// relation (or one relation's column): a quoted identifier may itself contain
// a dot, so "a.b.c" is both schema "a.b" table "c" and schema "a" table "b.c".
// The entry is one string, so it cannot say which was meant, and applying it to
// both would silently give one of them the wrong type or nullability. Bare
// "table" and "table.column" forms are left alone: matching several schemas is
// their documented meaning. Overrides keys get the same protection against
// types: a key matching more than one type — qualified ("a.b.c" for both
// schema "a.b" type "c" and schema "a" type "b.c") or bare (one type name
// in several schemas) — is refused rather than applied to all of them by
// the mapper's first-hit lookup.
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
	columnTargets := func(e string) (qualified, bare map[tableOwner]string) {
		qualified, bare = map[tableOwner]string{}, map[tableOwner]string{}
		for _, t := range s.Tables {
			o := tableOwner{t.Schema, t.Name}
			for _, c := range t.Columns {
				if e == t.Schema+"."+t.Name+"."+c.Name {
					qualified[o] = c.Name
				}
				if e == t.Name+"."+c.Name {
					bare[o] = c.Name
				}
			}
		}
		return qualified, bare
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
		all := map[tableOwner]bool{}
		for o := range qualified {
			all[o] = true
		}
		for o := range bare {
			all[o] = true
		}
		if len(qualified) > 0 && len(all) > 1 {
			hits := make([]string, 0, len(all))
			for o := range all {
				hits = append(hits, o.String())
			}
			sort.Strings(hits)
			return fmt.Errorf("config: %s %q matches a column of several relations (%s): a quoted name contains a dot, so one entry cannot say which; rename one of them", what, e, strings.Join(hits, ", "))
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
		all := map[tableOwner]string{}
		for o, c := range qualified {
			all[o] = c
		}
		for o, c := range bare {
			all[o] = c
		}
		matched := 0
		for o, colName := range all {
			t := tables[o]
			if t == nil || excluded(t.Schema, t.Name) {
				continue
			}
			matched++
			kind, typeName := jsonColumnKind(s, columnTypeOID(*t, colName))
			switch kind {
			case "json":
			case "array":
				return fmt.Errorf("config: json_types %q names %s.%s.%s, which is an array of json/jsonb: json_types sets the document type of one json/jsonb column, not of an array; use an override for the element type", e, t.Schema, t.Name, colName)
			default:
				return fmt.Errorf("config: json_types %q names %s.%s.%s, which is not a json/jsonb column (type %s): a json_types entry only types a json/jsonb document", e, t.Schema, t.Name, colName, typeName)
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

// jsonColumnKind classifies a column type for json_types: "json" for a scalar
// json/jsonb (a domain over one included), "array" for an array of them, and
// "other" for everything else. typeName describes the type for the refusal
// message.
func jsonColumnKind(s *catalog.Schema, oid uint32) (kind, typeName string) {
	t, ok := s.TypeByOID(oid)
	if !ok {
		return "other", fmt.Sprintf("oid %d", oid)
	}
	// Follow domains to the type carrying the array/document shape.
	for t.Kind == "d" && t.Base != 0 {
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
			for e.Kind == "d" && e.Base != 0 {
				b, ok := s.TypeByOID(e.Base)
				if !ok {
					break
				}
				e = b
			}
			if e.Name == "json" || e.Name == "jsonb" {
				return "array", typeName
			}
		}
		return "other", typeName
	}
	if t.Name == "json" || t.Name == "jsonb" {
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

// checkNotNull refuses a not_null entry that does not name a view column, so a
// typo or a renamed column cannot leave a column nullable without notice.
func checkNotNull(s *catalog.Schema, entries []string) error {
	for _, e := range entries {
		var viewCol, tableCol bool
		for _, t := range s.Tables {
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

func (m *mapper) idForPath(nm *namer, t catalog.Table, col string, depth int, path *idPath) *idInfo {
	if !m.ids || t.Kind != "r" && t.Kind != "p" {
		return nil
	}
	if m.exclude[t.Schema+"."+t.Name] || m.exclude[t.Name] {
		return nil
	}
	if depth > maxIDDepth {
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
	key := idColumn{t.Schema, t.Name, col}
	if path.seen[key] {
		// A foreign-key cycle has no natural end: anchor it deterministically
		// instead of letting each end create a space for the other.
		return m.resolveCycle(nm, path, key)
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
