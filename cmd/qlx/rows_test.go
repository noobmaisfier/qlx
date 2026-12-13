package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func writeSrc(t *testing.T, src string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRowsGeneratesScanTargets(t *testing.T) {
	dir := writeSrc(t, `package p

//qlx:row
type Summary struct {
	ID, N int64
	Email string
	Skip  int `+"`qlx:\"-\"`"+`
}

type Plain struct{ X int }
`)
	var out bytes.Buffer
	if err := cmdRows([]string{"-dir", dir}, &out); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "qlx_rows.go"))
	if !strings.Contains(string(got), "return []any{&r.ID, &r.N, &r.Email}") {
		t.Fatalf("unexpected output:\n%s", got)
	}
	if strings.Contains(string(got), "Plain") {
		t.Fatal("unmarked struct was generated")
	}
	// Idempotent: a second run (which now also parses nothing new) is identical.
	if err := cmdRows([]string{"-dir", dir}, &out); err != nil {
		t.Fatal(err)
	}
	again, _ := os.ReadFile(filepath.Join(dir, "qlx_rows.go"))
	if !bytes.Equal(got, again) {
		t.Fatal("not idempotent")
	}
}

func TestRowsSkipsInterpretedStringTag(t *testing.T) {
	// Both the raw-string tag (`qlx:"-"`) and the interpreted-string tag
	// ("qlx:\"-\"") must exclude the field from ScanTargets.
	interp := strconv.Quote(`qlx:"-"`) // the interpreted-string tag "qlx:\"-\""
	dir := writeSrc(t, "package p\n\n//qlx:row\ntype Summary struct {\n\tID    int64\n\tSkip  int `qlx:\"-\"`\n\tSkip2 int "+interp+"\n}\n")
	var out bytes.Buffer
	if err := cmdRows([]string{"-dir", dir}, &out); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "qlx_rows.go"))
	if !strings.Contains(string(got), "return []any{&r.ID}") || strings.Contains(string(got), "Skip") {
		t.Fatalf("unexpected output:\n%s", got)
	}
}

func TestRowsRejectsAmbiguousShapes(t *testing.T) {
	for name, src := range map[string]string{
		"embedded":  "package p\n\ntype B struct{ X int }\n\n//qlx:row\ntype A struct {\n\tB\n\tY int\n}\n",
		"generic":   "package p\n\n//qlx:row\ntype A[T any] struct{ V T }\n",
		"notstruct": "package p\n\n//qlx:row\ntype A int\n",
	} {
		dir := writeSrc(t, src)
		if err := cmdRows([]string{"-dir", dir}, &bytes.Buffer{}); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestRowsRemovesStaleFile(t *testing.T) {
	dir := writeSrc(t, "package p\n\ntype A struct{ X int }\n")
	stale := filepath.Join(dir, "qlx_rows.go")
	os.WriteFile(stale, []byte("package p\n"), 0o644)
	if err := cmdRows([]string{"-dir", dir}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Fatal("stale file kept")
	}
}

func TestRowsRecursiveRootIsNotSkipped(t *testing.T) {
	// The root the user named explicitly is walked even when it is called
	// testdata, vendor or starts with a dot; only subdirectories are skipped.
	for _, name := range []string{"testdata", "vendor", ".hidden"} {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package p\n\n//qlx:row\ntype Summary struct{ ID int64 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := cmdRows([]string{"-dir", dir + "/..."}, &out); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := os.ReadFile(filepath.Join(dir, "qlx_rows.go"))
		if err != nil || !strings.Contains(string(got), "&r.ID") {
			t.Errorf("%s: unexpected qlx_rows.go (%v):\n%s", name, err, got)
		}
	}
}

func TestRowsRecursiveSkipsSubdirectories(t *testing.T) {
	root := t.TempDir()
	writePkg := func(dir string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package p\n\n//qlx:row\ntype Summary struct{ ID int64 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writePkg(root)
	for _, name := range []string{"vendor", "testdata", ".hidden"} {
		writePkg(filepath.Join(root, name))
	}
	var out bytes.Buffer
	if err := cmdRows([]string{"-dir", root + "/..."}, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "qlx_rows.go")); err != nil {
		t.Errorf("root package not generated: %v", err)
	}
	for _, name := range []string{"vendor", "testdata", ".hidden"} {
		if _, err := os.Stat(filepath.Join(root, name, "qlx_rows.go")); err == nil {
			t.Errorf("%s subdirectory was walked", name)
		}
	}
}

func TestRowsSkipsBuildIgnoreFiles(t *testing.T) {
	dir := writeSrc(t, "package p\n\n//qlx:row\ntype Summary struct {\n\tID int64\n}\n")
	if err := os.WriteFile(filepath.Join(dir, "script.go"), []byte("//go:build ignore\n\npackage ignore\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := cmdRows([]string{"-dir", dir}, &out); err != nil {
		t.Fatalf("cmdRows failed with build-ignore file present: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "qlx_rows.go"))
	if err != nil || !strings.Contains(string(got), "return []any{&r.ID}") {
		t.Fatalf("unexpected qlx_rows.go (%v):\n%s", err, got)
	}
}

func TestRowsBuildTagsBlankFieldAndTargetGlob(t *testing.T) {
	// Non-matching GOOS build tags must be ignored and blank '_' fields skipped (#30, #33).
	dir := writeSrc(t, "package p\n\n//qlx:row\ntype Row struct {\n\t_ [0]byte\n\tID int64\n}\n")
	if err := os.WriteFile(filepath.Join(dir, "other_os.go"), []byte("//go:build plan9\n\npackage p\n\n//qlx:row\ntype Plan9Only struct{ X MissingType }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := cmdRows([]string{"-dir", dir}, &out); err != nil {
		t.Fatalf("cmdRows failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "qlx_rows.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "return []any{&r.ID}") || strings.Contains(string(got), "&r._") || strings.Contains(string(got), "Plan9Only") {
		t.Fatalf("unexpected qlx_rows.go:\n%s", got)
	}

	// '...' inside a directory name must not enable recursive traversal (#37).
	root := t.TempDir()
	parent := filepath.Join(root, "a...b")
	sub := filepath.Join(parent, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	rowSrc := []byte("package p\n\n//qlx:row\ntype Item struct{ ID int64 }\n")
	if err := os.WriteFile(filepath.Join(parent, "a.go"), rowSrc, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "b.go"), rowSrc, 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := cmdRows([]string{"-dir", parent}, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(sub, "qlx_rows.go")); err == nil {
		t.Fatal("non-recursive target with '...' in path walked subdirectory")
	}
}
