package pgcat_test

import (
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx/internal/pgcat"
	"github.com/noobmaisfier/qlx/internal/pgtool"
)

// A strict function can still return NULL for a non-NULL argument. The ledger
// says proisstrict, so mayReturnNull has to know them: current_setting with
// missing_ok, pg_get_partkeydef on a non-partitioned relation, pg_read_file
// and pg_read_binary_file with missing_ok, pg_xact_commit_timestamp on an
// uncommitted xid, ...
// The one-argument current_setting(text) raises instead of returning NULL and
// must stay non-nullable, as do the pg_read_binary_file forms without
// missing_ok — their bytea result becomes nullable-capable only on the
// missing_ok overloads.
func TestStrictFunctionsThatCanReturnNullAreNullable(t *testing.T) {
	fn := func(name string, args []string, ret string) pgcat.Fn {
		return pgcat.Fn{Name: name, Kind: "f", Args: args, Ret: ret, Strict: true, Volatility: "s"}
	}
	l := &pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{
		fn("current_setting", []string{"text"}, "text"),
		fn("current_setting", []string{"text", "bool"}, "text"),
		fn("pg_get_partkeydef", []string{"oid"}, "text"),
		fn("pg_read_file", []string{"text"}, "text"),
		fn("pg_read_file", []string{"text", "bool"}, "text"),
		fn("pg_read_binary_file", []string{"text"}, "bytea"),
		fn("pg_read_binary_file", []string{"text", "bool"}, "bytea"),
		fn("pg_read_binary_file", []string{"text", "int8", "int8"}, "bytea"),
		fn("pg_read_binary_file", []string{"text", "int8", "int8", "bool"}, "bytea"),
		fn("pg_xact_commit_timestamp", []string{"xid"}, "timestamptz"),
		fn("pg_current_xact_id_if_assigned", nil, "xid8"),
		fn("pg_get_ruledef", []string{"oid"}, "text"),
		fn("pg_get_function_sqlbody", []string{"oid"}, "text"),
		fn("pg_get_statisticsobjdef", []string{"oid"}, "text"),
	}}
	res, err := pgcat.Generate(l, "pgfn")
	if err != nil {
		t.Fatal(err)
	}
	nullable := map[string]bool{}
	for _, w := range res.Wrappers {
		nullable[w.Go] = w.Nullable
	}
	want := map[string]bool{
		"CurrentSettingText":               false, // raises on an unknown setting
		"CurrentSettingTextBool":           true,  // missing_ok
		"PgGetPartkeydef":                  true,
		"PgReadFileText":                   false, // raises on a missing file
		"PgReadFileTextBool":               true,  // missing_ok
		"PgReadBinaryFileText":             false, // raises on a missing file
		"PgReadBinaryFileTextBool":         true,  // missing_ok: bytea result is NULL
		"PgReadBinaryFileTextInt8Int8":     false, // raises on a missing file
		"PgReadBinaryFileTextInt8Int8Bool": true,  // missing_ok: bytea result is NULL
		"PgXactCommitTimestamp":            true,
		"PgCurrentXactIdIfAssigned":        true,
		"PgGetRuledef":                     true,
		"PgGetFunctionSqlbody":             true,
		"PgGetStatisticsobjdef":            true,
	}
	for name, wantNul := range want {
		got, ok := nullable[name]
		if !ok {
			t.Errorf("wrapper %s was not generated", name)
			continue
		}
		if got != wantNul {
			t.Errorf("%s nullable = %v, want %v", name, got, wantNul)
		}
	}
	// The bytea result is wrapped only for the two missing_ok overloads
	// (plus their N variants); the raising forms stay Expr[[]byte]. No
	// other bytea-returning wrapper in this ledger becomes nullable.
	var src strings.Builder
	for _, f := range res.Files {
		src.Write(f)
	}
	s := src.String()
	for _, wantSrc := range []string{
		"func PgReadBinaryFileTextBool(a1 qlx.Operand[string], a2 qlx.Operand[bool]) qlx.Expr[qt.Null[[]byte]]",
		"func PgReadBinaryFileTextBoolN(a1 qlx.Operand[qt.Null[string]], a2 qlx.Operand[qt.Null[bool]]) qlx.Expr[qt.Null[[]byte]]",
		"func PgReadBinaryFileTextInt8Int8Bool(a1 qlx.Operand[string], a2 qlx.Operand[int64], a3 qlx.Operand[int64], a4 qlx.Operand[bool]) qlx.Expr[qt.Null[[]byte]]",
		"func PgReadBinaryFileTextInt8Int8BoolN(a1 qlx.Operand[qt.Null[string]], a2 qlx.Operand[qt.Null[int64]], a3 qlx.Operand[qt.Null[int64]], a4 qlx.Operand[qt.Null[bool]]) qlx.Expr[qt.Null[[]byte]]",
		"func PgReadBinaryFileText(a1 qlx.Operand[string]) qlx.Expr[[]byte]",
		"func PgReadBinaryFileTextInt8Int8(a1 qlx.Operand[string], a2 qlx.Operand[int64], a3 qlx.Operand[int64]) qlx.Expr[[]byte]",
	} {
		if !strings.Contains(s, wantSrc) {
			t.Errorf("generated code lacks %q", wantSrc)
		}
	}
	if strings.Contains(s, "func PgReadBinaryFileTextN(") || strings.Contains(s, "func PgReadBinaryFileTextInt8Int8N(") {
		t.Error("raising pg_read_binary_file forms must not get an N variant")
	}
}

