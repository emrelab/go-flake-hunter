//go:build windows

package policy

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

// Windows has no flock; LockFileEx is the equivalent primitive and the stdlib
// does not wrap it. Without it the in-process mutex was the only serialization,
// so two hunt processes in one directory could list tests while the other had
// a witness file on disk (S7).
var (
	kernel32       = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx = kernel32.NewProc("LockFileEx")
	procUnlockFile = kernel32.NewProc("UnlockFileEx")
)

const (
	lockfileExclusiveLock   = 0x2
	lockfileFailImmediately = 0x1
	// errLockViolation is ERROR_LOCK_VIOLATION (33), which the syscall
	// package does not name.
	errLockViolation = syscall.Errno(33)
)

func tryFlock(f *os.File) (bool, error) {
	return tryFlockFlags(f, lockfileExclusiveLock|lockfileFailImmediately)
}

func tryFlockShared(f *os.File) (bool, error) {
	return tryFlockFlags(f, lockfileFailImmediately)
}

func tryFlockFlags(f *os.File, flags uintptr) (bool, error) {
	var ov syscall.Overlapped
	ok, _, err := procLockFileEx.Call(f.Fd(), flags,
		0, 1, 0, uintptr(unsafe.Pointer(&ov)))
	if ok != 0 {
		return true, nil
	}
	if errors.Is(err, errLockViolation) {
		return false, nil
	}
	if err == nil || errors.Is(err, syscall.Errno(0)) {
		return false, errors.New("LockFileEx failed without an error code")
	}
	return false, err
}

func funlock(f *os.File) error {
	var ov syscall.Overlapped
	ok, _, callErr := procUnlockFile.Call(uintptr(f.Fd()), 0, 1, 0, uintptr(unsafe.Pointer(&ov)))
	if ok == 0 {
		return callErr
	}
	return nil
}
