package regress

import (
	"errors"
	"strings"
	"testing"
)

const src = `-- header
\set x 1
CREATE TABLE t (a int);
INSERT INTO t VALUES (1), (2); SELECT 'a;b', "c;d" FROM t
  WHERE a > 1 /* ; */ ;
DO $$ BEGIN PERFORM 1; END $$;
SELECT $tag$ ; $tag$;
`

func TestSplit(t *testing.T) {
	ss := Split("f", src)
	if len(ss) != 5 {
		for _, s := range ss {
			t.Logf("%d: %q", s.Index, s.SQL)
		}
		t.Fatalf("got %d statements", len(ss))
	}
	if !strings.Contains(ss[2].SQL, "'a;b'") || !strings.Contains(ss[2].SQL, `"c;d"`) {
		t.Fatalf("quotes split: %q", ss[2].SQL)
	}
	if ss[1].Line != 4 {
		t.Fatalf("line = %d", ss[1].Line)
	}
}

// The data of COPY ... FROM stdin is not SQL: psql feeds it to the server
// verbatim up to a line holding only \., so semicolons in it must not split.
func TestSplitCopyFromStdin(t *testing.T) {
	ss := Split("f", "COPY users FROM stdin;\n1;2\n3\n\\.\nSELECT 1;\n")
	if len(ss) != 2 {
		for _, s := range ss {
			t.Logf("%d: %q", s.Index, s.SQL)
		}
		t.Fatalf("got %d statements, want 2", len(ss))
	}
	if ss[0].SQL != "COPY users FROM stdin" || ss[1].SQL != "SELECT 1" {
		t.Fatalf("statements: %q, %q", ss[0].SQL, ss[1].SQL)
	}
	if ss[1].Line != 5 {
		t.Fatalf("SELECT line = %d, want 5", ss[1].Line)
	}
	// A \. inside a longer data line is data, not the terminator.
	ss = Split("f", "COPY users FROM stdin;\na\\.b; c\n\\.\nSELECT 2;\n")
	if len(ss) != 2 || ss[1].SQL != "SELECT 2" {
		t.Fatalf("embedded \\. : got %d statements %v", len(ss), ss)
	}
	// COPY ... TO stdout has no inline data block.
	if ss := Split("f", "COPY users TO stdout;\nSELECT 3;\n"); len(ss) != 2 {
		t.Fatalf("COPY TO: got %d statements", len(ss))
	}
}

// In an E'...' string a backslash escapes the quote and the semicolon
// inside stays inside; in a plain string a backslash is ordinary.
func TestSplitEscapeStrings(t *testing.T) {
	ss := Split("f", "SELECT E'it\\'s; ok', 'a\\'; SELECT 2;\n")
	if len(ss) != 2 {
		for _, s := range ss {
			t.Logf("%d: %q", s.Index, s.SQL)
		}
		t.Fatalf("got %d statements, want 2", len(ss))
	}
	if !strings.Contains(ss[0].SQL, `E'it\'s; ok'`) || !strings.Contains(ss[0].SQL, `'a\'`) {
		t.Fatalf("first statement mangled: %q", ss[0].SQL)
	}
	if ss[1].SQL != "SELECT 2" {
		t.Fatalf("second statement = %q", ss[1].SQL)
	}
}

func TestBuildAndRegressions(t *testing.T) {
	tr := func(sql string) (string, []string, error) {
		if strings.Contains(sql, "'a;b'") {
			return "", nil, errors.New("unsupported\nmore")
		}
		return "stmt := q.Select()", nil, nil
	}
	l := Build("x", map[string]string{"f": src}, tr)
	c := l.Counts()
	if c[SkippedDDL] != 2 || c[Untranslated] != 1 || c[Translated] != 2 {
		t.Fatalf("counts %v", c)
	}
	old := Build("x", map[string]string{"f": src}, func(string) (string, []string, error) { return "stmt := 1", nil, nil })
	if r := Regressions(old, l); len(r) != 1 {
		t.Fatalf("regressions %v", r)
	}
	if !strings.Contains(EmitCases("p", "", l, nil), "RegressCases") {
		t.Fatal("no cases emitted")
	}
}
