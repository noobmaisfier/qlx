package codegen

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx/internal/catalog"
)

// heuristicSplitLeaf: versioned paths, version segments, and []/map prefixes.
func TestHeuristicSplitLeafFixes(t *testing.T) {
	for in, want := range map[string][2]string{
		"gopkg.in/yaml.v3.Node":                      {"gopkg.in/yaml.v3", "yaml.Node"},
		"github.com/google/uuid/v2.UUID":             {"github.com/google/uuid/v2", "uuid.UUID"},
		"[]example.com/app/model.Settings":           {"example.com/app/model", "[]model.Settings"},
		"*example.com/app/model.Settings":            {"example.com/app/model", "*model.Settings"},
		"[]*example.com/app/model.Settings":          {"example.com/app/model", "[]*model.Settings"},
		"**example.com/app/model.Settings":           {"example.com/app/model", "**model.Settings"},
		"map[string]*example.com/app/model.Settings": {"example.com/app/model", "map[string]*model.Settings"},
		"*string":   {"", "*string"},
		"[]*string": {"", "[]*string"},
		"map[string]example.com/app/model.Settings":   {"example.com/app/model", "map[string]model.Settings"},
		"github.com/foo/bar.Baz":                      {"github.com/foo/bar", "bar.Baz"},
		"github.com/google/uuid.UUID":                 {"github.com/google/uuid", "uuid.UUID"},
		"time.Time":                                   {"time", "time.Time"},
		"example.com/money.Amount":                    {"example.com/money", "money.Amount"},
		"map[string][]example.com/app/model.Settings": {"example.com/app/model", "map[string][]model.Settings"},
		"[]string":              {"", "[]string"},
		"map[string]string":     {"", "map[string]string"},
		"string":                {"", "string"},
		"example.com/app/model": {"", "example.com/app/model"},
		"gopkg.in/yaml.v3":      {"", "gopkg.in/yaml.v3"},
		"example.com/app/v2":    {"", "example.com/app/v2"},
	} {
		path, expr := heuristicSplitLeaf(in)
		if path != want[0] || expr != want[1] {
			t.Errorf("heuristicSplitLeaf(%q) = (%q, %q), want (%q, %q)", in, path, expr, want[0], want[1])
		}
	}
}

// A slice/map override keeps shelling the prefix onto the expression.
func TestOverrideKeepsSliceMapPrefixWithImport(t *testing.T) {
	m := &mapper{over: Overrides{
		"cfg":  {Type: "[]example.com/app/model.Settings"},
		"blob": {Type: "map[string]gopkg.in/yaml.v3.Node"},
		"ver":  {Type: "github.com/google/uuid/v2.UUID"},
	}}
	for name, want := range map[string]string{
		"cfg":  "[]model.Settings",
		"blob": "map[string]yaml.Node",
		"ver":  "uuid.UUID",
	} {
		g, ok := m.override(catalog.Type{Schema: "public", Name: name})
		if !ok || g.expr != want {
			t.Errorf("override %s = %q (ok=%v), want %q; imports %v", name, g.expr, ok, want, g.imports)
		}
	}
	if g, _ := m.override(catalog.Type{Schema: "public", Name: "blob"}); len(g.imports) != 1 || g.imports[0] != "gopkg.in/yaml.v3" {
		t.Errorf("blob imports = %v, want [gopkg.in/yaml.v3]", g.imports)
	}
	if g, _ := m.override(catalog.Type{Schema: "public", Name: "ver"}); len(g.imports) != 1 || g.imports[0] != "github.com/google/uuid/v2" {
		t.Errorf("ver imports = %v, want [github.com/google/uuid/v2]", g.imports)
	}
}

// Built-in types match pg_catalog (or an empty schema, for hand-built
// catalogs) plus base types (Kind "b") in any schema — citext lives in its
// extension's schema, not pg_catalog. A user composite (Kind "c") named
// int4 must not become int32.
func TestBuiltinOnlyForPgCatalog(t *testing.T) {
	s := &catalog.Schema{Types: []catalog.Type{
		{OID: 9001, Schema: "public", Name: "int4", Kind: "c"},
		{OID: 9002, Schema: "pg_catalog", Name: "int4", Kind: "b"},
		{OID: 9003, Schema: "", Name: "int4", Kind: "b"},
		{OID: 9004, Schema: "public", Name: "citext", Kind: "b"},
	}}
	var warns []string
	m := &mapper{s: s, warn: func(w string) { warns = append(warns, w) }, over: Overrides{}}
	if g := m.resolve(9001); g.expr != "string" {
		t.Errorf("public.int4 composite resolved to %q, want string (unmapped)", g.expr)
	}
	if len(warns) == 0 || !strings.Contains(warns[0], "public.int4") {
		t.Errorf("public.int4 should warn, got %v", warns)
	}
	if g := m.resolve(9002); g.expr != "int32" {
		t.Errorf("pg_catalog.int4 resolved to %q, want int32", g.expr)
	}
	warns = nil
	if g := m.resolve(9003); g.expr != "int32" {
		t.Errorf("empty-schema int4 resolved to %q, want int32 (legacy catalogs)", g.expr)
	}
	if g := m.resolve(9004); g.expr != "string" || g.fam != famText {
		t.Errorf("public.citext (base) resolved to %q/%v, want string/famText", g.expr, g.fam)
	}
	if len(warns) != 0 {
		t.Errorf("public.citext base type should not warn, got %v", warns)
	}
	// An override for public.int4 still wins over the refusal.
	m.over = Overrides{"public.int4": {Type: "example.com/app/model.MyInt"}}
	if g := m.resolve(9001); g.expr != "model.MyInt" {
		t.Errorf("overridden public.int4 = %q, want model.MyInt", g.expr)
	}
}

func fkSchema(constraints []catalog.Constraint, extraCol catalog.Column) *catalog.Schema {
	cols := []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}}
	if extraCol.Name != "" {
		cols = append(cols, extraCol)
	}
	return &catalog.Schema{
		Version: 180000,
		Types: []catalog.Type{
			{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"},
		},
		Tables: []catalog.Table{
			{
				Schema: "public", Name: "parents", Kind: "r",
				Columns:    []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}},
				PrimaryKey: []string{"id"},
			},
			{
				Schema:      "public",
				Name:        "children",
				Kind:        "r",
				Columns:     cols,
				PrimaryKey:  []string{"id"},
				Constraints: constraints,
			},
		},
	}
}

