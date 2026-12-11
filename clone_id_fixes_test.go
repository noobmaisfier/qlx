package qlx_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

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

// The types below exercise cloneArg's exported-graph deep clone for
// user (non-qt) structs. Clone-level topology for cycles and for graphs
// deeper than domainErr's render bound is asserted directly against
// cloneArg in clone_deep_internal_test.go (package qlx); here the same
// guarantees are observed through rendered statement arguments.

type cloneHolder struct {
	V    []int64
	M    map[string]int64
	P    *int64
	Name string
}

type cloneSharedHolder struct{ A, B []int64 }

type cloneTwoPtrs struct{ P, Q *int64 }

type clonePtrHolder struct {
	P    *int64
	Name string
}

type cloneEmbedInner struct{ V []int64 }

type cloneEmbedOuter struct {
	cloneEmbedInner
	W    []int64
	Name string
}

// CloneEmbedExportedInner is exported so that embedding it produces an
// exported (hence cloned) field; embedding cloneEmbedInner above does not.
type CloneEmbedExportedInner struct{ V []int64 }

type cloneEmbedExportedOuter struct {
	CloneEmbedExportedInner
	W []int64
}

type cloneTimeHolder struct {
	T time.Time
	V []int64
}

type cloneFuncHolder struct {
	F  func() int64
	Ch chan int64
	V  []int64
}

// cloneSecretHolder's secret field is unexported on purpose: cloneArg
// clones only the exported graph (see its doc comment).
type cloneSecretHolder struct {
	V      []int64
	secret []int64
}

type cloneNilEmptyHolder struct {
	VS []int64
	ES []int64
	VM map[string]int64
	EM map[string]int64
	P  *int64
}

type cloneInt64s []int64

type cloneInt64Map map[string]int64

type cloneAnyHolder struct{ V any }

