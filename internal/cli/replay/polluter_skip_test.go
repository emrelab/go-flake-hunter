package clireplay

// P1-3 regressions (Codex final audit): a required polluter that skips emits a
// terminal event, so "terminal exists" is not "the step ran". Every required
// step must be measured before a round counts; a skipped polluter leaves the
// replay incomplete (exit 7), never "0/3 reproduced, 3/3 completed" (exit 3),
// which the generated CI gate reads as a fixed flake.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/capsule"
	"github.com/emrelab/go-flake-hunter/internal/clitest"
	"github.com/emrelab/go-flake-hunter/internal/domain"
)

func reproCapsule(t *testing.T, fixture, victim string, extra ...string) (dir, path string) {
	t.Helper()
	dir = clitest.FixtureDir(t, fixture)
	store := filepath.Join(t.TempDir(), "caps")
	args := append([]string{"repro", dir, victim, "--capsule-dir", store, "--budget", "200", "--seeds", "2"}, extra...)
	code, out, errs := clitest.Run(args...)
	if code != domain.ExitOK {
		t.Fatalf("repro %s/%s exit=%d\n%s\n%s", fixture, victim, code, out, errs)
	}
	ids, err := capsule.NewStore(store).List()
	if err != nil || len(ids) != 1 {
		t.Fatalf("capsules = %v, err = %v", ids, err)
	}
	return dir, capsule.NewStore(store).Path(ids[0])
}

func reproCrossCapsule(t *testing.T) (dir, victimPkg, polluterPkg, path string) {
	t.Helper()
	dir = clitest.FixtureDir(t, "cross-package")
	victimPkg = filepath.Join(dir, "b")
	polluterPkg = filepath.Join(dir, "a")
	store := filepath.Join(t.TempDir(), "caps")
	code, out, errs := clitest.Run("repro", victimPkg, "TestVictim", "--polluter-pkg", polluterPkg,
		"--capsule-dir", store, "--budget", "200", "--seeds", "2")
	if code != domain.ExitOK {
		t.Fatalf("cross repro exit=%d\n%s\n%s", code, out, errs)
	}
	ids, err := capsule.NewStore(store).List()
	if err != nil || len(ids) != 1 {
		t.Fatalf("capsules = %v, err = %v", ids, err)
	}
	return dir, victimPkg, polluterPkg, capsule.NewStore(store).Path(ids[0])
}

func replaceFile(t *testing.T, path, old, new string) {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(src), old, new, 1)
	if changed == string(src) {
		t.Fatalf("fixture shape changed; %q not found in %s", old, path)
	}
	if err := os.WriteFile(path, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertIncomplete(t *testing.T, out, errs, want string) {
	t.Helper()
	if !strings.Contains(out+errs, want) {
		t.Errorf("verdict must name %q:\n%s%s", want, out, errs)
	}
	if strings.Contains(out, "3/3 completed") {
		t.Errorf("an incomplete round was counted as completed:\n%s", out)
	}
}

func TestReplayCrossBinaryPolluterSkipIsIncomplete(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	_, victimPkg, polluterPkg, path := reproCrossCapsule(t)
	replaceFile(t, filepath.Join(polluterPkg, "a_test.go"),
		`func TestBad(t *testing.T) {`,
		"func TestBad(t *testing.T) {\n\tt.Skip(\"external prerequisite missing\")")

	code, out, errs := clitest.Run("replay", path, "-n", "3", "--pkg", victimPkg, "--polluter-pkg", polluterPkg)
	if code != domain.ExitPackageFailed {
		t.Fatalf("exit=%d, want %d (incomplete, not 'fixed')\n%s%s", code, domain.ExitPackageFailed, out, errs)
	}
	assertIncomplete(t, out, errs, "polluter TestBad skipped")
	if !strings.Contains(out, "0/3 completed (0 reproduced)") {
		t.Errorf("zero valid rounds must be reported:\n%s", out)
	}
}

func TestReplaySamePackagePolluterSkipIsIncomplete(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	dir, path := reproCapsule(t, "order-basic", "TestVictim")
	replaceFile(t, filepath.Join(dir, "checkout_test.go"),
		"func TestPolluter(t *testing.T) {",
		"func TestPolluter(t *testing.T) {\n\tt.Skip(\"external prerequisite missing\")")

	code, out, errs := clitest.Run("replay", path, "-n", "3", "--pkg", dir)
	if code != domain.ExitPackageFailed {
		t.Fatalf("exit=%d, want %d\n%s%s", code, domain.ExitPackageFailed, out, errs)
	}
	assertIncomplete(t, out, errs, "polluter TestPolluter skipped")
}

func TestReplayCrossClausePolluterSkipIsIncomplete(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	dir, path := reproCapsule(t, "clause-mismatch", "TestOuterVictim")
	replaceFile(t, filepath.Join(dir, "inner_test.go"),
		"func TestInnerPolluter(t *testing.T) { SetShared(1) }",
		"func TestInnerPolluter(t *testing.T) { t.Skip(\"precondition missing\") }")

	code, out, errs := clitest.Run("replay", path, "-n", "3", "--pkg", dir)
	if code != domain.ExitPackageFailed {
		t.Fatalf("exit=%d, want %d\n%s%s", code, domain.ExitPackageFailed, out, errs)
	}
	assertIncomplete(t, out, errs, "polluter TestInnerPolluter skipped")
}

// The distinction must survive in the other direction: a real 3/3 completed
// run with zero reproductions is still the "stale capsule" verdict (exit 3).
func TestReplayValidZeroOfThreeStaysCompleted(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	dir, path := reproCapsule(t, "order-basic", "TestVictim")
	replaceFile(t, filepath.Join(dir, "checkout_test.go"),
		"func TestVictim(t *testing.T) {",
		"func TestVictim(t *testing.T) {\n\treturn")

	code, out, errs := clitest.Run("replay", path, "-n", "3", "--pkg", dir)
	if code != domain.ExitNotReproduced {
		t.Fatalf("exit=%d, want %d (clean, completed rounds)\n%s%s", code, domain.ExitNotReproduced, out, errs)
	}
	if !strings.Contains(out, "rounds : 3/3 completed") || !strings.Contains(out, "0/3 reproduced") {
		t.Errorf("a completed 0/3 replay must say so:\n%s", out)
	}
}

// A round that fails after some rounds already completed must count only the
// rounds whose required steps all ran.
func TestReplayPartiallyCompletedRoundsAreNotAllRounds(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	_, victimPkg, polluterPkg, path := reproCrossCapsule(t)
	replaceFile(t, filepath.Join(polluterPkg, "a_test.go"),
		`func TestBad(t *testing.T) {`,
		`func TestBad(t *testing.T) {
	if _, err := os.Stat("skip-after-first"); err == nil {
		t.Skip("prerequisite vanished")
	}
	if err := os.WriteFile("skip-after-first", []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}`)

	code, out, errs := clitest.Run("replay", path, "-n", "3", "--pkg", victimPkg, "--polluter-pkg", polluterPkg)
	if code != domain.ExitPackageFailed {
		t.Fatalf("exit=%d, want %d\n%s%s", code, domain.ExitPackageFailed, out, errs)
	}
	if !strings.Contains(out, "1/3 completed (1 reproduced)") {
		t.Errorf("only the fully executed round may be counted:\n%s", out)
	}
	assertIncomplete(t, out, errs, "polluter TestBad skipped")
}
