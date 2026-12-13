package qlx

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/noobmaisfier/qlx/qt"
)

func TestInlineLiteralEdges(t *testing.T) {
	ok := map[string]any{
		`'-0'::float8`:                         math.Copysign(0, -1),
		`0::float8`:                            0.0,
		`(-1.5)::float8`:                       -1.5,
		`1e+21::float8`:                        1e21,
		`0.1::float4`:                          float32(0.1),
		`(-1.5)::float4`:                       float32(-1.5),
		`'NaN'::float8`:                        math.NaN(),
		`'-Infinity'::float8`:                  math.Inf(-1),
		`(-9223372036854775808)`:               int64(math.MinInt64),
		`18446744073709551615`:                 uint64(math.MaxUint64),
		`'0001-01-01T00:00:00Z'::timestamptz`:  time.Time{},
		`'12000-01-01T00:00:00Z'::timestamptz`: time.Date(12000, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	for want, v := range ok {
		if got, err := inlineLiteral(v); err != nil || got != want {
			t.Errorf("%v: got %q, %v; want %q", v, got, err, want)
		}
	}
	if _, err := inlineLiteral(time.Date(-5, 1, 1, 0, 0, 0, 0, time.UTC)); !errors.Is(err, ErrParams) {
		t.Errorf("BC time: %v", err)
	}
	plus14 := time.FixedZone("UTC+14", 14*3600)
	if _, err := inlineLiteral(time.Date(1, 1, 1, 5, 0, 0, 0, plus14)); !errors.Is(err, ErrParams) {
		t.Errorf("year 1 +14h (year 0 in UTC): %v", err)
	}
}

// A nil slice of any element type is SQL NULL (as a nil []byte already
// is); only a non-nil empty slice is an empty array, which is refused.
func TestInlineLiteralNilSlice(t *testing.T) {
	type names []string
	ok := map[string]any{
		"[]string nil":       []string(nil),
		"[]int64 nil":        []int64(nil),
		"named slice nil":    names(nil),
		"qt.Some nil slice":  qt.Some([]string(nil)),
		"qt.Null valid nil":  qt.Null[[]int]{Valid: true, V: nil},
		"nested nil element": [][]string{nil, {"a"}},
	}
	want := map[string]string{
		"nested nil element": `ARRAY[NULL, ARRAY['a']]`,
	}
	for name, v := range ok {
		w := "NULL"
		if s, nested := want[name]; nested {
			w = s
		}
		if got, err := inlineLiteral(v); err != nil || got != w {
			t.Errorf("%s: got %q, %v; want %q", name, got, err, w)
		}
	}
	for name, v := range map[string]any{
		"[]string empty": []string{},
		"[]int64 empty":  []int64{},
	} {
		if got, err := inlineLiteral(v); !errors.Is(err, ErrParams) {
			t.Errorf("%s: got %q, %v; want ErrParams", name, got, err)
		}
	}
}

// A nil []byte is SQL NULL (as it is when bound as a parameter); only a
// non-nil empty slice is the empty bytea.
func TestInlineLiteralByteSlice(t *testing.T) {
	cases := []struct {
		v    any
		want string
	}{
		{[]byte(nil), "NULL"},
		{qt.Null[[]byte]{Valid: true, V: nil}, "NULL"},
		{qt.None[[]byte](), "NULL"},
		{[]byte{}, "decode('', 'hex')"},
		{[]byte{0xde, 0xad}, "decode('dead', 'hex')"},
	}
	for _, c := range cases {
		if got, err := inlineLiteral(c.v); err != nil || got != c.want {
			t.Errorf("%#v: got %q, %v; want %q", c.v, got, err, c.want)
		}
	}
}
