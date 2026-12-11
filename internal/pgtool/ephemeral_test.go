package pgtool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListSQLFilesLiteralDir(t *testing.T) {
	// A dir name with glob metacharacters must be taken literally.
	dir := filepath.Join(t.TempDir(), "foo[1]", "migrations")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"002_b.sql", "001_a.sql", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("select 1"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A directory whose name ends in .sql is not a file to apply.
	if err := os.Mkdir(filepath.Join(dir, "003_sub.sql"), 0o755); err != nil {
		t.Fatal(err)
	}
	files, err := listSQLFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(dir, "001_a.sql"), filepath.Join(dir, "002_b.sql")}
	if len(files) != len(want) {
		t.Fatalf("got %v, want %v", files, want)
	}
	for i := range want {
		if files[i] != want[i] {
			t.Errorf("files[%d] = %q, want %q", i, files[i], want[i])
		}
	}
}

func TestApplySQLDirNoSQLFiles(t *testing.T) {
	err := Conn{}.ApplySQLDir(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "no .sql files in ") {
		t.Fatalf("got %v, want 'no .sql files in ...'", err)
	}
}