// fk__x and fk_x fold to the same method name: generation must refuse with
// an error naming the constraint, table and colliding method — a suffixed
// rename would silently change meaning when the collision appears/disappears.
func TestFKMethodNameCollisionBetweenConstraints(t *testing.T) {
	s := fkSchema([]catalog.Constraint{
		{Name: "fk_parent", Type: "f", Columns: []string{"parent_id"}, RefSchema: "public", RefTable: "parents", RefColumns: []string{"id"}},
		{Name: "fk__parent", Type: "f", Columns: []string{"parent_id"}, RefSchema: "public", RefTable: "parents", RefColumns: []string{"id"}},
	}, catalog.Column{Name: "parent_id", TypeOID: 23})
	_, err := Generate(s, Config{Package: "db", Schemas: []string{"public"}})
	if err == nil {
		t.Fatal("Generate should refuse the FK method-name collision")
	}
	for _, want := range []string{"children", "fk__parent", "FKFkParent"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

// A column whose field is FKX (column f_k_x) collides with the FK method
// for constraint "x": generation must refuse, not rename either side.
func TestFKMethodNameCollisionWithField(t *testing.T) {
	s := fkSchema([]catalog.Constraint{
		{Name: "x", Type: "f", Columns: []string{"f_k_x"}, RefSchema: "public", RefTable: "parents", RefColumns: []string{"id"}},
	}, catalog.Column{Name: "f_k_x", TypeOID: 23})
	_, err := Generate(s, Config{Package: "db", Schemas: []string{"public"}})
	if err == nil {
		t.Fatal("Generate should refuse the FK method/field collision")
	}
	for _, want := range []string{"children", "FKX"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

// Fingerprint version gate: older lock formats (v1, a pre-versioning lock
// marked by ParseLock; v2, which predates enum labels; v3, which predates
// the full type graph; v4, which predates composite attributes, INCLUDE
// columns and the conperiod alignment) are refused with a regenerate
// message — generating with the current SQL would emit an unverifiable
// Spec — a newer version is refused as too new, and versions 0 (hand-built
// schemas, as in existing tests) and the current version proceed with the
// current FingerprintSQL.
func TestGenerateFingerprintVersioning(t *testing.T) {
	mk := func(v int) *catalog.Schema {
		s := fkSchema(nil, catalog.Column{})
		s.FingerprintVersion = v
		return s
	}
	cfg := Config{Package: "db", Schemas: []string{"public"}}
	for _, v := range []int{0, catalog.FingerprintVersionCurrent} {
		res, err := Generate(mk(v), cfg)
		if err != nil {
			t.Fatalf("version %d: %v", v, err)
		}
		reg := string(res.Files["register.go"])
		if !strings.Contains(reg, strconv.Quote(catalog.FingerprintSQL)) {
			t.Errorf("version %d: register.go does not embed the current fingerprint SQL", v)
		}
	}
	for _, v := range []int{1, 2, 3, 4} {
		_, err := Generate(mk(v), cfg)
		if err == nil || !strings.Contains(err.Error(), "fingerprint format v"+strconv.Itoa(v)) || !strings.Contains(err.Error(), "regenerate") {
			t.Errorf("version %d: Generate error = %v, want a v%d/regenerate refusal", v, err, v)
		}
	}
	newer := catalog.FingerprintVersionCurrent + 1
	if _, err := Generate(mk(newer), cfg); err == nil || !strings.Contains(err.Error(), "v"+strconv.Itoa(newer)) || !strings.Contains(err.Error(), "newer than this generator") {
		t.Errorf("version %d: Generate error = %v, want a newer-than-generator refusal", newer, err)
	}
	for _, v := range []int{-1, -42} {
		if _, err := Generate(mk(v), cfg); err == nil || !strings.Contains(err.Error(), "v"+strconv.Itoa(v)) || !strings.Contains(err.Error(), "invalid") || !strings.Contains(err.Error(), "regenerate") {
			t.Errorf("version %d: Generate error = %v, want an invalid-version/regenerate refusal", v, err)
		}
	}
}

// Names applies the same fingerprint version gate as Generate: older
// formats (v1–v4), negative and too-new schemas are refused, while
// hand-built v0 and the current version replay the naming decisions.
func TestNamesFingerprintVersioning(t *testing.T) {
	mk := func(v int) *catalog.Schema {
		s := fkSchema(nil, catalog.Column{})
		s.FingerprintVersion = v
		return s
	}
	cfg := Config{Package: "db", Schemas: []string{"public"}}
	for _, v := range []int{0, catalog.FingerprintVersionCurrent} {
		got, err := Names(mk(v), cfg)
		if err != nil {
			t.Fatalf("version %d: Names error = %v, want success", v, err)
		}
		if len(got) == 0 {
			t.Errorf("version %d: Names returned no tables", v)
		}
	}
	for _, tc := range []struct {
		v    int
		want []string
	}{
		{1, []string{"fingerprint format v1", "regenerate"}},
		{2, []string{"fingerprint format v2", "regenerate"}},
		{3, []string{"fingerprint format v3", "regenerate"}},
		{4, []string{"fingerprint format v4", "regenerate"}},
		{catalog.FingerprintVersionCurrent + 1, []string{"v" + strconv.Itoa(catalog.FingerprintVersionCurrent+1), "newer than this generator"}},
		{-1, []string{"v-1", "invalid", "regenerate"}},
	} {
		got, err := Names(mk(tc.v), cfg)
		if err == nil || got != nil {
			t.Errorf("version %d: Names = %v, %v; want nil, error", tc.v, got, err)
			continue
		}
		for _, want := range tc.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("version %d: Names error %q does not contain %q", tc.v, err, want)
			}
		}
	}
}

// Seal on a hand-built v0 schema stamps the current version, so the sealed
// copy generates (whereas a legacy lock produced by Lock()+ParseLock is
// refused). The caller's schema is not mutated.
func TestGenerateSealedHandBuiltV0Schema(t *testing.T) {
	s := fkSchema(nil, catalog.Column{})
	lock, sealed, err := catalog.Seal(s)
	if err != nil {
		t.Fatal(err)
	}
	if s.FingerprintVersion != 0 {
		t.Errorf("Seal mutated the caller's schema: version = %d, want 0", s.FingerprintVersion)
	}
	if sealed.FingerprintVersion != catalog.FingerprintVersionCurrent {
		t.Fatalf("sealed version = %d, want %d", sealed.FingerprintVersion, catalog.FingerprintVersionCurrent)
	}
	back, err := catalog.ParseLock(lock)
	if err != nil {
		t.Fatal(err)
	}
	if back.FingerprintVersion != catalog.FingerprintVersionCurrent {
		t.Fatalf("ParseLock round-trip version = %d, want %d", back.FingerprintVersion, catalog.FingerprintVersionCurrent)
	}
	res, err := Generate(sealed, Config{Package: "db", Schemas: []string{"public"}})
	if err != nil {
		t.Fatalf("Generate on sealed v0 schema: %v", err)
	}
	if reg := string(res.Files["register.go"]); !strings.Contains(reg, strconv.Quote(catalog.FingerprintSQL)) {
		t.Errorf("register.go does not embed the current fingerprint SQL")
	}
}

// A pre-versioning lock round-trip through ParseLock (no field in the file,
// marked 1 in memory) parses — its hash still validates — but Generate
// refuses it, forcing a live regeneration to the current format.
func TestGenerateFromLegacyLock(t *testing.T) {
	s := fkSchema(nil, catalog.Column{})
	lock, err := s.Lock()
	if err != nil {
		t.Fatal(err)
	}
	back, err := catalog.ParseLock(lock)
	if err != nil {
		t.Fatal(err)
	}
	if back.FingerprintVersion != 1 {
		t.Fatalf("ParseLock marked version %d, want 1", back.FingerprintVersion)
	}
	if _, err := Generate(back, Config{Package: "db", Schemas: []string{"public"}}); err == nil || !strings.Contains(err.Error(), "v1") {
		t.Errorf("Generate on legacy-marked lock error = %v, want a v1 refusal", err)
	}
}

// Every GOOS/GOARCH/_test filename suffix Go honours must be rewritten.
func TestSanitizeFilePlatformSuffixes(t *testing.T) {
	for in, want := range map[string]string{
		"users_freebsd":            "users_freebsd_t",
		"users_js_wasm":            "users_js_wasm_t",
		"users_windows_arm":        "users_windows_arm_t",
		"users_linux_386":          "users_linux_386_t",
		"users_linux":              "users_linux_t",   // pre-existing behaviour
		"users_windows":            "users_windows_t", // pre-existing behaviour
		"users_darwin":             "users_darwin_t",  // pre-existing behaviour
		"users_amd64":              "users_amd64_t",   // pre-existing behaviour
		"users_arm64":              "users_arm64_t",   // pre-existing behaviour
		"users_test":               "users_test_t",    // pre-existing behaviour
		"users_linux_amd64":        "users_linux_amd64_t",
		"users_freebsd_arm64":      "users_freebsd_arm64_t",
		"users_plan9_riscv64":      "users_plan9_riscv64_t",
		"users_wasip1_wasm":        "users_wasip1_wasm_t",
		"users_linux_test":         "users_linux_test_t",
		"users_windows_amd64_test": "users_windows_amd64_test_t",
		"users_amd64_test":         "users_amd64_test_t",
		"users":                    "users",
		"linux":                    "linux",
		"my_linux_table":           "my_linux_table",
		"users_linux_":             "users_linux_",
	} {
		if got := sanitizeFile(in); got != want {
			t.Errorf("sanitizeFile(%q) = %q, want %q", in, got, want)
		}
	}
}

// Names returns namer.err exactly when Generate refuses.
func TestNamesReturnsNilOnCrossSchemaConflict(t *testing.T) {
	s := &catalog.Schema{
		Version: 180000,
		Types:   []catalog.Type{{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"}},
		Tables: []catalog.Table{
			{Schema: "a", Name: "b_users", Kind: "r", Columns: []catalog.Column{{Name: "id", TypeOID: 23}}},
			{Schema: "b", Name: "users", Kind: "r", Columns: []catalog.Column{{Name: "id", TypeOID: 23}}},
		},
	}
	cfg := Config{Package: "db", Schemas: []string{"a", "b"}}
	if _, err := Generate(s, cfg); err == nil {
		t.Fatal("Generate should refuse the cross-schema symbol conflict")
	}
	got, err := Names(s, cfg)
	if err == nil || got != nil {
		t.Errorf("Names on conflict = %v, %v; want nil, error", got, err)
	}
	// Without the conflict, Names succeeds.
	s.Tables = s.Tables[:1]
	cfg.Schemas = []string{"a"}
	if got, err := Names(s, cfg); err != nil || len(got) != 1 {
		t.Errorf("Names without conflict = %v, %v; want 1 table", got, err)
	}
}

// fakePkg is one entry of a fake ResolvePackage.
type fakePkg struct {
	name  string
	types map[string]bool
}

func fakeResolver(entries map[string]fakePkg) func(string) (string, map[string]bool, bool) {
	return func(importPath string) (string, map[string]bool, bool) {
		e, ok := entries[importPath]
		if !ok {
			return "", nil, false
		}
		return e.name, e.types, true
	}
}

func setOf(names ...string) map[string]bool {
	out := map[string]bool{}
	for _, n := range names {
		out[n] = true
	}
	return out
}

// resolveTypeRefQ with a resolver: versioned paths use the resolver's
// actual package name, a type literally named v2 resolves in its real
// package (the longer "example.com/pkg.v2" import does not exist), a
// package literally named v2 keeps its name, and every leaf of a map or
// generic type gets its qualifier and import.
func TestResolveTypeRefWithResolver(t *testing.T) {
	cases := []struct {
		name        string
		in          string
		entries     map[string]fakePkg
		wantExpr    string
		wantImports []string
	}{
		{
			name: "uuid version segment",
			in:   "github.com/google/uuid/v2.UUID",
			entries: map[string]fakePkg{
				"github.com/google/uuid/v2": {name: "uuid", types: setOf("UUID")},
			},
			wantExpr:    "uuid.UUID",
			wantImports: []string{"github.com/google/uuid/v2"},
		},
		{
			name: "yaml version suffix",
			in:   "gopkg.in/yaml.v3.Node",
			entries: map[string]fakePkg{
				"gopkg.in/yaml.v3": {name: "yaml", types: setOf("Node")},
			},
			wantExpr:    "yaml.Node",
			wantImports: []string{"gopkg.in/yaml.v3"},
		},
		{
			// The type is literally named v2, in package pkg:
			// "example.com/pkg.v2" (absent here, so not ok) is not
			// the import; the expression is pkg.v2.
			name: "type named v2",
			in:   "example.com/pkg.v2",
			entries: map[string]fakePkg{
				"example.com/pkg": {name: "pkg", types: setOf("v2")},
			},
			wantExpr:    "pkg.v2",
			wantImports: []string{"example.com/pkg"},
		},
		{
			// The package is literally named v2: the heuristic
			// would strip ".v2" and emit pkg.Widget; the
			// resolver's actual name wins.
			name: "package named v2",
			in:   "example.com/pkg.v2.Widget",
			entries: map[string]fakePkg{
				"example.com/pkg":    {name: "pkg", types: setOf("Widget")},
				"example.com/pkg.v2": {name: "v2", types: setOf("Widget")},
			},
			wantExpr:    "v2.Widget",
			wantImports: []string{"example.com/pkg.v2"},
		},
		{
			name: "qualified map key",
			in:   "map[example.com/app/model.Key]example.com/other.T",
			entries: map[string]fakePkg{
				"example.com/app/model": {name: "model", types: setOf("Key")},
				"example.com/other":     {name: "other", types: setOf("T")},
			},
			wantExpr:    "map[model.Key]other.T",
			wantImports: []string{"example.com/app/model", "example.com/other"},
		},
		{
			name: "generic qualified argument",
			in:   "example.com/bar.Pair[example.com/app/model.Item]",
			entries: map[string]fakePkg{
				"example.com/bar":       {name: "bar", types: setOf("Pair")},
				"example.com/app/model": {name: "model", types: setOf("Item")},
			},
			wantExpr:    "bar.Pair[model.Item]",
			wantImports: []string{"example.com/bar", "example.com/app/model"},
		},
		{
			name: "pointer and slice prefixes",
			in:   "[]*example.com/app/model.Settings",
			entries: map[string]fakePkg{
				"example.com/app/model": {name: "model", types: setOf("Settings")},
			},
			wantExpr:    "[]*model.Settings",
			wantImports: []string{"example.com/app/model"},
		},
		{
			name: "map with pointer value",
			in:   "map[string]*example.com/app/model.Settings",
			entries: map[string]fakePkg{
				"example.com/app/model": {name: "model", types: setOf("Settings")},
			},
			wantExpr:    "map[string]*model.Settings",
			wantImports: []string{"example.com/app/model"},
		},
		{
			name: "nested generic map argument",
			in:   "example.com/bar.Pair[map[example.com/app/model.Key]example.com/other.T]",
			entries: map[string]fakePkg{
				"example.com/bar":       {name: "bar", types: setOf("Pair")},
				"example.com/app/model": {name: "model", types: setOf("Key")},
				"example.com/other":     {name: "other", types: setOf("T")},
			},
			wantExpr:    "bar.Pair[map[model.Key]other.T]",
			wantImports: []string{"example.com/bar", "example.com/app/model", "example.com/other"},
		},
		{
			// The resolver knows the package but not the type:
			// the candidate is invalid and the leaf falls back
			// to the heuristic (chosen behaviour).
			name: "resolver ok but type missing falls back",
			in:   "example.com/app/model.Settings",
			entries: map[string]fakePkg{
				"example.com/app/model": {name: "model", types: setOf("Other")},
			},
			wantExpr:    "model.Settings",
			wantImports: []string{"example.com/app/model"},
		},
		{
			// The resolver does not know the package at all:
			// heuristic fallback, same as with no resolver.
			name:        "unresolved leaf falls back to heuristic",
			in:          "example.com/app/model.Settings",
			entries:     map[string]fakePkg{},
			wantExpr:    "model.Settings",
			wantImports: []string{"example.com/app/model"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &mapper{resolvePkg: fakeResolver(tc.entries)}
			expr, imports, _, ok := m.resolveTypeRefQ(tc.in)
			if !ok || expr != tc.wantExpr || !slices.Equal(imports, tc.wantImports) {
				t.Errorf("resolveTypeRefQ(%q) = (%q, %v, %v), want (%q, %v, true)", tc.in, expr, imports, ok, tc.wantExpr, tc.wantImports)
			}
		})
	}
}

// Without a resolver, multi-leaf refs still resolve every leaf
// heuristically: qualified map keys and generic arguments get their
// heuristic imports instead of none.
func TestResolveTypeRefHeuristicMultiLeaf(t *testing.T) {
	m := &mapper{}
	for in, want := range map[string]struct {
		expr    string
		imports []string
	}{
		"map[example.com/app/model.Key]example.com/other.T": {
			expr:    "map[model.Key]other.T",
			imports: []string{"example.com/app/model", "example.com/other"},
		},
		"example.com/bar.Pair[example.com/app/model.Item]": {
			expr:    "bar.Pair[model.Item]",
			imports: []string{"example.com/bar", "example.com/app/model"},
		},
		"[]*example.com/app/model.Settings": {"[]*model.Settings", []string{"example.com/app/model"}},
		"[16]byte":                          {"[16]byte", nil},
		"string":                            {"string", nil},
	} {
		expr, imports, _, ok := m.resolveTypeRefQ(in)
		if !ok || expr != want.expr || !slices.Equal(imports, want.imports) {
			t.Errorf("resolveTypeRefQ(%q) = (%q, %v, %v), want (%q, %v, true)", in, expr, imports, ok, want.expr, want.imports)
		}
	}
	// A malformed ref does not parse: callers fall back to the raw string.
	for _, in := range []string{"map[", "[]", "example.com/bar.Pair[", ""} {
		if _, _, _, ok := m.resolveTypeRefQ(in); ok {
			t.Errorf("resolveTypeRefQ(%q) ok = true, want false", in)
		}
	}
}

// The json_types branch uses the same resolution end to end: a
// multi-leaf json_types ref renders with every qualifier and imports
// every leaf's package in the generated file.
func TestGenerateJSONTypesWithResolverMultiLeaf(t *testing.T) {
	s := &catalog.Schema{
		Version: 180000,
		Types: []catalog.Type{
			{OID: 3807, Schema: "pg_catalog", Name: "jsonb", Kind: "b"},
		},
		Tables: []catalog.Table{
			{
				Schema: "public", Name: "items", Kind: "r",
				Columns: []catalog.Column{{Name: "meta", TypeOID: 3807, NotNull: true}},
			},
		},
	}
	cfg := Config{
		Package:   "db",
		Schemas:   []string{"public"},
		JSONTypes: map[string]string{"items.meta": "map[example.com/app/model.Key]example.com/other.T"},
		ResolvePackage: fakeResolver(map[string]fakePkg{
			"example.com/app/model": {name: "model", types: setOf("Key")},
			"example.com/other":     {name: "other", types: setOf("T")},
		}),
	}
	res, err := Generate(s, cfg)
	if err != nil {
		t.Fatal(err)
	}
	src := string(res.Files["items.go"])
	for _, want := range []string{`"example.com/app/model"`, `"example.com/other"`, "qt.JSONB[map[model.Key]other.T]"} {
		if !strings.Contains(src, want) {
			t.Errorf("items.go does not contain %s:\n%s", want, src)
		}
	}
}

// The override branch uses the same resolution: a qualified map key in
// an override keeps its qualifier and contributes its import.
func TestOverrideWithResolverQualifiedMapKey(t *testing.T) {
	m := &mapper{
		over: Overrides{
			"cfg": {Type: "map[example.com/app/model.Key]example.com/other.T"},
		},
		resolvePkg: fakeResolver(map[string]fakePkg{
			"example.com/app/model": {name: "model", types: setOf("Key")},
			"example.com/other":     {name: "other", types: setOf("T")},
		}),
	}
	g, ok := m.override(catalog.Type{Schema: "public", Name: "cfg"})
	if !ok || g.expr != "map[model.Key]other.T" {
		t.Errorf("override = %q (ok=%v), want map[model.Key]other.T", g.expr, ok)
	}
	if !slices.Equal(g.imports, []string{"example.com/app/model", "example.com/other"}) {
		t.Errorf("override imports = %v, want [example.com/app/model example.com/other]", g.imports)
	}
}

// Two relations whose qualified names are the same string ("a.b"."c" and
// "a"."b.c") must not share an ID space: the text form of one table's id
// would then be accepted as the other's.
func TestIDSpacesAreDistinctForDottedNames(t *testing.T) {
	s := &catalog.Schema{
		Version: 180000,
		Types:   []catalog.Type{{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"}},
		Tables: []catalog.Table{
			{Schema: "a.b", Name: "c", Kind: "r", Columns: []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}}, PrimaryKey: []string{"id"}},
			{Schema: "a", Name: "b.c", Kind: "r", Columns: []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}}, PrimaryKey: []string{"id"}},
		},
	}
	cfg := Config{Package: "db", Schemas: []string{"a.b", "a"}, IDs: "string"}
	m := newMapper(s, cfg, func(string) {})
	nm := newNamer(cfg)
	i1 := m.idFor(nm, s.Tables[0], "id", 0)
	i2 := m.idFor(nm, s.Tables[1], "id", 0)
	if i1 == nil || i2 == nil {
		t.Fatalf("idFor returned nil: %v %v", i1, i2)
	}
	if i1.space == i2.space {
		t.Errorf("two relations share the ID space %q", i1.space)
	}
	if i1.marker == i2.marker || i1.alias == i2.alias {
		t.Errorf("two relations share ID names: %q/%q and %q/%q", i1.marker, i1.alias, i2.marker, i2.alias)
	}
}

// exprQualifiers extracts the package qualifiers a type expression uses:
// the head of each selector chain, never a field name in its middle.
func TestExprQualifiers(t *testing.T) {
	for expr, want := range map[string][]string{
		"string":              nil,
		"[16]byte":            nil,
		"foo.Bar":             {"foo"},
		"qt.Null[foo.Bar]":    {"qt", "foo"},
		"map[foo.Key]bar.T":   {"foo", "bar"},
		"[]*foo.Bar":          {"foo"},
		"foo.Bar.Baz":         {"foo"},
		"qt.Range[time.Time]": {"qt", "time"},
	} {
		got := map[string]bool{}
		exprQualifiers(expr, got)
		var list []string
		for q := range got {
			list = append(list, q)
		}
		slices.Sort(list)
		slices.Sort(want)
		if !slices.Equal(list, want) {
			t.Errorf("exprQualifiers(%q) = %v, want %v", expr, list, want)
		}
	}
}

// A SQL parameter named like a package qualifier used in the wrapper must
// not shadow that package, however the qualifier was derived: from a
// versioned path's resolver name (example.com/foo/v2 is foo, not v2), from
// a ".vN" suffix (gopkg.in/yaml.v3 is yaml), in the return type or in a
// parameter type.
func TestFuncParamDoesNotShadowPackageQualifier(t *testing.T) {
	baseTypes := []catalog.Type{
		{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"},
		{OID: 25, Schema: "pg_catalog", Name: "text", Kind: "b"},
		{OID: 9001, Schema: "public", Name: "widget", Kind: "b"},
		{OID: 9002, Schema: "public", Name: "doc", Kind: "b"},
	}
	resolver := fakeResolver(map[string]fakePkg{
		"example.com/foo/v2": {name: "foo", types: setOf("Bar")},
	})

	// Return type qualified foo, parameter named foo.
	s := &catalog.Schema{Version: 180000, Types: baseTypes, Funcs: []catalog.Func{
		{Schema: "public", Name: "get_widget", Kind: "f", ArgTypes: []uint32{25}, ArgNames: []string{"foo"}, ReturnType: 9001, Strict: true, Volatility: "v"},
		{Schema: "public", Name: "take_widget", Kind: "f", ArgTypes: []uint32{9001}, ArgNames: []string{"foo"}, ReturnType: 25, Strict: true, Volatility: "v"},
		{Schema: "public", Name: "get_doc", Kind: "f", ArgTypes: []uint32{23}, ArgNames: []string{"yaml"}, ReturnType: 9002, Strict: true, Volatility: "v"},
		{Schema: "public", Name: "collect", Kind: "f", ArgTypes: []uint32{25, 25}, ArgModes: []string{"i", "v"}, ArgNames: []string{"head", "append"}, ReturnType: 25, Strict: true, Volatility: "v", VariadicType: 25},
	}}
	cfg := Config{
		Package: "db", Schemas: []string{"public"}, ResolvePackage: resolver,
		Overrides: Overrides{
			"public.widget": {Type: "example.com/foo/v2.Bar"},
			"public.doc":    {Type: "gopkg.in/yaml.v3.Node"},
		},
	}
	res, err := Generate(s, cfg)
	if err != nil {
		t.Fatal(err)
	}
	src := string(res.Files["functions.go"])
	for _, want := range []string{
		"foo_ qlx.Operand[string]",
		"qlx.Expr[qt.Null[foo.Bar]]",
		"foo_ qlx.Operand[foo.Bar]",
		"yaml_ qlx.Operand[int32]",
		"qlx.Expr[qt.Null[yaml.Node]]",
		"append_ ...qlx.Operand[string]",
		"args = append(args, qlx.Arg(v))",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("functions.go lacks %q:\n%s", want, src)
		}
	}
	for _, bad := range []string{"(foo qlx.Operand", "(yaml qlx.Operand"} {
		if strings.Contains(src, bad) {
			t.Errorf("functions.go has a parameter shadowing its package (%q):\n%s", bad, src)
		}
	}
}

// Two import paths whose packages share a name cannot both be imported
// unaliased into one generated file: Generate refuses with both paths and
// the file named. Versioned paths whose real qualifiers differ (foo/v2 vs
// bar/v2) are not a collision, and neither are paths a resolver names
// differently from their last segment.
func TestGenerateRefusesImportPackageCollision(t *testing.T) {
	mk := func(over Overrides, resolve func(string) (string, map[string]bool, bool)) *catalog.Schema {
		_ = resolve
		return &catalog.Schema{
			Version: 180000,
			Types: []catalog.Type{
				{OID: 9001, Schema: "public", Name: "first", Kind: "b"},
				{OID: 9002, Schema: "public", Name: "second", Kind: "b"},
			},
			Tables: []catalog.Table{{
				Schema: "public", Name: "items", Kind: "r",
				Columns: []catalog.Column{
					{Name: "a", TypeOID: 9001, NotNull: true},
					{Name: "b", TypeOID: 9002, NotNull: true},
				},
			}},
		}
	}
	collision := func(over Overrides, resolve func(string) (string, map[string]bool, bool), wantPaths ...string) {
		t.Helper()
		cfg := Config{Package: "db", Schemas: []string{"public"}, Overrides: over, ResolvePackage: resolve}
		_, err := Generate(mk(over, resolve), cfg)
		if err == nil {
			t.Fatalf("Generate should refuse the import collision for %v", wantPaths)
		}
		for _, want := range append([]string{"items.go"}, wantPaths...) {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not name %q", err, want)
			}
		}
	}
	// Same package name from two paths (heuristic last segment).
	collision(Overrides{
		"public.first":  {Type: "example.com/a/model.First"},
		"public.second": {Type: "example.com/b/model.Second"},
	}, nil, "example.com/a/model", "example.com/b/model", `"model"`)
	// Same real package name from a resolver, paths notwithstanding.
	collision(Overrides{
		"public.first":  {Type: "example.com/a/one.First"},
		"public.second": {Type: "example.com/b/two.Second"},
	}, fakeResolver(map[string]fakePkg{
		"example.com/a/one": {name: "shared", types: setOf("First")},
		"example.com/b/two": {name: "shared", types: setOf("Second")},
	}), "example.com/a/one", "example.com/b/two", `"shared"`)

	// Distinct qualifiers behind version segments: no collision.
	cfg := Config{Package: "db", Schemas: []string{"public"}, Overrides: Overrides{
		"public.first":  {Type: "example.com/a/foo/v2.First"},
		"public.second": {Type: "example.com/b/bar/v2.Second"},
	}}
	res, err := Generate(mk(cfg.Overrides, nil), cfg)
	if err != nil {
		t.Fatalf("distinct versioned packages should generate: %v", err)
	}
	items := string(res.Files["items.go"])
	for _, want := range []string{`"example.com/a/foo/v2"`, `"example.com/b/bar/v2"`, "foo.First", "bar.Second"} {
		if !strings.Contains(items, want) {
			t.Errorf("items.go lacks %q:\n%s", want, items)
		}
	}
}

// Functions returning a void/record/trigger pseudo-type or a composite
// (non-SETOF) are skipped and reported, never wrapped as
// Expr[qt.Null[string]]; a procedure returning void still generates.
func TestFuncNonScalarReturnIsSkipped(t *testing.T) {
	s := &catalog.Schema{
		Version: 180000,
		Types: []catalog.Type{
			{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"},
			{OID: 25, Schema: "pg_catalog", Name: "text", Kind: "b"},
			{OID: 2278, Schema: "pg_catalog", Name: "void", Kind: "p"},
			{OID: 2249, Schema: "pg_catalog", Name: "record", Kind: "p"},
			{OID: 2279, Schema: "pg_catalog", Name: "trigger", Kind: "p"},
			{OID: 9001, Schema: "public", Name: "pair", Kind: "c"},
		},
		Funcs: []catalog.Func{
			{Schema: "public", Name: "ok_fn", Kind: "f", ArgTypes: []uint32{25}, ArgNames: []string{"x"}, ReturnType: 23, Strict: true, Volatility: "v"},
			{Schema: "public", Name: "void_fn", Kind: "f", ArgTypes: []uint32{23}, ArgNames: []string{"x"}, ReturnType: 2278, Volatility: "v"},
			{Schema: "public", Name: "record_fn", Kind: "f", ArgTypes: []uint32{23}, ArgNames: []string{"x"}, ReturnType: 2249, Volatility: "v"},
			{Schema: "public", Name: "trigger_fn", Kind: "f", ArgTypes: []uint32{23}, ArgNames: []string{"x"}, ReturnType: 2279, Volatility: "v"},
			{Schema: "public", Name: "pair_fn", Kind: "f", ArgTypes: []uint32{23}, ArgNames: []string{"x"}, ReturnType: 9001, Volatility: "v"},
			{Schema: "public", Name: "proc_ok", Kind: "p", ArgTypes: []uint32{23}, ArgNames: []string{"x"}, ReturnType: 2278, Volatility: "v"},
		},
	}
	res, err := Generate(s, Config{Package: "db", Schemas: []string{"public"}})
	if err != nil {
		t.Fatal(err)
	}
	src := string(res.Files["functions.go"])
	for _, want := range []string{"func OkFn(", "func ProcOk("} {
		if !strings.Contains(src, want) {
			t.Errorf("functions.go lacks %q:\n%s", want, src)
		}
	}
	for _, bad := range []string{"func VoidFn(", "func RecordFn(", "func TriggerFn(", "func PairFn(", "qt.Null[string]"} {
		if strings.Contains(src, bad) {
			t.Errorf("functions.go wrongly wraps a non-scalar return (%q):\n%s", bad, src)
		}
	}
	joined := strings.Join(res.Skipped, "\n")
	for _, want := range []string{
		"public.void_fn", "non-scalar type pg_catalog.void",
		"public.record_fn", "pg_catalog.record",
		"public.trigger_fn", "pg_catalog.trigger",
		"public.pair_fn", "public.pair",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("Skipped lacks %q:\n%v", want, res.Skipped)
		}
	}
	if strings.Contains(joined, "proc_ok") {
		t.Errorf("procedure proc_ok must not be skipped:\n%v", res.Skipped)
	}
}

// Raw database names interpolated into // comments are sanitized: a
// newline in a schema, table, column, constraint, enum or function name
// must not break the generated file (which used to fail in render with a
// cryptic parse error naming no file).
func TestGenerateSanitizesNewlinesInComments(t *testing.T) {
	s := &catalog.Schema{
		Version: 180000,
		Types: []catalog.Type{
			{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"},
			{OID: 25, Schema: "pg_catalog", Name: "text", Kind: "b"},
			{OID: 1001, Schema: "sch\nema", Name: "mo\nod", Kind: "e"},
		},
		Enums: []catalog.Enum{{TypeOID: 1001, Labels: []string{"ok"}}},
		Tables: []catalog.Table{
			{
				Schema: "sch\nema", Name: "parents", Kind: "r",
				Columns:    []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}},
				PrimaryKey: []string{"id"},
			},
			{
				Schema: "sch\nema", Name: "ta\nble", Kind: "r",
				Columns: []catalog.Column{
					{Name: "id", TypeOID: 23, NotNull: true},
					{Name: "col\nname", TypeOID: 25}, // nullable, so its setter comment is emitted too
					{Name: "parent_id", TypeOID: 23},
					{Name: "mood", TypeOID: 1001},
				},
				PrimaryKey: []string{"id"},
				Constraints: []catalog.Constraint{
					{Name: "fk\nx", Type: "f", Columns: []string{"parent_id"}, RefSchema: "sch\nema", RefTable: "parents", RefColumns: []string{"id"}},
				},
			},
		},
		Funcs: []catalog.Func{
			{Schema: "sch\nema", Name: "fu\nnc", Kind: "f", ArgTypes: []uint32{23}, ArgNames: []string{"ar\ng"}, ReturnType: 25, Strict: true, Volatility: "v"},
		},
	}
	res, err := Generate(s, Config{Package: "db", Schemas: []string{"sch\nema"}})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	for name, src := range res.Files {
		if strings.Contains(string(src), "sch\nema") || strings.Contains(string(src), "ta\nble") {
			t.Errorf("%s still interpolates a raw newline name into a comment:\n%s", name, src)
		}
	}
	enums := string(res.Files["enums.go"])
	if !strings.Contains(enums, "sch ema.mo od") {
		t.Errorf("enums.go lacks the sanitized enum name:\n%s", enums)
	}
	var tableSrc string
	for name, src := range res.Files {
		if strings.Contains(string(src), "sch ema.ta ble") {
			tableSrc = string(src)
			_ = name
		}
	}
	if tableSrc == "" {
		t.Fatalf("no file contains the sanitized table name; files: %v", keysOf(res.Files))
	}
	for _, want := range []string{"sch ema.ta ble", "sets col name", "foreign key fk x to sch ema.parents"} {
		if !strings.Contains(tableSrc, want) {
			t.Errorf("table file lacks %q:\n%s", want, tableSrc)
		}
	}
	funcs := string(res.Files["functions.go"])
	if !strings.Contains(funcs, "sch ema.fu nc") {
		t.Errorf("functions.go lacks the sanitized function name:\n%s", funcs)
	}
}

