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
