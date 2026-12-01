package clihunt_test

// P1-1 regressions (Codex final audit): a SKIP measured under repeat's default
// parallelism must not cancel hypotheses that run the package under a different
// condition. The fixtures are the audit's counterexamples, moved into the repo
// so the contract is guarded by the normal test run.

import (
	"path/filepath"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/capsule"
	"github.com/emrelab/go-flake-hunter/internal/clitest"
	"github.com/emrelab/go-flake-hunter/internal/domain"
)

func reproKind(t *testing.T, fixture, victim string, extra ...string) domain.Kind {
	t.Helper()
	dir := clitest.FixtureDir(t, fixture)
	store := filepath.Join(t.TempDir(), "capsules")
	args := append([]string{"repro", dir, victim, "--capsule-dir", store, "--budget", "150", "--seeds", "2"}, extra...)
	code, out, errOut := clitest.Run(args...)
	if code != domain.ExitOK {
		t.Fatalf("repro %s/%s exit=%d, want 0\n%s\n%s", fixture, victim, code, out, errOut)
	}
	ids, err := capsule.NewStore(store).List()
	if err != nil || len(ids) != 1 {
		t.Fatalf("capsules = %v, err = %v (want exactly one witness)", ids, err)
	}
	c, err := capsule.NewStore(store).Read(ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != domain.StatusConfirmed {
		t.Fatalf("capsule status = %s, want confirmed", c.Status)
	}
	return c.Kind
}

// The repeat run sees a SKIP because it uses the default parallelism; order and
// env run the same tests at -parallel=1, where they fail. Both witnesses must
// still be found.
func TestHuntRepeatSkipDoesNotHideOrderOrEnvWitness(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	t.Setenv("GOMAXPROCS", "4")
	unsetAuditEnv(t)
	if got := reproKind(t, "conditional-skip", "TestVictim"); got != domain.KindOrder {
		t.Fatalf("TestVictim kind = %s, want order (repeat SKIP hid the order witness)", got)
	}
	if got := reproKind(t, "conditional-skip", "TestEnv"); got != domain.KindEnv {
		t.Fatalf("TestEnv kind = %s, want env (repeat SKIP hid the env witness)", got)
	}
}

// Same shape for the parallel class: the repeat run skips at the default
// width; the witness search runs at one slot per subtest.
func TestHuntRepeatSkipDoesNotHideParallelWitness(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	t.Setenv("GOMAXPROCS", "4")
	for _, fast := range []string{"true", "false"} {
		t.Run("fast="+fast, func(t *testing.T) {
			if got := reproKind(t, "conditional-skip-parallel", "TestVictim", "--fast="+fast); got != domain.KindParallel {
				t.Fatalf("kind = %s, want parallel (fast=%s)", got, fast)
			}
		})
	}
}

// The audit's hard-gate counterexample: with the same empty baseline, HEAD
// exits 1 (two witnesses) and the guarded candidate must not exit 0 by calling
// both tests skipped. The baseline then has to absorb those same fingerprints.
func TestHuntConditionalSkipHardGateAndBaseline(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	t.Setenv("GOMAXPROCS", "4")
	unsetAuditEnv(t)
	dir := clitest.FixtureDir(t, "conditional-skip")
	store := filepath.Join(t.TempDir(), "capsules")

	code, out, errOut := clitest.Run("hunt", dir, "--format=json", "--fail-on-flake",
		"--capsule-dir", store, "--budget", "150", "--seeds", "2")
	if code != domain.ExitFlakeFound {
		t.Fatalf("first hunt exit=%d, want %d\n%s\n%s", code, domain.ExitFlakeFound, out, errOut)
	}
	doc := decodeRun(t, out)
	kinds := map[string]bool{}
	var ids []string
	for _, f := range doc.Flakes {
		if f["status"] != "confirmed" {
			continue
		}
		kinds[f["kind"].(string)] = true
		c, err := capsule.NewStore(store).Read(f["id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, capsule.Fingerprint(c.Witness, c.Repo.Module))
	}
	if !kinds["order"] || !kinds["env"] {
		t.Fatalf("flakes = %v, want order and env", kinds)
	}
	base := filepath.Join(t.TempDir(), "baseline.json")
	if err := capsule.WriteBaseline(base, ids); err != nil {
		t.Fatal(err)
	}

	code, out, errOut = clitest.Run("hunt", dir, "--format=json", "--fail-on-flake",
		"--capsule-dir", filepath.Join(t.TempDir(), "capsules2"), "--budget", "150", "--seeds", "2", "--baseline", base)
	if code != domain.ExitOK {
		t.Fatalf("baselined hunt exit=%d, want 0 (known flakes do not gate)\n%s\n%s", code, out, errOut)
	}
	if again := decodeRun(t, out); len(again.Flakes) != 2 {
		t.Fatalf("baselined hunt flakes = %d, want 2 (known flakes stay visible)", len(again.Flakes))
	}
}

// A budget that cannot cover the conditions after the skip is an incomplete
// scan, not a clean one: the unmeasured hypotheses must not be reported as
// "nothing found".
func TestHuntConditionalSkipLowBudgetIsIncomplete(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	t.Setenv("GOMAXPROCS", "4")
	unsetAuditEnv(t)
	dir := clitest.FixtureDir(t, "conditional-skip")
	code, out, errOut := clitest.Run("hunt", dir, "--format=json", "--budget=1",
		"--capsule-dir", filepath.Join(t.TempDir(), "capsules"))
	if code != domain.ExitBudget {
		t.Fatalf("exit=%d, want budget exit %d: unmeasured conditions are not clean\n%s\n%s",
			code, domain.ExitBudget, out, errOut)
	}
	if doc := decodeRun(t, out); len(doc.Flakes) != 0 {
		for _, f := range doc.Flakes {
			if f["status"] == "confirmed" {
				t.Fatalf("a one-run budget confirmed a flake it did not measure: %+v", f)
			}
		}
	}
}

func unsetAuditEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GFH_AUDIT_MODE", "")
}
