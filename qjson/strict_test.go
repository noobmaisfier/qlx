package qjson_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx/qjson"
	"github.com/noobmaisfier/qlx/qt"
)

type settings struct {
	Theme string `json:"theme"`
	Size  int    `json:"size"`
}

type base struct {
	ID string `json:"id"`
}

// ptrSettingsWrapper declares its strict hints on the pointer receiver
// only: the value type implements neither JSONInner nor JSONKeys.
type ptrSettingsWrapper struct {
	inner settings
}

func (w *ptrSettingsWrapper) UnmarshalJSON(data []byte) error {
	return json.Unmarshal(data, &w.inner)
}

func (w *ptrSettingsWrapper) JSONInner() reflect.Type {
	return reflect.TypeFor[settings]()
}

// ptrKeyedWrapper likewise declares JSONKeys only on *T.
type ptrKeyedWrapper struct {
	values map[string]int
}

func (w *ptrKeyedWrapper) UnmarshalJSON(data []byte) error {
	return json.Unmarshal(data, &w.values)
}

func (*ptrKeyedWrapper) JSONKeys() []string { return []string{"a"} }

type nested struct {
	base
	Settings qt.JSONB[settings]          `json:"settings"`
	Patch    qt.Opt[settings]            `json:"patch,omitzero"`
	Maybe    qt.Opt[qt.Null[settings]]   `json:"maybe,omitzero"`
	Span     qt.Range[int32]             `json:"span"`
	List     []qt.JSONB[settings]        `json:"list"`
	ByName   map[string]qt.Opt[settings] `json:"by_name"`
	Raw      qt.RawJSON                  `json:"raw"`
	Any      any                         `json:"any"`
	Ptr      *qt.JSONB[settings]         `json:"ptr"`
	Plain    settings                    `json:"plain"`
}

func TestStrictReachesInsideQtWrappers(t *testing.T) {
	cases := []struct {
		name, body, field string
	}{
		{"jsonb", `{"settings":{"theme":"x","theme_typo":1}}`, "settings.theme_typo"},
		{"opt struct", `{"patch":{"colour":"x"}}`, "patch.colour"},
		{"opt null struct", `{"maybe":{"nope":1}}`, "maybe.nope"},
		{"range", `{"span":{"lower":1,"upper":5,"lower_incl":true}}`, "span.lower_incl"},
		{"slice element", `{"list":[{"theme":"a"},{"bad":1}]}`, "list[1].bad"},
		{"map value", `{"by_name":{"k":{"bad":1}}}`, "by_name.k.bad"},
		{"pointer", `{"ptr":{"bad":1}}`, "ptr.bad"},
		{"embedded", `{"id":"1","oops":1}`, "oops"},
		{"plain still caught", `{"plain":{"bad":1}}`, "plain.bad"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := qjson.Decode[nested](strings.NewReader(c.body))
			var e *qjson.Error
			if !errors.As(err, &e) || e.Code != qjson.CodeUnknownField {
				t.Fatalf("want unknown_field, got %v", err)
			}
			if c.name == "plain still caught" {
				return // reported by encoding/json under its own name
			}
			if e.Field != c.field {
				t.Errorf("field = %q, want %q", e.Field, c.field)
			}
		})
	}
}

