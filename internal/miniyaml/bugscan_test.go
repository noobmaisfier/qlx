package miniyaml

import (
	"reflect"
	"testing"
)

func TestBugscanFixes(t *testing.T) {
	// Quoted keys in mappings and "- key: value" list items (#17).
	got, err := Parse([]byte("\"my key\": 1\n'other:key': 2\nitems:\n  - \"k\": v\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"my key":    int64(1),
		"other:key": int64(2),
		"items":     []any{map[string]any{"k": "v"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}

	// Malformed quoted scalars must error, never return raw quoted text (#18).
	for _, bad := range []string{
		"a: \"unterminated\n",
		"a: 'unterminated\n",
		"a: \"\\e\"\n",
		"a: \"x\" extra\n",
		"a: 'x' extra\n",
		"\"bad\\e\": 1\n",
	} {
		if v, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%q: expected error, got %#v", bad, v)
		}
	}

	// Multi-space after '-' aligns mapping keys with the first key column (#19).
	got, err = Parse([]byte("items:\n  -   name: a\n      value: 1\n"))
	if err != nil {
		t.Fatalf("multi-space list mapping: %v", err)
	}
	wantList := map[string]any{"items": []any{map[string]any{"name": "a", "value": int64(1)}}}
	if !reflect.DeepEqual(got, wantList) {
		t.Fatalf("got %#v, want %#v", got, wantList)
	}

	// Uppercase booleans and NULL (#20).
	got, err = Parse([]byte("a: TRUE\nb: FALSE\nc: NULL\n"))
	if err != nil {
		t.Fatal(err)
	}
	wantBools := map[string]any{"a": true, "b": false, "c": nil}
	if !reflect.DeepEqual(got, wantBools) {
		t.Fatalf("got %#v, want %#v", got, wantBools)
	}

	// Double quote inside a plain scalar must not swallow trailing comments.
	got, err = Parse([]byte("note: 5\" pipe # comment\n"))
	if err != nil {
		t.Fatalf("plain scalar with quote: %v", err)
	}
	if m, ok := got.(map[string]any); !ok || m["note"] != `5" pipe` {
		t.Fatalf("got %#v, want note=%q", got, `5" pipe`)
	}
}
