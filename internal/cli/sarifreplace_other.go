//go:build !windows

package cli

import "os"

// rename(2) needs directory permission only, so a concurrent reader cannot make
// a publish fail and there is nothing to retry. Same single call as before.
func replacePublish(tmp, target string) error {
	return os.Rename(tmp, target)
}
