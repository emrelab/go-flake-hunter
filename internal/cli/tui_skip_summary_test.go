//go:build darwin || linux

package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The TUI's scan summary is the only place a TUI user learns what a scan
// concluded, and it counted broken tests but not skipped ones: a test that did
// not run under the scan's flags read as a clean pass — the false clean this
// tool exists to prevent. These tests drive the real task path (tuiRunTask with
// the real CLI dispatcher), so the JSON contract, the exit code and the summary
// are exercised together.

func runTUIScan(t *testing.T, dir string, mutate func(*tuiConfig)) tuiResult {
	t.Helper()
	cfg := tuiConfig{targets: []string{dir}, budget: 200, jobs: 1, timeout: 2 * time.Minute}
	if mutate != nil {
		mutate(&cfg)
	}
	task := &tuiTask{kind: "scan", started: time.Now(), seen: map[string]bool{}}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	return tuiRunTask(ctx, tuiRequest{kind: "scan"}, cfg, []string{dir}, task, Execute)
}

// scanWithCannedCLI feeds tuiRunTask the exact document an older CLI wrote,
// without running a scan. execute is a parameter of the task path for this.
func scanWithCannedCLI(t *testing.T, report string, code int) tuiResult {
	t.Helper()
	task := &tuiTask{kind: "scan", started: time.Now(), seen: map[string]bool{}}
	execute := func(_ context.Context, _ []string, out IO) int {
		if report != "" {
			_, _ = io.WriteString(out.Stdout, report)
		}
		return code
	}
	cfg := tuiConfig{budget: 200, jobs: 1, timeout: time.Minute}
	return tuiRunTask(t.Context(), tuiRequest{kind: "scan"}, cfg, nil, task, execute)
}

func newFixture(t *testing.T, module, body string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":       "module " + module + "\n\ngo 1.21\n",
		"case_test.go": body,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// summaryNumbers reads the numbers back out of the sentence the user sees, so
// the assertion fails on the text and not only on the counters behind it.
func summaryNumbers(t *testing.T, notice string) (confirmed, suspected, partial, broken, skipped, runs, code int) {
	t.Helper()
	_, err := fmt.Sscanf(notice,
		"Scan: %d confirmed, %d suspected, %d partial findings; %d broken, %d skipped tests; %d runs (exit %d).",
		&confirmed, &suspected, &partial, &broken, &skipped, &runs, &code)
	if err != nil {
		t.Fatalf("summary not understood: %v (%q)", err, notice)
	}
	return
}

func TestTUISummaryReportsIncompleteAndFailedRuns(t *testing.T) {
	report := `{"flakes":[],"packages":[{"package":"a","test":"TestA","status":"incomplete"},{"package":"b","test":"TestB","status":"incomplete"},{"package":"c","status":"package-failed"},{"package":"d","status":"skipped"}],"runs":4}`
	res := scanWithCannedCLI(t, report, 7)
	if res.code != 7 || !strings.Contains(res.notice, "2 incomplete runs, 1 package failure") || !strings.Contains(res.notice, "1 skipped tests") {
		t.Fatalf("incomplete/failed scan summary: exit %d, %q", res.code, res.notice)
	}
}

func TestTUISummaryCountsSkippedTests(t *testing.T) {
	cases := []struct {
		name              string
		body              string
		confirmed, broken int
		skipped           int
		want              string
	}{
		{
			name: "no skip",
			body: `package p

import "testing"

func TestA(t *testing.T) {}
func TestB(t *testing.T) {}
`,
			want: "0 confirmed, 0 suspected, 0 partial findings; 0 broken, 0 skipped tests",
		},
		{
			name: "one skip",
			body: `package p

import "testing"

func TestA(t *testing.T) {}
func TestNeedsDB(t *testing.T) { t.Skip("no database") }
`,
			skipped: 1,
			want:    "0 confirmed, 0 suspected, 0 partial findings; 0 broken, 1 skipped tests",
		},
		{
			name: "several skips",
			body: `package p

import "testing"

func TestNeedsDB(t *testing.T)   { t.Skip("no database") }
func TestNeedsNet(t *testing.T)  { t.Skip("no network") }
func TestNeedsRoot(t *testing.T) { t.Skip("not root") }
`,
			skipped: 3,
			want:    "0 confirmed, 0 suspected, 0 partial findings; 0 broken, 3 skipped tests",
		},
		{
			// A skipped test is not a finding, so it cannot inflate the count.
			name: "confirmed flake beside a skip",
			body: `package p

import "testing"

var cache map[string]int

func TestVictim(t *testing.T) {
	if len(cache) != 0 {
		t.Fatalf("polluted: %d entries", len(cache))
	}
}

func TestPolluter(t *testing.T) {
	if cache == nil {
		cache = map[string]int{}
	}
	cache["k"] = 1
}

func TestNeedsDB(t *testing.T) { t.Skip("no database") }
`,
			confirmed: 1,
			skipped:   1,
			want:      "1 confirmed, 0 suspected, 0 partial findings; 0 broken, 1 skipped tests",
		},
		{
			// Broken is a verdict about the test (it fails alone); skip is a
			// verdict about the run. Neither is a flake and neither may take
			// the other's place in the summary.
			name: "broken beside a skip",
			body: `package p

import "testing"

func TestAlwaysFails(t *testing.T) { t.Fatal("deterministic failure") }
func TestNeedsDB(t *testing.T)     { t.Skip("no database") }
`,
			broken:  1,
			skipped: 1,
			want:    "0 confirmed, 0 suspected, 0 partial findings; 1 broken, 1 skipped tests",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := newFixture(t, "example.com/tuisummary", tc.body)
			res := runTUIScan(t, dir, nil)
			if res.confirmed != tc.confirmed || res.broken != tc.broken || res.skipped != tc.skipped {
				t.Fatalf("counts: confirmed=%d broken=%d skipped=%d, want %d/%d/%d (%q)",
					res.confirmed, res.broken, res.skipped, tc.confirmed, tc.broken, tc.skipped, res.notice)
			}
			if !strings.Contains(res.notice, tc.want) {
				t.Fatalf("summary must name the unit of every number: %q", res.notice)
			}
			c, _, _, b, s, _, _ := summaryNumbers(t, res.notice)
			if c != res.confirmed || b != res.broken || s != res.skipped {
				t.Fatalf("the sentence disagrees with the counters: %q", res.notice)
			}
		})
	}
}