func TestCloneArgExportedGraph(t *testing.T) {
	tref := q.TableRef{Schema: "public", Name: "t"}

	t.Run("user struct probe Holder{V} via Val", func(t *testing.T) {
		n := int64(7)
		holder := cloneHolder{V: []int64{1, 2}, M: map[string]int64{"a": 1}, P: &n, Name: "x"}
		st := q.Select(q.Val(holder)).From(tref)
		holder.V[0] = 999
		holder.M["a"] = 999
		holder.M["b"] = 2
		n = 999
		got := renderArgs(t, st)[0].(cloneHolder)
		if len(got.V) != 2 || got.V[0] != 1 || got.V[1] != 2 {
			t.Errorf("user struct slice field mutated after Val: %v", got.V)
		}
		if len(got.M) != 1 || got.M["a"] != 1 {
			t.Errorf("user struct map field mutated after Val: %v", got.M)
		}
		if got.P == nil || *got.P != 7 || got.P == &n {
			t.Errorf("user struct pointer field mutated/aliased after Val: %v", got.P)
		}
		if got.Name != "x" {
			t.Errorf("user struct scalar field changed: %q", got.Name)
		}
		// Stmt.Args results must not alias the statement either.
		got.V[0] = 777
		*got.P = 777
		again := renderArgs(t, st)[0].(cloneHolder)
		if again.V[0] != 1 || again.P == nil || *again.P != 7 {
			t.Errorf("Stmt.Args aliased user struct arg: %v %v", again.V, again.P)
		}
	})

	t.Run("user struct pointer field via Eq", func(t *testing.T) {
		n := int64(3)
		col := q.NewCol[clonePtrHolder](tref, "h")
		st := q.Select(col).From(tref).Where(col.Eq(clonePtrHolder{P: &n, Name: "y"}))
		n = 999
		got := renderArgs(t, st)[0].(clonePtrHolder)
		if got.P == nil || *got.P != 3 || got.P == &n {
			t.Errorf("Eq user struct pointer mutated/aliased: %v", got.P)
		}
	})

	t.Run("In slice of user structs", func(t *testing.T) {
		col := q.NewCol[cloneHolder](tref, "h")
		vals := []cloneHolder{{V: []int64{1}, M: map[string]int64{"a": 1}}}
		st := q.Select(col).From(tref).Where(col.In(vals...))
		vals[0].V[0] = 999
		vals[0].M["a"] = 999
		got := renderArgs(t, st)[0].([]cloneHolder)
		if len(got) != 1 || got[0].V[0] != 1 || got[0].M["a"] != 1 {
			t.Errorf("In slice element struct mutated after construction: %+v", got)
		}
	})

	t.Run("array of user structs", func(t *testing.T) {
		arr := [2]cloneHolder{{V: []int64{1}}, {V: []int64{2}}}
		st := q.Select(q.Val(arr)).From(tref)
		arr[0].V[0] = 999
		arr[1].V[0] = 888
		got := renderArgs(t, st)[0].([2]cloneHolder)
		if got[0].V[0] != 1 || got[1].V[0] != 2 {
			t.Errorf("array of user structs mutated after Val: %+v", got)
		}
	})

	t.Run("shared slice fields alias one clone", func(t *testing.T) {
		shared := []int64{1, 2}
		st := q.Select(q.Val(cloneSharedHolder{A: shared, B: shared})).From(tref)
		shared[0] = 999
		got := renderArgs(t, st)[0].(cloneSharedHolder)
		if got.A[0] != 1 || got.B[0] != 1 {
			t.Errorf("shared slice mutated after Val: A=%v B=%v", got.A, got.B)
		}
		if &got.A[0] != &got.B[0] {
			t.Errorf("clone split one shared slice into two: A=%v B=%v", got.A, got.B)
		}
		got.A[0] = 42
		if got.B[0] != 42 {
			t.Errorf("cloned fields no longer alias each other: B=%v", got.B)
		}

		n := int64(5)
		st = q.Select(q.Val(cloneTwoPtrs{P: &n, Q: &n})).From(tref)
		n = 999
		got2 := renderArgs(t, st)[0].(cloneTwoPtrs)
		if got2.P == nil || got2.P != got2.Q || got2.P == &n || *got2.P != 5 {
			t.Errorf("shared pointer fields not preserved as one clone: %v %v", got2.P, got2.Q)
		}
	})

	t.Run("100-deep JSONB construction terminates and render stays bounded", func(t *testing.T) {
		// The construction-time clone (Val) is memoised and handles 100
		// levels; render then rejects the graph under domainErr's own
		// 64-hop bound (ErrParams), as before. The cloned leaf itself is
		// asserted unchanged in the internal clone test.
		inner := map[string]any{"leaf": int64(1)}
		var cur any = inner
		for i := 0; i < 100; i++ {
			cur = map[string]any{"next": cur}
		}
		st := q.Select(q.Val(qt.JSONB[any]{V: cur})).From(tref)
		inner["leaf"] = int64(999)
		err := renderErrClone(t, st)
		if !errors.Is(err, q.ErrParams) || !strings.Contains(err.Error(), "too deep") {
			t.Errorf("100-deep render: want ErrParams too deep, got %v", err)
		}
	})

	t.Run("cyclic user struct construction terminates and render rejects", func(t *testing.T) {
		c := &cloneCycle{}
		c.Next = c
		st := q.Select(q.Val(c)).From(tref) // must not hang in the construction clone
		if err := renderErrClone(t, st); !errors.Is(err, q.ErrParams) {
			t.Errorf("cyclic struct render: want ErrParams, got %v", err)
		}
	})

	t.Run("time.Time unchanged and time slice protected", func(t *testing.T) {
		tm := time.Date(2024, 2, 29, 12, 30, 0, 0, time.UTC)
		st := q.Select(q.Val(cloneTimeHolder{T: tm, V: []int64{1}})).From(tref)
		got := renderArgs(t, st)[0].(cloneTimeHolder)
		if !got.T.Equal(tm) || got.V[0] != 1 {
			t.Errorf("time holder changed: %v %v", got.T, got.V)
		}
		holder := cloneTimeHolder{T: tm, V: []int64{1}}
		st = q.Select(q.Val(holder)).From(tref)
		holder.V[0] = 999
		if got = renderArgs(t, st)[0].(cloneTimeHolder); got.V[0] != 1 || !got.T.Equal(tm) {
			t.Errorf("time holder slice mutated: %+v", got)
		}

		times := []time.Time{tm, tm.Add(time.Hour)}
		st = q.Select(q.Val(times)).From(tref)
		times[0] = tm.Add(24 * time.Hour)
		gotTimes := renderArgs(t, st)[0].([]time.Time)
		if !gotTimes[0].Equal(tm) || !gotTimes[1].Equal(tm.Add(time.Hour)) {
			t.Errorf("[]time.Time mutated after Val: %v", gotTimes)
		}

		// qt.Date unwraps via QLXArg to its time.Time instant: the
		// unexported-only struct itself is shallow-copied unchanged.
		d := qt.DateOf(2024, 2, 29)
		st = q.Select(q.Val(d)).From(tref)
		dateArgs := renderArgs(t, st)
		if gotTime, ok := dateArgs[0].(time.Time); !ok || !gotTime.Equal(d.Time()) {
			t.Errorf("qt.Date arg changed: %#v", dateArgs[0])
		}
	})

	t.Run("func and chan fields shared as-is", func(t *testing.T) {
		fn := func() int64 { return 42 }
		ch := make(chan int64, 1)
		st := q.Select(q.Val(cloneFuncHolder{F: fn, Ch: ch, V: []int64{1}})).From(tref)
		got := renderArgs(t, st)[0].(cloneFuncHolder)
		if got.Ch != ch {
			t.Errorf("chan field not shared as-is")
		}
		if reflect.ValueOf(got.F).Pointer() != reflect.ValueOf(fn).Pointer() || got.F() != 42 {
			t.Errorf("func field not shared as-is")
		}
		if got.V[0] != 1 {
			t.Errorf("slice field changed: %v", got.V)
		}
	})

	t.Run("embedded unexported struct skipped, embedded exported cloned", func(t *testing.T) {
		outer := cloneEmbedOuter{cloneEmbedInner: cloneEmbedInner{V: []int64{7}}, W: []int64{1}, Name: "n"}
		st := q.Select(q.Val(outer)).From(tref)
		outer.W[0] = 999
		outer.cloneEmbedInner.V[0] = 999
		got := renderArgs(t, st)[0].(cloneEmbedOuter)
		if got.W[0] != 1 || got.Name != "n" {
			t.Errorf("exported fields of embedded-outer mutated: %+v", got)
		}
		// Documented: the embedded unexported field itself is unexported,
		// so it is not traversed and its slice stays shallow-shared.
		if got.cloneEmbedInner.V[0] != 999 {
			t.Errorf("embedded unexported slice unexpectedly cloned: %v", got.cloneEmbedInner.V)
		}

		expOuter := cloneEmbedExportedOuter{CloneEmbedExportedInner: CloneEmbedExportedInner{V: []int64{7}}, W: []int64{1}}
		st = q.Select(q.Val(expOuter)).From(tref)
		expOuter.CloneEmbedExportedInner.V[0] = 999
		expOuter.W[0] = 999
		gotExp := renderArgs(t, st)[0].(cloneEmbedExportedOuter)
		if gotExp.CloneEmbedExportedInner.V[0] != 7 || gotExp.W[0] != 1 {
			t.Errorf("embedded exported struct fields mutated after Val: %+v", gotExp)
		}
	})

	t.Run("unexported field stays shallow-shared (exported-graph scope)", func(t *testing.T) {
		holder := cloneSecretHolder{V: []int64{1}, secret: []int64{2}}
		st := q.Select(q.Val(holder)).From(tref)
		holder.V[0] = 999
		holder.secret[0] = 999
		got := renderArgs(t, st)[0].(cloneSecretHolder)
		if got.V[0] != 1 {
			t.Errorf("exported field mutated after Val: %v", got.V)
		}
		if got.secret[0] != 999 {
			t.Errorf("unexported field unexpectedly cloned (want documented shallow share): %v", got.secret)
		}
	})

	t.Run("nil and empty preserved, named types kept", func(t *testing.T) {
		st := q.Select(q.Val(cloneNilEmptyHolder{ES: []int64{}, EM: map[string]int64{}})).From(tref)
		got := renderArgs(t, st)[0].(cloneNilEmptyHolder)
		if got.VS != nil || got.ES == nil || len(got.ES) != 0 {
			t.Errorf("slice nil/empty not preserved: VS=%#v ES=%#v", got.VS, got.ES)
		}
		if got.VM != nil || got.EM == nil || len(got.EM) != 0 {
			t.Errorf("map nil/empty not preserved: VM=%#v EM=%#v", got.VM, got.EM)
		}
		if got.P != nil {
			t.Errorf("nil pointer field became %v", got.P)
		}

		ns := cloneInt64s{1, 2}
		st = q.Select(q.Val(ns)).From(tref)
		ns[0] = 999
		nsArg := renderArgs(t, st)[0]
		if gotNS, ok := nsArg.(cloneInt64s); !ok || gotNS[0] != 1 {
			t.Errorf("named slice type/clone lost: %T %v", nsArg, nsArg)
		}
		nm := cloneInt64Map{"a": 1}
		st = q.Select(q.Val(nm)).From(tref)
		nm["a"] = 999
		nmArg := renderArgs(t, st)[0]
		if gotNM, ok := nmArg.(cloneInt64Map); !ok || gotNM["a"] != 1 {
			t.Errorf("named map type/clone lost: %T %v", nmArg, nmArg)
		}
	})

	t.Run("map of user structs and interface-held user struct", func(t *testing.T) {
		// A struct reached as a (non-addressable) map value, and one
		// reached through an interface's dynamic value, must clone
		// without reflect panics and snapshot their exported fields.
		m := map[string]cloneHolder{"a": {V: []int64{1}}}
		st := q.Select(q.Val(m)).From(tref)
		m["a"].V[0] = 999
		m["b"] = cloneHolder{V: []int64{2}}
		gotM := renderArgs(t, st)[0].(map[string]cloneHolder)
		if len(gotM) != 1 || gotM["a"].V[0] != 1 {
			t.Errorf("map of user structs mutated after Val: %+v", gotM)
		}

		slice := []int64{1}
		holder := cloneAnyHolder{V: cloneHolder{V: slice}}
		st = q.Select(q.Val(holder)).From(tref)
		slice[0] = 999
		gotAny := renderArgs(t, st)[0].(cloneAnyHolder)
		if inner, ok := gotAny.V.(cloneHolder); !ok || inner.V[0] != 1 {
			t.Errorf("interface-held user struct mutated after Val: %T %+v", gotAny.V, gotAny.V)
		}
	})

	t.Run("map pointer keys cloned", func(t *testing.T) {
		k := int64(7)
		m := map[*int64]string{&k: "x"}
		st := q.Select(q.Val(m)).From(tref)
		k = 999
		got := renderArgs(t, st)[0].(map[*int64]string)
		if len(got) != 1 {
			t.Fatalf("cloned pointer-key map len = %d, want 1", len(got))
		}
		for key, val := range got {
			if key == &k || key == nil || *key != 7 || val != "x" {
				t.Errorf("cloned pointer key = %v (%q), want a fresh pointer to 7", key, val)
			}
		}
	})
}
