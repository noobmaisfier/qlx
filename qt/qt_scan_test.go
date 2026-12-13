package qt_test

import (
	"bytes"
	"net/netip"
	"testing"

	"github.com/noobmaisfier/qlx/qt"
)

func TestNullScanTextSources(t *testing.T) {
	var a qt.Null[netip.Addr]
	if err := a.Scan("10.0.0.1"); err != nil || !a.Valid || a.V != netip.MustParseAddr("10.0.0.1") {
		t.Fatalf("addr: %v %+v", err, a)
	}
	if err := a.Scan("10.0.0.1/32"); err != nil || a.V != netip.MustParseAddr("10.0.0.1") {
		t.Fatalf("host mask: %v %+v", err, a)
	}
	if err := a.Scan("10.0.0.0/8"); err == nil {
		t.Fatal("network accepted as address")
	}
	var p qt.Null[netip.Prefix]
	if err := p.Scan([]byte("10.0.0.0/8")); err != nil || !p.Valid || p.V != netip.MustParsePrefix("10.0.0.0/8") {
		t.Fatalf("prefix: %v %+v", err, p)
	}
	var u qt.Null[[16]byte]
	if err := u.Scan("00112233-4455-6677-8899-aabbccddeeff"); err != nil || !u.Valid || u.V[0] != 0 || u.V[15] != 0xff {
		t.Fatalf("uuid: %v %+v", err, u)
	}
	if err := a.Scan(nil); err != nil || a.Valid {
		t.Fatalf("nil: %v %+v", err, a)
	}
	if err := a.Scan("not an ip"); err == nil {
		t.Fatal("bad address accepted")
	}
	var s qt.Null[string]
	if err := s.Scan("x"); err != nil || s.V != "x" {
		t.Fatal(err)
	}
}

func TestNullValueExtendedTypes(t *testing.T) {
	if v, err := qt.Some(netip.MustParseAddr("10.0.0.1")).Value(); err != nil || v != "10.0.0.1" {
		t.Errorf("netip.Addr: %v %v", v, err)
	}
	if _, err := qt.Some(netip.Addr{}).Value(); err == nil {
		t.Error("invalid netip.Addr must fail")
	}
	if v, err := qt.Some(netip.MustParsePrefix("10.0.0.0/8")).Value(); err != nil || v != "10.0.0.0/8" {
		t.Errorf("netip.Prefix: %v %v", v, err)
	}
	var uuid [16]byte
	uuid[0], uuid[15] = 0x12, 0xef
	if v, err := qt.Some(uuid).Value(); err != nil || v != "12000000-0000-0000-0000-0000000000ef" {
		t.Errorf("[16]byte: %v %v", v, err)
	}
	if v, err := qt.Some([]int32{1, 2}).Value(); err != nil || v != `{"1","2"}` {
		t.Errorf("[]int32: %v %v", v, err)
	}
	if v, err := qt.Some([]qt.Null[int32]{qt.Some(int32(1)), qt.None[int32]()}).Value(); err != nil || v != `{"1",NULL}` {
		t.Errorf("[]qt.Null[int32]: %v %v", v, err)
	}
	if v, err := qt.Some([]byte{1, 2}).Value(); err != nil || !bytes.Equal(v.([]byte), []byte{1, 2}) {
		t.Errorf("[]byte: %v %v", v, err)
	}
	if v, err := qt.Some([]int32(nil)).Value(); err != nil || v != nil {
		t.Errorf("nil slice: %v %v", v, err)
	}
	if _, err := qt.Some(map[string]int{"a": 1}).Value(); err == nil {
		t.Error("map should fail Value()")
	}
	if v, err := qt.Some(qt.Numeric("12.34")).Value(); err != nil || v != "12.34" {
		t.Errorf("qt.Numeric: %v %v", v, err)
	}
}

// A Valid Null holding a nil slice or a nil map is SQL NULL in Value: the
// untyped nil, not a typed nil []byte the default converter returns, and
// not an error (the converter refuses maps). An empty non-nil []byte is a
// present empty value and stays distinct.
func TestNullValueNilSliceAndMap(t *testing.T) {
	if v, err := qt.Some([]byte(nil)).Value(); err != nil || v != nil {
		t.Errorf("Some([]byte(nil)).Value = %#v %v, want SQL NULL (nil)", v, err)
	}
	if v, err := qt.Some(map[string]int(nil)).Value(); err != nil || v != nil {
		t.Errorf("Some(map(nil)).Value = %#v %v, want SQL NULL (nil)", v, err)
	}
	if v, err := qt.Some(map[string]qt.Null[string](nil)).Value(); err != nil || v != nil {
		t.Errorf("Some(named map nil).Value = %#v %v, want SQL NULL (nil)", v, err)
	}
	if v, err := qt.Some([]byte{}).Value(); err != nil {
		t.Errorf("Some([]byte{}).Value error: %v", err)
	} else if b, ok := v.([]byte); !ok || b == nil || len(b) != 0 {
		t.Errorf("Some([]byte{}).Value = %#v, want a present empty []byte", v)
	}
	// A non-nil map still refuses Value(), as before: maps travel through
	// the pgx codec / QLXArg, not Value's text form.
	if _, err := qt.Some(map[string]int{}).Value(); err == nil {
		t.Error("Some(empty non-nil map).Value accepted")
	}
}
