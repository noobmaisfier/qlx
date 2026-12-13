package qjson_test

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx/qjson"
	"github.com/noobmaisfier/qlx/qt"
)

type body struct {
	Email string `json:"email"`
	Age   int    `json:"age"`
}

func TestDecodeStrictByDefault(t *testing.T) {
	var v body
	err := qjson.DecodeInto(&v, strings.NewReader(`{"email":"a@b.c","age":3,"nick":"x"}`))
	var de *qjson.Error
	if !errors.As(err, &de) {
		t.Fatalf("want *qjson.Error, got %v", err)
	}
	if de.Code != qjson.CodeUnknownField || de.Field != "nick" {
		t.Fatalf("got %s / %q, want unknown_field / nick", de.Code, de.Field)
	}
	if !strings.Contains(de.Error(), "unknown_field (nick)") {
		t.Fatalf("message does not name the JSON key: %s", de.Error())
	}
}

func TestDecodeAllowUnknownFields(t *testing.T) {
	var v body
	if err := qjson.DecodeInto(&v, strings.NewReader(`{"email":"a@b.c","age":3,"nick":"x"}`),
		qjson.AllowUnknownFields()); err != nil {
		t.Fatalf("unknown field must be accepted: %v", err)
	}
	if v.Email != "a@b.c" || v.Age != 3 {
		t.Fatalf("decoded %+v", v)
	}
}

func TestDecodeOneValue(t *testing.T) {
	var v body
	err := qjson.DecodeInto(&v, strings.NewReader(`{"email":"a@b.c"}{"email":"x"}`))
	var de *qjson.Error
	if !errors.As(err, &de) || de.Code != qjson.CodeTrailingData {
		t.Fatalf("want trailing_data, got %v", err)
	}
}

func TestDecodeEmptyAndNull(t *testing.T) {
	for _, in := range []string{"", "  \n\t "} {
		var v body
		err := qjson.DecodeInto(&v, strings.NewReader(in))
		var de *qjson.Error
		if !errors.As(err, &de) || de.Code != qjson.CodeEmptyBody {
			t.Fatalf("%q: want empty_body, got %v", in, err)
		}
	}
	var v body
	err := qjson.DecodeInto(&v, strings.NewReader("null"))
	var de *qjson.Error
	if !errors.As(err, &de) || de.Code != qjson.CodeInvalidJSON {
		t.Fatalf("null: want invalid_json, got %v", err)
	}
}

func TestDecodeMaxBytes(t *testing.T) {
	in := `{"email":"` + strings.Repeat("a", 64) + `"}`
	var v body
	if err := qjson.DecodeInto(&v, strings.NewReader(in), qjson.MaxBytes(int64(len(in)))); err != nil {
		t.Fatalf("exactly at the limit must pass: %v", err)
	}
	err := qjson.DecodeInto(&v, strings.NewReader(in), qjson.MaxBytes(int64(len(in)-1)))
	var de *qjson.Error
	if !errors.As(err, &de) || de.Code != qjson.CodeTooLarge {
		t.Fatalf("want too_large, got %v", err)
	}
	if err := qjson.DecodeInto(&v, strings.NewReader(in), qjson.MaxBytes(0)); err != nil {
		t.Fatalf("MaxBytes(0) must disable the limit: %v", err)
	}
}

func TestDecodeWrongTypeNamesTheField(t *testing.T) {
	var v body
	err := qjson.DecodeInto(&v, strings.NewReader(`{"age":"three"}`))
	var de *qjson.Error
	if !errors.As(err, &de) || de.Code != qjson.CodeInvalidJSON || de.Field != "age" {
		t.Fatalf("want invalid_json / age, got %v", err)
	}
}

func TestDecodeMalformed(t *testing.T) {
	var v body
	err := qjson.DecodeInto(&v, strings.NewReader(`{"age":`))
	var de *qjson.Error
	if !errors.As(err, &de) || de.Code != qjson.CodeInvalidJSON {
		t.Fatalf("want invalid_json, got %v", err)
	}
	if !strings.Contains(err.Error(), "middle") {
		t.Fatalf("truncated body must be explained: %v", err)
	}
}

type sentinelUnmarshaler struct{}

var errRefused = errors.New("refused by the type")

func (sentinelUnmarshaler) UnmarshalJSON([]byte) error { return errRefused }

