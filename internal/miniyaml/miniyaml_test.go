package miniyaml

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestParseConfigShapedDocument(t *testing.T) {
	src := `
# generated package
package: db        # trailing comment
out: internal/db
schemas: [public, billing]
targets:
  - 18
  - 19
migrations: "db/migrations"
overrides:
  numeric:
    type: github.com/shopspring/decimal.Decimal
    family: num
json_types:
  users.settings: example.com/app/model.Settings
extensions:
  - pgvector
  - name: postgis
    schema: public
strict: true
ratio: 1.5
empty:
`
	got, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"package": "db", "out": "internal/db",
		"schemas":    []any{"public", "billing"},
		"targets":    []any{int64(18), int64(19)},
		"migrations": "db/migrations",
		"overrides":  map[string]any{"numeric": map[string]any{"type": "github.com/shopspring/decimal.Decimal", "family": "num"}},
		"json_types": map[string]any{"users.settings": "example.com/app/model.Settings"},
		"extensions": []any{"pgvector", map[string]any{"name": "postgis", "schema": "public"}},
		"strict":     true, "ratio": 1.5, "empty": nil,
	}
	if !reflect.DeepEqual(got, want) {
		gj, _ := json.MarshalIndent(got, "", " ")
		wj, _ := json.MarshalIndent(want, "", " ")
		t.Fatalf("got\n%s\nwant\n%s", gj, wj)
	}
}

func TestQuotedHashAndColonStayInStrings(t *testing.T) {
	got, err := Parse([]byte("a: \"x # y: z\"\nb: 'it''s'\n"))
	if err != nil {
		t.Fatal(err)
	}
	m := got.(map[string]any)
	if m["a"] != "x # y: z" || m["b"] != "it's" {
		t.Fatalf("%v", m)
	}
}

func TestRejectsWhatItDoesNotUnderstand(t *testing.T) {
	for name, src := range map[string]string{
		"block scalar": "a: |\n  text\n",
		"anchor":       "a: &x 1\n",
		"flow map":     "a: {b: 1}\n",
		"tab indent":   "a:\n\tb: 1\n",
		"dup key":      "a: 1\na: 2\n",
		"bad indent":   "a: 1\n   b: 2\n",
		"two docs":     "a: 1\n---\nb: 2\n",
		"after end":    "a: 1\n...\nb: 2\n",
		"open list":    "a: [1, 2\n",
		"empty elem":   "a: [,]\n",
		"double comma": "a: [1,,2]\n",
	} {
		if _, err := Parse([]byte(src)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestNestedBlockSequence(t *testing.T) {
	// "- - a" is a sequence in a sequence, never the string "- a".
	got, err := Parse([]byte("- - a\n- b\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []any{[]any{"a"}, "b"}) {
		t.Fatalf("top-level: got %#v", got)
	}
	// Indented under a key, with a second nested item.
	got, err = Parse([]byte("a:\n  - - 1\n    - 2\n  - 3\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"a": []any{[]any{int64(1), int64(2)}, int64(3)}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
	// A mapping under the nested dash still parses.
	got, err = Parse([]byte("- - k: v\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []any{[]any{map[string]any{"k": "v"}}}) {
		t.Fatalf("nested mapping: got %#v", got)
	}
}

// Document markers count only at column 0, and a second "..." is an
// error (a second document), not a repeated end marker.
func TestDocumentMarkersOnlyAtColumnZero(t *testing.T) {
	got, err := Parse([]byte("---\na: 1\n...\n# trailing comment\n\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, map[string]any{"a": int64(1)}) {
		t.Fatalf("got %#v", got)
	}
	for name, src := range map[string]string{
		"second end marker":        "a: 1\n...\n...\n",
		"second end after comment": "a: 1\n...\n# c\n\n...\n",
		"indented end marker":      "a: 1\n  ...\n",
		"indented start marker":    "  ---\na: 1\n",
		"indented end under key":   "a:\n  ...\n",
		"indented start after key": "a: 1\n  ---\n",
	} {
		if _, err := Parse([]byte(src)); err == nil {
			t.Errorf("%s: want an error for %q", name, src)
		}
	}
}

// A nested list's dash column comes from the text, not from an assumed
// single space after the outer dash: "-  - 1" puts the nested dash three
// columns past the outer one, and the next nested item aligns under it.
func TestNestedListUsesTrueDashColumn(t *testing.T) {
	got, err := Parse([]byte("a:\n  -  - 1\n     - 2\n  - 3\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"a": []any{[]any{int64(1), int64(2)}, int64(3)}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
	got, err = Parse([]byte("-   - a\n    - b\n- c\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []any{[]any{"a", "b"}, "c"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestNestedAndDeepInlineLists(t *testing.T) {
	got, err := Parse([]byte("a: [[1, 2], [3, 4]]\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"a": []any{[]any{int64(1), int64(2)}, []any{int64(3), int64(4)}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
	deep := "a: " + strings.Repeat("[", 40000) + strings.Repeat("]", 40000) + "\n"
	if _, err := Parse([]byte(deep)); err == nil {
		t.Fatal("expected error for deeply nested inline list")
	}
}

func TestMiniYAMLRegressionFixes(t *testing.T) {
	// Escaped single quote before # must not start a comment.
	got, err := Parse([]byte("a: 'it''s # not a comment' # trailing\n"))
	if err != nil {
		t.Fatal(err)
	}
	if m := got.(map[string]any); m["a"] != "it's # not a comment" {
		t.Fatalf("got %q", m["a"])
	}

	// Bare '-' list item at mapping indent.
	got, err = Parse([]byte("items:\n-\n  a: 1\n- b\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"items": []any{map[string]any{"a": int64(1)}, "b"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("bare dash list: got %#v, want %#v", got, want)
	}

	// Trailing garbage after a quoted inline-list element must fail.
	if _, err := Parse([]byte("a: [\"x\" extra]\n")); err == nil {
		t.Fatal("expected error for trailing tokens after quoted inline-list item")
	}
}
