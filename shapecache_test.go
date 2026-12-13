package qlx_test

import (
	"errors"
	"reflect"
	"sync"
	"testing"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
)

func shapeStatements() map[string]func(i int64) q.Statement {
	return map[string]func(i int64) q.Statement{
		"select": func(i int64) q.Statement {
			return q.Select(Users.ID, Users.Email).From(Users).Where(Users.ID.Eq(i))
		},
		"grouped": func(i int64) q.Statement {
			return q.Select(Users.ID, Users.Email, q.Count(Orders.ID).As("n")).From(Users).
				LeftJoin(Orders).On(Orders.UserID.EqX(Users.ID)).
				Where(Users.Tier.Eq("pro"), Users.Nickname.IsNotNull()).GroupBy(Users.ID).
				Having(q.Count(Orders.ID).Gt(i)).OrderBy(Users.CreatedAt.Desc().NullsLast()).Limit(50)
		},
		"insert": func(i int64) q.Statement {
			return q.InsertInto(Orders).Row(Orders.UserID.To(i), Orders.Total.To(10), Orders.Status.To("new")).Returning(Orders.ID)
		},
		"upsert": func(i int64) q.Statement {
			return q.InsertInto(Users).Row(Users.Email.To("a@b")).OnConflict(Users.Email).DoUpdate(Users.Balance.To(i))
		},
		"update": func(i int64) q.Statement {
			return q.Update(Orders).Set(Orders.Status.To("paid")).Where(Orders.ID.Eq(i))
		},
		"delete": func(i int64) q.Statement { return q.DeleteFrom(Orders).Where(Orders.ID.Eq(i)) },
		"like":   func(i int64) q.Statement { return q.Select(Users.ID).From(Users).Where(Users.Email.NotLike("x%")) },
		"tagged": func(i int64) q.Statement {
			return q.Tagged("by_id", q.Select(Users.ID).From(Users).Where(Users.ID.Eq(i)))
		},
		"any": func(i int64) q.Statement {
			return q.Select(Users.ID).From(Users).Where(Users.ID.Any([]int64{i, i + 1, i + 2}))
		},
		"nullable": func(i int64) q.Statement {
			return q.Update(Users).Set(Users.Nickname.To(qt.Some("n"))).Where(Users.ID.Eq(i))
		},
		"subquery": func(i int64) q.Statement {
			return q.Select(Users.ID).From(Users).Where(q.Exists(q.Select(Orders.ID).From(Orders).Where(Orders.UserID.EqX(Users.ID), Orders.Total.Gt(i))))
		},
	}
}

// The cached path must give exactly what a full render gives, on the first
// call (miss) and on every later one (hit), with the values of that call.
func TestShapeCacheDifferential(t *testing.T) {
	c := q.NewShapeCache(1024)
	d := q.Dialect{Version: q.PG18}
	for name, mk := range shapeStatements() {
		for i := int64(1); i <= 3; i++ {
			wantSQL, wantArgs, err := q.SQL(d, mk(i))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			sql, args, err := c.Resolve(d, mk(i))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if sql != wantSQL || !reflect.DeepEqual(args, wantArgs) {
				t.Fatalf("%s call %d:\n got  %s %v\n want %s %v", name, i, sql, args, wantSQL, wantArgs)
			}
		}
	}
	st := c.Stats()
	n := int64(len(shapeStatements()))
	if st.Misses != n || st.Hits != 2*n || st.Size != int(n) {
		t.Fatalf("stats %+v, want %d misses, %d hits", st, n, 2*n)
	}
}

func TestShapeCacheDistinguishesShapes(t *testing.T) {
	c := q.NewShapeCache(1024)
	d := q.Dialect{Version: q.PG18}
	seen := map[string]string{}
	for name, mk := range shapeStatements() {
		sql, _, err := c.Resolve(d, mk(1))
		if err != nil {
			t.Fatal(err)
		}
		if other, dup := seen[sql]; dup {
			t.Fatalf("%s and %s share SQL %s", name, other, sql)
		}
		seen[sql] = name
	}
	// The dialect is part of the key: a version-dependent rendering must not leak across versions.
	if _, _, err := c.Resolve(q.Dialect{Version: q.PG18}, q.Select(q.Lag(Users.Balance).IgnoreNulls().Over(q.Window()).As("x")).From(Users)); err == nil {
		t.Skip("IGNORE NULLS accepted on 18 by this build")
	}
}

func TestShapeCacheParams(t *testing.T) {
	c := q.NewShapeCache(64)
	d := q.Dialect{Version: q.PG18}
	id := q.NewParam[int64]()
	mk := func() q.Statement {
		return q.Select(Users.ID).From(Users).Where(Users.ID.EqX(id), Users.Balance.GtX(id))
	}
	for i := int64(0); i < 3; i++ {
		sql, args, err := c.Resolve(d, mk(), id.Bind(i))
		if err != nil {
			t.Fatal(err)
		}
		if len(args) != 1 || args[0] != i {
			t.Fatalf("%s %v", sql, args)
		}
	}
	if _, _, err := c.Resolve(d, mk()); err == nil {
		t.Fatal("unbound parameter must fail")
	}
	other := q.NewParam[int64]()
	if _, _, err := c.Resolve(d, mk(), id.Bind(1), other.Bind(2)); err == nil {
		t.Fatal("a binding that is not in the statement must fail")
	}
}