func TestDecodeKeepsTheUnderlyingError(t *testing.T) {
	var v struct {
		V sentinelUnmarshaler `json:"v"`
	}
	err := qjson.DecodeInto(&v, strings.NewReader(`{"v":1}`))
	if !errors.Is(err, errRefused) {
		t.Fatalf("errors.Is must see through *qjson.Error: %v", err)
	}
	var de *qjson.Error
	if !errors.As(err, &de) || de.Field != "v" {
		t.Fatalf("a failure inside UnmarshalJSON must still name the field, got %v", err)
	}
}

func TestDecodeNamesFieldInsideUnmarshalJSON(t *testing.T) {
	type patch struct {
		Email qt.Opt[string] `json:"email"`
		When  qt.Date        `json:"when"`
	}

	var p patch
	err := qjson.DecodeInto(&p, strings.NewReader(`{"email":12}`))
	var de *qjson.Error
	if !errors.As(err, &de) || de.Code != qjson.CodeInvalidJSON || de.Field != "email" {
		t.Fatalf("wrong type inside Opt: want invalid_json / email, got %v", err)
	}

	err = qjson.DecodeInto(&p, strings.NewReader(`{"when":"not-a-date"}`))
	if !errors.As(err, &de) || de.Code != qjson.CodeInvalidJSON || de.Field != "when" {
		t.Fatalf("refused value inside Date: want invalid_json / when, got %v", err)
	}

	// A valid body is untouched, and the values land in the fields.
	if err := qjson.DecodeInto(&p, strings.NewReader(`{"email":"a@b.c","when":"2024-02-29"}`)); err != nil {
		t.Fatalf("valid body: %v", err)
	}
	if !p.Email.IsSet() || p.Email.V != "a@b.c" || p.When.IsZero() {
		t.Fatalf("decoded %+v", p)
	}
}

func TestDecodeRequestContentType(t *testing.T) {
	newReq := func(ct string) *http.Request {
		r, _ := http.NewRequest(http.MethodPost, "/", strings.NewReader(`{"email":"a@b.c"}`))
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		return r
	}

	if got, err := qjson.DecodeRequest[body](newReq("application/json; charset=utf-8")); err != nil || got.Email != "a@b.c" {
		t.Fatalf("application/json: %+v %v", got, err)
	}
	if got, err := qjson.DecodeRequest[body](newReq("application/vnd.qlx+json")); err != nil || got.Email != "a@b.c" {
		t.Fatalf("+json: %+v %v", got, err)
	}
	for _, ct := range []string{"", "text/plain", "text/foo+json", "image/svg+json"} {
		_, err := qjson.DecodeRequest[body](newReq(ct))
		var de *qjson.Error
		if !errors.As(err, &de) || de.Code != qjson.CodeUnsupportedMediaType {
			t.Fatalf("%q: want unsupported_media_type, got %v", ct, err)
		}
	}
	if _, err := qjson.DecodeRequest[body](newReq("text/plain"), qjson.AnyContentType()); err != nil {
		t.Fatalf("AnyContentType: %v", err)
	}
}

type named struct {
	ID      int    `json:"id"`
	Email   string `json:"email,omitempty"`
	NoTag   string
	Ignored string `json:"-"`
}

func TestJSONNameAndValidatorName(t *testing.T) {
	typ := reflect.TypeOf(named{})
	cases := []struct {
		field    string
		json     string
		validate string
	}{
		{"ID", "id", "id"},
		{"Email", "email", "email"},
		{"NoTag", "NoTag", "NoTag"},
		{"Ignored", "", "Ignored"},
	}
	for _, c := range cases {
		f, _ := typ.FieldByName(c.field)
		if got := qjson.JSONName(f); got != c.json {
			t.Errorf("JSONName(%s) = %q, want %q", c.field, got, c.json)
		}
		if got := qjson.ValidatorName(f); got != c.validate {
			t.Errorf("ValidatorName(%s) = %q, want %q", c.field, got, c.validate)
		}
	}
}

type selfValidating struct{ Err error }

func (s selfValidating) Validate() error { return s.Err }

func TestValidate(t *testing.T) {
	if err := qjson.Validate(selfValidating{}); err != nil {
		t.Fatalf("nil error: %v", err)
	}
	want := errors.New("nope")
	if err := qjson.Validate(selfValidating{Err: want}); !errors.Is(err, want) {
		t.Fatalf("Validate must return the DTO error: %v", err)
	}
	if err := qjson.Validate(42); err != nil {
		t.Fatalf("a value without Validate must pass: %v", err)
	}
}

