package gotest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

// parityPkg creates a small temporary package for parity tests.
// Module "parity", two tests (TestA passes, TestB fails when run second).
func parityPkg(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module parity\n\ngo 1.21\n")
	// TestA always passes. TestB fails on the second run (accumulates state).
	writeFile(t, filepath.Join(dir, "parity_test.go"), `package parity

import "testing"

var counter int

func TestA(t *testing.T) {
	if 2+2 != 4 {
		t.Fatal("arithmetic broken")
	}
}

func TestB(t *testing.T) {
	counter++
	if counter > 1 {
		t.Fatal("accumulated state")
	}
}
`)
	return dir
}

// assertParity runs both Exec and Compiled with the same spec and asserts
// they produce equivalent results: same (test -> Status) set, same Order as a
// SET (parallel may vary; for -parallel=1 assert exact order), same
// BuildFailed, same State, same exit-code CLASS (0/nonzero).
func assertParity(t *testing.T, dir string, spec domain.RunSpec) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	e := &Exec{}
	c := &Compiled{Inner: &Exec{}}

	resE, errE := e.Run(ctx, domain.RunSpec{Package: dir, RunRegex: spec.RunRegex, Count: spec.Count, Parallel: spec.Parallel, CPU: spec.CPU, ShuffleSeed: spec.ShuffleSeed, Short: spec.Short, Tags: spec.Tags, Timeout: spec.Timeout})
	resC, errC := c.Run(ctx, domain.RunSpec{Package: dir, RunRegex: spec.RunRegex, Count: spec.Count, Parallel: spec.Parallel, CPU: spec.CPU, ShuffleSeed: spec.ShuffleSeed, Short: spec.Short, Tags: spec.Tags, Timeout: spec.Timeout})

	// Both must return data, not infrastructure errors.
	if errE != nil && !errors.Is(errE, domain.ErrPackageFailed) && !errors.Is(errE, domain.ErrIncomplete) {
		t.Fatalf("Exec error: %v", errE)
	}
	if errC != nil && !errors.Is(errC, domain.ErrPackageFailed) && !errors.Is(errC, domain.ErrIncomplete) {
		t.Fatalf("Compiled error: %v", errC)
	}

	// Same set of test -> Status.
	if len(resE.Outcomes) != len(resC.Outcomes) {
		t.Fatalf("outcome count mismatch: Exec=%d Compiled=%d", len(resE.Outcomes), len(resC.Outcomes))
	}
	for name, oE := range resE.Outcomes {
		oC, ok := resC.Outcomes[name]
		if !ok {
			t.Errorf("test %q missing in Compiled outcomes", name)
			continue
		}
		if oE.Status != oC.Status {
			t.Errorf("test %q status mismatch: Exec=%v Compiled=%v", name, oE.Status, oC.Status)
		}
	}

	// Order as a SET (parallel may vary). For -parallel=1 assert exact order.
	if spec.Parallel == 1 {
		if len(resE.Order) != len(resC.Order) {
			t.Errorf("order length mismatch: Exec=%v Compiled=%v", resE.Order, resC.Order)
		} else {
			for i := range resE.Order {
				if resE.Order[i] != resC.Order[i] {
					t.Errorf("order[%d] mismatch: Exec=%q Compiled=%q", i, resE.Order[i], resC.Order[i])
				}
			}
		}
	} else {
		// Check same elements regardless of order.
		orderE := make(map[string]bool)
		orderC := make(map[string]bool)
		for _, n := range resE.Order {
			orderE[n] = true
		}
		for _, n := range resC.Order {
			orderC[n] = true
		}
		if len(orderE) != len(orderC) {
			t.Errorf("order set size mismatch: Exec=%v Compiled=%v", resE.Order, resC.Order)
		}
		for n := range orderE {
			if !orderC[n] {
				t.Errorf("order element %q in Exec but not Compiled", n)
			}
		}
	}

	// Same BuildFailed.
	if resE.BuildFailed != resC.BuildFailed {
		t.Errorf("BuildFailed mismatch: Exec=%v Compiled=%v", resE.BuildFailed, resC.BuildFailed)
	}

	// Same State.
	if resE.State != resC.State {
		t.Errorf("State mismatch: Exec=%v Compiled=%v", resE.State, resC.State)
	}

	// Same exit-code CLASS (0/nonzero).
	exitE := 0
	if resE.ExitCode != 0 {
		exitE = 1
	}
	exitC := 0
	if resC.ExitCode != 0 {
		exitC = 1
	}
	if exitE != exitC {
		t.Errorf("exit code class mismatch: Exec=%d Compiled=%d", resE.ExitCode, resC.ExitCode)
	}
}

