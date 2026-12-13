package catalog_test

import (
	"testing"

	"github.com/noobmaisfier/qlx/internal/catalog"
)

func TestSealDoesNotMutateCallerSlices(t *testing.T) {
	s := &catalog.Schema{
		Schemas: []string{"z", "a"},
		Tables: []catalog.Table{
			{Schema: "public", Name: "zeta", Columns: []catalog.Column{{Num: 2, Name: "b"}, {Num: 1, Name: "a"}}},
			{Schema: "public", Name: "alpha"},
		},
	}
	if _, _, err := catalog.Seal(s); err != nil {
		t.Fatal(err)
	}
	if s.Schemas[0] != "z" || s.Tables[0].Name != "zeta" || s.Tables[0].Columns[0].Name != "b" {
		t.Fatalf("Seal mutated caller slices: schemas=%v tables=%+v", s.Schemas, s.Tables)
	}
}
