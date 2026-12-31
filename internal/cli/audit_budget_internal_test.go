package cli

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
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

func TestCompileClauseUsesScannedSignatureWithoutReparsing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sig_test.go")
	src := `package p
import mytest "testing"
func TestOK(t *mytest.T) {}
func TestGeneric[T any](t *mytest.T) {}
func TestReturn(t *mytest.T) error { return nil }
func TestWrong(x int) {}
`
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := facts.Scan(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Remove the file after Scan to prove compileClause does not re-parse it.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	makeCapsule := func(victim string) domain.Capsule {
		return domain.Capsule{
			Witness: domain.Witness{
				Victim: domain.TestID{Package: "example.com/p", Name: victim},
				Steps:  []domain.Step{{Label: domain.VictimLabel(victim)}},
			},
		}
	}
	if clause, err := compileClause(makeCapsule("TestOK"), f); err != nil || clause != "p" {
		t.Fatalf("valid test rejected: clause=%q err=%v", clause, err)
	}
	for _, bad := range []string{"TestGeneric", "TestReturn", "TestWrong"} {
		if _, err := compileClause(makeCapsule(bad), f); !errors.Is(err, domain.ErrUnsupportedTest) {
			t.Errorf("%s: err = %v, want ErrUnsupportedTest", bad, err)
		}
	}
}

