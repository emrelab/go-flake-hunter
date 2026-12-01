//go:build darwin || linux

package compile_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/compile"
	"github.com/emrelab/go-flake-hunter/internal/domain"
)

// A failed write is produced by lowering RLIMIT_FSIZE. That limit belongs to the
// process, not to one call: lowering it in the test process also caps the test
// runner's own writes, and the runner then exits 2 with "testing: can't write
// .../testlog.txt: file too large" (measured under make cover). So the limited
// write runs in a child process and the parent judges what it left behind —
// the same shape as internal/capsule's write-failure fixture.
const (
	limitGuardEnv = "GFH_TEST_RLIMIT_WRITE"
	limitDirEnv   = "GFH_TEST_RLIMIT_DIR"
	limitBytes    = 128
)

// limitFileSize caps every write at n bytes, so the next write past it fails
// with EFBIG after a prefix has already landed — the way a full disk fails one.
// Setup failure is fatal, never a skip: a skipped fixture would let the parent
// read "the limited write failed" from a run that never applied a limit.
func limitFileSize(t *testing.T, n uint64) func() {
	t.Helper()
	var old syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
		t.Fatalf("rlimit unavailable: %v", err)
	}
	if old.Max != ^uint64(0) && old.Max < n {
		t.Fatalf("hard file size limit is too low: %d", old.Max)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: n, Max: old.Max}); err != nil {
		t.Fatalf("cannot lower the file size limit: %v", err)
	}
	restored := false
	return func() {
		if restored {
			return
		}
		restored = true
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
			t.Fatalf("restore the file size limit: %v", err)
		}
	}
}

// TestWriteLimitChild is the child entry point, never a test on its own.
func TestWriteLimitChild(t *testing.T) {
	mode := os.Getenv(limitGuardEnv)
	if mode == "" {
		t.Skip("child only")
	}
	opt := compile.Options{Dir: os.Getenv(limitDirEnv), SourceFile: "checkout_test.go", Write: true}
	next := capsule()
	switch mode {
	case "create":
	case "update":
		if _, err := compile.Write(capsule(), "orderbasic", opt); err != nil {
			t.Fatalf("seed write: %v", err)
		}
		next.ID = "gfh_0000000000ff"
	default:
		t.Fatalf("unknown mode %q", mode)
	}

	restore := limitFileSize(t, limitBytes)
	_, err := compile.Write(next, "orderbasic", opt)
	restore()
	if err == nil {
		t.Fatal("the write must fail once the file size limit is hit")
	}
}

func runLimitedWrite(t *testing.T, mode, dir string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestWriteLimitChild$")
	cmd.Env = append(os.Environ(), limitGuardEnv+"="+mode, limitDirEnv+"="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("limited child (%s): %v\n%s", mode, err, out)
	}
}

// A failed first write must not leave a truncated Go file in the user's
// package: it breaks the build and the next run reads it as ours.
func TestWriteFailureLeavesNoPartialTest(t *testing.T) {
	dir := t.TempDir()
	opt := compile.Options{Dir: dir, SourceFile: "checkout_test.go", Write: true}

	runLimitedWrite(t, "create", dir)

	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("a failed write left a partial regression test behind: %v (%v)", names, err)
	}

	// Retrying after the failure works and leaves nothing temporary behind.
	path, err := compile.Write(capsule(), "orderbasic", opt)
	if err != nil {
		t.Fatalf("retry after the failed write: %v", err)
	}
	want, err := compile.Render(capsule(), "orderbasic")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("the retry did not produce the rendered source: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("the retry left temporary files behind: %v (%v)", entries, err)
	}
}

// Updating an existing generated test already writes through a temp file. A
// failure there must keep the old content byte for byte and remove the temp.
func TestFailedUpdatePreservesExistingTest(t *testing.T) {
	dir := t.TempDir()

	runLimitedWrite(t, "update", dir)

	want, err := compile.Render(capsule(), "orderbasic")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, domain.PersistentFileName("checkout_test.go", "TestVictim"))
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("a failed update changed the existing file: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != domain.PersistentFileName("checkout_test.go", "TestVictim") {
		t.Fatalf("a failed update left temporary files behind: %v (%v)", entries, err)
	}
}
