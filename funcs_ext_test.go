package qlx_test

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
	"github.com/noobmaisfier/qlx/qt"
)

func TestOperatorSymbolsCannotCarrySQL(t *testing.T) {
	bad := []string{"", "||; DROP TABLE users", "a", "--", "+/*", "|| 'x'", "+\n"}
	for _, sym := range bad {
		e := q.BinaryOp[string]("pg_catalog", sym, q.Arg(Users.Email), q.Arg(Users.Email))
		_, _, err := q.SQL(q.Dialect{Version: q.PG19}, q.Select(e).From(Users))
		if !errors.Is(err, q.ErrInvalidIdent) {
			t.Errorf("symbol %q was accepted: %v", sym, err)
		}
	}
	e := q.BinaryOp[string]("pg_catalog", "||", q.Arg(Users.Email), q.Arg(Users.Email))
	sql, _, err := q.SQL(q.Dialect{Version: q.PG19}, q.Select(e).From(Users))
	want := `SELECT ("users"."email" OPERATOR("pg_catalog".||) "users"."email") FROM "public"."users"`
	if err != nil || sql != want {
		t.Fatalf("got %q, %v", sql, err)
	}
}

// Built-ins that a later major removed carry an upper bound: rendering for a
// target at or past it fails the same way a too-new construct does.
func TestRangeGatedBuiltins(t *testing.T) {
	arg := q.Val(int32(1))
	cases := []struct {
		name string
		e    q.Statement
	}{
		{"function", q.Select(q.FuncCallRange[int32](0, 18, "pg_catalog", "gone", arg))},
		{"binary operator", q.Select(q.BinaryOpRange[int32](0, 18, "pg_catalog", "@@@", arg, arg))},
		{"prefix operator", q.Select(q.PrefixOpRange[int32](0, 18, "pg_catalog", "@@@", arg))},
	}
	for _, c := range cases {
		if _, err := q.Render(q.Dialect{Version: q.PG17}, c.e); err != nil {
			t.Errorf("%s must render on 17: %v", c.name, err)
		}
		for _, v := range []int{q.PG18, q.PG19} {
			_, err := q.Render(q.Dialect{Version: v}, c.e)
			if !errors.Is(err, q.ErrUnsupportedByServer) || !strings.Contains(err.Error(), "removed in PostgreSQL 18") {
				t.Errorf("%s on %d: want a removal error, got %v", c.name, v, err)
			}
		}
	}
	// Both bounds at once: [18, 19).
	e := q.Select(q.FuncCallRange[int32](18, 19, "pg_catalog", "blip", arg))
	for v, ok := range map[int]bool{q.PG17: false, q.PG18: true, q.PG19: false} {
		_, err := q.Render(q.Dialect{Version: v}, e)
		if (err == nil) != ok {
			t.Errorf("[18,19) on %d: err=%v want ok=%v", v, err, ok)
		}
	}
}

