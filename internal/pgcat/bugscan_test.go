package pgcat_test

import (
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx/internal/pgcat"
)

func TestGenerateFunctionNamedPgCatalogInExtensionSchema(t *testing.T) {
	l := &pgcat.Ledger{
		Versions: []int{16},
		Funcs: []pgcat.Fn{{
			Name:       "pg_catalog",
			Args:       []string{"int4"},
			Ret:        "int4",
			Schema:     "extschema",
			Kind:       "f",
			Volatility: "i",
		}},
	}
	res, err := pgcat.Generate(l, "pgcat")
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for name, b := range res.Files {
		s := string(b)
		if strings.Contains(s, `"extschema"`) {
			found = true
			if !strings.Contains(s, `FuncCall[qt.Null[int32]]("extschema", "pg_catalog"`) {
				t.Fatalf("function name corrupted in %s:\n%s", name, s)
			}
		}
	}
	if !found {
		t.Fatal("generated wrapper not found")
	}
}
