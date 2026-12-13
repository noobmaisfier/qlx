package embedalloc_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/noobmaisfier/qlx/internal/embedalloc"
)

type allocInner struct {
	X int `json:"x"`
}

type allocNode struct {
	*allocInner `json:"inner"`
	Next        *allocNode `json:"next"`
	Name        string     `json:"name"`
}

func TestUnexportedEmbedPointersRecursiveNamedField(t *testing.T) {
	n := &allocNode{Next: &allocNode{Next: &allocNode{}}}
	embedalloc.UnexportedEmbedPointers(reflect.ValueOf(n), nil)
	if n.allocInner == nil || n.Next.allocInner == nil || n.Next.Next.allocInner == nil {
		t.Fatalf("expected all nodes to have embedded pointer allocated: %+v", n)
	}
	data := []byte(`{"name":"r","inner":{"x":1},"next":{"name":"c","inner":{"x":2}}}`)
	if err := json.Unmarshal(data, n); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	if n.X != 1 || n.Next.X != 2 {
		t.Fatalf("unexpected decoded values: root=%d next=%d", n.X, n.Next.X)
	}

	// Cycles terminate without stack overflow.
	cyc := &allocNode{}
	cyc.Next = cyc
	embedalloc.UnexportedEmbedPointers(reflect.ValueOf(cyc), nil)
	if cyc.allocInner == nil {
		t.Fatal("cyclic node embed not allocated")
	}
}
