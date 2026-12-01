package clihunt_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/clitest"
	"github.com/emrelab/go-flake-hunter/internal/domain"
)

// shortPkg writes a module whose tests honor testing.Short().
func shortPkg(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module audit.local/short\n\ngo 1.26\n")
	for name, body := range files {
		write(name, body)
	}
	return dir
}

type runDoc struct {
	Flakes   []map[string]any `json:"flakes"`
	Runs     int              `json:"runs"`
	MaxRuns  int              `json:"maxRuns"`
	Packages []struct {
		Package string `json:"package"`
		Test    string `json:"test"`
		Status  string `json:"status"`
	} `json:"packages"`
}

func decodeRun(t *testing.T, out string) runDoc {
	t.Helper()
	var doc runDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not the run document: %v\n%s", err, out)
	}
	return doc
}

// A package whose only test skips under --short has nothing to scan, so a
// clean budget still ends as "skipped". The verdict is no longer inferred from
// the first observation: the registry lets the conditions that use different
// flags speak too (P1-1), so this one-test package costs two runs (repeat plus
// the serial order baseline). A budget that cannot pay for the second
// observation is an incomplete scan, never a clean one.
func TestHuntSkippedTestReportsSkipWithoutClaimingClean(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	dir := shortPkg(t, map[string]string{"a_test.go": `package audit

import "testing"

func TestSkipped(t *testing.T) {
	if testing.Short() {
		t.Skip("long test")
	}
}
`})
	capsules := filepath.Join(t.TempDir(), "capsules")
	code, out, errOut := clitest.Run("hunt", dir, "--short", "--format=json", "--budget=2", "-capsule-dir", capsules)
	if code != domain.ExitOK {
		t.Fatalf("code = %d, want 0 (nothing to scan is a clean scan): %s", code, errOut)
	}
	doc := decodeRun(t, out)
	if len(doc.Flakes) != 0 {
		t.Fatalf("a skipped test produced a capsule: %+v", doc.Flakes)
	}
	if doc.Runs > doc.MaxRuns {
		t.Errorf("runs = %d exceeds maxRuns = %d", doc.Runs, doc.MaxRuns)
	}
	if !strings.Contains(errOut, "skipped (did not run under these flags)") {
		t.Errorf("the report must say the test did not run: %q", errOut)
	}
	entries, err := os.ReadDir(capsules)
	if err == nil && len(entries) != 0 {
		t.Errorf("a skipped test wrote %d capsule(s)", len(entries))
	}

	// The one-run budget cannot even pay for the second condition: the result
	// must be an incomplete scan (exit 4), not the clean "skipped" verdict.
	code, _, errOut = clitest.Run("hunt", dir, "--short", "--format=json", "--budget=1",
		"-capsule-dir", filepath.Join(t.TempDir(), "capsules2"))
	if code != domain.ExitBudget {
		t.Fatalf("code = %d, want %d: an unmeasured condition is not clean\n%s", code, domain.ExitBudget, errOut)
	}
}

// In a mixed package the skipping test must be reported on its own and must not
// hide the cost of the tests that do run.
func TestHuntReportsTheSkippedTestSeparately(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	dir := shortPkg(t, map[string]string{"a_test.go": `package audit

import "testing"

func TestOK(t *testing.T) {}

func TestSkipped(t *testing.T) {
	if testing.Short() {
		t.Skip("long test")
	}
}
`})
	code, out, errOut := clitest.Run("hunt", dir, "--short", "--format=json", "--budget=30",
		"-capsule-dir", filepath.Join(t.TempDir(), "capsules"))
	if code != domain.ExitOK {
		t.Fatalf("code = %d, want 0: %s", code, errOut)
	}
	doc := decodeRun(t, out)
	var skipped bool
	for _, p := range doc.Packages {
		if p.Test == "TestSkipped" {
			skipped = true
			if p.Status != "skipped" {
				t.Errorf("TestSkipped status = %q, want skipped", p.Status)
			}
		}
	}
	if !skipped {
		t.Errorf("the run document does not report TestSkipped: %+v", doc.Packages)
	}
	if doc.Runs <= 1 {
		t.Errorf("runs = %d: the passing test's real cost must stay visible", doc.Runs)
	}
	if !strings.Contains(errOut, "TestSkipped: skipped (did not run under these flags)") {
		t.Errorf("stderr does not explain the skip: %q", errOut)
	}
}
