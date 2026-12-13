package pgcat_test

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx/internal/pgcat"
)

func fns(vs []int, names ...string) *pgcat.Ledger {
	l := &pgcat.Ledger{Versions: vs}
	for _, n := range names {
		l.Funcs = append(l.Funcs, pgcat.Fn{Name: n, Args: []string{}})
	}
	return l
}

func marks(l *pgcat.Ledger) map[string][2]int {
	out := map[string][2]int{}
	for _, f := range l.Funcs {
		out[f.Name] = [2]int{f.Since, f.Until}
	}
	return out
}

func TestMergeUntil(t *testing.T) {
	// 16 has old+both; 17 has both; 18 has both+new; 19 has both+new+newer.
	m := pgcat.Merge(
		fns([]int{16}, "old", "both"),
		fns([]int{17}, "both"),
		fns([]int{18}, "both", "new"),
		fns([]int{19}, "both", "new", "newer"),
	)
	want := map[string][2]int{
		"both":  {0, 0},
		"old":   {0, 17}, // gone from 17
		"new":   {18, 0},
		"newer": {19, 0},
	}
	got := marks(m)
	for n, w := range want {
		if got[n] != w {
			t.Errorf("%s: since/until %v, want %v", n, got[n], w)
		}
	}
}

func TestMergeUntilIsOnlyAsPreciseAsTheVersionsMerged(t *testing.T) {
	// Without a 17 ledger the removal can only be placed at the next version
	// that is known to lack the function.
	m := pgcat.Merge(fns([]int{16}, "old", "both"), fns([]int{18}, "both"))
	if got := marks(m)["old"]; got != [2]int{0, 18} {
		t.Fatalf("old: %v, want {0 18}", got)
	}
}

func TestMergeIsIncremental(t *testing.T) {
	ab := pgcat.Merge(fns([]int{16}, "old", "both"), fns([]int{18}, "both", "new"))
	abc := pgcat.Merge(ab, fns([]int{19}, "both", "new"))
	d := pgcat.Merge(pgcat.Merge(fns([]int{16}, "old", "both"), fns([]int{18}, "both", "new")), fns([]int{19}, "both", "new"))
	for n, w := range map[string][2]int{"old": {0, 18}, "both": {0, 0}, "new": {18, 0}} {
		if got := marks(abc)[n]; got != w {
			t.Errorf("incremental %s: %v, want %v", n, got, w)
		}
		if got := marks(d)[n]; got != w {
			t.Errorf("nested %s: %v, want %v", n, got, w)
		}
	}
	// A function added in 18 and dropped in 19 is bounded on both sides.
	mid := pgcat.Merge(fns([]int{16}, "keep"), fns([]int{18}, "keep", "blip"), fns([]int{19}, "keep"))
	if got := marks(mid)["blip"]; got != [2]int{18, 19} {
		t.Errorf("blip: %v, want {18 19}", got)
	}
}

func TestMergeOperatorsAndCasts(t *testing.T) {
	a := &pgcat.Ledger{Versions: []int{16},
		Ops:   []pgcat.Op{{Name: "@@@", Left: "a", Right: "b"}},
		Casts: []pgcat.Cast{{From: "a", To: "b", Context: "e"}}}
	b := &pgcat.Ledger{Versions: []int{19}}
	m := pgcat.Merge(a, b)
	if m.Ops[0].Until != 19 || m.Casts[0].Until != 19 || m.Ops[0].Since != 0 {
		t.Fatalf("op %+v cast %+v", m.Ops[0], m.Casts[0])
	}
}

