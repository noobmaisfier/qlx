package qpage

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	q "github.com/noobmaisfier/qlx"
	"github.com/noobmaisfier/qlx/qt"
)

type mutualA struct {
	B *mutualB
	V int
}

type mutualB struct {
	A *mutualA
	V int
}

// Half-pairs and complete pairs, at package level so they can carry
// methods. keyRoundTrips trusts only a usable pair: a value-receiver
// Marshal with a pointer-receiver Unmarshal, JSON with JSON or text
// with text.
type jsonMarshalOnlyVal struct{ A int64 }

func (jsonMarshalOnlyVal) MarshalJSON() ([]byte, error) { return []byte(`{"A":1}`), nil }

type jsonMarshalOnlyPtr struct{ A int64 }

func (*jsonMarshalOnlyPtr) MarshalJSON() ([]byte, error) { return []byte(`{"A":1}`), nil }

type jsonUnmarshalOnlyPtr struct{ A int64 }

func (*jsonUnmarshalOnlyPtr) UnmarshalJSON([]byte) error { return nil }

type textMarshalOnlyVal struct{ A int64 }

func (textMarshalOnlyVal) MarshalText() ([]byte, error) { return []byte("txt"), nil }

type jsonPair struct{ A int64 }

func (jsonPair) MarshalJSON() ([]byte, error) { return []byte(`{"A":1}`), nil }
func (*jsonPair) UnmarshalJSON([]byte) error  { return nil }

type textPair struct{ A int64 }

func (textPair) MarshalText() ([]byte, error) { return []byte("txt"), nil }
func (*textPair) UnmarshalText([]byte) error  { return nil }

// A value-receiver UnmarshalJSON mutates only a copy, so this pair is
// not usable even though both halves are present.
type jsonValueUnmarshalPair struct{ A int64 }

func (jsonValueUnmarshalPair) MarshalJSON() ([]byte, error) { return []byte(`{"A":1}`), nil }
func (jsonValueUnmarshalPair) UnmarshalJSON([]byte) error   { return nil }

// DashInner is an exported embed type for the json:"-" embed cases.
type DashInner struct{ A int64 }

// textOnlyKey has only a pointer TextUnmarshaler: the decoder can fill
// it, but a map key copy is not addressable, so the cursor mint cannot
// marshal it (no value-receiver MarshalText) — refused as a map key.
type textOnlyKey struct{ S string }

func (*textOnlyKey) UnmarshalText([]byte) error { return nil }

// ptrPair carries a complete JSON pair on pointer receivers: usable
// through a *ptrPair field (the decoder allocates it), not through a
// plain ptrPair value (a value in an any cannot call the pointer Marshal).
type ptrPair struct{ A int64 }

func (p *ptrPair) MarshalJSON() ([]byte, error) { return []byte(`{"custom":1}`), nil }
func (p *ptrPair) UnmarshalJSON([]byte) error   { p.A = 1; return nil }

// badTextIntKey's value MarshalText makes encoding/json mint a key it
// then cannot read back (no TextUnmarshaler): refused as a map key.
type badTextIntKey int64

func (badTextIntKey) MarshalText() ([]byte, error) { return []byte("bad"), nil }

// qInner/qMid exercise unexported *struct embeds behind containers the
// decoder creates (pointers, slices, maps): the pre-allocation walk
// cannot reach those, so they must refuse at declaration.
type qInner struct{ A int64 }

type qMid struct {
	*qInner
	B int64
}

// qDash loses B to a json:"-" tag: a wrapper that decodes it fresh
// would reopen the cursor with B silently zeroed.
type qDash struct {
	A int64
	B string `json:"-"`
}

// qNodeCyc closes a cycle through a slice: the back-edge must be
// judged in the slice element's allocOK=false context, not the root's.
type qNodeCyc struct {
	Kids []qNodeCyc
	M    qMid
	V    int64
}

// pctFloatKey is a float kind with its own text pair: it mints a
// string form the plain-float sentinel decoder must not intercept.
type pctFloatKey float64

func (p pctFloatKey) MarshalText() ([]byte, error) {
	return []byte("pct:" + strconv.FormatFloat(float64(p), 'g', -1, 64)), nil
}

func (p *pctFloatKey) UnmarshalText(b []byte) error {
	s, ok := strings.CutPrefix(string(b), "pct:")
	if !ok {
		return fmt.Errorf("bad pct %q", b)
	}
	f, err := strconv.ParseFloat(s, 64)
	*p = pctFloatKey(f)
	return err
}

