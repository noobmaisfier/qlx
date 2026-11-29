package pgxexec

import (
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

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
