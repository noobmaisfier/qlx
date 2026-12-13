package codegen

import (
	"fmt"
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx/internal/catalog"
	"github.com/noobmaisfier/qlx/internal/fpkey"
)

// A foreign-key chain longer than the old depth guard must resolve every
// column to one ID space, not split the chain and hand the tail a second one.
func TestIDForDeepForeignKeyChain(t *testing.T) {
	const n = 10
	s := &catalog.Schema{
		Version: 180000,
		Types:   []catalog.Type{{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"}},
	}
	for i := 0; i < n; i++ {
		tbl := catalog.Table{
			Schema: "public", Name: fmt.Sprintf("t%d", i), Kind: "r",
			Columns:    []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}},
			PrimaryKey: []string{"id"},
		}
		if i+1 < n {
			tbl.Constraints = []catalog.Constraint{{
				Name: fmt.Sprintf("fk_t%d", i), Type: "f",
				Columns: []string{"id"}, RefSchema: "public", RefTable: fmt.Sprintf("t%d", i+1), RefColumns: []string{"id"},
			}}
		}
		s.Tables = append(s.Tables, tbl)
	}
	cfg := Config{Package: "db", Schemas: []string{"public"}, IDs: "string"}
	m := newMapper(s, cfg, func(string) {})
	nm := newNamer(cfg)
	var want *idInfo
	for _, tbl := range s.Tables {
		info := m.idFor(nm, tbl, "id", 0)
		if info == nil {
			t.Fatalf("%s.id has no ID type", tbl.Name)
		}
		if want == nil {
			want = info
			continue
		}
		if info.space != want.space || info.marker != want.marker {
			t.Errorf("%s.id is in ID space %q/%s, want %q/%s: the chain split", tbl.Name, info.space, info.marker, want.space, want.marker)
		}
	}
	if nm.err != nil {
		t.Fatalf("namer error: %v", nm.err)
	}
	if len(m.idInfos) != 1 {
		t.Errorf("the chain created %d ID spaces, want 1: %v", len(m.idInfos), m.idInfos)
	}
	if _, err := Generate(s, cfg); err != nil {
		t.Fatalf("Generate: %v", err)
	}
}

// A foreign-key cycle is cut deterministically: both tables resolve to the
// same space whichever one is visited first, instead of each creating the
// other's.
func TestIDForForeignKeyCycle(t *testing.T) {
	s := &catalog.Schema{
		Version: 180000,
		Types:   []catalog.Type{{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"}},
		Tables: []catalog.Table{
			{Schema: "public", Name: "a", Kind: "r", Columns: []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}}, PrimaryKey: []string{"id"},
				Constraints: []catalog.Constraint{{Name: "a_b", Type: "f", Columns: []string{"id"}, RefSchema: "public", RefTable: "b", RefColumns: []string{"id"}}}},
			{Schema: "public", Name: "b", Kind: "r", Columns: []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}}, PrimaryKey: []string{"id"},
				Constraints: []catalog.Constraint{{Name: "b_a", Type: "f", Columns: []string{"id"}, RefSchema: "public", RefTable: "a", RefColumns: []string{"id"}}}},
		},
	}
	cfg := Config{Package: "db", Schemas: []string{"public"}, IDs: "string"}
	m := newMapper(s, cfg, func(string) {})
	nm := newNamer(cfg)
	a := m.idFor(nm, s.Tables[0], "id", 0)
	b := m.idFor(nm, s.Tables[1], "id", 0)
	if a == nil || b == nil {
		t.Fatalf("idFor returned nil in a cycle: %v %v", a, b)
	}
	if a.space != b.space {
		t.Errorf("a cycle split into two ID spaces: %q and %q", a.space, b.space)
	}
	if len(m.idInfos) != 1 {
		t.Errorf("the cycle created %d ID spaces, want 1", len(m.idInfos))
	}
}

// Past the hard cap the generator reports an error; it never quietly starts
// a new ID space.
func TestIDForDepthLimitIsAnError(t *testing.T) {
	// Longer than the generator's cap; the exact value is an implementation
	// detail, the refusal is not.
	const deep = 66
	s := &catalog.Schema{
		Version: 180000,
		Types:   []catalog.Type{{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"}},
	}
	for i := 0; i <= deep; i++ {
		tbl := catalog.Table{
			Schema: "public", Name: fmt.Sprintf("t%d", i), Kind: "r",
			Columns:    []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}},
			PrimaryKey: []string{"id"},
		}
		if i < deep {
			tbl.Constraints = []catalog.Constraint{{
				Name: "fk", Type: "f", Columns: []string{"id"},
				RefSchema: "public", RefTable: fmt.Sprintf("t%d", i+1), RefColumns: []string{"id"},
			}}
		}
		s.Tables = append(s.Tables, tbl)
	}
	_, err := Generate(s, Config{Package: "db", Schemas: []string{"public"}, IDs: "string"})
	if err == nil || !strings.Contains(err.Error(), "deeper than") {
		t.Fatalf("Generate error = %v, want an explicit depth refusal", err)
	}
}

