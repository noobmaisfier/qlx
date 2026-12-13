package codegen

import (
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx/internal/catalog"
)

// A dotted entry names two relations when a quoted identifier itself holds a
// dot: "a.b.c" is schema "a.b" table "c" and schema "a" table "b.c". Applying
// it to both would silently mistype one of them, so it is refused.
func TestCheckConfigNamesRefusesAmbiguousDottedEntries(t *testing.T) {
	s := &catalog.Schema{
		Tables: []catalog.Table{
			{Schema: "a.b", Name: "c", Columns: []catalog.Column{{Name: "x", TypeOID: 3802}}},
			{Schema: "a", Name: "b.c", Columns: []catalog.Column{{Name: "x", TypeOID: 3802}}},
		},
		Types: []catalog.Type{
			{OID: 1, Schema: "a.b", Name: "c"},
			{OID: 2, Schema: "a", Name: "b.c"},
			{OID: 3, Schema: "s1", Name: "dup"},
			{OID: 4, Schema: "s2", Name: "dup"},
			{OID: 5, Schema: "s1", Name: "solo"},
			{OID: 3802, Schema: "pg_catalog", Name: "jsonb", Kind: "b"},
		},
	}
	bad := map[string]Config{
		"exclude":             {Exclude: []string{"a.b.c"}},
		"json_types":          {JSONTypes: map[string]string{"a.b.c.x": "example.com/x.T"}},
		"not_null":            {NotNull: []string{"a.b.c.x"}},
		"overrides_qualified": {Overrides: Overrides{"a.b.c": {Type: "example.com/x.T"}}},
		"overrides_bare":      {Overrides: Overrides{"dup": {Type: "example.com/x.T"}}},
	}
	for what, cfg := range bad {
		if err := checkConfigNames(s, cfg); err == nil || !strings.Contains(err.Error(), "quoted name contains a dot") {
			t.Errorf("%s: got %v, want the ambiguity error", what, err)
		}
	}
	good := []Config{
		{Exclude: []string{"c"}},                                     // bare: every schema, by design
		{JSONTypes: map[string]string{"c.x": ""}},                    // bare table.column
		{Exclude: []string{"a.b.c.d"}},                               // matches no relation
		{NotNull: []string{"c.x"}},                                   // bare table.column
		{Overrides: Overrides{"s1.solo": {Type: "example.com/x.T"}}}, // qualified, one type
		{Overrides: Overrides{"solo": {Type: "example.com/x.T"}}},    // bare, one type
		{Overrides: Overrides{"missing": {Type: "example.com/x.T"}}}, // matches no type
	}
	for _, cfg := range good {
		if err := checkConfigNames(s, cfg); err != nil {
			t.Errorf("unexpected error for %+v: %v", cfg, err)
		}
	}
}

// json_types combined with an override on the column's type — or on the
// base of its domain chain, which resolve reaches the same way — is
// refused: the override wins in resolve, so the json_types document type
// would be silently ignored.
func TestCheckConfigNamesRefusesJSONTypesWithOverride(t *testing.T) {
	s := &catalog.Schema{
		Tables: []catalog.Table{{
			Schema: "public", Name: "items", Kind: "r",
			Columns: []catalog.Column{
				{Name: "meta", TypeOID: 3802},
				{Name: "doc", TypeOID: 9001},
				{Name: "doc2", TypeOID: 9002},
			},
		}},
		Types: []catalog.Type{
			{OID: 3802, Schema: "pg_catalog", Name: "jsonb", Kind: "b"},
			{OID: 9001, Schema: "public", Name: "myjson", Kind: "d", Base: 3802},
			{OID: 9002, Schema: "public", Name: "myjson2", Kind: "d", Base: 9001},
			{OID: 9003, Schema: "public", Name: "other", Kind: "b"},
		},
	}
	bad := map[string]Config{
		// Override on the domain type itself.
		"on_domain": {JSONTypes: map[string]string{"items.doc": "example.com/x.T"}, Overrides: Overrides{"public.myjson": {Type: "example.com/x.Other"}}},
		// Override on the domain's base (jsonb).
		"on_base": {JSONTypes: map[string]string{"items.doc": "example.com/x.T"}, Overrides: Overrides{"pg_catalog.jsonb": {Type: "example.com/x.Other"}}},
		// Override on a plain jsonb column.
		"on_plain": {JSONTypes: map[string]string{"items.meta": "example.com/x.T"}, Overrides: Overrides{"jsonb": {Type: "example.com/x.Other"}}},
		// Override on the base at the end of a domain-over-domain chain.
		"on_chain_base": {JSONTypes: map[string]string{"items.doc2": "example.com/x.T"}, Overrides: Overrides{"pg_catalog.jsonb": {Type: "example.com/x.Other"}}},
		// Override on the inner domain of the chain.
		"on_chain_domain": {JSONTypes: map[string]string{"items.doc2": "example.com/x.T"}, Overrides: Overrides{"public.myjson": {Type: "example.com/x.Other"}}},
	}
	for what, cfg := range bad {
		if err := checkConfigNames(s, cfg); err == nil || !strings.Contains(err.Error(), "json_types") || !strings.Contains(err.Error(), "override") {
			t.Errorf("%s: got %v, want a json_types+override refusal", what, err)
		}
	}
	// An override on an unrelated type does not combine with the entry.
	cfg := Config{JSONTypes: map[string]string{"items.doc": "example.com/x.T"}, Overrides: Overrides{"public.other": {Type: "example.com/x.Other"}}}
	if err := checkConfigNames(s, cfg); err != nil {
		t.Errorf("unrelated override: unexpected error %v", err)
	}
}