func TestFuncsAndExtFixes(t *testing.T) {
	d := q.Dialect{Version: q.PG18}

	// 1. ArgT(Val(x), pgType) must cast to the declared PgType, even when
	// pgTypeName guesses "text" (enums, domains, name, citext).
	type userRole string
	roleType := q.NewPgType[userRole]("public", "user_role")
	st, err := q.Render(d, q.Select(q.FuncCall[userRole]("public", "check_role", q.ArgT(q.Val(userRole("admin")), roleType))).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.SQL, `CAST($1 AS "public"."user_role")`) || strings.Contains(st.SQL, `::text`) {
		t.Errorf("ArgT(Val(enum)) wrong cast: %s", st.SQL)
	}
	nameType := q.NewPgType[string]("pg_catalog", "name")
	st, err = q.Render(d, q.Select(q.FuncCall[bool]("pg_catalog", "has_schema", q.ArgT(q.Val("public"), nameType))).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.SQL, `CAST($1 AS "pg_catalog"."name")`) || strings.Contains(st.SQL, `::text`) {
		t.Errorf("ArgT(Val(string), name) wrong cast: %s", st.SQL)
	}

	// 2. User struct with (V, Valid) must NOT be treated as qt.Null[T].
	type pair struct {
		V     int32
		Valid bool
	}
	st, err = q.Render(d, q.Select(q.Val(pair{V: 1, Valid: true})).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(st.SQL, "::int4") {
		t.Errorf("user (V, Valid) struct must not cast as int4: %s", st.SQL)
	}
	st, err = q.Render(d, q.Select(q.FuncCall[int32]("pg_catalog", "abs", q.ArgP(q.Val(qt.Some(int32(5)))))).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.SQL, "$1::int4") {
		t.Errorf("ArgP(Val(qt.Some(int32))) missing int4 cast: %s", st.SQL)
	}

	// 3. Range/Multirange[qt.Timestamptz] must pin to tstzrange / tstzmultirange.
	st, err = q.Render(d, q.Select(q.Val(qt.Range[qt.Timestamptz]{}), q.Val(qt.Multirange[qt.Timestamptz]{})).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.SQL, "$1::tstzrange") || !strings.Contains(st.SQL, "$2::tstzmultirange") {
		t.Errorf("Range/Multirange[qt.Timestamptz] casts missing: %s", st.SQL)
	}

	// 4. Nested Neg through NotNull on PG < 19 must not emit "--".
	nnNeg := q.NumExpr[int64]{Expr: q.NotNull(q.Nullable(Users.Balance.Neg()))}.Neg()
	st, err = q.Render(d, q.Select(nnNeg, Users.ID).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(st.SQL, "--") {
		t.Errorf("NotNull(Neg()).Neg() emitted SQL comment on PG18: %s", st.SQL)
	}

	// 5. Nil Value / nil Operand / zero Expr must fail with ErrShape instead of panicking or turning binary ops into prefix ops.
	var (
		zeroInt   q.Expr[int64]
		zeroBool  q.BoolExpr
		zeroText  q.TextExpr[string]
		zeroNum   q.NumExpr[int64]
		zeroTime  q.TimeExpr[time.Time]
		zeroDate  q.DateExpr[qt.Date]
		zeroArr   q.ArrayExpr[int32]
		zeroJSON  q.JSONExpr[qt.RawJSON]
		nilOpInt  q.Operand[int64]
		nilOpF64  q.Operand[float64]
		nilOpNull q.Operand[qt.Null[int64]]
		nilOpDate q.Operand[qt.Date]
	)
	bad := map[string]q.Statement{
		"FuncCall nil":          q.Select(q.FuncCall[int64]("pg_catalog", "abs", nil)).From(Users),
		"FuncCall zero":         q.Select(q.FuncCall[int64]("pg_catalog", "abs", zeroInt)).From(Users),
		"FuncCallSince nil":     q.Select(q.FuncCallSince[int64](18, "pg_catalog", "abs", nil)).From(Users),
		"FuncCallRange nil":     q.Select(q.FuncCallRange[int64](0, 19, "pg_catalog", "abs", nil)).From(Users),
		"BinaryOp nil left":     q.Select(q.BinaryOp[int64]("pg_catalog", "+", nil, Users.Balance)).From(Users),
		"BinaryOp zero left":    q.Select(q.BinaryOp[int64]("pg_catalog", "+", zeroInt, Users.Balance)).From(Users),
		"BinaryOp nil right":    q.Select(q.BinaryOp[int64]("pg_catalog", "+", Users.Balance, nil)).From(Users),
		"PrefixOp nil":          q.Select(q.PrefixOp[int64]("pg_catalog", "-", nil)).From(Users),
		"BinaryOpSince nil":     q.Select(q.BinaryOpSince[int64](18, "pg_catalog", "+", nil, Users.Balance)).From(Users),
		"PrefixOpSince nil":     q.Select(q.PrefixOpSince[int64](18, "pg_catalog", "-", nil)).From(Users),
		"BinaryOpRange nil":     q.Select(q.BinaryOpRange[int64](0, 19, "pg_catalog", "+", nil, Users.Balance)).From(Users),
		"PrefixOpRange nil":     q.Select(q.PrefixOpRange[int64](0, 19, "pg_catalog", "-", nil)).From(Users),
		"Arg nil":               q.Select(q.FuncCall[int64]("pg_catalog", "abs", q.Arg(nilOpInt))).From(Users),
		"ArgT nil":              q.Select(q.FuncCall[int64]("pg_catalog", "abs", q.ArgT(nilOpInt, q.PgInt8))).From(Users),
		"ArgP nil":              q.Select(q.FuncCall[int64]("pg_catalog", "abs", q.ArgP(nilOpInt))).From(Users),
		"Cast nil":              q.Select(q.Cast(nilOpInt, q.PgInt8)).From(Users),
		"CastN nil":             q.Select(q.CastN(nilOpInt, q.PgInt8)).From(Users),
		"NotNull nil":           q.Select(q.NotNull(nilOpNull)).From(Users),
		"Nullable nil":          q.Select(q.Nullable(nilOpInt)).From(Users),
		"Coalesce nil":          q.Select(q.Coalesce(nilOpNull, 0)).From(Users),
		"CoalesceOp nil":        q.Select(q.CoalesceOp(nilOpNull, nilOpNull)).From(Users),
		"CoalesceOpDefault nil": q.Select(q.CoalesceOpDefault(nilOpNull, nilOpInt)).From(Users),
		"NullIf nil":            q.Select(q.NullIf(nilOpInt, 0)).From(Users),
		"Greatest nil":          q.Select(q.Greatest(nilOpInt)).From(Users),
		"Least zero":            q.Select(q.Least[int64](Users.Balance, zeroInt)).From(Users),
		"Case WhenX nil":        q.Select(q.Case[int64]().WhenX(q.True, nilOpInt).End()).From(Users),
		"Case ElseX nil":        q.Select(q.Case[int64]().When(q.True, 1).ElseX(nilOpInt)).From(Users),
		"Gamma nil":             q.Select(q.Gamma(nilOpF64)).From(Users),
		"Lgamma nil":            q.Select(q.Lgamma(nilOpF64)).From(Users),
		"BoolExpr zero IsTrue":  q.Select(Users.ID).From(Users).Where(zeroBool.IsTrue()),
		"TextExpr zero Trim":    q.Select(zeroText.Trim()).From(Users),
		"NumExpr zero Neg":      q.Select(zeroNum.Neg()).From(Users),
		"NumExpr zero Mod":      q.Select(zeroNum.Mod(2)).From(Users),
		"TimeExpr zero Diff":    q.Select(zeroTime.Diff(q.Now())).From(Users),
		"TimeExpr Diff nil":     q.Select(q.Now().Diff(nil)).From(Users),
		"DateExpr zero AddDays": q.Select(zeroDate.AddDays(1)).From(Users),
		"DateExpr Diff nil":     q.Select(q.CurrentDate().Diff(nilOpDate)).From(Users),
		"Extract nil":           q.Select(q.Extract(q.FieldYear, nilOpDate)).From(Users),
		"ArrayExpr zero Has":    q.Select(Users.ID).From(Users).Where(zeroArr.Has(1)),
		"JSONExpr zero Get":     q.Select(zeroJSON.Get("k")).From(Users),
	}
	for name, stmt := range bad {
		if _, err := q.Render(d, stmt); !errors.Is(err, q.ErrShape) {
			t.Errorf("%s: want ErrShape, got %v", name, err)
		}
	}
}

func TestDateAndClockFamilies(t *testing.T) {
	d := q.Dialect{Version: q.PG18}

	// DateExpr: AddDays/SubDays keep DateExpr, AddInterval yields TimeExpr[Null[LocalTime]], Diff yields Expr[Null[int32]].
	var _ q.DateExpr[qt.Date] = q.CurrentDate().AddDays(3).SubDays(1)
	var _ q.TimeExpr[qt.Null[qt.LocalTime]] = q.CurrentDate().AddInterval(qt.Interval{Days: 1})
	var _ q.Expr[qt.Null[int32]] = q.CurrentDate().Diff(q.CurrentDate())

	// Extract accepts TimeExpr, DateExpr, and ClockExpr.
	st, err := q.Render(d, q.Select(
		q.Extract(q.FieldYear, q.CurrentDate()).As("yr"),
		q.Extract(q.FieldHour, q.LocalTime()).As("hr"),
		q.Extract(q.FieldEpoch, q.CurrentTime()).As("ep"),
		q.CurrentDate().AddDays(5).As("d"),
		q.CurrentDate().Diff(q.CurrentDate().SubDays(2)).As("days"),
		q.CurrentDate().AddInterval(qt.Interval{Days: 1}).As("ts"),
	).From(Users).Where(
		q.CurrentDate().Between(qt.DateOf(2020, 1, 1), qt.DateOf(2030, 1, 1)),
		q.LocalTime().Between(qt.TimeOfDayOf(0, 0, 0, 0), qt.TimeOfDayOf(23, 59, 59, 0)),
		q.CurrentTime().Gt(qt.TimeTZ{}),
	))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.SQL, "EXTRACT(YEAR FROM CURRENT_DATE)") ||
		!strings.Contains(st.SQL, "CURRENT_DATE + $1::int4") ||
		!strings.Contains(st.SQL, "CURRENT_DATE + $3::interval") {
		t.Errorf("unexpected Date/Clock SQL: %s", st.SQL)
	}

	// RefDate preserves DateExpr across CTEs.
	dc := q.NewCTE("dc", q.Select(q.CurrentDate().As("d")))
	df := q.NewField[qt.Date]("d")
	if _, err := q.Render(d, q.Select(q.RefDate(dc, df).AddDays(1).As("next")).With(dc).From(dc)); err != nil {
		t.Fatalf("RefDate: %v", err)
	}
}

func TestValNamedSliceTypes(t *testing.T) {
	d := q.Dialect{Version: q.PG18}
	vt := q.NewPgType[qt.Vector]("public", "vector")

	sqlVec, _, err := q.SQL(d, q.Select(q.Cast(q.Val(qt.Vector{1, 2}), vt)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sqlVec, "float4[]") {
		t.Fatalf("qt.Vector misclassified as float4[]: %s", sqlVec)
	}

	sqlHalf, _, err := q.SQL(d, q.Select(q.Val(qt.HalfVector{1, 2})))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sqlHalf, "float4[]") {
		t.Fatalf("qt.HalfVector misclassified as float4[]: %s", sqlHalf)
	}

	sqlArr, _, err := q.SQL(d, q.Select(q.Val([]float32{1, 2})))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sqlArr, "$1::float4[]") {
		t.Fatalf("plain []float32 should keep ::float4[] cast: %s", sqlArr)
	}
}

