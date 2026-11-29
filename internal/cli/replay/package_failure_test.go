package clireplay

// P2-7 end to end with a REAL `go test -json` log: TestMain exits non-zero
// while the only named test passes. Before the fix the CLI answered "the log has
// no failing tests" with exit 3 — a CI artifact carrying a real failure was
// rejected as empty. Now the package verdict is exit 7 and it says why.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/clitest"
	"github.com/emrelab/go-flake-hunter/internal/domain"
)

func TestReproFromJSONReportsTestMainPackageFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go not on PATH: %v", err)
	}
	fixtures := map[string]string{
		"exit": `package packageonly

import (
	"os"
	"testing"
)

func TestPass(t *testing.T) {}

func TestMain(m *testing.M) {
	m.Run()
	os.Exit(19)
}
	`,
		"panic": `package packageonly

import "testing"

func TestPass(t *testing.T) {}

func TestMain(m *testing.M) {
	m.Run()
	panic("TestMain panic")
}
`,
		"goexit": `package packageonly

import (
	"runtime"
	"testing"
)

func TestPass(t *testing.T) {}

func TestMain(m *testing.M) {
	m.Run()
	runtime.Goexit()
}
`,
	}
	for name, fixture := range fixtures {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module audit.local/packageonly\n\ngo 1.26\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "case_test.go"), []byte(fixture), 0o644); err != nil {
				t.Fatal(err)
			}

			// Goexit from TestMain leaves the process without a package terminal
			// until the testing alarm fires; a short real timeout makes that shape
			// deterministic without holding the suite for Go's 10 minute default.
			cmd := exec.Command(goBin, "test", "-json", "-count=1", "-timeout=2s", "./...")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOFLAGS=")
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Run(); err == nil {
				t.Fatalf("the fixture must fail the package: %s", stderr.String())
			}
			if !bytes.Contains(stdout.Bytes(), []byte(`"Action":"fail"`)) {
				t.Fatalf("the real log does not record a failure:\n%s", stdout.String())
			}
			logFile := filepath.Join(t.TempDir(), "go-test.json")
			if err := os.WriteFile(logFile, stdout.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}

			code, out, errOut := clitest.Run("repro", "--from-json", logFile)
			if code != domain.ExitPackageFailed {
				t.Fatalf("exit = %d, want %d (package failure)\nstdout:\n%s\nstderr:\n%s", code, domain.ExitPackageFailed, out, errOut)
			}
			if !strings.Contains(errOut, "package-level failure") || !strings.Contains(errOut, "audit.local/packageonly") {
				t.Errorf("the verdict must name the package failure: %q", errOut)
			}
			if strings.Contains(errOut, "no failing tests") {
				t.Errorf("a log with a package failure is not empty: %q", errOut)
			}
		})
	}
}

// A genuinely clean log still ends as "nothing to reproduce" (exit 3): the fix
// must not turn every green log into a package failure.
func TestReproFromJSONCleanLogStillExitsNotReproduced(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go not on PATH: %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module audit.local/clean\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "clean_test.go"), []byte("package clean\n\nimport \"testing\"\n\nfunc TestGreen(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(goBin, "test", "-json", "-count=1", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOFLAGS=")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("clean run failed: %v", err)
	}
	logFile := filepath.Join(t.TempDir(), "go-test.json")
	if err := os.WriteFile(logFile, out, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := clitest.Run("repro", "--from-json", logFile); code != domain.ExitNotReproduced {
		t.Fatalf("exit = %d, want %d (%s)", code, domain.ExitNotReproduced, errOut)
	}
}
