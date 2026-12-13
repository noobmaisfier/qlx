package packs_test

import (
	"testing"

	"github.com/noobmaisfier/qlx/internal/packs"
)

func TestLookupClonesTypes(t *testing.T) {
	p1, ok := packs.Lookup("pgvector")
	if !ok {
		t.Fatal("pgvector pack not found")
	}
	orig := p1.Types[0].Expr
	p1.Types[0].Expr = "mutated.Type"

	p2, ok := packs.Lookup("pgvector")
	if !ok {
		t.Fatal("pgvector pack not found")
	}
	if p2.Types[0].Expr != orig {
		t.Fatalf("Lookup aliased global state: got %q, want %q", p2.Types[0].Expr, orig)
	}
}