func TestCompileClauseTypeAliasAndAmbiguousDuplicate(t *testing.T) {
	capFor := func(victim string, polluters ...string) domain.Capsule {
		var steps []domain.Step
		for _, p := range polluters {
			steps = append(steps, domain.Step{Label: domain.PolluterLabel(p)})
		}
		steps = append(steps, domain.Step{Label: domain.VictimLabel(victim)})
		return domain.Capsule{
			Witness: domain.Witness{
				Victim: domain.TestID{Package: "example.com/check", Name: victim},
				Steps:  steps,
			},
		}
	}
	for _, tc := range []struct {
		name      string
		innerFile string
		outerFile string
	}{
		{"inner-first", "a_inner_test.go", "z_outer_test.go"},
		{"outer-first", "z_inner_test.go", "a_outer_test.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, body string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			write(tc.innerFile, `package check
import "testing"
type SharedT = testing.T
type T = SharedT
type FakeT struct{}
func TestAlias(t *T) {}
func TestSharedAlias(t *SharedT) {}
func TestFake(t *FakeT) {}
func TestDup(t *testing.T) {}
func TestClean(t *testing.T) {}
`)
			write(tc.outerFile, `package check_test
import "testing"
func TestDup(t *testing.T) {}
func TestOuterOnly(t *testing.T) {}
`)
			f, err := facts.Scan(dir)
			if err != nil {
				t.Fatal(err)
			}
			if cl, err := compileClause(capFor("TestAlias"), f); err != nil || cl != "check" {
				t.Fatalf("TestAlias rejected: clause=%q err=%v", cl, err)
			}
			if _, err := compileClause(capFor("TestSharedAlias"), f); !errors.Is(err, domain.ErrUnsupportedTest) {
				t.Errorf("TestSharedAlias (*SharedT rejected by go test): err = %v, want ErrUnsupportedTest", err)
			}
			if cl, err := compileClause(capFor("TestOuterOnly"), f); err != nil || cl != "check_test" {
				t.Fatalf("normal mixed-clause TestOuterOnly rejected: clause=%q err=%v", cl, err)
			}
			if _, err := compileClause(capFor("TestFake"), f); !errors.Is(err, domain.ErrUnsupportedTest) {
				t.Errorf("TestFake: err = %v, want ErrUnsupportedTest", err)
			}
			if _, err := compileClause(capFor("TestDup"), f); !errors.Is(err, domain.ErrUnsupportedTest) {
				t.Errorf("ambiguous victim TestDup: err = %v, want ErrUnsupportedTest", err)
			}
			if _, err := compileClause(capFor("TestClean", "TestDup"), f); !errors.Is(err, domain.ErrUnsupportedTest) {
				t.Errorf("ambiguous polluter TestDup: err = %v, want ErrUnsupportedTest", err)
			}
		})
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

func TestScannerTargetEnvIsolationAndCancellation(t *testing.T) {
	ws := t.TempDir()
	modA := filepath.Join(ws, "a")
	modB := filepath.Join(ws, "b")
	pkgA1 := filepath.Join(modA, "p1")
	pkgA2 := filepath.Join(modA, "p2")
	nested := filepath.Join(modA, "sub", "pkg")
	for _, d := range []string{pkgA1, pkgA2, modB, nested} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range []string{modA, modB, filepath.Join(modA, "sub")} {
		if err := os.WriteFile(filepath.Join(m, "go.mod"), []byte("module example.com/m\ngo 1.24\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if r1, r2 := goEnvRoot(pkgA1), goEnvRoot(pkgA2); r1 != r2 || r1 != filepath.Clean(modA) {
		t.Fatalf("sibling packages must share modA root: got %q and %q, want %q", r1, r2, modA)
	}
	if goEnvRoot(nested) == goEnvRoot(pkgA1) {
		t.Fatalf("nested module must not share parent module goEnvRoot")
	}

	// Cancelled lookup must never populate envCache.
	var s scanner
	cctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := s.targetEnvFor(cctx, pkgA1); got.goVersion != "" || len(got.tags) != 0 {
		t.Fatalf("canceled targetEnvFor = %+v, want zero", got)
	}
	if s.envCache != nil && len(s.envCache.states) != 0 {
		t.Fatalf("canceled targetEnvFor polluted envCache: %+v", s.envCache.states)
	}

	// Even with go.work present, distinct go.mod modules must stay isolated across
	// GOWORK=off, GOWORK=auto, and explicit GOWORK=<path>.
	workFile := filepath.Join(ws, "go.work")
	if err := os.WriteFile(workFile, []byte("go 1.24\n\nuse (\n\t./a\n\t./b\n)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		gowork string
	}{
		{"GOWORK=off", "off"},
		{"GOWORK=auto", "auto"},
		{"GOWORK=explicit", workFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOWORK", tc.gowork)
			ra, rb := goEnvRoot(modA), goEnvRoot(modB)
			if ra == rb {
				t.Fatalf("%s: distinct modules a and b collapsed to same goEnvRoot %q", tc.name, ra)
			}
		})
	}
}

func TestHuntAssumeImmutableSourceRequiresFast(t *testing.T) {
	var out, errBuf strings.Builder
	code := Execute(t.Context(), []string{"hunt", "--assume-immutable-source", "--fast=false", "."}, IO{Stdout: &out, Stderr: &errBuf})
	if code != 2 {
		t.Fatalf("exit code = %d, want 2 (ErrUsage); stderr=%s", code, errBuf.String())
	}
}

func TestHuntParallelIsolatedTimeoutReturnsIncomplete(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
		if v := strings.TrimSpace(string(out)); v != "" {
			t.Setenv("GOCACHE", v)
		}
	}
	if out, err := exec.Command("go", "env", "GOPATH").Output(); err == nil {
		if v := strings.TrimSpace(string(out)); v != "" {
			t.Setenv("GOPATH", v)
		}
	}
	cacheHome := t.TempDir()
	t.Setenv("HOME", cacheHome)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(cacheHome, ".cache"))
	t.Setenv("LocalAppData", filepath.Join(cacheHome, "AppData"))
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module ptimeout\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := `package ptimeout

import (
	"flag"
	"testing"
	"time"
)

func TestA(t *testing.T) {
	t.Parallel()
	if flag.Lookup("test.parallel").Value.String() == "1" &&
		flag.Lookup("test.run").Value.String() == "^TestA$" {
		time.Sleep(3 * time.Second)
	}
}

func TestB(t *testing.T) { t.Parallel() }
`
	if err := os.WriteFile(filepath.Join(dir, "p_test.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, fast := range []string{"true", "false"} {
		t.Run("fast="+fast, func(t *testing.T) {
			var out, errBuf strings.Builder
			code := Execute(t.Context(), []string{"hunt", dir, "--run-timeout", "1s", "--seeds", "1", "--fast=" + fast, "--format", "json", "--progress", "off"}, IO{Stdout: &out, Stderr: &errBuf})
			if code != 7 {
				t.Fatalf("fast=%s: exit=%d, want 7 (incomplete); out=%s err=%s", fast, code, out.String(), errBuf.String())
			}
		})
	}
}

func TestHuntFlagHelpHasNoBogusBoolPlaceholder(t *testing.T) {
	fs := flag.NewFlagSet("hunt", flag.ContinueOnError)
	var o huntOptions
	o.addFlags(fs)
	type boolFlag interface {
		IsBoolFlag() bool
	}
	fs.VisitAll(func(f *flag.Flag) {
		if bf, ok := f.Value.(boolFlag); ok && bf.IsBoolFlag() {
			if name, _ := flag.UnquoteUsage(f); name != "" {
				t.Errorf("boolean flag --%s has bogus placeholder %q in usage %q", f.Name, name, f.Usage)
			}
		}
	})
}
