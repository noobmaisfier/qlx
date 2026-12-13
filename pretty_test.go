package qlx_test

import (
	"strings"
	"testing"

	q "github.com/noobmaisfier/qlx"
)

// A clause keyword inside a comment is comment text: Pretty must copy the
// comment verbatim instead of breaking the line (which would end a -- comment
// and change the statement).
func TestPrettyKeepsComments(t *testing.T) {
	cases := []struct{ in, want string }{
		{"SELECT 1 -- DELETE FROM users WHERE id = 1\nFROM t", "SELECT 1 -- DELETE FROM users WHERE id = 1\nFROM t"},
		{"SELECT 1 /* WHERE SELECT DELETE */", "SELECT 1 /* WHERE SELECT DELETE */"},
		{"SELECT 1 /* outer /* nested WHERE */ still SELECT */", "SELECT 1 /* outer /* nested WHERE */ still SELECT */"},
		{"SELECT 1 /* WHERE */ FROM t", "SELECT 1 /* WHERE */\nFROM t"},
		{"SELECT 1 -- unterminated WHERE", "SELECT 1 -- unterminated WHERE"},
		{"SELECT 1 /* unterminated WHERE", "SELECT 1 /* unterminated WHERE"},
	}
	for _, c := range cases {
		if got := q.Pretty(c.in); got != c.want {
			t.Errorf("Pretty(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// PostgreSQL's dolq_start/dolq_cont accept bytes >= 0x80, so a non-ASCII
// dollar-quote tag opens a literal too.
func TestPrettyKeepsNonASCIIDollarQuote(t *testing.T) {
	in := "SELECT $é$ WHERE SELECT DELETE $é$ FROM t"
	got := q.Pretty(in)
	if !strings.Contains(got, "$é$ WHERE SELECT DELETE $é$") {
		t.Errorf("Pretty split a non-ASCII dollar quote:\n in: %q\nout: %q", in, got)
	}
}

// With standard_conforming_strings=off a backslash escapes the next byte, so
// \' does not end the literal. Pretty scans conservatively either way and
// never inserts a line break inside the string.
func TestPrettyConservativePlainString(t *testing.T) {
	in := "SELECT 'it\\'s WHERE x' FROM t"
	got := q.Pretty(in)
	if !strings.Contains(got, "'it\\'s WHERE x'") {
		t.Errorf("Pretty split a backslash-escaped literal:\n in: %q\nout: %q", in, got)
	}
}
