//go:build darwin || linux

package gotest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

// TestP23_Reproduction reproduces the P2-3 bug: cache pruning deletes
// an active binary while another process is between build and exec.
func TestP23_Reproduction(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}

	root := isolatedCache(t)
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module audit.example/cache\n\ngo 1.26\n")
	writeFile(t, filepath.Join(dir, "cache_test.go"), "package cache\nimport \"testing\"\nfunc TestPass(t *testing.T){}\n")

	// Add an old, large entry to force pruning
	cacheEntry(t, root, "7.test", maxTestBinaryCacheBytes+1, 0)

	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}

	// Wrapper that builds, ages the binary, then waits at a barrier
	wrapper := filepath.Join(t.TempDir(), "go")
	ready := filepath.Join(t.TempDir(), "ready")
	resume := filepath.Join(t.TempDir(), "resume")
	t.Setenv("GFH_AUDIT_READY", ready)
	t.Setenv("GFH_AUDIT_RESUME", resume)

	script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = test ] && [ "$2" = -c ]; then
 "%s" "$@" || exit $?
 touch -t 202001010000 "$4" || exit $?
 printf '%%s\n' "$4" > "$GFH_AUDIT_READY"
 while [ ! -f "$GFH_AUDIT_RESUME" ]; do sleep .02; done
else
 exec "%s" "$@"
fi
`, goBin, goBin)

	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	c := &Compiled{Inner: &Exec{GoBin: wrapper}}
	// The budget covers a cold `go test -c` in an isolated HOME (so: a cold Go
	// build cache) plus one direct binary run, and the product's own ceiling for
	// a single run is domain.DefaultTimeout (120 s). A 25 s budget sat below
	// that and failed under `go test -shuffle=on -count=10 ./...`, where sibling
	// packages ran ~40x slower than alone; isolated, this test takes ~3.5 s.
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()

	result := make(chan error, 1)
	go func() {
		_, err := c.Run(ctx, domain.RunSpec{Package: dir, RunRegex: "^TestPass$"})
		result <- err
	}()

	// Wait for build to complete and binary to be aged
	var name string
	for name == "" {
		bytes, _ := os.ReadFile(ready)
		if len(bytes) > 1 {
			name = string(bytes[:len(bytes)-1])
			break
		}
		select {
		case err := <-result:
			t.Fatalf("A exited before barrier: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}

	// Process B: prunes the cache while A is waiting
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	external := exec.CommandContext(ctx, self, "-test.run=^TestP23_PrunerChild$", "-test.v")
	external.Env = append(os.Environ(), "GFH_AUDIT_PRUNE_CHILD="+root)
	if b, err := external.CombinedOutput(); err != nil {
		t.Fatalf("process B: %v %s", err, b)
	} else {
		t.Logf("process B: %s", b)
	}

	// Verify A's binary was protected
	if _, err := os.Stat(name); err != nil {
		t.Fatalf("A's live binary was deleted: %v", err)
	}

	// Release A
	if err := os.WriteFile(resume, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("A should have succeeded, got: %v", err)
		}
		t.Logf("A completed successfully with binary protected")
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

// TestP23_PrunerChild is the child process that triggers pruning.
func TestP23_PrunerChild(t *testing.T) {
	root := os.Getenv("GFH_AUDIT_PRUNE_CHILD")
	if root == "" {
		t.Skip("child only")
	}
	c := &Compiled{Inner: &Exec{}}
	p, err := c.binPath(t.TempDir(), nil)
	if err != nil || filepath.Dir(p) != root {
		t.Fatalf("unexpected path %s %v", p, err)
	}
}
