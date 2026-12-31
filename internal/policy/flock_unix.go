//go:build !windows

package policy

import (
	"errors"
	"os"
	"syscall"
)

func tryFlock(f *os.File) (bool, error) {
	return tryFlockMode(f, syscall.LOCK_EX)
}

func tryFlockShared(f *os.File) (bool, error) {
	return tryFlockMode(f, syscall.LOCK_SH)
}

func tryFlockMode(f *os.File, mode int) (bool, error) {
	for {
		err := syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return false, nil
		}
		return err == nil, err
	}
}

func funlock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}
