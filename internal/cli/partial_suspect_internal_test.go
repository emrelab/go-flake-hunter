package cli

// P2-1, scanner layer: a stopped scan that already measured a candidate writes
// that candidate as suspected (never confirmed) AND keeps the stop as the exit
// cause. Both halves are asserted here because either one alone is a lie: an
// empty partial capsule loses the evidence, a confirmed capsule claims a
// verdict the budget did not allow.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/domain"
	"github.com/emrelab/go-flake-hunter/internal/gotest"
	"github.com/emrelab/go-flake-hunter/internal/probe"
)

type stoppedWithCandidate struct {
	w *domain.Witness
}

func (p stoppedWithCandidate) Name() string      { return "order" }
func (p stoppedWithCandidate) Kind() domain.Kind { return domain.KindOrder }
func (p stoppedWithCandidate) Probe(context.Context, probe.Target, gotest.Runner) (*domain.Witness, error) {
	return p.w, domain.ErrBudgetExceeded
}

func TestScanWritesMeasuredCandidateWhenTheBudgetStopsTheRun(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module audit.local/partial\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a_test.go"), []byte("package partial\n\nimport \"testing\"\n\nfunc TestVictim(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	victim := domain.TestID{Package: "audit.local/partial", Name: "TestVictim"}
	w := &domain.Witness{
		Kind:      domain.KindOrder,
		Victim:    victim,
		Polluters: []domain.TestID{{Package: victim.Package, Name: "TestPolluter"}},
		Steps: []domain.Step{
			{Label: domain.PolluterLabel("TestPolluter"), Test: domain.TestID{Package: victim.Package, Name: "TestPolluter"}},
			{Label: domain.VictimLabel("TestVictim"), Test: victim},
		},
		Flags:        domain.Flags{Parallel: 1},
		Runs:         3,
		Verification: &domain.Observation{Runs: 3, Failures: 2},
	}

	var out, errOut bytes.Buffer
	s := newScanner(IO{Stdout: &out, Stderr: &errOut}, huntOptions{format: "json"}, "")
	s.registry = probe.NewRegistry(stoppedWithCandidate{w: w})
	s.runner = &gotest.Fake{DiscoverFn: func(string) ([]domain.TestID, error) {
		return []domain.TestID{victim}, nil
	}}

	err := s.pkg(context.Background(), dir)
	if !errors.Is(err, domain.ErrBudgetExceeded) {
		t.Fatalf("err = %v, want the budget error to stay the cause", err)
	}
	entries, rerr := os.ReadDir(filepath.Join(dir, domain.CapsuleDir))
	if rerr != nil || len(entries) != 1 {
		t.Fatalf("capsules = %v, err = %v (want exactly one)", entries, rerr)
	}
	data, err := os.ReadFile(filepath.Join(dir, domain.CapsuleDir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var c domain.Capsule
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatalf("capsule is not JSON: %v\n%s", err, data)
	}
	if c.Status != domain.StatusSuspected {
		t.Fatalf("status = %s, want suspected (never confirmed)", c.Status)
	}
	if c.Witness.Victim.Name != "TestVictim" || len(c.Witness.Polluters) != 1 || c.Witness.Polluters[0].Name != "TestPolluter" {
		t.Fatalf("witness lost the measurement: %+v", c.Witness)
	}
	if c.Observation.Runs != 3 || c.Observation.Failures != 2 {
		t.Fatalf("observation = %d/%d, want 2/3", c.Observation.Failures, c.Observation.Runs)
	}
	if c.Note == "" || !bytes.Contains([]byte(c.Note), []byte("scan stopped")) {
		t.Errorf("note = %q; it must say the scan stopped", c.Note)
	}
}

// A stop with no measured candidate keeps the old shape: a partial capsule and
// no invented witness.
func TestScanWritesEmptyPartialWhenNothingWasMeasured(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module audit.local/partial\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a_test.go"), []byte("package partial\n\nimport \"testing\"\n\nfunc TestVictim(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	victim := domain.TestID{Package: "audit.local/partial", Name: "TestVictim"}

	var out, errOut bytes.Buffer
	s := newScanner(IO{Stdout: &out, Stderr: &errOut}, huntOptions{format: "json"}, "")
	s.registry = probe.NewRegistry(stoppedWithCandidate{})
	s.runner = &gotest.Fake{DiscoverFn: func(string) ([]domain.TestID, error) {
		return []domain.TestID{victim}, nil
	}}

	if err := s.pkg(context.Background(), dir); !errors.Is(err, domain.ErrBudgetExceeded) {
		t.Fatalf("err = %v, want the budget error", err)
	}
	entries, rerr := os.ReadDir(filepath.Join(dir, domain.CapsuleDir))
	if rerr != nil || len(entries) != 1 {
		t.Fatalf("capsules = %v, err = %v", entries, rerr)
	}
	data, err := os.ReadFile(filepath.Join(dir, domain.CapsuleDir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var c domain.Capsule
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	if c.Status != domain.StatusPartial {
		t.Fatalf("status = %s, want partial", c.Status)
	}
	if c.Witness.Victim.Name != "" || len(c.Witness.Steps) != 0 {
		t.Fatalf("an unmeasured stop invented a witness: %+v", c.Witness)
	}
}