func TestCompiledParityBasic(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	dir := parityPkg(t)

	specs := []domain.RunSpec{
		{Count: 1, Timeout: 60 * time.Second},                         // {count:1}
		{Count: 3, RunRegex: "^TestA$", Timeout: 60 * time.Second},    // {count:3, run:^TestA$}
		{RunRegex: "^TestA$", Parallel: 1, Timeout: 60 * time.Second}, // {run:^TestA$, parallel:1}
		{ShuffleSeed: 7, Parallel: 1, Timeout: 60 * time.Second},      // {shuffle:7, parallel:1}
		{Parallel: 2, Timeout: 60 * time.Second},                      // {parallel:2}
		{Short: true, Timeout: 60 * time.Second},                      // {short:true}
	}

	for i, spec := range specs {
		t.Run(fmt.Sprintf("spec%d", i), func(t *testing.T) {
			assertParity(t, dir, spec)
		})
	}
}

func TestCompiledParityBuildFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module broken\n\ngo 1.21\n")
	writeFile(t, filepath.Join(dir, "broken_test.go"), "package broken\n\nfunc TestBroken(t *testing.T) { thisIsASyntaxError }\n")

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	e := &Exec{}
	c := &Compiled{Inner: &Exec{}}

	spec := domain.RunSpec{Package: dir, Count: 1, Timeout: 60 * time.Second}
	resE, errE := e.Run(ctx, spec)
	resC, errC := c.Run(ctx, spec)

	// Both must return data (build failure is data, not an error).
	if errE != nil {
		t.Fatalf("Exec error: %v", errE)
	}
	if errC != nil {
		t.Fatalf("Compiled error: %v", errC)
	}

	if !resE.BuildFailed {
		t.Fatalf("Exec: expected BuildFailed=true")
	}
	if !resC.BuildFailed {
		t.Fatalf("Compiled: expected BuildFailed=true")
	}
	if resE.BuildOutput == "" {
		t.Errorf("Exec: BuildOutput must be non-empty")
	}
	if resC.BuildOutput == "" {
		t.Errorf("Compiled: BuildOutput must be non-empty")
	}
}

func TestCompiledParityOsExitZero(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	// Package with a test that calls os.Exit(0). Without -test.paniconexit0
	// this would silently pass (no fail event in the stream). With it, the
	// stream matches `go test` exactly (--- FAIL + panic output + fail event).
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module exitzero\n\ngo 1.21\n")
	writeFile(t, filepath.Join(dir, "exit_test.go"), `package exitzero

import (
	"os"
	"testing"
)

func TestExitZero(t *testing.T) {
	os.Exit(0)
}
`)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	e := &Exec{}
	c := &Compiled{Inner: &Exec{}}

	spec := domain.RunSpec{Package: dir, Count: 1, Timeout: 60 * time.Second}
	resE, errE := e.Run(ctx, spec)
	resC, errC := c.Run(ctx, spec)

	// Both must return data.
	if errE != nil {
		t.Fatalf("Exec error: %v", errE)
	}
	if errC != nil {
		t.Fatalf("Compiled error: %v", errC)
	}

	// Both must report the test as FAIL (not pass, not skip).
	if !resE.Failed("TestExitZero") {
		t.Errorf("Exec: TestExitZero should have failed, got %v", resE.Outcomes["TestExitZero"].Status)
	}
	if !resC.Failed("TestExitZero") {
		t.Errorf("Compiled: TestExitZero should have failed, got %v", resC.Outcomes["TestExitZero"].Status)
	}

	// Exit code class must be non-zero for both.
	if resE.ExitCode == 0 {
		t.Errorf("Exec: expected non-zero exit code")
	}
	if resC.ExitCode == 0 {
		t.Errorf("Compiled: expected non-zero exit code")
	}
}

func TestCompiledParityVetFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	// go test -c also runs vet and fails on a vet error, exactly like go test.
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module vetfail\n\ngo 1.21\n")
	// fmt.Printf %d with a string arg triggers a vet error.
	writeFile(t, filepath.Join(dir, "vet_test.go"), `package vetfail

import (
	"fmt"
	"testing"
)

func TestVet(t *testing.T) {
	fmt.Printf("%d", "not a number")
}
`)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	e := &Exec{}
	c := &Compiled{Inner: &Exec{}}

	spec := domain.RunSpec{Package: dir, Count: 1, Timeout: 60 * time.Second}
	resE, errE := e.Run(ctx, spec)
	resC, errC := c.Run(ctx, spec)

	// Both must return data (vet failure is a build failure).
	if errE != nil {
		t.Fatalf("Exec error: %v", errE)
	}
	if errC != nil {
		t.Fatalf("Compiled error: %v", errC)
	}

	if !resE.BuildFailed {
		t.Errorf("Exec: expected BuildFailed=true (vet failure)")
	}
	if !resC.BuildFailed {
		t.Errorf("Compiled: expected BuildFailed=true (vet failure)")
	}
	if resE.BuildOutput == "" {
		t.Errorf("Exec: BuildOutput must be non-empty")
	}
	if resC.BuildOutput == "" {
		t.Errorf("Compiled: BuildOutput must be non-empty")
	}
}

