package catalog

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestTextArrayNamesVariablesInsteadOfBuildingLiterals(t *testing.T) {
	expr, vars, err := textArray([]string{"public", "App$1"})
	if err != nil {
		t.Fatal(err)
	}
	want := "ARRAY[:'schema_0',:'schema_1']::text[]"
	if expr != want {
		t.Errorf("expression = %q, want %q", expr, want)
	}
	wantVars := map[string]string{"schema_0": "public", "schema_1": "App$1"}
	if !reflect.DeepEqual(vars, wantVars) {
		t.Errorf("variables = %v, want %v", vars, wantVars)
	}
}

// Any name PostgreSQL accepts is accepted here: names travel to psql as
// -v variables and psql quotes them (:'name'), so dashes, spaces, quotes
// and unicode cannot break out. Only empty/NUL names are refused.
func TestTextArrayAcceptsNamesThatCouldBreakOut(t *testing.T) {
	for _, s := range []string{"my-schema", "my schema", "schéma-ü", "public'; DROP TABLE x; --", "a b", `a"b`, "a.b", "a\nb", " lead"} {
		expr, vars, err := textArray([]string{s})
		if err != nil {
			t.Errorf("textArray(%q): unexpected error %v", s, err)
			continue
		}
		if vars["schema_0"] != s || expr != "ARRAY[:'schema_0']::text[]" {
			t.Errorf("textArray(%q) = %q, %v; want the name carried as a psql variable", s, expr, vars)
		}
	}
	for _, s := range []string{"", "a\x00b"} {
		if expr, _, err := textArray([]string{s}); err == nil {
			t.Errorf("textArray(%q) = %q, want an error for empty/NUL names", s, expr)
		}
	}
}

// parseFingerprints reassembles rows whose tbl contains newlines, '|'
// or leading/trailing spaces, using the |<32hex> row terminator.
func TestParseFingerprintsWithHostileNames(t *testing.T) {
	h1 := strings.Repeat("a", 32)
	h2 := strings.Repeat("0123456789abcdef", 2)
	h3 := strings.Repeat("f", 32)
	out := "public.pipe|tbl|" + h1 + "\n" +
		"nl-test.a\nb|" + h2 + "\n" +
		"nl-test. spaced |" + h3 + "\n"
	got, err := parseFingerprints([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"public.pipe|tbl":  h1,
		"nl-test.a\nb":     h2,
		"nl-test. spaced ": h3,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseFingerprints = %q, want %q", got, want)
	}
}

// A duplicate reassembled key means a crafted tbl contained a fake
// terminator and the batch was mis-split: the parser must refuse (so Load
// falls back to per-table lookups for ALL tables) rather than silently keep
// whichever row came last.
func TestParseFingerprintsDuplicateKeyIsAnError(t *testing.T) {
	h1 := strings.Repeat("a", 32)
	h2 := strings.Repeat("b", 32)
	out := "public.t|" + h1 + "\n" + "public.t|" + h2 + "\n"
	got, err := parseFingerprints([]byte(out))
	if !errors.Is(err, errDuplicateFingerprintRow) {
		t.Errorf("parseFingerprints err = %v, want errDuplicateFingerprintRow (got %v)", err, got)
	}
	// A fake terminator inside one name splits it into a spurious row plus a
	// remainder row; when the spurious key collides with a real earlier row
	// the same duplicate fires.
	fake := strings.Repeat("c", 32)
	out = "public.a|" + h1 + "\n" + "public." + "x|" + fake + "\n" + "y|" + h2 + "\n"
	// "public.x" and "y" are distinct keys here: no duplicate, parses fine.
	if _, err := parseFingerprints([]byte(out)); err != nil {
		t.Errorf("distinct keys: unexpected error %v", err)
	}
}

// A pre-versioning lock (no fingerprint_version field, version 0) must still
// verify: Lock() omits the zero field, so the canonical body — and hash —
// recompute identically to the old lock. ParseLock marks it legacy (1) only
// after the hash validates. A live (current-version) lock round-trips as
// the current version.
func TestParseLockLegacyVersionZeroStillVerifies(t *testing.T) {
	old := &Schema{Version: 180000, Schemas: []string{"public"}}
	lock, err := old.Lock()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(lock), "fingerprint_version") {
		t.Fatalf("version-0 lock must omit fingerprint_version:\n%s", lock)
	}
	got, err := ParseLock(lock)
	if err != nil {
		t.Fatalf("old-format lock failed to parse: %v", err)
	}
	if got.FingerprintVersion != 1 {
		t.Errorf("legacy lock marked version %d, want 1", got.FingerprintVersion)
	}

	live := &Schema{Version: 180000, Schemas: []string{"public"}, FingerprintVersion: FingerprintVersionCurrent}
	lock2, sealed, err := Seal(live)
	if err != nil {
		t.Fatal(err)
	}
	if sealed.FingerprintVersion != FingerprintVersionCurrent {
		t.Errorf("sealed live schema version = %d, want %d", sealed.FingerprintVersion, FingerprintVersionCurrent)
	}
	if !strings.Contains(string(lock2), `"fingerprint_version": 4`) {
		t.Errorf("live lock must carry fingerprint_version 4:\n%s", lock2)
	}
	again, err := ParseLock(lock2)
	if err != nil {
		t.Fatal(err)
	}
	if again.FingerprintVersion != FingerprintVersionCurrent {
		t.Errorf("re-parsed live lock version = %d, want %d", again.FingerprintVersion, FingerprintVersionCurrent)
	}
}

