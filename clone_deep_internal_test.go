package qlx

import (
	"reflect"
	"testing"
	"time"

	"github.com/noobmaisfier/qlx/qt"
)

// Direct cloneArg tests for the exported-graph deep clone: cycle
// topology and graphs deeper than domainErr's 64-hop render bound are
// only observable here, because builder.arg rejects such graphs with
// ErrParams (domainErr runs first) before any argument is rendered.

type cloneDeepHolder struct {
	V    []int64
	M    map[string]int64
	P    *int64
	Name string
}

type cloneDeepNode struct {
	V    int64
	Next *cloneDeepNode
}

type cloneDeepShared struct {
	A, B []int64
	MA   map[string]int64
	MB   map[string]int64
	PA   *int64
	PB   *int64
}

type cloneDeepKeyMaps struct {
	A map[*int64]int64
	B map[*int64]int64
}

type cloneDeepEmbedInner struct{ V []int64 }

type cloneDeepEmbedOuter struct {
	cloneDeepEmbedInner
	W []int64
}

type cloneDeepSecret struct {
	V      []int64
	secret []int64
}

type cloneDeepFunc struct {
	F  func() int64
	Ch chan int64
	V  []int64
}

type cloneDeepTimeHolder struct {
	T time.Time
	V []int64
}

type cloneDeepInts []int64

func TestCloneArgDeepUserStruct(t *testing.T) {
	n := int64(7)
	holder := cloneDeepHolder{V: []int64{1, 2}, M: map[string]int64{"a": 1}, P: &n, Name: "x"}
	cp := cloneArg(holder).(cloneDeepHolder)
	holder.V[0] = 999
	holder.M["a"] = 999
	holder.M["b"] = 2
	n = 999
	if len(cp.V) != 2 || cp.V[0] != 1 || cp.V[1] != 2 {
		t.Errorf("cloned slice field mutated: %v", cp.V)
	}
	if len(cp.M) != 1 || cp.M["a"] != 1 {
		t.Errorf("cloned map field mutated: %v", cp.M)
	}
	if cp.P == nil || *cp.P != 7 || cp.P == &n {
		t.Errorf("cloned pointer field mutated/aliased: %v", cp.P)
	}
	if cp.Name != "x" {
		t.Errorf("scalar field changed: %q", cp.Name)
	}
}

func TestCloneArgDeepCycleTopology(t *testing.T) {
	// Self-cycle.
	c := &cloneDeepNode{V: 1}
	c.Next = c
	cp := cloneArg(c).(*cloneDeepNode)
	c.V = 999
	if cp == c {
		t.Fatalf("clone aliases the original cyclic node")
	}
	if cp.Next != cp {
		t.Errorf("clone self-pointer does not point at the clone: cp=%p cp.Next=%p", cp, cp.Next)
	}
	if cp.V != 1 {
		t.Errorf("cyclic pointee mutated in clone: V=%d", cp.V)
	}

	// Two-node cycle a -> b -> a.
	a := &cloneDeepNode{V: 1}
	b := &cloneDeepNode{V: 2}
	a.Next = b
	b.Next = a
	cpa := cloneArg(a).(*cloneDeepNode)
	a.V, b.V = 999, 888
	if cpa.Next == nil || cpa.Next.Next != cpa {
		t.Fatalf("two-node cycle topology lost: cpa=%p next=%p", cpa, cpa.Next)
	}
	if cpa.V != 1 || cpa.Next.V != 2 {
		t.Errorf("two-node cycle values mutated in clone: %d -> %d", cpa.V, cpa.Next.V)
	}
	if cpa.Next == b {
		t.Errorf("clone cycle aliases original node b")
	}
}

func TestCloneArgDeepSharedSubgraphs(t *testing.T) {
	sharedSlice := []int64{1, 2}
	sharedMap := map[string]int64{"a": 1}
	n := int64(5)
	holder := cloneDeepShared{A: sharedSlice, B: sharedSlice, MA: sharedMap, MB: sharedMap, PA: &n, PB: &n}
	cp := cloneArg(holder).(cloneDeepShared)
	sharedSlice[0] = 999
	sharedMap["a"] = 999
	n = 999
	if cp.A[0] != 1 || cp.MA["a"] != 1 || cp.PA == nil || *cp.PA != 5 {
		t.Errorf("shared subgraphs mutated in clone: %v %v %v", cp.A, cp.MA, cp.PA)
	}
	if &cp.A[0] != &cp.B[0] {
		t.Errorf("clone split a shared slice into two")
	}
	if reflect.ValueOf(cp.MA).Pointer() != reflect.ValueOf(cp.MB).Pointer() {
		t.Errorf("clone split a shared map into two")
	}
	if cp.PA != cp.PB || cp.PA == &n {
		t.Errorf("clone split/aliased a shared pointer: PA=%v PB=%v", cp.PA, cp.PB)
	}
	cp.A[0] = 42
	if cp.B[0] != 42 {
		t.Errorf("cloned slice fields no longer alias: B=%v", cp.B)
	}
	cp.MA["a"] = 43
	if cp.MB["a"] != 43 {
		t.Errorf("cloned map fields no longer alias: MB=%v", cp.MB)
	}
	*cp.PA = 44
	if *cp.PB != 44 {
		t.Errorf("cloned pointer fields no longer alias: PB=%v", *cp.PB)
	}
}

