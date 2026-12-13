package grammar

import "testing"

func TestParsePrecAcrossNewline(t *testing.T) {
	src := "%token X\n%%\nstmt: SELECT;\nfoo: bar %prec\n  UMINUS | baz;\n%%\n"
	g, err := Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	got := g.Rules["foo"][0].Key()
	if got != "foo: bar" {
		t.Fatalf("got %q, want %q", got, "foo: bar")
	}
}
