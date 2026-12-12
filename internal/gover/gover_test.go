package gover

import "testing"

func TestDirectiveFor(t *testing.T) {
	for in, want := range map[string]string{
		"go1.27.5":            "1.27",
		"go1.27rc1":           "1.27",
		"go1.28-devel_linux":  "1.28",
		"devel go1.29-abc123": "1.29",
		"go1.26.0":            "1.26",
		"":                    Min,
		"devel":               Min,
	} {
		if got := directiveFor(in); got != want {
			t.Errorf("directiveFor(%q) = %q, want %q", in, got, want)
		}
	}
	if d := Directive(); d == "" || d == "devel" {
		t.Errorf("Directive() = %q", d)
	}
}