// json_types must name a scalar json/jsonb column that is actually generated:
// a typo, a non-JSON column, an array of documents and an excluded table are
// refused instead of silently doing nothing.
func TestJSONTypesEntryMustNameJSONColumn(t *testing.T) {
	s := &catalog.Schema{
		Version: 180000,
		Types: []catalog.Type{
			{OID: 25, Schema: "pg_catalog", Name: "text", Kind: "b"},
			{OID: 114, Schema: "pg_catalog", Name: "json", Kind: "b"},
			{OID: 3802, Schema: "pg_catalog", Name: "jsonb", Kind: "b"},
			{OID: 3807, Schema: "pg_catalog", Name: "_jsonb", Kind: "b", Category: "A", Elem: 3802},
			{OID: 9001, Schema: "public", Name: "jsonb", Kind: "e"},
		},
		Tables: []catalog.Table{{
			Schema: "public", Name: "items", Kind: "r",
			Columns: []catalog.Column{
				{Name: "meta", TypeOID: 3802},
				{Name: "doc", TypeOID: 114},
				{Name: "tags", TypeOID: 3807},
				{Name: "label", TypeOID: 25},
				{Name: "payload", TypeOID: 9001},
			},
		}},
	}
	cfg := Config{Package: "db", Schemas: []string{"public"}}
	for _, key := range []string{"items.meta", "public.items.doc"} {
		c := cfg
		c.JSONTypes = map[string]string{key: "example.com/x.T"}
		if _, err := Generate(s, c); err != nil {
			t.Errorf("json_types %q: unexpected error: %v", key, err)
		}
	}
	bad := map[string]string{
		"items.metaa":   "names no generated json/jsonb column",
		"items.label":   "not a json/jsonb column",
		"items.tags":    "array of json/jsonb",
		"items.payload": "not a json/jsonb column", // a user enum NAMED jsonb is not the builtin
	}
	for key, want := range bad {
		c := cfg
		c.JSONTypes = map[string]string{key: "example.com/x.T"}
		_, err := Generate(s, c)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("json_types %q: error = %v, want %q", key, err, want)
		}
	}
	c := cfg
	c.Exclude = []string{"items"}
	c.JSONTypes = map[string]string{"items.meta": "example.com/x.T"}
	if _, err := Generate(s, c); err == nil || !strings.Contains(err.Error(), "no generated json/jsonb column") {
		t.Errorf("json_types on an excluded table: error = %v, want the no-column refusal", err)
	}
}

// "a.b" is both schema a/table b and the table a.b of another schema; one
// entry cannot say which, so it is refused rather than applied to both.
func TestAmbiguousDottedConfigEntries(t *testing.T) {
	s := &catalog.Schema{
		Version: 180000,
		Types:   []catalog.Type{{OID: 3802, Schema: "pg_catalog", Name: "jsonb", Kind: "b"}},
		Tables: []catalog.Table{
			{Schema: "a", Name: "b", Kind: "r", Columns: []catalog.Column{{Name: "c", TypeOID: 3802}}},
			{Schema: "x", Name: "a.b", Kind: "r", Columns: []catalog.Column{{Name: "c", TypeOID: 3802}}},
		},
	}
	for name, cfg := range map[string]Config{
		"exclude":    {Exclude: []string{"a.b"}},
		"not_null":   {NotNull: []string{"a.b.c"}},
		"json_types": {JSONTypes: map[string]string{"a.b.c": "example.com/x.T"}},
	} {
		cfg.Package, cfg.Schemas = "db", []string{"a", "x"}
		_, err := Generate(s, cfg)
		if err == nil || !strings.Contains(err.Error(), "quoted name contains a dot") {
			t.Errorf("%s: error = %v, want the dotted-ambiguity refusal", name, err)
		}
	}
	// The bare form alone keeps its documented meaning: it applies to every
	// schema, and is not refused.
	cfg := Config{Package: "db", Schemas: []string{"a", "x"}, Exclude: []string{"b"}}
	if _, err := Generate(s, cfg); err != nil {
		t.Errorf("bare exclude: unexpected error: %v", err)
	}
}

