package qlx_test

import (
	"errors"
	"strings"
	"testing"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
)

type cloneIDSpace struct{}

func (cloneIDSpace) IDSpace() string { return "public.clone_users" }

type cloneID = qt.ID[cloneIDSpace]

// cloneIDHolder is a user struct carrying a qt ID in an exported field:
// domainErr must find it by recursing exported fields of non-qt structs.
type cloneIDHolder struct {
	ID   cloneID
	Note string
}

// cloneFakeID mimics the ID shape (an Int64 method) without being a qt ID:
// domainErr must never reject it.
type cloneFakeID struct{ N int64 }

func (f cloneFakeID) Int64() int64 { return f.N }

type cloneFakeHolder struct{ F cloneFakeID }

// cloneCycle is a self-referential user struct for cycle termination.
type cloneCycle struct{ Next *cloneCycle }

func renderErrClone(t *testing.T, st q.Statement) error {
	t.Helper()
	_, err := q.Render(testDialect, st)
	return err
}

func wantShapeClone(t *testing.T, st q.Statement) {
	t.Helper()
	if err := renderErrClone(t, st); !errors.Is(err, q.ErrShape) {
		t.Errorf("want ErrShape, got %v", err)
	}
}

func TestCloneArgCompositeValues(t *testing.T) {
	tref := q.TableRef{Schema: "public", Name: "t"}

	t.Run("Range bound mutation after Eq", func(t *testing.T) {
		lo, hi := int64(1), int64(10)
		rng := qt.Range[int64]{Lower: &lo, Upper: &hi, LowerInc: true}
		col := q.NewCol[qt.Range[int64]](tref, "rng")
		st := q.Select(col).From(tref).Where(col.Eq(rng))
		lo, hi = 999, 888
		args := renderArgs(t, st)
		got, ok := args[0].(qt.Range[int64])
		if !ok {
			t.Fatalf("arg is %T, want qt.Range[int64]", args[0])
		}
		if got.Lower == nil || *got.Lower != 1 || got.Upper == nil || *got.Upper != 10 {
			t.Errorf("Range bounds mutated after construction: %+v", got)
		}
		// Stmt.Args results must not alias the statement either.
		*got.Lower = 777
		args2 := renderArgs(t, st)
		if again := args2[0].(qt.Range[int64]); again.Lower == nil || *again.Lower != 1 {
			t.Errorf("Stmt.Args aliased Range bound: %+v", again)
		}
	})

	t.Run("Range bound mutation after Val", func(t *testing.T) {
		lo := int64(2)
		st := q.Select(q.Val(qt.Range[int64]{Lower: &lo})).From(tref)
		lo = 999
		args := renderArgs(t, st)
		got := args[0].(qt.Range[int64])
		if got.Lower == nil || *got.Lower != 2 {
			t.Errorf("Val Range bound mutated: %+v", got)
		}
	})

	t.Run("RawJSON bytes mutation", func(t *testing.T) {
		raw := qt.RawJSON{V: []byte(`{"a":1}`)}
		col := q.NewCol[qt.RawJSON](tref, "doc")
		st := q.Select(col).From(tref).Where(col.Eq(raw))
		raw.V[6] = '9'
		args := renderArgs(t, st)
		got := args[0].(qt.RawJSON)
		if string(got.V) != `{"a":1}` {
			t.Errorf("RawJSON bytes mutated after construction: %s", got.V)
		}
	})

	t.Run("Hstore map mutation", func(t *testing.T) {
		h := qt.Hstore{"a": qt.Some("1")}
		col := q.NewCol[qt.Hstore](tref, "attrs")
		st := q.Select(col).From(tref).Where(col.Eq(h))
		h["a"] = qt.Some("999")
		h["b"] = qt.Some("2")
		args := renderArgs(t, st)
		got := args[0].(qt.Hstore)
		if len(got) != 1 || got["a"].V != "1" {
			t.Errorf("Hstore mutated after construction: %v", got)
		}
	})

	t.Run("nested slice mutation", func(t *testing.T) {
		v := [][]int64{{1, 2}, {3}}
		st := q.Select(q.Val(v)).From(tref)
		v[0][0] = 999
		v[1] = []int64{888}
		args := renderArgs(t, st)
		got := args[0].([][]int64)
		if got[0][0] != 1 || got[1][0] != 3 {
			t.Errorf("nested slice mutated after Val: %v", got)
		}
	})

	t.Run("map value mutation", func(t *testing.T) {
		m := map[string][]int64{"a": {1}}
		st := q.Select(q.Val(m)).From(tref)
		m["a"][0] = 999
		m["b"] = []int64{2}
		args := renderArgs(t, st)
		got := args[0].(map[string][]int64)
		if len(got) != 1 || got["a"][0] != 1 {
			t.Errorf("map mutated after Val: %v", got)
		}
	})

	t.Run("pointer to slice mutation", func(t *testing.T) {
		s := []int64{1, 2}
		p := &s
		st := q.Select(q.Val(p)).From(tref)
		s[0] = 999
		args := renderArgs(t, st)
		got, ok := args[0].(*[]int64)
		if !ok {
			t.Fatalf("arg is %T, want *[]int64", args[0])
		}
		if (*got)[0] != 1 {
			t.Errorf("pointer-to-slice mutated after Val: %v", *got)
		}
	})

	t.Run("In slice of ranges", func(t *testing.T) {
		lo := int64(1)
		vals := []qt.Range[int64]{{Lower: &lo}}
		col := q.NewCol[qt.Range[int64]](tref, "rng")
		st := q.Select(col).From(tref).Where(col.In(vals...))
		lo = 999
		args := renderArgs(t, st)
		got := args[0].([]qt.Range[int64])
		if len(got) != 1 || got[0].Lower == nil || *got[0].Lower != 1 {
			t.Errorf("In Range bound mutated: %v", got)
		}
	})

	t.Run("Values1 element mutation", func(t *testing.T) {
		lo := int64(1)
		vt := q.Values1("v", q.NewField[qt.Range[int64]]("rng"), qt.Range[int64]{Lower: &lo})
		st := q.Select(q.Val[int64](1)).From(vt)
		lo = 999
		args := renderArgs(t, st)
		got, ok := args[1].(qt.Range[int64]) // args[0] is the SELECT Val(1)
		if !ok {
			t.Fatalf("Values1 arg is %T, want qt.Range[int64] (%v)", args[1], args)
		}
		if got.Lower == nil || *got.Lower != 1 {
			t.Errorf("Values1 element mutated after construction: %+v", got)
		}
	})

	t.Run("nil and empty preserved", func(t *testing.T) {
		var nilSlice []int64
		st := q.Select(q.Val(nilSlice)).From(tref)
		if got := renderArgs(t, st)[0]; got == nil || got.([]int64) != nil {
			t.Errorf("nil slice became %v (%T)", got, got)
		}
		empty := []int64{}
		st = q.Select(q.Val(empty)).From(tref)
		got := renderArgs(t, st)[0].([]int64)
		if got == nil || len(got) != 0 {
			t.Errorf("empty slice became %#v", got)
		}
	})
}

