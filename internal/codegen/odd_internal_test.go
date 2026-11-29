package codegen

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx/internal/catalog"
)

func TestOddNamesUnit(t *testing.T) {
	for in, want := range map[string]string{"_": "X", "日本語": "X日本語", "1st": "X1st", "user_id": "UserID", "ñ": "Ñ", "{}": "X"} {
		if got := camel(in); got != want {
			t.Errorf("camel(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"plain": "`db:\"plain\"`", "a`b": "\"db:\\\"a`b\\\"\""} {
		if got := dbTag(in); got != want {
			t.Errorf("dbTag(%q) = %s, want %s", in, got, want)
		}
	}
	taken := map[string][]byte{"a_b.go": nil, "enums.go": nil}
	for in, want := range map[string]string{"a_b": "a_b_2", "_": "t_", "": "t", "_x": "t_x", "enums": "enums_2", "fresh": "fresh"} {
		if got := uniqueFile(in, taken); got != want {
			t.Errorf("uniqueFile(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSingularRowNames(t *testing.T) {
	for in, want := range map[string]string{
		"Users": "User", "Orders": "Order", "Categories": "Category", "Addresses": "Address", "Boxes": "Box",
		"Statuses": "Status", "OrderStatuses": "OrderStatus", "Buses": "Bus", "Viruses": "Virus",
		"Aliases": "Alias", "Analyses": "Analysis", "People": "Person", "Children": "Child",
		"Indices": "Index", "Quizzes": "Quiz", "Heroes": "Hero",
		"News": "News", "Series": "Series", "Data": "Data", "Metadata": "Metadata", "UserData": "UserData",
		"Abuses": "Abuse", "Causes": "Cause", "Houses": "House", "Responses": "Response", "Databases": "Database",
		"Status": "Status", "Bus": "Bus", "UserIDs": "UserID", "Shoes": "Shoe",
		"Movies": "Movie", "Cookies": "Cookie", "UserCaches": "UserCache", "Matches": "Match", "Batches": "Batch",
		"Menus": "Menu", "Emojis": "Emoji", "Shelves": "Shelf", "Ties": "Tie",
		"Alias": "Alias", "Canvas": "Canvas", "Atlas": "Atlas", "Bias": "Bias", "Chaos": "Chaos", "Axis": "Axis",
		"OrderAlias": "OrderAlias",
	} {
		if got := singular(in); got != want {
			t.Errorf("singular(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCodegenRegressionFixes(t *testing.T) {
	s := &catalog.Schema{
		Version: 180000,
		Types: []catalog.Type{
			{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"},
			{OID: 3802, Schema: "pg_catalog", Name: "jsonb", Kind: "b"},
			{OID: 1002, Schema: "public", Name: "status_type", Kind: "e"},
			{OID: 1001, Schema: "public", Name: "status", Kind: "e"},
		},
		Enums: []catalog.Enum{
			{TypeOID: 1002, Labels: []string{"bad"}},
			{TypeOID: 1001, Labels: []string{"ok"}},
		},
		Tables: []catalog.Table{
			{
				Schema: "public", Name: "items", Kind: "r",
				Columns: []catalog.Column{
					{Name: "id", TypeOID: 23, NotNull: true},
					{Name: "meta", TypeOID: 3802, NotNull: true},
					{Name: "parent_id", TypeOID: 23},
				},
				Constraints: []catalog.Constraint{
					{Name: "t", Type: "u", Columns: []string{"id"}},
					{Name: "t_", Type: "u", Columns: []string{"meta"}},
					{Name: "fk_parent", Type: "f", Columns: []string{"parent_id"}, RefSchema: "public", RefTable: "items", RefColumns: []string{"id"}},
					{Name: "fk__parent", Type: "f", Columns: []string{"parent_id"}, RefSchema: "public", RefTable: "items", RefColumns: []string{"id"}},
				},
			},
			{
				Schema: "public", Name: "status_values", Kind: "r",
				Columns: []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}},
			},
		},
	}
	cfg := Config{
		Package:   "db",
		Schemas:   []string{"public"},
		JSONTypes: map[string]string{"items.meta": "example.com/model.Meta"},
	}
	res, err := Generate(s, cfg)
	if err != nil {
		t.Fatal(err)
	}

	itemsSrc := string(res.Files["items.go"])
	if strings.Contains(itemsSrc, `"encoding/json"`) {
		t.Fatalf("items.go imported unused encoding/json:\n%s", itemsSrc)
	}
	// Duplicate FK method names must not emit duplicate declarations; duplicate constraint var names must disambiguate.
	fset := token.NewFileSet()
	for name, src := range res.Files {
		af, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatalf("%s parse error: %v\n%s", name, err, src)
		}
		if name == "items.go" {
			var fkCount int
			for _, d := range af.Decls {
				if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == "FKFkParent" {
					fkCount++
				}
			}
			if fkCount != 1 {
				t.Fatalf("expected 1 FKFkParent method, got %d:\n%s", fkCount, itemsSrc)
			}
		}
	}

	// Names must agree with Generate when enum names collide with StatusType/StatusValues.
	names := Names(s, cfg)
	enumsSrc := string(res.Files["enums.go"])
	svSrc := string(res.Files["status_values.go"])
	for _, tn := range names {
		if tn.SQL == "status_values" {
			if !strings.Contains(svSrc, "var "+tn.Symbol+" =") {
				t.Fatalf("Names symbol %q missing from status_values.go:\n%s", tn.Symbol, svSrc)
			}
		}
	}
	if !strings.Contains(enumsSrc, "type StatusE string") {
		t.Fatalf("expected collision fallback enum name StatusE when status_type is also present:\n%s", enumsSrc)
	}
	if familyOf("num") != famNum {
		t.Fatal("familyOf(num) != famNum")
	}
}