// A table that claims a function's or row type's natural name must say so:
// the existing object is renamed, and the rename depends on what else exists.
func TestRenameWarnings(t *testing.T) {
	s := &catalog.Schema{
		Version: 180000,
		Types:   []catalog.Type{{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"}},
		Tables: []catalog.Table{
			{Schema: "public", Name: "double", Kind: "r", Columns: []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}}, PrimaryKey: []string{"id"}},
			{Schema: "public", Name: "users", Kind: "r", Columns: []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}}, PrimaryKey: []string{"id"}},
			{Schema: "public", Name: "user", Kind: "r", Columns: []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}}, PrimaryKey: []string{"id"}},
		},
		Funcs: []catalog.Func{
			{Schema: "public", Name: "double", Kind: "f", ArgTypes: []uint32{23}, ArgNames: []string{"x"}, ReturnType: 23, Strict: true, Volatility: "v"},
		},
	}
	res, err := Generate(s, Config{Package: "db", Schemas: []string{"public"}})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(res.Warnings, "\n")
	for _, want := range []string{"public.double", "DoubleInt4", "row type", "UserRow"} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings lack %q:\n%s", want, joined)
		}
	}
	if src := string(res.Files["functions.go"]); !strings.Contains(src, "func DoubleInt4(") {
		t.Errorf("functions.go does not hold the renamed function:\n%s", src)
	}
}

