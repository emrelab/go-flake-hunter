//go:build darwin || linux || windows

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/domain"
	"github.com/emrelab/go-flake-hunter/internal/report"
)

// A concurrent-writer experiment where every writer publishes a DIFFERENT valid
// document, and a reader watches the file WHILE the writers run.
//
// The earlier four-process experiment (stage 6C) used one shared empty finding
// list and sampled only after the writers exited: all four renders were
// byte-identical, so neither "the document belongs to one writer" nor "a reader
// never sees a partial file" could be observed. Reading only at the end is not
// enough even with distinct documents — a plain os.Create + write passes that
// check, because the last writer always leaves a complete file behind. The
// reader below is what makes truncation and interleaving visible.

const sarifWriterEnv = "GFH_TEST_SARIF_WRITER"

// sarifWriterCapsule is the finding each writer publishes. The victim name
// reaches the SARIF message, so four names give four distinct documents.
func sarifWriterCapsule(name string) domain.Capsule {
	return domain.Capsule{
		ID:     "gfh_writer" + name,
		Schema: domain.SchemaVersion,
		Kind:   domain.KindOrder,
		Status: domain.StatusConfirmed,
		Target: domain.Target{Package: "example.com/writer", Victim: "TestVictim" + name},
		Witness: domain.Witness{
			Kind:   domain.KindOrder,
			Victim: domain.TestID{Package: "example.com/writer", Name: "TestVictim" + name},
		},
	}
}

// TestP24DistinctWriterChild is the writer process entry point, never a test on
// its own.
func TestP24DistinctWriterChild(t *testing.T) {
	name := os.Getenv(sarifWriterEnv)
	if name == "" {
		t.Skip("child only")
	}
	target := os.Getenv("GFH_TEST_SARIF_TARGET")
	if target == "" {
		t.Fatal("GFH_TEST_SARIF_TARGET missing")
	}
	if err := writeSARIFSideFile(target, []domain.Capsule{sarifWriterCapsule(name)}); err != nil {
		t.Fatalf("writer %s: %v", name, err)
	}
}

// readPublished reads the document, tolerating the momentary access failure a
// replace causes on Windows.
//
// The rename needs access that an open reader denies, and the reader's open in
// turn can be refused while that replace is in flight: "The process cannot
// access the file because it is being used by another process"
// (ERROR_SHARING_VIOLATION). That is the mirror image of the writer's retry, not
// a corrupt document — a real consumer (jq, an uploader) sees the same error and
// reads again. busy reports that case so the caller can tell "not yet" apart
// from "something is wrong with the content".
func readPublished(path string) (data []byte, busy bool, err error) {
	data, err = os.ReadFile(path)
	if err == nil {
		return data, false, nil
	}
	// Windows-only: 5 (ERROR_ACCESS_DENIED) and 32 (ERROR_SHARING_VIOLATION) both
	// mean "a replace is in flight". On Unix these numbers are EIO/EPIPE and a
	// read must never be retried for them.
	if runtime.GOOS == "windows" {
		var errno syscall.Errno
		if errors.As(err, &errno) && (errno == 5 || errno == 32) {
			return nil, true, nil
		}
	}
	return nil, false, err
}

