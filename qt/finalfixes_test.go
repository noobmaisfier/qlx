package qt_test

import (
	"encoding/json"
	"testing"

	"github.com/noobmaisfier/qlx/qt"
)

type reuseSettings struct {
	Dark string `json:"dark"`
	N    int    `json:"n"`
}

// A JSON null into a reused JSONB zeroes the document instead of leaving
// the previous contents (encoding/json ignores null for structs), also
// through a nested JSONB, and qt types keep their own null meaning.
func TestJSONBUnmarshalNullZeroesReusedReceiver(t *testing.T) {
	j := qt.JSONOf(reuseSettings{Dark: "dark", N: 3})
	if err := json.Unmarshal([]byte("null"), &j); err != nil {
		t.Fatal(err)
	}
	if j.V != (reuseSettings{}) {
		t.Errorf("after null: got %+v, want zero", j.V)
	}

	inner := qt.JSONOf(qt.JSONOf(reuseSettings{Dark: "dark", N: 3}))
	if err := inner.Scan("null"); err != nil {
		t.Fatal(err)
	}
	if inner.V.V != (reuseSettings{}) {
		t.Errorf("nested after null: got %+v, want zero", inner.V.V)
	}

	one := int64(1)
	r := qt.JSONB[qt.Range[int64]]{V: qt.Range[int64]{Lower: &one}}
	if err := json.Unmarshal([]byte("null"), &r); err != nil {
		t.Fatal(err)
	}
	if !r.V.Null {
		t.Errorf("range after null: got %+v, want Null", r.V)
	}
}

// Multirange JSON refuses NULL and empty elements, like Value does.
func TestMultirangeJSONRefusesNullAndEmptyElements(t *testing.T) {
	for name, m := range map[string]qt.Multirange[int64]{
		"null element":  {{Null: true}},
		"empty element": {{Empty: true}},
	} {
		if _, err := json.Marshal(m); err == nil {
			t.Errorf("%s: marshal accepted", name)
		}
	}
	for _, body := range []string{`[null]`, `[{"empty":true}]`} {
		var m qt.Multirange[int64]
		if err := json.Unmarshal([]byte(body), &m); err == nil {
			t.Errorf("%s: unmarshal accepted into %v", body, m)
		}
	}
}

// A nil *Null[T] used as a range writer panics with the clear qt message,
// not a nil dereference.
func TestNilNullRangeWriterPanicsClearly(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("want panic")
		}
		if s, _ := r.(string); s == "" || len(s) < 10 {
			t.Errorf("panic = %v, want a descriptive qt message", r)
		}
	}()
	var n *qt.Null[qt.Range[int64]]
	n.RangeSetNull()
}

// Array elements are validated locally: an out-of-domain TimeOfDay or ID
// inside a slice must error from Value, not smuggle its text into an
// array literal the server would accept silently (ID) or misparse.
func TestArrayValueValidatesElements(t *testing.T) {
	if _, err := qt.Some([]qt.TimeOfDay{-1}).Value(); err == nil {
		t.Error("[]TimeOfDay{-1}: want error")
	}
	if _, err := qt.Some([]dtoUserID{qt.IDOf[dtoSpace](1 << 48)}).Value(); err == nil {
		t.Error("[]ID past range: want error")
	}
	// Valid elements still encode.
	if v, err := qt.Some([]qt.TimeOfDay{3600_000_000}).Value(); err != nil || v == nil {
		t.Errorf("valid: v=%v err=%v", v, err)
	}
}