// The cursor carries key values as JSON: a type whose JSON form loses part of
// its value must be refused when the sort is declared, not page from a value
// that is no longer the row's.
func TestKeyRoundTrips(t *testing.T) {
	type exported struct {
		A int64
		B string
	}
	type hidden struct {
		A int64
		b string
	}
	// Recursive types with no marshaler of their own used to overflow
	// the stack here; the coinductive back-edge (seen set) reads them
	// as round-tripping, while a bad sibling field still refuses them.
	type node struct {
		Next  *node
		Value int64
	}
	type hiddenNode struct {
		Next  *hiddenNode
		value int64
	}
	type tree struct {
		Children []tree
		ByName   map[string]*tree
		Next     *tree
		Value    int
	}
	type funcNode struct {
		Next *funcNode
		Fn   func()
	}
	type nest []nest
	// A field tagged json:"-" is dropped by encoding/json, exported
	// embeds included; "-," names the field "-" and does carry.
	type dashed struct {
		A int64
		B string `json:"-"`
	}
	type dashComma struct {
		A int64
		B string `json:"-,"`
	}
	type withDashEmbed struct {
		DashInner `json:"-"`
		B         int64
	}
	type withEmbed struct {
		DashInner
		B int64
	}
	// An anonymous field of an unexported struct type is flattened by
	// encoding/json: judge its exported subtree, not the embed itself.
	type hiddenEmbed struct{ A int64 }
	type withHiddenEmbed struct {
		hiddenEmbed
		B int64
	}
	type withHiddenPtrEmbed struct {
		*hiddenEmbed
		B int64
	}
	type hiddenBadEmbed struct{ a int64 }
	type withHiddenBadEmbed struct {
		hiddenBadEmbed
		B int64
	}
	type hiddenDashEmbed struct {
		A int64 `json:"-"`
		B int64
	}
	type withHiddenDashEmbed struct {
		hiddenDashEmbed
		C int64
	}
	cases := []struct {
		name string
		typ  reflect.Type
		want bool
	}{
		{"int", reflect.TypeFor[int64](), true},
		{"time", reflect.TypeFor[time.Time](), true},
		{"bytes", reflect.TypeFor[[]byte](), true},
		{"slice", reflect.TypeFor[[]string](), true},
		{"map", reflect.TypeFor[map[string]int](), true},
		{"exported struct", reflect.TypeFor[exported](), true},
		{"hidden field", reflect.TypeFor[hidden](), false},
		{"interface", reflect.TypeFor[any](), false},
		{"func", reflect.TypeFor[func()](), false},
		{"recursive node", reflect.TypeFor[node](), true},
		{"recursive node pointer", reflect.TypeFor[*node](), true},
		{"recursive hidden node", reflect.TypeFor[hiddenNode](), false},
		{"recursive tree", reflect.TypeFor[tree](), true},
		{"recursive func node", reflect.TypeFor[funcNode](), false},
		{"recursive slice", reflect.TypeFor[nest](), true},
		{"mutually recursive", reflect.TypeFor[mutualA](), true},
		{"json dash field", reflect.TypeFor[dashed](), false},
		{"json dash-comma field", reflect.TypeFor[dashComma](), true},
		{"json dash embed", reflect.TypeFor[withDashEmbed](), false},
		{"exported embed", reflect.TypeFor[withEmbed](), true},
		{"unexported embed", reflect.TypeFor[withHiddenEmbed](), true},
		{"unexported pointer embed", reflect.TypeFor[withHiddenPtrEmbed](), true},
		{"unexported embed bad subtree", reflect.TypeFor[withHiddenBadEmbed](), false},
		{"unexported embed dash subtree", reflect.TypeFor[withHiddenDashEmbed](), false},
		{"map int key", reflect.TypeFor[map[int]int64](), true},
		{"map int64 key", reflect.TypeFor[map[int64]string](), true},
		{"map uint key", reflect.TypeFor[map[uint]int](), true},
		{"map bool key", reflect.TypeFor[map[bool]int](), false},
		{"map text-unmarshaler-only key (unmintable)", reflect.TypeFor[map[textOnlyKey]int](), false},
		{"map bad text int key", reflect.TypeFor[map[badTextIntKey]int64](), false},
		{"pointer pair value field", reflect.TypeFor[struct{ P ptrPair }](), false},
		{"pointer pair pointer field", reflect.TypeFor[struct{ P *ptrPair }](), true},
		{"pointer pair slice elem", reflect.TypeFor[[]*ptrPair](), true},
		{"inner embed at root", reflect.TypeFor[qMid](), true},
		{"inner embed in value field", reflect.TypeFor[struct{ M qMid }](), true},
		{"inner embed in named pointer field", reflect.TypeFor[struct{ P *qMid }](), false},
		{"inner embed in slice elem", reflect.TypeFor[[]qMid](), false},
		{"inner embed in map value", reflect.TypeFor[map[string]qMid](), false},
		{"inner embed in JSONB", reflect.TypeFor[qt.JSONB[qMid]](), false},
		{"inner embed in Opt", reflect.TypeFor[struct{ O qt.Opt[qMid] }](), false},
		{"inner embed in Null", reflect.TypeFor[struct{ N qt.Null[qMid] }](), false},
		{"inner embed in Range", reflect.TypeFor[struct{ R qt.Range[qMid] }](), false},
		{"inner embed in Multirange", reflect.TypeFor[struct{ M qt.Multirange[qMid] }](), false},
		{"dash field in Opt", reflect.TypeFor[struct{ O qt.Opt[qDash] }](), false},
		{"dash field in JSONB[Opt]", reflect.TypeFor[qt.JSONB[qt.Opt[qDash]]](), false},
		{"inner embed in embedded JSONB", reflect.TypeFor[struct{ qt.JSONB[qMid] }](), false},
		{"plain Opt", reflect.TypeFor[struct{ O qt.Opt[int64] }](), true},
		{"plain Range", reflect.TypeFor[struct{ R qt.Range[int64] }](), true},
		{"plain Multirange", reflect.TypeFor[struct{ M qt.Multirange[int64] }](), true},
		{"cycle through slice to inner embed", reflect.TypeFor[qNodeCyc](), false},
		{"custom float text pair", reflect.TypeFor[pctFloatKey](), true},
		{"MarshalJSON value alone", reflect.TypeFor[jsonMarshalOnlyVal](), false},
		{"MarshalJSON pointer alone", reflect.TypeFor[jsonMarshalOnlyPtr](), false},
		{"UnmarshalJSON pointer alone", reflect.TypeFor[jsonUnmarshalOnlyPtr](), false},
		{"MarshalText value alone", reflect.TypeFor[textMarshalOnlyVal](), false},
		{"JSON pair", reflect.TypeFor[jsonPair](), true},
		{"text pair", reflect.TypeFor[textPair](), true},
		{"value UnmarshalJSON pair", reflect.TypeFor[jsonValueUnmarshalPair](), false},
		{"tagged unexported pointer embed", reflect.TypeFor[struct {
			*hiddenEmbed `json:"sub"`
		}](), false},
	}
	for _, c := range cases {
		if got := keyRoundTrips(c.typ); got != c.want {
			t.Errorf("%s (%s): got %v, want %v", c.name, c.typ, got, c.want)
		}
	}
}