// mkShape builds one form of a record-returning function.
func mkShape(since, until int, cols ...string) pgcat.Fn {
	f := pgcat.Fn{Name: "shape", Kind: "f", Args: []string{"int4"}, Ret: "record", RetSet: true,
		OutModes: true, Volatility: "s", Since: since, Until: until}
	for _, c := range cols {
		f.Outs = append(f.Outs, pgcat.Out{Name: c, Type: "int8"})
	}
	return f
}

// Enrich runs against one fresh server: it must fill the form that exists on
// that version, not every form sharing the signature.
func TestEnrichUsesOnlyTheShapeOfTheFreshVersion(t *testing.T) {
	l := &pgcat.Ledger{Versions: []int{16, 18}, Funcs: []pgcat.Fn{
		mkShape(0, 18),
		mkShape(18, 0),
	}}
	fresh := &pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{mkShape(0, 0, "a", "b", "c")}}
	if n := pgcat.Enrich(l, fresh); n != 1 {
		t.Fatalf("enriched %d entries, want 1", n)
	}
	if got := len(l.Funcs[0].Outs); got != 0 {
		t.Errorf("the {0,18} form adopted %d columns from the 18 server", got)
	}
	if got := len(l.Funcs[1].Outs); got != 3 {
		t.Errorf("the {18,0} form has %d columns, want 3", got)
	}
	// The other side: a server at 16 fills the {0,18} form and not {18,0}.
	l2 := &pgcat.Ledger{Versions: []int{16, 18}, Funcs: []pgcat.Fn{
		mkShape(0, 18), mkShape(18, 0),
	}}
	fresh16 := &pgcat.Ledger{Versions: []int{16}, Funcs: []pgcat.Fn{mkShape(0, 0, "a", "b")}}
	if n := pgcat.Enrich(l2, fresh16); n != 1 {
		t.Fatalf("16: enriched %d entries, want 1", n)
	}
	if got := len(l2.Funcs[0].Outs); got != 2 {
		t.Errorf("the {0,18} form has %d columns, want 2", got)
	}
	if got := len(l2.Funcs[1].Outs); got != 0 {
		t.Errorf("the {18,0} form adopted %d columns from the 16 server", got)
	}
}

// A ledger read before OUT columns were recorded adopts a known shape only
// when that shape covers the whole range the entry exists in; a shape from
// another major must not be borrowed.
func TestMergeAdoptsOnlyAShapeCoveringTheEntryRange(t *testing.T) {
	merged := pgcat.Merge(recFn(16, "a", "b"), recFn(18, "a", "b", "c"))
	old := recFn(16)
	old.Funcs[0].Outs = nil
	m := pgcat.Merge(merged, old)
	n := 0
	for _, f := range m.Funcs {
		if f.Since != 0 || f.Until != 18 {
			continue
		}
		n++
		if len(f.Outs) != 2 {
			t.Errorf("the {0,18} entry has %d columns, want the 2-column shape of 16", len(f.Outs))
		}
	}
	if n != 1 {
		t.Fatalf("%d entries for {0,18}, want 1: %+v", n, m.Funcs)
	}
	// At 18 the same ledger must adopt the 3-column shape.
	old18 := recFn(18)
	old18.Funcs[0].Outs = nil
	m18 := pgcat.Merge(merged, old18)
	for _, f := range m18.Funcs {
		if f.Since == 18 && f.Until == 0 && len(f.Outs) != 3 {
			t.Errorf("the {18,0} entry has %d columns, want 3", len(f.Outs))
		}
	}
}

