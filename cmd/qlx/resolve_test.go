package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The resolver asks `go list` where an import path lives and reads the
// type names it declares: a temp module example.com/app with a model
// package declaring Settings (and an alias) resolves through the real
// toolchain. Skipped when no go binary is available.
func TestResolvePackageGoList(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not found")
	}
	dir := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/app\n\ngo 1.23\n")
	write("model/model.go", "package model\n\ntype Settings struct{}\n\ntype Alias = Settings\n")
	write("model/model_test.go", "package model\n\ntype testOnly struct{}\n")

	resolve := makeResolver(dir)
	name, types, ok := resolve("example.com/app/model")
	if !ok || name != "model" {
		t.Fatalf("resolve(example.com/app/model) = (%q, %v, %v), want (model, ..., true)", name, types, ok)
	}
	if !types["Settings"] || !types["Alias"] {
		t.Errorf("resolved types = %v, want Settings and Alias", types)
	}
	if types["testOnly"] {
		t.Errorf("resolved types %v include a _test.go-only type", types)
	}
	// Cached: a second call returns the same answer.
	if name2, types2, ok2 := resolve("example.com/app/model"); !ok2 || name2 != name || !types2["Settings"] {
		t.Errorf("cached resolve = (%q, %v, %v), want the same result", name2, types2, ok2)
	}
	// An unknown import path is not ok, so codegen falls back to its
	// heuristic for that leaf.
	if _, _, ok := resolve("example.com/app/missing"); ok {
		t.Error("resolve(example.com/app/missing) ok = true, want false")
	}
}