func TestCloneArgDeepSelfMapAndSlice(t *testing.T) {
	m := map[string]any{"x": int64(1)}
	m["self"] = m
	cp := cloneArg(m).(map[string]any)
	m["x"] = int64(999)
	self, ok := cp["self"].(map[string]any)
	if !ok {
		t.Fatalf("cloned self entry is %T, want map[string]any", cp["self"])
	}
	if reflect.ValueOf(self).Pointer() != reflect.ValueOf(cp).Pointer() {
		t.Errorf("cloned self map does not point at the cloned map")
	}
	if self["x"] != int64(1) || cp["x"] != int64(1) {
		t.Errorf("self map leaf mutated in clone: %v", cp["x"])
	}

	s := []any{int64(1), nil}
	s[1] = s
	cps := cloneArg(s).([]any)
	s[0] = int64(999)
	inner, ok := cps[1].([]any)
	if !ok {
		t.Fatalf("cloned self slice element is %T, want []any", cps[1])
	}
	if &inner[0] != &cps[0] {
		t.Errorf("cloned self slice does not alias the cloned slice")
	}
	if cps[0] != int64(1) {
		t.Errorf("self slice leaf mutated in clone: %v", cps[0])
	}
}

func cloneDeepNested(t *testing.T, wrapped any, levels int) map[string]any {
	t.Helper()
	node := wrapped
	for i := 0; i < levels; i++ {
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
	return leaf
}

func TestCloneArgDeepNested100(t *testing.T) {
	build := func() (map[string]any, any) {
		inner := map[string]any{"leaf": int64(1)}
		var cur any = inner
		for i := 0; i < 100; i++ {
			cur = map[string]any{"next": cur}
		}
		return inner, cur
	}

	inner, cur := build()
	cp := cloneArg(qt.JSONB[any]{V: cur}).(qt.JSONB[any])
	inner["leaf"] = int64(999)
	inner["extra"] = int64(2)
	leaf := cloneDeepNested(t, cp.V, 100)
	if leaf["leaf"] != int64(1) {
		t.Errorf("100-deep JSONB leaf mutated in clone: %v", leaf["leaf"])
	}
	if _, leaked := leaf["extra"]; leaked {
		t.Errorf("100-deep JSONB leaf gained a key in clone: %v", leaf)
	}

	inner, cur = build()
	cpm := cloneArg(cur).(map[string]any)
	inner["leaf"] = int64(999)
	if leaf = cloneDeepNested(t, cpm, 100); leaf["leaf"] != int64(1) {
		t.Errorf("100-deep bare map leaf mutated in clone: %v", leaf["leaf"])
	}
}

func TestCloneArgDeepBeyondGuardTerminates(t *testing.T) {
	// 600 levels exceed any per-hop count of the 512 guard; cloning must
	// still terminate (values at/beyond the guard are shared shallowly).
	inner := map[string]any{"leaf": int64(1)}
	var cur any = inner
	for i := 0; i < 600; i++ {
		cur = map[string]any{"next": cur}
	}
	cp := cloneArg(cur).(map[string]any)
	if leaf := cloneDeepNested(t, cp, 600); leaf["leaf"] != int64(1) {
		t.Errorf("600-deep leaf = %v, want 1", leaf["leaf"])
	}
}

func TestCloneArgDeepMapPointerKeys(t *testing.T) {
	k := int64(7)
	holder := cloneDeepKeyMaps{
		A: map[*int64]int64{&k: 1},
		B: map[*int64]int64{&k: 2},
	}
	cp := cloneArg(holder).(cloneDeepKeyMaps)
	k = 999
	var ka, kb *int64
	for key := range cp.A {
		ka = key
	}
	for key := range cp.B {
		kb = key
	}
	if ka == nil || ka != kb {
		t.Fatalf("shared pointer key split in clone: %v %v", ka, kb)
	}
	if ka == &k || *ka != 7 {
		t.Errorf("cloned pointer key aliased/mutated: %v", ka)
	}
	if cp.A[ka] != 1 || cp.B[kb] != 2 {
		t.Errorf("cloned maps not lookuppable by cloned key: %v %v", cp.A, cp.B)
	}
}

func TestCloneArgDeepExoticTypes(t *testing.T) {
	// Embedded unexported struct: not traversed (documented), no panic;
	// exported fields around it are cloned.
	outer := cloneDeepEmbedOuter{cloneDeepEmbedInner: cloneDeepEmbedInner{V: []int64{7}}, W: []int64{1}}
	cpOuter := cloneArg(outer).(cloneDeepEmbedOuter)
	outer.W[0] = 999
	outer.cloneDeepEmbedInner.V[0] = 999
	if cpOuter.W[0] != 1 {
		t.Errorf("exported field beside embedded unexported mutated: %v", cpOuter.W)
	}
	if cpOuter.cloneDeepEmbedInner.V[0] != 999 {
		t.Errorf("embedded unexported slice unexpectedly cloned: %v", cpOuter.cloneDeepEmbedInner.V)
	}

	// Embedded exported time.Time: cloned as an ordinary exported field.
	type timeEmbed struct {
		time.Time
		V []int64
	}
	tm := time.Date(2024, 2, 29, 12, 0, 0, 0, time.UTC)
	te := timeEmbed{Time: tm, V: []int64{1}}
	cpTE := cloneArg(te).(timeEmbed)
	te.V[0] = 999
	if cpTE.V[0] != 1 || !cpTE.Time.Equal(tm) {
		t.Errorf("embedded time holder mutated: %+v", cpTE)
	}

	// time.Time (named and in a slice): shallow value copy, unchanged.
	th := cloneDeepTimeHolder{T: tm, V: []int64{1}}
	cpTH := cloneArg(th).(cloneDeepTimeHolder)
	th.V[0] = 999
	if cpTH.V[0] != 1 || !cpTH.T.Equal(tm) || cpTH.T != tm {
		t.Errorf("time holder mutated: %+v", cpTH)
	}
	times := []time.Time{tm, tm.Add(time.Hour)}
	cpTimes := cloneArg(times).([]time.Time)
	times[0] = tm.Add(24 * time.Hour)
	if !cpTimes[0].Equal(tm) {
		t.Errorf("[]time.Time mutated in clone: %v", cpTimes)
	}

	// Func/chan fields: shared as-is, no panic.
	fn := func() int64 { return 42 }
	ch := make(chan int64, 1)
	cpf := cloneArg(cloneDeepFunc{F: fn, Ch: ch, V: []int64{1}}).(cloneDeepFunc)
	if cpf.Ch != ch || reflect.ValueOf(cpf.F).Pointer() != reflect.ValueOf(fn).Pointer() {
		t.Errorf("func/chan fields not shared as-is")
	}

	// Unexported (non-embedded) fields: shallow-shared by design.
	secret := cloneDeepSecret{V: []int64{1}, secret: []int64{2}}
	cpSecret := cloneArg(secret).(cloneDeepSecret)
	secret.V[0] = 999
	secret.secret[0] = 999
	if cpSecret.V[0] != 1 {
		t.Errorf("exported field mutated in clone: %v", cpSecret.V)
	}
	if cpSecret.secret[0] != 999 {
		t.Errorf("unexported field unexpectedly cloned (want documented shallow share): %v", cpSecret.secret)
	}
}

func TestCloneArgDeepNilEmptyNamed(t *testing.T) {
	holder := cloneDeepHolder{V: nil, M: nil}
	if cp := cloneArg(holder).(cloneDeepHolder); cp.V != nil || cp.M != nil || cp.P != nil {
		t.Errorf("nil fields became non-nil: %+v", cp)
	}
	holder = cloneDeepHolder{V: []int64{}, M: map[string]int64{}}
	cp := cloneArg(holder).(cloneDeepHolder)
	if cp.V == nil || cp.M == nil {
		t.Errorf("empty fields became nil: V=%#v M=%#v", cp.V, cp.M)
	}

	ns := cloneDeepInts{1, 2}
	cpn := cloneArg(ns).(cloneDeepInts)
	ns[0] = 999
	if cpn[0] != 1 {
		t.Errorf("named slice mutated in clone: %v", cpn)
	}
	if got := cloneArg(cloneDeepInts(nil)).(cloneDeepInts); got != nil {
		t.Errorf("named nil slice became %#v", got)
	}
	if got := cloneArg(cloneDeepInts{}).(cloneDeepInts); got == nil {
		t.Errorf("named empty slice became nil")
	}
}
