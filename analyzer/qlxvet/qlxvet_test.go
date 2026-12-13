package qlxvet_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/noobmaisfier/qlx/analyzer/qlxvet"
)

func TestAnalyzer(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), qlxvet.Analyzer, "./src/app", "./src/app2", "./src/shape", "./src/optfield", "./src/pagecheck", "./src/mapping", "./src/gaps", "./src/repo", "./src/gm/use")
}

// TestDistinctOnWindowTargets runs the DISTINCT ON window gate below
// PostgreSQL 18, where the server rejects window functions there.
func TestDistinctOnWindowTargets(t *testing.T) {
	if err := qlxvet.Analyzer.Flags.Set("targets", "17"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := qlxvet.Analyzer.Flags.Set("targets", "18,19"); err != nil {
			t.Fatal(err)
		}
	}()
	analysistest.Run(t, analysistest.TestData(), qlxvet.Analyzer, "./src/distinctwin")
}
