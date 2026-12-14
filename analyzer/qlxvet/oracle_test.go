package qlxvet_test

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/packages"

	"github.com/noobmaisfier/qlx/analyzer/qlxvet"
)

func TestOracleVetMatchesRender(t *testing.T) {
	tool := buildTool(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	type oracleCase struct {
		name string
		code string // empty => valid statement, must pass both Render and qlxvet
		stmt string // Go expression building qlx.Statement
	}

	cases := []oracleCase{
		// Valid controls
		{name: "valid_select", stmt: `q.Select(Users.ID, Users.Email).From(Users).Where(Users.ID.Eq(1)).Limit(10)`},
		{name: "valid_update", stmt: `q.Update(Users).Set(Users.Balance.To(1)).Where(Users.ID.Eq(1))`},
		{name: "valid_delete", stmt: `q.DeleteFrom(Users).Where(Users.ID.Eq(1))`},
		{name: "valid_insert", stmt: `q.InsertInto(Users).Row(Users.Email.To("a@b.c"))`},
		{name: "valid_merge", stmt: `q.Merge(Users).Using(Orders).On(Orders.UserID.EqX(Users.ID)).WhenMatched().ThenUpdate(Users.Balance.To(1))`},
		{name: "valid_union", stmt: `q.Union(q.Select(Users.ID).From(Users), q.Select(Orders.ID).From(Orders))`},
		{name: "valid_explain", stmt: `q.Explain(q.Select(Users.ID).From(Users), q.Analyze, q.Wal)`},
		{name: "valid_txmode", stmt: `q.Begin(q.TxMode{Isolation: q.Serializable, ReadOnly: true, Deferrable: true})`},

		// Broken pairs: both Render rejects and qlxvet flags the expected code
		{name: "bad_update_no_where", code: "V002", stmt: `q.Update(Users).Set(Users.Balance.To(1))`},
		{name: "bad_delete_no_where", code: "V002", stmt: `q.DeleteFrom(Users)`},
		{name: "bad_scope", code: "V006", stmt: `q.Select(Orders.ID).From(Users)`},
		{name: "bad_agg_no_groupby", code: "V007", stmt: `q.Select(Users.ID, q.CountAll()).From(Users)`},
		{name: "bad_required_col", code: "V008", stmt: `q.InsertInto(Users).DefaultValues()`},
		{name: "bad_missing_set", code: "V012", stmt: `q.Update(Users).Where(Users.ID.Eq(1))`},
		{name: "bad_missing_row", code: "V012", stmt: `q.InsertInto(Users)`},
		{name: "bad_merge_no_when", code: "V012", stmt: `q.Merge(Users).Using(Orders).On(Orders.UserID.EqX(Users.ID))`},
		{name: "bad_rollup_empty", code: "V012", stmt: `q.Select(Users.ID).From(Users).GroupBy(q.Rollup())`},
		{name: "bad_dup_assign", code: "V013", stmt: `q.InsertInto(Users).Row(Users.Email.To("a"), Users.Email.To("b"))`},
		{name: "bad_limit_fetch", code: "V013", stmt: `q.Select(Users.ID).From(Users).Limit(1).FetchFirst(1)`},
		{name: "bad_union_width", code: "V013", stmt: `q.Union(q.Select(Users.ID, Users.Email).From(Users), q.Select(Orders.ID).From(Orders))`},
		{name: "bad_tx_deferrable", code: "V013", stmt: `q.Begin(q.TxMode{Deferrable: true})`},
		{name: "bad_truncate_alias", code: "V013", stmt: `q.Truncate(Users.As("u"))`},
		{name: "bad_groupby_uncovered", code: "V014", stmt: `q.Select(Orders.Status, Orders.Total, q.CountAll()).From(Orders).GroupBy(Orders.Status)`},
		{name: "bad_explain_wal", code: "V015", stmt: `q.Explain(q.Select(Users.ID).From(Users), q.Wal)`},
		{name: "bad_for_of", code: "V016", stmt: `q.Select(Users.ID).From(Users).ForUpdate().Of(Orders)`},
		{name: "bad_search_nonrec", code: "V017", stmt: `q.Select(Users.ID).From(Users).With(q.NewCTE("c", q.Select(Users.ID).From(Users)).SearchDepthFirst("ord", Users.ID))`},
		{name: "bad_win_where", code: "V019", stmt: `q.Select(Users.ID).From(Users).Where(q.RowNumber().Over(q.Window()).Eq(1))`},
		{name: "bad_missing_win", code: "V020", stmt: `q.Select(q.RowNumber().Over(q.NewWindow("missing", q.Window()).Spec())).From(Users)`},
		{name: "bad_tablefunc_no_as", code: "V021", stmt: `q.Select(Users.ID).From(q.Func("", "f"))`},
		{name: "bad_conflict_col", code: "V026", stmt: `q.InsertInto(Users).Row(Users.Email.To("a")).OnConflict(Orders.ID).DoNothing()`},
		{name: "bad_cte_cycle_noby", code: "V036", stmt: `q.Select(Users.ID).From(Users).With(q.Recursive("r", q.Select(Users.ID).From(Users), func(s q.CTE) q.Query { return q.Select(Users.ID).From(s) }).Cycle("m", "p"))`},
		{name: "bad_copy_dir", code: "V038", stmt: `q.CopyTableOut(Users).With(q.WithFreeze)`},
		{name: "bad_enum_limit", code: "V040", stmt: `q.Select(Users.ID).From(Users).Limit(-1)`},
		{name: "bad_lockmode", code: "V040", stmt: `q.LockTable(q.LockMode("BOGUS"), false, Users)`},
		{name: "bad_explain_zero", code: "V040", stmt: `q.Explain(q.Select(Users.ID).From(Users), q.ExplainOption{})`},
	}

	dir := t.TempDir()
	goMod := fmt.Sprintf("module oracle\n\ngo 1.27.5\n\nrequire github.com/noobmaisfier/qlx v0.0.0\n\nreplace github.com/noobmaisfier/qlx => %s\n", root)
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0644); err != nil {
		t.Fatal(err)
	}

	header := `package oracle_test

import (
	"testing"

	q "github.com/noobmaisfier/qlx"
	. "github.com/noobmaisfier/qlx/fixture"
)

func TestRenderOracle(t *testing.T) {
	d := q.Dialect{Version: q.PG19}
`
	var src strings.Builder
	src.WriteString(header)
	lineCode := map[int]string{}
	validLines := map[int]bool{}
	lineNum := strings.Count(header, "\n")
	for i, c := range cases {
		lineNum++
		if c.code == "" {
			validLines[lineNum] = true
			fmt.Fprintf(&src, "\tif _, err := q.Render(d, %s); err != nil { t.Errorf(\"valid case %s: %%v\", err) }\n", c.stmt, c.name)
		} else {
			lineCode[lineNum] = c.code
			fmt.Fprintf(&src, "\tif _, err := q.Render(d, %s); err == nil { t.Errorf(\"broken case %s (%s) rendered without error\") }\n", c.stmt, c.name, c.code)
		}
		_ = i
	}
	src.WriteString("}\n")

	if err := os.WriteFile(filepath.Join(dir, "oracle_render_test.go"), []byte(src.String()), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Run qlx.Render on all cases via go test.
	testCmd := exec.Command("go", "test", "-count=1", ".")
	testCmd.Dir = dir
	testCmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := testCmd.CombinedOutput(); err != nil {
		t.Fatalf("go test oracle failed: %v\n%s", err, out)
	}

	// 2. Run built qlxvet on the exact same file.
	r := vet(t, tool, dir, false, "./...")
	if r.failed {
		t.Fatalf("go vet failed:\n%s", r.raw)
	}
	gotByLine := map[int][]string{}
	for _, l := range strings.Split(r.raw, "\n") {
		if m := finding.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			ln, _ := strconv.Atoi(m[2])
			gotByLine[ln] = append(gotByLine[ln], m[4])
		}
	}
	for ln, wantCode := range lineCode {
		found := false
		for _, gc := range gotByLine[ln] {
			if gc == wantCode {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("line %d: expected qlxvet finding %s, got %v", ln, wantCode, gotByLine[ln])
		}
	}
	for ln := range validLines {
		if len(gotByLine[ln]) > 0 {
			t.Errorf("line %d (valid): unexpected qlxvet finding(s): %v", ln, gotByLine[ln])
		}
	}
}

func TestVersionGateOracle(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &packages.Config{
		Dir:  root,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Env:  append(os.Environ(), "GOWORK=off"),
	}
	pkgs, err := packages.Load(cfg, ".")
	if err != nil {
		t.Fatalf("packages.Load: %v", err)
	}
	if len(pkgs) != 1 || len(pkgs[0].Errors) > 0 {
		t.Fatalf("packages.Load errors: %v", pkgs)
	}
	pkg := pkgs[0]

	reReq := regexp.MustCompile(`Requires PostgreSQL (\d+)`)
	reRem := regexp.MustCompile(`Removed in PostgreSQL (\d+)`)

	expected := map[types.Object]qlxvet.VersionFact{}
	for _, f := range pkg.Syntax {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if !d.Name.IsExported() || d.Doc == nil {
					continue
				}
				if d.Recv != nil && len(d.Recv.List) > 0 {
					// Skip methods on unexported receiver types if doc only documents internal helper.
					switch rt := d.Recv.List[0].Type.(type) {
					case *ast.Ident:
						if !rt.IsExported() {
							continue
						}
					case *ast.StarExpr:
						if id, ok := rt.X.(*ast.Ident); ok && !id.IsExported() {
							continue
						}
					}
				}
				txt := d.Doc.Text()
				var vf qlxvet.VersionFact
				if m := reReq.FindStringSubmatch(txt); m != nil {
					vf.Since, _ = strconv.Atoi(m[1])
				}
				if m := reRem.FindStringSubmatch(txt); m != nil {
					vf.Until, _ = strconv.Atoi(m[1])
				}
				if vf.Since > 0 || vf.Until > 0 {
					if obj := pkg.TypesInfo.Defs[d.Name]; obj != nil {
						expected[obj] = vf
					}
				}
			case *ast.GenDecl:
				if d.Tok != token.VAR && d.Tok != token.CONST {
					continue
				}
				for _, sp := range d.Specs {
					vs, ok := sp.(*ast.ValueSpec)
					if !ok {
						continue
					}
					doc := vs.Doc
					if doc == nil && len(d.Specs) == 1 {
						doc = d.Doc
					}
					if doc == nil {
						continue
					}
					txt := doc.Text()
					var vf qlxvet.VersionFact
					if m := reReq.FindStringSubmatch(txt); m != nil {
						vf.Since, _ = strconv.Atoi(m[1])
					}
					if m := reRem.FindStringSubmatch(txt); m != nil {
						vf.Until, _ = strconv.Atoi(m[1])
					}
					if vf.Since == 0 && vf.Until == 0 {
						continue
					}
					for _, name := range vs.Names {
						if name.IsExported() {
							if obj := pkg.TypesInfo.Defs[name]; obj != nil {
								expected[obj] = vf
							}
						}
					}
				}
			}
		}
	}
	if len(expected) == 0 {
		t.Fatal("expected at least one version-gated symbol in root qlx")
	}

	gotFacts := map[types.Object]qlxvet.VersionFact{}
	inspPass := &analysis.Pass{
		Analyzer:  inspect.Analyzer,
		Fset:      pkg.Fset,
		Files:     pkg.Syntax,
		Pkg:       pkg.Types,
		TypesInfo: pkg.TypesInfo,
	}
	inspRes, err := inspect.Analyzer.Run(inspPass)
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	pass := &analysis.Pass{
		Analyzer:         qlxvet.Analyzer,
		Fset:             pkg.Fset,
		Files:            pkg.Syntax,
		Pkg:              pkg.Types,
		TypesInfo:        pkg.TypesInfo,
		TypesSizes:       pkg.TypesSizes,
		ResultOf:         map[*analysis.Analyzer]any{inspect.Analyzer: inspRes},
		Report:           func(analysis.Diagnostic) {},
		ImportObjectFact: func(types.Object, analysis.Fact) bool { return false },
		ExportObjectFact: func(obj types.Object, fact analysis.Fact) {
			if vf, ok := fact.(*qlxvet.VersionFact); ok {
				gotFacts[obj] = *vf
			}
		},
	}
	if _, err := qlxvet.Analyzer.Run(pass); err != nil {
		t.Fatalf("qlxvet.Analyzer.Run: %v", err)
	}

	for obj, want := range expected {
		got, ok := gotFacts[obj]
		if !ok {
			t.Errorf("version-gated symbol %s missing exported VersionFact (want %+v)", obj.Name(), want)
			continue
		}
		if got != want {
			t.Errorf("symbol %s: got VersionFact %+v, want %+v", obj.Name(), got, want)
		}
	}
}
