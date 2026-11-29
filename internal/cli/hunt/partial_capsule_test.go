package clihunt_test

// P2-1, real CLI: a budget stop with no measured candidate keeps the documented
// partial shape (exit 4, one partial capsule naming the victim). Guarded here
// because the scanner change added a second stop path next to it.

import (
	"path/filepath"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/clitest"
	"github.com/emrelab/go-flake-hunter/internal/domain"
)

func TestHuntBudgetStopWritesPartialCapsule(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	dir := clitest.FixtureDir(t, "order-basic")
	code, out, errOut := clitest.Run("hunt", dir, "--format=json", "--budget=2",
		"--capsule-dir", filepath.Join(t.TempDir(), "caps"))
	if code != domain.ExitBudget {
		t.Fatalf("exit=%d, want %d\n%s\n%s", code, domain.ExitBudget, out, errOut)
	}
	doc := decodeRun(t, out)
	if len(doc.Flakes) != 1 {
		t.Fatalf("flakes = %+v, want exactly one partial capsule", doc.Flakes)
	}
	f := doc.Flakes[0]
	if f["status"] != "partial" {
		t.Fatalf("status = %v, want partial (a stop is not a finding)", f["status"])
	}
	if f["target"].(map[string]any)["victim"] == "" {
		t.Fatalf("the partial capsule must name its victim: %+v", f)
	}
}