// Seal on a hand-built version-0 schema must stamp the current version (on
// a copy, without mutating the caller's schema): sealing it as-is produced
// a lock ParseLock marks legacy v1, which codegen refuses, even though the
// original in-memory v0 schema generates fine.
func TestSealStampsCurrentVersionOnHandBuiltSchema(t *testing.T) {
	hand := &Schema{Version: 180000, Schemas: []string{"public"}}
	lock, sealed, err := Seal(hand)
	if err != nil {
		t.Fatal(err)
	}
	if hand.FingerprintVersion != 0 {
		t.Errorf("Seal mutated the caller's schema: version = %d, want 0", hand.FingerprintVersion)
	}
	if sealed.FingerprintVersion != FingerprintVersionCurrent {
		t.Errorf("sealed version = %d, want %d", sealed.FingerprintVersion, FingerprintVersionCurrent)
	}
	if !strings.Contains(string(lock), `"fingerprint_version": 4`) {
		t.Errorf("sealed lock must carry fingerprint_version 4:\n%s", lock)
	}
	back, err := ParseLock(lock)
	if err != nil {
		t.Fatal(err)
	}
	if back.FingerprintVersion != FingerprintVersionCurrent {
		t.Errorf("ParseLock round-trip version = %d, want %d", back.FingerprintVersion, FingerprintVersionCurrent)
	}
}

// The fingerprint encoding is length-prefixed (octet_length(v) || ':' ||
// v at every level), never chr(30)/chr(31)-separated, and it hashes the
// ON UPDATE action, exclusion operators/opclasses, NULLS NOT DISTINCT, the
// ON DELETE SET NULL column list, the PERIOD flag, column collations, the
// view base-column facts and (version 4) enum labels in enumsortorder,
// resolved through the whole type graph (base/element/range/composite).
// It keeps exactly one $1::text[] parameter (Load substitutes the schema
// array textually; pgxexec binds it) and the md5 32-hex output that
// parseFingerprints depends on.
func TestFingerprintSQLLengthPrefixedAndComplete(t *testing.T) {
	for _, want := range []string{
		"pg_catalog.octet_length",
		"pg_catalog.md5",
		"confupdtype",
		"confdeltype",
		"confdelsetcols",
		"conperiod",
		"conexclop::oid[]",
		"pg_operator",
		"indclass::oid[]",
		"pg_opclass",
		"pg_am",
		"indnullsnotdistinct",
		"contype IN ('p', 'u', 'f', 'x', 'c')",
		"pg_enum",
		"enumlabel",
		"enumsortorder",
		"typeref",
		"typtype",
		"typnotnull",
		"pg_range",
		"attcollation",
		"viewdeps",
		"jsonb_object_agg",
	} {
		if !strings.Contains(FingerprintSQL, want) {
			t.Errorf("FingerprintSQL missing %q", want)
		}
	}
	for _, banned := range []string{"chr(30)", "chr(31)", "pg_catalog.chr"} {
		if strings.Contains(FingerprintSQL, banned) {
			t.Errorf("FingerprintSQL still uses separator %q", banned)
		}
	}
	if n := strings.Count(FingerprintSQL, "$1::text[]"); n != 1 {
		t.Errorf("FingerprintSQL has %d $1::text[] placeholders, want exactly 1", n)
	}
}

// Text sort keys in the fingerprint are COLLATE "C": the server computing it
// may have any database collation, and the order of aggregated records must
// not depend on it.
func TestFingerprintSQLSortsTextInCCollation(t *testing.T) {
	for _, want := range []string{
		`co2.conname COLLATE "C", co2.oid`,
		`vd.ns COLLATE "C", vd.tbl COLLATE "C", vd.attnum`,
		`cr.conname COLLATE "C", cr.oid`,
	} {
		if !strings.Contains(FingerprintSQL, want) {
			t.Errorf("FingerprintSQL lacks the C-collated sort key %q", want)
		}
	}
}

func TestTextArrayHandlesNoSchemas(t *testing.T) {
	expr, vars, err := textArray(nil)
	if err != nil {
		t.Fatal(err)
	}
	if expr != "ARRAY[]::text[]" || vars != nil {
		t.Errorf("textArray(nil) = %q, %v; want ARRAY[]::text[] and no variables", expr, vars)
	}
}

// EnumDrift compares lock vs live labels by schema-qualified enum name
// (OIDs are per-database and must not be the identity).
func TestEnumDrift(t *testing.T) {
	mk := func(labels ...string) *Schema {
		return &Schema{
			Types: []Type{{OID: 42, Schema: "app", Name: "mood", Kind: "e"}},
			Enums: []Enum{{TypeOID: 42, Labels: labels}},
		}
	}
	if drift := EnumDrift(mk("sad", "ok"), mk("sad", "ok")); len(drift) != 0 {
		t.Errorf("identical labels drift = %v, want none", drift)
	}
	if drift := EnumDrift(mk("sad", "ok"), mk("sad", "ok", "meh")); len(drift) != 1 || !strings.Contains(drift[0], "app.mood") {
		t.Errorf("added label drift = %v, want one app.mood entry", drift)
	}
	if drift := EnumDrift(mk("sad", "ok"), mk("ok", "sad")); len(drift) != 1 {
		t.Errorf("reordered labels drift = %v, want one entry", drift)
	}
	live := &Schema{Types: []Type{{OID: 7, Schema: "app", Name: "mood", Kind: "e"}}, Enums: []Enum{{TypeOID: 7, Labels: []string{"sad", "ok"}}}}
	if drift := EnumDrift(mk("sad", "ok"), live); len(drift) != 0 {
		t.Errorf("same labels under a different OID drift = %v, want none", drift)
	}
	if drift := EnumDrift(mk("sad", "ok"), &Schema{}); len(drift) != 1 {
		t.Errorf("missing enum drift = %v, want one entry", drift)
	}
}