func TestErrorJSONMarshal(t *testing.T) {
	err := &qjson.Error{
		Code:  qjson.CodeUnknownField,
		Field: "nickname",
		Msg:   "unknown field",
		Err:   errors.New("internal detail"),
	}
	b, merr := json.Marshal(err)
	if merr != nil {
		t.Fatalf("json.Marshal(Error): %v", merr)
	}
	want := `{"code":"unknown_field","field":"nickname","msg":"unknown field"}`
	if string(b) != want {
		t.Errorf("got %s, want %s", string(b), want)
	}

	fields := qjson.Errors{
		{Field: "email", Code: "required", Msg: "is required"},
		{Field: "age", Code: "min"},
	}
	fb, merr := json.Marshal(fields)
	if merr != nil {
		t.Fatalf("json.Marshal(Errors): %v", merr)
	}
	fwant := `[{"field":"email","code":"required","msg":"is required"},{"field":"age","code":"min"}]`
	if string(fb) != fwant {
		t.Errorf("got %s, want %s", string(fb), fwant)
	}
}

func TestJSONNameDashComma(t *testing.T) {
	type s struct {
		Skip int `json:"-"`
		Dash int `json:"-,"`
	}
	rt := reflect.TypeFor[s]()
	if got := qjson.JSONName(rt.Field(0)); got != "" {
		t.Errorf(`json:"-" JSONName = %q, want ""`, got)
	}
	if got := qjson.ValidatorName(rt.Field(0)); got != "Skip" {
		t.Errorf(`json:"-" ValidatorName = %q, want "Skip"`, got)
	}
	if got := qjson.JSONName(rt.Field(1)); got != "-" {
		t.Errorf(`json:"-," JSONName = %q, want "-"`, got)
	}
	if got := qjson.ValidatorName(rt.Field(1)); got != "-" {
		t.Errorf(`json:"-," ValidatorName = %q, want "-"`, got)
	}
}

func TestDecodeMaxBytesMaxInt64AndInvalidUTF8(t *testing.T) {
	var v body
	if err := qjson.DecodeInto(&v, strings.NewReader(`{"email":"a@b.c","age":3}`), qjson.MaxBytes(math.MaxInt64)); err != nil {
		t.Fatalf("MaxBytes(math.MaxInt64) must not overflow: %v", err)
	}
	if v.Email != "a@b.c" {
		t.Fatalf("decoded %+v", v)
	}
	err := qjson.DecodeInto(&v, strings.NewReader("{\"email\":\"\xff\xfe\"}"))
	var de *qjson.Error
	if !errors.As(err, &de) || de.Code != qjson.CodeInvalidJSON {
		t.Fatalf("invalid UTF-8: want invalid_json, got %v", err)
	}
}

func TestDecodeRequestRejectsEmptyAndWildcardSubtypes(t *testing.T) {
	for _, ct := range []string{"application/+json", "application/*+json"} {
		r, _ := http.NewRequest(http.MethodPost, "/", strings.NewReader(`{"email":"a@b.c"}`))
		r.Header.Set("Content-Type", ct)
		_, err := qjson.DecodeRequest[body](r)
		var de *qjson.Error
		if !errors.As(err, &de) || de.Code != qjson.CodeUnsupportedMediaType {
			t.Errorf("%q: want unsupported_media_type, got %v", ct, err)
		}
	}
}

// encoding/json cannot set an embedded pointer to a struct of an
// unexported type. Strict DecodeInto allocates such embeds before
// decoding, so a valid body decodes (and an unknown key inside it is
// unknown_field); shapes allocation cannot reach — a JSON null for the
// embed, or an embed inside a decoder-created slice element — still
// fail as invalid_json through the recover in DecodeInto, which stays
// the net for them instead of crashing the handler.
type embeddedInner struct {
	A int `json:"a"`
}

type embeddedPtr struct {
	*embeddedInner `json:"e"`
}