func TestIDDomainValidatedAtRender(t *testing.T) {
	tref := q.TableRef{Schema: "public", Name: "users"}
	idCol := q.NewCol[cloneID](tref, "id")
	nullIDCol := q.NewCol[qt.Null[cloneID]](tref, "parent_id")

	wantIDRange := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, qt.ErrIDRange) {
			t.Errorf("%s: want ErrIDRange, got %v", name, err)
		}
		if !errors.Is(err, q.ErrParams) {
			t.Errorf("%s: want ErrParams, got %v", name, err)
		}
	}

	wantIDRange("Eq(-1)", renderErrClone(t, q.Select(idCol).From(tref).Where(idCol.Eq(qt.IDOf[cloneIDSpace](-1)))))
	wantIDRange("To(1<<48)", renderErrClone(t, q.Update(tref).Set(idCol.To(qt.IDOf[cloneIDSpace](1<<48))).All()))
	wantIDRange("Null[ID] Some(-1)", renderErrClone(t, q.Select(nullIDCol).From(tref).Where(nullIDCol.Eq(qt.Some(qt.IDOf[cloneIDSpace](-1))))))
	wantIDRange("In slice with -1", renderErrClone(t, q.Select(idCol).From(tref).Where(idCol.In(qt.IDOf[cloneIDSpace](2), qt.IDOf[cloneIDSpace](-1)))))
	wantIDRange("Neg via Val", renderErrClone(t, q.Select(q.Val(qt.IDOf[cloneIDSpace](-2))).From(tref)))

	// Param bound through Stmt.Args.
	p := q.NewParam[cloneID]()
	st, err := q.Render(testDialect, q.Select(idCol).From(tref).Where(idCol.EqX(p)))
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Args(p.Bind(qt.IDOf[cloneIDSpace](-1)))
	wantIDRange("Param Bind(-1) via Args", err)
	_, err = st.Args(p.Bind(qt.IDOf[cloneIDSpace](1 << 48)))
	wantIDRange("Param Bind(1<<48) via Args", err)

	// Param bound through the shape cache (argsFrom on a cache hit).
	pn := q.NewParam[qt.Null[cloneID]]()
	stmt := q.Select(nullIDCol).From(tref).Where(nullIDCol.EqX(pn))
	cache := q.NewShapeCache(16)
	if _, _, err := cache.Resolve(testDialect, stmt, pn.Bind(qt.Some(qt.IDOf[cloneIDSpace](7)))); err != nil {
		t.Fatalf("valid Null[ID] bind rejected on cache miss: %v", err)
	}
	_, _, err = cache.Resolve(testDialect, stmt, pn.Bind(qt.Some(qt.IDOf[cloneIDSpace](-1))))
	wantIDRange("Null[ID] Param via Resolve hit", err)

	// Valid IDs, including 0, still render and unwrap to int64.
	for _, n := range []int64{0, 1, 42, (1 << 48) - 1} {
		args := renderArgs(t, q.Select(idCol).From(tref).Where(idCol.Eq(qt.IDOf[cloneIDSpace](n))))
		if args[0] != n {
			t.Errorf("valid ID %d rendered arg %#v", n, args[0])
		}
	}
	args, err := st.Args(p.Bind(qt.IDOf[cloneIDSpace](0)))
	if err != nil {
		t.Fatalf("IDOf(0) bind rejected: %v", err)
	}
	if args[0] != int64(0) {
		t.Errorf("IDOf(0) arg = %#v, want int64(0)", args[0])
	}
	args, err = st.Args(p.Bind(qt.IDOf[cloneIDSpace]((1 << 48) - 1)))
	if err != nil || args[0] != int64((1<<48)-1) {
		t.Errorf("max valid ID arg = %v, %v", args, err)
	}
	// A NULL Null[ID] renders as nil without complaining about its zero V.
	args = renderArgs(t, q.Select(nullIDCol).From(tref).Where(nullIDCol.EqX(q.Val(qt.None[cloneID]()))))
	_ = args
}

