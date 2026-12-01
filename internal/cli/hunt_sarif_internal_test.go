package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/policy"
)

func validSARIF(t *testing.T, data []byte) {
	t.Helper()
	var doc struct {
		Version string `json:"version"`
		Runs    []any  `json:"runs"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, data)
	}
	if doc.Version != "2.1.0" || len(doc.Runs) != 1 {
		t.Fatalf("not a SARIF 2.1.0 document: %s", data)
	}
}

// --sarif promises a side document "for any format". Writing it only when the
// main format is not sarif meant `--format=sarif --sarif FILE` produced the
// document on stdout and no file at all — the flag silently did nothing.
func TestFlushWritesTheSARIFSideFileWhateverTheFormat(t *testing.T) {
	for _, format := range []string{"sarif", "json", "text", "markdown"} {
		t.Run(format, func(t *testing.T) {
			side := filepath.Join(t.TempDir(), "out.sarif")
			var stdout, stderr bytes.Buffer
			s := &scanner{
				o:      huntOptions{format: format, sarifPath: side},
				out:    IO{Stdout: &stdout, Stderr: &stderr},
				budget: policy.New(10, time.Minute),
			}
			if err := s.flush(); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(side)
			if err != nil {
				t.Fatalf("--sarif wrote no side file for --format=%s: %v", format, err)
			}
			validSARIF(t, data)
			if format == "sarif" {
				validSARIF(t, stdout.Bytes())
				// One collection, one renderer: the two surfaces must describe
				// the same run, not two slightly different ones.
				if !bytes.Equal(stdout.Bytes(), data) {
					t.Fatal("stdout and --sarif carry different documents")
				}
			}
			if format == "json" {
				var doc map[string]any
				if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
					t.Fatalf("stdout is not JSON: %v\n%s", err, stdout.Bytes())
				}
			}
		})
	}
}

// A side file the run cannot write is not a successful run: the consumer would
// read a missing or stale document as "no findings".
func TestFlushSideFileFailureIsNotSuccess(t *testing.T) {
	side := filepath.Join(t.TempDir(), "missing", "out.sarif")
	var stdout bytes.Buffer
	s := &scanner{
		o:      huntOptions{format: "sarif", sarifPath: side},
		out:    IO{Stdout: &stdout},
		budget: policy.New(10, time.Minute),
	}
	if err := s.flush(); err == nil {
		t.Fatal("an unwritable --sarif path must fail the run, not exit 0")
	}
}
