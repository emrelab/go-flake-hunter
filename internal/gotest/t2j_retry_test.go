//go:build linux || darwin

package gotest

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestConverterRetriesOnlyTextBusyStart(t *testing.T) {
	busy := &os.PathError{Op: "fork/exec", Path: "test2json", Err: syscall.ETXTBSY}
	t.Run("temporary busy", func(t *testing.T) {
		calls := 0
		err := retryConverter(context.Background(), func() error {
			calls++
			if calls < 3 {
				return busy
			}
			return nil
		})
		if err != nil || calls != 3 {
			t.Fatalf("temporary busy: calls=%d err=%v", calls, err)
		}
	})
	t.Run("persistent busy", func(t *testing.T) {
		calls := 0
		err := retryConverter(context.Background(), func() error { calls++; return busy })
		if !errors.Is(err, syscall.ETXTBSY) || calls < 2 || calls > 4 {
			t.Fatalf("persistent busy: calls=%d err=%v", calls, err)
		}
	})
	t.Run("other error", func(t *testing.T) {
		calls := 0
		sentinel := &os.PathError{Op: "fork/exec", Path: "test2json", Err: os.ErrPermission}
		err := retryConverter(context.Background(), func() error { calls++; return sentinel })
		if !errors.Is(err, os.ErrPermission) || calls != 1 {
			t.Fatalf("permission: calls=%d err=%v", calls, err)
		}
	})
	t.Run("non-start busy", func(t *testing.T) {
		calls := 0
		err := retryConverter(context.Background(), func() error { calls++; return &os.PathError{Op: "write", Err: syscall.ETXTBSY} })
		if !errors.Is(err, syscall.ETXTBSY) || calls != 1 {
			t.Fatalf("write: calls=%d err=%v", calls, err)
		}
	})
	t.Run("cancel while waiting", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		calls := 0
		start := time.Now()
		err := retryConverter(ctx, func() error { calls++; cancel(); return busy })
		if !errors.Is(err, context.Canceled) || calls != 1 || time.Since(start) > time.Second {
			t.Fatalf("cancel: calls=%d err=%v", calls, err)
		}
	})
}