func TestStrictAcceptsValidNestedValues(t *testing.T) {
	body := `{"id":"1","settings":{"theme":"dark","size":2},"patch":{"theme":"x"},
	"maybe":null,"span":{"lower":1,"upper":5,"lower_inc":true,"upper_inc":false},
	"span2":null,"list":[{"theme":"a"}],"by_name":{"k":{"size":1}},
	"raw":{"anything":{"goes":1}},"any":{"free":1},"ptr":{"theme":"p"},"plain":{"size":3}}`
	body = strings.Replace(body, `"span2":null,`, "", 1)
	v, err := qjson.Decode[nested](strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if v.Settings.V.Theme != "dark" || !v.Patch.Set || !v.Maybe.Set || !v.Maybe.V.IsNull() {
		t.Errorf("decoded wrongly: %+v", v)
	}
}

func TestStrictCaseInsensitiveLikeEncodingJSON(t *testing.T) {
	if _, err := qjson.Decode[nested](strings.NewReader(`{"settings":{"THEME":"x"}}`)); err != nil {
		t.Errorf("encoding/json matches keys case-insensitively, so must the nested check: %v", err)
	}
}

func TestAllowUnknownFieldsSkipsNestedCheck(t *testing.T) {
	_, err := qjson.Decode[nested](strings.NewReader(`{"settings":{"bad":1}}`), qjson.AllowUnknownFields())
	if err != nil {
		t.Fatal(err)
	}
}

func TestStrictNoWrapperNoWalk(t *testing.T) {
	type plain struct {
		A string `json:"a"`
	}
	if _, err := qjson.Decode[plain](strings.NewReader(`{"a":"x"}`)); err != nil {
		t.Fatal(err)
	}
}

func TestStrictReachesMultirangeAndNestedWrappers(t *testing.T) {
	type body struct {
		M    qt.Multirange[int32]         `json:"m"`
		OptM qt.Opt[qt.Multirange[int32]] `json:"opt_m,omitzero"`
		Many qt.Opt[[]qt.JSONB[settings]] `json:"many,omitzero"`
		Deep qt.JSONB[struct {
			In qt.Opt[settings] `json:"in,omitzero"`
		}] `json:"deep"`
	}
	cases := []struct{ name, body, field string }{
		{"multirange", `{"m":[{"lower":1,"upper":2},{"lower":3,"bad":1}]}`, "m[1].bad"},
		{"opt multirange", `{"opt_m":[{"nope":1}]}`, "opt_m[0].nope"},
		{"opt slice of jsonb", `{"many":[{"theme":"a"},{"bad":1}]}`, "many[1].bad"},
		{"three levels", `{"deep":{"in":{"theme":"x","bad":1}}}`, "deep.in.bad"},
		{"deep top level", `{"deep":{"out":1}}`, "deep.out"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := qjson.Decode[body](strings.NewReader(c.body))
			var e *qjson.Error
			if !errors.As(err, &e) || e.Code != qjson.CodeUnknownField || e.Field != c.field {
				t.Fatalf("want unknown_field at %q, got %v", c.field, err)
			}
		})
	}
	ok := `{"m":[{"lower":1,"upper":2}],"opt_m":[],"many":[{"size":1}],"deep":{"in":{"theme":"x"}}}`
	if _, err := qjson.Decode[body](strings.NewReader(ok)); err != nil {
		t.Fatalf("valid body refused: %v", err)
	}
}

// Embedding is not limited to a fixed depth: a field promoted through ten
// levels must stay a known key.
type deep9 struct {
	Z string `json:"z"`
}
type deep8 struct{ deep9 }
type deep7 struct{ deep8 }
type deep6 struct{ deep7 }
type deep5 struct{ deep6 }
type deep4 struct{ deep5 }
type deep3 struct{ deep4 }
type deep2 struct{ deep3 }
type deep1 struct{ deep2 }
type deep0 struct{ deep1 }

func TestStrictDeepEmbedding(t *testing.T) {
	type body struct {
		deep0
		P qt.Opt[string] `json:"p"`
	}
	if _, err := qjson.Decode[body](strings.NewReader(`{"z":"ok","p":"x"}`)); err != nil {
		t.Fatalf("a deeply promoted field is known: %v", err)
	}
}

// A self-embedding pointer recurses in the type, not in the field list.
type recursive struct {
	*recursive
	X int `json:"x"`
}

func TestStrictRecursiveEmbedding(t *testing.T) {
	if _, err := qjson.Decode[recursive](strings.NewReader(`{"x":1}`)); err != nil {
		t.Fatalf("recursive embedding: %v", err)
	}
}

func TestStrictNullOfStruct(t *testing.T) {
	type body struct {
		N qt.Null[settings] `json:"n"`
	}
	_, err := qjson.Decode[body](strings.NewReader(`{"n":{"bad":1}}`))
	var e *qjson.Error
	if !errors.As(err, &e) || e.Code != qjson.CodeUnknownField || e.Field != "n.bad" {
		t.Fatalf("want unknown_field at n.bad, got %v", err)
	}
	if _, err := qjson.Decode[body](strings.NewReader(`{"n":{"theme":"x"}}`)); err != nil {
		t.Fatalf("valid Null value refused: %v", err)
	}
}

