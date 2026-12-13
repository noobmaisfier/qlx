package regress

import "testing"

func TestSplitBlockCommentPreservesTokenSeparation(t *testing.T) {
	stmts := Split("f.sql", "SELECT/**/1;\nSELECT a/**/b FROM t;\n")
	if len(stmts) != 2 {
		t.Fatalf("got %d statements, want 2: %+v", len(stmts), stmts)
	}
	if stmts[0].SQL != "SELECT 1" {
		t.Errorf("stmt[0] = %q, want %q", stmts[0].SQL, "SELECT 1")
	}
	if stmts[1].SQL != "SELECT a b FROM t" {
		t.Errorf("stmt[1] = %q, want %q", stmts[1].SQL, "SELECT a b FROM t")
	}
}