func TestDecodeEmbeddedUnexportedPointer(t *testing.T) {
	for _, tc := range []struct {
		in    string
		wantA int
	}{
		{`{"e":{"a":1}}`, 1},
		{`{"e":{}}`, 0},
		{`{}`, 0},
	} {
		var v embeddedPtr
		if err := qjson.DecodeInto(&v, strings.NewReader(tc.in)); err != nil {
			t.Errorf("%s: a valid body must decode, got %v", tc.in, err)
			continue
		}
		if v.A != tc.wantA {
			t.Errorf("%s: A = %d, want %d", tc.in, v.A, tc.wantA)
		}
	}

	var de *qjson.Error
	err := qjson.DecodeInto(&embeddedPtr{}, strings.NewReader(`{"e":{"unknown":1}}`))
	if !errors.As(err, &de) || de.Code != qjson.CodeUnknownField {
		t.Errorf("unknown key inside the embed: want unknown_field, got %v", err)
	}

	for _, in := range []string{
		`{"e":null}`,
		`{"e":1}`,
	} {
		var v embeddedPtr
		err := qjson.DecodeInto(&v, strings.NewReader(in))
		if !errors.As(err, &de) || de.Code != qjson.CodeInvalidJSON {
			t.Errorf("%s: want invalid_json, got %v", in, err)
		}
		if de != nil && de.Err == nil {
			t.Errorf("%s: the underlying error must stay reachable through Err", in)
		}
	}

	var outer struct {
		D embeddedPtr `json:"d"`
	}
	if err := qjson.DecodeInto(&outer, strings.NewReader(`{"d":{"e":{"a":1}}}`)); err != nil {
		t.Errorf("nested: a valid nested body must decode, got %v", err)
	} else if outer.D.A != 1 {
		t.Errorf("nested: A = %d, want 1", outer.D.A)
	}

	// AllowUnknownFields relaxes only the unknown-key policy: a body of
	// known fields must decode identically, pre-allocation included.
	var allowTagged embeddedPtr
	if err := qjson.DecodeInto(&allowTagged, strings.NewReader(`{"e":{"a":2}}`), qjson.AllowUnknownFields()); err != nil {
		t.Errorf("allow tagged embed: %v", err)
	} else if allowTagged.A != 2 {
		t.Errorf("allow tagged embed: A = %d, want 2", allowTagged.A)
	}
	type flatOuter struct {
		*embeddedInner
		B int `json:"b"`
	}
	var allowFlat flatOuter
	if err := qjson.DecodeInto(&allowFlat, strings.NewReader(`{"a":3,"b":4}`), qjson.AllowUnknownFields()); err != nil {
		t.Errorf("allow flat embed: %v", err)
	} else if allowFlat.A != 3 || allowFlat.B != 4 {
		t.Errorf("allow flat embed: got %+v, want A=3 B=4", allowFlat)
	}

	// An embed inside a slice element is created by the decoder itself,
	// beyond the pre-allocation walk: the recover is the net.
	var sliceDTO struct {
		Items []embeddedPtr `json:"items"`
	}
	err = qjson.DecodeInto(&sliceDTO, strings.NewReader(`{"items":[{"e":{"a":1}}]}`))
	if !errors.As(err, &de) || de.Code != qjson.CodeInvalidJSON {
		t.Errorf("slice element embed: want invalid_json, got %v", err)
	}

	// A pointer already set is decoded normally.
	var v embeddedPtr
	if err := qjson.DecodeInto(&v, strings.NewReader(`{}`)); err != nil {
		t.Fatalf("empty object: %v", err)
	}
	v.embeddedInner = &embeddedInner{}
	if err := qjson.DecodeInto(&v, strings.NewReader(`{"e":{"a":2}}`)); err != nil {
		t.Fatalf("pre-filled pointer: %v", err)
	}
	if v.A != 2 {
		t.Errorf("pre-filled pointer not updated: %+v", v)
	}
}

type boomUnmarshaler struct{}

func (boomUnmarshaler) UnmarshalJSON([]byte) error { panic("boom") }

// Only the reflect panics of encoding/json are recovered: a panic from the
// caller's own UnmarshalJSON still propagates.
func TestDecodeUserPanicPropagates(t *testing.T) {
	panicked := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				panicked = true
				if r != "boom" {
					t.Errorf("want the user panic, got %v", r)
				}
			}
		}()
		var v struct {
			B boomUnmarshaler `json:"b"`
		}
		_ = qjson.DecodeInto(&v, strings.NewReader(`{"b":1}`))
	}()
	if !panicked {
		t.Fatal("a panic from UnmarshalJSON must propagate")
	}
}
