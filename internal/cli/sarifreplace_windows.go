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
// The same two codes come back from the other call that touches the target: the
// write-open used to inherit the existing document's mode. With several writers
// publishing to one path, that open races their replaces. Both are contention,
// not a verdict about permissions, so both go through the same bounded retry.
//
// Giving up is safe: every unsuccessful attempt leaves the previous document
// byte-identical, because the new document only ever appears through a completed
// rename. Windows documents the replace but not atomicity for MoveFileEx, so the
// tests assert what a runner showed — a published path holds exactly one writer's
// complete document — and not a platform-wide guarantee.
//
// The budget is a judgement backed by the tests that bracket it: a reader
// released after 60ms succeeds well inside it, and a reader held for seconds
// fails in about the budget with the real error. It is not a promise that any
// reader will be waited out, and it is deliberately small — a longer wait would
// turn a permanently open handle into a stalled run. A genuinely read-only
// document therefore costs this budget once before the error surfaces.
const (
	sarifReplaceBudget = 400 * time.Millisecond
	sarifReplaceStep   = 20 * time.Millisecond

	// The syscall package does not name these; ERRNO 5 and 32 are the two codes a
	// concurrent open handle produces. Both print "Access is denied.", which is
	// why the tests assert the number and not the message.
	errAccessDenied     = syscall.Errno(5)  // ERROR_ACCESS_DENIED
	errSharingViolation = syscall.Errno(32) // ERROR_SHARING_VIOLATION
)

// retryShareContention runs fn until it succeeds, the budget is spent, or the
// error stops looking like contention.
func retryShareContention(fn func() error) error {
	err := fn()
	deadline := time.Now().Add(sarifReplaceBudget)
	for err != nil && time.Now().Before(deadline) && isTransientShareErr(err) {
		time.Sleep(sarifReplaceStep)
		err = fn()
	}
	return err
}

// replacePublish moves tmp onto target, waiting out a concurrent open.
func replacePublish(tmp, target string) error {
	return retryShareContention(func() error { return os.Rename(tmp, target) })
}

// openExisting opens the published document for the mode check, waiting out the
// moment another writer's replace holds it.
func openExisting(path string) (*os.File, error) {
	var f *os.File
	err := retryShareContention(func() error {
		var openErr error
		f, openErr = os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		return openErr
	})
	if err != nil {
		return nil, err
	}
	return f, nil
}

func isTransientShareErr(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	return transientShareErr(errno)
}

// transientShareErr names the two codes a concurrent handle produces. Everything
// else — a bad path, a full disk — is permanent, and retrying it would only delay
// the error the caller needs to see.
//
// ERROR_ACCESS_DENIED does not prove contention: a denied ACL produces the same
// code, and telling the two apart takes the security descriptor, not the errno. A
// real ACL denial is therefore retried as well, for at most one budget, and the
// original error is what reaches the caller. The tests show the error survives
// that wait; they do not show every ACL failure is caught on the first attempt.
func transientShareErr(errno syscall.Errno) bool {
	return errno == errAccessDenied || errno == errSharingViolation
}
