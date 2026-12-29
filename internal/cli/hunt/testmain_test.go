package clihunt_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/clitest"
	"github.com/emrelab/go-flake-hunter/internal/domain"
)

// A TestMain that dies before listing tests is a PACKAGE failure, not a build
// failure: the package compiles (go build succeeds) and the test binary runs —
// it just never reaches m.Run. The reference binds exit 6 to "does not build"
// and exit 7 to "a package failed independently of its tests", so reporting the
// build error sent the reader looking for a compiler problem that is not there.
func TestHuntReportsTestMainFailureAsPackageFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	dir := shortPkg(t, map[string]string{"main_test.go": `package audit

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	fmt.Println("[setup failed] deliberate")
	os.Exit(1)
}

func TestX(t *testing.T) {}
`})
	code, out, errOut := clitest.Run("hunt", dir, "-capsule-dir", filepath.Join(t.TempDir(), "capsules"))
	if code != domain.ExitPackageFailed {
		t.Fatalf("code = %d, want %d (exit 6 says the package does not compile, and it does)\nstdout: %s\nstderr: %s",
			code, domain.ExitPackageFailed, out, errOut)
	}
	if !strings.Contains(errOut, "package failed") {
		t.Errorf("stderr does not name a package failure: %q", errOut)
	}
	if strings.Contains(errOut, "build") {
		t.Errorf("stderr still blames the build: %q", errOut)
	}
}

// One sick package must not hide the rest of the checkout: exit 7 is a
// per-package verdict and the scan continues.
func TestHuntKeepsScanningAfterATestMainFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module audit.local/mixed\n\ngo 1.26\n")
	write("bad/main_test.go", `package bad

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	fmt.Println("[setup failed] deliberate")
	os.Exit(1)
}
`)
	write("good/good_test.go", `package good

import "testing"

func TestFine(t *testing.T) {}
`)
	// Run from the fixture root, the way a user would: `./...` is resolved
	// against the process working directory, and `go list` only accepts a
	// pattern inside the module it is invoked in.
	t.Chdir(root)
	code, out, errOut := clitest.Run("hunt", "./...", "-v", "-capsule-dir", filepath.Join(t.TempDir(), "capsules"))
	if code != domain.ExitPackageFailed {
		t.Fatalf("code = %d, want %d\nstdout: %s\nstderr: %s", code, domain.ExitPackageFailed, out, errOut)
	}
	if !strings.Contains(errOut, "bad") {
		t.Errorf("the failed package is not named: %q", errOut)
	}
	// The healthy package was still scanned: its test reached a verdict.
	if !strings.Contains(out, "good:TestFine") {
		t.Errorf("the healthy package was not scanned:\nstdout: %s\nstderr: %s", out, errOut)
	}
}

