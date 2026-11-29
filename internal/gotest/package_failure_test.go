package gotest

// P2-7 regressions (Codex final audit): a package-level `fail` event with every
// named test passing (TestMain exiting non-zero) used to leave Failures with an
// empty suspect list, so `repro --from-json` said "the log has no failing tests"
// (exit 3) about a log that records a failure. The package failure must be its
// own verdict, distinct from a build failure, a test failure and a skip.

import (
	"errors"
	"strings"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

func TestFailuresReportsAPackageLevelFailure(t *testing.T) {
	log := `{"Action":"start","Package":"audit.example/packageonly"}
{"Action":"run","Package":"audit.example/packageonly","Test":"TestPass"}
{"Action":"pass","Package":"audit.example/packageonly","Test":"TestPass","Elapsed":0}
{"Action":"output","Package":"audit.example/packageonly","Output":"PASS\n"}
{"Action":"output","Package":"audit.example/packageonly","Output":"FAIL\taudit.example/packageonly\t0.221s\n"}
{"Action":"fail","Package":"audit.example/packageonly","Elapsed":0.221}
`
	suspects, err := Failures([]byte(log))
	if len(suspects) != 0 {
		t.Fatalf("suspects = %v, want none (every named test passed)", suspects)
	}
	if !errors.Is(err, domain.ErrPackageFailed) {
		t.Fatalf("err = %v, want ErrPackageFailed (exit 7)", err)
	}
	if errors.Is(err, domain.ErrNotReproduced) || errors.Is(err, domain.ErrBuildFailed) {
		t.Fatalf("err = %v; a package failure must not read as 'nothing to reproduce' or a build error", err)
	}
	if !strings.Contains(err.Error(), "packageonly") {
		t.Errorf("the message must name the package: %v", err)
	}
}

// A normal failing test keeps its behaviour: the suspect list is the answer and
// the package-level fail that accompanies it is not a second verdict.
func TestFailuresKeepsNamedTestFailures(t *testing.T) {
	log := `{"Action":"start","Package":"p"}
{"Action":"run","Package":"p","Test":"TestBroken"}
{"Action":"output","Package":"p","Test":"TestBroken","Output":"--- FAIL: TestBroken (0.00s)\n"}
{"Action":"fail","Package":"p","Test":"TestBroken","Elapsed":0}
{"Action":"fail","Package":"p","Elapsed":0.1}
`
	suspects, err := Failures([]byte(log))
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if len(suspects) != 1 || suspects[0].Name != "TestBroken" || suspects[0].Package != "p" {
		t.Fatalf("suspects = %v, want p.TestBroken", suspects)
	}
}

// Both kinds can appear in one log: the named suspect must still be returned,
// and the package verdict must survive so the caller can report it.
func TestFailuresReportsBothPackageAndNamedFailure(t *testing.T) {
	log := `{"Action":"start","Package":"p"}
{"Action":"run","Package":"p","Test":"TestBroken"}
{"Action":"fail","Package":"p","Test":"TestBroken","Elapsed":0}
{"Action":"fail","Package":"p","Elapsed":0.1}
{"Action":"start","Package":"q"}
{"Action":"run","Package":"q","Test":"TestGreen"}
{"Action":"pass","Package":"q","Test":"TestGreen","Elapsed":0}
{"Action":"fail","Package":"q","Elapsed":0.2}
`
	suspects, err := Failures([]byte(log))
	if len(suspects) != 1 || suspects[0].String() != "p.TestBroken" {
		t.Fatalf("suspects = %v, want p.TestBroken", suspects)
	}
	if !errors.Is(err, domain.ErrPackageFailed) {
		t.Fatalf("err = %v, want the package failure to be reported too", err)
	}
	if !strings.Contains(err.Error(), "q") || strings.Contains(err.Error(), "p\"") {
		t.Errorf("the message must name the package-level failure only: %v", err)
	}
}

// A package-level skip (no test files) is not a failure.
func TestFailuresTreatsPackageSkipAsClean(t *testing.T) {
	log := `{"Action":"start","Package":"p"}
{"Action":"output","Package":"p","Output":"?   \tp\t[no test files]\n"}
{"Action":"skip","Package":"p","Elapsed":0}
`
	suspects, err := Failures([]byte(log))
	if err != nil || len(suspects) != 0 {
		t.Fatalf("suspects = %v, err = %v; a skipped package has no failures", suspects, err)
	}
}

// A build failure keeps its own identity (exit 6), even though it also ends in a
// package-level fail.
func TestFailuresKeepsBuildFailureIdentity(t *testing.T) {
	log := `{"ImportPath":"broken.test","Action":"build-fail"}
{"Action":"start","Package":"broken"}
{"Action":"fail","Package":"broken","FailedBuild":"broken.test"}
`
	suspects, err := Failures([]byte(log))
	if len(suspects) != 0 {
		t.Fatalf("suspects = %v, want none", suspects)
	}
	if !errors.Is(err, domain.ErrBuildFailed) {
		t.Fatalf("err = %v, want ErrBuildFailed", err)
	}
	if errors.Is(err, domain.ErrPackageFailed) {
		t.Error("a build failure must not also read as a package failure")
	}
}

// A truncated log stays a usage error; it must not be mistaken for a package
// failure.
func TestFailuresKeepsTruncationIdentity(t *testing.T) {
	log := `{"Action":"start","Package":"p"}
{"Action":"run","Package":"p","Test":"TestNeverEnds"}
`
	if _, err := Failures([]byte(log)); !errors.Is(err, domain.ErrUsage) {
		t.Fatalf("err = %v, want ErrUsage for a truncated log", err)
	}
}
