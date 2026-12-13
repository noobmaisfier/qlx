package qlxvet_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/noobmaisfier/qlx/analyzer/qlxvet"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), qlxvet.Analyzer, "./src/app", "./src/app2", "./src/shape", "./src/optfield", "./src/pagecheck", "./src/mapping", "./src/gaps", "./src/repo", "./src/gm/use", "./src/bugscan")
}

func TestAuditDeduplicatesTwoLineIgnore(t *testing.T) {
	if err := qlxvet.Analyzer.Flags.Set("audit", "true"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = qlxvet.Analyzer.Flags.Set("audit", "false")
	}()
	fset := token.NewFileSet()
	src := "package p\n//qlx:ignore intentional\nvar _ = 1\n"
	f, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{},
		Defs:  map[*ast.Ident]types.Object{},
		Uses:  map[*ast.Ident]types.Object{},
	}
	pkg := types.NewPackage("example.com/p", "p")
	var reports []string
	pass := &analysis.Pass{
		Fset:             fset,
		Files:            []*ast.File{f},
		Pkg:              pkg,
		TypesInfo:        info,
		TypesSizes:       types.SizesFor("gc", "amd64"),
		Report:           func(d analysis.Diagnostic) { reports = append(reports, d.Message) },
		ImportObjectFact: func(types.Object, analysis.Fact) bool { return false },
		ExportObjectFact: func(types.Object, analysis.Fact) {},
	}
	if _, err := qlxvet.Analyzer.Run(pass); err != nil {
		t.Fatal(err)
	}
	if len(reports) != 1 {
		t.Fatalf("got %d audit diagnostics, want 1: %v", len(reports), reports)
	}
}

// TestDistinctOnWindowTargets runs the DISTINCT ON window gate below
// PostgreSQL 18, where the server rejects window functions there.
func TestDistinctOnWindowTargets(t *testing.T) {
	if err := qlxvet.Analyzer.Flags.Set("targets", "17"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := qlxvet.Analyzer.Flags.Set("targets", "18,19"); err != nil {
			t.Fatal(err)
		}
	}()
	analysistest.Run(t, analysistest.TestData(), qlxvet.Analyzer, "./src/distinctwin")
}