func TestHuntDiscoveryFailureExitCodesAndJSON(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	cases := []struct {
		name         string
		gomod        string
		src          string
		wantCode     int
		wantPkgState domain.RunState
	}{
		{
			name:         "TestMain panic before m.Run",
			src:          "package audit\nimport \"testing\"\nfunc TestMain(m *testing.M) { panic(\"setup panic\") }\nfunc TestX(t *testing.T) {}\n",
			wantCode:     domain.ExitPackageFailed,
			wantPkgState: domain.RunPackageFailed,
		},
		{
			name:         "TestMain silent os.Exit(1)",
			src:          "package audit\nimport (\"os\"; \"testing\")\nfunc TestMain(m *testing.M) { os.Exit(1) }\nfunc TestX(t *testing.T) {}\n",
			wantCode:     domain.ExitPackageFailed,
			wantPkgState: domain.RunPackageFailed,
		},
		{
			name:         "TestMain prints TestDB before os.Exit(1)",
			src:          "package audit\nimport (\"fmt\"; \"os\"; \"testing\")\nfunc TestMain(m *testing.M) { fmt.Println(\"TestDB setup failed\"); os.Exit(1) }\nfunc TestX(t *testing.T) {}\n",
			wantCode:     domain.ExitPackageFailed,
			wantPkgState: domain.RunPackageFailed,
		},
		{
			name:         "TestMain prints spoofed FAIL setup failed line",
			src:          "package audit\nimport (\"fmt\"; \"os\"; \"testing\")\nfunc TestMain(m *testing.M) { fmt.Println(\"FAIL\\taudit.local/short [setup failed]\"); os.Exit(1) }\nfunc TestX(t *testing.T) {}\n",
			wantCode:     domain.ExitPackageFailed,
			wantPkgState: domain.RunPackageFailed,
		},
		{
			name:         "missing local module dependency",
			gomod:        "module audit.local/p\n\ngo 1.24\n\nrequire example.invalid/missing v0.0.0\n\nreplace example.invalid/missing => ./missing\n",
			src:          "package audit\nimport (_ \"example.invalid/missing\"; \"testing\")\nfunc TestX(t *testing.T) {}\n",
			wantCode:     domain.ExitBuildFailed,
			wantPkgState: domain.RunBuildFailed,
		},
		{
			name:         "compile failure",
			src:          "package audit\nimport \"testing\"\nfunc TestX(t *testing.T) { undefinedSymbol() }\n",
			wantCode:     domain.ExitBuildFailed,
			wantPkgState: domain.RunBuildFailed,
		},
		{
			name:     "benchmark-only package",
			src:      "package audit\nimport \"testing\"\nfunc BenchmarkX(b *testing.B) {}\n",
			wantCode: domain.ExitOK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"main_test.go": tc.src}
			if tc.gomod != "" {
				files["go.mod"] = tc.gomod
			}
			dir := shortPkg(t, files)
			code, out, errOut := clitest.Run("hunt", "--format", "json", dir, "-capsule-dir", filepath.Join(t.TempDir(), "capsules"))
			if code != tc.wantCode {
				t.Fatalf("code = %d, want %d\nstdout: %s\nstderr: %s", code, tc.wantCode, out, errOut)
			}
			doc := decodeRun(t, out)
			if tc.wantPkgState == "" {
				if len(doc.Packages) != 0 {
					t.Errorf("JSON packages = %+v, want empty", doc.Packages)
				}
				return
			}
			if len(doc.Packages) != 1 || doc.Packages[0].Status != string(tc.wantPkgState) || doc.Packages[0].Package == "" {
				t.Errorf("JSON packages = %+v, want single %q entry with package name", doc.Packages, tc.wantPkgState)
			}
		})
	}
}

func TestHuntKeepsScanningAfterRealTestMainFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module audit.local/mixedreal\n\ngo 1.24\n")
	write("bad/main_test.go", "package bad\nimport (\"os\"; \"testing\")\nfunc TestMain(m *testing.M) { os.Exit(1) }\nfunc TestBad(t *testing.T) {}\n")
	write("good/good_test.go", "package good\nimport \"testing\"\nfunc TestFine(t *testing.T) {}\n")

	t.Chdir(root)
	code, out, errOut := clitest.Run("hunt", "--jobs", "1", "--format", "json", "./...", "-capsule-dir", filepath.Join(t.TempDir(), "capsules"))
	if code != domain.ExitPackageFailed {
		t.Fatalf("code = %d, want %d\nstdout: %s\nstderr: %s", code, domain.ExitPackageFailed, out, errOut)
	}
	doc := decodeRun(t, out)
	if doc.Runs == 0 {
		t.Errorf("healthy sibling package was not scanned (runs = 0)\nstdout: %s\nstderr: %s", out, errOut)
	}
	if len(doc.Packages) != 1 || doc.Packages[0].Status != string(domain.RunPackageFailed) || !strings.Contains(doc.Packages[0].Package, "bad") {
		t.Errorf("JSON packages = %+v, want single package-failed entry for bad", doc.Packages)
	}
}

func TestHuntValidTestMainTestFuncIsNotSkipped(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	dir := shortPkg(t, map[string]string{
		"main_test.go": "package audit\nimport \"testing\"\nfunc TestMain(t *testing.T) { t.Fatal(\"failure\") }\n",
	})
	code, out, errOut := clitest.Run("hunt", "--fail-on-flake", "--format", "json", dir, "-capsule-dir", filepath.Join(t.TempDir(), "capsules"))
	if code != domain.ExitFlakeFound {
		t.Fatalf("code = %d, want %d\nstdout: %s\nstderr: %s", code, domain.ExitFlakeFound, out, errOut)
	}
	doc := decodeRun(t, out)
	if len(doc.Packages) != 1 || doc.Packages[0].Test != "TestMain" || doc.Packages[0].Status != string(domain.RunBroken) {
		t.Errorf("JSON packages = %+v, want TestMain broken", doc.Packages)
	}
}
