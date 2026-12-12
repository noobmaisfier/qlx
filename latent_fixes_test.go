package qlx_test

import (
	"errors"
	"strings"
	"testing"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
)

var testDialect = q.Dialect{Version: q.PG19}

// wantShape renders st and reports whether it failed with ErrShape.
func wantShape(t *testing.T, st q.Statement) {
	t.Helper()
	_, err := q.Render(testDialect, st)
	if !errors.Is(err, q.ErrShape) {
		t.Errorf("want ErrShape, got %v", err)
	}
}

func TestEmptyExpressionsFailInsteadOfPanicking(t *testing.T) {
	wantShape(t, q.Select(q.Expr[int64]{}).From(Users))
	wantShape(t, q.Select(q.Expr[int64]{}.As("x")).From(Users))
	wantShape(t, q.InsertInto(Users).DefaultValues().Returning(q.Expr[int64]{}))
}

func TestCallWithEmptyArgumentsFails(t *testing.T) {
	p := q.Procedure{Name: "p"}
	wantShape(t, q.Call(p, nil))
	wantShape(t, q.Call(p, q.Expr[int64]{}))
	wantShape(t, q.Call(p, q.Named[int64]{}))
}

func TestWindowFunctionsWithEmptyOperandsFail(t *testing.T) {
	w := q.Window()
	empty := q.Expr[int64]{}
	cases := map[string]q.Statement{
		"lag":         q.Select(q.Lag(empty).Over(w)).From(Users),
		"lag by":      q.Select(q.LagBy(empty, 1).Over(w)).From(Users),
		"lag default": q.Select(q.LagDefault(empty, 1, 0).Over(w)).From(Users),
		"lead":        q.Select(q.Lead(empty).Over(w)).From(Users),
		"first value": q.Select(q.FirstValue(empty).Over(w)).From(Users),
		"last value":  q.Select(q.LastValue(empty).Over(w)).From(Users),
		"nth value":   q.Select(q.NthValue(empty, 2).Over(w)).From(Users),
	}
	for name, st := range cases {
		t.Run(name, func(t *testing.T) { wantShape(t, st) })
	}
}

func TestZeroCommandFails(t *testing.T) {
	wantShape(t, q.Command{})
}