// TestCompiledBuildPathIsStable verifies that binPath returns the same path
// for the same (dir, tags) and different paths for different inputs. The
// returned path must be inside the user cache dir.
func TestCompiledBuildPathIsStable(t *testing.T) {
	c := &Compiled{Inner: &Exec{}}

	dir1 := t.TempDir()
	writeFile(t, filepath.Join(dir1, "go.mod"), "module stable\n\ngo 1.21\n")
	dir2 := t.TempDir()
	writeFile(t, filepath.Join(dir2, "go.mod"), "module stable2\n\ngo 1.21\n")

	// Same dir, no tags -> same path
	p1, err := c.binPath(dir1, nil)
	if err != nil {
		t.Fatalf("binPath: %v", err)
	}
	p2, err := c.binPath(dir1, nil)
	if err != nil {
		t.Fatalf("binPath: %v", err)
	}
	if p1 != p2 {
		t.Errorf("same dir+tags must return same path: %q vs %q", p1, p2)
	}

	// Different dir -> different path
	p3, err := c.binPath(dir2, nil)
	if err != nil {
		t.Fatalf("binPath: %v", err)
	}
	if p1 == p3 {
		t.Errorf("different dir must return different path: both %q", p1)
	}

	// Same dir, different tags -> different path
	p4, err := c.binPath(dir1, []string{"foo"})
	if err != nil {
		t.Fatalf("binPath: %v", err)
	}
	if p1 == p4 {
		t.Errorf("different tags must return different path: both %q", p1)
	}

	// Path must be inside user cache dir
	cacheDir, _ := os.UserCacheDir()
	expectedPrefix := filepath.Join(cacheDir, "go-flake-hunter", "testbin")
	if !strings.HasPrefix(p1, expectedPrefix) {
		t.Errorf("path %q must be inside %q", p1, expectedPrefix)
	}
	if !strings.HasSuffix(p1, ".test") && !strings.HasSuffix(p1, ".test.exe") {
		t.Errorf("path %q must end with .test or .test.exe", p1)
	}
}

// TestCompiledParityTestMainNonZeroExit is the regression that the missing
// package-level synthesis caused: a TestMain that exits non-zero while every
// test passes. `go test` derives RunPackageFailed from the exit status;
// test2json emits no package event at all, so Compiled used to report
// RunIncomplete, and hunt reported the package as skipped instead of failed.
func TestCompiledParityTestMainNonZeroExit(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module sickmain\n\ngo 1.21\n")
	writeFile(t, filepath.Join(dir, "main_test.go"), `package sickmain

import (
	"flag"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	flag.Parse()
	code := m.Run()
	if flag.Lookup("test.list").Value.String() == "" && code == 0 {
		code = 7
	}
	os.Exit(code)
}

func TestPasses(t *testing.T) {}
`)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	spec := domain.RunSpec{Package: dir, Count: 1, Timeout: 60 * time.Second}
	resE, errE := (&Exec{}).Run(ctx, spec)
	resC, errC := (&Compiled{Inner: &Exec{}}).Run(ctx, spec)

	// A package-level failure is data for both runners, not an error value.
	if errE != nil && !errors.Is(errE, domain.ErrPackageFailed) {
		t.Fatalf("Exec error: %v", errE)
	}
	if errC != nil && !errors.Is(errC, domain.ErrPackageFailed) {
		t.Fatalf("Compiled error: %v", errC)
	}
	if resE.State != domain.RunPackageFailed {
		t.Fatalf("Exec state = %q, want %q", resE.State, domain.RunPackageFailed)
	}
	if resC.State != domain.RunPackageFailed {
		t.Fatalf("Compiled state = %q, want %q (exit 7 with every test passing)", resC.State, domain.RunPackageFailed)
	}
	if !resC.Passed("TestPasses") {
		t.Errorf("Compiled: TestPasses should pass, got %v", resC.Outcomes["TestPasses"].Status)
	}
	if resC.ExitCode != 7 {
		t.Errorf("Compiled exit code = %d, want 7", resC.ExitCode)
	}
}