func TestMalformedWindowAndGroupingFail(t *testing.T) {
	wantShapeClone(t, q.Select(q.RowNumber().Over(q.Window().Rows(q.FrameBound{}, q.CurrentRow))).From(Users))
	wantShapeClone(t, q.Select(q.RowNumber().Over(q.Window().Rows(q.CurrentRow, q.FrameBound{}))).From(Users))
	wantShapeClone(t, q.Select(Users.ID).From(Users).GroupBy(q.Rollup()))
	wantShapeClone(t, q.Select(Users.ID).From(Users).GroupBy(q.Cube()))
	wantShapeClone(t, q.Select(Users.ID).From(Users).GroupBy(q.GroupingSets()))

	// An empty set inside GROUPING SETS is legal (the grand total).
	st, err := q.Render(testDialect, q.Select(Users.ID).From(Users).GroupBy(q.GroupingSets(q.SetOf(Users.ID), q.SetOf())))
	if err != nil {
		t.Fatalf("GROUPING SETS with empty set should render: %v", err)
	}
	if !strings.Contains(st.SQL, "GROUPING SETS") {
		t.Errorf("unexpected SQL: %s", st.SQL)
	}

	// NamedWindow with an empty name: Spec and Extend both fail; Window() stays legal.
	wantShapeClone(t, q.Select(q.Count(Users.ID).Over(q.NamedWindow{}.Spec())).From(Users))
	wantShapeClone(t, q.Select(q.Count(Users.ID).Over(q.NewWindow("", q.Window()).Spec())).From(Users))
	wantShapeClone(t, q.Select(q.RowNumber().Over(q.NamedWindow{}.Extend())).From(Users))
	wantShapeClone(t, q.Select(q.RowNumber().Over(q.NewWindow("", q.Window()).Extend().OrderBy(Users.ID.Asc()))).From(Users))

	st, err = q.Render(testDialect, q.Select(q.RowNumber().Over(q.Window())).From(Users))
	if err != nil {
		t.Fatalf("Window() OVER () should render: %v", err)
	}
	if !strings.Contains(st.SQL, "OVER ()") {
		t.Errorf("unexpected SQL: %s", st.SQL)
	}
}

