package pgtext

import "testing"

type namedBytes []byte
type namedUUID [16]byte
type namedString string
type namedInt int64

func TestElemAndLiterals(t *testing.T) {
	for _, c := range []struct {
		in   any
		want string
		null bool
	}{
		{int32(-7), "-7", false}, {"a\"b", "a\"b", false}, {true, "t", false},
		{[]byte{1, 2}, `\x0102`, false}, {nil, "", true}, {(*int)(nil), "", true},
		{[16]byte{0, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}, "00112233-4455-6677-8899-aabbccddeeff", false},
		{namedBytes{0xde, 0xad}, `\xdead`, false},
		// A nil slice is SQL NULL; an empty non-nil slice is an empty bytea.
		{namedBytes(nil), "", true}, {[]byte(nil), "", true},
		{namedBytes{}, `\x`, false}, {[]byte{}, `\x`, false},
		{namedUUID{0, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}, "00112233-4455-6677-8899-aabbccddeeff", false},
		{namedString("hi"), "hi", false}, {namedInt(-3), "-3", false},
	} {
		got, null, err := Elem(c.in)
		if err != nil || got != c.want || null != c.null {
			t.Errorf("Elem(%#v) = %q %v %v, want %q %v", c.in, got, null, err, c.want, c.null)
		}
	}
	if s, _ := ArrayElem("a\\b\"c"); s != `"a\\b\"c"` {
		t.Errorf("ArrayElem quoting: %s", s)
	}
	if s, _ := RangeLiteral(false, 1, nil, true, true); s != `["1",)` {
		t.Errorf("unbounded upper keeps ')': %s", s)
	}
	if s, _ := RangeLiteral(true, nil, nil, false, false); s != "empty" {
		t.Errorf("empty: %s", s)
	}
	if s, err := RangeLiteral(false, (*int)(nil), 5, true, true); err != nil || s != `(,"5"]` {
		t.Errorf("typed-nil lower bound: %q %v", s, err)
	}
	// Nil byte slices are NULL elements / unbounded bounds, like nil pointers.
	if s, err := ArrayElem(namedBytes(nil)); err != nil || s != "NULL" {
		t.Errorf("ArrayElem(namedBytes(nil)) = %q %v, want NULL", s, err)
	}
	if s, err := ArrayElem([]byte(nil)); err != nil || s != "NULL" {
		t.Errorf("ArrayElem([]byte(nil)) = %q %v, want NULL", s, err)
	}
	if s, err := RangeLiteral(false, namedBytes(nil), 5, true, true); err != nil || s != `(,"5"]` {
		t.Errorf("nil-bytes lower bound: %q %v, want unbounded", s, err)
	}
	if s, err := ArrayElem(namedBytes{}); err != nil || s != `"\\x"` {
		t.Errorf("ArrayElem(empty namedBytes) = %q %v, want empty bytea", s, err)
	}
}
