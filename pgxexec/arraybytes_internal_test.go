package pgxexec

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/noobmaisfier/qlx/qt"
)

// typedRows is a pgx.Rows carrying only what newRowScanner reads: the field
// descriptions and the type map. The embedded interface is nil, so any other
// method would panic; TypeMap is overridden because the validation does read it.
type typedRows struct {
	pgx.Rows
	fds []pgconn.FieldDescription
	m   *pgtype.Map
}

func (r typedRows) FieldDescriptions() []pgconn.FieldDescription { return r.fds }
func (r typedRows) TypeMap() *pgtype.Map                         { return r.m }

func fd(name string, oid uint32) pgconn.FieldDescription {
	return pgconn.FieldDescription{Name: name, DataTypeOID: oid}
}

// An exact []byte destination must be refused for an array column: pgx's early
// plan would hand it the text literal or the elements' bytes without an error.
func TestCheckArrayIntoByteSlice(t *testing.T) {
	m := pgtype.NewMap()
	RegisterRangeTypes(m)
	bs := reflect.TypeFor[[]byte]()

	cases := []struct {
		name string
		fds  []pgconn.FieldDescription
		ts   []reflect.Type
		want string // substring of the error, "" for none
	}{
		{"int4[] into []byte", []pgconn.FieldDescription{fd("v", pgtype.Int4ArrayOID)}, []reflect.Type{bs}, "cannot be read into []byte"},
		{"bytea into []byte", []pgconn.FieldDescription{fd("v", pgtype.ByteaOID)}, []reflect.Type{bs}, ""},
		{"text into []byte", []pgconn.FieldDescription{fd("v", pgtype.TextOID)}, []reflect.Type{bs}, ""},
		{"bytea[] into [][]byte", []pgconn.FieldDescription{fd("v", pgtype.ByteaArrayOID)}, []reflect.Type{reflect.TypeFor[[][]byte]()}, ""},
		{"int4[] into [][]byte", []pgconn.FieldDescription{fd("v", pgtype.Int4ArrayOID)}, []reflect.Type{reflect.TypeFor[[][]byte]()}, ""},
		{"unknown OID into []byte", []pgconn.FieldDescription{fd("v", 999999)}, []reflect.Type{bs}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := checkArrayIntoByteSlice(m, c.fds, c.ts)
			if c.want == "" {
				if err != nil {
					t.Fatalf("err = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if !strings.Contains(err.Error(), `"v"`) || !strings.Contains(err.Error(), "1007") {
				t.Errorf("err = %v, want the column name and the OID", err)
			}
		})
	}
}

// newRowScanner has the OIDs (rows.FieldDescriptions) the cached planFor key
// does not: the check must run for the scalar []byte mode and for a []byte
// struct field, but leave bytea alone.
func TestRowScannerRefusesArrayIntoByteSlice(t *testing.T) {
	m := pgtype.NewMap()
	RegisterRangeTypes(m)
	arr := typedRows{fds: []pgconn.FieldDescription{fd("v", pgtype.Int4ArrayOID)}, m: m}
	if _, err := newRowScanner[[]byte](arr); err == nil || !strings.Contains(err.Error(), "cannot be read into []byte") {
		t.Errorf("scalar []byte over int4[]: err = %v", err)
	}
	type bytesField struct {
		V []byte `db:"v"`
	}
	if _, err := newRowScanner[bytesField](arr); err == nil || !strings.Contains(err.Error(), "cannot be read into []byte") {
		t.Errorf("struct{V []byte} over int4[]: err = %v", err)
	}
	byteaRows := typedRows{fds: []pgconn.FieldDescription{fd("v", pgtype.ByteaOID)}, m: m}
	if _, err := newRowScanner[[]byte](byteaRows); err != nil {
		t.Errorf("scalar []byte over bytea: %v", err)
	}
	if _, err := newRowScanner[bytesField](byteaRows); err != nil {
		t.Errorf("struct{V []byte} over bytea: %v", err)
	}
}

// A slice element with its own text form (qt.Multirange) is one array element,
// not a dimension: the arrayLiteral fallback must accept it. [][]byte and
// [][]int32 stay on pgx's multi-dimensional path.
func TestArrayLiteralMultirangeElements(t *testing.T) {
	if _, _, ok := tryWrapArrayLiteral([]qt.Multirange[int32]{{}}); !ok {
		t.Error("[]qt.Multirange must be planned as an array literal")
	}
	if _, _, ok := tryWrapArrayLiteral([]qt.Null[qt.Multirange[int32]]{{}}); !ok {
		t.Error("[]qt.Null[qt.Multirange] must be planned as an array literal")
	}
	if _, _, ok := tryWrapArrayLiteral([][]byte{{1}}); ok {
		t.Error("[][]byte must keep pgx's multi-dimensional plan")
	}
	if _, _, ok := tryWrapArrayLiteral([][]int32{{1}}); ok {
		t.Error("[][]int32 must keep pgx's multi-dimensional plan")
	}
	if _, _, ok := tryWrapArrayLiteral([]byte{1}); ok {
		t.Error("[]byte must not be planned as an array literal")
	}
}
