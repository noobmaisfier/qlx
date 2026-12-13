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

// An operator whose result type (or implementing function, or schema)
// changes between ledgers is reported as changed, not silently dropped
// because its signature is unchanged.
func TestDiffReportsOperatorChanges(t *testing.T) {
	base := pgcat.Op{Name: "+", Left: "int4", Right: "int4", Ret: "int4", Proc: "int4pl"}
	cases := []struct {
		name string
		cur  pgcat.Op
		want string
	}{
		{"result only", pgcat.Op{Name: "+", Left: "int4", Right: "int4", Ret: "int8", Proc: "int4pl"}, "result int4→int8"},
		{"proc", pgcat.Op{Name: "+", Left: "int4", Right: "int4", Ret: "int4", Proc: "int8pl"}, "proc int4pl→int8pl"},
		{"schema", pgcat.Op{Name: "+", Left: "int4", Right: "int4", Ret: "int4", Proc: "int4pl", Schema: "other"}, "schema"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := pgcat.Diff(&pgcat.Ledger{Versions: []int{18}, Ops: []pgcat.Op{base}},
				&pgcat.Ledger{Versions: []int{18}, Ops: []pgcat.Op{c.cur}})
			if got == pgcat.NoDifferences || !strings.Contains(got, "Operators changed (1)") || !strings.Contains(got, "`int4 + int4: "+c.want) {
				t.Fatalf("change of %s not reported:\n%s", c.name, got)
			}
			// A change of result alone must not be reported as added/removed.
			if strings.Contains(got, "Operators added") || strings.Contains(got, "Operators removed") {
				t.Fatalf("changed operator also listed as added/removed:\n%s", got)
			}
		})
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

func TestDiffInjectiveOpAndCastKeys(t *testing.T) {
	// Split boundaries ("a b"+"c" vs "a"+"b c") must not collide under shapeKey,
	// and removing two distinct operators reports both without duplicates.
	old := &pgcat.Ledger{
		Ops: []pgcat.Op{
			{Name: "+", Left: "a b", Right: "c", Ret: "int4", Proc: "p1"},
			{Name: "+ b", Left: "a", Right: "c", Ret: "int4", Proc: "p2"},
		},
		Casts: []pgcat.Cast{
			{From: "a b", To: "c", Context: "e"},
			{From: "a", To: "b c", Context: "e"},
		},
	}
	cur := &pgcat.Ledger{
		Ops:   []pgcat.Op{{Name: "+", Left: "a b", Right: "c", Ret: "int4", Proc: "p1"}},
		Casts: []pgcat.Cast{{From: "a b", To: "c", Context: "i"}},
	}
	got := pgcat.Diff(old, cur)
	if !strings.Contains(got, "Operators removed (1)") || strings.Contains(got, "Operators removed (2)") {
		t.Errorf("unexpected Operators removed section:\n%s", got)
	}
	if !strings.Contains(got, "Casts removed (1)") || !strings.Contains(got, "Cast context changed (1)") {
		t.Errorf("unexpected Casts diff sections:\n%s", got)
	}
}
