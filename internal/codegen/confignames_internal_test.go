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
	s := &catalog.Schema{Tables: []catalog.Table{
		{Schema: "a.b", Name: "c", Columns: []catalog.Column{{Name: "x"}}},
		{Schema: "a", Name: "b.c", Columns: []catalog.Column{{Name: "x"}}},
	}}
	bad := map[string]Config{
		"exclude":    {Exclude: []string{"a.b.c"}},
		"json_types": {JSONTypes: map[string]string{"a.b.c.x": "example.com/x.T"}},
		"not_null":   {NotNull: []string{"a.b.c.x"}},
	}
	for what, cfg := range bad {
		if err := checkConfigNames(s, cfg); err == nil || !strings.Contains(err.Error(), "quoted name contains a dot") {
			t.Errorf("%s: got %v, want the ambiguity error", what, err)
		}
	}
	good := []Config{
		{Exclude: []string{"c"}},                  // bare: every schema, by design
		{JSONTypes: map[string]string{"c.x": ""}}, // bare table.column
		{Exclude: []string{"a.b.c.d"}},            // matches no relation
		{NotNull: []string{"c.x"}},                // bare table.column
	}
	for _, cfg := range good {
		if err := checkConfigNames(s, cfg); err != nil {
			t.Errorf("unexpected error for %+v: %v", cfg, err)
		}
	}
}
