package pgxexec

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	qlx "github.com/noobmaisfier/qlx"
)

// fakeBatchRows is a pgx.Rows over canned values: enough for the batch
// readers (FieldDescriptions/TypeMap for the scanner setup, Next/Scan/Err
// for collecting). Scan assigns by reflection, so planned struct fields
// (unsafe targets) and positional targets both land.
type fakeBatchRows struct {
	pgx.Rows
	fds  []pgconn.FieldDescription
	m    *pgtype.Map
	vals [][]any
	idx  int
	cur  []any
}

func (r *fakeBatchRows) FieldDescriptions() []pgconn.FieldDescription { return r.fds }
func (r *fakeBatchRows) TypeMap() *pgtype.Map                         { return r.m }
func (r *fakeBatchRows) Err() error                                   { return nil }
func (r *fakeBatchRows) Close()                                       {}
func (r *fakeBatchRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }

func (r *fakeBatchRows) Next() bool {
	if r.idx >= len(r.vals) {
		return false
	}
	r.cur = r.vals[r.idx]
	r.idx++
	return true
}

func (r *fakeBatchRows) Scan(dest ...any) error {
	for i, d := range dest {
		rv := reflect.ValueOf(d)
		if rv.Kind() != reflect.Pointer || rv.IsNil() {
			return fmt.Errorf("fakeBatchRows.Scan: destination %T is not a non-nil pointer", d)
		}
		elem := rv.Elem()
		v := r.cur[i]
		if v == nil {
			elem.Set(reflect.Zero(elem.Type()))
			continue
		}
		vv := reflect.ValueOf(v)
		switch {
		case vv.Type().AssignableTo(elem.Type()):
			elem.Set(vv)
		case vv.Type().ConvertibleTo(elem.Type()):
			elem.Set(vv.Convert(elem.Type()))
		default:
			return fmt.Errorf("fakeBatchRows.Scan: cannot assign %T to %s", v, elem.Type())
		}
	}
	return nil
}

type fakeBatchResults struct{ rows *fakeBatchRows }

func (r fakeBatchResults) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, nil }
func (r fakeBatchResults) Query() (pgx.Rows, error)         { return r.rows, nil }
func (r fakeBatchResults) QueryRow() pgx.Row                { return nil }
func (r fakeBatchResults) Close() error                     { return nil }
func (r fakeBatchResults) Tx() pgx.Tx                       { return nil }

func fakeBatch(fds []pgconn.FieldDescription, vals [][]any) fakeBatchResults {
	m := pgtype.NewMap()
	RegisterRangeTypes(m)
	return fakeBatchResults{rows: &fakeBatchRows{fds: fds, m: m, vals: vals}}
}