// A fully skipped package is the case the audit found: the summary said
// "0 broken" and nothing else, which reads as a clean scan.
func TestTUISummaryReportsAFullySkippedPackage(t *testing.T) {
	dir := newFixture(t, "example.com/tuiskipped", `package p

import "testing"

func TestNeedsDB(t *testing.T)  { t.Skip("no database") }
func TestNeedsNet(t *testing.T) { t.Skip("no network") }
`)
	res := runTUIScan(t, dir, nil)
	if res.code != 0 {
		t.Fatalf("a skipped test is a verdict about the test, not an error: exit %d", res.code)
	}
	if res.skipped != 2 || res.confirmed != 0 {
		t.Fatalf("fully skipped package: confirmed=%d skipped=%d (%q)", res.confirmed, res.skipped, res.notice)
	}
	if !strings.Contains(res.notice, "0 broken, 2 skipped tests") {
		t.Fatalf("the summary hides the skipped package: %q", res.notice)
	}
}

// Budget exhaustion is not a skip and not a flake: the partial capsule is its
// own unit and the run exits 4.
func TestTUISummarySeparatesPartialFromSkipped(t *testing.T) {
	var body strings.Builder
	body.WriteString("package p\n\nimport \"testing\"\n\n")
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&body, "func TestT%d(t *testing.T) {}\n", i)
	}
	dir := newFixture(t, "example.com/tuibudget", body.String())
	res := runTUIScan(t, dir, func(c *tuiConfig) { c.budget = 1 })
	if res.code != 4 {
		t.Fatalf("budget exhaustion must exit 4, got %d (%q)", res.code, res.notice)
	}
	if res.skipped != 0 {
		t.Fatalf("a starved scan is partial, not skipped: %q", res.notice)
	}
	if !strings.Contains(res.notice, "partial findings") || !strings.Contains(res.notice, "0 skipped tests") {
		t.Fatalf("the summary must keep partial and skipped apart: %q", res.notice)
	}
}

// P1-1: a SKIP under one hypothesis must not become a skipped test when another
// hypothesis finds the witness. This fixture skips everywhere except
// -parallel=1, where the order probe finds the pollution.
func TestTUISummaryKeepsAWitnessFoundAfterAConditionalSkip(t *testing.T) {
	src, err := filepath.Abs(filepath.Join("..", "..", "testdata", "fixtures", "conditional-skip"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(src, "go.mod")); err != nil {
		t.Fatalf("conditional-skip fixture is missing: %v", err)
	}
	res := runTUIScan(t, src, nil)
	// The fixture has two witnesses (an order victim and an env victim), so the
	// point is not the exact count: it is that the SKIP the repeat probe saw
	// under other conditions did not become a skipped test.
	if res.confirmed < 1 {
		t.Fatalf("the order witness must be reported: confirmed=%d skipped=%d (%q)",
			res.confirmed, res.skipped, res.notice)
	}
	if res.skipped != 0 {
		t.Fatalf("a witness found after a conditional SKIP is not a skipped test: %q", res.notice)
	}
}

// An older CLI wrote a report with no skipped entry at all; the summary must
// read that as zero rather than losing the whole scan.
func TestTUISummaryReadsAReportWithoutSkippedEntries(t *testing.T) {
	for _, report := range []string{
		`{"schema":"go-flake-hunter/v2","flakes":[],"runs":3,"packages":[]}`,
		`{"schema":"go-flake-hunter/v2","flakes":[],"runs":3,"packages":[{"package":"a","test":"TestX","status":"passed"}]}`,
	} {
		res := scanWithCannedCLI(t, report, 0)
		if res.code != 0 {
			t.Fatalf("an old report must stay readable, exit %d (%q)", res.code, res.notice)
		}
		if res.skipped != 0 || res.broken != 0 {
			t.Fatalf("an absent skipped entry means zero: %q", res.notice)
		}
		if !strings.Contains(res.notice, "0 skipped tests") {
			t.Fatalf("the summary must still state the skipped count: %q", res.notice)
		}
	}
}

// An unreadable report must not be published as a clean scan.
func TestTUISummaryRefusesABrokenReport(t *testing.T) {
	res := scanWithCannedCLI(t, `{"schema":"go-flake-hunter/v2","flakes":[`, 0)
	if res.code == 0 {
		t.Fatalf("a truncated report must not read as success: %q", res.notice)
	}
	if strings.Contains(res.notice, "0 skipped tests") {
		t.Fatalf("a broken report must not produce a counts summary: %q", res.notice)
	}
}
