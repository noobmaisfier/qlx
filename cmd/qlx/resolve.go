package main

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// makeResolver builds the codegen.Config.ResolvePackage implementation
// used by every command that generates or replays names: it asks the Go
// toolchain where an import path quoted in an override or json_types
// lives and which types it declares, instead of guessing the
// package/type split from the string.
//
// Resolution is best-effort by contract: any failure (no go binary, a
// failing or timed-out `go list`, an unparseable directory) reports
// ok=false, and codegen falls back to its heuristic for that leaf. The
// resolver is cached per import path for the life of one generation, so
// repeated references cost one `go list` each.
func makeResolver(base string) func(importPath string) (pkgName string, typeNames map[string]bool, ok bool) {
	r := &pkgResolver{base: base, cache: map[string]pkgResolveResult{}}
	return r.resolve
}

type pkgResolveResult struct {
	name  string
	types map[string]bool
	ok    bool
}

type pkgResolver struct {
	base  string
	mu    sync.Mutex
	cache map[string]pkgResolveResult
}

func (r *pkgResolver) resolve(importPath string) (string, map[string]bool, bool) {
	r.mu.Lock()
	if res, hit := r.cache[importPath]; hit {
		r.mu.Unlock()
		return res.name, res.types, res.ok
	}
	r.mu.Unlock()

	res := r.lookup(importPath)

	r.mu.Lock()
	r.cache[importPath] = res
	r.mu.Unlock()
	return res.name, res.types, res.ok
}

// lookup resolves one import path with `go list`, then collects the
// top-level type names declared in its *.go files (excluding _test.go).
func (r *pkgResolver) lookup(importPath string) pkgResolveResult {
	if importPath == "" {
		return pkgResolveResult{}
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		return pkgResolveResult{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, goBin, "list", "-e", "-json", "--", importPath)
	cmd.Env = os.Environ()
	if r.base != "" {
		cmd.Dir = r.base
	}
	out, err := cmd.Output()
	if err != nil {
		return pkgResolveResult{}
	}
	var info struct {
		Name  string `json:"Name"`
		Dir   string `json:"Dir"`
		Error *struct {
			Err string `json:"Err"`
		} `json:"Error"`
	}
	if err := json.Unmarshal(out, &info); err != nil || info.Error != nil || info.Dir == "" || info.Name == "" {
		return pkgResolveResult{}
	}
	ents, err := os.ReadDir(info.Dir)
	if err != nil {
		return pkgResolveResult{}
	}
	types := map[string]bool{}
	fset := token.NewFileSet()
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, filepath.Join(info.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		for _, decl := range af.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				if ts, ok := spec.(*ast.TypeSpec); ok {
					types[ts.Name.Name] = true
				}
			}
		}
	}
	return pkgResolveResult{name: info.Name, types: types, ok: true}
}
