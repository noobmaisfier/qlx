package qlxvet_test

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/buildssa"
	"golang.org/x/tools/go/analysis/passes/ctrlflow"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/packages"

	"github.com/noobmaisfier/qlx/analyzer/qlxvet"
)

type loadedQlxEnv struct {
	qlxPkg     *types.Package
	fixturePkg *types.Package
	stdImp     types.Importer
}

var (
	fuzzEnvOnce sync.Once
	fuzzEnv     loadedQlxEnv
)

func getFuzzEnv() loadedQlxEnv {
	fuzzEnvOnce.Do(func() {
		fuzzEnv.stdImp = importer.Default()
		root, err := filepath.Abs("../..")
		if err != nil {
			return
		}
		cfg := &packages.Config{
			Dir:  root,
			Mode: packages.NeedName | packages.NeedTypes | packages.NeedDeps | packages.NeedImports,
			Env:  append(os.Environ(), "GOWORK=off"),
		}
		pkgs, err := packages.Load(cfg, ".", "./fixture")
		if err != nil {
			return
		}
		for _, p := range pkgs {
			if len(p.Errors) > 0 {
				continue
			}
			switch p.PkgPath {
			case "github.com/noobmaisfier/qlx":
				fuzzEnv.qlxPkg = p.Types
			case "github.com/noobmaisfier/qlx/fixture":
				fuzzEnv.fixturePkg = p.Types
			}
		}
	})
	return fuzzEnv
}

type fuzzImporter struct {
	env loadedQlxEnv
}

func (f fuzzImporter) Import(path string) (*types.Package, error) {
	switch path {
	case "github.com/noobmaisfier/qlx":
		if f.env.qlxPkg != nil {
			return f.env.qlxPkg, nil
		}
	case "github.com/noobmaisfier/qlx/fixture":
		if f.env.fixturePkg != nil {
			return f.env.fixturePkg, nil
		}
	}
	return f.env.stdImp.Import(path)
}

func FuzzAnalyzer(f *testing.F) {
	f.Add(uint8(0), int64(5), "users", "V002 test ignore")
	f.Add(uint8(1), int64(-1), "bad name", "reason")
	f.Add(uint8(2), int64(0), "BOGUS", "")
	f.Add(uint8(3), int64(101), "c1", "V001,V032 ok")
	f.Add(uint8(4), int64(10), "id", "allow")
	f.Add(uint8(5), int64(3), "u", "ok")
	f.Add(uint8(6), int64(-2), "U", "V037")
	f.Add(uint8(7), int64(0), "c", "")
	f.Add(uint8(8), int64(1), "a@b.c", "")
	f.Add(uint8(9), int64(2), "m", "")
	f.Add(uint8(10), int64(3), "u", "")
	f.Add(uint8(11), int64(4), "s", "")

	env := getFuzzEnv()
	imp := fuzzImporter{env: env}

	f.Fuzz(func(t *testing.T, variant uint8, n int64, ident string, ig string) {
		hasQlx := env.qlxPkg != nil && env.fixturePkg != nil
		var imports, body string
		mode := variant % 12
		if !hasQlx && mode >= 4 {
			mode = mode % 4
		}
		switch mode {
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
			imports = "\tq \"github.com/noobmaisfier/qlx\"\n\t. \"github.com/noobmaisfier/qlx/fixture\"\n"
			body = fmt.Sprintf(`
//qlx:ignore %s
sel := q.Select(Users.ID, Users.Email).From(Users).Limit(%d)
if %d > 0 {
	sel = sel.OrderBy(Users.ID.Asc())
}
_, _ = q.Render(q.Dialect{Version: q.PG19}, sel)
`, sanitizeLine(ig), n, n)
		case 5:
			imports = "\tq \"github.com/noobmaisfier/qlx\"\n\t. \"github.com/noobmaisfier/qlx/fixture\"\n"
			body = fmt.Sprintf(`
u := q.Update(Users).Set(Users.Balance.To(%d))
if %d > 0 {
	u = u.Where(Users.ID.Eq(%d))
}
_, _ = q.Render(q.Dialect{Version: q.PG19}, u)
`, n, n, n)
		case 6:
			imports = "\tq \"github.com/noobmaisfier/qlx\"\n\t. \"github.com/noobmaisfier/qlx/fixture\"\n"
			body = fmt.Sprintf(`
c := q.NewCTE(%q, q.Select(Users.ID).From(Users))
_, _ = q.Render(q.Dialect{Version: q.PG19}, q.Select(Users.ID).With(c).From(c))
`, ident)
		case 7:
			imports = "\tq \"github.com/noobmaisfier/qlx\"\n\t. \"github.com/noobmaisfier/qlx/fixture\"\n"
			body = fmt.Sprintf(`
_, _ = q.Render(q.Dialect{Version: q.PG19}, q.LockTable(q.LockMode(%q), false, Users))
_, _ = q.Render(q.Dialect{Version: q.PG19}, q.Select(Users.ID).From(Users.As(%q)).Join(Orders.As("o")).On(Orders.UserID.EqX(Users.ID)))
`, ident, ident)
		case 8:
			imports = "\tq \"github.com/noobmaisfier/qlx\"\n\t. \"github.com/noobmaisfier/qlx/fixture\"\n"
			body = fmt.Sprintf(`
ins := q.InsertInto(Users).Row(Users.Email.To(%q), Users.Balance.To(%d))
if %d > 0 {
	ins = ins.OnConflict(Users.Email).DoNothing()
}
_, _ = q.Resolve(q.Dialect{Version: q.PG19}, ins)
`, ident, n, n)
		case 9:
			imports = "\tq \"github.com/noobmaisfier/qlx\"\n\t. \"github.com/noobmaisfier/qlx/fixture\"\n"
			body = fmt.Sprintf(`
mg := q.Merge(Users).Using(Orders).On(Orders.UserID.EqX(Users.ID))
if %d > 0 {
	mg = mg.WhenMatched().ThenUpdate(Users.Balance.To(%d))
}
_, _ = q.Render(q.Dialect{Version: q.PG19}, mg)
`, n, n)
		case 10:
			imports = "\tq \"github.com/noobmaisfier/qlx\"\n\t. \"github.com/noobmaisfier/qlx/fixture\"\n"
			body = fmt.Sprintf(`
l := q.Select(Users.ID).From(Users)
r := q.Select(Orders.ID).From(Orders)
if %d > 0 {
	l = l.ForUpdate()
}
_, _ = q.Render(q.Dialect{Version: q.PG19}, q.Union(l, r))
`, n)
		default:
			imports = "\tq \"github.com/noobmaisfier/qlx\"\n\t. \"github.com/noobmaisfier/qlx/fixture\"\n"
			body = fmt.Sprintf(`
p := q.NewParam[int64]()
stmt := q.Select(Users.ID).From(Users).Where(Users.ID.EqX(p))
_, _ = q.Render(q.Dialect{Version: q.PG19}, q.CopyQueryOut(stmt))
_, _ = q.Render(q.Dialect{Version: q.PG19}, q.Prepare(%q, stmt, q.Declare(p, q.PgInt8)))
`, ident)
		}

		src := "package fuzzpkg\nimport (\n" + imports + ")\nfunc F() {\n" + body + "\n}\n"
		if imports == "" {
			src = "package fuzzpkg\nfunc F() {\n" + body + "\n}\n"
		}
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
