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

// Typed-nil values (*T)(nil) held in a non-nil interface: they slip past
// == nil checks, and every one of these used to panic somewhere.
func TestTypedNilStatementsFailInsteadOfPanicking(t *testing.T) {
	var nilStmt q.Statement = (*q.SelectQuery)(nil)
	var nilQuery q.Query = (*q.SelectQuery)(nil)
	var nilBody q.CTEBody = (*q.SelectQuery)(nil)
	var nilValue q.Value = (*q.Expr[int64])(nil)
	var nilSel q.Selectable = (*q.Expr[int64])(nil)
	var nilRet q.ReturningItem = (*q.Expr[int64])(nil)
	var nilFrom q.FromItem = (*UsersT)(nil)
	var nilXML *q.Expr[qt.XML]

	validQ := q.Select(Users.ID).From(Users)
	cases := map[string]q.Statement{
		"render typed nil":         nilStmt,
		"explain typed nil":        q.Explain(nilStmt),
		"prepare typed nil":        q.Prepare("p", nilStmt),
		"tagged typed nil":         q.Tagged("t", nilStmt),
		"declare cursor":           q.DeclareCursor("c", nilQuery),
		"copy query out":           q.CopyQueryOut(nilQuery),
		"exists":                   q.Select(Users.ID).From(Users).Where(q.Exists(nilQuery)),
		"in select":                q.Select(Users.ID).From(Users).Where(q.InSelect(q.Val[int64](1), nilQuery)),
		"not in select":            q.Select(Users.ID).From(Users).Where(q.NotInSelect(Users.ID, nilQuery)),
		"any select":               q.Select(Users.ID).From(Users).Where(q.AnySelect(Users.ID, q.OpEq, nilQuery)),
		"all select":               q.Select(Users.ID).From(Users).Where(q.AllSelect(Users.ID, q.OpEq, nilQuery)),
		"scalar query":             q.Select(q.Scalar(nilQuery, Users.ID)).From(Users),
		"array from query":         q.Select(q.ArrayFromQuery(nilQuery, Users.ID)).From(Users),
		"union left":               q.Union(nilQuery, validQ),
		"union right":              q.Union(validQ, nilQuery),
		"select union nil":         validQ.Union(nilQuery),
		"derived nil query":        q.Select(q.Val[int64](1)).From(q.Subquery(nilQuery, "s")),
		"lateral nil query":        q.Select(Users.ID).From(Users).Join(q.Lateral(nilQuery, "s")).On(q.True),
		"cte body":                 q.Select(Users.ID).With(q.NewCTE("x", nilBody)).From(Users),
		"recursive anchor":         q.Select(Users.ID).With(q.Recursive("t", nilQuery, func(self q.CTE) q.Query { return validQ })).From(Users),
		"recursivedistinct anchor": q.Select(Users.ID).With(q.RecursiveDistinct("t", nilQuery, func(self q.CTE) q.Query { return validQ })).From(Users),
		"recursive step":           q.Select(Users.ID).With(q.Recursive("t", validQ, func(self q.CTE) q.Query { return nilQuery })).From(Users),
		"insert from query":        q.InsertInto(Users).Columns(Users.ID).FromQuery(nilQuery),
		"select item":              q.Select(nilSel).From(Users),
		"group by":                 q.Select(Users.ID).From(Users).GroupBy(nilValue),
		"distinct on":              q.Select(Users.ID).From(Users).DistinctOn(nilValue),
		"rollup":                   q.Select(Users.ID).From(Users).GroupBy(q.Rollup(nilValue)),
		"cube":                     q.Select(Users.ID).From(Users).GroupBy(q.Cube(nilValue)),
		"grouping sets":            q.Select(Users.ID).From(Users).GroupBy(q.GroupingSets(q.SetOf(nilValue))),
		"func call arg":            q.Select(q.FuncCall[int64]("f", "g", nilValue)).From(Users),
		"call arg":                 q.Call(q.Procedure{Name: "p"}, nilValue),
		"xml concat":               q.Select(q.XMLConcat(nilXML)).From(Users),
		"json array":               q.Select(q.JSONArray(nilValue).Expr()).From(Users),
		"window partition":         q.Select(q.RowNumber().Over(q.Window().PartitionBy(nilValue))).From(Users),
		"returning":                q.InsertInto(Users).DefaultValues().Returning(nilRet),
		"from":                     q.Select(Users.ID).From(nilFrom),
		"join":                     q.Select(Users.ID).From(Users).Join(nilFrom).On(q.True),
		"cross join":               q.Select(Users.ID).From(Users).CrossJoin(nilFrom),
		"join using nil":           q.Select(Users.ID).From(Users).Join(nilFrom).Using("id"),
		"natural join":             q.Select(Users.ID).From(Users).NaturalJoin(nilFrom),
		"natural left join":        q.Select(Users.ID).From(Users).NaturalLeftJoin(nilFrom),
		"natural right join":       q.Select(Users.ID).From(Users).NaturalRightJoin(nilFrom),
		"natural full join":        q.Select(Users.ID).From(Users).NaturalFullJoin(nilFrom),
		"update from":              q.Update(Users).Set(Users.Email.To("x")).From(nilFrom).All(),
		"delete using":             q.DeleteFrom(Users).Using(nilFrom).All(),
		"merge using":              q.Merge(Users).Using(nilFrom).On(Users.ID.EqX(Users.ID)).WhenMatched().ThenDoNothing(),
		"count agg":                q.Select(q.Count((*q.Expr[int64])(nil))).From(Users),
		"sum agg":                  q.Select(q.SumBig((*q.Expr[int64])(nil))).From(Users),
		"gtx operand":              q.Select(Users.ID).From(Users).Where(Users.ID.GtX((*q.Expr[int64])(nil))),
		"json array from":          q.Select(q.JSONArrayFrom(nilQuery).Expr()).From(Users),
		"subquery in select":       q.Select(q.Val[int64](1)).From(q.Subquery(nilQuery, "s")),
		"set byname":               q.Union(validQ, validQ).OrderBy(validQ.Union(nilQuery).ByName(nilValue.(q.NameRef))),
	}
	for name, st := range cases {
		t.Run(name, func(t *testing.T) { wantShape(t, st) })
	}
	if _, _, err := q.SQL(testDialect, nilStmt); !errors.Is(err, q.ErrShape) {
		t.Errorf("SQL typed nil: want ErrShape, got %v", err)
	}
	if _, _, err := q.DefaultShapes.Resolve(testDialect, nilStmt); !errors.Is(err, q.ErrShape) {
		t.Errorf("Resolve typed nil: want ErrShape, got %v", err)
	}
	cache := q.NewCache(4)
	if _, err := cache.Render(testDialect, "k", func() q.Statement { return nilStmt }); !errors.Is(err, q.ErrShape) {
		t.Errorf("Cache.Render typed nil: want ErrShape, got %v", err)
	}
	if _, err := cache.Render(testDialect, "k2", nil); !errors.Is(err, q.ErrShape) {
		t.Errorf("Cache.Render nil build: want ErrShape, got %v", err)
	}
	// outNames / OutputColumn must not call selectNode on a typed nil.
	if got := q.Select(nilSel).OutputNames(); len(got) != 1 || got[0] != "" {
		t.Errorf("OutputNames typed nil: %v", got)
	}
}

