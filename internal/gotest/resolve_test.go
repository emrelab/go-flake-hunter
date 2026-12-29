package gotest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

// The map is the trust boundary between a recorded package name and a
// directory: everything outside the roots must be absent from it.
func TestResolveImportDirsBindsPathsToRoots(t *testing.T) {
	root := t.TempDir()
	writeNested(t, filepath.Join(root, "go.mod"), "module example.com/rooted\n\ngo 1.24\n")
	writeNested(t, filepath.Join(root, "a", "a.go"), "package a\n")
	writeNested(t, filepath.Join(root, "b", "b.go"), "package b\n")
	// A nested module is a separate checkout: ./... must not descend into it.
	writeNested(t, filepath.Join(root, "b", "nested", "go.mod"), "module example.com/nested\n\ngo 1.24\n")
	writeNested(t, filepath.Join(root, "b", "nested", "n.go"), "package nested\n")

	dirs, err := ResolveImportDirs(context.Background(), []string{root})
	if err != nil {
		t.Fatalf("ResolveImportDirs: %v", err)
	}

	if got, want := dirs["example.com/rooted/a"], filepath.Join(root, "a"); got != want {
		t.Errorf("a -> %q, want %q", got, want)
	}
	if got, want := dirs["example.com/rooted/b"], filepath.Join(root, "b"); got != want {
		t.Errorf("b -> %q, want %q", got, want)
	}
	// The nested module is absent, so a capsule naming it cannot reach it.
	if dir, ok := dirs["example.com/nested"]; ok {
		t.Errorf("nested module resolved to %q; a nested module is not part of the root checkout", dir)
	}
	if _, ok := dirs["example.com/outside"]; ok {
		t.Error("unrelated import path resolved; the map must only contain packages under the roots")
	}
}

func TestResolveImportDirsUnlistsOutsideModule(t *testing.T) {
	// No go.mod: `go list ./...` fails, and that must be a usage error rather
	// than an empty map that reads as "no packages".
	if _, err := ResolveImportDirs(context.Background(), []string{t.TempDir()}); err == nil {
		t.Fatal("a directory outside any module must not resolve to an empty map")
	}
}

// writeNested creates the parent directories too: the fixtures below live in
// package subdirectories that do not exist yet.
func writeNested(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, content)
}

// A TestMain that exits non-zero even for -test.list still prints the list.
// Reporting that as a build failure skipped the package entirely (measured:
// exit 6 "could not be listed" on a package that tests fine).
func TestDiscoverListsThroughNonZeroTestMain(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module tm\n\ngo 1.21\n")
	writeFile(t, filepath.Join(dir, "tm_test.go"), `package tm

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	if code != 0 {
		os.Exit(code)
	}
	os.Exit(7)
}

func TestOK(t *testing.T) {}
`)
	tests, err := (&Exec{}).Discover(context.Background(), dir)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(tests) != 1 || tests[0].Name != "TestOK" {
		t.Fatalf("tests = %v, want [TestOK]", tests)
	}
}

func TestDiscoverFailureClassification(t *testing.T) {
	cases := []struct {
		name    string
		gomod   string
		src     string
		wantErr error
	}{
		{
			name:    "TestMain panic before m.Run",
			src:     "package p\nimport \"testing\"\nfunc TestMain(m *testing.M) { panic(\"setup panic\") }\nfunc TestA(t *testing.T) {}\n",
			wantErr: domain.ErrPackageFailed,
		},
		{
			name:    "TestMain silent os.Exit(1)",
			src:     "package p\nimport (\"os\"; \"testing\")\nfunc TestMain(m *testing.M) { os.Exit(1) }\nfunc TestA(t *testing.T) {}\n",
			wantErr: domain.ErrPackageFailed,
		},
		{
			name:    "TestMain prints TestDB before os.Exit(1)",
			src:     "package p\nimport (\"fmt\"; \"os\"; \"testing\")\nfunc TestMain(m *testing.M) { fmt.Println(\"TestDB setup failed\"); os.Exit(1) }\nfunc TestA(t *testing.T) {}\n",
			wantErr: domain.ErrPackageFailed,
		},
		{
			name:    "TestMain prints spoofed FAIL setup failed line",
			src:     "package p\nimport (\"fmt\"; \"os\"; \"testing\")\nfunc TestMain(m *testing.M) { fmt.Println(\"FAIL\\tp [setup failed]\"); os.Exit(1) }\nfunc TestA(t *testing.T) {}\n",
			wantErr: domain.ErrPackageFailed,
		},
		{
			name:    "missing local module dependency",
			gomod:   "module p\n\ngo 1.24\n\nrequire example.invalid/missing v0.0.0\n\nreplace example.invalid/missing => ./missing\n",
			src:     "package p\nimport (_ \"example.invalid/missing\"; \"testing\")\nfunc TestA(t *testing.T) {}\n",
			wantErr: domain.ErrBuildFailed,
		},
		{
			name:    "compile failure",
			src:     "package p\nimport \"testing\"\nfunc TestA(t *testing.T) { undefinedSymbol() }\n",
			wantErr: domain.ErrBuildFailed,
		},
		{
			name:    "benchmark-only package",
			src:     "package p\nimport \"testing\"\nfunc BenchmarkA(b *testing.B) {}\n",
			wantErr: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			gomod := tc.gomod
			if gomod == "" {
				gomod = "module p\n\ngo 1.24\n"
			}
			writeFile(t, filepath.Join(dir, "go.mod"), gomod)
			writeFile(t, filepath.Join(dir, "p_test.go"), tc.src)

			tests, err := (&Exec{}).Discover(context.Background(), dir)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("Discover error = %v, want nil", err)
				}
				if len(tests) != 0 {
					t.Fatalf("tests = %v, want empty", tests)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Discover err = %v (exit %d), want %v (exit %d); tests=%v",
					err, domain.ExitCode(err), tc.wantErr, domain.ExitCode(tc.wantErr), tests)
			}
		})
	}
}