func TestStrictRangeBounds(t *testing.T) {
	type body struct {
		R  qt.Range[settings]      `json:"r"`
		MR qt.Multirange[settings] `json:"mr"`
	}
	for _, tc := range []struct {
		json string
		path string
	}{
		{`{"r":{"bogus":1}}`, "r.bogus"},
		{`{"r":{"lower":{"theme":"a","typo":1}}}`, "r.lower.typo"},
		{`{"r":{"upper":{"theme":"a","typo":1}}}`, "r.upper.typo"},
		{`{"mr":[{"lower":{"theme":"a","typo":1}}]}`, "mr[0].lower.typo"},
	} {
		_, err := qjson.Decode[body](strings.NewReader(tc.json))
		var e *qjson.Error
		if !errors.As(err, &e) || e.Code != qjson.CodeUnknownField || e.Field != tc.path {
			t.Fatalf("%s: want unknown_field at %s, got %v", tc.json, tc.path, err)
		}
	}
	if _, err := qjson.Decode[body](strings.NewReader(`{"r":{"lower":{"theme":"a"},"upper":{"theme":"b"}},"mr":[{"lower":{"theme":"c"}}]}`)); err != nil {
		t.Fatalf("valid range/multirange refused: %v", err)
	}
}

func TestStrictEmbeddedShadowing(t *testing.T) {
	type inner struct {
		Value string `json:"shared"`
	}
	type nested struct {
		Known int `json:"known"`
	}
	type outer struct {
		inner
		Shared qt.Opt[nested] `json:"shared"`
	}
	_, err := qjson.Decode[outer](strings.NewReader(`{"shared":{"typo":1}}`))
	var e *qjson.Error
	if !errors.As(err, &e) || e.Code != qjson.CodeUnknownField || e.Field != "shared.typo" {
		t.Fatalf("want unknown_field at shared.typo, got %v", err)
	}
	if _, err := qjson.Decode[outer](strings.NewReader(`{"shared":{"known":1}}`)); err != nil {
		t.Fatalf("valid shadowed outer field refused: %v", err)
	}
}

func TestStrictMapWithNonStringKeys(t *testing.T) {
	type body struct {
		ByID map[int]qt.JSONB[settings] `json:"by_id"`
	}
	_, err := qjson.Decode[body](strings.NewReader(`{"by_id":{"1":{"theme":"x","bad":1}}}`))
	var e *qjson.Error
	if !errors.As(err, &e) || e.Code != qjson.CodeUnknownField || e.Field != "by_id.1.bad" {
		t.Fatalf("want unknown_field at by_id.1.bad, got %v", err)
	}
	v, err := qjson.Decode[body](strings.NewReader(`{"by_id":{"1":{"theme":"x"},"2":{"size":3}}}`))
	if err != nil {
		t.Fatalf("valid map[int] body refused: %v", err)
	}
	if v.ByID[1].V.Theme != "x" || v.ByID[2].V.Size != 3 {
		t.Errorf("decoded wrongly: %+v", v.ByID)
	}
}

func TestStrictPointerReceiverWrapper(t *testing.T) {
	type body struct {
		W ptrSettingsWrapper  `json:"w"`
		P *ptrSettingsWrapper `json:"p"`
		K ptrKeyedWrapper     `json:"k"`
	}
	for _, tc := range []struct{ name, body, field string }{
		{"shaper value", `{"w":{"theme":"x","bad":1}}`, "w.bad"},
		{"shaper pointer", `{"p":{"bad":1}}`, "p.bad"},
		{"keyed value", `{"k":{"a":1,"bad":2}}`, "k.bad"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := qjson.Decode[body](strings.NewReader(tc.body))
			var e *qjson.Error
			if !errors.As(err, &e) || e.Code != qjson.CodeUnknownField || e.Field != tc.field {
				t.Fatalf("want unknown_field at %q, got %v", tc.field, err)
			}
		})
	}
	v, err := qjson.Decode[body](strings.NewReader(
		`{"w":{"theme":"x"},"p":{"theme":"p","size":2},"k":{"a":1}}`))
	if err != nil {
		t.Fatalf("valid pointer-wrapper body refused: %v", err)
	}
	if v.W.inner.Theme != "x" || v.P == nil || v.P.inner.Size != 2 || v.K.values["a"] != 1 {
		t.Errorf("decoded wrongly: %+v %v %+v", v.W, v.P, v.K)
	}
}

