package qpage

import (
	"reflect"
	"testing"
	"time"
	"unsafe"
)

type mutualA struct {
	B *mutualB
	V int
}

type mutualB struct {
	A *mutualA
	V int
}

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
	// Recursive types with no marshaler of their own used to overflow
	// the stack here; the coinductive back-edge (seen set) reads them
	// as round-tripping, while a bad sibling field still refuses them.
	type node struct {
		Next  *node
		Value int64
	}
	type hiddenNode struct {
		Next  *hiddenNode
		value int64
	}
	type tree struct {
		Children []tree
		ByName   map[string]*tree
		Next     *tree
		Value    int
	}
	type funcNode struct {
		Next *funcNode
		Fn   func()
	}
	type nest []nest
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
		{"recursive node", reflect.TypeFor[node](), true},
		{"recursive node pointer", reflect.TypeFor[*node](), true},
		{"recursive hidden node", reflect.TypeFor[hiddenNode](), false},
		{"recursive tree", reflect.TypeFor[tree](), true},
		{"recursive func node", reflect.TypeFor[funcNode](), false},
		{"recursive slice", reflect.TypeFor[nest](), true},
		{"mutually recursive", reflect.TypeFor[mutualA](), true},
	}
	for _, c := range cases {
		if got := keyRoundTrips(c.typ); got != c.want {
			t.Errorf("%s (%s): got %v, want %v", c.name, c.typ, got, c.want)
		}
	}
}

func TestIsNullKeyValueNilableKinds(t *testing.T) {
	nul := []any{
		nil,
		map[string]int(nil),
		[]byte(nil),
		(*int)(nil),
		(chan int)(nil),
		(func())(nil),
		unsafe.Pointer(nil),
	}
	for _, v := range nul {
		if !isNullKeyValue(v) {
			t.Errorf("%T nil: got false, want true (NULL)", v)
		}
	}
	set := []any{
		map[string]int{},
		[]byte{},
		new(int),
		make(chan int),
		func() {},
	}
	for _, v := range set {
		if isNullKeyValue(v) {
			t.Errorf("%T non-nil: got true, want false", v)
		}
	}
}
