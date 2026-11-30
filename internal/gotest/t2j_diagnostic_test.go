package gotest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

// A failing test2json must say WHY it failed.
//
// The tool's stderr used to be discarded, so the only thing a failed conversion
// reported was "test2json conversion failed; the run has no verdict" — which
// names neither the tool's error nor the file. One stage-7 investigation
// (darwin-amd64, TestCompiledConcurrentRunsShareTheCache) had nothing else to go
// on. These tests pin the diagnostic, not the conversion: the failure is still
// incomplete, never a pass.
//
// The failing subprocess is controlled, not configured: this test binary IS the
// "test2json" here, and an unknown flag (-p) makes it print a diagnostic and
// exit non-zero on every platform. No script, no extra tool, no sleeping.

func failingConverter(t *testing.T) *Compiled {
	t.Helper()
	c := &Compiled{Inner: &Exec{}}
	// Freeze the memoized resolution so the injected path is not overwritten.
	c.t2jOnce.Do(func() {})
	c.t2jPath = os.Args[0]
	c.t2jDirect = true
	return c
}

func tempModule(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+name+"\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+"_test.go"),
		[]byte("package "+name+"\n\nimport \"testing\"\n\nfunc TestPass(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestTest2JSONFailureKeepsTheToolDiagnostic is the RED/GREEN contract: the
// error must carry what the tool said.
func TestTest2JSONFailureKeepsTheToolDiagnostic(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs a real go build")
	}
	t.Setenv("GOFLAGS", "")
	isolatedCache(t)

	dir := tempModule(t, "diagfail")
	c := failingConverter(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	_, err := c.Run(ctx, domain.RunSpec{Package: dir, RunRegex: "^TestPass$", Count: 1})
	if err == nil {
		t.Fatal("a failed conversion must be an error, never a result")
	}
	if !errors.Is(err, domain.ErrIncomplete) {
		t.Fatalf("a failed conversion is incomplete, not something else: %v", err)
	}

	msg := err.Error()
	// The tool's own words, not just "conversion failed".
	if !strings.Contains(msg, "flag provided but not defined") {
		t.Fatalf("the error dropped test2json's diagnostic:\n%s", msg)
	}
	// The real exit status travels with it.
	if !strings.Contains(msg, "exit status") {
		t.Fatalf("the error dropped the converter's exit status:\n%s", msg)
	}
	t.Logf("error carries the diagnostic: %s", strings.ReplaceAll(msg, "\n", " "))
}

// The capture is bounded: a chatty failure cannot grow the error without limit.
func TestTest2JSONDiagnosticIsBounded(t *testing.T) {
	c := &cappedBuffer{limit: 32}
	payload := strings.Repeat("x", 5000)
	if n, err := c.Write([]byte(payload)); err != nil || n != len(payload) {
		t.Fatalf("writer must accept the whole payload: n=%d err=%v", n, err)
	}
	got := c.String()
	if len(got) > 32+len(" [truncated]") {
		t.Fatalf("capped buffer kept %d bytes, want <= 32 plus the marker", len(got))
	}
	if !strings.HasSuffix(got, "[truncated]") {
		t.Fatalf("a truncated capture must say so: %q", got)
	}
}

// A cancelled context keeps its identity: the converter's failure must not be
// reported as an incomplete run when the caller already walked away.
func TestTest2JSONCancellationKeepsItsIdentity(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs a real go build")
	}
	t.Setenv("GOFLAGS", "")
	isolatedCache(t)

	dir := tempModule(t, "diagcancel")
	c := failingConverter(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := c.Run(ctx, domain.RunSpec{Package: dir, RunRegex: "^TestPass$", Count: 1})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation must survive the diagnostic path: %v", err)
	}
}