func TestHavingTypedNilFailsAndZeroPredSkips(t *testing.T) {
	var nilPred *q.Pred
	var nilAgg *q.AggPred
	wantShapeClone(t, q.Select(Users.ID).From(Users).Having(nilPred))
	wantShapeClone(t, q.Select(Users.ID).From(Users).Having(nilAgg))

	// A zero Pred is absent: documented skip semantics, no HAVING clause.
	st, err := q.Render(testDialect, q.Select(Users.ID).From(Users).Having(q.Pred{}, q.AggPred{}))
	if err != nil {
		t.Fatalf("zero Pred HAVING should render: %v", err)
	}
	if strings.Contains(st.SQL, "HAVING") {
		t.Errorf("zero Pred should be skipped, got: %s", st.SQL)
	}
}

func TestMinNMaxNOverNullableColumn(t *testing.T) {
	st, err := q.Render(testDialect, q.Select(q.MinN(Users.Nickname).As("lo"), q.MaxN(Users.Nickname).As("hi")).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.SQL, `min("users"."nickname")`) || !strings.Contains(st.SQL, `max("users"."nickname")`) {
		t.Errorf("MinN/MaxN SQL: %s", st.SQL)
	}

	// Typed-nil operands fail with ErrShape instead of panicking.
	wantShapeClone(t, q.Select(q.MinN((*q.Expr[qt.Null[string]])(nil))).From(Users))
	wantShapeClone(t, q.Select(q.MaxN((*q.Expr[qt.Null[string]])(nil))).From(Users))
}