// A qualified and a bare reading can name two different columns of the
// same relation: schema and table are both "a", so "a.a.x" is column "x"
// qualified (schema.table.column) and column "a.x" bare (table.column).
// Keying targets by relation alone collapsed those into one, so the
// ambiguity must be judged on (relation, column) pairs.
func TestCheckConfigNamesRefusesIntraRelationAmbiguity(t *testing.T) {
	s := &catalog.Schema{
		Tables: []catalog.Table{{
			Schema: "a", Name: "a", Kind: "r",
			Columns: []catalog.Column{
				{Name: "x", TypeOID: 3802},
				{Name: "a.x", TypeOID: 3802},
			},
		}},
		Types: []catalog.Type{{OID: 3802, Schema: "pg_catalog", Name: "jsonb", Kind: "b"}},
	}
	bad := map[string]Config{
		"json_types": {JSONTypes: map[string]string{"a.a.x": "example.com/x.T"}},
		"not_null":   {NotNull: []string{"a.a.x"}},
	}
	for what, cfg := range bad {
		if err := checkConfigNames(s, cfg); err == nil || !strings.Contains(err.Error(), "quoted name contains a dot") {
			t.Errorf("%s: got %v, want the intra-relation ambiguity refusal", what, err)
		}
	}
	// The qualified name of the dotted column alone is unambiguous.
	cfg := Config{JSONTypes: map[string]string{"a.a.a.x": "example.com/x.T"}}
	if err := checkConfigNames(s, cfg); err != nil {
		t.Errorf("qualified dotted column: unexpected error %v", err)
	}
}

func TestCheckConfigNamesBareIntraSchemaDottedColumnAmbiguity(t *testing.T) {
	s := &catalog.Schema{
		Tables: []catalog.Table{
			{Schema: "public", Name: "a.b", Columns: []catalog.Column{{Name: "c", TypeOID: 3802}}},
			{Schema: "public", Name: "a", Columns: []catalog.Column{{Name: "b.c", TypeOID: 3802}}},
		},
		Types: []catalog.Type{
			{OID: 3802, Schema: "pg_catalog", Name: "jsonb", Kind: "b"},
		},
	}
	for what, cfg := range map[string]Config{
		"json_types": {JSONTypes: map[string]string{"a.b.c": "example.com/x.T"}},
		"not_null":   {NotNull: []string{"a.b.c"}},
	} {
		if err := checkConfigNames(s, cfg); err == nil || !strings.Contains(err.Error(), "quoted name contains a dot") {
			t.Errorf("%s: got %v, want quoted dotted name ambiguity error", what, err)
		}
	}
}

func TestCheckNotNullSkipsExcludedAndNamesEnforces(t *testing.T) {
	s := &catalog.Schema{
		Tables: []catalog.Table{
			{Schema: "public", Name: "v", Kind: "v", Columns: []catalog.Column{{Name: "x", TypeOID: 23}}},
			{Schema: "public", Name: "t", Kind: "r", Columns: []catalog.Column{{Name: "x", TypeOID: 23}}},
		},
		Types: []catalog.Type{{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"}},
	}
	if err := checkNotNull(s, []string{"v.x"}, nil); err != nil {
		t.Errorf("checkNotNull on included view = %v, want nil", err)
	}
	if err := checkNotNull(s, []string{"v.x"}, []string{"v"}); err == nil {
		t.Error("checkNotNull on excluded view succeeded, want error")
	}
	if _, err := Names(s, Config{NotNull: []string{"t.x"}}); err == nil {
		t.Error("Names with table not_null succeeded, want error")
	}
}

func TestCycleAheadDepthFallbackWhenCycleIsPKLess(t *testing.T) {
	const hopCount = maxIDDepth + 2
	s := &catalog.Schema{
		Version: 180000,
		Types:   []catalog.Type{{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"}},
	}
	for i := 0; i < hopCount; i++ {
		next := "ca"
		if i+1 < hopCount {
			next = "h" + string(rune('a'+i/26)) + string(rune('a'+i%26))
			if i+1 < hopCount {
				next = "hop" + string([]byte{byte('0' + (i+1)/10), byte('0' + (i+1)%10)})
			}
		}
		name := "hop" + string([]byte{byte('0' + i/10), byte('0' + i%10)})
		s.Tables = append(s.Tables, catalog.Table{
			Schema: "public", Name: name, Kind: "r",
			Columns:     []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}},
			PrimaryKey:  []string{"id"},
			Constraints: []catalog.Constraint{{Name: "fk", Type: "f", Columns: []string{"id"}, RefSchema: "public", RefTable: next, RefColumns: []string{"id"}}},
		})
	}
	// PK-less 2-node cycle beyond depth limit: cycleAhead returns found=true, info=nil.
	s.Tables = append(s.Tables,
		catalog.Table{
			Schema: "public", Name: "ca", Kind: "r",
			Columns:     []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}},
			Constraints: []catalog.Constraint{{Name: "fk", Type: "f", Columns: []string{"id"}, RefSchema: "public", RefTable: "cb", RefColumns: []string{"id"}}},
		},
		catalog.Table{
			Schema: "public", Name: "cb", Kind: "r",
			Columns:     []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}},
			Constraints: []catalog.Constraint{{Name: "fk", Type: "f", Columns: []string{"id"}, RefSchema: "public", RefTable: "ca", RefColumns: []string{"id"}}},
		},
	)
	cfg := Config{Package: "db", Schemas: []string{"public"}, IDs: "string"}
	m := newMapper(s, cfg, func(string) {})
	nm := newNamer(cfg)
	info := m.idFor(nm, s.Tables[0], "id", 0)
	if nm.err != nil {
		t.Fatalf("unexpected namer err: %v", nm.err)
	}
	if info == nil {
		t.Fatal("expected primary ID fallback instead of nil for PK-less cycle beyond depth cap")
	}
}