func TestNilConstructorArgumentsFailInsteadOfPanicking(t *testing.T) {
	validQ := q.Select(Users.ID).From(Users)
	var nilExpr *q.Expr[int64]
	cases := map[string]q.Statement{
		"scalar nil col":      q.Select(q.Scalar[int64](validQ, nil)).From(Users),
		"scalarN nil col":     q.Select(q.ScalarN[int64](validQ, nil)).From(Users),
		"scalar typednil col": q.Select(q.Scalar[int64](validQ, nilExpr)).From(Users),
		"array typednil col":  q.Select(q.ArrayFromQuery[int64](validQ, nilExpr)).From(Users),
		"ref nil src":         q.Select(q.Ref[int64](nil, Users.ID)).From(Users),
		"ref nil handle":      q.Select(q.Ref[int64](Users, nil)).From(Users),
		"refnum nil src":      q.Select(q.RefNum[int64](nil, Users.ID)).From(Users),
		"refnum nil handle":   q.Select(q.RefNum[int64](Users, nil)).From(Users),
		"reftext nil src":     q.Select(q.RefText[string](nil, Users.Email)).From(Users),
		"reftext nil handle":  q.Select(q.RefText[string](Users, nil)).From(Users),
		"reftime nil src":     q.Select(q.RefTime[time.Time](nil, Users.CreatedAt)).From(Users),
		"refdate nil handle":  q.Select(q.RefDate[time.Time](Users, nil)).From(Users),
		"refbool nil src":     q.Select(q.RefBool(nil, nil)).From(Users),
		"ref typednil src":    q.Select(q.Ref((*UsersT)(nil), Users.ID)).From(Users),
		"toX nil":             q.Update(Users).Set(Users.Email.ToX(nil)).All(),
		"toX typednil":        q.Update(Users).Set(Users.Email.ToX((*q.Expr[string])(nil))).All(),
	}
	// RefBool needs a bool typedName; the nil/nil case above covers nil src and
	// handle together. Run the rest.
	for name, st := range cases {
		t.Run(name, func(t *testing.T) { wantShape(t, st) })
	}
}