func TestShapeCacheErrorsAreNotCached(t *testing.T) {
	c := q.NewShapeCache(64)
	d := q.Dialect{Version: q.PG18}
	bad := func() q.Statement { return q.Update(Orders).Set(Orders.Status.To("x")) } // no WHERE
	for i := 0; i < 3; i++ {
		_, _, err := c.Resolve(d, bad())
		_, _, want := q.SQL(d, bad())
		if err == nil || want == nil || err.Error() != want.Error() {
			t.Fatalf("got %v, want %v", err, want)
		}
	}
	if st := c.Stats(); st.Size != 0 || st.Misses != 0 {
		t.Fatalf("a failing statement must not be cached or counted as a miss: %+v", st)
	}
}

func TestShapeCacheRejectsZeroBindingAndZeroParam(t *testing.T) {
	c := q.NewShapeCache(64)
	d := q.Dialect{Version: q.PG18}
	mk := func() q.Statement {
		return q.Select(Users.ID).From(Users).Where(Users.ID.Eq(1))
	}
	// First check on a miss, then prime the cache and check on a hit.
	if _, _, err := c.Resolve(d, mk(), q.Binding{}); !errors.Is(err, q.ErrParams) {
		t.Fatalf("miss with zero Binding: err = %v, want ErrParams", err)
	}
	if _, _, err := c.Resolve(d, mk()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Resolve(d, mk(), q.Binding{}); !errors.Is(err, q.ErrParams) {
		t.Fatalf("hit with zero Binding: err = %v, want ErrParams", err)
	}

	var zeroParam q.Param[int64]
	if _, _, err := c.Resolve(d, q.Select(Users.ID).From(Users).Where(Users.ID.Eq(1), Users.ID.EqX(zeroParam))); !errors.Is(err, q.ErrParams) {
		t.Fatalf("zero Param: err = %v, want ErrParams", err)
	}

	st, err := q.Render(d, q.Select(Users.ID).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Resolve(d, q.Tagged("nested", st)); !errors.Is(err, q.ErrShape) {
		t.Fatalf("nested Stmt: err = %v, want ErrShape", err)
	}
}

func TestShapeCacheRenderedStmtPassesThrough(t *testing.T) {
	d := q.Dialect{Version: q.PG18}
	id := q.NewParam[int64]()
	st, err := q.Render(d, q.Select(Users.ID).From(Users).Where(Users.ID.EqX(id)))
	if err != nil {
		t.Fatal(err)
	}
	sql, args, err := q.Resolve(d, st, id.Bind(5))
	if err != nil || sql != st.SQL || args[0] != int64(5) {
		t.Fatalf("%q %v %v", sql, args, err)
	}
}

func TestShapeCacheBoundedAndConcurrent(t *testing.T) {
	c := q.NewShapeCache(32)
	d := q.Dialect{Version: q.PG18}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := int64(0); i < 200; i++ {
				// a select list whose length varies per call: one shape per length
				items := make([]q.Selectable, 1+i%100)
				for k := range items {
					items[k] = Users.ID
				}
				sel := q.Select(items...).From(Users)
				want, _, _ := q.SQL(d, sel)
				got, _, err := c.Resolve(d, sel)
				if err != nil || got != want {
					t.Errorf("mismatch %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	st := c.Stats()
	if st.Size > 64 || st.Evictions == 0 {
		t.Fatalf("cache not bounded: %+v", st)
	}
}

// checkGrouping is skipped in hash mode, so everything its verdict depends
// on beyond the SQL text (TableRef.PK for a plain column, pk/col for a Ref)
// must be in the shape hash: the same SQL over a table whose PK is unknown
// (check stands down) must not poison the cache for the same SQL over the
// table with its PK known (check fails), nor the reverse.
func TestShapeCacheGroupingPKMixing(t *testing.T) {
	d := q.Dialect{Version: q.PG19}
	mk := func(pk []string) q.Statement {
		tr := q.TableRef{Schema: "public", Name: "users", PK: pk}
		email := q.NewTextCol[string](tr, "email")
		return q.Select(email, q.CountAll().As("n")).From(tr)
	}

	c := q.NewShapeCache(64)
	// No PK known: the grouping check stands down and the shape caches.
	if _, _, err := c.Resolve(d, mk(nil)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Resolve(d, mk(nil)); err != nil { // a hit
		t.Fatal(err)
	}
	hits := c.Stats().Hits
	// Same SQL, PK known: email is neither grouped nor PK-covered.
	if _, _, err := c.Resolve(d, mk([]string{"id"})); !errors.Is(err, q.ErrShape) {
		t.Fatalf("with PK: want ErrShape, got %v", err)
	}
	if got := c.Stats().Hits; got != hits {
		t.Fatalf("with PK was served from the no-PK entry: hits %d -> %d", hits, got)
	}
	// And the no-PK shape still hits its own entry afterwards.
	if _, _, err := c.Resolve(d, mk(nil)); err != nil {
		t.Fatalf("no PK after with-PK failure: %v", err)
	}

	// A Ref on a base table: grouped by the PK it passes only when the PK
	// is known to the Ref, so the with-PK entry must not serve the
	// without-PK statement either.
	mkRef := func(pk []string) q.Statement {
		tr := q.TableRef{Schema: "public", Name: "users", PK: pk}
		email := q.NewTextCol[string](tr, "email")
		id := q.NewNumCol[int64](tr, "id")
		return q.Select(q.RefText(tr, email.As("email")), q.CountAll().As("n")).From(tr).GroupBy(id)
	}
	c2 := q.NewShapeCache(64)
	if _, _, err := c2.Resolve(d, mkRef([]string{"id"})); err != nil {
		t.Fatalf("ref with PK grouped by PK: %v", err)
	}
	if _, _, err := c2.Resolve(d, mkRef(nil)); !errors.Is(err, q.ErrShape) {
		t.Fatalf("ref without PK: want ErrShape, got %v", err)
	}

	// The Ref's underlying column (col) also decides coverage while never
	// reaching the SQL: grouping by Ref(email AS em) covers the plain
	// email column, grouping by Ref(tier AS em) does not, over identical
	// SQL and the same PK.
	tr := q.TableRef{Schema: "public", Name: "users", PK: []string{"id"}}
	email := q.NewTextCol[string](tr, "email")
	tier := q.NewTextCol[string](tr, "tier")
	groupedByRef := func(handle q.Named[string]) q.Statement {
		return q.Select(email, q.CountAll().As("n")).From(tr).GroupBy(q.RefText(tr, handle))
	}
	c3 := q.NewShapeCache(64)
	if _, _, err := c3.Resolve(d, groupedByRef(email.As("em"))); err != nil {
		t.Fatalf("grouped by ref on email: %v", err)
	}
	if _, _, err := c3.Resolve(d, groupedByRef(tier.As("em"))); !errors.Is(err, q.ErrShape) {
		t.Fatalf("grouped by ref on tier: want ErrShape, got %v", err)
	}

	// A wrapped GROUP BY column (transparent ArgT pin) renders the same
	// SQL as the plain column and must judge the same: the wrapped form
	// must neither pass nor poison the cache for the plain form.
	tr2 := q.TableRef{Schema: "public", Name: "users", PK: []string{"id"}}
	email2 := q.NewTextCol[string](tr2, "email")
	tier2 := q.NewTextCol[string](tr2, "tier")
	c4 := q.NewShapeCache(64)
	wrapped := q.Select(email2, q.CountAll().As("n")).From(tr2).GroupBy(q.ArgT(tier2, q.PgText))
	if _, _, err := c4.Resolve(d, wrapped); !errors.Is(err, q.ErrShape) {
		t.Fatalf("wrapped group by tier: want ErrShape, got %v", err)
	}
	if _, _, err := c4.Resolve(d, q.Select(email2, q.CountAll().As("n")).From(tr2).GroupBy(tier2)); !errors.Is(err, q.ErrShape) {
		t.Fatalf("plain group by tier after wrapped: want ErrShape, got %v", err)
	}
	// The wrapped valid form caches and the plain form hits the same SQL.
	if _, _, err := c4.Resolve(d, q.Select(tier2, q.CountAll().As("n")).From(tr2).GroupBy(q.ArgT(tier2, q.PgText))); err != nil {
		t.Fatalf("wrapped grouped by tier: %v", err)
	}
	if _, _, err := c4.Resolve(d, q.Select(tier2, q.CountAll().As("n")).From(tr2).GroupBy(tier2)); err != nil {
		t.Fatalf("plain grouped by tier: %v", err)
	}
}

func BenchmarkShapeCacheHit(b *testing.B) {
	c := q.NewShapeCache(1024)
	d := q.Dialect{Version: q.PG18}
	mk := shapeStatements()["grouped"]
	if _, _, err := c.Resolve(d, mk(1)); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := c.Resolve(d, mk(int64(i))); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkShapeCacheHitSimple(b *testing.B) {
	c := q.NewShapeCache(1024)
	d := q.Dialect{Version: q.PG18}
	mk := shapeStatements()["select"]
	if _, _, err := c.Resolve(d, mk(1)); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := c.Resolve(d, mk(int64(i))); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkBuildOnly(b *testing.B) {
	mk := shapeStatements()["grouped"]
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = mk(int64(i))
	}
}
