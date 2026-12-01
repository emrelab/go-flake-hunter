//go:build darwin || linux

package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A failed side-file write must leave the document a previous run wrote: the
// consumer reads that path, and a truncated SARIF is worse than a stale one.
func TestSideFileWriteFailureKeepsTheExistingDocument(t *testing.T) {
	dir := t.TempDir()
	side := filepath.Join(dir, "out.sarif")
	previous := []byte("{\"version\":\"2.1.0\",\"runs\":[]}\n")
	if err := os.WriteFile(side, previous, 0o644); err != nil {
		t.Fatal(err)
	}

	runLimitedChild(t, "sarif", side)

	got, err := os.ReadFile(side)
	if err != nil || !bytes.Equal(got, previous) {
		t.Fatalf("a failed write changed the existing document: %v %q", err, got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".sarif-") {
			t.Fatalf("a failed write left a temporary file behind: %s", e.Name())
		}
	}
}
