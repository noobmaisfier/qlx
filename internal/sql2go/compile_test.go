// The snippets below are what emit_test.go pins sql2go to produce, pasted
// verbatim: compiling and rendering them proves the emitted spellings are
// real API calls with the right types, not just plausible-looking text.
package sql2go_test

import (
	"testing"
	"time"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
)

// testMood is an enum-ish column type; Events carries the nullable
// time.Time (stdlib timestamptz mode) and nullable enum columns the
// fixture lacks, so MinN/MaxN over those Go types are compile-checked too.
type testMood string

type EventsT struct {
	q.TableRef
	Label    q.TextCol[qt.Null[string]]
	Mood     q.Col[qt.Null[testMood]]
	StartsAt q.TimeCol[qt.Null[time.Time]]
}

func newEvents(alias string) EventsT {
	t := q.TableRef{Schema: "public", Name: "events", Alias: alias}
	return EventsT{
		TableRef: t,
		Label:    q.NewTextCol[qt.Null[string]](t, "label"),
		Mood:     q.NewCol[qt.Null[testMood]](t, "mood"),
		StartsAt: q.NewTimeCol[qt.Null[time.Time]](t, "starts_at"),
	}
}

var Events = newEvents("")

func (EventsT) As(alias string) EventsT { return newEvents(alias) }

// DocsT carries an ArrayCol (the fixture has none), so the subscript
// assignment spellings compile against a real column.
type DocsT struct {
	q.TableRef
	ID   q.NumCol[int64]
	Tags q.ArrayCol[string]
}

func newDocs(alias string) DocsT {
	t := q.TableRef{Schema: "public", Name: "docs", Alias: alias}
	return DocsT{TableRef: t, ID: q.NewNumCol[int64](t, "id"), Tags: q.NewArrayCol[string](t, "tags")}
}

var Docs = newDocs("")

func (DocsT) As(alias string) DocsT { return newDocs(alias) }

func TestEmittedCodeCompilesAndRenders(t *testing.T) {
	u := Users.As("u")
	o := Orders.As("o")
	stmt := q.Select(u.ID, u.Email, q.Count(o.ID).As("order_count")).
		From(u).
		LeftJoin(o).On(o.UserID.EqX(u.ID)).
		Where(u.Tier.Eq("pro"), u.Nickname.IsNotNull()).
		GroupBy(u.ID).
		Having(q.Count(o.ID).Gt(5)).
		OrderBy(u.CreatedAt.Desc().NullsLast()).
		Limit(50)
	ins := q.InsertInto(Users).
		Row(Users.Email.To("a"), Users.Tier.To("pro")).
		OnConflict(Users.Email).
		DoUpdate(Users.Tier.ToX(Users.Tier.Excluded())).
		Returning(Users.ID)
	upd := q.Update(Users).
		Set(Users.Balance.ToX(Users.Balance.Add(5))).
		Where(Users.ID.Eq(7))
	del := q.DeleteFrom(Orders).All()
	nul := q.Update(Users).Set(Users.Nickname.To(qt.None[string]())).Where(Users.ID.Eq(1))
	nn := q.Select(Users.ID).From(Users).Where(Users.Nickname.Eq(qt.Some[string]("x")), Users.Balance.Add(1).Gt(10), Users.Balance.Between(1, 9), Users.Email.Lower().Eq("a"), q.Not(Users.Email.Like("%x")), Users.ID.In(1, 2, 3), Users.Balance.Gt(-5))
	ex := q.Select(u.ID, u.Email).From(u).Where(q.Exists(q.Select(o.ID).From(o).Where(o.UserID.EqX(u.ID))))
	// The spelling sql2go emits for min/max over a nullable column: Users.Nickname
	// is Operand[qt.Null[string]], so plain q.Max would infer Null[Null[string]];
	// q.MaxN/q.MinN keep qt.Null[T].
	mm := q.Select(q.MaxN(Users.Nickname), q.MinN(Users.Nickname), q.Max(Users.Balance)).From(Users)
	// The same spellings over a nullable time.Time and a nullable enum-ish type.
	mm2 := q.Select(q.MaxN(Events.StartsAt), q.MinN(Events.Mood), q.MaxN(Events.Label)).From(Events)
	// ONLY and the subscript assignment spellings.
	only := q.Select(Users.ID).From(Users.Only())
	onlyU := q.Select(u.ID).From(u.Only()).ForUpdate().Of(u)
	sub := q.Update(Docs).
		Set(Docs.Tags.At(1).To("x"), Docs.Tags.Slice(1, 2).To([]string{"a", "b"})).
		Where(Docs.ID.Eq(1))
	subIf := q.Update(Docs).Set(Docs.Tags.At(1).ToIf(qt.Of("x"))).Where(Docs.ID.Eq(1))
	for _, s := range []q.Statement{stmt, ins, upd, del, nul, nn, ex, mm, mm2, only, onlyU, sub, subIf} {
		if _, err := q.Render(q.Dialect{Version: q.PG17}, s); err != nil {
			t.Error(err)
		}
	}
}
