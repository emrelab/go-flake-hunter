//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/policy"
)

// A failed write is produced by lowering RLIMIT_FSIZE. That limit belongs to the
// process, not to one call: lowering it in the test process also caps the test
// runner's own writes, and the runner then exits 2 with "testing: can't write
// .../testlog.txt: file too large". So each limited write runs in a child
// process and the parent judges what it left behind — the same shape as
// internal/capsule's write-failure fixture.
const (
	limitGuardEnv = "GFH_TEST_RLIMIT_WRITE"
	limitDirEnv   = "GFH_TEST_RLIMIT_DIR"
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
	target := os.Getenv(limitDirEnv)
	switch mode {
	case "init":
		restore := limitFileSize(t, 128)
		err := initCmd(context.Background(), []string{target}, IO{Stdout: io.Discard, Stderr: io.Discard})
		restore()
		if err == nil {
			t.Fatal("the write must fail once the file size limit is hit")
		}
	case "sarif":
		restore := limitFileSize(t, 64)
		s := &scanner{
			o:      huntOptions{format: "json", sarifPath: target},
			out:    IO{Stdout: io.Discard},
			budget: policy.New(10, time.Minute),
		}
		err := s.flush()
		restore()
		if err == nil {
			t.Fatal("a side file that could not be written must fail the run")
		}
	default:
		t.Fatalf("unknown mode %q", mode)
	}
}

func runLimitedChild(t *testing.T, mode, target string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestWriteLimitChild$")
	cmd.Env = append(os.Environ(), limitGuardEnv+"="+mode, limitDirEnv+"="+target)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("limited child (%s): %v\n%s", mode, err, out)
	}
}

// init refuses to touch an existing workflow, so a half-written one is
// permanent: every retry prints "already exists, untouched" and CI keeps
// parsing a truncated YAML file. A failed write must leave no file at all.
func TestInitWriteFailureLeavesNoPartialWorkflow(t *testing.T) {
	root := t.TempDir()
	var out bytes.Buffer
	run := func() error {
		return initCmd(context.Background(), []string{root}, IO{Stdout: &out, Stderr: &out})
	}

	runLimitedChild(t, "init", root)

	path := filepath.Join(root, workflowPath)
	if info, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a failed init left a partial workflow behind (%v): %v", info, err)
	}

	if err := run(); err != nil {
		t.Fatalf("retry after the failed write: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the retry did not write the workflow: %v", err)
	}
}