func TestDiscoverValidTestMainTestFunc(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module p\n\ngo 1.24\n")
	writeFile(t, filepath.Join(dir, "p_test.go"), "package p\nimport \"testing\"\nfunc TestMain(t *testing.T) { t.Fatal(\"boom\") }\n")
	tests, err := (&Exec{}).Discover(context.Background(), dir)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(tests) != 1 || tests[0].Name != "TestMain" {
		t.Fatalf("tests = %v, want [TestMain]", tests)
	}
}

func TestParseDiscoverJSON(t *testing.T) {
	cases := []struct {
		name        string
		input       string
		wantNames   []string
		wantBuild   bool
		wantParseOk bool
	}{
		{
			name:        "valid tests including TestMain",
			input:       "{\"Action\":\"start\",\"Package\":\"ex/p\"}\n{\"Action\":\"output\",\"Package\":\"ex/p\",\"Output\":\"TestMain\\n\"}\n{\"Action\":\"output\",\"Package\":\"ex/p\",\"Output\":\"TestA\\n\"}\n{\"Action\":\"pass\",\"Package\":\"ex/p\"}\n",
			wantNames:   []string{"TestMain", "TestA"},
			wantParseOk: true,
		},
		{
			name:        "spoofed setup failed output is not build failure",
			input:       "{\"Action\":\"start\",\"Package\":\"ex/p\"}\n{\"Action\":\"output\",\"Package\":\"ex/p\",\"Output\":\"FAIL\\tex/p [setup failed]\\n\"}\n{\"Action\":\"fail\",\"Package\":\"ex/p\"}\n",
			wantBuild:   false,
			wantParseOk: true,
		},
		{
			name:        "structured build-fail event",
			input:       "{\"Action\":\"build-fail\",\"ImportPath\":\"ex/p\"}\n{\"Action\":\"fail\",\"Package\":\"ex/p\",\"FailedBuild\":\"ex/p\"}\n",
			wantBuild:   true,
			wantParseOk: true,
		},
		{
			name:        "truncated JSON record",
			input:       "{\"Action\":\"start\",\"Package\":\"ex/p\"}\n{\"Action\":\"output\",\"Out",
			wantParseOk: false,
		},
		{
			name:        "start only without terminal",
			input:       "{\"Action\":\"start\",\"Package\":\"ex/p\"}\n",
			wantParseOk: false,
		},
		{
			name:        "start and output without terminal",
			input:       "{\"Action\":\"start\",\"Package\":\"ex/p\"}\n{\"Action\":\"output\",\"Package\":\"ex/p\",\"Output\":\"TestA\\n\"}\n",
			wantParseOk: false,
		},
		{
			name:        "skip terminal event is valid",
			input:       "{\"Action\":\"start\",\"Package\":\"ex/p\"}\n{\"Action\":\"skip\",\"Package\":\"ex/p\"}\n",
			wantParseOk: true,
		},
		{
			name:        "empty stream",
			input:       "",
			wantParseOk: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseDiscoverJSON([]byte(tc.input))
			if tc.wantParseOk && err != nil {
				t.Fatalf("parseDiscoverJSON err = %v, want nil", err)
			}
			if !tc.wantParseOk && err == nil {
				t.Fatalf("parseDiscoverJSON err = nil, want error (got %+v)", got)
			}
			if !tc.wantParseOk {
				if tc.name == "truncated JSON record" && !got.sawJSON {
					t.Errorf("sawJSON = false after valid start line, want true so exit 1 stays incomplete")
				}
				return
			}
			if got.buildFailed != tc.wantBuild {
				t.Errorf("buildFailed = %v, want %v", got.buildFailed, tc.wantBuild)
			}
			if len(got.names) != len(tc.wantNames) {
				t.Fatalf("names = %v, want %v", got.names, tc.wantNames)
			}
			for i := range tc.wantNames {
				if got.names[i] != tc.wantNames[i] {
					t.Errorf("names[%d] = %q, want %q", i, got.names[i], tc.wantNames[i])
				}
			}
		})
	}
}
