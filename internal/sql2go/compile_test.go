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
	Active   q.BoolCol
}

func newEvents(alias string) EventsT {
	t := q.TableRef{Schema: "public", Name: "events", Alias: alias}
	return EventsT{
		TableRef: t,
		Label:    q.NewTextCol[qt.Null[string]](t, "label"),
		Mood:     q.NewCol[qt.Null[testMood]](t, "mood"),
		StartsAt: q.NewTimeCol[qt.Null[time.Time]](t, "starts_at"),
		Active:   q.NewBoolCol(t, "active"),
	}
}

var Events = newEvents("")

func (EventsT) As(alias string) EventsT { return newEvents(alias) }

// DocsT carries an ArrayCol (the fixture has none), so the subscript
// assignment spellings compile against a real column.
type DocsT struct {
	q.TableRef
	ID    q.NumCol[int64]
	Name  q.TextCol[string]
	Tags  q.ArrayCol[string]
	Flags q.ArrayCol[bool]
}

func newDocs(alias string) DocsT {
	t := q.TableRef{Schema: "public", Name: "docs", Alias: alias}
	return DocsT{TableRef: t, ID: q.NewNumCol[int64](t, "id"), Name: q.NewTextCol[string](t, "name"), Tags: q.NewArrayCol[string](t, "tags"), Flags: q.NewArrayCol[bool](t, "flags")}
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
	// The remaining spellings sql2go emits for a real array column:
	// element assignment (To/ToNull/ToX), slice assignment from a column
	// (Slice().ToX), and ONLY on the plain and aliased table symbols
	// (Docs.Only() / d.Only(), like Users.Only() / u.Only() above).
	d := Docs.As("d")
	arrOnly := q.Select(Docs.ID).From(Docs.Only())
	arrOnlyAlias := q.Select(d.ID).From(d.Only())
	arr := q.Update(Docs).
		Set(Docs.Tags.At(1).To("x"), Docs.Tags.At(2).ToNull(), Docs.Tags.At(3).ToX(Docs.Name), Docs.Tags.Slice(1, 2).ToX(Docs.Tags)).
		Where(Docs.ID.Eq(1))
	// Subscript reads: At(i) selectable directly or via .Expr(), slice via .Expr().
	arrRead := q.Select(Docs.Tags.At(1), Docs.Tags.Slice(1, 2).Expr()).From(Docs).Where(Docs.Tags.At(2).Expr().Eq(qt.Some("x")))
	// A boolean column used as a condition: Eq(true) (also under Not),
	// while an explicit IS TRUE spells IsTrue().
	boolCond := q.Select(Events.Label).From(Events).Where(Events.Active.Eq(true), q.Not(Events.Active.Eq(true)), Events.Active.IsTrue())
	// CASE NULL branches as q.Val(qt.None[T]()) operands, all-literal
	// CASE, literal CAST via q.Val, and bare subscript forms
	// (COALESCE / IN / bare boolean condition).
	caseNull := q.Select(q.Case[qt.Null[string]]().WhenX(Users.ID.Gt(0), q.Val(qt.None[string]())).ElseX(Users.Nickname)).From(Users)
	caseNullElse := q.Select(q.Case[qt.Null[string]]().WhenX(Users.ID.Gt(0), Users.Nickname).ElseX(q.Val(qt.None[string]()))).From(Users)
	caseLit := q.Select(q.Case[string]().When(Users.Tier.Eq("pro"), "pro").Else("standard")).From(Users)
	castLit := q.Select(q.Cast(q.Val(5), q.PgInt8), q.Cast(q.Val("x"), q.PgText)).From(Users)
	bareForms := q.Select(q.Coalesce(Docs.Tags.At(1).Expr(), "x")).From(Docs).Where(Docs.Tags.At(1).Expr().In(qt.Some[string]("x")), Docs.Flags.At(1).Expr().Eq(qt.Some[bool](true)))
	for _, s := range []q.Statement{stmt, ins, upd, del, nul, nn, ex, mm, mm2, only, onlyU, sub, subIf, arrOnly, arrOnlyAlias, arr, arrRead, boolCond, caseNull, caseNullElse, caseLit, castLit, bareForms} {
		if _, err := q.Render(q.Dialect{Version: q.PG17}, s); err != nil {
			t.Error(err)
		}
	}
}
