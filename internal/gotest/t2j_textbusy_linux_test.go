package gotest

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// On Linux, a writable executable cannot be started until its writer closes.
func TestConverterRecoversFromRealTextBusy(t *testing.T) {
	data, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "converter")
	if err := os.WriteFile(path, data, 0o700); err != nil {
		t.Fatal(err)
	}
	writer, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	calls := 0
	err = retryConverter(context.Background(), func() error {
		calls++
		err := exec.Command(path, "-test.run=^$").Run()
		if calls == 1 {
			if !errors.Is(err, syscall.ETXTBSY) {
				t.Errorf("first exec: got %v, want ETXTBSY", err)
			}
			if closeErr := writer.Close(); closeErr != nil {
				t.Errorf("close writer: %v", closeErr)
			}
		}
		return err
	})
	if err != nil || calls != 2 {
		t.Fatalf("converter: calls=%d err=%v", calls, err)
	}
}
