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

// An opening dollar quote with no closing tag protects everything to EOF,
// like an unterminated string, quoted name or block comment: no clause
// keyword inside it may be split onto its own line.
func TestPrettyUnterminatedDollarQuote(t *testing.T) {
	for _, in := range []string{
		"SELECT $q$ WHERE x FROM t",
		"SELECT $$ WHERE x FROM t",
		"SELECT $é$ WHERE x FROM t",
		"SELECT 1, $tag$abc WHERE DELETE",
	} {
		if got := q.Pretty(in); got != in {
			t.Errorf("Pretty(%q) = %q, want unchanged", in, got)
		}
	}
}

// A '$' that continues an identifier opens no dollar quote: in PostgreSQL
// '$' and bytes >= 0x80 are ident_cont, so a$q$, a$$q$ and é$q$ are single
// identifiers and the clause keywords after them are code, to be split.
func TestPrettyDollarQuoteNeedsBoundary(t *testing.T) {
	for _, id := range []string{"a$q$", "a1$q$", "_$q$", "a$$q$", "é$q$"} {
		in := "SELECT " + id + " WHERE x FROM t"
		want := "SELECT " + id + "\nWHERE x\nFROM t"
		if got := q.Pretty(in); got != want {
			t.Errorf("Pretty(%q) = %q, want %q", in, got, want)
		}
	}
	// The same tag after a boundary still opens a (closed) literal.
	in := "SELECT $q$ WHERE x $q$ FROM t"
	want := "SELECT $q$ WHERE x $q$\nFROM t"
	if got := q.Pretty(in); got != want {
		t.Errorf("Pretty(%q) = %q, want %q", in, got, want)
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
// \' does not end the literal. This input only has one complete reading (off):
// under on the first literal stops at the quote after the backslash and the
// last quote opens an unterminated one. Pretty trusts the complete reading and
// never inserts a line break inside the string.
func TestPrettyConservativePlainString(t *testing.T) {
	in := "SELECT 'it\\'s WHERE x' FROM t"
	want := "SELECT 'it\\'s WHERE x'\nFROM t"
	if got := q.Pretty(in); got != want {
		t.Errorf("Pretty split a backslash-escaped literal:\n in: %q\nout: %q\nwant: %q", in, got, want)
	}
}

// Pretty follows both readings of standard_conforming_strings: with the
// setting on (the default) a backslash in a plain string is literal, with it
// off it escapes. When the readings disagree and only one is complete, that
// one decides what is protected; a literal is never split either way.
func TestPrettyStringReadings(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{
			// Under on: 'a\' closes, 'b WHERE c' is a second literal, so the
			// WHERE stays inside it. Under off: the first literal swallows
			// the quote and the last one is unterminated. Only on is complete.
			name: "on: second literal kept whole",
			in:   "SELECT 'a\\', 'b WHERE c' FROM t",
			want: "SELECT 'a\\', 'b WHERE c'\nFROM t",
		},
		{
			name: "off: escaped quote kept",
			in:   "SELECT 'it\\'s WHERE x' FROM t",
			want: "SELECT 'it\\'s WHERE x'\nFROM t",
		},
		{
			// Both readings close at the final quote; the backslashes stay.
			name: "windows path",
			in:   "SELECT 'C:\\path\\to\\file' FROM t",
			want: "SELECT 'C:\\path\\to\\file'\nFROM t",
		},
		{
			name: "regex",
			in:   "SELECT x FROM t WHERE y ~ 'a\\.b'",
			want: "SELECT x\nFROM t\nWHERE y ~ 'a\\.b'",
		},
		{
			// E'...' escapes the quote under both settings.
			name: "E string",
			in:   "SELECT E'a\\'b WHERE x' FROM t",
			want: "SELECT E'a\\'b WHERE x'\nFROM t",
		},
		{
			// A dollar quote protects the backslash-quote inside it.
			name: "dollar quote",
			in:   "SELECT $q$a\\'b WHERE x$q$ FROM t",
			want: "SELECT $q$a\\'b WHERE x$q$\nFROM t",
		},
		{
			name: "U& string",
			in:   "SELECT U&'d\\0061t' FROM t",
			want: "SELECT U&'d\\0061t'\nFROM t",
		},
		{
			name: "comments keep keywords",
			in:   "SELECT 1 /* WHERE FROM */ -- WHERE\nFROM t",
			want: "SELECT 1 /* WHERE FROM */ -- WHERE\nFROM t",
		},
		{
			name: "quoted identifier with doubled quote",
			in:   "SELECT \"a\"\" WHERE b\" FROM t",
			want: "SELECT \"a\"\" WHERE b\"\nFROM t",
		},
		{
			// Both readings are incomplete: protect what either protects and
			// do not panic.
			name: "unterminated literal",
			in:   "SELECT 'abc WHERE",
			want: "SELECT 'abc WHERE",
		},
		{
			name: "natural join kept together",
			in:   `SELECT "users"."id" FROM "users" NATURAL LEFT JOIN "orders" LEFT JOIN "items" USING ("id")`,
			want: "SELECT \"users\".\"id\"\nFROM \"users\"\nNATURAL LEFT JOIN \"orders\"\nLEFT JOIN \"items\"\nUSING (\"id\")",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := q.Pretty(c.in); got != c.want {
				t.Errorf("Pretty(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}
