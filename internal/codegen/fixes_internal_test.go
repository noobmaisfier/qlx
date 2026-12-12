package codegen

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx/internal/catalog"
)

// splitImport: versioned paths, version segments, and []/map prefixes.
func TestSplitImportFixes(t *testing.T) {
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
		path, expr := splitImport(in)
		if path != want[0] || expr != want[1] {
			t.Errorf("splitImport(%q) = (%q, %q), want (%q, %q)", in, path, expr, want[0], want[1])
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

// Fingerprint version gate: version 1 (a pre-versioning lock, marked by
// ParseLock) is refused with a regenerate message — generating with the
// current SQL would emit an unverifiable Spec — a newer version is refused
// as too new, and versions 0 (hand-built schemas, as in existing tests) and
// the current version proceed with the current FingerprintSQL.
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
	_, err := Generate(mk(1), cfg)
	if err == nil || !strings.Contains(err.Error(), "v1") || !strings.Contains(err.Error(), "regenerate") {
		t.Errorf("version 1: Generate error = %v, want a v1/regenerate refusal", err)
	}
	if _, err := Generate(mk(3), cfg); err == nil || !strings.Contains(err.Error(), "v3") || !strings.Contains(err.Error(), "newer than this generator") {
		t.Errorf("version 3: Generate error = %v, want a newer-than-generator refusal", err)
	}
	for _, v := range []int{-1, -42} {
		if _, err := Generate(mk(v), cfg); err == nil || !strings.Contains(err.Error(), "v"+strconv.Itoa(v)) || !strings.Contains(err.Error(), "invalid") || !strings.Contains(err.Error(), "regenerate") {
			t.Errorf("version %d: Generate error = %v, want an invalid-version/regenerate refusal", v, err)
		}
	}
}

// Names applies the same fingerprint version gate as Generate: v1, negative
// and too-new schemas are refused, while hand-built v0 and the current
// version replay the naming decisions.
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
		{3, []string{"v3", "newer than this generator"}},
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

// resolveTypeRef with a resolver: versioned paths use the resolver's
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
			expr, imports, ok := m.resolveTypeRef(tc.in)
			if !ok || expr != tc.wantExpr || !slices.Equal(imports, tc.wantImports) {
				t.Errorf("resolveTypeRef(%q) = (%q, %v, %v), want (%q, %v, true)", tc.in, expr, imports, ok, tc.wantExpr, tc.wantImports)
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
		expr, imports, ok := m.resolveTypeRef(in)
		if !ok || expr != want.expr || !slices.Equal(imports, want.imports) {
			t.Errorf("resolveTypeRef(%q) = (%q, %v, %v), want (%q, %v, true)", in, expr, imports, ok, want.expr, want.imports)
		}
	}
	// A malformed ref does not parse: callers fall back to the raw string.
	for _, in := range []string{"map[", "[]", "example.com/bar.Pair[", ""} {
		if _, _, ok := m.resolveTypeRef(in); ok {
			t.Errorf("resolveTypeRef(%q) ok = true, want false", in)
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
