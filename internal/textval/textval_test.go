package textval_test

import (
	"errors"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/noobmaisfier/qlx/internal/textval"
)

var errCustomText = errors.New("bad custom text")

type customText string

func (c *customText) UnmarshalText(b []byte) error {
	if string(b) == "bad" {
		return errCustomText
	}
	*c = customText("ok:" + string(b))
	return nil
}

type namedInt int16

func TestSupported(t *testing.T) {
	supported := []reflect.Type{
		reflect.TypeFor[string](),
		reflect.TypeFor[bool](),
		reflect.TypeFor[int](),
		reflect.TypeFor[int8](),
		reflect.TypeFor[int16](),
		reflect.TypeFor[int32](),
		reflect.TypeFor[int64](),
		reflect.TypeFor[uint](),
		reflect.TypeFor[uint8](),
		reflect.TypeFor[uint16](),
		reflect.TypeFor[uint32](),
		reflect.TypeFor[uint64](),
		reflect.TypeFor[float32](),
		reflect.TypeFor[float64](),
		reflect.TypeFor[namedInt](),
		reflect.TypeFor[time.Duration](),
		reflect.TypeFor[*time.Duration](),
		reflect.TypeFor[*int](),
		reflect.TypeFor[**int](),
		reflect.TypeFor[customText](),
		reflect.TypeFor[*customText](),
	}
	for _, typ := range supported {
		if !textval.Supported(typ) {
			t.Errorf("Supported(%v) = false, want true", typ)
		}
	}

	unsupported := []reflect.Type{
		nil,
		reflect.TypeFor[[]byte](),
		reflect.TypeFor[[]string](),
		reflect.TypeFor[struct{}](),
		reflect.TypeFor[map[string]string](),
		reflect.TypeFor[any](),
		reflect.TypeFor[uintptr](),
		reflect.TypeFor[complex128](),
	}
	for _, typ := range unsupported {
		if textval.Supported(typ) {
			t.Errorf("Supported(%v) = true, want false", typ)
		}
	}
}

func TestSetValid(t *testing.T) {
	var s string
	if err := textval.Set(reflect.ValueOf(&s).Elem(), "hello"); err != nil || s != "hello" {
		t.Fatalf("string: %q %v", s, err)
	}

	var b bool
	if err := textval.Set(reflect.ValueOf(&b).Elem(), "true"); err != nil || !b {
		t.Fatalf("bool: %v %v", b, err)
	}

	var i8 int8
	if err := textval.Set(reflect.ValueOf(&i8).Elem(), "-128"); err != nil || i8 != -128 {
		t.Fatalf("int8: %d %v", i8, err)
	}

	var ni namedInt
	if err := textval.Set(reflect.ValueOf(&ni).Elem(), "42"); err != nil || ni != 42 {
		t.Fatalf("namedInt: %d %v", ni, err)
	}

	var u8 uint8
	if err := textval.Set(reflect.ValueOf(&u8).Elem(), "255"); err != nil || u8 != 255 {
		t.Fatalf("uint8: %d %v", u8, err)
	}

	var f32 float32
	if err := textval.Set(reflect.ValueOf(&f32).Elem(), "-1.5e2"); err != nil || f32 != -150 {
		t.Fatalf("float32: %v %v", f32, err)
	}

	var f64 float64
	if err := textval.Set(reflect.ValueOf(&f64).Elem(), ".25"); err != nil || f64 != 0.25 {
		t.Fatalf("float64: %v %v", f64, err)
	}

	var d time.Duration
	if err := textval.Set(reflect.ValueOf(&d).Elem(), "1h30m"); err != nil || d != 90*time.Minute {
		t.Fatalf("duration: %v %v", d, err)
	}

	var dp *time.Duration
	if err := textval.Set(reflect.ValueOf(&dp).Elem(), "45s"); err != nil || dp == nil || *dp != 45*time.Second {
		t.Fatalf("*duration: %v %v", dp, err)
	}

	var ppi **int
	if err := textval.Set(reflect.ValueOf(&ppi).Elem(), "7"); err != nil || ppi == nil || *ppi == nil || **ppi != 7 {
		t.Fatalf("**int: %v %v", ppi, err)
	}

	var ct customText
	if err := textval.Set(reflect.ValueOf(&ct).Elem(), "abc"); err != nil || ct != "ok:abc" {
		t.Fatalf("customText: %q %v", ct, err)
	}
}

func TestSetRejectsInvalidAndSpecialValues(t *testing.T) {
	var f64 float64
	for _, raw := range []string{
		"NaN", "nan", "Inf", "+Inf", "-Inf", "Infinity", "-infinity",
		"1_000", "1_0.5", "0x1p2", "0X1.8p0", "1e500", "abc", "",
	} {
		err := textval.Set(reflect.ValueOf(&f64).Elem(), raw)
		if err == nil {
			t.Errorf("float64(%q): accepted (%v), want error", raw, f64)
			continue
		}
		if err.Error() != "must be a number" {
			t.Errorf("float64(%q): got %q, want %q", raw, err.Error(), "must be a number")
		}
	}

	var f32 float32
	if err := textval.Set(reflect.ValueOf(&f32).Elem(), "1e40"); err == nil || !errors.Is(err, strconv.ErrRange) {
		t.Errorf("float32 overflow: got %v, want ErrRange", err)
	}

	var b bool
	err := textval.Set(reflect.ValueOf(&b).Elem(), "maybe")
	if err == nil || err.Error() != "must be a boolean" || !errors.Is(err, strconv.ErrSyntax) {
		t.Fatalf("bool invalid: %v", err)
	}
	if errors.Unwrap(err) != strconv.ErrSyntax {
		t.Fatalf("bool unwrap = %T (%v), want strconv.ErrSyntax", errors.Unwrap(err), errors.Unwrap(err))
	}

	var i8 int8
	if err := textval.Set(reflect.ValueOf(&i8).Elem(), "200"); err == nil || !errors.Is(err, strconv.ErrRange) {
		t.Errorf("int8 overflow: %v", err)
	}
	if err := textval.Set(reflect.ValueOf(&i8).Elem(), "1_0"); err == nil || !errors.Is(err, strconv.ErrSyntax) {
		t.Errorf("int8 underscore: %v", err)
	}

	var u uint
	if err := textval.Set(reflect.ValueOf(&u).Elem(), "-1"); err == nil || err.Error() != "must be a non-negative integer" {
		t.Errorf("uint negative: %v", err)
	}

	var d time.Duration
	if err := textval.Set(reflect.ValueOf(&d).Elem(), "soon"); err == nil || err.Error() != "must be a duration such as 90s or 1h30m" {
		t.Errorf("duration invalid: %v", err)
	}

	var ct customText
	if err := textval.Set(reflect.ValueOf(&ct).Elem(), "bad"); !errors.Is(err, errCustomText) || err.Error() != errCustomText.Error() {
		t.Errorf("customText error: %v", err)
	}

	existing := 9
	pi := &existing
	if err := textval.Set(reflect.ValueOf(&pi).Elem(), "nope"); err == nil || pi != &existing || *pi != 9 {
		t.Errorf("failed parse mutated existing pointer: pi=%v *pi=%d err=%v", pi, *pi, err)
	}

	var bad []byte
	if err := textval.Set(reflect.ValueOf(&bad).Elem(), "x"); err == nil {
		t.Errorf("unsupported []byte accepted")
	}
}

func TestErrorZero(t *testing.T) {
	var e textval.Error
	if e.Error() != "invalid value" || e.Unwrap() != nil {
		t.Fatalf("zero Error: %q %v", e.Error(), e.Unwrap())
	}
}