// A custom operator must not let an operand bind tighter than it: OPERATOR()
// keeps the precedence of the named operator, so a compound operand has to be
// parenthesised by the renderer.
func TestOperatorOperandsAreParenthesized(t *testing.T) {
	d := q.Dialect{Version: q.PG19}
	cases := []struct {
		name string
		e    q.Expr[string]
		want string
	}{
		{
			"compound right operand",
			q.BinaryOp[string]("pg_catalog", "||", q.Arg(Users.Email), Users.Email.Concat("x")),
			`("users"."email" OPERATOR("pg_catalog".||) ("users"."email" || $1))`,
		},
		{
			"compound left operand",
			q.BinaryOp[string]("pg_catalog", "||", Users.Email.Concat("x"), q.Arg(Users.Email)),
			`(("users"."email" || $1) OPERATOR("pg_catalog".||) "users"."email")`,
		},
		{
			"prefix operand",
			q.PrefixOp[string]("pg_catalog", "!!", Users.Email.Concat("x")),
			`(OPERATOR("pg_catalog".!!) ("users"."email" || $1))`,
		},
	}
	for _, c := range cases {
		sql, _, err := q.SQL(d, q.Select(c.e).From(Users))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !strings.Contains(sql, c.want) {
			t.Errorf("%s:\n got %s\nwant …%s…", c.name, sql, c.want)
		}
	}
}

