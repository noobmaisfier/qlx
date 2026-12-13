package qlx

import (
	"strings"
	"testing"
)

// wrapIfCompound must classify through the transparent wrappers (ArgT's
// placeholderTyped, version gates) instead of the wrapper itself, or a
// compound operand renders bare next to an operator. No public constructor
// wraps a cmpNode in a version gate today, so exercise the wrappers
// directly: placeholderTyped, versioned and versionedRange, nested.
func TestWrapIfCompoundUnwrapsWrappers(t *testing.T) {
	col := colRef{TableRef{Name: "t"}, "a"}
	cmp := cmpNode{l: col, op: "-", r: argNode{10}, arith: true}
	wrapped := []struct {
		name string
		n    node
	}{
		{"placeholderTyped", placeholderTyped{cmp, rawType("int8")}},
		{"versioned", versioned{PG16, "x", cmp}},
		{"versionedRange", versionedRange{0, 0, "x", cmp}},
		{"nested", placeholderTyped{versioned{PG16, "x", placeholderTyped{cmp, rawType("int8")}}, rawType("int8")}},
	}
	for _, c := range wrapped {
		b := newBuilder(Dialect{Version: PG19})
		b.pushScope("t")
		wrapIfCompound(b, c.n)
		if b.err != nil {
			t.Errorf("%s: %v", c.name, b.err)
			continue
		}
		if want := `("t"."a" - $1)`; b.sb.String() != want {
			t.Errorf("%s: got %q, want %q", c.name, b.sb.String(), want)
		}
	}

	// Below PG19 a notNullNode is transparent, wrapper or not: still wrapped.
	b := newBuilder(Dialect{Version: PG18})
	b.pushScope("t")
	wrapIfCompound(b, placeholderTyped{notNullNode{cmp}, rawType("int8")})
	if b.err != nil {
		t.Fatal(b.err)
	}
	if want := `("t"."a" - $1)`; b.sb.String() != want {
		t.Errorf("notNull under PG19: got %q, want %q", b.sb.String(), want)
	}

	// Stripping the notNullNode below PG19 must keep the wrappers around
	// it: a PG19 version gate inside them still refuses at PG18.
	b = newBuilder(Dialect{Version: PG18})
	b.pushScope("t")
	wrapIfCompound(b, versioned{PG19, "x19", notNullNode{cmp}})
	if b.err == nil {
		t.Error("versioned notNull at PG18: want a version error, got none")
	}

	// A bare placeholder keeps its cast and gains no parentheses.
	b = newBuilder(Dialect{Version: PG19})
	wrapIfCompound(b, placeholderTyped{argNode{5}, rawType("int8")})
	if got := b.sb.String(); !strings.HasPrefix(got, "CAST($1 AS int8)") {
		t.Errorf("bare placeholder: got %q", got)
	}
}

// The transparency classification must hold at every site that renders a
// wrapped node bare: a wrapped opposite-operator logic part keeps its
// parentheses, a wrapped nested unary never becomes a "--" comment, and
// an ArgT pin inside NOT NULL/version wrappers keeps its cast (and its
// version gate).
func TestWrapperTransparencyClassification(t *testing.T) {
	col := colRef{TableRef{Name: "t"}, "a"}
	eq := cmpNode{l: col, op: "=", r: argNode{1}}
	or := logicNode{op: "OR", parts: []node{eq, eq}}
	cases := []struct {
		name string
		n    node
	}{
		{"notNull", notNullNode{or}},
		{"placeholder", placeholderTyped{or, rawType("int8")}},
		{"versioned", versioned{PG16, "x", or}},
		{"pinned notNull", placeholderTyped{notNullNode{or}, rawType("int8")}},
	}
	for _, c := range cases {
		b := newBuilder(Dialect{Version: PG18})
		b.pushScope("t")
		renderLogicPart(b, "AND", c.n)
		if b.err != nil {
			t.Fatalf("%s: %v", c.name, b.err)
		}
		if want := `("t"."a" = $1 OR "t"."a" = $2)`; b.sb.String() != want {
			t.Errorf("%s: got %q, want %q", c.name, b.sb.String(), want)
		}
	}

	// Nested unary through wrappers: never a SQL comment.
	b := newBuilder(Dialect{Version: PG18})
	b.pushScope("t")
	unaryNode{"-", placeholderTyped{notNullNode{unaryNode{"-", col}}, rawType("int8")}}.render(b)
	if b.err != nil {
		t.Fatal(b.err)
	}
	if want := `-(-"t"."a")`; b.sb.String() != want {
		t.Errorf("nested unary: got %q, want %q", b.sb.String(), want)
	}

	// ArgT pin through NOT NULL: cast survives below PG19, and at PG19 it
	// sits inside error_on_null.
	for _, tc := range []struct {
		version int
		want    string
	}{
		{PG18, "CAST($1 AS int4)"},
		{PG19, "error_on_null(CAST($1 AS int4))"},
	} {
		b := newBuilder(Dialect{Version: tc.version})
		placeholderTyped{notNullNode{argNode{5}}, rawType("int4")}.render(b)
		if b.err != nil {
			t.Fatal(b.err)
		}
		if b.sb.String() != tc.want {
			t.Errorf("PG%d pin: got %q, want %q", tc.version, b.sb.String(), tc.want)
		}
	}

	// A version gate inside the pin still refuses below its version.
	b = newBuilder(Dialect{Version: PG18})
	placeholderTyped{versioned{PG19, "x19", argNode{5}}, rawType("int4")}.render(b)
	if b.err == nil {
		t.Error("versioned placeholder at PG18: want a version error, got none")
	}
}
