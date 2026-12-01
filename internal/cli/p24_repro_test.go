//go:build darwin || linux

package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
)

func TestP24_SARIFUmaskAndSymlink(t *testing.T) {
	if target := os.Getenv("GFH_TEST_SARIF_TARGET"); target != "" {
		if err := writeSARIFSideFile(target, nil); err != nil {
			t.Fatal(err)
		}
		// The inherited umask also governs the coverage tear-down the testing
		// package runs at exit. Under umask 777 that write creates an
		// unreadable directory and the process exits 2 after a successful
		// write (measured: make cover reported "error generating coverage
		// report: creating meta-data file ...: permission denied"). The
		// document under test already exists with the mode being measured, so
		// restore a usable mask before the process unwinds.
		syscall.Umask(0o022)
		return
	}
	for _, tc := range []struct{ mask, want os.FileMode }{{077, 0600}, {022, 0644}, {027, 0640}, {0, 0666}, {0777, 0}} {
		t.Run(fmt.Sprintf("umask_%03o", tc.mask), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "report")
			cmd := exec.Command("sh", "-c", fmt.Sprintf("umask %03o; exec \"$1\" -test.run='^TestP24_SARIFUmaskAndSymlink$'", tc.mask), "sh", os.Args[0])
			cmd.Env = append(os.Environ(), "GFH_TEST_SARIF_TARGET="+path)
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v", b, err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != tc.want {
				t.Fatalf("got %o want %o", info.Mode().Perm(), tc.want)
			}
		})
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "doc")
	abs := filepath.Join(dir, "absolute")
	rel := filepath.Join(dir, "relative")
	if err := os.Symlink(target, abs); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("absolute", rel); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0640, 0600} {
		if err := writeSARIFSideFile(rel, nil); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(target, mode); err != nil {
			t.Fatal(err)
		}
		if err := writeSARIFSideFile(rel, nil); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(target)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("target mode %v %v", info, err)
		}
		for _, p := range []string{abs, rel} {
			if _, err := os.Readlink(p); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.Chmod(target, 0400); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 && writeSARIFSideFile(rel, nil) == nil {
		t.Fatal("updated a read-only document")
	}
	loop := filepath.Join(dir, "loop")
	if err := os.Symlink("loop", loop); err != nil {
		t.Fatal(err)
	}
	if writeSARIFSideFile(loop, nil) == nil {
		t.Fatal("accepted symlink loop")
	}
	if _, err := os.Readlink(loop); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentSARIFWritersPublishCompleteDocuments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.sarif")
	if err := writeSARIFSideFile(path, nil); err != nil {
		t.Fatal(err)
	}
	var writers sync.WaitGroup
	for i := range 4 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for j := range 12 {
				if err := writeSARIFSideFile(path, nil); err != nil {
					t.Errorf("writer %d attempt %d: %v", i, j, err)
					return
				}
			}
		}()
	}
	for range 200 {
		data, err := os.ReadFile(path)
		if err != nil || !json.Valid(data) {
			t.Fatalf("invalid concurrent read: %v (%d bytes)", err, len(data))
		}
	}
	writers.Wait()
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(files) != 1 {
		t.Fatalf("invalid output list: %v %v", files, err)
	}

}
