package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/emrelab/go-flake-hunter/internal/capsule"
	"github.com/emrelab/go-flake-hunter/internal/domain"
)

const demoGoMod = "module example.com/demo\n\ngo 1.21\n"

const demoSessionTest = `package session

import "testing"

var next int

func TestFirstID(t *testing.T) {
	next++
	if next != 1 {
		t.Fatalf("first ID = %d, want 1", next)
	}
}
`

// demoCmd runs a real, self-contained hunt + replay in an isolated temporary
// directory and removes it on exit without touching the caller's workspace.
func demoCmd(ctx context.Context, args []string, out IO) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	fs.SetOutput(out.Stderr)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return domain.Wrap(domain.ErrUsage, "demo takes no positional arguments")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	tmp, err := os.MkdirTemp("", "gfh-demo-*")
	if err != nil {
		return fmt.Errorf("create demo workspace: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	pkgDir := filepath.Join(tmp, "session")
	storeDir := filepath.Join(tmp, "capsules")
	if err := os.MkdirAll(pkgDir, 0o700); err != nil {
		return fmt.Errorf("create demo package: %w", err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "go.mod"), []byte(demoGoMod), 0o600); err != nil {
		return fmt.Errorf("write demo go.mod: %w", err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "session_test.go"), []byte(demoSessionTest), 0o600); err != nil {
		return fmt.Errorf("write demo test: %w", err)
	}

	// Isolate the demo from the caller's workspace and GOFLAGS.
	restoreEnv := isolateDemoEnv()
	defer restoreEnv()

	_, _ = fmt.Fprintln(out.Stdout, "go-flake-hunter demo (temporary workspace; your project is not modified)")
	_, _ = fmt.Fprintln(out.Stdout, "\n1. Sample flaky test (package-level state leaks across repeated runs):")
	for _, line := range strings.Split(strings.TrimSuffix(demoSessionTest, "\n"), "\n") {
		_, _ = fmt.Fprintln(out.Stdout, "   "+line)
	}

	// Use an isolated empty baseline so the caller's .go-flake-hunter/baseline.json
	// (even if corrupt) is never read by the demo.
	baselinePath := filepath.Join(tmp, "baseline.json")
	if err := capsule.WriteBaseline(baselinePath, nil); err != nil {
		return fmt.Errorf("write demo baseline: %w", err)
	}

	_, _ = fmt.Fprintln(out.Stdout, "\n2. Running real hunt...")
	var huntOut, huntErr bytes.Buffer
	if err := hunt(ctx, []string{
		pkgDir, "--capsule-dir", storeDir, "--baseline", baselinePath,
		"--format", "json", "--progress", "off",
		"--fast=false", "--budget", "50", "--timeout", "1m",
	}, IO{Stdout: &huntOut, Stderr: &huntErr}); err != nil {
		return err
	}

	var doc struct {
		Runs   int              `json:"runs"`
		Flakes []domain.Capsule `json:"flakes"`
	}
	if err := json.Unmarshal(huntOut.Bytes(), &doc); err != nil {
		return fmt.Errorf("decode demo hunt report: %w", err)
	}
	if len(doc.Flakes) != 1 || doc.Flakes[0].Status != domain.StatusConfirmed ||
		doc.Flakes[0].Kind != domain.KindRepeat || doc.Flakes[0].Target.Victim != "TestFirstID" {
		return domain.Wrap(domain.ErrNotReproduced, "demo did not confirm the expected repeat flake")
	}
	c := doc.Flakes[0]
	_, _ = fmt.Fprintf(out.Stdout, "   found  : %s (%s, %s)\n", c.Target.Victim, c.Kind, c.Status)
	_, _ = fmt.Fprintf(out.Stdout, "   run    : %d/%d failed (%d total hunt runs)\n",
		c.Observation.Failures, c.Observation.Runs, doc.Runs)
	if ci := c.Observation.Wilson95; ci != nil {
		_, _ = fmt.Fprintf(out.Stdout, "   Wilson : %.1f%%–%.1f%%\n", ci.Lower*100, ci.Upper*100)
	}

	_, _ = fmt.Fprintln(out.Stdout, "\n3. Replaying the recorded witness (-n 2)...")
	capPath := filepath.Join(storeDir, c.ID+".json")
	var replayOut, replayErr bytes.Buffer
	if err := replayCmd(ctx, []string{capPath, "--pkg", pkgDir, "-n", "2"}, IO{Stdout: &replayOut, Stderr: &replayErr}); err != nil {
		return err
	}
	for _, line := range strings.Split(strings.TrimSpace(replayOut.String()), "\n") {
		if line != "" && !strings.HasPrefix(line, "capsule:") {
			_, _ = fmt.Fprintln(out.Stdout, "   "+line)
		}
	}

	_, _ = fmt.Fprintln(out.Stdout, "\nFix idea: keep `next` local to the test or reset package state in t.Cleanup.")
	_, _ = fmt.Fprintln(out.Stdout, "Next on your project: go-flake-hunter hunt ./...")
	return nil
}

func isolateDemoEnv() func() {
	type saved struct {
		key string
		val string
		set bool
	}
	keys := []string{"GOWORK", "GOENV", "GOFLAGS"}
	prev := make([]saved, len(keys))
	for i, k := range keys {
		v, ok := os.LookupEnv(k)
		prev[i] = saved{key: k, val: v, set: ok}
	}
	_ = os.Setenv("GOWORK", "off")
	_ = os.Setenv("GOENV", "off")
	_ = os.Unsetenv("GOFLAGS")
	return func() {
		for _, p := range prev {
			if p.set {
				_ = os.Setenv(p.key, p.val)
			} else {
				_ = os.Unsetenv(p.key)
			}
		}
	}
}