// mkShapeInSchema builds one form of a record-returning function in a schema.
func mkShapeInSchema(schema string, cols ...string) pgcat.Fn {
	f := mkShape(0, 0, cols...)
	f.Schema = schema
	return f
}

// OUT shapes are indexed by signature and schema: the same signature in two
// schemas may have different columns, and neither Merge nor Enrich may give
// one schema's function the other schema's columns.
func TestMergeAndEnrichAdoptShapesOnlyWithinSameSchema(t *testing.T) {
	knownA := &pgcat.Ledger{Versions: []int{16}, Funcs: []pgcat.Fn{mkShapeInSchema("a", "x")}}
	knownB := &pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{mkShapeInSchema("b", "x", "y")}}
	shapelessB := &pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{mkShapeInSchema("b")}}
	m := pgcat.Merge(knownA, knownB, shapelessB)
	if err := m.Err(); err != nil {
		t.Fatalf("merge: %v", err)
	}
	if len(m.Funcs) != 2 {
		t.Fatalf("want one entry per schema, got %d: %+v", len(m.Funcs), m.Funcs)
	}
	bySchema := map[string]pgcat.Fn{}
	for _, f := range m.Funcs {
		bySchema[f.Schema] = f
	}
	if got := bySchema["a"]; len(got.Outs) != 1 || got.Since != 0 || got.Until != 18 {
		t.Errorf("schema a entry = %+v, want 1 column in {0 18}", got)
	}
	if got := bySchema["b"]; len(got.Outs) != 2 || got.Since != 18 || got.Until != 0 {
		t.Errorf("schema b entry = %+v, want the adopted 2-column shape in {18 0}", got)
	}

	l := &pgcat.Ledger{Versions: []int{16, 18}, Funcs: []pgcat.Fn{mkShapeInSchema("a"), mkShapeInSchema("b")}}
	fresh := &pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{mkShapeInSchema("a", "x"), mkShapeInSchema("b", "x", "y")}}
	if n := pgcat.Enrich(l, fresh); n != 2 {
		t.Fatalf("enriched %d entries, want 2", n)
	}
	if len(l.Funcs[0].Outs) != 1 || len(l.Funcs[1].Outs) != 2 {
		t.Errorf("enriched columns = %d and %d, want 1 (schema a) and 2 (schema b)", len(l.Funcs[0].Outs), len(l.Funcs[1].Outs))
	}
}

// Diff compares everything a wrapper is generated from, and shapeKey tells
// two OUT shapes apart even when a column name and type swap their colon.
func TestDiffReportsKindSchemaAndVariadic(t *testing.T) {
	base := pgcat.Fn{Name: "f", Kind: "f", Args: []string{"int4"}, Ret: "int4", Volatility: "i"}
	cases := []struct {
		name string
		cur  pgcat.Fn
		want string
	}{
		{"kind", pgcat.Fn{Name: "f", Kind: "a", Args: []string{"int4"}, Ret: "int4", Volatility: "i"}, "kind"},
		{"variadic", pgcat.Fn{Name: "f", Kind: "f", Args: []string{"int4"}, Ret: "int4", Volatility: "i", Variadic: true}, "variadic"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := pgcat.Diff(&pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{base}},
				&pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{c.cur}})
			if got == pgcat.NoDifferences || !strings.Contains(got, "Functions changed (1)") || !strings.Contains(got, c.want) {
				t.Fatalf("change of %s not reported:\n%s", c.name, got)
			}
		})
	}
	// The owning schema is part of the identity: moving a function to
	// another schema is an addition plus a removal, while "" and
	// pg_catalog spellings of the same schema are one identity.
	moved := pgcat.Fn{Name: "f", Kind: "f", Args: []string{"int4"}, Ret: "int4", Volatility: "i", Schema: "other"}
	got := pgcat.Diff(&pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{base}},
		&pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{moved}})
	if !strings.Contains(got, "Functions added (1)") || !strings.Contains(got, "Functions removed (1)") {
		t.Fatalf("schema move not reported as add+remove:\n%s", got)
	}
	sameSchema := pgcat.Fn{Name: "f", Kind: "f", Args: []string{"int4"}, Ret: "int4", Volatility: "i", Schema: "pg_catalog"}
	if got := pgcat.Diff(&pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{base}},
		&pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{sameSchema}}); got != pgcat.NoDifferences {
		t.Fatalf(`"" vs pg_catalog reported as diff:\n%s`, got)
	}
}