// The argument-type suffix of an overload is by design (the second overload of
// f is FText), not a rename: no warning. A function whose natural name is held
// by another object still warns (TestRenameWarnings covers a table).
func TestOverloadSuffixIsNotARename(t *testing.T) {
	s := &catalog.Schema{
		Version: 180000,
		Types: []catalog.Type{
			{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"},
			{OID: 25, Schema: "pg_catalog", Name: "text", Kind: "b"},
		},
		Funcs: []catalog.Func{
			{Schema: "public", Name: "f", Kind: "f", ArgTypes: []uint32{23}, ArgNames: []string{"x"}, ReturnType: 23, Strict: true, Volatility: "v"},
			{Schema: "public", Name: "f", Kind: "f", ArgTypes: []uint32{25}, ArgNames: []string{"x"}, ReturnType: 25, Strict: true, Volatility: "v"},
		},
	}
	res, err := Generate(s, Config{Package: "db", Schemas: []string{"public"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 0 {
		t.Errorf("an overload suffix warned as a rename: %v", res.Warnings)
	}
	src := string(res.Files["functions.go"])
	for _, want := range []string{"func F(", "func FText("} {
		if !strings.Contains(src, want) {
			t.Errorf("functions.go lacks %q:\n%s", want, src)
		}
	}
}

// ["public", "public"] is not two schemas: it must generate exactly like
// ["public"], same file names, same content, same Names.
func TestDuplicateSchemasGenerateLikeOne(t *testing.T) {
	s := fkSchema(nil, catalog.Column{})
	one := Config{Package: "db", Schemas: []string{"public"}}
	two := Config{Package: "db", Schemas: []string{"public", "public"}}
	r1, err := Generate(s, one)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := Generate(s, two)
	if err != nil {
		t.Fatal(err)
	}
	if len(r1.Files) != len(r2.Files) {
		t.Fatalf("file sets differ: %v vs %v", keysOf(r1.Files), keysOf(r2.Files))
	}
	for name, src := range r1.Files {
		if string(r2.Files[name]) != string(src) {
			t.Errorf("%s differs between one and two copies of the same schema", name)
		}
	}
	n1, err := Names(s, one)
	if err != nil {
		t.Fatal(err)
	}
	n2, err := Names(s, two)
	if err != nil {
		t.Fatal(err)
	}
	if len(n1) != len(n2) {
		t.Fatalf("Names differ: %v vs %v", n1, n2)
	}
	for i := range n1 {
		if n1[i].Symbol != n2[i].Symbol {
			t.Errorf("Names[%d] = %s vs %s", i, n1[i].Symbol, n2[i].Symbol)
		}
	}
}

// A singular table's row type naturally steps over its own symbol
// ("user" -> UserRow): that is not a rename and must not warn. The real
// conflict — "users" rows against the "user" table's symbol — still warns.
func TestSingularRowTypeOwnSymbolDoesNotWarn(t *testing.T) {
	mkTable := func(name string) catalog.Table {
		return catalog.Table{
			Schema: "public", Name: name, Kind: "r",
			Columns:    []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}},
			PrimaryKey: []string{"id"},
		}
	}
	intType := []catalog.Type{{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"}}
	for _, name := range []string{"user", "users"} {
		s := &catalog.Schema{Version: 180000, Types: intType, Tables: []catalog.Table{mkTable(name)}}
		res, err := Generate(s, Config{Package: "db", Schemas: []string{"public"}})
		if err != nil {
			t.Fatalf("%s alone: %v", name, err)
		}
		if len(res.Warnings) != 0 {
			t.Errorf("%s alone: warnings = %v, want none (its own symbol is not a rename)", name, res.Warnings)
		}
	}
	if res, err := Generate(&catalog.Schema{Version: 180000, Types: intType, Tables: []catalog.Table{mkTable("user")}}, Config{Package: "db", Schemas: []string{"public"}}); err != nil || !strings.Contains(string(res.Files["user.go"]), "type UserRow struct") {
		t.Errorf("user alone: row type should be UserRow without warning (err=%v):\n%s", err, res.Files["user.go"])
	}
	// Both tables: the row type of one is the symbol of the other.
	s := &catalog.Schema{Version: 180000, Types: intType, Tables: []catalog.Table{mkTable("users"), mkTable("user")}}
	res, err := Generate(s, Config{Package: "db", Schemas: []string{"public"}})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(res.Warnings, "\n")
	for _, want := range []string{"row type", "UserRow"} {
		if !strings.Contains(joined, want) {
			t.Errorf("users+user warnings lack %q (the real conflict must still warn):\n%s", want, joined)
		}
	}
}

// Overload groups are keyed by the injective fpkey of (schema, name):
// ("a.b", "c") and ("a", "b.c") concatenate to one string but are
// different functions whose shared Go name is a rename, not a suffix.
func TestOverloadGroupKeyIsInjective(t *testing.T) {
	if fpkey.Key("a.b", "c") == fpkey.Key("a", "b.c") {
		t.Fatal("fpkey keys collide for dotted names")
	}
	s := &catalog.Schema{
		Version: 180000,
		Types:   []catalog.Type{{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"}},
		Funcs: []catalog.Func{
			{Schema: "a.b", Name: "c", Kind: "f", ArgTypes: []uint32{23}, ArgNames: []string{"x"}, ReturnType: 23, Volatility: "v"},
			{Schema: "a", Name: "b.c", Kind: "f", ArgTypes: []uint32{23}, ArgNames: []string{"x"}, ReturnType: 23, Volatility: "v"},
		},
	}
	// Principal schema "x": both functions get the prefix of their own
	// schema, and both land on the Go name ABC.
	cfg := Config{Package: "db", Schemas: []string{"x", "a", "a.b"}}
	res, err := Generate(s, cfg)
	if err != nil {
		t.Fatal(err)
	}
	src := string(res.Files["functions.go"])
	for _, want := range []string{"func ABC(", "func ABCInt4("} {
		if !strings.Contains(src, want) {
			t.Errorf("functions.go lacks %q:\n%s", want, src)
		}
	}
	if joined := strings.Join(res.Warnings, "\n"); !strings.Contains(joined, "ABCInt4") {
		t.Errorf("the second, distinct function must warn as a rename:\n%s", joined)
	}
}

// A foreign-key ring longer than maxIDDepth is a cycle, not a too-deep
// chain: the repeat on the path is detected before the depth ceiling and
// the ring anchors on one ID space (the acyclic over-cap chain still
// errors, see TestIDForDepthLimitIsAnError).
func TestIDForRingLongerThanDepthCapAnchors(t *testing.T) {
	const n = 70 // > maxIDDepth (64)
	s := &catalog.Schema{
		Version: 180000,
		Types:   []catalog.Type{{OID: 23, Schema: "pg_catalog", Name: "int4", Kind: "b"}},
	}
	for i := 0; i < n; i++ {
		next := fmt.Sprintf("t%02d", (i+1)%n)
		s.Tables = append(s.Tables, catalog.Table{
			Schema: "public", Name: fmt.Sprintf("t%02d", i), Kind: "r",
			Columns:     []catalog.Column{{Name: "id", TypeOID: 23, NotNull: true}},
			PrimaryKey:  []string{"id"},
			Constraints: []catalog.Constraint{{Name: "fk", Type: "f", Columns: []string{"id"}, RefSchema: "public", RefTable: next, RefColumns: []string{"id"}}},
		})
	}
	cfg := Config{Package: "db", Schemas: []string{"public"}, IDs: "string"}
	m := newMapper(s, cfg, func(string) {})
	nm := newNamer(cfg)
	var want *idInfo
	for _, tbl := range s.Tables {
		info := m.idFor(nm, tbl, "id", 0)
		if info == nil {
			t.Fatalf("%s.id has no ID type (namer err: %v)", tbl.Name, nm.err)
		}
		if want == nil {
			want = info
			continue
		}
		if info.space != want.space {
			t.Errorf("%s.id is in ID space %q, want %q: the ring split", tbl.Name, info.space, want.space)
		}
	}
	if nm.err != nil {
		t.Fatalf("namer error on a %d-ring: %v", n, nm.err)
	}
	if len(m.idInfos) != 1 {
		t.Errorf("the ring created %d ID spaces, want 1", len(m.idInfos))
	}
	if _, err := Generate(s, cfg); err != nil {
		t.Fatalf("Generate on a %d-ring: %v", n, err)
	}
}