// TestP24ConcurrentDistinctWritersPublishOneDocument runs four real processes
// against one target file while a reader samples it, then asserts:
//
//   - every observed read was a complete, valid document of exactly one writer,
//   - the final file is one writer's render byte for byte,
//   - nothing but the document survives.
func TestP24ConcurrentDistinctWritersPublishOneDocument(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	writers := []string{"A", "B", "C", "D"}

	want := make(map[string][]byte, len(writers))
	for _, w := range writers {
		var buf bytes.Buffer
		if err := report.SARIF(&buf, []domain.Capsule{sarifWriterCapsule(w)}, Version); err != nil {
			t.Fatalf("render %s: %v", w, err)
		}
		want[w] = buf.Bytes()
	}
	// Four distinct documents, or the experiment proves nothing.
	seen := map[string]bool{}
	for _, w := range writers {
		seen[string(want[w])] = true
	}
	if len(seen) != len(writers) {
		t.Fatal("the renders are not distinguishable; the experiment would be vacuous")
	}

	dir := t.TempDir()
	target := filepath.Join(dir, "report.sarif")

	var (
		mu         sync.Mutex
		violations []string
		reads      int
		busyReads  int
		stop       = make(chan struct{})
		readerDone = make(chan struct{})
	)
	violate := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if len(violations) < 10 {
			violations = append(violations, fmt.Sprintf(format, args...))
		}
	}

	go func() {
		defer close(readerDone)
		for {
			select {
			case <-stop:
				return
			default:
			}
			data, busy, err := readPublished(target)
			if err != nil {
				if os.IsNotExist(err) {
					continue // nothing published yet
				}
				violate("read: %v", err)
				continue
			}
			if busy {
				// A replace is in flight; nothing was observed, so nothing is
				// claimed about the document. Counted, not ignored.
				mu.Lock()
				busyReads++
				mu.Unlock()
				continue
			}

			mu.Lock()
			reads++
			mu.Unlock()
			if len(data) == 0 {
				violate("read an empty document")
				continue
			}
			if !json.Valid(data) {
				violate("read invalid JSON (%d bytes): %s", len(data), truncateForLog(data))
				continue
			}
			owner := ""
			for _, w := range writers {
				if bytes.Equal(data, want[w]) {
					owner = w
					break
				}
			}
			if owner == "" {
				violate("read a document belonging to no single writer (%d bytes): %s", len(data), truncateForLog(data))
			}
		}
	}()

	const rounds = 6
	for round := 0; round < rounds; round++ {
		var wg sync.WaitGroup
		errs := make([]error, len(writers))
		for i, w := range writers {
			wg.Add(1)
			go func(i int, w string) {
				defer wg.Done()
				cmd := exec.Command(self, "-test.run=^TestP24DistinctWriterChild$")
				cmd.Env = append(os.Environ(), sarifWriterEnv+"="+w, "GFH_TEST_SARIF_TARGET="+target)
				out, err := cmd.CombinedOutput()
				if err != nil {
					errs[i] = fmt.Errorf("writer %s: %w\n%s", w, err, strings.TrimSpace(string(out)))
				}
			}(i, w)
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				close(stop)
				<-readerDone
				t.Fatalf("round %d: %v", round, err)
			}
		}
	}
	close(stop)
	<-readerDone

	mu.Lock()
	gotReads, gotBusy, gotViolations := reads, busyReads, append([]string(nil), violations...)
	mu.Unlock()

	if gotReads == 0 {
		t.Fatal("the reader never observed a published document; the test asserts nothing")
	}
	if len(gotViolations) > 0 {
		t.Fatalf("%d of %d reads were not a complete single-writer document:\n%s",
			len(gotViolations), gotReads, strings.Join(gotViolations, "\n"))
	}

	final, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	owner := ""
	for _, w := range writers {
		if bytes.Equal(final, want[w]) {
			owner = w
		}
	}
	if owner == "" {
		t.Fatalf("final document belongs to no single writer (%d bytes): %s", len(final), truncateForLog(final))
	}
	t.Logf("%d reads (%d skipped as busy), %d rounds; final document is writer %s (%d bytes)",
		gotReads, gotBusy, rounds, owner, len(final))

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if len(names) != 1 || names[0] != "report.sarif" {
		t.Fatalf("leftover entries after concurrent writes: %v", names)
	}
}

// truncateForLog keeps a failure message readable when a document is large.
func truncateForLog(b []byte) string {
	s := string(b)
	if len(s) > 400 {
		return s[:200] + " … " + s[len(s)-200:]
	}
	return s
}
