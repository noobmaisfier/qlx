package textsearch

import (
	"strings"
	"testing"
)

func TestHighlightSmallMaxWords(t *testing.T) {
	got := Highlight{MaxWords: 5}.options()
	if !strings.Contains(got, "MaxWords=5") || !strings.Contains(got, "MinWords=4") {
		t.Errorf("options = %q: a small MaxWords must lower MinWords below it", got)
	}
	if got := (Highlight{MaxWords: 50}).options(); strings.Contains(got, "MinWords") {
		t.Errorf("options = %q: a large MaxWords needs no MinWords", got)
	}
}

func TestHighlightMaxWordsOneIsEmittedVerbatim(t *testing.T) {
	// MaxWords=1 has no valid MinWords below it (PostgreSQL requires a
	// positive MinWords < MaxWords), so the server rejects the options.
	// It is emitted as asked and documented on Highlight, rather than
	// silently widened to the 35-word default.
	if got := (Highlight{MaxWords: 1}).options(); !strings.Contains(got, "MaxWords=1") || strings.Contains(got, "MinWords") {
		t.Errorf("options = %q: MaxWords=1 must be emitted verbatim, with no auto MinWords", got)
	}
	got := Highlight{MaxWords: 1, MinWords: 3}.options()
	if !strings.Contains(got, "MaxWords=1") || !strings.Contains(got, "MinWords=3") {
		t.Errorf("options = %q: an explicit pair is emitted as-is (and refused by the server)", got)
	}
	got = Highlight{MaxWords: 1, HighlightAllTheDocument: true}.options()
	if !strings.Contains(got, "MaxWords=1") || !strings.Contains(got, "HighlightAll=true") {
		t.Errorf("options = %q: HighlightAll does not hide MaxWords=1 either", got)
	}
	if got := (Highlight{MaxWords: 2}).options(); !strings.Contains(got, "MaxWords=2") || !strings.Contains(got, "MinWords=1") {
		t.Errorf("options = %q: MaxWords=2 keeps its valid pair", got)
	}
}

// A negative MaxWords is emitted verbatim, like MaxWords=1: dropping it
// would silently widen the excerpt to the 35-word default, while the
// server refuses the negative value the caller asked for.
func TestHighlightNegativeMaxWordsEmittedVerbatim(t *testing.T) {
	if got := (Highlight{MaxWords: -1}).options(); !strings.Contains(got, "MaxWords=-1") || strings.Contains(got, "MinWords") {
		t.Errorf("options = %q: MaxWords=-1 must be emitted verbatim, with no auto MinWords", got)
	}
	got := Highlight{MaxWords: -5, MinWords: 2}.options()
	if !strings.Contains(got, "MaxWords=-5") || !strings.Contains(got, "MinWords=2") {
		t.Errorf("options = %q: a negative MaxWords with an explicit pair is emitted as-is (and refused by the server)", got)
	}
}
