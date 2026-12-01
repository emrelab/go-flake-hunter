//go:build linux || darwin

package gotest

import (
	"errors"
	"syscall"
)

func isTextBusy(err error) bool { return errors.Is(err, syscall.ETXTBSY) }
