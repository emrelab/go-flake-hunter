//go:build darwin || linux

package gotest

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func configureCancellation(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		// Killing only the Go driver leaves its test binary running after cleanup.
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}

// terminateRun kills the run's whole process group. A test's descendants
// inherit that group, so this is the only way to reach a child that outlived
// the binary which spawned it. On an empty group it is a no-op (ESRCH).
func terminateRun(cmd *exec.Cmd) {
	if cmd.Process == nil || cmd.Cancel == nil { // never started: nothing to kill
		return
	}
	_ = cmd.Cancel()
}