// Entry-level schemas "" and pg_catalog are one schema in Merge too:
// the same function spelled both ways merges into one entry instead of
// two disjoint-range duplicates whose shapes never adopt.
func TestMergeNormalizesEntrySchema(t *testing.T) {
	fn := func(schema string) pgcat.Fn {
		return pgcat.Fn{Name: "f", Kind: "f", Args: []string{"int4"}, Ret: "int4", Volatility: "i", Schema: schema}
	}
	merged := pgcat.Merge(
		&pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{fn("")}},
		&pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{fn("pg_catalog")}},
	)
	if err := merged.Err(); err != nil {
		t.Fatal(err)
	}
	if len(merged.Funcs) != 1 {
		t.Fatalf("merged entry count = %d, want 1: %+v", len(merged.Funcs), merged.Funcs)
	}
	// A genuinely different schema stays a different entry.
	merged = pgcat.Merge(
		&pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{fn("pg_catalog")}},
		&pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{fn("other")}},
	)
	if len(merged.Funcs) != 2 {
		t.Fatalf("different schemas merged into %d entries, want 2", len(merged.Funcs))
	}
}

func TestDiffShapeKeysAreInjective(t *testing.T) {
	a := pgcat.Fn{Name: "f", Kind: "f", Args: []string{"int4"}, Ret: "record", OutModes: true, Volatility: "s",
		Outs: []pgcat.Out{{Name: "b:c", Type: "d"}}}
	b := pgcat.Fn{Name: "f", Kind: "f", Args: []string{"int4"}, Ret: "record", OutModes: true, Volatility: "s",
		Outs: []pgcat.Out{{Name: "b", Type: "c:d"}}}
	got := pgcat.Diff(&pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{a}},
		&pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{b}})
	for _, want := range []string{"Functions added (1)", "Functions removed (1)"} {
		if !strings.Contains(got, want) {
			t.Fatalf("two different OUT shapes collided, missing %q:\n%s", want, got)
		}
	}
}

// The extension's functions and operators carry the raw schema name; a schema
// that needs quoting ("My Schema") must not arrive already quoted from
// regnamespace::text, or Generate quotes it a second time.
func TestExtractExtensionKeepsRawSchemaName(t *testing.T) {
	srv, err := pgtool.StartEphemeral("")
	if err != nil {
		t.Skipf("no PostgreSQL server binaries: %v", err)
	}
	t.Cleanup(srv.Close)
	c := srv.Conn()
	if err := c.Exec(`CREATE SCHEMA "My Schema"; CREATE EXTENSION pg_trgm SCHEMA "My Schema"`); err != nil {
		t.Skipf("pg_trgm not available: %v", err)
	}
	l, err := pgcat.ExtractExtension(c, "pg_trgm")
	if err != nil {
		t.Fatal(err)
	}
	if l.Schema != "My Schema" {
		t.Errorf("ledger schema = %q, want My Schema", l.Schema)
	}
	if len(l.Funcs) == 0 || len(l.Ops) == 0 {
		t.Fatalf("extension extraction is empty: %d funcs, %d ops", len(l.Funcs), len(l.Ops))
	}
	for _, f := range l.Funcs {
		if f.Schema != "My Schema" {
			t.Fatalf("function %s schema = %q, want My Schema", f.Sig(), f.Schema)
		}
	}
	for _, o := range l.Ops {
		if o.Schema != "My Schema" {
			t.Fatalf("operator %s schema = %q, want My Schema", o.Sig(), o.Schema)
		}
	}
	// And the generated call quotes it exactly once.
	res, err := pgcat.Generate(l, "pg")
	if err != nil {
		t.Fatal(err)
	}
	var src strings.Builder
	for _, f := range res.Files {
		src.Write(f)
	}
	if s := src.String(); !strings.Contains(s, `"My Schema"`) || strings.Contains(s, `\"My Schema\"`) {
		t.Errorf("generated code does not quote the schema exactly once")
	}
}

