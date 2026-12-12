package qpage

import (
	"reflect"
	"testing"
	"time"
)

// The cursor carries key values as JSON: a type whose JSON form loses part of
// its value must be refused when the sort is declared, not page from a value
// that is no longer the row's.
func TestKeyRoundTrips(t *testing.T) {
	type exported struct {
		A int64
		B string
	}
	type hidden struct {
		A int64
		b string
	}
	cases := []struct {
		name string
		typ  reflect.Type
		want bool
	}{
		{"int", reflect.TypeFor[int64](), true},
		{"time", reflect.TypeFor[time.Time](), true},
		{"bytes", reflect.TypeFor[[]byte](), true},
		{"slice", reflect.TypeFor[[]string](), true},
		{"map", reflect.TypeFor[map[string]int](), true},
		{"exported struct", reflect.TypeFor[exported](), true},
		{"hidden field", reflect.TypeFor[hidden](), false},
		{"interface", reflect.TypeFor[any](), false},
		{"func", reflect.TypeFor[func()](), false},
	}
	for _, c := range cases {
		if got := keyRoundTrips(c.typ); got != c.want {
			t.Errorf("%s (%s): got %v, want %v", c.name, c.typ, got, c.want)
		}
	}
}
