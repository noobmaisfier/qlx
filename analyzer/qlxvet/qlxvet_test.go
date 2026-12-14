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
	analysistest.Run(t, analysistest.TestData(), qlxvet.Analyzer, "./src/app", "./src/app2", "./src/shape", "./src/optfield", "./src/pagecheck", "./src/mapping", "./src/gaps", "./src/repo", "./src/gm/use", "./src/bugscan", "./src/phase1", "./src/phase3", "./src/phase4")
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

// TestDistinctOnWindowTargets verifies window functions in DISTINCT ON are
// accepted on targets back to PostgreSQL 16.
func TestDistinctOnWindowTargets(t *testing.T) {
	if err := qlxvet.Analyzer.Flags.Set("targets", "16"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := qlxvet.Analyzer.Flags.Set("targets", "18,19"); err != nil {
			t.Fatal(err)
		}
	}()
	analysistest.Run(t, analysistest.TestData(), qlxvet.Analyzer, "./src/distinctwin")
}

func TestSuggestedFixes(t *testing.T) {
	cfg := qlxvet.DefaultConfig()
	cfg.UnusedIgnore = true
	analysistest.RunWithSuggestedFixes(t, analysistest.TestData(), qlxvet.NewAnalyzer(cfg), "./src/fixes")
}

func TestConfigChecksAndScopedIgnores(t *testing.T) {
	t.Run("ParseChecks excludes V002", func(t *testing.T) {
		checks, err := qlxvet.ParseChecks("all,-V002")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := qlxvet.ParseChecks("bogus"); err == nil {
			t.Fatal("expected ParseChecks error on invalid token")
		}
		cfg := qlxvet.DefaultConfig()
		cfg.Checks = checks
		a := qlxvet.NewAnalyzer(cfg)
		if a.URL == "" {
			t.Fatal("expected Analyzer.URL to be populated")
		}
		// Run NewAnalyzer on distinctwin with targets=16 independently of global flags.
		cfg16 := qlxvet.Config{Targets: []int{16}, Checks: checks}
		analysistest.Run(t, analysistest.TestData(), qlxvet.NewAnalyzer(cfg16), "./src/distinctwin")
	})

	t.Run("scoped ignore and V034", func(t *testing.T) {
		cfg := qlxvet.DefaultConfig()
		cfg.UnusedIgnore = true
		analysistest.Run(t, analysistest.TestData(), qlxvet.NewAnalyzer(cfg), "./src/scoped")
	})
}
