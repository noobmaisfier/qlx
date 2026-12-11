package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSQLFilesInDirLiteralDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "foo[1]", "regress")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"b.sql", "a.sql", "c.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("select 1"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A directory whose name ends in .sql is skipped, not read as a file.
	if err := os.Mkdir(filepath.Join(dir, "sub.sql"), 0o755); err != nil {
		t.Fatal(err)
	}
	paths, err := sqlFilesInDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(dir, "a.sql"), filepath.Join(dir, "b.sql")}
	if len(paths) != len(want) || paths[0] != want[0] || paths[1] != want[1] {
		t.Fatalf("got %v, want %v", paths, want)
	}
	// A missing directory is a real error, not an empty result.
	if _, err := sqlFilesInDir(filepath.Join(dir, "nope")); err == nil {
		t.Fatal("missing dir: want an error")
	}
}