// TestCompiledFallsBackForWitnessSource proves that when spec.Source != "",
// Compiled.Run delegates to Inner (Exec), AND that the Inner's GoBin is honoured
// for both paths. We use a logging shim that appends the invoked argv to a
// log file and then execs the REAL go binary (passed via GOFLakeHunter_REAL_GO
// env var). Then:
// - Source=="" run must log a line containing "test -c" and must NOT log "test -json"
// - Source!="" run must log "test -json"
// Skip on Windows.
func TestCompiledFallsBackForWitnessSource(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	if runtime.GOOS == "windows" {
		t.Skip("shell script fallback not portable to Windows")
	}

	// Find real go binary
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("go not found: %v", err)
	}

	// Create a temp package that passes normally.
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module witnessfallback\n\ngo 1.21\n")
	writeFile(t, filepath.Join(dir, "pass_test.go"), `package witnessfallback

import "testing"

func TestPass(t *testing.T) {}
`)

	// Create a logging shim that records argv and execs real go.
	logFile := filepath.Join(t.TempDir(), "go-shim.log")
	shimDir := t.TempDir()
	shimPath := filepath.Join(shimDir, "go")
	shimScript := fmt.Sprintf(`#!/bin/sh
# Log the full command line (argv)
echo "ARGS:$*" >> %s
# Exec the real go binary
exec %s "$@"
`, logFile, realGo)
	writeFile(t, shimPath, shimScript)
	if err := os.Chmod(shimPath, 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Inner that uses the logging shim.
	inner := &Exec{GoBin: shimPath}
	c := &Compiled{Inner: inner}

	// Source=="" should SUCCEED (uses compiled path, which calls shim for -c).
	resOk, errOk := c.Run(ctx, domain.RunSpec{Package: dir, Count: 1, Timeout: 60 * time.Second})
	if errOk != nil {
		t.Fatalf("Source==\"\" must succeed: %v", errOk)
	}
	if !resOk.Passed("TestPass") {
		t.Errorf("Source==\"\": TestPass should pass, got %v", resOk.Outcomes["TestPass"].Status)
	}

	// Read log and verify: must contain "test -c", must NOT contain "test -json"
	logBytes, _ := os.ReadFile(logFile)
	log := string(logBytes)
	if !strings.Contains(log, "test -c") {
		t.Errorf("Source==\"\" log must contain 'test -c', got: %s", log)
	}
	if strings.Contains(log, "test -json") {
		t.Errorf("Source==\"\" log must NOT contain 'test -json', got: %s", log)
	}

	// Clear log for next run
	_ = os.WriteFile(logFile, []byte(""), 0o644)

	// Source!="": delegates to inner, which uses the shim for -json.
	resFail, errFail := c.Run(ctx, domain.RunSpec{Package: dir, Count: 1, Timeout: 60 * time.Second, Source: "witness-xyz"})
	// The inner exec will use the shim for "go test -json ...".
	// Any error is acceptable; we just check the log.
	logBytes, _ = os.ReadFile(logFile)
	log = string(logBytes)
	if !strings.Contains(log, "test -json") {
		t.Errorf("Source!=\"\" log must contain 'test -json', got: %s", log)
	}
	_ = resFail
	_ = errFail

	// Race: needs its own `go test -c -race` build, so it must also go through
	// the tool. This is how ConfirmRace's cross-clause path runs, and it passes
	// no Source — refusing it here turned `--race` into an internal error.
	_ = os.WriteFile(logFile, []byte(""), 0o644)
	_, _ = c.Run(ctx, domain.RunSpec{Package: dir, Count: 1, Timeout: 120 * time.Second, Race: true})
	logBytes, _ = os.ReadFile(logFile)
	log = string(logBytes)
	if !strings.Contains(log, "test -json") {
		t.Errorf("Race log must contain 'test -json' (delegate to Exec), got: %s", log)
	}
	if strings.Contains(log, "test -c") {
		t.Errorf("Race log must NOT contain 'test -c' (a race build is not the compiled path), got: %s", log)
	}
}

// compiledFixture gives a nested fixture its own binary and lease directory.
// A compiled self-hunt holds its package's lease while these tests run, and
// two different binaries can hash to that same lease bucket. The Go build
// cache is still shared so nested compilation can reuse build artifacts.
func compiledFixture(t *testing.T) *Compiled {
	t.Helper()
	c := &Compiled{Inner: &Exec{}}
	c.binDirOnce.Do(func() { c.binDir = t.TempDir() })
	return c
}

// A passing test that PRINTS a result-shaped line must stay a pass. Plain
// -test.v let the framework's converter turn the line into a fail event, and
// the fast path (the default) then reported the test as broken.
func TestCompiledIgnoresResultShapedTestOutput(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module phantom\n\ngo 1.21\n")
	writeFile(t, filepath.Join(dir, "phantom_test.go"), `package phantom

import (
	"fmt"
	"testing"
)

func TestPass(t *testing.T) {
	fmt.Println("--- FAIL: TestPass (0.00s)")
}
`)
	spec := domain.RunSpec{Package: dir, RunRegex: "^TestPass$", Count: 1}
	for name, r := range map[string]Runner{"exec": &Exec{}, "compiled": compiledFixture(t)} {
		res, err := r.Run(context.Background(), spec)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res.Failed("TestPass") || res.State != domain.RunPassed {
			t.Errorf("%s: printed failure line became a verdict: state=%s status=%v", name, res.State, res.Status("TestPass"))
		}
	}
}

// GOFLAGS test-runtime flags select which tests run. The compiled path runs the
// built binary directly, so it cannot honour them; parity with the go test path
// comes first, measured on the same package.
func TestCompiledHonoursRuntimeTestFlagsFromGOFLAGS(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module flags\n\ngo 1.21\n")
	writeFile(t, filepath.Join(dir, "flags_test.go"), "package flags\n\nimport \"testing\"\n\nfunc TestSelected(t *testing.T) {}\n")
	t.Setenv("GOFLAGS", "-skip=TestSelected")

	spec := domain.RunSpec{Package: dir, RunRegex: "^TestSelected$", Count: 1}
	slow, errSlow := (&Exec{}).Run(context.Background(), spec)
	fast, errFast := (&Compiled{Inner: &Exec{}}).Run(context.Background(), spec)
	if (errSlow == nil) != (errFast == nil) {
		t.Fatalf("error class diverged: slow=%v fast=%v", errSlow, errFast)
	}
	if slow.State != fast.State || slow.Status("TestSelected") != fast.Status("TestSelected") {
		t.Errorf("engines disagree under GOFLAGS: slow=%s/%v fast=%s/%v",
			slow.State, slow.Status("TestSelected"), fast.State, fast.Status("TestSelected"))
	}
}

