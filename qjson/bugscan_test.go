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

type selfShaper struct {
	A int `json:"a"`
}

func (selfShaper) JSONInner() reflect.Type { return reflect.TypeFor[selfShaper]() }

func (s *selfShaper) UnmarshalJSON(b []byte) error {
	type alias selfShaper
	return json.Unmarshal(b, (*alias)(s))
}

func TestCyclicJSONInnerDoesNotOverflowStack(t *testing.T) {
	v, err := qjson.Decode[selfShaper](strings.NewReader(`{"a":1}`))
	if err != nil {
		t.Fatalf("Decode cyclic JSONInner: %v", err)
	}
	if v.A != 1 {
		t.Fatalf("got %+v", v)
	}
	_, err = qjson.Decode[selfShaper](strings.NewReader(`{"a":1,"extra":2}`))
	var e *qjson.Error
	if !errors.As(err, &e) || e.Code != qjson.CodeUnknownField || e.Field != "extra" {
		t.Fatalf("expected unknown_field extra on cyclic JSONInner, got %v", err)
	}
}

type plainCyclicShaper struct {
	A int `json:"a"`
}

func (plainCyclicShaper) JSONInner() reflect.Type { return reflect.TypeFor[plainCyclicShaper]() }

func TestPlainCyclicJSONInnerChecksOwnUnknownFields(t *testing.T) {
	_, err := qjson.Decode[plainCyclicShaper](strings.NewReader(`{"a":1,"extra":2}`))
	var e *qjson.Error
	if !errors.As(err, &e) || e.Code != qjson.CodeUnknownField || e.Field != "extra" {
		t.Fatalf("expected unknown_field extra, got %v", err)
	}
}

type testIDSpace struct{}

func (testIDSpace) IDSpace() string { return "test" }

type unexpEmbed struct {
	Name string `json:"name"`
}

type dtoWithUnexpEmbed struct {
	*unexpEmbed
	ID qt.ID[testIDSpace] `json:"id"`
}

func TestErrorFieldAllocatesUnexportedEmbedPointers(t *testing.T) {
	_, err := qjson.Decode[dtoWithUnexpEmbed](strings.NewReader(`{"name":"alice","id":"not-a-valid-id"}`))
	var e *qjson.Error
	if !errors.As(err, &e) {
		t.Fatalf("expected *qjson.Error, got %v", err)
	}
	if e.Field != "id" {
		t.Fatalf("expected failing field %q, got %q (err=%v)", "id", e.Field, e)
	}
}
