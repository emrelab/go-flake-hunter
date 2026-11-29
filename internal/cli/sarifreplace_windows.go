//go:build windows

package cli

import (
	"errors"
	"os"
	"syscall"
	"time"
)

// Publishing a SARIF document is a replace, and Windows refuses some replaces
// that Unix accepts.
//
// os.Rename is MoveFileEx(MOVEFILE_REPLACE_EXISTING). The kernel returns
// ERROR_ACCESS_DENIED / ERROR_SHARING_VIOLATION while any handle is open on the
// target without FILE_SHARE_DELETE — which is every os.ReadFile, i.e. a code
// scanning uploader, an editor, or a second copy of this tool reading the
// report. rename(2) only needs directory permission and never sees this. The
// measured counter-example is in sarif_windows_share_test.go.
//
// A short bounded retry turns "the consumer happened to be reading" into a
// slightly slower publish instead of a failed run. It is safe to give up: every
// unsuccessful attempt leaves the previous document byte-identical, because the
// new document only ever appears through a completed rename.
//
// The budget is a judgement backed by the two tests that bracket it: a reader
// released after 60ms succeeds well inside it, and a reader held for seconds
// fails in about the budget with the real error. It is not a guarantee that any
// reader will be waited out, and it is deliberately small — a longer wait would
// turn a permanently open handle into a stalled run.
const (
	sarifReplaceBudget = 400 * time.Millisecond
	sarifReplaceStep   = 20 * time.Millisecond

	// The syscall package does not name these; ERRNO 5 and 32 are the two codes a
	// concurrent open handle produces. Both print "Access is denied.", which is
	// why the tests assert the number and not the message.
	errAccessDenied     = syscall.Errno(5)  // ERROR_ACCESS_DENIED
	errSharingViolation = syscall.Errno(32) // ERROR_SHARING_VIOLATION
)

// replacePublish moves tmp onto target, retrying only while Windows reports that
// a concurrent open blocked the replace.
func replacePublish(tmp, target string) error {
	err := os.Rename(tmp, target)
	deadline := time.Now().Add(sarifReplaceBudget)
	for err != nil && time.Now().Before(deadline) && isTransientShareErr(err) {
		time.Sleep(sarifReplaceStep)
		err = os.Rename(tmp, target)
	}
	return err
}

func isTransientShareErr(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	return transientShareErr(errno)
}

// transientShareErr names the two codes a concurrent handle produces. Everything
// else — a bad path, a full disk, a denied ACL — is permanent, and retrying it
// would only delay the error the caller needs to see.
func transientShareErr(errno syscall.Errno) bool {
	return errno == errAccessDenied || errno == errSharingViolation
}