// os.Exit inside a test kills the process; cmd/go synthesizes the failure from
// the exit status. The compiled path must do the same, including the terminal
// count, or the probe reads the run as unfinished and skips the package.
func TestCompiledSynthesizesFailureForOsExit(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module exiter\n\ngo 1.21\n")
	writeFile(t, filepath.Join(dir, "exit_test.go"), `package exiter

import (
	"os"
	"testing"
)

func TestExitZero(t *testing.T) { os.Exit(0) }
`)
	res, err := compiledFixture(t).Run(context.Background(), domain.RunSpec{Package: dir, RunRegex: "^TestExitZero$", Count: 1})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Failed("TestExitZero") || !res.Completed("TestExitZero", 1) {
		t.Fatalf("state=%s status=%v terminal=%d; want a completed failure", res.State, res.Status("TestExitZero"), res.Terminal["TestExitZero"])
	}
}

// GOFLAGS can carry -exec, which runs every test binary through a wrapper (a
// qemu runner, a sandbox, a shim that sets env). The compiled path executes the
// binary directly, so it silently bypasses the wrapper: measured on one
// package, fast mode reported a confirmed env flake where `go test` reports a
// broken test. Parity wins, exactly as it does for the selection flags.
func TestCompiledHonoursExecWrapperFromGOFLAGS(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the wrapper is a shell script")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module wrapped\n\ngo 1.21\n")
	writeFile(t, filepath.Join(dir, "wrapped_test.go"), `package wrapped

import (
	"os"
	"testing"
)

func TestWrapped(t *testing.T) {
	if os.Getenv("GFH_WRAPPED") == "yes" {
		t.Fatal("wrapper present")
	}
}
`)
	wrapper := filepath.Join(t.TempDir(), "wrapper")
	writeFile(t, wrapper, "#!/bin/sh\nGFH_WRAPPED=yes exec \"$@\"\n")
	if err := os.Chmod(wrapper, 0o755); err != nil {
		t.Fatal(err)
	}

	spec := domain.RunSpec{Package: dir, RunRegex: "^TestWrapped$", Count: 1, Timeout: 60 * time.Second}
	for _, spelling := range []string{"-exec=", "--exec="} {
		t.Run(spelling, func(t *testing.T) {
			t.Setenv("GOFLAGS", spelling+wrapper)
			slow, errSlow := (&Exec{}).Run(context.Background(), spec)
			if errSlow != nil {
				t.Fatalf("Exec: %v", errSlow)
			}
			if !slow.Failed("TestWrapped") {
				t.Fatalf("the wrapper never reached the test binary: state=%s status=%v", slow.State, slow.Status("TestWrapped"))
			}
			fast, errFast := (&Compiled{Inner: &Exec{}}).Run(context.Background(), spec)
			if (errSlow == nil) != (errFast == nil) {
				t.Fatalf("error class diverged: slow=%v fast=%v", errSlow, errFast)
			}
			if slow.State != fast.State || slow.Status("TestWrapped") != fast.Status("TestWrapped") {
				t.Errorf("engines disagree under GOFLAGS=%s: slow=%s/%v fast=%s/%v",
					spelling, slow.State, slow.Status("TestWrapped"), fast.State, fast.Status("TestWrapped"))
			}
		})
	}
}

