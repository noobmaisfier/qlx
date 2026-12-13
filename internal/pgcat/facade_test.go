package pgcat

import (
	"os"
	"testing"
)

// facadeNames is pruned against the committed ledger: every name in the
// list must be a catalog function in pgcat.json, with no duplicates.
// (Names are checked against the ledger, not against generated wrappers:
// a name may exist in the catalog yet have no facade entry, e.g. when
// every overload is generic, but a name with no catalog entry at all is
// dead weight that facade() silently skips.)
func TestFacadeNamesExistInLedger(t *testing.T) {
	data, err := os.ReadFile("../../pgcat.json")
	if err != nil {
		if os.IsNotExist(err) {
			t.Skip("pgcat.json not present")
		}
		t.Fatal(err)
	}
	l, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	inLedger := map[string]bool{}
	for _, f := range l.Funcs {
		inLedger[f.Name] = true
	}
	seen := map[string]bool{}
	for _, name := range facadeNames {
		if seen[name] {
			t.Errorf("facadeNames lists %q twice", name)
			continue
		}
		seen[name] = true
		if !inLedger[name] {
			t.Errorf("facadeNames lists %q, which is not in pgcat.json: prune it", name)
		}
	}
}