func TestJSONPathUnsupportedLiteralsReturnErrParams(t *testing.T) {
	type myString string
	cases := map[string]any{
		"struct": struct{}{},
		"slice":  []int{1},
		"func":   func() {},
	}
	for name, v := range cases {
		t.Run(name, func(t *testing.T) {
			c := q.Root().Eq(v)
			if err := conditionErr(c); !errors.Is(err, q.ErrParams) {
				t.Errorf("want ErrParams, got %v", err)
			}
		})
	}
	// Supported literals, including named types with a supported underlying
	// kind, render (they used to panic).
	for name, v := range map[string]any{
		"int": 1, "int8": int8(1), "int16": int16(1), "int64": int64(1),
		"uint": uint(1), "uint8": uint8(1), "float32": float32(1.5), "float64": 1.5,
		"string": "x", "bool": true, "nil": nil,
		"named string": myString("x"), "named int": myInt(3),
	} {
		t.Run("ok/"+name, func(t *testing.T) {
			if err := conditionErr(q.Root().Eq(v)); err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}

type myInt int

// conditionErr renders a JSONPath filter condition and returns its error, if any.
func conditionErr(c q.PathCond) error {
	doc := q.NewParam[qt.RawJSON]()
	path := q.Root().Filter(c)
	_, err := q.Render(testDialect, q.Select(Users.ID).From(Users).Where(q.JSONExists(doc, path).Pred()))
	return err
}

func TestBuilderSlicesAreImmutable(t *testing.T) {
	vals := []int64{1, 2}
	p := Users.ID.In(vals...)
	vals[0] = 999
	st, err := q.Render(testDialect, q.Select(Users.ID).From(Users).Where(p))
	if err != nil {
		t.Fatal(err)
	}
	args, err := st.Args()
	if err != nil {
		t.Fatal(err)
	}
	if got := args[0].([]int64); got[0] != 1 {
		t.Errorf("In aliased the caller's slice: %v", got)
	}

	vals2 := []int64{1, 2}
	p2 := Users.ID.NotAll(vals2)
	vals2[0] = 999
	st, err = q.Render(testDialect, q.Select(Users.ID).From(Users).Where(p2))
	if err != nil {
		t.Fatal(err)
	}
	args, err = st.Args()
	if err != nil {
		t.Fatal(err)
	}
	if got := args[0].([]int64); got[0] != 1 {
		t.Errorf("NotAll aliased the caller's slice: %v", got)
	}

	vals3 := []int64{1, 2}
	p3 := Users.ID.Any(vals3)
	vals3[0] = 999
	_, err = q.Render(testDialect, q.Select(Users.ID).From(Users).Where(p3))
	if err != nil {
		t.Fatal(err)
	}

	// Stmt.Args returns copies: mutating them must not change the statement.
	st, err = q.Render(testDialect, q.Select(Users.ID).From(Users).Where(Users.ID.In(1, 2)))
	if err != nil {
		t.Fatal(err)
	}
	a1, err := st.Args()
	if err != nil {
		t.Fatal(err)
	}
	a1[0].([]int64)[0] = 999
	a2, err := st.Args()
	if err != nil {
		t.Fatal(err)
	}
	if got := a2[0].([]int64); got[0] != 1 {
		t.Errorf("Stmt.Args exposed the statement's slice: %v", got)
	}
}

func TestJSONObjectAndXMLForestCloneArguments(t *testing.T) {
	pairs := []q.JSONPair{
		q.JSONKV(Users.Email, Users.ID),
		q.JSONKV(Users.Email, Users.Balance),
	}
	obj := q.JSONObject(pairs...)
	pairs[0] = q.JSONKV(Users.Email, Users.CreatedAt)

	st, err := q.Render(testDialect, q.Select(obj.Expr()).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.SQL, `"users"."id"`) {
		t.Errorf("JSONObject aliased the caller's pairs: %s", st.SQL)
	}

	members := []q.XMLAttr{
		q.XMLAttribute("a", Users.ID),
		q.XMLAttribute("b", Users.Email),
	}
	f := q.XMLForest(members...)
	members[0] = q.XMLAttribute("a", Users.CreatedAt)

	st, err = q.Render(testDialect, q.Select(f).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.SQL, `"users"."id"`) {
		t.Errorf("XMLForest aliased the caller's members: %s", st.SQL)
	}
}

// FingerprintKey stays plain for ordinary names but must keep
// dot-containing quoted names distinct: "a.b"."c" and "a"."b.c" are
// different relations and must not share a map key.
func TestFingerprintKeyIsInjective(t *testing.T) {
	if got, want := q.FingerprintKey("public", "users"), "public.users"; got != want {
		t.Errorf("plain key = %q, want %q", got, want)
	}
	seen := map[string]string{}
	for _, p := range [][2]string{{"a.b", "c"}, {"a", "b.c"}, {"a.b.c", "d"}, {"a", "b"}, {"1:x", "y"}, {"x", "1:y"}} {
		k := q.FingerprintKey(p[0], p[1])
		if prev, dup := seen[k]; dup {
			t.Errorf("key %q for %v collides with %s", k, p, prev)
		}
		seen[k] = p[0] + "/" + p[1]
	}
	if got := q.FingerprintKey("a.b", "c"); got != "3:a.b.1:c" {
		t.Errorf("dotted key = %q, want 3:a.b.1:c", got)
	}
}

func TestSchemaCheckDoesNotSortCallerSlice(t *testing.T) {
	spec := q.SchemaSpec{Fingerprints: map[string]string{"public.b": "x", "public.a": "x"}}
	tables := []string{"public.b", "public.a"}
	_ = spec.Check(map[string]string{"public.a": "x", "public.b": "x"}, tables...)
	if tables[0] != "public.b" || tables[1] != "public.a" {
		t.Errorf("Check reordered the caller's slice: %v", tables)
	}
}