func TestIsNullKeyValueNilableKinds(t *testing.T) {
	nul := []any{
		nil,
		map[string]int(nil),
		[]byte(nil),
		(*int)(nil),
		(chan int)(nil),
		(func())(nil),
		unsafe.Pointer(nil),
	}
	for _, v := range nul {
		if !isNullKeyValue(v) {
			t.Errorf("%T nil: got false, want true (NULL)", v)
		}
	}
	set := []any{
		map[string]int{},
		[]byte{},
		new(int),
		make(chan int),
		func() {},
	}
	for _, v := range set {
		if isNullKeyValue(v) {
			t.Errorf("%T non-nil: got true, want false", v)
		}
	}
}

// A custom float text pair mints a string cursor form; the decode
// closure must hand it back to the pair, not demand a non-finite
// sentinel.
func TestCustomFloatKeyDecodeRoundTrip(t *testing.T) {
	k := newKey(q.KeyDesc(q.Val(pctFloatKey(0))), false)
	raw, err := marshalKeyValue(pctFloatKey(1.5))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `"pct:1.5"` {
		t.Fatalf("minted %s, want \"pct:1.5\"", raw)
	}
	if _, err := k.decode(raw); err != nil {
		t.Errorf("decode of minted custom float form: %v", err)
	}
	// Plain floats keep the sentinel discipline.
	kf := newKey(q.KeyDesc(q.Val(float64(0))), false)
	if _, err := kf.decode([]byte(`"1.5"`)); err == nil {
		t.Error("plain float string form decoded, want sentinel refusal")
	}
}