func TestIDDomainNestedContainers(t *testing.T) {
	tref := q.TableRef{Schema: "public", Name: "users"}
	bad := qt.IDOf[cloneIDSpace](-1)
	good := qt.IDOf[cloneIDSpace](7)
	badPtr, goodPtr := &bad, &good

	badRange := qt.Range[cloneID]{Lower: badPtr, LowerInc: true}
	goodRange := qt.Range[cloneID]{Lower: goodPtr, LowerInc: true}
	badUpper := qt.Range[cloneID]{Upper: badPtr}
	badJSONB := qt.JSONB[cloneID]{V: bad}
	goodJSONB := qt.JSONB[cloneID]{V: good}
	badJSONBSlice := qt.JSONB[[]cloneID]{V: []cloneID{good, bad}}
	goodJSONBSlice := qt.JSONB[[]cloneID]{V: []cloneID{good}}
	badMulti := qt.Multirange[cloneID]{{Lower: badPtr}}
	goodMulti := qt.Multirange[cloneID]{{Lower: goodPtr}}
	badNullRange := qt.Some(badRange)
	goodNullRange := qt.Some(goodRange)

	rangeCol := q.NewCol[qt.Range[cloneID]](tref, "rng")
	jsonbCol := q.NewCol[qt.JSONB[cloneID]](tref, "doc")
	jsonbSliceCol := q.NewCol[qt.JSONB[[]cloneID]](tref, "docs")
	multiCol := q.NewCol[qt.Multirange[cloneID]](tref, "rngs")
	nullRangeCol := q.NewCol[qt.Null[qt.Range[cloneID]]](tref, "rng")
	holderCol := q.NewCol[cloneIDHolder](tref, "holder")

	badCases := map[string]q.Statement{
		"Range[ID] Eq":         q.Select(rangeCol).From(tref).Where(rangeCol.Eq(badRange)),
		"Range[ID] Val":        q.Select(q.Val(badRange)).From(tref),
		"Range[ID] upper Eq":   q.Select(rangeCol).From(tref).Where(rangeCol.Eq(badUpper)),
		"JSONB[ID] Eq":         q.Select(jsonbCol).From(tref).Where(jsonbCol.Eq(badJSONB)),
		"JSONB[ID] Val":        q.Select(q.Val(badJSONB)).From(tref),
		"JSONB[[]ID] Eq":       q.Select(jsonbSliceCol).From(tref).Where(jsonbSliceCol.Eq(badJSONBSlice)),
		"JSONB[[]ID] Val":      q.Select(q.Val(badJSONBSlice)).From(tref),
		"Multirange[ID] Eq":    q.Select(multiCol).From(tref).Where(multiCol.Eq(badMulti)),
		"Multirange[ID] Val":   q.Select(q.Val(badMulti)).From(tref),
		"Null[Range[ID]] Eq":   q.Select(nullRangeCol).From(tref).Where(nullRangeCol.Eq(badNullRange)),
		"Null[Range[ID]] Val":  q.Select(q.Val(badNullRange)).From(tref),
		"user struct{ID} Val":  q.Select(q.Val(cloneIDHolder{ID: bad, Note: "x"})).From(tref),
		"user struct{ID} Eq":   q.Select(holderCol).From(tref).Where(holderCol.Eq(cloneIDHolder{ID: bad})),
		"*user struct{ID} Val": q.Select(q.Val(&cloneIDHolder{ID: bad})).From(tref),
		"map value ID Val":     q.Select(q.Val(map[string]cloneID{"a": bad})).From(tref),
		"map key ID Val":       q.Select(q.Val(map[cloneID]int64{bad: 1})).From(tref),
		"pointer to ID Val":    q.Select(q.Val(&bad)).From(tref),
		"slice of ID Val":      q.Select(q.Val([]cloneID{good, bad})).From(tref),
		"Opt[Range[ID]] Val":   q.Select(q.Val(qt.Of(badRange))).From(tref),
		"JSONB[Range[ID]] Val": q.Select(q.Val(qt.JSONB[qt.Range[cloneID]]{V: badRange})).From(tref),
	}
	for name, st := range badCases {
		err := renderErrClone(t, st)
		if !errors.Is(err, qt.ErrIDRange) {
			t.Errorf("%s: want ErrIDRange, got %v", name, err)
		}
		if !errors.Is(err, q.ErrParams) {
			t.Errorf("%s: want ErrParams, got %v", name, err)
		}
	}

	goodCases := map[string]q.Statement{
		"Range[ID] Eq":        q.Select(rangeCol).From(tref).Where(rangeCol.Eq(goodRange)),
		"Range[ID] Val":       q.Select(q.Val(goodRange)).From(tref),
		"JSONB[ID] Eq":        q.Select(jsonbCol).From(tref).Where(jsonbCol.Eq(goodJSONB)),
		"JSONB[[]ID] Val":     q.Select(q.Val(goodJSONBSlice)).From(tref),
		"Multirange[ID] Val":  q.Select(q.Val(goodMulti)).From(tref),
		"Null[Range[ID]] Eq":  q.Select(nullRangeCol).From(tref).Where(nullRangeCol.Eq(goodNullRange)),
		"user struct{ID} Val": q.Select(q.Val(cloneIDHolder{ID: good})).From(tref),
		// A NULL Null[Range[ID]] renders as nil, whatever the bound holds.
		"Null[Range[ID]] None with bad bound": q.Select(nullRangeCol).From(tref).Where(nullRangeCol.Eq(qt.Null[qt.Range[cloneID]]{V: badRange})),
		// An unset Opt[ID] renders as absent, whatever V holds.
		"Opt[ID] unset with bad V": q.Select(q.Val(qt.Opt[cloneID]{V: bad})).From(tref),
		// A user type with an Int64 method is not a qt ID (false-positive
		// gate), alone or nested in a user struct.
		"fake Int64 Val":       q.Select(q.Val(cloneFakeID{N: -999})).From(tref),
		"fake Int64 in struct": q.Select(q.Val(cloneFakeHolder{F: cloneFakeID{N: -1}})).From(tref),
		"fake Int64 ptr Val":   q.Select(q.Val(&cloneFakeID{N: -1})).From(tref),
	}
	for name, st := range goodCases {
		if err := renderErrClone(t, st); err != nil {
			t.Errorf("%s: valid value rejected: %v", name, err)
		}
	}

	// A bad ID nested in a container bound through a typed parameter is
	// also rejected (Stmt.Args and the shape-cache hit path).
	p := q.NewParam[qt.Range[cloneID]]()
	st, err := q.Render(testDialect, q.Select(rangeCol).From(tref).Where(rangeCol.EqX(p)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Args(p.Bind(badRange)); !errors.Is(err, qt.ErrIDRange) {
		t.Errorf("Range[ID] Param Bind(bad): want ErrIDRange, got %v", err)
	}
	if _, err := st.Args(p.Bind(goodRange)); err != nil {
		t.Errorf("Range[ID] Param Bind(good): rejected: %v", err)
	}
}

func TestDomainErrCyclicArgumentsTerminate(t *testing.T) {
	tref := q.TableRef{Schema: "public", Name: "t"}

	wantTooDeep := func(name string, st q.Statement) {
		t.Helper()
		err := renderErrClone(t, st)
		if !errors.Is(err, q.ErrParams) {
			t.Errorf("%s: want ErrParams (too deep/cyclic), got %v", name, err)
		}
		if err != nil && !strings.Contains(err.Error(), "too deep") {
			t.Errorf("%s: want too-deep/cyclic error, got %v", name, err)
		}
	}

	// Pointer/interface cycle through any.
	var v any
	v = &v
	wantTooDeep("pointer/interface cycle Val", q.Select(q.Val(v)).From(tref))

	// Self-referential map through a pointer held in an interface value.
	m := map[string]any{}
	m["self"] = &m
	wantTooDeep("self map via pointer Val", q.Select(q.Val(m)).From(tref))

	// Self-referential map directly through an interface value.
	m2 := map[string]any{}
	m2["self"] = m2
	wantTooDeep("self map Val", q.Select(q.Val(m2)).From(tref))

	// Self-referential slice through a pointer held in an interface value.
	s := []any{nil}
	s[0] = &s
	wantTooDeep("self slice via pointer Val", q.Select(q.Val(s)).From(tref))

	// Self-referential user struct (struct-field + pointer hops).
	c := &cloneCycle{}
	c.Next = c
	wantTooDeep("self struct Val", q.Select(q.Val(c)).From(tref))
}

func TestCloneArgDeepNestedJSONB(t *testing.T) {
	tref := q.TableRef{Schema: "public", Name: "t"}

	// Ten wrapper maps around the innermost map: through a JSONB[any] each
	// level costs several hops (struct field, interface, map value), which
	// exhausted the old depth-8 snapshot and let later mutation leak.
	inner := map[string]any{"leaf": int64(1)}
	var cur any = inner
	for i := 0; i < 10; i++ {
		cur = map[string]any{"next": cur}
	}
	st := q.Select(q.Val(qt.JSONB[any]{V: cur})).From(tref)

	inner["leaf"] = int64(999)
	inner["extra"] = int64(2)

	args := renderArgs(t, st)
	got, ok := args[0].(qt.JSONB[any])
	if !ok {
		t.Fatalf("arg is %T, want qt.JSONB[any]", args[0])
	}
	node := got.V
	for i := 0; i < 10; i++ {
		m, ok := node.(map[string]any)
		if !ok {
			t.Fatalf("level %d: got %T, want map[string]any", i, node)
		}
		node = m["next"]
	}
	leaf, ok := node.(map[string]any)
	if !ok {
		t.Fatalf("innermost is %T, want map[string]any", node)
	}
	if leaf["leaf"] != int64(1) {
		t.Errorf("10-level nested map mutated after Val construction: leaf=%v", leaf["leaf"])
	}
	if _, leaked := leaf["extra"]; leaked {
		t.Errorf("10-level nested map gained a key after Val construction: %v", leaf)
	}

	// A cyclic pointer value terminates in construction (clone truncates
	// at the depth bound) and in render (domainErr reports the cycle):
	// no hang, no panic. Covered with an ErrParams assertion in
	// TestDomainErrCyclicArgumentsTerminate.
	var v any
	v = &v
	st = q.Select(q.Val(v)).From(tref)
	if err := renderErrClone(t, st); !errors.Is(err, q.ErrParams) {
		t.Errorf("cyclic pointer: want ErrParams, got %v", err)
	}
}