// ArgT wraps its operand in a placeholderTyped, which renders a compound
// inner bare. wrapIfCompound must look through that wrapper (and a version
// gate, when present) or the operand of OPERATOR(...) binds wrongly:
// "(a - 10 OPERATOR(...))" groups as a - (10 OPERATOR...) on the server.
func TestOperatorArgTCompoundOperandIsParenthesized(t *testing.T) {
	d := q.Dialect{Version: q.PG19}
	cases := []struct {
		name string
		e    q.Expr[int64]
		want string
	}{
		{
			"ArgT compound left operand",
			q.BinaryOp[int64]("pg_catalog", "-", q.ArgT(Users.Balance.Sub(10), q.PgInt8), q.ArgT(Users.Balance, q.PgInt8)),
			`("users"."balance" - $1) OPERATOR("pg_catalog".-)`,
		},
		{
			"ArgT compound right operand",
			q.BinaryOp[int64]("pg_catalog", "-", q.ArgT(Users.Balance, q.PgInt8), q.ArgT(Users.Balance.Sub(10), q.PgInt8)),
			`OPERATOR("pg_catalog".-) ("users"."balance" - $1)`,
		},
		{
			"ArgP compound left operand",
			q.BinaryOp[int64]("pg_catalog", "-", q.ArgP(Users.Balance.Sub(10)), q.Arg(Users.Balance)),
			`("users"."balance" - $1) OPERATOR("pg_catalog".-)`,
		},
	}
	for _, c := range cases {
		sql, _, err := q.SQL(d, q.Select(c.e).From(Users))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !strings.Contains(sql, c.want) {
			t.Errorf("%s:\n got %s\nwant …%s…", c.name, sql, c.want)
		}
	}
	// A bare placeholder is unchanged: ArgT still casts it, with no parens.
	st, err := q.Render(d, q.Select(q.BinaryOp[int64]("pg_catalog", "-", q.ArgT(q.NewParam[int64](), q.PgInt8), q.ArgT(Users.Balance, q.PgInt8))).From(Users))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st.SQL, `CAST($1 AS int8) OPERATOR("pg_catalog".-)`) {
		t.Errorf("bare ArgT placeholder changed: %s", st.SQL)
	}
}

// The parentheses are semantic, not cosmetic: PostgreSQL groups
// $1 - $2 - $3 on the left, so 5 - (10 - 1) is only -4 when the operand is
// wrapped.
func TestOperatorOperandsGroupOnServer(t *testing.T) {
	env, _ := pgEnv(t)
	right := q.NumExpr[int32]{Expr: q.Val(int32(10))}.Sub(1)
	e := q.BinaryOp[int32]("pg_catalog", "-", q.Val(int32(5)), right)
	sql, _, err := q.SQL(q.Dialect{Version: q.PG19}, q.Select(e))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sql, `OPERATOR("pg_catalog".-) ($2::int4 - $3)`) {
		t.Fatalf("operand not parenthesised: %s", sql)
	}
	cmd := exec.Command("psql", "-X", "-q", "-t", "-A", "-v", "ON_ERROR_STOP=1",
		"-c", "PREPARE s AS "+sql, "-c", "EXECUTE s(5, 10, 1)")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, sql, out)
	}
	if got := strings.TrimSpace(string(out)); got != "-4" {
		t.Fatalf("5 - (10 - 1) = %s, want -4 (left grouping gives -6); %s", got, sql)
	}
}
