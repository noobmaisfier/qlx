package pgxexec_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	q "github.com/noobmaisfier/qlx"
	"github.com/noobmaisfier/qlx/pgxexec"
	"github.com/noobmaisfier/qlx/qt"
)

// simpleProtocol forces pgx's simple protocol on a Querier by passing the mode
// as an argument; the SQL and the bindings are untouched.
type simpleProtocol struct{ db pgxexec.Querier }

func (s simpleProtocol) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return s.db.Query(ctx, sql, append([]any{pgx.QueryExecModeSimpleProtocol}, args...)...)
}

func (s simpleProtocol) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return s.db.Exec(ctx, sql, append([]any{pgx.QueryExecModeSimpleProtocol}, args...)...)
}

// An exact []byte destination for an array column used to receive the array
// literal in text format and the elements' bytes in binary format, silently.
// It is refused now; bytea and text keep scanning into []byte, and bytea[]
// into [][]byte.
func TestByteSliceDestinationAndArrayColumns(t *testing.T) {
	inGuardedTx(t, func(ctx context.Context, tx pgx.Tx) {
		if _, err := tx.Exec(ctx, `CREATE TEMP TABLE bytes_probe (a int4[], b bytea, c text, ba bytea[]) ON COMMIT DROP`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO bytes_probe VALUES ('{1,2}', '\x0102', 'hi', ARRAY['\x01'::bytea, '\x0203'::bytea])`); err != nil {
			t.Fatal(err)
		}
		tbl := q.TableRef{Name: "bytes_probe"}
		aCol := q.NewCol[[]int32](tbl, "a")
		bCol := q.NewCol[[]byte](tbl, "b")
		cCol := q.NewCol[string](tbl, "c")
		baCol := q.NewCol[[][]byte](tbl, "ba")

		type bytesField struct {
			A []byte `db:"a"`
		}
		for _, mode := range []struct {
			name string
			db   pgxexec.Querier
		}{{"binary", tx}, {"text", simpleProtocol{tx}}} {
			t.Run(mode.name, func(t *testing.T) {
				if _, err := pgxexec.One[[]byte](ctx, mode.db, render(t, q.Select(aCol).From(tbl))); err == nil || !strings.Contains(err.Error(), "cannot be read into []byte") {
					t.Errorf("int4[] into []byte: err = %v, want the array-into-bytes refusal", err)
				}
				if _, err := pgxexec.One[bytesField](ctx, mode.db, render(t, q.Select(aCol).From(tbl))); err == nil || !strings.Contains(err.Error(), "cannot be read into []byte") {
					t.Errorf("int4[] into struct{A []byte}: err = %v, want the array-into-bytes refusal", err)
				}

				if got, err := pgxexec.One[[]byte](ctx, mode.db, render(t, q.Select(bCol).From(tbl))); err != nil || !reflect.DeepEqual(got, []byte{1, 2}) {
					t.Errorf("bytea into []byte = %v, %v", got, err)
				}
				if got, err := pgxexec.One[[]byte](ctx, mode.db, render(t, q.Select(cCol).From(tbl))); err != nil || string(got) != "hi" {
					t.Errorf("text into []byte = %q, %v", got, err)
				}
				if got, err := pgxexec.One[[][]byte](ctx, mode.db, render(t, q.Select(baCol).From(tbl))); err != nil || !reflect.DeepEqual(got, [][]byte{{1}, {2, 3}}) {
					t.Errorf("bytea[] into [][]byte = %v, %v", got, err)
				}
			})
		}
	})
}

// VerifyRow checks the same []byte-versus-array rule without running the query.
func TestVerifyRowRefusesArrayIntoByteSlice(t *testing.T) {
	inGuardedTx(t, func(ctx context.Context, tx pgx.Tx) {
		if _, err := tx.Exec(ctx, `CREATE TEMP TABLE verify_bytes (a int4[], b bytea, c text, ba bytea[]) ON COMMIT DROP`); err != nil {
			t.Fatal(err)
		}
		tbl := q.TableRef{Name: "verify_bytes"}
		aCol := q.NewCol[[]int32](tbl, "a")
		bCol := q.NewCol[[]byte](tbl, "b")
		cCol := q.NewCol[string](tbl, "c")
		baCol := q.NewCol[[][]byte](tbl, "ba")

		type bytesField struct {
			A []byte `db:"a"`
		}
		if err := pgxexec.VerifyRow[bytesField](ctx, tx, render(t, q.Select(aCol).From(tbl))); err == nil || !strings.Contains(err.Error(), "cannot be read into []byte") {
			t.Errorf("VerifyRow struct{A []byte} over int4[]: err = %v", err)
		}
		if err := pgxexec.VerifyRow[[]byte](ctx, tx, render(t, q.Select(aCol).From(tbl))); err == nil || !strings.Contains(err.Error(), "cannot be read into []byte") {
			t.Errorf("VerifyRow scalar []byte over int4[]: err = %v", err)
		}
		type fine struct {
			B []byte `db:"b"`
			C []byte `db:"c"`
		}
		if err := pgxexec.VerifyRow[fine](ctx, tx, render(t, q.Select(bCol, cCol).From(tbl))); err != nil {
			t.Errorf("VerifyRow []byte over bytea/text: %v", err)
		}
		if err := pgxexec.VerifyRow[[][]byte](ctx, tx, render(t, q.Select(baCol).From(tbl))); err != nil {
			t.Errorf("VerifyRow [][]byte over bytea[]: %v", err)
		}
	})
}

// Writing []qt.Multirange in the simple protocol (no OID) goes through the
// arrayLiteral fallback: a multirange is one element, not a dimension.
func TestSimpleProtocolMultirangeArray(t *testing.T) {
	inGuardedTx(t, func(ctx context.Context, tx pgx.Tx) {
		i1, i2 := int32(1), int32(5)
		in := []qt.Multirange[int32]{{{Lower: &i1, Upper: &i2, LowerInc: true}}}
		typ := q.ArrayOf(q.NewPgType[qt.Multirange[int32]]("pg_catalog", "int4multirange"))
		got, err := pgxexec.One[[]qt.Multirange[int32]](ctx, simpleProtocol{tx}, render(t, q.Select(q.Cast(q.Val(in), typ))))
		if err != nil {
			t.Fatalf("int4multirange[] in the simple protocol: %v", err)
		}
		if !reflect.DeepEqual(got, in) {
			t.Errorf("int4multirange[] = %+v, want %+v", got, in)
		}
	})
}

// Binary COPY must report the text-only codec's own message, not pgx's
// "cannot find encode plan"; a NULL of the same type still copies.
func TestCopyInMoneyReportsTextOnlyMessage(t *testing.T) {
	inGuardedTx(t, func(ctx context.Context, tx pgx.Tx) {
		if _, err := tx.Exec(ctx, `CREATE TEMP TABLE copy_money (m money) ON COMMIT DROP`); err != nil {
			t.Fatal(err)
		}
		tbl := q.TableRef{Name: "copy_money"}
		mCol := q.NewCol[qt.Money](tbl, "m")

		if _, err := tx.Exec(ctx, "SAVEPOINT before_money_copy"); err != nil {
			t.Fatal(err)
		}
		_, err := pgxexec.CopyIn(ctx, tx, q.CopyIn(tbl, mCol), pgxexec.CopyRows([][]any{{qt.Money("$1.00")}}))
		if err == nil || !strings.Contains(err.Error(), "only has a text codec") {
			t.Errorf("money COPY error = %v, want the text-only codec message", err)
		}
		if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT before_money_copy"); err != nil {
			t.Fatal(err)
		}

		if n, err := pgxexec.CopyIn(ctx, tx, q.CopyIn(tbl, mCol), pgxexec.CopyRows([][]any{{qt.Null[qt.Money]{}}})); err != nil || n != 1 {
			t.Errorf("NULL money COPY: n=%d err=%v", n, err)
		}
		var stored int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM copy_money WHERE m IS NULL`).Scan(&stored); err != nil || stored != 1 {
			t.Errorf("stored NULLs = %d, %v", stored, err)
		}
	})
}
