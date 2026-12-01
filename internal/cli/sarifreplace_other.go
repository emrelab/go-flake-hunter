//go:build !windows

package cli

import (
	"os"
	"syscall"
)

// rename(2) needs directory permission only, so a concurrent reader cannot make
// a publish fail and there is nothing to retry. Same single calls as before.
func replacePublish(tmp, target string) error {
	return os.Rename(tmp, target)
}

func openExisting(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
}