// A json tag turns an anonymous field into a named one even when its struct
// type is unexported: encoding/json decodes it, so the strict walker must know
// the name (it used to skip every unexported field, tagged or not, and report
// the key as unknown_field).
func TestStrictAnonymousUnexportedWithTag(t *testing.T) {
	type inner struct {
		A int                `json:"a"`
		S qt.JSONB[settings] `json:"s"`
	}
	type DTO struct {
		inner `json:"e"`
		B     int `json:"b"`
	}
	v, err := qjson.Decode[DTO](strings.NewReader(`{"e":{"a":1,"s":{"theme":"x"}},"b":2}`))
	if err != nil {
		t.Fatalf("encoding/json treats a tagged anonymous unexported field as named: %v", err)
	}
	if v.A != 1 || v.S.V.Theme != "x" || v.B != 2 {
		t.Errorf("decoded wrongly: %+v", v)
	}
	// The walk reaches inside the tagged field too.
	_, err = qjson.Decode[DTO](strings.NewReader(`{"e":{"s":{"typo":1}}}`))
	var e *qjson.Error
	if !errors.As(err, &e) || e.Code != qjson.CodeUnknownField || e.Field != "e.s.typo" {
		t.Fatalf("want unknown_field at e.s.typo, got %v", err)
	}
	// Without a tag the same embedded struct is flattened, as before.
	type flat struct {
		inner
	}
	if _, err := qjson.Decode[flat](strings.NewReader(`{"s":{"theme":"y"}}`)); err != nil {
		t.Fatalf("untagged embedded unexported struct is flattened: %v", err)
	}
}

// A nil *inner embed of an unexported type cannot be set by encoding/json,
// so a valid body naming its promoted fields used to fail as
// invalid_json. Strict DecodeInto allocates the embed first: the valid
// body decodes, and an unknown key nested inside a wrapper in the embed
// is still unknown_field (from the nested check), not invalid_json.
func TestStrictUnexportedPointerEmbed(t *testing.T) {
	type inner struct {
		A int                `json:"a"`
		S qt.JSONB[settings] `json:"s"`
	}
	type DTO struct {
		*inner
		B int `json:"b"`
	}
	v, err := qjson.Decode[DTO](strings.NewReader(`{"a":1,"s":{"theme":"x"},"b":2}`))
	if err != nil {
		t.Fatalf("a valid body for a *unexported embed DTO must decode: %v", err)
	}
	if v.inner == nil || v.A != 1 || v.B != 2 || v.S.V.Theme != "x" {
		t.Errorf("decoded wrongly: %+v (inner %+v)", v, v.inner)
	}
	_, err = qjson.Decode[DTO](strings.NewReader(`{"a":1,"s":{"typo":1}}`))
	var e *qjson.Error
	if !errors.As(err, &e) || e.Code != qjson.CodeUnknownField || e.Field != "s.typo" {
		t.Fatalf("an unknown nested key must stay unknown_field at s.typo, got %v", err)
	}
	// A plain nested struct inside the embed: valid decodes, unknown
	// keys are refused by the decoder as unknown_field.
	type plainInner struct {
		A int      `json:"a"`
		N settings `json:"n"`
	}
	type plainDTO struct {
		*plainInner
	}
	pv, err := qjson.Decode[plainDTO](strings.NewReader(`{"a":3,"n":{"theme":"y"}}`))
	if err != nil {
		t.Fatalf("a valid plain *unexported embed body must decode: %v", err)
	}
	if pv.plainInner == nil || pv.A != 3 || pv.N.Theme != "y" {
		t.Errorf("decoded wrongly: %+v (inner %+v)", pv, pv.plainInner)
	}
	_, err = qjson.Decode[plainDTO](strings.NewReader(`{"a":3,"n":{"bad":1}}`))
	if !errors.As(err, &e) || e.Code != qjson.CodeUnknownField || e.Field != "n.bad" {
		t.Fatalf("an unknown key in a plain nested struct must be unknown_field at n.bad, got %v", err)
	}
}

func TestStrictTaggedUnexportedEmbedNullStillReturnsInvalidJSON(t *testing.T) {
	type sub struct {
		Theme string `json:"theme"`
	}
	type body struct {
		*sub `json:"sub"`
	}
	_, err := qjson.Decode[body](strings.NewReader(`{"sub":null}`))
	var e *qjson.Error
	if !errors.As(err, &e) || e.Code != qjson.CodeInvalidJSON {
		t.Fatalf(`{"sub":null}: want invalid_json, got %v`, err)
	}
	if _, err := qjson.Decode[body](strings.NewReader(`{"sub":{"theme":"ok"}}`)); err != nil {
		t.Fatalf(`{"sub":{"theme":"ok"}}: unexpected error %v`, err)
	}
}
