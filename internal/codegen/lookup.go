package codegen

import (
	"github.com/noobmaisfier/qlx/internal/catalog"
)

// ColumnName ties a SQL column to the Go field that represents it.
type ColumnName struct {
	SQL      string
	Field    string
	Family   string // "num", "text", "time", "date", "bool", "array", "json", "col"
	Nullable bool
	GoType   string
}

// TableName ties a SQL relation to its generated symbol.
type TableName struct {
	Schema  string
	SQL     string
	Symbol  string // "Users": the value users write in From(...)
	Columns []ColumnName
}

// Column finds a column by its SQL name.
func (t TableName) Column(name string) (ColumnName, bool) {
	for _, c := range t.Columns {
		if c.SQL == name {
			return c, true
		}
	}
	return ColumnName{}, false
}

var familyNames = map[family]string{
	famCol: "col", famNum: "num", famText: "text", famTime: "time", famDate: "date",
	famBool: "bool", famArray: "array", famJSON: "json",
}

// reserveEnums assigns unique Go type and constant names for every enum in s
// and reserves them in nm so later tables and functions never collide.
func reserveEnums(s *catalog.Schema, m *mapper, nm *namer) ([]catalog.Type, map[uint32][]string) {
	var enums []catalog.Type
	for _, t := range s.Types {
		if t.Kind == "e" {
			enums = append(enums, t)
		}
	}
	for _, t := range enums {
		// The enum also declares XType and XValues: take them now, so that a
		// label spelled "type" or "values", another enum or a table cannot
		// end up with the same name.
		name := nm.take(nm.local(t.Schema, t.Name), camel(t.Schema))
		for nm.used[name+"Type"] || nm.used[name+"Values"] {
			name = nm.take(name+"E", "")
		}
		nm.used[name+"Type"], nm.used[name+"Values"] = true, true
		m.enumNames[t.OID] = name
	}
	consts := make(map[uint32][]string, len(enums))
	for _, t := range enums {
		en, _ := s.EnumByOID(t.OID)
		goName := m.enumNames[t.OID]
		seen := map[string]bool{}
		var names []string
		for _, l := range en.Labels {
			c := goName + camel(l)
			for i := 2; seen[c] || nm.used[c]; i++ {
				c = goName + camel(l) + itoa(i)
			}
			seen[c] = true
			nm.used[c] = true
			names = append(names, c)
		}
		consts[t.OID] = names
	}
	return enums, consts
}

// Names replays the naming decisions of Generate (enums first, then tables in
// lock order) without producing source, so that tools which emit code against
// the generated package (sql2go) agree with it symbol for symbol.
//
// When Generate would refuse (a cross-schema table-name conflict leaves
// namer.err set), Names returns that error: the names it disambiguated to
// would not exist in any generated package. Names applies the same
// fingerprint version gate as Generate, so a legacy (v1), invalid (negative)
// or too-new lock is refused here too rather than silently replayed.
func Names(s *catalog.Schema, cfg Config) ([]TableName, error) {
	if err := checkFingerprintVersion(s); err != nil {
		return nil, err
	}
	cfg.Schemas = uniqueSchemas(cfg.Schemas)
	if err := checkConfigNames(s, cfg); err != nil {
		return nil, err
	}
	if err := checkNotNull(s, cfg.NotNull, cfg.Exclude); err != nil {
		return nil, err
	}
	m := newMapper(s, cfg, func(string) {})
	nm := newNamer(cfg)
	exclude := m.exclude
	reserveEnums(s, m, nm)
	multi := len(cfg.Schemas) > 1
	var out []TableName
	for _, t := range s.Tables {
		if exclude[t.Schema+"."+t.Name] || exclude[t.Name] {
			continue
		}
		g := newTableGen(m, nm, t, multi, cfg.JSONTypes)
		tn := TableName{Schema: t.Schema, SQL: t.Name, Symbol: g.sym}
		for _, c := range g.cols {
			tn.Columns = append(tn.Columns, ColumnName{
				SQL: c.col.Name, Field: c.field, Family: familyNames[c.typ.fam],
				Nullable: c.nullable, GoType: c.goT,
			})
		}
		out = append(out, tn)
	}
	if nm.err != nil {
		return nil, nm.err
	}
	return out, nil
}