func TestUntilSurvivesJSONRoundTrip(t *testing.T) {
	m := pgcat.Merge(fns([]int{16}, "old"), fns([]int{18}))
	data, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"until": 18`) {
		t.Fatalf("until missing from ledger JSON:\n%s", data)
	}
	back, err := pgcat.Parse(data)
	if err != nil || marks(back)["old"] != [2]int{0, 18} {
		t.Fatalf("round trip: %v %v", err, marks(back))
	}
}

func TestGenerateEmitsRangeGates(t *testing.T) {
	l := &pgcat.Ledger{Versions: []int{16, 18, 19}, Funcs: []pgcat.Fn{
		{Name: "gone_in_18", Args: []string{"int4"}, Ret: "int4", Strict: true, Volatility: "i", Until: 18},
		{Name: "new_in_18", Args: []string{"int4"}, Ret: "int4", Strict: true, Volatility: "i", Since: 18},
		{Name: "blip", Args: []string{"int4"}, Ret: "int4", Strict: true, Volatility: "i", Since: 18, Until: 19},
		{Name: "always", Args: []string{"int4"}, Ret: "int4", Strict: true, Volatility: "i"},
	}}
	res, err := pgcat.Generate(l, "pgfn")
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, f := range res.Files {
		all.Write(f)
	}
	src := all.String()
	for _, want := range []string{
		`FuncCallRange[int32](0, 18, "pg_catalog", "gone_in_18"`,
		`FuncCallRange[int32](18, 19, "pg_catalog", "blip"`,
		`FuncCallSince[int32](18, "pg_catalog", "new_in_18"`,
		`FuncCall[int32]("pg_catalog", "always"`,
		"Removed in PostgreSQL 18.",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("generated code lacks %s", want)
		}
	}
}

func recFn(v int, cols ...string) *pgcat.Ledger {
	f := pgcat.Fn{Name: "pg_stat_get_wal", Kind: "f", Args: []string{}, Ret: "record", RetSet: true, OutModes: true, Volatility: "s"}
	for _, c := range cols {
		f.Outs = append(f.Outs, pgcat.Out{Name: c, Type: "int8"})
	}
	return &pgcat.Ledger{Versions: []int{v}, Funcs: []pgcat.Fn{f}}
}

// A function that keeps its name and arguments but changes its record between
// majors is one entry per shape, each with its own version range.
func TestMergeSplitsRecordShapes(t *testing.T) {
	wide := []string{"a", "b", "c", "d"}
	m := pgcat.Merge(recFn(16, wide...), recFn(17, wide...), recFn(18, "a", "b"), recFn(19, "a", "b", "z"))
	if len(m.Funcs) != 3 {
		t.Fatalf("want 3 shapes, got %d: %+v", len(m.Funcs), m.Funcs)
	}
	got := map[string][2]int{}
	for _, f := range m.Funcs {
		got[fmt.Sprint(len(f.Outs))] = [2]int{f.Since, f.Until}
	}
	want := map[string][2]int{"4": {0, 18}, "2": {18, 19}, "3": {19, 0}}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("shape with %s columns: range %v, want %v", k, got[k], w)
		}
	}
	// A ledger read before columns were recorded adopts a known shape.
	old := recFn(20)
	old.Funcs[0].Outs = nil
	m2 := pgcat.Merge(m, old)
	shapes := map[int]bool{}
	for _, f := range m2.Funcs {
		shapes[len(f.Outs)] = true
	}
	if len(shapes) != 3 {
		t.Fatalf("a ledger without OUT columns must not add a shape: %d entries, %v shapes", len(m2.Funcs), shapes)
	}
}

// Shapes of one signature are told apart by the versions they exist in.
func TestGenerateNamesShapeVariantsByVersion(t *testing.T) {
	mk := func(since, until int, cols ...string) pgcat.Fn {
		f := pgcat.Fn{Name: "pg_stat_get_wal", Kind: "f", Args: []string{}, Ret: "record", RetSet: true,
			OutModes: true, Volatility: "s", Since: since, Until: until}
		for _, c := range cols {
			f.Outs = append(f.Outs, pgcat.Out{Name: c, Type: "int8"})
		}
		return f
	}
	l := &pgcat.Ledger{Versions: []int{16, 17, 18, 19}, Funcs: []pgcat.Fn{
		mk(0, 18, "a", "b", "c"), mk(18, 19, "a", "b"), mk(19, 0, "a", "b", "z"), mk(17, 19, "q"), mk(16, 19, "w", "x"),
	}}
	res, err := pgcat.Generate(l, "pgfn")
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, f := range res.Files {
		all.Write(f)
	}
	for _, want := range []string{"func PgStatGetWalUpTo17()", "func PgStatGetWalV18()", "func PgStatGetWalFrom19()", "func PgStatGetWalV17To18()", "func PgStatGetWalV16To18()"} {
		if !strings.Contains(all.String(), want) {
			t.Errorf("generated code lacks %s", want)
		}
	}
}

// An extension ledger merged from several majors bounds its wrappers like the
// catalog does: a function that appears in 18 carries Since, one that is gone
// in 19 carries Until, and both keep the extension's schema.
func TestGenerateExtensionRespectsVersionRange(t *testing.T) {
	ext := func(v int, names ...string) *pgcat.Ledger {
		l := &pgcat.Ledger{Extension: "pg_trgm", Schema: "public", Versions: []int{v}}
		for _, n := range names {
			l.Funcs = append(l.Funcs, pgcat.Fn{Name: n, Kind: "f", Args: []string{"text", "text"}, Ret: "float4", Volatility: "i", Strict: true, Schema: "public"})
		}
		return l
	}
	m := pgcat.Merge(
		ext(16, "similarity", "old_fn"),
		ext(17, "similarity", "old_fn"),
		ext(18, "similarity", "old_fn", "new_fn"),
		ext(19, "similarity", "new_fn"),
	)
	byName := map[string][2]int{}
	for _, f := range m.Funcs {
		byName[f.Name] = [2]int{f.Since, f.Until}
	}
	want := map[string][2]int{"similarity": {0, 0}, "old_fn": {0, 19}, "new_fn": {18, 0}}
	for n, w := range want {
		if byName[n] != w {
			t.Errorf("merged range of %s = %v, want %v", n, byName[n], w)
		}
	}
	if m.Extension != "pg_trgm" || m.Schema != "public" || len(m.Versions) != 4 {
		t.Fatalf("merge lost the extension identity: %q %q %v", m.Extension, m.Schema, m.Versions)
	}
	res, err := pgcat.Generate(m, "pg")
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for name, f := range res.Files {
		if strings.Contains(name, "ext/pgtrgm/") {
			all.Write(f)
		}
	}
	src := all.String()
	if src == "" {
		t.Fatalf("no file generated under ext/pgtrgm: %v", keys(res.Files))
	}
	for _, want := range []string{
		`FuncCallSince[float32](18, "public", "new_fn"`,
		`FuncCallRange[float32](0, 19, "public", "old_fn"`,
		"Requires PostgreSQL 18.",
		"Removed in PostgreSQL 19.",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("generated extension code lacks %q", want)
		}
	}
	// The server test skips wrappers outside their range, so it must know it.
	for _, want := range []string{`{"NewFn", 18, 0,`, `{"OldFn", 0, 19,`, `{"Similarity", 0, 0,`} {
		if !strings.Contains(src, want) {
			t.Errorf("generated server test lacks the range entry %q", want)
		}
	}
	// An unbounded function carries no gate at all.
	if i := strings.Index(src, `"similarity"`); i < 0 || strings.Contains(src[i-80:i], "Since") || strings.Contains(src[i-80:i], "Range") {
		t.Errorf("similarity must not be version-gated")
	}
}

// An entry present in 16 and 19 but absent in 17 and 18 is two entries,
// not one range covering the hole.
func TestMergeVersionHoleSplitsRuns(t *testing.T) {
	m := pgcat.Merge(
		fns([]int{16}, "hole", "keep"),
		fns([]int{17}, "keep"),
		fns([]int{18}, "keep"),
		fns([]int{19}, "hole", "keep"),
	)
	var hole [][2]int
	for _, f := range m.Funcs {
		if f.Name == "hole" {
			hole = append(hole, [2]int{f.Since, f.Until})
		}
	}
	if len(hole) != 2 || hole[0] != [2]int{0, 17} || hole[1] != [2]int{19, 0} {
		t.Fatalf("hole runs = %v, want [{0 17} {19 0}]", hole)
	}
	// At() sees the hole correctly on both sides.
	if n := len(m.At(17).Funcs); n == 0 {
		t.Fatal("At(17) must still list keep")
	}
	for _, f := range m.At(17).Funcs {
		if f.Name == "hole" {
			t.Fatal("At(17) must not list hole")
		}
	}
	// Merging the hole ledger again without 17/18 ledgers keeps the runs;
	// supplying 17 with the entry joins them into one.
	m2 := pgcat.Merge(m, fns([]int{20}, "keep"))
	n := 0
	for _, f := range m2.Funcs {
		if f.Name == "hole" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("re-merge: %d hole entries, want 2", n)
	}
	// Supplying 17 joins the first run to {16,17}; 18 is still missing.
	m3 := pgcat.Merge(m, fns([]int{17}, "hole", "keep"))
	var runs3 [][2]int
	for _, f := range m3.Funcs {
		if f.Name == "hole" {
			runs3 = append(runs3, [2]int{f.Since, f.Until})
		}
	}
	if len(runs3) != 2 || runs3[0] != [2]int{0, 18} || runs3[1] != [2]int{19, 0} {
		t.Fatalf("partially joined hole = %v, want [{0 18} {19 0}]", runs3)
	}
	// Supplying 18 as well joins everything into one unbounded entry.
	m4 := pgcat.Merge(m3, fns([]int{18}, "hole", "keep"))
	n = 0
	for _, f := range m4.Funcs {
		if f.Name == "hole" {
			n++
			if f.Since != 0 || f.Until != 0 {
				t.Errorf("fully joined hole = {%d %d}, want {0 0}", f.Since, f.Until)
			}
		}
	}
	if n != 1 {
		t.Fatalf("fully joined merge: %d hole entries, want 1", n)
	}
}

// The two runs of a hole generate two gated wrappers, never one
// ungated wrapper that the missing versions would fail on.
func TestGenerateVersionHoleGatesBothRuns(t *testing.T) {
	l := &pgcat.Ledger{Versions: []int{16, 17, 18, 19}, Funcs: []pgcat.Fn{
		{Name: "hole", Args: []string{"int4"}, Ret: "int4", Strict: true, Volatility: "i", Until: 17},
		{Name: "hole", Args: []string{"int4"}, Ret: "int4", Strict: true, Volatility: "i", Since: 19},
	}}
	res, err := pgcat.Generate(l, "pgfn")
	if err != nil {
		t.Fatal(err)
	}
	var src strings.Builder
	for _, f := range res.Files {
		src.Write(f)
	}
	s := src.String()
	for _, want := range []string{
		`func HoleInt4UpTo16(`,
		`func HoleInt4From19(`,
		`FuncCallRange[int32](0, 17, "pg_catalog", "hole"`,
		`FuncCallSince[int32](19, "pg_catalog", "hole"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("generated code lacks %s", want)
		}
	}
	if strings.Contains(s, `FuncCall[int32]("pg_catalog", "hole"`) {
		t.Error("hole must not be emitted ungated")
	}
}

// A set-returning wrapper's <Name>Columns/<Name>Cols symbols are
// reserved, so a function literally named FooCols cannot collide with
// Foo's columns variable; and a parameter named like a generated type
// parameter (or the generated variadic) is renamed.
func TestGenerateNameCollisions(t *testing.T) {
	// foo and foo_cols both take text, so both land in the text area
	// package, where FooCols (the function) would collide with Foo's
	// emitted columns variable.
	l := &pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{
		{Name: "foo", Kind: "f", Args: []string{"text"}, ArgNames: []string{"a"}, Ret: "record", RetSet: true, OutModes: true, Volatility: "v",
			Outs: []pgcat.Out{{Name: "x", Type: "int4"}}},
		{Name: "foo_cols", Args: []string{"text"}, ArgNames: []string{"a"}, Ret: "text", Volatility: "i"},
		{Name: "poly", Args: []string{"anyelement"}, ArgNames: []string{"E"}, Ret: "anyelement", Volatility: "i", Strict: true},
		{Name: "varargs", Args: []string{"text", "any"}, ArgNames: []string{"rest", "rest"}, Ret: "int4", Volatility: "i", Variadic: true},
		{Name: "shadow", Args: []string{"text", "timestamptz"}, ArgNames: []string{"qlx", "time"}, Ret: "timestamptz", Volatility: "i", Strict: true},
	}}
	res, err := pgcat.Generate(l, "pgfn")
	if err != nil {
		t.Fatal(err)
	}
	var src strings.Builder
	for _, f := range res.Files {
		src.Write(f)
	}
	s := src.String()
	if !strings.Contains(s, "var FooCols =") {
		t.Error("Foo's columns var FooCols missing")
	}
	if !strings.Contains(s, "func FooColsText2(") {
		t.Error("foo_cols must be renumbered away from FooCols")
	}
	if strings.Contains(s, "func FooCols(") {
		t.Error("func FooCols collides with var FooCols")
	}
	if strings.Contains(s, "(E qlx.Operand") {
		t.Error("parameter E collides with type parameter E")
	}
	if !strings.Contains(s, "E_ qlx.Operand") {
		t.Error("renamed poly parameter E_ missing")
	}
	if strings.Contains(s, "rest qlx.Operand[string]") {
		t.Error("parameter rest collides with the generated variadic rest")
	}
	if strings.Contains(s, "(qlx qlx.Operand") || strings.Contains(s, " time qlx.Operand") {
		t.Error("parameter shadows the qlx package or an imported package used by the body")
	}
	if !strings.Contains(s, "qlx_ qlx.Operand") || !strings.Contains(s, "time_ qlx.Operand") {
		t.Error("renamed shadow parameters qlx_/time_ missing")
	}
}

// A ledger with no Versions at all merges to an empty ledger (the
// len(out.Versions)==0 guard, before any span arithmetic). An entry
// whose own range covers none of its ledger's versions is inconsistent
// input — an extraction or merged ledger never produces one — and is
// dropped rather than assigned an invented span.
func TestMergeVersionlessAndOutOfRangeEntries(t *testing.T) {
	m := pgcat.Merge(&pgcat.Ledger{Funcs: []pgcat.Fn{{Name: "x", Args: []string{}}}})
	if len(m.Versions) != 0 || len(m.Funcs) != 0 || len(m.Ops) != 0 || len(m.Casts) != 0 {
		t.Fatalf("versionless merge = %+v, want empty", m)
	}
	m2 := pgcat.Merge(&pgcat.Ledger{Versions: []int{16}, Funcs: []pgcat.Fn{{Name: "future", Args: []string{}, Since: 99}}})
	if len(m2.Funcs) != 0 {
		t.Fatalf("out-of-range entry: %+v, want it dropped", m2.Funcs)
	}
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// A function whose result, strictness or volatility changes between majors
// splits into one entry per attribute set (like record shapes), each with
// its own range, whatever order the ledgers are merged in — the change is
// not lost to the first-seen form. Generate tells the two apart by the
// usual version tag.
func TestMergeSplitsOnAttributeChanges(t *testing.T) {
	v16 := &pgcat.Ledger{Versions: []int{16}, Funcs: []pgcat.Fn{
		{Name: "abs", Kind: "f", Args: []string{"int4"}, Ret: "int4", Strict: true, Volatility: "i"},
		{Name: "morph", Kind: "f", Args: []string{"int4"}, Ret: "int4", Strict: true, Volatility: "i"},
	}}
	v18 := &pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{
		{Name: "abs", Kind: "f", Args: []string{"int4"}, Ret: "int8", Strict: false, Volatility: "s"},
		{Name: "morph", Kind: "f", Args: []string{"int4"}, Ret: "int4", Strict: true, Volatility: "i", Schema: "other"},
	}}
	for _, m := range []*pgcat.Ledger{pgcat.Merge(v16, v18), pgcat.Merge(v18, v16)} {
		if len(m.Funcs) != 4 {
			t.Fatalf("want 2 entries per function, got %d: %+v", len(m.Funcs), m.Funcs)
		}
		byRet := map[string]pgcat.Fn{}
		for _, f := range m.Funcs {
			if f.Name == "abs" {
				byRet[f.Ret] = f
			}
		}
		if got := byRet["int4"]; got.Since != 0 || got.Until != 18 || !got.Strict || got.Volatility != "i" {
			t.Errorf("int4 abs = %+v, want {0 18} strict immutable", got)
		}
		if got := byRet["int8"]; got.Since != 18 || got.Until != 0 || got.Strict || got.Volatility != "s" {
			t.Errorf("int8 abs = %+v, want {18 0} non-strict stable", got)
		}
		schemas := map[string]bool{}
		for _, f := range m.Funcs {
			if f.Name == "morph" {
				schemas[f.Schema] = true
			}
		}
		if len(schemas) != 2 {
			t.Errorf("morph split by schema = %v, want both schemas kept", schemas)
		}
	}
	// Generate names the split abs wrappers by version and types each by
	// its own result.
	m := pgcat.Merge(v16, v18)
	res, err := pgcat.Generate(m, "pgfn")
	if err != nil {
		t.Fatal(err)
	}
	var src strings.Builder
	for _, f := range res.Files {
		src.Write(f)
	}
	s := src.String()
	for _, want := range []string{
		"func AbsInt4UpTo17(",
		"func AbsInt4From18(",
		"FuncCallRange[int32](0, 18, \"pg_catalog\", \"abs\"",
		"FuncCallSince[qt.Null[int64]](18, \"pg_catalog\", \"abs\"", // non-strict in 18: result may be NULL
	} {
		if !strings.Contains(s, want) {
			t.Errorf("generated code lacks %q", want)
		}
	}
}

// Argument names and argument defaults are part of a function's identity
// for Merge: a signature whose parameter name (which Generate emits) or
// default count changes between majors splits into one entry per form.
func TestMergeSplitsOnArgNamesAndDefaults(t *testing.T) {
	v16 := &pgcat.Ledger{Versions: []int{16}, Funcs: []pgcat.Fn{
		{Name: "f", Kind: "f", Args: []string{"int4"}, ArgNames: []string{"x"}, Ret: "int4", Strict: true, Volatility: "i"},
		{Name: "g", Kind: "f", Args: []string{"int4"}, Ret: "int4", Strict: true, Volatility: "i"},
	}}
	v18 := &pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{
		{Name: "f", Kind: "f", Args: []string{"int4"}, ArgNames: []string{"y"}, Ret: "int4", Strict: true, Volatility: "i"},
		{Name: "g", Kind: "f", Args: []string{"int4"}, Ret: "int4", Strict: true, Volatility: "i", Defaults: 1},
	}}
	m := pgcat.Merge(v16, v18)
	if len(m.Funcs) != 4 {
		t.Fatalf("want 2 entries per function, got %d: %+v", len(m.Funcs), m.Funcs)
	}
	byName := map[string][]pgcat.Fn{}
	for _, f := range m.Funcs {
		byName[f.Name] = append(byName[f.Name], f)
	}
	// Normalize orders same-signature entries by mergeKey; ranges tell them apart.
	fRange := map[[2]int]string{}
	for _, f := range byName["f"] {
		fRange[[2]int{f.Since, f.Until}] = f.ArgNames[0]
	}
	if fRange[[2]int{0, 18}] != "x" || fRange[[2]int{18, 0}] != "y" {
		t.Errorf("f split by argument name = %v, want x in {0 18} and y in {18 0}", fRange)
	}
	gRange := map[[2]int]int{}
	for _, f := range byName["g"] {
		gRange[[2]int{f.Since, f.Until}] = f.Defaults
	}
	if gRange[[2]int{0, 18}] != 0 || gRange[[2]int{18, 0}] != 1 {
		t.Errorf("g split by defaults = %v, want 0 in {0 18} and 1 in {18 0}", gRange)
	}
}

// mergeKey encodes name, arguments and operator/cast parts separately, not
// via the joined Sig() string: parts containing the Sig() separator must
// not collide with a different splitting of the same joined string.
func TestMergeKeysEncodePartsSeparately(t *testing.T) {
	fnA := pgcat.Fn{Name: "f", Kind: "f", Args: []string{"a,b"}, Ret: "text", Volatility: "i"}
	fnB := pgcat.Fn{Name: "f", Kind: "f", Args: []string{"a", "b"}, Ret: "text", Volatility: "i"}
	if fnA.Sig() != fnB.Sig() {
		t.Fatalf("test premise: %q != %q", fnA.Sig(), fnB.Sig())
	}
	m := pgcat.Merge(
		&pgcat.Ledger{Versions: []int{16}, Funcs: []pgcat.Fn{fnA}},
		&pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{fnB}},
	)
	if len(m.Funcs) != 2 {
		t.Fatalf("fn (%q) and (%q) merged into %d entries: %+v", fnA.Sig(), fnB.Sig(), len(m.Funcs), m.Funcs)
	}

	opA := pgcat.Op{Name: "c", Left: "a b", Right: "d", Ret: "text", Proc: "p"}
	opB := pgcat.Op{Name: "b c", Left: "a", Right: "d", Ret: "text", Proc: "p"}
	if opA.Sig() != opB.Sig() {
		t.Fatalf("test premise: %q != %q", opA.Sig(), opB.Sig())
	}
	mo := pgcat.Merge(
		&pgcat.Ledger{Versions: []int{16}, Ops: []pgcat.Op{opA}},
		&pgcat.Ledger{Versions: []int{18}, Ops: []pgcat.Op{opB}},
	)
	if len(mo.Ops) != 2 {
		t.Fatalf("operators %q merged into %d entries: %+v", opA.Sig(), len(mo.Ops), mo.Ops)
	}

	castA := pgcat.Cast{From: "a->b", To: "c", Context: "e"}
	castB := pgcat.Cast{From: "a", To: "b->c", Context: "e"}
	if castA.Sig() != castB.Sig() {
		t.Fatalf("test premise: %q != %q", castA.Sig(), castB.Sig())
	}
	mc := pgcat.Merge(
		&pgcat.Ledger{Versions: []int{16}, Casts: []pgcat.Cast{castA}},
		&pgcat.Ledger{Versions: []int{18}, Casts: []pgcat.Cast{castB}},
	)
	if len(mc.Casts) != 2 {
		t.Fatalf("casts %q merged into %d entries: %+v", castA.Sig(), len(mc.Casts), mc.Casts)
	}
}

// shapeKey encodes its list counts as length-prefixed fields, so a count
// cannot merge into the next field's length: one argument of length 23 and
// twelve arguments (the first of length 3) stay different shapes in Diff.
func TestDiffShapeKeyCountsArePrefixedFields(t *testing.T) {
	a := pgcat.Fn{Name: "f", Kind: "f", Args: []string{strings.Repeat("x", 23)}, Ret: "int4", Volatility: "i"}
	argsB := []string{"xxx"}
	for len(argsB) < 12 {
		argsB = append(argsB, "")
	}
	b := pgcat.Fn{Name: "f", Kind: "f", Args: argsB, Ret: "int4", Volatility: "i"}
	got := pgcat.Diff(&pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{a}},
		&pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{b}})
	for _, want := range []string{"Functions added (1)", "Functions removed (1)"} {
		if !strings.Contains(got, want) {
			t.Fatalf("different argument counts collided, missing %q:\n%s", want, got)
		}
	}
}

// The committed pgcat.json merges to itself: the stricter merge identity
// (now including ArgNames and Defaults) must not split it — on the real
// ledger the entries whose ArgNames differ already differ in OUT columns,
// so they were already separate entries. (Normalize may order
// same-signature entries differently than an older mergeKey did; both
// sides here are marshaled with the current code, and the ledger on disk
// is kept in that normalized order.)
func TestMergeCurrentLedgerIsIdempotent(t *testing.T) {
	data, err := os.ReadFile("../../pgcat.json")
	if err != nil {
		t.Fatal(err)
	}
	orig, err := pgcat.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	want, err := orig.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	again, err := pgcat.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	merged := pgcat.Merge(again)
	got, err := merged.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("Merge(pgcat.json) differs from pgcat.json normalized:\n got %d bytes, want %d", len(got), len(want))
	}
	if len(merged.Funcs) != len(orig.Funcs) || len(merged.Ops) != len(orig.Ops) || len(merged.Casts) != len(orig.Casts) {
		t.Errorf("entry counts changed: funcs %d->%d ops %d->%d casts %d->%d", len(orig.Funcs), len(merged.Funcs), len(orig.Ops), len(merged.Ops), len(orig.Casts), len(merged.Casts))
	}
}

// Functions and operators in one area share a package, so their names are
// assigned jointly: a function op_plus_int4_int4 and the + operator on
// (int4, int4) would both be OpPlusInt4Int4 — the operator is renumbered
// instead of colliding. Parameters named after builtins the bodies call
// (append) or other predeclared identifiers are renamed out of the way.
func TestGenerateJointFuncOpNamesAndBuiltinParams(t *testing.T) {
	l := &pgcat.Ledger{Versions: []int{18}, Funcs: []pgcat.Fn{
		{Name: "op_plus_int4_int4", Kind: "f", Args: []string{"int4", "int4"}, ArgNames: []string{"a", "b"}, Ret: "int4", Strict: true, Volatility: "i"},
		{Name: "uses_builtins", Kind: "f", Args: []string{"text", "text", "text"}, ArgNames: []string{"append", "len", "copy"}, Ret: "text", Volatility: "v"},
		{Name: "collect", Kind: "f", Args: []string{"text", "any"}, ArgNames: []string{"append", "rest"}, Ret: "int4", Volatility: "i", Variadic: true},
	}, Ops: []pgcat.Op{
		{Name: "+", Left: "int4", Right: "int4", Ret: "int4", Proc: "int4pl"},
	}}
	res, err := pgcat.Generate(l, "pgfn")
	if err != nil {
		t.Fatal(err)
	}
	var src strings.Builder
	for _, f := range res.Files {
		src.Write(f)
	}
	s := src.String()
	if n := strings.Count(s, "func OpPlusInt4Int4("); n != 1 {
		t.Errorf("want exactly one func OpPlusInt4Int4, got %d:\n%s", n, s)
	}
	if !strings.Contains(s, "func OpPlusInt4Int42(") {
		t.Errorf("operator wrapper was not renumbered away from the function:\n%s", s)
	}
	for _, want := range []string{
		"append_ qlx.Operand[string]",
		"len_ qlx.Operand[string]",
		"copy_ qlx.Operand[string]",
		"append([]qlx.Value{",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("generated code lacks %q", want)
		}
	}
	for _, bad := range []string{"(append qlx.Operand", ", len qlx.Operand", ", copy qlx.Operand"} {
		if strings.Contains(s, bad) {
			t.Errorf("parameter shadows a builtin (%q):\n%s", bad, s)
		}
	}
}
