package qlxvet_test

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/buildssa"
	"golang.org/x/tools/go/analysis/passes/ctrlflow"
	"golang.org/x/tools/go/analysis/passes/inspect"

	"github.com/noobmaisfier/qlx/analyzer/qlxvet"
)

func FuzzAnalyzer(f *testing.F) {
	f.Add(uint8(0), int64(5), "users", "V002 test ignore")
	f.Add(uint8(1), int64(-1), "bad name", "reason")
	f.Add(uint8(2), int64(0), "BOGUS", "")
	f.Add(uint8(3), int64(101), "c1", "V001,V032 ok")
	f.Add(uint8(4), int64(10), "id", "allow")
	f.Add(uint8(5), int64(3), "u", "ok")

	imp := importer.Default()
	f.Fuzz(func(t *testing.T, variant uint8, n int64, ident string, ig string) {
		var body string
		switch variant % 6 {
		case 0:
			body = fmt.Sprintf(`
//qlx:ignore %s
x := %d
_ = x
`, sanitizeLine(ig), n)
		case 1:
			body = fmt.Sprintf(`
type Row struct {
	ID int64 %sdb:"id"%s
	Name string %sjson:",omitzero"%s
}
var _ = Row{ID: %d}
`, "`", "`", "`", "`", n)
		case 2:
			body = fmt.Sprintf(`
if %d > 0 {
	s := %q
	_ = s
}
`, n, ident)
		case 3:
			body = fmt.Sprintf(`
fn := func(v int64) int64 { return v + %d }
_ = fn(%d)
`, n, n-1)
		case 4:
			body = fmt.Sprintf(`
for i := int64(0); i < %d && i < 3; i++ {
	_ = i
}
`, n)
		default:
			body = fmt.Sprintf(`
m := map[string]int64{%q: %d}
_ = m
`, ident, n)
		}

		src := "package fuzzpkg\nfunc F() {\n" + body + "\n}\n"
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "fuzz.go", src, parser.ParseComments)
		if err != nil {
			return
		}
		info := &types.Info{
			Types:      map[ast.Expr]types.TypeAndValue{},
			Defs:       map[*ast.Ident]types.Object{},
			Uses:       map[*ast.Ident]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
			Scopes:     map[ast.Node]*types.Scope{},
			Instances:  map[*ast.Ident]types.Instance{},
		}
		conf := types.Config{Importer: imp}
		pkg, err := conf.Check("example.com/fuzzpkg", fset, []*ast.File{file}, info)
		if err != nil {
			return
		}

		inspPass := &analysis.Pass{
			Analyzer:  inspect.Analyzer,
			Fset:      fset,
			Files:     []*ast.File{file},
			Pkg:       pkg,
			TypesInfo: info,
		}
		inspRes, err := inspect.Analyzer.Run(inspPass)
		if err != nil {
			t.Fatal(err)
		}
		cfgPass := &analysis.Pass{
			Analyzer:  ctrlflow.Analyzer,
			Fset:      fset,
			Files:     []*ast.File{file},
			Pkg:       pkg,
			TypesInfo: info,
			ResultOf:  map[*analysis.Analyzer]any{inspect.Analyzer: inspRes},
		}
		cfgRes, err := ctrlflow.Analyzer.Run(cfgPass)
		if err != nil {
			t.Fatal(err)
		}
		ssaPass := &analysis.Pass{
			Analyzer:  buildssa.Analyzer,
			Fset:      fset,
			Files:     []*ast.File{file},
			Pkg:       pkg,
			TypesInfo: info,
			ResultOf:  map[*analysis.Analyzer]any{ctrlflow.Analyzer: cfgRes},
		}
		ssaRes, err := buildssa.Analyzer.Run(ssaPass)
		if err != nil {
			t.Fatal(err)
		}

		pass := &analysis.Pass{
			Analyzer:         qlxvet.Analyzer,
			Fset:             fset,
			Files:            []*ast.File{file},
			Pkg:              pkg,
			TypesInfo:        info,
			TypesSizes:       types.SizesFor("gc", "amd64"),
			ResultOf:         map[*analysis.Analyzer]any{inspect.Analyzer: inspRes, buildssa.Analyzer: ssaRes},
			Report:           func(analysis.Diagnostic) {},
			ImportObjectFact: func(types.Object, analysis.Fact) bool { return false },
			ExportObjectFact: func(types.Object, analysis.Fact) {},
		}
		_, _ = qlxvet.Analyzer.Run(pass)
	})
}

func sanitizeLine(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s) && i < 64; i++ {
		if s[i] == '\n' || s[i] == '\r' || s[i] == 0 {
			out = append(out, ' ')
			continue
		}
		out = append(out, s[i])
	}
	return string(out)
}