// BatchAll/BatchOne (and their Scan forms) feed Stats.rows like All/One:
// every row scanned counts, a one-row read counts its one row.
func TestBatchStatsRows(t *testing.T) {
	Stats.Reset()
	intFds := []pgconn.FieldDescription{fd("v", pgtype.Int8OID)}
	type batchRow struct {
		V int64 `db:"v"`
	}
	got, err := BatchAll[batchRow](fakeBatch(intFds, [][]any{{int64(1)}, {int64(2)}}))
	if err != nil || len(got) != 2 || got[1].V != 2 {
		t.Fatalf("BatchAll = %+v, %v", got, err)
	}
	if n := Stats.Snapshot().RowsScanned; n != 2 {
		t.Errorf("after BatchAll(2 rows): RowsScanned = %d, want 2", n)
	}
	one, err := BatchOne[batchRow](fakeBatch(intFds, [][]any{{int64(3)}}))
	if err != nil || one.V != 3 {
		t.Fatalf("BatchOne = %+v, %v", one, err)
	}
	if n := Stats.Snapshot().RowsScanned; n != 3 {
		t.Errorf("after BatchOne(1 row): RowsScanned = %d, want 3", n)
	}
	// Zero rows count nothing; too many rows still count the one scanned,
	// exactly as One does through first.
	if _, err := BatchOne[batchRow](fakeBatch(intFds, nil)); err == nil || !strings.Contains(err.Error(), "no rows") {
		t.Errorf("BatchOne(0 rows) err = %v, want ErrNoRows", err)
	}
	if n := Stats.Snapshot().RowsScanned; n != 3 {
		t.Errorf("after BatchOne(0 rows): RowsScanned = %d, want 3", n)
	}
	if _, err := BatchOne[batchRow](fakeBatch(intFds, [][]any{{int64(1)}, {int64(2)}})); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Errorf("BatchOne(2 rows) err = %v, want ErrTooManyRows", err)
	}
	if n := Stats.Snapshot().RowsScanned; n != 4 {
		t.Errorf("after BatchOne(2 rows): RowsScanned = %d, want 4 (the scanned row counts, as in One)", n)
	}

	Stats.Reset()
	tuples, err := BatchAllScan[qlx.Tuple1[int64]](fakeBatch(intFds, [][]any{{int64(7)}, {int64(8)}}))
	if err != nil || len(tuples) != 2 || tuples[0].V1 != 7 {
		t.Fatalf("BatchAllScan = %+v, %v", tuples, err)
	}
	if n := Stats.Snapshot().RowsScanned; n != 2 {
		t.Errorf("after BatchAllScan(2 rows): RowsScanned = %d, want 2", n)
	}
	oneT, err := BatchOneScan[qlx.Tuple1[int64]](fakeBatch(intFds, [][]any{{int64(9)}}))
	if err != nil || oneT.V1 != 9 {
		t.Fatalf("BatchOneScan = %+v, %v", oneT, err)
	}
	if n := Stats.Snapshot().RowsScanned; n != 3 {
		t.Errorf("after BatchOneScan(1 row): RowsScanned = %d, want 3", n)
	}
}

// The []byte guard reaches the batch readers too: positional Batch*Scan
// destinations come from the zero value's ScanTargets, planned Batch*
// destinations from the struct fields.
func TestBatchRefusesArrayIntoByteSlice(t *testing.T) {
	Stats.Reset()
	arrFds := []pgconn.FieldDescription{fd("v", pgtype.Int4ArrayOID)}
	vals := [][]any{{[]byte{1, 2}}}
	if _, err := BatchAllScan[qlx.Tuple1[[]byte]](fakeBatch(arrFds, vals)); err == nil || !strings.Contains(err.Error(), "cannot be read into []byte") {
		t.Errorf("BatchAllScan[Tuple1[[]byte]] over int4[]: err = %v", err)
	}
	if _, err := BatchOneScan[qlx.Tuple1[[]byte]](fakeBatch(arrFds, vals)); err == nil || !strings.Contains(err.Error(), "cannot be read into []byte") {
		t.Errorf("BatchOneScan[Tuple1[[]byte]] over int4[]: err = %v", err)
	}
	if _, err := BatchAllScan[qlx.Tuple1[namedBytes]](fakeBatch(arrFds, vals)); err == nil || !strings.Contains(err.Error(), "cannot be read into []byte") {
		t.Errorf("BatchAllScan[Tuple1[namedBytes]] over int4[]: err = %v", err)
	}
	type bytesRow struct {
		V []byte `db:"v"`
	}
	if _, err := BatchAll[bytesRow](fakeBatch(arrFds, vals)); err == nil || !strings.Contains(err.Error(), "cannot be read into []byte") {
		t.Errorf("BatchAll[struct{V []byte}] over int4[]: err = %v", err)
	}
	if _, err := BatchOne[bytesRow](fakeBatch(arrFds, vals)); err == nil || !strings.Contains(err.Error(), "cannot be read into []byte") {
		t.Errorf("BatchOne[struct{V []byte}] over int4[]: err = %v", err)
	}
	if n := Stats.Snapshot().RowsScanned; n != 0 {
		t.Errorf("RowsScanned after refused batches = %d, want 0", n)
	}
	// bytea through the same readers still works.
	byteaFds := []pgconn.FieldDescription{fd("v", pgtype.ByteaOID)}
	got, err := BatchAllScan[qlx.Tuple1[[]byte]](fakeBatch(byteaFds, [][]any{{[]byte{9}}}))
	if err != nil || len(got) != 1 || len(got[0].V1) != 1 || got[0].V1[0] != 9 {
		t.Errorf("BatchAllScan[Tuple1[[]byte]] over bytea = %+v, %v", got, err)
	}
}
