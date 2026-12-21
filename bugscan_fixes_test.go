package qlx_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
)

type unhashableWrap struct{ v any }

type panicDescOrderable struct{ p *int }

func (o *panicDescOrderable) Asc() q.OrderTerm  { return Users.ID.Asc() }
func (o *panicDescOrderable) Desc() q.OrderTerm { _ = *o.p; return Users.ID.Desc() }

func TestBugscanCoreFixes(t *testing.T) {
	d := q.Dialect{Version: q.PG19}

	t.Run("Cache comparable container holding unhashable value", func(t *testing.T) {
		c := q.NewCache(4)
		for _, shape := range []any{
			unhashableWrap{v: []string{"a"}},
			[1]any{map[string]int{"k": 1}},
		} {
			if _, err := c.Render(d, shape, func() q.Statement {
				return q.Select(Users.ID).From(Users)
			}); !errors.Is(err, q.ErrShape) {
				t.Errorf("%T: want ErrShape, got %v", shape, err)
			}
		}
	})

	t.Run("Zero-value Cache and ShapeCache", func(t *testing.T) {
		var c q.Cache
		st, err := c.Render(d, "k", func() q.Statement {
			return q.Select(Users.ID).From(Users)
		})
		if err != nil || !strings.Contains(st.SQL, "SELECT") {
			t.Fatalf("zero Cache.Render: st=%+v err=%v", st, err)
		}
		if stats := c.Stats(); stats.Size != 1 || stats.Misses != 1 {
			t.Fatalf("zero Cache.Stats: %+v", stats)
		}

		var sc q.ShapeCache
		sql, args, err := sc.Resolve(d, q.Select(Users.ID).From(Users).Where(Users.ID.Eq(1)))
		if err != nil || len(args) != 1 || !strings.Contains(sql, "SELECT") {
			t.Fatalf("zero ShapeCache.Resolve: sql=%q args=%v err=%v", sql, args, err)
		}
		if stats := sc.Stats(); stats.Size != 1 {
			t.Fatalf("zero ShapeCache.Stats: %+v", stats)
		}
		sc.Reset()
	})

	t.Run("Execute snapshots mutable args", func(t *testing.T) {
		v := []int64{1, 2}
		cmd := q.Execute("by_id", v)
		v[0] = 999
		_, args, err := q.SQL(d, cmd)
		if err != nil {
			t.Fatal(err)
		}
		got := args[0].([]int64)
		if got[0] != 1 || got[1] != 2 {
			t.Fatalf("Execute args mutated after construction: %v", got)
		}
	})

	t.Run("JSONValue defaults snapshot mutable values and reject pre-year-1 time", func(t *testing.T) {
		doc := q.NewParam[qt.RawJSON]()
		raw := qt.RawJSON{V: []byte(`{"a":1}`)}
		b := q.JSONValue(doc, q.Root(), q.PgJSONB).DefaultOnEmpty(raw).DefaultOnError(raw)
		raw.V[6] = '9'
		st, err := q.Render(d, q.Select(b.Expr().As("v")).From(Users))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Args(doc.Bind(qt.RawJSON{V: []byte(`{}`)})); err != nil {
			t.Fatal(err)
		}
		sql := st.SQL
		if strings.Contains(sql, "9") || !strings.Contains(sql, `{"a":1}`) {
			t.Fatalf("default mutated after construction: %s", sql)
		}

		badTime := q.JSONValue(doc, q.Root(), q.PgTimestamptz).DefaultOnEmpty(time.Date(0, 1, 2, 0, 0, 0, 0, time.UTC))
		if _, err := q.Render(d, q.Select(badTime.Expr()).From(Users)); !errors.Is(err, q.ErrParams) {
			t.Fatalf("year 0 time literal: want ErrParams, got %v", err)
		}
	})

	t.Run("Duplicate PASSING variable rejected", func(t *testing.T) {
		doc := q.NewParam[qt.RawJSON]()
		p := q.Root().Filter(q.Var("x").Gt(0))
		ex := q.JSONExists(doc, p).Passing(q.Pass("x", q.Val[int64](1)), q.Pass("x", q.Val[int64](2)))
		if _, err := q.Render(d, q.Select(Users.ID).From(Users).Where(ex.Pred())); !errors.Is(err, q.ErrShape) {
			t.Fatalf("duplicate PASSING: want ErrShape, got %v", err)
		}
	})

	t.Run("AggExpr Eq/Ne with None render IS NULL / IS NOT NULL", func(t *testing.T) {
		s := q.Sum(q.NewNumCol[int32](Users.TableRef, "n"))
		sql1, args1, err1 := q.SQL(d, q.Select(Users.ID).From(Users).GroupBy(Users.ID).Having(s.Eq(qt.None[int64]())))
		if err1 != nil || len(args1) != 0 || !strings.Contains(sql1, "IS NULL") {
			t.Fatalf("AggExpr.Eq(None): sql=%q args=%v err=%v", sql1, args1, err1)
		}
		sql2, args2, err2 := q.SQL(d, q.Select(Users.ID).From(Users).GroupBy(Users.ID).Having(s.Ne(qt.None[int64]())))
		if err2 != nil || len(args2) != 0 || !strings.Contains(sql2, "IS NOT NULL") {
			t.Fatalf("AggExpr.Ne(None): sql=%q args=%v err=%v", sql2, args2, err2)
		}
	})

	t.Run("CountAll rejects Distinct and OrderBy", func(t *testing.T) {
		if _, _, err := q.SQL(d, q.Select(q.CountAll().Distinct().As("c")).From(Users)); !errors.Is(err, q.ErrShape) {
			t.Errorf("CountAll().Distinct(): want ErrShape, got %v", err)
		}
		if _, _, err := q.SQL(d, q.Select(q.CountAll().OrderBy(Users.ID.Asc()).As("c")).From(Users)); !errors.Is(err, q.ErrShape) {
			t.Errorf("CountAll().OrderBy(): want ErrShape, got %v", err)
		}
	})

	t.Run("Keyset After rejects NULL key value", func(t *testing.T) {
		ncol := q.NewNumCol[qt.Null[int64]](Users.TableRef, "balance")
		k := q.KeyAsc(ncol)
		for _, pred := range []q.Pred{
			q.After(k.After(qt.None[int64]())),
			q.After(q.KeyDesc(Users.ID).After(7), k.After(qt.None[int64]())),
		} {
			if _, _, err := q.SQL(d, q.Select(Users.ID).From(Users).Where(pred)); !errors.Is(err, q.ErrShape) {
				t.Errorf("After(NULL): want ErrShape, got %v", err)
			}
		}
	})

	t.Run("TableFunc.As clears prior As error", func(t *testing.T) {
		x := q.NewField[int64]("x")
		var nilField *q.Field[int64]
		bad := q.GenerateSeries(q.Val[int64](1), q.Val[int64](5)).As("s", nilField)
		fixed := bad.As("s", x)
		sql, _, err := q.SQL(d, q.Select(q.RefNum(fixed, x)).From(fixed))
		if err != nil || !strings.Contains(sql, "generate_series") {
			t.Fatalf("TableFunc.As recovery failed: sql=%q err=%v", sql, err)
		}
	})

	t.Run("NewSorts rejects typed nil Orderable", func(t *testing.T) {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected panic on typed-nil Orderable")
			}
		}()
		s := q.NewSorts(map[string]q.Orderable{"bad": (*panicDescOrderable)(nil)})
		_ = s
	})

	t.Run("Zero ExplainOption and zero Direction rejected", func(t *testing.T) {
		if _, _, err := q.SQL(d, q.Explain(q.Select(Users.ID).From(Users), q.ExplainOption{})); !errors.Is(err, q.ErrShape) {
			t.Errorf("ExplainOption{}: want ErrShape, got %v", err)
		}
		if _, _, err := q.SQL(d, q.FetchFrom(q.Direction{}, "cur")); !errors.Is(err, q.ErrShape) {
			t.Errorf("Direction{}: want ErrShape, got %v", err)
		}
	})

	t.Run("Invalid JoinMethod and zero AdviceItem rejected", func(t *testing.T) {
		if _, err := q.Advice(q.JoinMethod("BOGUS_JOIN").Using(q.On(Users))).String(); !errors.Is(err, q.ErrShape) {
			t.Errorf("invalid JoinMethod: want ErrShape, got %v", err)
		}
		if _, err := q.Advice(q.AdviceItem{}).String(); !errors.Is(err, q.ErrShape) {
			t.Errorf("empty AdviceItem: want ErrShape, got %v", err)
		}
	})

	t.Run("DescribeSQL handles nested Tagged", func(t *testing.T) {
		sql, _, err := q.SQL(d, q.Tagged("outer", q.Tagged("inner", q.Select(Users.ID).From(Users))))
		if err != nil {
			t.Fatal(err)
		}
		info := q.DescribeSQL(sql)
		if info.Name != "outer" || info.Operation != "SELECT" {
			t.Fatalf("got %+v, want Name=outer Operation=SELECT (sql=%q)", info, sql)
		}
	})

	t.Run("Array operators normalize empty/nil slices to non-nil empty array", func(t *testing.T) {
		tags := q.NewArrayCol[string](Users.TableRef, "tags")
		var nilSlice []string
		for _, pred := range []q.Pred{
			tags.Contains(),
			tags.Contains(nilSlice...),
			tags.ContainedBy(),
			tags.ContainedBy(nilSlice...),
			tags.Overlaps(),
			tags.Overlaps(nilSlice...),
		} {
			st, args, err := q.SQL(d, q.Select(Users.ID).From(Users).Where(pred))
			if err != nil {
				t.Fatalf("empty array op render err: %v", err)
			}
			if len(args) != 1 {
				t.Fatalf("expected 1 arg for %s, got %d", st, len(args))
			}
			sl, ok := args[0].([]string)
			if !ok || sl == nil || len(sl) != 0 {
				t.Fatalf("expected non-nil empty []string for %s, got %#v (nil=%v)", st, args[0], sl == nil)
			}
		}
	})

	t.Run("ExecuteInline embeds typed literals", func(t *testing.T) {
		sql, args, err := q.SQL(d, q.ExecuteInline("by_id", int64(42), "a::b"))
		if err != nil {
			t.Fatal(err)
		}
		if len(args) != 0 {
			t.Fatalf("expected 0 bound args, got %v", args)
		}
		if !strings.Contains(sql, `EXECUTE "by_id" (42::int8, 'a::b'::text)`) {
			t.Fatalf("unexpected SQL: %s", sql)
		}
	})

	t.Run("DescribeSQL handles empty tag comment without panicking", func(t *testing.T) {
		info := q.DescribeSQL("/* qlx: */ SELECT 1")
		if info.Name != "" || info.Operation != "SELECT" {
			t.Fatalf("got %+v, want Name=\"\" Operation=SELECT", info)
		}
	})

	t.Run("LocalTime non-canonical infinities render as infinity", func(t *testing.T) {
		pos := qt.LocalTime(time.Date(300000, 1, 1, 0, 0, 0, 0, time.UTC))
		neg := qt.LocalTime(time.Date(-5000, 1, 1, 0, 0, 0, 0, time.UTC))
		sql, _, err := q.SQL(d, q.ExecuteInline("by_ts", pos, neg))
		if err != nil {
			t.Fatalf("ExecuteInline LocalTime infinities: %v", err)
		}
		if !strings.Contains(sql, "'infinity'::timestamp") || !strings.Contains(sql, "'-infinity'::timestamp") {
			t.Fatalf("unexpected SQL: %s", sql)
		}
		doc := q.NewParam[qt.RawJSON]()
		b := q.JSONValue(doc, q.Root(), q.PgTimestamp).DefaultOnEmpty(pos).DefaultOnError(neg)
		st, err := q.Render(d, q.Select(b.Expr()).From(Users))
		if err != nil {
			t.Fatalf("JSONValue LocalTime infinities: %v", err)
		}
		if !strings.Contains(st.SQL, "DEFAULT 'infinity' ON EMPTY") || !strings.Contains(st.SQL, "DEFAULT '-infinity' ON ERROR") {
			t.Fatalf("unexpected SQL: %s", st.SQL)
		}
	})

	t.Run("JSONExpr Path/PathText with zero keys bind non-nil empty slice", func(t *testing.T) {
		meta := q.NewJSONBCol[qt.RawJSON](Users.TableRef, "meta")
		for _, expr := range []q.Selectable{meta.Path(), meta.PathText()} {
			_, args, err := q.SQL(d, q.Select(expr).From(Users))
			if err != nil {
				t.Fatal(err)
			}
			sl, ok := args[0].([]string)
			if !ok || sl == nil || len(sl) != 0 {
				t.Fatalf("expected non-nil empty []string, got %#v (nil=%v)", args[0], sl == nil)
			}
		}
	})

	t.Run("sqlLiteral renders empty RawJSON as null and float32 at 32-bit precision", func(t *testing.T) {
		doc := q.NewParam[qt.RawJSON]()
		b := q.JSONValue(doc, q.Root(), q.PgJSONB).DefaultOnEmpty(qt.RawJSON{})
		st, err := q.Render(d, q.Select(b.Expr()).From(Users))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(st.SQL, "DEFAULT 'null' ON EMPTY") {
			t.Fatalf("unexpected SQL for empty RawJSON: %s", st.SQL)
		}
		bf := q.JSONValue(doc, q.Root(), q.PgFloat4).DefaultOnEmpty(float32(1.1))
		stf, err := q.Render(d, q.Select(bf.Expr()).From(Users))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(stf.SQL, "DEFAULT 1.1 ON EMPTY") {
			t.Fatalf("unexpected float32 literal SQL: %s", stf.SQL)
		}
	})

	t.Run("Nested JSON aggregates and multi-column JSONArrayFrom rejected", func(t *testing.T) {
		if _, _, err := q.SQL(d, q.Select(q.Count(q.JSONArrayAgg(Users.ID).Expr())).From(Users)); !errors.Is(err, q.ErrShape) {
			t.Errorf("Count(JSONArrayAgg): want ErrShape, got %v", err)
		}
		if _, _, err := q.SQL(d, q.Select(q.JSONArrayAgg(q.JSONObjectAgg(q.JSONKV(q.Val("k"), Users.ID)).Expr()).Expr()).From(Users)); !errors.Is(err, q.ErrShape) {
			t.Errorf("JSONArrayAgg(JSONObjectAgg): want ErrShape, got %v", err)
		}
		if _, _, err := q.SQL(d, q.Select(q.JSONArrayFrom(q.Select(Orders.ID, Orders.Total).From(Orders)).Expr())); !errors.Is(err, q.ErrShape) {
			t.Errorf("2-col JSONArrayFrom: want ErrShape, got %v", err)
		}
	})

	t.Run("JSON builder Filter with absent Pred keeps prior filter", func(t *testing.T) {
		arr := q.JSONArrayAgg(Orders.ID).Filter(Orders.Total.Gt(0)).Filter(q.If(false, Orders.Status.Eq("paid"))).Expr()
		sql, _, err := q.SQL(d, q.Select(arr).From(Orders))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(sql, "FILTER (WHERE") {
			t.Fatalf("prior filter lost: %s", sql)
		}
		obj := q.JSONObjectAgg(q.JSONKV(q.Val("k"), Orders.ID)).Filter(Orders.Total.Gt(0)).Filter(q.Pred{}).Expr()
		sqlObj, _, err := q.SQL(d, q.Select(obj).From(Orders))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(sqlObj, "FILTER (WHERE") {
			t.Fatalf("prior JSONObjectAgg filter lost: %s", sqlObj)
		}
	})

	t.Run("Pretty breaks before ON CONFLICT", func(t *testing.T) {
		got := q.Pretty(`INSERT INTO "t" ("a") VALUES ($1) ON CONFLICT ("a") DO NOTHING`)
		if !strings.Contains(got, "\nON CONFLICT") {
			t.Fatalf("expected newline before ON CONFLICT, got:\n%s", got)
		}
	})
}
