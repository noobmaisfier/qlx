package qlxvet

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
)

// TestEnumAndOptionTablesMatchQLX verifies that the closed enum sets and
// option tables duplicated inside qlxvet stay synchronized with the root qlx
// package sources.
func TestEnumAndOptionTablesMatchQLX(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	parse := func(name string) *ast.File {
		t.Helper()
		f, err := parser.ParseFile(fset, filepath.Join(root, name), nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		return f
	}

	// Collect string constants by declared type name across qlx files.
	constsByType := map[string]map[string]string{} // type -> constName -> literalValue
	collectConsts := func(f *ast.File) {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			var lastType string
			for _, sp := range gd.Specs {
				vs, ok := sp.(*ast.ValueSpec)
				if !ok {
					continue
				}
				tn := ""
				if id, ok := vs.Type.(*ast.Ident); ok {
					tn = id.Name
					lastType = tn
				} else if vs.Type == nil {
					tn = lastType
				}
				if tn == "" {
					continue
				}
				for i, name := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					bl, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || bl.Kind != token.STRING {
						continue
					}
					v, err := strconv.Unquote(bl.Value)
					if err != nil {
						continue
					}
					if constsByType[tn] == nil {
						constsByType[tn] = map[string]string{}
					}
					constsByType[tn][name.Name] = v
				}
			}
		}
	}

	enumsFile := parse("enums.go")
	cmdsFile := parse("cmds.go")
	cmdsMoreFile := parse("cmds_more.go")
	cmdsCopyFile := parse("cmds_copy.go")
	planFile := parse("planadvice.go")
	for _, f := range []*ast.File{enumsFile, cmdsFile, cmdsMoreFile, cmdsCopyFile, planFile} {
		collectConsts(f)
	}
	// Also scan core files where enum constants are declared.
	for _, extra := range []string{"expr.go", "jsonctor.go", "xml.go", "txn.go", "grant.go"} {
		if f, err := parser.ParseFile(fset, filepath.Join(root, extra), nil, 0); err == nil {
			collectConsts(f)
		}
	}

	// Verify enum valid() switch cases in enums.go and planadvice.go match validEnums.
	checkSwitch := func(fn *ast.FuncDecl, enumType string) {
		want := map[string]bool{}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			cc, ok := n.(*ast.CaseClause)
			if !ok {
				return true
			}
			for _, expr := range cc.List {
				switch x := expr.(type) {
				case *ast.BasicLit:
					if x.Kind == token.STRING {
						if s, err := strconv.Unquote(x.Value); err == nil {
							want[s] = true
						}
					}
				case *ast.Ident:
					if v, ok := constsByType[enumType][x.Name]; ok {
						want[v] = true
					}
				}
			}
			return true
		})
		if len(want) == 0 {
			return
		}
		got := validEnums[enumType]
		if !reflect.DeepEqual(got, want) {
			t.Errorf("validEnums[%q] mismatch:\n got: %v\nwant: %v", enumType, got, want)
		}
	}

	for _, f := range []*ast.File{enumsFile, planFile} {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			if fd.Name.Name == "valid" && fd.Recv != nil && len(fd.Recv.List) == 1 {
				if id, ok := fd.Recv.List[0].Type.(*ast.Ident); ok {
					checkSwitch(fd, id.Name)
				}
			}
			if fd.Name.Name == "validJoinMethod" {
				checkSwitch(fd, "JoinMethod")
			}
		}
	}

	// Verify ReindexKind constants match validEnums["ReindexKind"].
	if rk := constsByType["ReindexKind"]; len(rk) > 0 {
		want := map[string]bool{}
		for _, v := range rk {
			want[v] = true
		}
		if !reflect.DeepEqual(validEnums["ReindexKind"], want) {
			t.Errorf("validEnums[\"ReindexKind\"] mismatch:\n got: %v\nwant: %v", validEnums["ReindexKind"], want)
		}
	}

	// Verify ExplainOption literals (min / needsAnalyze) match explainSince / explainNeedsAnalyze.
	wantSince := map[string]int{}
	wantNeedsAnalyze := map[string]bool{}
	for _, f := range []*ast.File{cmdsFile, planFile} {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, sp := range gd.Specs {
				vs, ok := sp.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					cl, ok := vs.Values[i].(*ast.CompositeLit)
					if !ok {
						continue
					}
					id, ok := cl.Type.(*ast.Ident)
					if !ok || id.Name != "ExplainOption" {
						continue
					}
					for _, elt := range cl.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						key := keyName(kv.Key)
						switch key {
						case "min":
							if bl, ok := kv.Value.(*ast.BasicLit); ok && bl.Kind == token.INT {
								if n, err := strconv.Atoi(bl.Value); err == nil {
									wantSince[name.Name] = n
								}
							}
						case "needsAnalyze":
							if b, ok := kv.Value.(*ast.Ident); ok && b.Name == "true" {
								wantNeedsAnalyze[name.Name] = true
							}
						}
					}
				}
			}
		}
	}
	if !reflect.DeepEqual(explainSince, wantSince) {
		t.Errorf("explainSince mismatch:\n got: %v\nwant: %v", explainSince, wantSince)
	}
	if !reflect.DeepEqual(explainNeedsAnalyze, wantNeedsAnalyze) {
		t.Errorf("explainNeedsAnalyze mismatch:\n got: %v\nwant: %v", explainNeedsAnalyze, wantNeedsAnalyze)
	}
}

func TestClosestEnumValue(t *testing.T) {
	cases := []struct {
		got  string
		enum string
		want string
	}{
		{"EXCLUSIV", "LockMode", "EXCLUSIVE"},
		{"csvv", "CopyFormat", "csv"},
		{"SELEC", "Privilege", "SELECT"},
		{"COMPLETELY_UNRELATED_VALUE", "CopyFormat", ""},
	}
	for _, tc := range cases {
		if got := closestEnumValue(tc.got, validEnums[tc.enum]); got != tc.want {
			t.Errorf("closestEnumValue(%q, %s) = %q, want %q", tc.got, tc.enum, got, tc.want)
		}
	}
}
