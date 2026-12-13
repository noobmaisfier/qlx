package qlx

import (
	"math/rand"
	"strings"
	"testing"
)

// Pretty may only rewrite whitespace outside protected spans: the non-space
// text is unchanged, and every span either reading protects appears verbatim
// in the output.
func TestPrettyProperty(t *testing.T) {
	tokens := []string{
		"SELECT", "FROM", "WHERE", "GROUP BY", "ORDER BY", "JOIN", "ON", "(", ")", ",", " ", "\n",
		"'a'", "'a\\'", "'b WHERE c'", "E'x\\'y'", `"id"`, `"a""b"`, "$q$", "$q$x'$q$",
		"-- WHERE\n", "/* FROM */", "/* /* nested */ */", "\\", "'", "$", "1", "U&'d\\0061t'",
	}
	rng := rand.New(rand.NewSource(1))
	for iter := 0; iter < 2000; iter++ {
		var b strings.Builder
		for k := rng.Intn(12); k > 0; k-- {
			b.WriteString(tokens[rng.Intn(len(tokens))])
		}
		in := b.String()
		out := Pretty(in)
		if stripSpace(in) != stripSpace(out) {
			t.Fatalf("Pretty changed non-space text:\n in: %q\nout: %q", in, out)
		}
		for _, s := range prettySpans(in) {
			if !strings.Contains(out, in[s.start:s.end]) {
				t.Fatalf("Pretty changed protected span %q:\n in: %q\nout: %q", in[s.start:s.end], in, out)
			}
		}
	}
}

func stripSpace(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\n', '\t', '\r':
			return -1
		}
		return r
	}, s)
}