// Facade names resolve to a form that still exists: jsonb_strip_nulls(jsonb)
// was removed in 18, (jsonb, bool) was added, and an obsolete preferred-arg
// overload must not win over a live one.
func TestFacadePrefersTheFormStillInTheCatalog(t *testing.T) {
	l := &pgcat.Ledger{Versions: []int{16, 18}, Funcs: []pgcat.Fn{
		{Name: "jsonb_strip_nulls", Kind: "f", Args: []string{"text"}, Ret: "jsonb", Volatility: "i", Strict: true, Until: 18},
		{Name: "jsonb_strip_nulls", Kind: "f", Args: []string{"jsonb"}, Ret: "jsonb", Volatility: "i", Strict: true, Until: 18},
		{Name: "jsonb_strip_nulls", Kind: "f", Args: []string{"jsonb", "bool"}, Ret: "jsonb", Volatility: "i", Strict: true, Since: 18},
	}}
	res, err := pgcat.Generate(l, "pg")
	if err != nil {
		t.Fatal(err)
	}
	src := string(res.Files["../pg/pg.go"])
	if !strings.Contains(src, "jsonb.JsonbStripNullsJsonbBool\n") {
		t.Errorf("facade does not point at the live (jsonb, bool) form:\n%s", src)
	}
	for _, bad := range []string{"jsonb.JsonbStripNullsText", "jsonb.JsonbStripNullsJsonb\n"} {
		if strings.Contains(src, bad) {
			t.Errorf("facade points at an obsolete form (%q):\n%s", bad, src)
		}
	}
}

// Merging ledgers of two different extensions is a mistake, not something to
// hide by keeping the first identity: the merge must not produce a ledger
// that silently claims to be one of them.
func TestMergeRefusesDifferentExtensionIdentities(t *testing.T) {
	a := &pgcat.Ledger{Extension: "pg_trgm", Schema: "public", Versions: []int{16}}
	b := &pgcat.Ledger{Extension: "postgis", Schema: "public", Versions: []int{18}}
	m := pgcat.Merge(a, b)
	if m.Extension != "" || m.Schema != "" {
		t.Errorf("Merge adopted one extension identity: %q %q", m.Extension, m.Schema)
	}
	if _, err := m.Marshal(); err == nil || !strings.Contains(err.Error(), "extension") {
		t.Fatalf("Merge of two extensions did not refuse: extension=%q err=%v", m.Extension, err)
	}
	// The same identity still merges and keeps its name and schema.
	same := pgcat.Merge(
		&pgcat.Ledger{Extension: "pg_trgm", Schema: "public", Versions: []int{16}},
		&pgcat.Ledger{Extension: "pg_trgm", Schema: "public", Versions: []int{18}},
	)
	if same.Extension != "pg_trgm" || same.Schema != "public" {
		t.Fatalf("same-extension merge lost its identity: %q %q", same.Extension, same.Schema)
	}
	if _, err := same.Marshal(); err != nil {
		t.Fatalf("same-extension merge failed to marshal: %v", err)
	}
	// The same extension name installed under different schemas is a
	// conflict too: one merged ledger cannot claim both schemas.
	diffSchema := pgcat.Merge(
		&pgcat.Ledger{Extension: "pg_trgm", Schema: "public", Versions: []int{16}},
		&pgcat.Ledger{Extension: "pg_trgm", Schema: "other", Versions: []int{18}},
	)
	if diffSchema.Extension != "" || diffSchema.Schema != "" {
		t.Errorf("Merge adopted one extension identity: %q %q", diffSchema.Extension, diffSchema.Schema)
	}
	if _, err := diffSchema.Marshal(); err == nil || !strings.Contains(err.Error(), "extension") || !strings.Contains(err.Error(), "other") {
		t.Fatalf("Merge of one extension in two schemas did not refuse: extension=%q schema=%q err=%v", diffSchema.Extension, diffSchema.Schema, err)
	}
}
