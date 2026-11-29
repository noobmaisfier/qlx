package qlx_test

import (
	"errors"
	"strings"
	"testing"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
)

func TestPlanAdvice(t *testing.T) {
	u, o := Users.As("u"), Orders.As("o")
	adv := q.Advice(
		q.JoinOrder(q.Rel(q.On(u)), q.Group(q.Rel(q.On(o)), q.Rel(q.OnAlias("x").Occurrence(2)))),
		q.HashJoin(q.On(o)),
		q.NestedLoopMemoize.Together(q.On(u), q.On(o)),
		q.IndexScan(q.On(o), "public.orders_pkey"),
		q.GatherTogether(q.On(u), q.On(o)),
	)
	s, err := adv.String()
	if err != nil {
		t.Fatal(err)
	}
	want := "JOIN_ORDER(u (o x#2)) HASH_JOIN(o) NESTED_LOOP_MEMOIZE((u o)) INDEX_SCAN(o public.orders_pkey) GATHER((u o))"
	if s != want {
		t.Fatalf("got  %s\nwant %s", s, want)
	}
	sql, args, err := q.SQL(q.Dialect{Version: q.PG19}, adv.Set(true))
	if err != nil || !strings.Contains(sql, "set_config('pg_plan_advice.advice', $1, $2)") || args[0] != want {
		t.Fatalf("%q %v %v", sql, args, err)
	}
	if _, _, err := q.SQL(q.Dialect{Version: q.PG18}, adv.Set(true)); err == nil {
		t.Fatal("PostgreSQL 18 must be refused")
	}
	for _, bad := range []struct {
		name string
		item q.AdviceItem
		want error
	}{
		{"empty seq scan", q.SeqScan(), q.ErrShape},
		{"bad alias", q.SeqScan(q.OnAlias("a b")), q.ErrInvalidIdent},
		{"nil table", q.SeqScan(q.On(nil)), q.ErrInvalidIdent},
		{"occurrence 0", q.SeqScan(q.OnAlias("a").Occurrence(0)), q.ErrShape},
		{"occurrence -1", q.SeqScan(q.OnAlias("a").Occurrence(-1)), q.ErrShape},
		{"partition schema only", q.SeqScan(q.OnAlias("a").Partition("public", "")), q.ErrInvalidIdent},
		{"single join order", q.JoinOrder(q.Rel(q.OnAlias("a"))), q.ErrShape},
		{"empty group", q.JoinOrder(q.Rel(q.OnAlias("a")), q.Group()), q.ErrShape},
		{"single item group", q.JoinOrder(q.Rel(q.OnAlias("a")), q.Group(q.Rel(q.OnAlias("b")))), q.ErrShape},
		{"empty swappable", q.JoinOrder(q.Rel(q.OnAlias("a")), q.Swappable()), q.ErrShape},
		{"single item swappable", q.JoinOrder(q.Rel(q.OnAlias("a")), q.Swappable(q.Rel(q.OnAlias("b")))), q.ErrShape},
		{"swappable containing group", q.JoinOrder(q.Rel(q.OnAlias("a")), q.Swappable(q.Group(q.Rel(q.OnAlias("b")), q.Rel(q.OnAlias("c"))))), q.ErrShape},
		{"bad index ident", q.IndexScan(q.OnAlias("a"), "bad name"), q.ErrInvalidIdent},
		{"too many dots index", q.IndexScan(q.OnAlias("a"), "db.public.idx"), q.ErrInvalidIdent},
	} {
		if _, err := q.Advice(bad.item).String(); !errors.Is(err, bad.want) {
			t.Errorf("%s: want %v, got %v", bad.name, bad.want, err)
		}
	}
	// Swappable with 2 valid items renders {b c}.
	s2, err := q.Advice(q.JoinOrder(q.Rel(q.OnAlias("a")), q.Swappable(q.Rel(q.OnAlias("b")), q.Rel(q.OnAlias("c"))))).String()
	if err != nil || s2 != "JOIN_ORDER(a {b c})" {
		t.Fatalf("swappable: %q, %v", s2, err)
	}
	if sql, _, err := q.SQL(q.Dialect{Version: q.PG19}, q.Explain(q.Select(Users.ID).From(Users), q.PlanAdvice)); err != nil || !strings.Contains(sql, "PLAN_ADVICE") {
		t.Fatalf("%q %v", sql, err)
	}
}