func TestZeroExpressionConstructorsFailInsteadOfPanicking(t *testing.T) {
	cases := map[string]q.Statement{
		"pat notlike":      q.Select(Users.ID).From(Users).Where(q.TextExpr[string]{}.NotLike("x")),
		"pat likeescape":   q.Select(Users.ID).From(Users).Where(q.TextExpr[string]{}.LikeEscape(q.PatLike, "x", `\`)),
		"between":          q.Select(Users.ID).From(Users).Where(q.NumExpr[int64]{}.NotBetween(1, 2)),
		"between sym":      q.Select(Users.ID).From(Users).Where(q.NumExpr[int64]{}.BetweenSymmetric(1, 2)),
		"collate":          q.Select(q.Expr[string]{}.Collate("C")).From(Users),
		"case absent":      q.Select(q.Case[int64]().When(q.Pred{}, 1).Else(0)).From(Users),
		"case whenx nil":   q.Select(q.Case[int64]().WhenX(q.True, nil).Else(0)).From(Users),
		"window empty":     q.Select(q.RowNumber().Over(q.Window().PartitionBy(q.Expr[int64]{}))).From(Users),
		"agg empty":        q.Select(q.Count(q.Expr[int64]{})).From(Users),
		"lagdefault empty": q.Select(q.LagDefault(q.Expr[int64]{}, 1, 0).Over(q.Window())).From(Users),
	}
	for name, st := range cases {
		t.Run(name, func(t *testing.T) { wantShape(t, st) })
	}
}

func TestPassingEmptyArgFailsInsteadOfPanicking(t *testing.T) {
	doc := q.NewParam[qt.RawJSON]()
	path := q.Root()
	cases := map[string]q.Statement{
		"exists":             q.Select(Users.ID).From(Users).Where(q.JSONExists(doc, path).Passing(q.PassArg{}).Pred()),
		"value":              q.Select(Users.ID).From(Users).Where(q.JSONValue(doc, path, q.PgText).Passing(q.PassArg{}).Expr().EqX(q.Val(qt.Some("x")))),
		"query":              q.Select(q.JSONQuery(doc, path).Passing(q.PassArg{}).Expr()).From(Users),
		"table":              q.Select(q.Val[int64](1)).From(q.JSONTable(doc, path, "j", q.JSONColValue(q.NewField[string]("a"), q.PgText, path)).Passing(q.PassArg{})),
		"pass empty operand": q.Select(Users.ID).From(Users).Where(q.JSONExists(doc, path).Passing(q.Pass[int64]("v", nil)).Pred()),
	}
	for name, st := range cases {
		t.Run(name, func(t *testing.T) { wantShape(t, st) })
	}
}

func renderArgs(t *testing.T, st q.Statement) []any {
	t.Helper()
	s, err := q.Render(testDialect, st)
	if err != nil {
		t.Fatal(err)
	}
	args, err := s.Args()
	if err != nil {
		t.Fatal(err)
	}
	return args
}

func wantFirstSlice(t *testing.T, args []any, want int64) {
	t.Helper()
	got, ok := args[0].([]int64)
	if !ok {
		t.Fatalf("arg0 is %T, want []int64", args[0])
	}
	if len(got) == 0 || got[0] != want {
		t.Errorf("captured slice mutated to %v, want first %d", got, want)
	}
}

func TestSliceValuesClonedAtConstruction(t *testing.T) {
	tref := q.TableRef{Schema: "public", Name: "t"}
	arrCol := q.NewCol[[]int64](tref, "arr")

	t.Run("Val", func(t *testing.T) {
		v := []int64{1, 2}
		st := q.Select(q.Val(v)).From(tref)
		v[0] = 999
		wantFirstSlice(t, renderArgs(t, st), 1)
	})
	t.Run("To", func(t *testing.T) {
		v := []int64{1}
		st := q.InsertInto(tref).Row(arrCol.To(v))
		v[0] = 999
		wantFirstSlice(t, renderArgs(t, st), 1)
	})
	t.Run("ToIf and ToOrDefault", func(t *testing.T) {
		v := []int64{1}
		st := q.InsertInto(tref).Row(arrCol.ToIf(qt.Of(v)))
		v[0] = 999
		wantFirstSlice(t, renderArgs(t, st), 1)
		v2 := []int64{2}
		st2 := q.InsertInto(tref).Row(arrCol.ToOrDefault(qt.Of(v2)))
		v2[0] = 999
		wantFirstSlice(t, renderArgs(t, st2), 2)
	})
	t.Run("Eq Ne IsDistinctFrom", func(t *testing.T) {
		for name, mk := range map[string]func([]int64) q.Pred{
			"Eq":                arrCol.Eq,
			"Ne":                arrCol.Ne,
			"IsDistinctFrom":    arrCol.IsDistinctFrom,
			"IsNotDistinctFrom": arrCol.IsNotDistinctFrom,
		} {
			t.Run(name, func(t *testing.T) {
				v := []int64{1}
				st := q.Select(arrCol).From(tref).Where(mk(v))
				v[0] = 999
				wantFirstSlice(t, renderArgs(t, st), 1)
			})
		}
	})
	t.Run("Case When Else", func(t *testing.T) {
		v, e := []int64{1}, []int64{2}
		st := q.Select(q.Case[[]int64]().When(q.True, v).Else(e)).From(tref)
		v[0], e[0] = 999, 999
		args := renderArgs(t, st)
		wantFirstSlice(t, args, 1)
		if got := args[1].([]int64); got[0] != 2 {
			t.Errorf("Else slice mutated: %v", got)
		}
	})
	t.Run("Coalesce and NullIf", func(t *testing.T) {
		fb := []int64{1}
		st := q.Select(q.Coalesce(q.Val(qt.Some([]int64{9})), fb)).From(tref)
		fb[0] = 999
		// Coalesce's fallback is the second arg; the first is Some's slice.
		args := renderArgs(t, st)
		if got := args[1].([]int64); got[0] != 1 {
			t.Errorf("Coalesce fallback mutated: %v", got)
		}
		b := []int64{3}
		st2 := q.Select(q.NullIf(arrCol, b)).From(tref)
		b[0] = 999
		args2 := renderArgs(t, st2)
		if got := args2[0].([]int64); got[0] != 3 {
			t.Errorf("NullIf value mutated: %v", got)
		}
	})
	t.Run("KeyCol After", func(t *testing.T) {
		v := []int64{1}
		st := q.Select(arrCol).From(tref).Where(q.After(q.KeyAsc(arrCol).After(v)))
		v[0] = 999
		wantFirstSlice(t, renderArgs(t, st), 1)
	})
	t.Run("LagDefault LeadDefault", func(t *testing.T) {
		d := []int64{1}
		st := q.Select(q.LagDefault(arrCol, 1, d).Over(q.Window())).From(tref)
		d[0] = 999
		args := renderArgs(t, st)
		found := false
		for _, a := range args {
			if s, ok := a.([]int64); ok && len(s) > 0 && s[0] == 1 {
				found = true
			}
		}
		if !found {
			t.Errorf("LagDefault def mutated: %v", args)
		}
		d2 := []int64{4}
		st2 := q.Select(q.LeadDefault(arrCol, 1, d2).Over(q.Window())).From(tref)
		d2[0] = 999
		args2 := renderArgs(t, st2)
		found = false
		for _, a := range args2 {
			if s, ok := a.([]int64); ok && len(s) > 0 && s[0] == 4 {
				found = true
			}
		}
		if !found {
			t.Errorf("LeadDefault def mutated: %v", args2)
		}
	})
	t.Run("ArrayExpr Has", func(t *testing.T) {
		ac := q.NewArrayCol[[]int64](tref, "arrs")
		v := []int64{1}
		st := q.Select(ac).From(tref).Where(ac.Has(v))
		v[0] = 999
		wantFirstSlice(t, renderArgs(t, st), 1)
	})
}

func TestConstructorSlicesClonedAtCapture(t *testing.T) {
	t.Run("ForeignKey", func(t *testing.T) {
		pairs := []q.FKColumns{q.FKPair(Orders.UserID, Users.ID)}
		fk := q.NewForeignKey("fk", pairs...)
		pairs[0] = q.FKPair(Orders.Total, Users.Balance)
		st := q.Select(Orders.ID).From(Orders).Join(Users).OnFK(fk)
		s, err := q.Render(testDialect, st)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(s.SQL, `"orders"."user_id"`) {
			t.Errorf("ForeignKey aliased caller pairs: %s", s.SQL)
		}
	})
	t.Run("Explain", func(t *testing.T) {
		opts := []q.ExplainOption{q.Analyze}
		st := q.Explain(q.Select(Users.ID).From(Users), opts...)
		opts[0] = q.NoCosts
		s, err := q.Render(testDialect, st)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(s.SQL, "ANALYZE") {
			t.Errorf("Explain aliased opts: %s", s.SQL)
		}
	})
	t.Run("Checkpoint", func(t *testing.T) {
		opts := []q.CheckpointOption{q.CheckpointFast}
		st := q.Checkpoint(opts...)
		opts[0] = q.CheckpointSpread
		s, err := q.Render(testDialect, st)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(s.SQL, "MODE FAST") {
			t.Errorf("Checkpoint aliased opts: %s", s.SQL)
		}
	})
	t.Run("Repack", func(t *testing.T) {
		opts := []q.RepackOption{q.RepackConcurrently}
		st := q.Repack(opts, Users, "")
		opts[0] = q.RepackVerbose
		s, err := q.Render(testDialect, st)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(s.SQL, "CONCURRENTLY") {
			t.Errorf("Repack aliased opts: %s", s.SQL)
		}
	})
}
