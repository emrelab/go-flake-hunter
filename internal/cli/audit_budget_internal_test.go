package cli

import (
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/domain"
	"github.com/emrelab/go-flake-hunter/internal/facts"
)

func TestBuildCapsuleSyncsWitnessRunsWithInterruptedVerification(t *testing.T) {
	obs := domain.Observe(2, 2)
	w := &domain.Witness{
		Kind:         domain.KindOrder,
		Victim:       domain.TestID{Package: "example.com/p", Name: "TestV"},
		Polluters:    []domain.TestID{{Package: "example.com/p", Name: "TestP"}},
		Runs:         3,
		Verification: &obs,
	}
	c := buildCapsule(w, ".", repoState{Module: "example.com/p", Commit: "abc1234"}, facts.PkgFacts{}, ".", "")
	if c.Status != domain.StatusSuspected {
		t.Fatalf("status = %q, want suspected", c.Status)
	}
	if c.Witness.Runs != 2 || c.Witness.Verification.Runs != 2 || c.Observation.Runs != 2 {
		t.Fatalf("runs mismatch: witness.runs=%d verification.runs=%d observation.runs=%d (want all 2)",
			c.Witness.Runs, c.Witness.Verification.Runs, c.Observation.Runs)
	}
}

// B12: the wall-clock budget is checked between runs, so one in-flight run may
// overshoot it. Both surfaces a user reads — the flag help and the README —
// must say the same thing; a promise of a hard ceiling would make CI timeouts
// the user's surprise instead of their choice.
func TestAuditB12_TimeoutIsDocumentedAsSoftCeiling(t *testing.T) {
	fs := flag.NewFlagSet("hunt", flag.ContinueOnError)
	var o huntOptions
	o.addFlags(fs)
	if usage := fs.Lookup("timeout").Usage; !strings.Contains(usage, "between runs") {
		t.Errorf("--timeout help promises something the budget does not do: %s", usage)
	}
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"checked **between**", "may overshoot"} {
		if !strings.Contains(string(readme), want) {
			t.Errorf("README does not state the soft ceiling (%q)", want)
		}
	}
}
