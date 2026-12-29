package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDemoHelpAndUsage(t *testing.T) {
	var out, errBuf strings.Builder
	if code := Execute(t.Context(), []string{"demo", "--help"}, IO{Stdout: &out, Stderr: &errBuf}); code != 0 {
		t.Fatalf("demo --help exit=%d, want 0; stderr=%s", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := Execute(t.Context(), []string{"demo", "extra"}, IO{Stdout: &out, Stderr: &errBuf}); code != 2 {
		t.Fatalf("demo extra exit=%d, want 2; stderr=%s", code, errBuf.String())
	}
}

func TestDemoEndToEndAndIsolation(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real hunt and replay")
	}
	t.Run("empty_dir_no_side_effects", func(t *testing.T) {
		empty := t.TempDir()
		origWD, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(empty); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chdir(origWD) })

		var out, errBuf strings.Builder
		code := Execute(t.Context(), []string{"demo"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 0 {
			t.Fatalf("demo exit=%d, want 0; out=%s err=%s", code, out.String(), errBuf.String())
		}
		got := out.String()
		for _, want := range []string{"TestFirstID", "repeat", "confirmed", "2/2 reproduced", "go-flake-hunter hunt ./..."} {
			if !strings.Contains(got, want) {
				t.Errorf("demo output missing %q:\n%s", want, got)
			}
		}
		if strings.Contains(got, "gfh-demo-") {
			t.Errorf("demo output leaked temp path:\n%s", got)
		}
		entries, err := os.ReadDir(empty)
		if err != nil || len(entries) != 0 {
			t.Fatalf("demo modified cwd: entries=%v err=%v", entries, err)
		}
	})

	t.Run("hostile_env_and_unicode_cwd", func(t *testing.T) {
		base := filepath.Join(t.TempDir(), "proje boşluk üöç")
		if err := os.MkdirAll(base, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, "go.mod"), []byte("module example.com/outer\ngo 1.24\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		origWD, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(base); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chdir(origWD) })

		t.Setenv("GOWORK", filepath.Join(base, "nonexistent.work"))
		t.Setenv("GOFLAGS", "-tags=bogus")
		var out, errBuf strings.Builder
		code := Execute(t.Context(), []string{"demo"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 0 {
			t.Fatalf("demo under hostile env exit=%d, want 0; out=%s err=%s", code, out.String(), errBuf.String())
		}
		if got := os.Getenv("GOFLAGS"); got != "-tags=bogus" {
			t.Fatalf("demo did not restore GOFLAGS: got %q", got)
		}
	})

	t.Run("canceled_cleans_temp", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("TMPDIR", tmp)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var out, errBuf strings.Builder
		code := Execute(ctx, []string{"demo"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 130 {
			t.Fatalf("canceled demo exit=%d, want 130; err=%s", code, errBuf.String())
		}
		entries, _ := os.ReadDir(tmp)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "gfh-demo-") {
				t.Fatalf("leftover demo temp dir: %s", e.Name())
			}
		}
	})

	t.Run("corrupt_user_baseline_ignored", func(t *testing.T) {
		proj := t.TempDir()
		blDir := filepath.Join(proj, ".go-flake-hunter")
		if err := os.MkdirAll(blDir, 0o755); err != nil {
			t.Fatal(err)
		}
		blPath := filepath.Join(blDir, "baseline.json")
		if err := os.WriteFile(blPath, []byte("{corrupt"), 0o644); err != nil {
			t.Fatal(err)
		}
		origWD, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(proj); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chdir(origWD) })

		var out, errBuf strings.Builder
		if code := Execute(t.Context(), []string{"demo"}, IO{Stdout: &out, Stderr: &errBuf}); code != 0 {
			t.Fatalf("demo with corrupt user baseline exit=%d, want 0; err=%s", code, errBuf.String())
		}
		data, err := os.ReadFile(blPath)
		if err != nil || string(data) != "{corrupt" {
			t.Fatalf("demo modified user baseline: data=%q err=%v", data, err)
		}
	})

	t.Run("goenv_goflags_isolated_and_restored", func(t *testing.T) {
		goenvPath := filepath.Join(t.TempDir(), "go.env")
		if err := os.WriteFile(goenvPath, []byte("GOFLAGS=-skip=TestFirstID\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GOENV", goenvPath)
		t.Setenv("GOWORK", "off")
		t.Setenv("GOFLAGS", "")

		var out, errBuf strings.Builder
		if code := Execute(t.Context(), []string{"demo"}, IO{Stdout: &out, Stderr: &errBuf}); code != 0 {
			t.Fatalf("demo with GOENV GOFLAGS exit=%d, want 0; out=%s err=%s", code, out.String(), errBuf.String())
		}
		if got := os.Getenv("GOENV"); got != goenvPath {
			t.Fatalf("GOENV not restored: got %q, want %q", got, goenvPath)
		}
	})

	t.Run("no_persistent_testbin_after_three_demos", func(t *testing.T) {
		cacheHome := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", cacheHome)
		t.Setenv("HOME", cacheHome)
		t.Setenv("LocalAppData", cacheHome)
		for i := range 3 {
			var out, errBuf strings.Builder
			if code := Execute(t.Context(), []string{"demo"}, IO{Stdout: &out, Stderr: &errBuf}); code != 0 {
				t.Fatalf("demo #%d exit=%d, want 0; err=%s", i+1, code, errBuf.String())
			}
		}
		cacheBase, err := os.UserCacheDir()
		if err != nil {
			t.Fatal(err)
		}
		testbin := filepath.Join(cacheBase, "go-flake-hunter", "testbin")
		entries, err := os.ReadDir(testbin)
		if err == nil && len(entries) > 0 {
			t.Fatalf("demo left %d persistent testbin file(s) in %s", len(entries), testbin)
		}
	})

	t.Run("mid_run_cancellation_restores_env_and_cleans_temp", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("TMPDIR", tmp)
		t.Setenv("GOENV", "off")
		t.Setenv("GOFLAGS", "-count=1")
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		defer cancel()
		var out, errBuf strings.Builder
		code := Execute(ctx, []string{"demo"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 130 {
			t.Fatalf("mid-run canceled demo exit=%d, want 130; err=%s", code, errBuf.String())
		}
		if os.Getenv("GOFLAGS") != "-count=1" || os.Getenv("GOENV") != "off" {
			t.Fatalf("env not restored after mid-run cancel: GOENV=%q GOFLAGS=%q", os.Getenv("GOENV"), os.Getenv("GOFLAGS"))
		}
		entries, _ := os.ReadDir(tmp)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "gfh-demo-") {
				t.Fatalf("leftover demo temp dir after mid-run cancel: %s", e.Name())
			}
		}
	})
}