func TestRunnerTimeoutDoesNotCompleteRepeat(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	t.Setenv("GOFLAGS", "")
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module repeatdeadline\n\ngo 1.21\n")
	writeFile(t, filepath.Join(dir, "deadline_test.go"), `package repeatdeadline

import (
	"testing"
	"time"
)

var runs int

func TestSlow(t *testing.T) {
	runs++
	if runs == 2 {
		time.Sleep(time.Minute)
	}
}
`)
	spec := domain.RunSpec{Package: dir, RunRegex: "^TestSlow$", Count: 2, Timeout: time.Second}
	for _, tc := range []struct {
		name   string
		runner Runner
	}{
		{"exec", &Exec{}},
		{"compiled", &Compiled{Inner: &Exec{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := tc.runner.Run(t.Context(), spec)
			if !errors.Is(err, domain.ErrIncomplete) || res == nil || res.State != domain.RunIncomplete ||
				res.Completed("TestSlow", spec.Count) || res.Failed("TestSlow") {
				t.Fatalf("timeout must leave the second round incomplete: result=%+v err=%v", res, err)
			}
		})
	}
}

func TestCompiledCount2CrashPreservesPassingTestAndDiagnostics(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	cases := []struct {
		name      string
		src       string
		crashTest string
		wantDiag  string
	}{
		{
			name:      "panic",
			src:       "package crash\nimport \"testing\"\nfunc TestGood(t *testing.T) {}\nfunc TestCrash(t *testing.T) { panic(\"panic-marker-xyz\") }\n",
			crashTest: "TestCrash",
			wantDiag:  "panic-marker-xyz",
		},
		{
			name:      "os.Exit",
			src:       "package crash\nimport (\"os\"; \"testing\")\nfunc TestGood(t *testing.T) {}\nfunc TestCrash(t *testing.T) { os.Exit(1) }\n",
			crashTest: "TestCrash",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "go.mod"), "module crash\n\ngo 1.24\n")
			writeFile(t, filepath.Join(dir, "crash_test.go"), tc.src)

			spec := domain.RunSpec{Package: dir, Count: 2, Timeout: 60 * time.Second}
			resC, errC := compiledFixture(t).Run(t.Context(), spec)
			if errC != nil {
				t.Fatalf("Compiled Run: %v", errC)
			}
			if !resC.Passed("TestGood") {
				t.Errorf("TestGood status = %v, want PASS (must not be converted to FAIL)", resC.Status("TestGood"))
			}
			if resC.Terminal["TestGood"] != 1 {
				t.Errorf("TestGood terminal = %d, want 1 (must not invent unstarted round 2)", resC.Terminal["TestGood"])
			}
			if !resC.Failed(tc.crashTest) {
				t.Errorf("%s status = %v, want FAIL", tc.crashTest, resC.Status(tc.crashTest))
			}
			if resC.Terminal[tc.crashTest] != 1 {
				t.Errorf("%s terminal = %d, want 1", tc.crashTest, resC.Terminal[tc.crashTest])
			}
			if tc.wantDiag != "" {
				if !strings.Contains(resC.Outcomes[tc.crashTest].Output, tc.wantDiag) {
					t.Errorf("%s output missing panic diagnostic %q: %q", tc.crashTest, tc.wantDiag, resC.Outcomes[tc.crashTest].Output)
				}
				if strings.Contains(resC.Outcomes["TestGood"].Output, tc.wantDiag) {
					t.Errorf("TestGood output must not receive %s stderr diagnostic: %q", tc.crashTest, resC.Outcomes["TestGood"].Output)
				}
			}
		})
	}
}

func TestCompiledSpecEnvGOFLAGSParity(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module envflags\n\ngo 1.24\n")
	writeFile(t, filepath.Join(dir, "env_test.go"), "package envflags\nimport \"testing\"\nfunc TestOK(t *testing.T) {}\nfunc TestCrash(t *testing.T) { t.Fatal(\"should be skipped\") }\n")

	spec := domain.RunSpec{Package: dir, Count: 1, Env: []string{"GOFLAGS=-skip=TestCrash"}, Timeout: 60 * time.Second}
	slow, errSlow := (&Exec{}).Run(t.Context(), spec)
	fast, errFast := (&Compiled{Inner: &Exec{}}).Run(t.Context(), spec)
	if errSlow != nil || errFast != nil {
		t.Fatalf("slow=%v fast=%v", errSlow, errFast)
	}
	if slow.State != fast.State || slow.Status("TestOK") != fast.Status("TestOK") || slow.Failed("TestCrash") != fast.Failed("TestCrash") {
		t.Fatalf("parity mismatch: slow=%+v fast=%+v", slow.Outcomes, fast.Outcomes)
	}
}

func TestCompiledFallbackWhenBinCacheUnavailable(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	if runtime.GOOS == "windows" {
		t.Skip("POSIX chmod 0500 read-only home test")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module cachefb\n\ngo 1.24\n")
	writeFile(t, filepath.Join(dir, "ok_test.go"), "package cachefb\nimport \"testing\"\nfunc TestOK(t *testing.T) {}\n")

	// Preserve writable GOCACHE/GOPATH while making UserCacheDir unwritable.
	if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
		t.Setenv("GOCACHE", strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command("go", "env", "GOPATH").Output(); err == nil {
		t.Setenv("GOPATH", strings.TrimSpace(string(out)))
	}
	ro := t.TempDir()
	if err := os.Chmod(ro, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(ro, 0o700) }()
	t.Setenv("HOME", ro)
	t.Setenv("XDG_CACHE_HOME", ro)

	spec := domain.RunSpec{Package: dir, Count: 1, Timeout: 60 * time.Second}
	res, err := (&Compiled{Inner: &Exec{}}).Run(t.Context(), spec)
	if err != nil {
		t.Fatalf("Compiled must fall back to Exec when cache dir is unavailable, got: %v", err)
	}
	if !res.Passed("TestOK") {
		t.Fatalf("TestOK = %v, want PASS", res.Status("TestOK"))
	}

	// Cancellation must still be preserved (never masked by fallback).
	cctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (&Compiled{Inner: &Exec{}}).Run(cctx, spec); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v, want context.Canceled", err)
	}
}

func TestCompiledDiscoverSeedsImportPathCache(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test -json -list")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module seedcache\n\ngo 1.24\n")
	writeFile(t, filepath.Join(dir, "ok_test.go"), "package seedcache\nimport \"testing\"\nfunc TestOK(t *testing.T) {}\n")

	c := &Compiled{Inner: &Exec{}}
	tests, err := c.Discover(t.Context(), dir+string(filepath.Separator)+".")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(tests) != 1 || tests[0].Package != "seedcache" {
		t.Fatalf("Discover = %+v, want single test in seedcache", tests)
	}
	// Replace Inner.GoBin with a non-existent binary so any go list -f fallback fails loudly.
	c.Inner = &Exec{GoBin: filepath.Join(dir, "no-such-go")}
	ip, err := c.importPath(t.Context(), dir)
	if err != nil {
		t.Fatalf("importPath after Discover should hit cache, got error: %v", err)
	}
	if ip != "seedcache" {
		t.Fatalf("importPath = %q, want seedcache", ip)
	}
}

