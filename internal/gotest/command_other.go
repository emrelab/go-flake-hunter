//go:build !darwin && !linux && !windows

package gotest

import "os/exec"

func configureCancellation(_ *exec.Cmd) {}

// terminateRun is a no-op here: this platform has no process groups, and only
// the direct child can be signalled.
func terminateRun(*exec.Cmd) {}
