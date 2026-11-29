package pgcat_test

import (
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx/internal/pgcat"
)

func TestDiff(t *testing.T) {
	a := &pgcat.Ledger{
		Funcs: []pgcat.Fn{
			{Name: "gone", Args: []string{"int4"}, Ret: "int4", Volatility: "i"},
			{Name: "same", Args: []string{"int4"}, Ret: "int4", Volatility: "i"},
			{Name: "morph", Args: []string{"int4"}, Ret: "int4", Volatility: "i"},
		},
		Casts: []pgcat.Cast{{From: "a", To: "b", Context: "e"}},
	}
	b := &pgcat.Ledger{
		Funcs: []pgcat.Fn{
			{Name: "same", Args: []string{"int4"}, Ret: "int4", Volatility: "i"},
			{Name: "morph", Args: []string{"int4"}, Ret: "int8", Volatility: "s"},
			{Name: "fresh", Args: []string{"text"}, Ret: "text", Volatility: "i"},
		},
		Casts: []pgcat.Cast{{From: "a", To: "b", Context: "i"}},
	}
	got := pgcat.Diff(a, b)
	for _, want := range []string{"Functions added (1)", "`fresh(text) → text`", "Functions removed (1)", "`gone(int4) → int4`", "Functions changed (1)", "morph(int4)", "Cast context changed", "a->b: e → i"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "same(") {
		t.Errorf("unchanged entry listed:\n%s", got)
	}
	if pgcat.Diff(a, a) != "No differences.\n" {
		t.Error("identical ledgers should report no differences")
	}
}

func TestLedgerAtFiltersCastsByVersion(t *testing.T) {
	merged := pgcat.Merge(
		&pgcat.Ledger{Versions: []int{17}, Casts: []pgcat.Cast{
			{From: "a", To: "b", Context: "e"},
			{From: "old", To: "b", Context: "e"},
		}},
		&pgcat.Ledger{Versions: []int{18}, Casts: []pgcat.Cast{
			{From: "a", To: "b", Context: "e"},
			{From: "new", To: "b", Context: "i"},
		}},
	)
	at17 := merged.At(17)
	single17 := &pgcat.Ledger{Versions: []int{17}, Casts: []pgcat.Cast{
		{From: "a", To: "b", Context: "e"},
		{From: "old", To: "b", Context: "e"},
	}}
	if diff := pgcat.Diff(at17, single17); diff != pgcat.NoDifferences {
		t.Fatalf("At(17) differs from single-server 17 ledger:\n%s", diff)
	}
	at18 := merged.At(18)
	single18 := &pgcat.Ledger{Versions: []int{18}, Casts: []pgcat.Cast{
		{From: "a", To: "b", Context: "e"},
		{From: "new", To: "b", Context: "i"},
	}}
	if diff := pgcat.Diff(at18, single18); diff != pgcat.NoDifferences {
		t.Fatalf("At(18) differs from single-server 18 ledger:\n%s", diff)
	}
}