func countTestCStub(t *testing.T, dir string) (goBin, countFile string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell stub")
	}
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go not on PATH: %v", err)
	}
	countFile = filepath.Join(dir, "test_c_count")
	goBin = filepath.Join(dir, "go-stub")
	script := "#!/bin/sh\nif [ \"$1\" = \"test\" ] && [ \"$2\" = \"-c\" ]; then printf 'x\\n' >> \"$GFH_COUNT_FILE\"; fi\nexec \"$GFH_REAL_GO\" \"$@\"\n"
	if err := os.WriteFile(goBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GFH_REAL_GO", realGo)
	t.Setenv("GFH_COUNT_FILE", countFile)
	return goBin, countFile
}

func TestCompiledReuseBinaries(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test -c")
	}

	// Default runner (ReuseBinaries: false) must see source mutations.
	t.Run("default_sees_source_mutation", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "go.mod"), "module mut\n\ngo 1.24\n")
		writeFile(t, filepath.Join(dir, "a_test.go"), "package mut\nimport \"testing\"\nfunc TestX(t *testing.T) {}\n")
		c := &Compiled{Inner: &Exec{}}
		spec := domain.RunSpec{Package: dir, Count: 1, Timeout: 30 * time.Second}
		res1, err := c.Run(t.Context(), spec)
		if err != nil || !res1.Passed("TestX") {
			t.Fatalf("first run: %v %v", err, res1.Status("TestX"))
		}
		writeFile(t, filepath.Join(dir, "a_test.go"), "package mut\nimport \"testing\"\nfunc TestX(t *testing.T) { t.Fatal(\"changed\") }\n")
		res2, err := c.Run(t.Context(), spec)
		if err != nil || !res2.Failed("TestX") {
			t.Fatalf("default runner missed source mutation: err=%v status=%v", err, res2.Status("TestX"))
		}
	})

	// Opt-in reuses binary across runs of same (pkg, tags), isolates distinct
	// pkg/tags, detects replacement, supports FreshRuns, and cleans up on Close.
	t.Run("opt_in_build_count_isolation_replacement_cleanup", func(t *testing.T) {
		stubDir := t.TempDir()
		goBin, countFile := countTestCStub(t, stubDir)
		dirA := t.TempDir()
		dirB := t.TempDir()
		writeFile(t, filepath.Join(dirA, "go.mod"), "module pkga\n\ngo 1.24\n")
		writeFile(t, filepath.Join(dirA, "a_test.go"), "//go:build !alt\npackage pkga\nimport (\"os\"; \"testing\")\nfunc TestX(t *testing.T) { if p := os.Getenv(\"MARKER\"); p != \"\" { _ = os.WriteFile(p, []byte(\"1\"), 0o644) } }\n")
		writeFile(t, filepath.Join(dirA, "b_test.go"), "//go:build alt\npackage pkga\nimport \"testing\"\nfunc TestX(t *testing.T) { t.Fatal(\"alt\") }\n")
		writeFile(t, filepath.Join(dirB, "go.mod"), "module pkgb\n\ngo 1.24\n")
		writeFile(t, filepath.Join(dirB, "b_test.go"), "package pkgb\nimport \"testing\"\nfunc TestY(t *testing.T) {}\n")

		c := &Compiled{Inner: &Exec{GoBin: goBin}, ReuseBinaries: true}
		cached := NewCache(c, 0)
		specA := domain.RunSpec{Package: dirA, Count: 1, Timeout: 30 * time.Second}
		for range 3 {
			res, err := c.Run(t.Context(), specA)
			if err != nil || !res.Passed("TestX") {
				t.Fatalf("specA run failed: %v %v", err, res.Status("TestX"))
			}
		}
		if got := countLines(t, countFile); got != 1 {
			t.Fatalf("test -c count after 3 identical runs = %d, want 1", got)
		}

		// FreshRuns bypasses outer Cache and executes the real binary.
		marker := filepath.Join(stubDir, "ran")
		t.Setenv("MARKER", marker)
		if _, err := cached.Run(domain.FreshRuns(t.Context()), specA); err != nil {
			t.Fatalf("FreshRuns run: %v", err)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("FreshRuns did not execute the real binary: %v", err)
		}
		if got := countLines(t, countFile); got != 1 {
			t.Fatalf("FreshRuns unexpectedly rebuilt: count=%d, want 1", got)
		}

		// Different tags and different package each trigger their own build.
		resAlt, err := c.Run(t.Context(), domain.RunSpec{Package: dirA, Tags: []string{"alt"}, Count: 1, Timeout: 30 * time.Second})
		if err != nil || !resAlt.Failed("TestX") {
			t.Fatalf("alt tag run: err=%v status=%v", err, resAlt.Status("TestX"))
		}
		resB, err := c.Run(t.Context(), domain.RunSpec{Package: dirB, Count: 1, Timeout: 30 * time.Second})
		if err != nil || !resB.Passed("TestY") {
			t.Fatalf("dirB run: err=%v status=%v", err, resB.Status("TestY"))
		}
		if got := countLines(t, countFile); got != 3 {
			t.Fatalf("test -c count with alt tag + dirB = %d, want 3", got)
		}

		// Replacing the cached binary with another compiled binary invalidates
		// os.SameFile and triggers a rebuild (never executes the wrong binary).
		binA, err := c.binPath(dirA, nil)
		if err != nil {
			t.Fatal(err)
		}
		binB, err := c.binPath(dirB, nil)
		if err != nil {
			t.Fatal(err)
		}
		dataB, err := os.ReadFile(binB)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(binA); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(binA, dataB, 0o700); err != nil {
			t.Fatal(err)
		}
		if res, err := c.Run(t.Context(), specA); err != nil || !res.Passed("TestX") {
			t.Fatalf("run after external binary replacement: %v %+v", err, res)
		}
		if got := countLines(t, countFile); got != 4 {
			t.Fatalf("binary replacement did not trigger rebuild: count=%d, want 4", got)
		}

		// Concurrent workers succeed cleanly.
		var wg sync.WaitGroup
		errs := make(chan error, 4)
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := c.Run(t.Context(), specA); err != nil {
					errs <- err
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("concurrent run error: %v", err)
		}

		// Cancellation preserves context error, and Close removes private temp dir.
		cctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := c.Run(cctx, specA); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled err = %v, want context.Canceled", err)
		}
		binDir := c.binDir
		if err := c.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if _, err := os.Stat(binDir); !os.IsNotExist(err) {
			t.Fatalf("Close did not remove private bin dir %s: %v", binDir, err)
		}
	})

	// Build failure is never cached; fixing the error succeeds and then reuses.
	t.Run("build_failure_recovery", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "go.mod"), "module bfr\n\ngo 1.24\n")
		writeFile(t, filepath.Join(dir, "a_test.go"), "package bfr\nfunc TestBroken( {\n")
		c := &Compiled{Inner: &Exec{}, ReuseBinaries: true}
		defer func() { _ = c.Close() }()
		spec := domain.RunSpec{Package: dir, Count: 1, Timeout: 30 * time.Second}
		res1, err := c.Run(t.Context(), spec)
		if err != nil || !res1.BuildFailed {
			t.Fatalf("expected BuildFailed, got err=%v buildFailed=%v", err, res1.BuildFailed)
		}
		writeFile(t, filepath.Join(dir, "a_test.go"), "package bfr\nimport \"testing\"\nfunc TestOK(t *testing.T) {}\n")
		res2, err := c.Run(t.Context(), spec)
		if err != nil || !res2.Passed("TestOK") {
			t.Fatalf("recovery after build failure: err=%v status=%v", err, res2.Status("TestOK"))
		}
	})

	// Fallbacks (Source, Race, Env, GOFLAGS) still delegate to Exec.
	t.Run("fallbacks_delegate_to_exec", func(t *testing.T) {
		stubDir := t.TempDir()
		goBin, countFile := countTestCStub(t, stubDir)
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "go.mod"), "module fb\n\ngo 1.24\n")
		writeFile(t, filepath.Join(dir, "a_test.go"), "package fb\nimport \"testing\"\nfunc TestOK(t *testing.T) {}\n")
		c := &Compiled{Inner: &Exec{GoBin: goBin}, ReuseBinaries: true}
		defer func() { _ = c.Close() }()
		for _, spec := range []domain.RunSpec{
			{Package: dir, Source: "package fb\n", Count: 1, Timeout: 30 * time.Second},
			{Package: dir, Race: true, Count: 1, Timeout: 30 * time.Second},
			{Package: dir, Env: []string{"FOO=1"}, Count: 1, Timeout: 30 * time.Second},
		} {
			_, _ = c.Run(t.Context(), spec)
		}
		// Non-empty GOFLAGS also delegates to Exec.
		t.Setenv("GOFLAGS", "-skip=TestNone")
		cGF := &Compiled{Inner: &Exec{GoBin: goBin}, ReuseBinaries: true}
		defer func() { _ = cGF.Close() }()
		_, _ = cGF.Run(t.Context(), domain.RunSpec{Package: dir, Count: 1, Timeout: 30 * time.Second})
		if got := countLines(t, countFile); got != 0 {
			t.Fatalf("fallbacks must not invoke go test -c, got %d", got)
		}
	})
}
