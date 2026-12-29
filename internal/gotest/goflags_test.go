package gotest

// P2-2 and P2-6 regressions (Codex final audit).
//
// P2-2: `go env GOFLAGS` output must be parsed the way the go command parses
// it (cmd/internal/quoted.Split), not with strings.Fields. A quoted whole-token
// form like '-exec=<shim>' is accepted by go and was invisible to the old
// check, so the fast runner executed the binary directly and skipped a wrapper
// that sets an env var — the audit measured a false confirmed env capsule where
// `go test` reports a failing test.
//
// P2-6: the discovery call used context.Background(); a cancelled parent could
// not stop it, and its result (including a failure) was cached for the process.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

func TestSplitGOFLAGSMirrorsTheGoCommand(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want []string
	}{
		{"empty", "", nil},
		{"plain", "-exec=/shim", []string{"-exec=/shim"}},
		{"double dash", "--exec=/shim", []string{"--exec=/shim"}},
		{"single quoted token", "'-exec=/shim'", []string{"-exec=/shim"}},
		{"double quoted token", `"-exec=/shim"`, []string{"-exec=/shim"}},
		{"quoted with spaces", "'-exec=/dir with space/shim'", []string{"-exec=/dir with space/shim"}},
		{"quoted after another flag", "-trimpath '-exec=/a b'", []string{"-trimpath", "-exec=/a b"}},
		// cmd/go splits this form into two fields and then rejects the second
		// one as a non-flag; the parser must not "repair" it into one.
		{"quote inside a field", "-exec='a b'", []string{"-exec='a", "b'"}},
		{"tabs and newlines", "-trimpath\t-mod=mod\n-v", []string{"-trimpath", "-mod=mod", "-v"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := splitGOFLAGS(tc.in)
			if err != nil {
				t.Fatalf("splitGOFLAGS(%q) = %v", tc.in, err)
			}
			if strings.Join(got, "\x00") != strings.Join(tc.want, "\x00") {
				t.Fatalf("splitGOFLAGS(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	if _, err := splitGOFLAGS("'-exec=/shim"); err == nil {
		t.Fatal("an unterminated quote must be reported, not guessed at")
	}
	if _, err := splitGOFLAGS(`"-exec=/shim`); err == nil {
		t.Fatal("an unterminated double quote must be reported")
	}
}

// goBinStub writes a `go` stand-in: `env` is answered from the environment (and
// can block or fail), everything else is proxied to the real go so the compiled
// path still builds and runs.
func goBinStub(t *testing.T, dir string) string {
	t.Helper()
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go not on PATH: %v", err)
	}
	path := filepath.Join(dir, "go")
	script := `#!/bin/sh
if [ "$1" = "env" ]; then
  if [ -n "$STUB_CALLS" ]; then printf 'call\n' >> "$STUB_CALLS"; fi
  if [ -n "$STUB_STARTED" ]; then : > "$STUB_STARTED"; fi
  if [ -n "$STUB_BLOCK" ] && [ ! -f "$STUB_RELEASE" ]; then exec sleep 300; fi
  if [ -n "$STUB_DELAY" ]; then sleep "$STUB_DELAY"; fi
  if [ -n "$STUB_FAIL_ONCE" ] && [ ! -f "$STUB_FAIL_ONCE_DONE" ]; then
    : > "$STUB_FAIL_ONCE_DONE"
    exit 1
  fi
  printf '%s\n' "$STUB_GOFLAGS"
  exit 0
fi
exec "$STUB_REAL_GO" "$@"
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUB_REAL_GO", realGo)
	return path
}

// waitForFile is a barrier, not a sleep-based guess: the child creates the file
// as its first action, so the wait ends as soon as the discovery command is
// running.
func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("the go env stub never started (%s)", path)
}

// A cancelled parent must reach the discovery call: the run returns
// context.Canceled promptly instead of waiting for `go env` to finish, and the
// cancelled read is not memoized — the next call reads again.
func TestCompiledGOFLAGSDiscoveryHonoursCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stub is a shell script")
	}
	dir := t.TempDir()
	bin := goBinStub(t, dir)
	started := filepath.Join(dir, "started")
	release := filepath.Join(dir, "release")
	calls := filepath.Join(dir, "calls")
	t.Setenv("STUB_STARTED", started)
	t.Setenv("STUB_BLOCK", "1")
	t.Setenv("STUB_RELEASE", release)
	t.Setenv("STUB_CALLS", calls)
	t.Setenv("STUB_GOFLAGS", "-trimpath")

	writeFile(t, filepath.Join(dir, "go.mod"), "module cancelled\n\ngo 1.21\n")
	writeFile(t, filepath.Join(dir, "c_test.go"), "package cancelled\n\nimport \"testing\"\n\nfunc TestGreen(t *testing.T) {}\n")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	compiled := &Compiled{Inner: &Exec{GoBin: bin}}
	errc := make(chan error, 1)
	go func() {
		_, err := compiled.Run(ctx, domain.RunSpec{Package: dir, RunRegex: "^TestGreen$", Count: 1})
		errc <- err
	}()
	waitForFile(t, started)
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run error = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancellation did not reach the GOFLAGS discovery")
	}

	// The failed read must not be cached: with the stub released, the same
	// Compiled instance reads GOFLAGS again and completes normally.
	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := compiled.Run(context.Background(), domain.RunSpec{Package: dir, RunRegex: "^TestGreen$", Count: 1})
	if err != nil {
		t.Fatalf("retry after cancellation: %v", err)
	}
	if !res.Passed("TestGreen") {
		t.Fatalf("retry state=%s status=%v, want a pass", res.State, res.Status("TestGreen"))
	}
	if n := countLines(t, calls); n < 2 {
		t.Fatalf("go env was called %d time(s); a cancelled read must not be cached", n)
	}
}

// A deadline is reported as a deadline, not as a plain cancellation, and is
// likewise not cached.
func TestCompiledGOFLAGSDiscoveryHonoursTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stub is a shell script")
	}
	dir := t.TempDir()
	bin := goBinStub(t, dir)
	started := filepath.Join(dir, "started")
	t.Setenv("STUB_STARTED", started)
	t.Setenv("STUB_BLOCK", "1")
	t.Setenv("STUB_RELEASE", filepath.Join(dir, "never"))
	t.Setenv("STUB_GOFLAGS", "-trimpath")

	writeFile(t, filepath.Join(dir, "go.mod"), "module timedout\n\ngo 1.21\n")
	writeFile(t, filepath.Join(dir, "t_test.go"), "package timedout\n\nimport \"testing\"\n\nfunc TestGreen(t *testing.T) {}\n")

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := (&Compiled{Inner: &Exec{GoBin: bin}}).Run(ctx, domain.RunSpec{Package: dir, RunRegex: "^TestGreen$", Count: 1})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run error = %v, want context.DeadlineExceeded", err)
	}
}

// Waiting for another caller's discovery must not disable this caller's own
// deadline. The in-flight command belongs to the leader; waiters can leave
// independently without poisoning the eventual successful cache entry.
func TestCompiledGOFLAGSConcurrentWaiterHonoursTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stub is a shell script")
	}
	dir := t.TempDir()
	bin := goBinStub(t, dir)
	started := filepath.Join(dir, "started")
	t.Setenv("STUB_STARTED", started)
	t.Setenv("STUB_BLOCK", "1")
	t.Setenv("STUB_RELEASE", filepath.Join(dir, "never"))
	t.Setenv("STUB_GOFLAGS", "-trimpath")

	compiled := &Compiled{Inner: &Exec{GoBin: bin}}
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	defer cancelLeader()
	leaderErr := make(chan error, 1)
	go func() {
		_, _, err := compiled.effectiveGOFLAGS(leaderCtx)
		leaderErr <- err
	}()
	waitForFile(t, started)

	waiterCtx, cancelWaiter := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelWaiter()
	waiterErr := make(chan error, 1)
	go func() {
		_, _, err := compiled.effectiveGOFLAGS(waiterCtx)
		waiterErr <- err
	}()
	select {
	case err := <-waiterErr:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("waiting caller error = %v, want context.DeadlineExceeded", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiting caller ignored its deadline behind the discovery lock")
	}

	cancelLeader()
	select {
	case err := <-leaderErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("leader error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader discovery did not stop after cancellation")
	}
}

func TestCompiledGOFLAGSConcurrentDiscoveryIsShared(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stub is a shell script")
	}
	dir := t.TempDir()
	bin := goBinStub(t, dir)
	calls := filepath.Join(dir, "calls")
	t.Setenv("STUB_CALLS", calls)
	t.Setenv("STUB_DELAY", "0.2")
	t.Setenv("STUB_GOFLAGS", "-trimpath")

	compiled := &Compiled{Inner: &Exec{GoBin: bin}}
	start := make(chan struct{})
	errs := make(chan error, 12)
	for range 12 {
		go func() {
			<-start
			value, known, err := compiled.effectiveGOFLAGS(context.Background())
			if err == nil && (!known || value != "-trimpath") {
				err = errors.New("discovery returned the wrong cached value")
			}
			errs <- err
		}()
	}
	close(start)
	for range 12 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if got := countLines(t, calls); got != 1 {
		t.Fatalf("go env calls = %d, want one shared successful discovery", got)
	}
}

// A discovery failure is not an answer: the compiled runner must not claim
// "no runtime flags" from an error, and must not remember the failure.
func TestCompiledGOFLAGSDiscoveryFailureIsNotCached(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stub is a shell script")
	}
	dir := t.TempDir()
	bin := goBinStub(t, dir)
	t.Setenv("STUB_FAIL_ONCE", "1")
	t.Setenv("STUB_FAIL_ONCE_DONE", filepath.Join(dir, "failed-once"))
	t.Setenv("STUB_GOFLAGS", "-trimpath")

	compiled := &Compiled{Inner: &Exec{GoBin: bin}}
	value, known, err := compiled.effectiveGOFLAGS(context.Background())
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	if known {
		t.Fatalf("a failed go env reported a value (%q); it must be unknown", value)
	}
	value, known, err = compiled.effectiveGOFLAGS(context.Background())
	if err != nil || !known || value != "-trimpath" {
		t.Fatalf("second read = %q/%t, err=%v; the retry must succeed and be cached", value, known, err)
	}
	value, known, err = compiled.effectiveGOFLAGS(context.Background())
	if err != nil || !known || value != "-trimpath" {
		t.Fatalf("third read = %q/%t, err=%v; a successful read stays memoized", value, known, err)
	}
}

// Parity with the go command for accepted -exec spellings, including a wrapper
// argument carried inside a quoted GOFLAGS token.
func TestCompiledHonoursQuotedExecWrapperFromGOFLAGS(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the wrapper is a shell script")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module quotedwrap\n\ngo 1.21\n")
	writeFile(t, filepath.Join(dir, "wrapped_test.go"), `package quotedwrap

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
	plain := filepath.Join(t.TempDir(), "wrapper")
	writeFile(t, plain, "#!/bin/sh\nif [ \"$1\" = marker ]; then shift; fi\nGFH_WRAPPED=yes exec \"$@\"\n")
	if err := os.Chmod(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	spec := domain.RunSpec{Package: dir, RunRegex: "^TestWrapped$", Count: 1, Timeout: 60 * time.Second}
	for _, tc := range []struct{ name, goflags string }{
		{"plain", "-exec=" + plain},
		{"double dash", "--exec=" + plain},
		{"quoted single", "'-exec=" + plain + "'"},
		{"quoted double", "\"-exec=" + plain + "\""},
		{"quoted after unrelated flag", "-trimpath '-exec=" + plain + "'"},
		{"single quoted wrapper argument", "'-exec=" + plain + " marker'"},
		{"double quoted wrapper argument", "\"-exec=" + plain + " marker\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOFLAGS", tc.goflags)
			slow, errSlow := (&Exec{}).Run(context.Background(), spec)
			if errSlow != nil {
				t.Fatalf("Exec: %v", errSlow)
			}
			if !slow.Failed("TestWrapped") {
				t.Fatalf("GOFLAGS=%s never reached the wrapper: state=%s status=%v", tc.goflags, slow.State, slow.Status("TestWrapped"))
			}
			fast, errFast := (&Compiled{Inner: &Exec{}}).Run(context.Background(), spec)
			if (errSlow == nil) != (errFast == nil) {
				t.Fatalf("error class diverged: slow=%v fast=%v", errSlow, errFast)
			}
			if slow.State != fast.State || slow.Status("TestWrapped") != fast.Status("TestWrapped") {
				t.Errorf("engines disagree under GOFLAGS=%s: slow=%s/%v fast=%s/%v",
					tc.goflags, slow.State, slow.Status("TestWrapped"), fast.State, fast.Status("TestWrapped"))
			}
		})
	}
}

// An unparseable GOFLAGS must never let the fast path run the binary as if the
// flags were absent: the go command rejects the command, and so must we.
func TestCompiledRefusesUnparseableGOFLAGS(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the wrapper is a shell script")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module badflags\n\ngo 1.21\n")
	writeFile(t, filepath.Join(dir, "bad_test.go"), `package badflags

import (
	"os"
	"testing"
)

func TestWouldPassAlone(t *testing.T) {
	if os.Getenv("GFH_WRAPPED") == "yes" {
		t.Fatal("wrapper present")
	}
}
`)
	spec := domain.RunSpec{Package: dir, RunRegex: "^TestWouldPassAlone$", Count: 1, Timeout: 60 * time.Second}
	for _, goflags := range []string{
		"'-exec=/nonexistent",
		"-exec /nonexistent",
		"-trimpath stray",
		"-exec='/nonexistent wrapper'",
		"-definitely-not-a-go-flag",
	} {
		t.Run(goflags, func(t *testing.T) {
			t.Setenv("GOFLAGS", goflags)
			slow, slowErr := (&Exec{}).Run(context.Background(), spec)
			fast, fastErr := (&Compiled{Inner: &Exec{}}).Run(context.Background(), spec)
			if slowErr == nil && slow != nil && slow.Passed("TestWouldPassAlone") {
				t.Fatalf("go test accepted invalid GOFLAGS %q", goflags)
			}
			if fastErr == nil && fast != nil && fast.Passed("TestWouldPassAlone") {
				t.Fatalf("the fast path ignored invalid GOFLAGS %q (state=%s)", goflags, fast.State)
			}
			if (slowErr == nil) != (fastErr == nil) {
				t.Fatalf("error class diverged for %q: slow=%v fast=%v", goflags, slowErr, fastErr)
			}
		})
	}
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	return strings.Count(string(data), "\n")
}

