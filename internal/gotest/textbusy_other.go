//go:build !linux && !darwin

package gotest

func isTextBusy(error) bool { return false }
