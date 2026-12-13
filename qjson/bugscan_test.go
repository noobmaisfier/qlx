package qjson_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/noobmaisfier/qlx/qjson"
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
	v, err := qjson.Decode[selfShaper](strings.NewReader(`{"a":1,"extra":2}`))
	if err != nil {
		t.Fatalf("Decode cyclic JSONInner: %v", err)
	}
	if v.A != 1 {
		t.Fatalf("got %+v", v)
	}
}
