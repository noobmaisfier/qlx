package pgxexec

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	qlx "github.com/noobmaisfier/qlx"
	"github.com/noobmaisfier/qlx/qt"
)

// qt.Range holds NULL (its Null field), so VerifyRow must not call a nullable
// range column unreadable; a plain int32 still cannot hold it.
func TestAcceptsNullForRange(t *testing.T) {
	var r qt.Range[int32]
	var n int32
	var m qt.Multirange[int32]
	if !acceptsNull(&r) || !acceptsNull(&m) {
		t.Error("a range or multirange can hold NULL")
	}
	if acceptsNull(&n) {
		t.Error("an int32 cannot hold NULL")
	}
}

func TestAcceptsNullForPGType(t *testing.T) {
	var arr pgtype.Array[int32]
	var rng pgtype.Range[int32]
	var mr pgtype.Multirange[pgtype.Range[int32]]
	var iv pgtype.Interval
	for _, target := range []any{&arr, &rng, &mr, &iv} {
		if !acceptsNull(target) {
			t.Errorf("%T must accept NULL", target)
		}
	}
}

func TestJitteredWaitBounded(t *testing.T) {
	maxWait := 100 * time.Millisecond
	for i := 0; i < 200; i++ {
		if got := jitteredWait(maxWait, maxWait); got < maxWait || got > maxWait {
			t.Fatalf("jitteredWait(%v, %v) = %v, want <= %v", maxWait, maxWait, got, maxWait)
		}
		if got := jitteredWait(40*time.Millisecond, maxWait); got < 40*time.Millisecond || got > maxWait {
			t.Fatalf("jitteredWait(40ms, 100ms) = %v, out of [40ms, 100ms]", got)
		}
	}
}

// fakeVerifyDB is a Describer+queryer whose catalog queries fail, to prove
// VerifyRow/checkNullability surface that instead of silently passing.
type fakeVerifyDB struct {
	fields  []pgconn.FieldDescription
	rows    pgx.Rows
	queryEr error
}

func (f fakeVerifyDB) Prepare(context.Context, string, string) (*pgconn.StatementDescription, error) {
	return &pgconn.StatementDescription{Fields: f.fields}, nil
}

func (f fakeVerifyDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return f.rows, f.queryEr
}

type fakeCatalogRows struct {
	pgx.Rows
	nexts   int
	scanErr error
}

func (r *fakeCatalogRows) Next() bool {
	if r.nexts > 0 {
		r.nexts--
		return true
	}
	return false
}
func (r *fakeCatalogRows) Scan(...any) error { return r.scanErr }
func (r *fakeCatalogRows) Err() error        { return nil }
func (r *fakeCatalogRows) Close()            {}

var errCatalogBoom = errors.New("catalog boom")

func TestVerifyRowPropagatesLoadTypesError(t *testing.T) {
	db := fakeVerifyDB{
		fields:  []pgconn.FieldDescription{{Name: "id", DataTypeOID: pgtype.Int8OID}},
		queryEr: errCatalogBoom,
	}
	err := VerifyRow[int64](context.Background(), db, qlx.Stmt{SQL: "SELECT id"})
	if err == nil || !errors.Is(err, errCatalogBoom) || !strings.Contains(err.Error(), "loading types") {
		t.Fatalf("VerifyRow with failing catalog load = %v, want the wrapped load error", err)
	}
}

func TestCheckNullabilityPropagatesCatalogErrors(t *testing.T) {
	sd := &pgconn.StatementDescription{Fields: []pgconn.FieldDescription{
		{Name: "id", TableOID: 12345, TableAttributeNumber: 1},
	}}
	var plain int64
	targets := []any{&plain} // cannot hold NULL, so the check runs

	db := fakeVerifyDB{queryEr: errCatalogBoom}
	errs := checkNullability(context.Background(), db, sd, targets)
	if len(errs) != 1 || !errors.Is(errs[0], errCatalogBoom) || !strings.Contains(errs[0].Error(), "checking column nullability") {
		t.Fatalf("query error: errs = %v", errs)
	}

	db = fakeVerifyDB{rows: &fakeCatalogRows{nexts: 1, scanErr: errCatalogBoom}}
	errs = checkNullability(context.Background(), db, sd, targets)
	if len(errs) != 1 || !errors.Is(errs[0], errCatalogBoom) {
		t.Fatalf("scan error: errs = %v", errs)
	}
}

func TestDuplicateStructFieldRejected(t *testing.T) {
	type innerA struct{ ID int64 }
	type innerB struct{ ID int64 }
	type embedded struct {
		innerA
		innerB
	}
	if _, err := buildPlan(reflect.TypeFor[embedded](), []string{"id"}); err == nil {
		t.Fatal("expected error for embedded structs sharing column id")
	}

	type tagged struct {
		ID     int64
		UserID int64 `db:"id"`
	}
	if _, err := buildPlan(reflect.TypeFor[tagged](), []string{"id"}); err == nil {
		t.Fatal("expected error for tagged duplicate column id")
	}
}