func keysOf(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// A column called only becomes OnlyCol, so TableRef.Only() stays
// reachable on the generated table type.
func TestOnlyColumnIsRenamed(t *testing.T) {
	s := &catalog.Schema{
		Version: 180000,
		Types: []catalog.Type{
			{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"},
			{OID: 25, Schema: "pg_catalog", Name: "text", Kind: "b"},
		},
		Tables: []catalog.Table{{
			Schema: "public", Name: "items", Kind: "r",
			Columns: []catalog.Column{
				{Name: "id", TypeOID: 23, NotNull: true},
				{Name: "only", TypeOID: 25, NotNull: true},
			},
			PrimaryKey: []string{"id"},
		}},
	}
	cfg := Config{Package: "db", Schemas: []string{"public"}}
	res, err := Generate(s, cfg)
	if err != nil {
		t.Fatal(err)
	}
	src := string(res.Files["items.go"])
	for _, want := range []string{"OnlyCol qlx.TextCol[string]", "OnlyCol string", "qlx.TableRef\n"} {
		if !strings.Contains(src, want) {
			t.Errorf("items.go lacks %q:\n%s", want, src)
		}
	}
	if strings.Contains(src, "\tOnly qlx.") {
		t.Errorf("items.go has a field Only shadowing TableRef.Only:\n%s", src)
	}
	names, err := Names(s, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || len(names[0].Columns) != 2 || names[0].Columns[1].Field != "OnlyCol" {
		t.Errorf("Names = %+v, want the only column named OnlyCol", names)
	}
}

// Names replays FK method planning: it refuses exactly the collisions
// Generate refuses (FK method vs FK method, FK method vs column field).
func TestNamesRefusesFKMethodCollisions(t *testing.T) {
	cfg := Config{Package: "db", Schemas: []string{"public"}}
	colliding := []*catalog.Schema{
		fkSchema([]catalog.Constraint{
			{Name: "fk_parent", Type: "f", Columns: []string{"parent_id"}, RefSchema: "public", RefTable: "parents", RefColumns: []string{"id"}},
			{Name: "fk__parent", Type: "f", Columns: []string{"parent_id"}, RefSchema: "public", RefTable: "parents", RefColumns: []string{"id"}},
		}, catalog.Column{Name: "parent_id", TypeOID: 23}),
		fkSchema([]catalog.Constraint{
			{Name: "x", Type: "f", Columns: []string{"f_k_x"}, RefSchema: "public", RefTable: "parents", RefColumns: []string{"id"}},
		}, catalog.Column{Name: "f_k_x", TypeOID: 23}),
	}
	for i, s := range colliding {
		if _, err := Generate(s, cfg); err == nil {
			t.Errorf("case %d: Generate should refuse", i)
		}
		got, err := Names(s, cfg)
		if err == nil || got != nil {
			t.Errorf("case %d: Names = %v, %v; want nil, error", i, got, err)
			continue
		}
		if !strings.Contains(err.Error(), "children") || !strings.Contains(err.Error(), "FK") {
			t.Errorf("case %d: Names error %q should name the table and method", i, err)
		}
	}
	// A single well-formed FK stays fine on both paths.
	ok := fkSchema([]catalog.Constraint{
		{Name: "fk_parent", Type: "f", Columns: []string{"parent_id"}, RefSchema: "public", RefTable: "parents", RefColumns: []string{"id"}},
	}, catalog.Column{Name: "parent_id", TypeOID: 23})
	if _, err := Generate(ok, cfg); err != nil {
		t.Errorf("Generate on a plain FK: %v", err)
	}
	if _, err := Names(ok, cfg); err != nil {
		t.Errorf("Names on a plain FK: %v", err)
	}
}

// scalarType follows domain bases and array elements: a function returning
// a domain over a composite, or a set of an array of composites, has no
// scalar wrapper and is skipped, while a domain over int and a set of
// int[] still wrap.
func TestFuncDomainAndArrayOfCompositeReturnIsSkipped(t *testing.T) {
	s := &catalog.Schema{
		Version: 180000,
		Types: []catalog.Type{
			{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"},
			{OID: 9001, Schema: "public", Name: "pair", Kind: "c"},
			{OID: 9002, Schema: "public", Name: "pairdom", Kind: "d", Base: 9001},
			{OID: 9003, Schema: "public", Name: "_pair", Kind: "b", Category: "A", Elem: 9001},
			{OID: 9004, Schema: "public", Name: "intdom", Kind: "d", Base: 23},
			{OID: 9005, Schema: "pg_catalog", Name: "_int4", Kind: "b", Category: "A", Elem: 23},
			{OID: 9006, Schema: "public", Name: "_pairdom", Kind: "b", Category: "A", Elem: 9002},
		},
		Funcs: []catalog.Func{
			{Schema: "public", Name: "dom_fn", Kind: "f", ArgTypes: []uint32{23}, ArgNames: []string{"x"}, ReturnType: 9002, Volatility: "v"},
			{Schema: "public", Name: "arr_fn", Kind: "f", ArgTypes: []uint32{23}, ArgNames: []string{"x"}, ReturnType: 9003, ReturnsSet: true, Volatility: "v"},
			{Schema: "public", Name: "domarr_fn", Kind: "f", ArgTypes: []uint32{23}, ArgNames: []string{"x"}, ReturnType: 9006, ReturnsSet: true, Volatility: "v"},
			{Schema: "public", Name: "ok_dom", Kind: "f", ArgTypes: []uint32{23}, ArgNames: []string{"x"}, ReturnType: 9004, Volatility: "v"},
			{Schema: "public", Name: "ok_arrset", Kind: "f", ArgTypes: []uint32{23}, ArgNames: []string{"x"}, ReturnType: 9005, ReturnsSet: true, Volatility: "v"},
		},
	}
	res, err := Generate(s, Config{Package: "db", Schemas: []string{"public"}})
	if err != nil {
		t.Fatal(err)
	}
	src := string(res.Files["functions.go"])
	for _, want := range []string{"func OkDom(", "func OkArrset("} {
		if !strings.Contains(src, want) {
			t.Errorf("functions.go lacks %q:\n%s", want, src)
		}
	}
	for _, bad := range []string{"func DomFn(", "func ArrFn(", "func DomarrFn("} {
		if strings.Contains(src, bad) {
			t.Errorf("functions.go wrongly wraps %q:\n%s", bad, src)
		}
	}
	joined := strings.Join(res.Skipped, "\n")
	for _, want := range []string{"public.dom_fn", "non-scalar type", "public.pairdom", "public.arr_fn", "returns a set of a composite", "public.domarr_fn"} {
		if !strings.Contains(joined, want) {
			t.Errorf("Skipped lacks %q:\n%v", want, res.Skipped)
		}
	}
	for _, notSkipped := range []string{"ok_dom", "ok_arrset"} {
		if strings.Contains(joined, notSkipped) {
			t.Errorf("%s must not be skipped:\n%v", notSkipped, res.Skipped)
		}
	}
}