func TestBuildTagsGOFLAGS(t *testing.T) {
	cases := []struct {
		name    string
		goflags string
		want    []string
	}{
		{"empty", "", nil},
		{"comma separated", "-tags=alpha,beta", []string{"alpha", "beta"}},
		{"double dash", "--tags=alpha,beta", []string{"alpha", "beta"}},
		{"single quoted space separated", "'-tags=alpha beta'", []string{"alpha", "beta"}},
		{"double quoted space separated", "\"--tags=alpha beta\"", []string{"alpha", "beta"}},
		{"mixed comma and space keeps comma tag literal", "'-tags=alpha,beta gamma'", []string{"alpha,beta", "gamma"}},
		{"quoted tag value inside unquoted flag", "-tags='alpha'", []string{"alpha"}},
		{"multiple flags", "-trimpath '-tags=alpha beta' -count=1", []string{"alpha", "beta"}},
		{"repeated tags last wins", "-tags=a -tags=b", []string{"b"}},
		{"empty trailing tags clears earlier", "-tags=a -tags=", nil},
		{"malformed quote", "'-tags=alpha", nil},
		{"malformed inner quote", "-tags='alpha", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseBuildTags(tc.goflags)
			if len(got) != len(tc.want) {
				t.Fatalf("parseBuildTags(%q) = %v, want %v", tc.goflags, got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("parseBuildTags(%q)[%d] = %q, want %q", tc.goflags, i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestBuildTagsMatchesGoToolchainAndCancellation(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go env/list")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module tagcheck\n\ngo 1.24\n")
	for _, tag := range []string{"alpha", "beta", "gamma", "a", "b"} {
		writeFile(t, filepath.Join(dir, tag+"_test.go"),
			"//go:build "+tag+"\n\npackage tagcheck\nimport \"testing\"\nfunc Test_"+tag+"(t *testing.T) {}\n")
	}

	matrix := []struct {
		goflags    string
		wantGoErr  bool
		wantFwdErr bool
		wantFiles  []string
	}{
		{"-tags=alpha,beta", false, false, []string{"alpha_test.go", "beta_test.go"}},
		{"'-tags=alpha beta'", false, false, []string{"alpha_test.go", "beta_test.go"}},
		{"'-tags=alpha,beta gamma'", true, true, nil},
		{"-tags='alpha,beta'", true, true, nil},
		{"-tags='alpha'", false, false, []string{"alpha_test.go"}},
		{"--tags=alpha,beta", false, false, []string{"alpha_test.go", "beta_test.go"}},
		{"-tags=a -tags=b", false, false, []string{"b_test.go"}},
		{"-tags=a -tags=", false, false, nil},
		{"'-tags=alpha", true, false, nil},
	}
	for _, tc := range matrix {
		t.Run(tc.goflags, func(t *testing.T) {
			t.Setenv("GOFLAGS", tc.goflags)

			// Ground truth from real `go list -e -json .` under GOFLAGS.
			cmd := exec.Command("go", "list", "-e", "-json", ".")
			cmd.Dir = dir
			raw, goErr := cmd.Output()
			if (goErr != nil) != tc.wantGoErr {
				t.Fatalf("real go list with GOFLAGS=%s: err=%v, wantErr=%v", tc.goflags, goErr, tc.wantGoErr)
			}
			var goPkg domain.PackageFiles
			if goErr == nil {
				if err := json.Unmarshal(raw, &goPkg); err != nil {
					t.Fatalf("unmarshal go list: %v", err)
				}
				if !slices.Equal(goPkg.TestGoFiles, tc.wantFiles) {
					t.Fatalf("real go list TestGoFiles=%v, want %v", goPkg.TestGoFiles, tc.wantFiles)
				}
			}

			tags, _, ok := TargetEnv(context.Background(), dir)
			if tc.goflags == "'-tags=alpha" {
				if tags != nil {
					t.Fatalf("malformed GOFLAGS=%s: TargetEnv tags=%v, want nil", tc.goflags, tags)
				}
				return
			}
			if !ok {
				t.Fatalf("TargetEnv failed for GOFLAGS=%s", tc.goflags)
			}

			// Clear GOFLAGS before PackageFiles so we verify our parsed tags
			// reproduce the exact same toolchain result when forwarded via -tags.
			t.Setenv("GOFLAGS", "")
			files, err := PackageFiles(context.Background(), dir, tags)
			if (err != nil) != tc.wantFwdErr {
				t.Fatalf("PackageFiles(%v): err=%v, wantErr=%v", tags, err, tc.wantFwdErr)
			}
			if err != nil {
				return
			}
			if !slices.Equal(files.TestGoFiles, goPkg.TestGoFiles) {
				t.Fatalf("GOFLAGS=%s -> tags=%v -> TestGoFiles=%v, want %v", tc.goflags, tags, files.TestGoFiles, goPkg.TestGoFiles)
			}
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, _, ok := TargetEnv(ctx, dir); ok || got != nil {
		t.Fatalf("canceled TargetEnv = (%v, %v), want (nil, false)", got, ok)
	}
}
