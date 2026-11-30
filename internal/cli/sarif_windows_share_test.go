//go:build windows

package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/domain"
	"github.com/emrelab/go-flake-hunter/internal/report"
)

// Windows can refuse a publish that Unix accepts.
//
// os.Rename is MoveFileEx(MOVEFILE_REPLACE_EXISTING) here. It fails while any
// handle is open on the target that did not ask for FILE_SHARE_DELETE — and
// os.ReadFile asks for READ|WRITE only. So a consumer reading the document (code
// scanning uploader, editor, a second tool) turns "replace the report" into an
// error that rename(2) would never produce. These tests hold that exact handle
// shape open deliberately; the reader's share mode is NOT relaxed to make the
// test pass.

const (
	fileShareRead  = 0x00000001
	fileShareWrite = 0x00000002
)

// holdWithoutDelete opens path the way os.ReadFile does: shared for read and
// write, but not for delete, which is what blocks the replace.
func holdWithoutDelete(t *testing.T, path string) syscall.Handle {
	t.Helper()
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(p,
		syscall.GENERIC_READ,
		fileShareRead|fileShareWrite, // deliberately NOT FILE_SHARE_DELETE
		nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("open %s without delete sharing: %v", path, err)
	}
	t.Cleanup(func() { _ = syscall.CloseHandle(h) })
	return h
}

// winErrno returns the Win32 error number carried by a failed rename. The
// message alone is not enough: ERROR_ACCESS_DENIED (5) and
// ERROR_SHARING_VIOLATION (32) both print "Access is denied.".
func winErrno(err error) (syscall.Errno, bool) {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno, true
	}
	var pe *os.PathError
	if errors.As(err, &pe) {
		if e, ok := pe.Err.(syscall.Errno); ok {
			return e, true
		}
	}
	return 0, false
}

func seededDocument(t *testing.T, dir string) (target string, previous []byte) {
	t.Helper()
	target = filepath.Join(dir, "report.sarif")
	previous = []byte(`{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"previous"}}}]}` + "\n")
	if err := os.WriteFile(target, previous, 0o644); err != nil {
		t.Fatal(err)
	}
	return target, previous
}

func leftovers(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if e.Name() != "report.sarif" {
			names = append(names, e.Name())
		}
	}
	return names
}

// TestP7_1PublishBlockedWhileReaderHoldsFile is the counter-example the platform
// run produced: the reader is open, so the replace fails. It records the numeric
// error so the report can name the code instead of the message.
func TestP7_1PublishBlockedWhileReaderHoldsFile(t *testing.T) {
	dir := t.TempDir()
	target, previous := seededDocument(t, dir)

	reader := holdWithoutDelete(t, target)
	defer func() { _ = syscall.CloseHandle(reader) }()

	err := writeSARIFSideFile(target, []domain.Capsule{{ID: "gfh_p71", Status: domain.StatusConfirmed}})
	if err == nil {
		// With the retry in place this can still succeed if the budget outlives
		// the handle; here the handle is held for the whole call, so success
		// would mean the replace ignored an open handle.
		t.Fatal("a publish must not report success while the target is held open without delete sharing")
	}
	if code, ok := winErrno(err); ok {
		t.Logf("publish error: %v (Win32 error %d)", err, code)
		if code != 5 && code != 32 {
			t.Fatalf("expected ERROR_ACCESS_DENIED(5) or ERROR_SHARING_VIOLATION(32), got %d", code)
		}
	} else {
		t.Fatalf("publish error carries no Win32 errno: %v", err)
	}

	got, readErr := os.ReadFile(target)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(got, previous) {
		t.Fatalf("a failed publish changed the existing document: %q", got)
	}
	if names := leftovers(t, dir); len(names) != 0 {
		t.Fatalf("a failed publish left temporary entries behind: %v", names)
	}
}

// TestP7_1PublishWaitsForReaderToRelease is the behaviour a user needs: the
// reader is transient, so the publish waits it out instead of failing the run.
func TestP7_1PublishWaitsForReaderToRelease(t *testing.T) {
	dir := t.TempDir()
	target, _ := seededDocument(t, dir)

	reader := holdWithoutDelete(t, target)
	released := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { _ = syscall.CloseHandle(reader); close(released) }) }
	t.Cleanup(release)
	go func() {
		// Deterministic in shape, not in timing: the write starts first, then the
		// handle goes away well inside the retry budget.
		time.Sleep(60 * time.Millisecond)
		release()
	}()

	// The document that must appear. Rendered by the same function the writer
	// uses, so this compares bytes, not a substring I hoped was in there (the
	// capsule id is not part of the SARIF body — the victim name is).
	capsule := domain.Capsule{
		ID: "gfh_p71wait", Schema: domain.SchemaVersion, Kind: domain.KindOrder,
		Status: domain.StatusConfirmed,
		Target: domain.Target{Package: "example.com/p71", Victim: "TestP71Wait"},
		Witness: domain.Witness{Kind: domain.KindOrder,
			Victim: domain.TestID{Package: "example.com/p71", Name: "TestP71Wait"}},
	}
	var rendered bytes.Buffer
	if err := report.SARIF(&rendered, []domain.Capsule{capsule}, Version); err != nil {
		t.Fatal(err)
	}
	want := rendered.Bytes()
	if !bytes.Contains(want, []byte("TestP71Wait")) {
		t.Fatal("the rendered document does not name the victim; the assertion would be vacuous")
	}

	start := time.Now()
	err := writeSARIFSideFile(target, []domain.Capsule{capsule})
	elapsed := time.Since(start)
	<-released
	if err != nil {
		t.Fatalf("a transient reader must not fail the publish: %v (after %s)", err, elapsed)
	}
	if elapsed >= sarifReplaceBudget {
		t.Fatalf("the publish took %s, i.e. it only succeeded after the budget ran out", elapsed)
	}

	final, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(final, want) {
		t.Fatalf("the published document is not the new one:\n got: %s\nwant: %s", final, want)
	}
	if names := leftovers(t, dir); len(names) != 0 {
		t.Fatalf("a completed publish left temporary entries behind: %v", names)
	}
}

// TestP7_1PublishGivesUpWithinTheBudget: a reader that outlives the budget must
// produce the real error, quickly, with the previous document intact. No
// unbounded wait, no truncated target.
func TestP7_1PublishGivesUpWithinTheBudget(t *testing.T) {
	dir := t.TempDir()
	target, previous := seededDocument(t, dir)

	reader := holdWithoutDelete(t, target)
	defer func() { _ = syscall.CloseHandle(reader) }()

	start := time.Now()
	err := writeSARIFSideFile(target, []domain.Capsule{{ID: "gfh_p71giveup", Status: domain.StatusConfirmed}})
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("a reader held past the budget must fail the publish, not report success")
	}
	// Generous ceiling: the budget plus one rename round trip. It only fails if
	// the retry is unbounded or a sleep is mis-scaled.
	if elapsed > sarifReplaceBudget+2*time.Second {
		t.Fatalf("giving up took %s for a %s budget; the retry is not bounded", elapsed, sarifReplaceBudget)
	}
	if code, ok := winErrno(err); ok {
		t.Logf("gave up after %s with Win32 error %d", elapsed.Round(time.Millisecond), code)
		if code != 5 && code != 32 {
			t.Fatalf("expected the real share error, got %d", code)
		}
	} else {
		t.Fatalf("the error lost its Win32 errno: %v", err)
	}

	got, readErr := os.ReadFile(target)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(got, previous) {
		t.Fatalf("giving up changed the existing document: %q", got)
	}
	if names := leftovers(t, dir); len(names) != 0 {
		t.Fatalf("giving up left temporary entries behind: %v", names)
	}
}

// TestP7_1BudgetDesignIsBounded states the cost a permanently contended document
// can impose, because one publish touches the target twice: the mode-inheriting
// open and the replace. Each has its own budget, so the ceiling per publish is two
// budgets — under a second, which is the whole point of the bound. A longer budget
// would turn one held handle into a stalled run.
//
// This checks the constants, not the clock; the wall-clock claim belongs to
// TestP7_1BothCallSitesBlockedCostOneBudgetEach.
func TestP7_1BudgetDesignIsBounded(t *testing.T) {
	const worstCase = 2 * sarifReplaceBudget
	t.Logf("budget per call site: %s; design worst case per publish: %s", sarifReplaceBudget, worstCase)
	if worstCase > time.Second {
		t.Fatalf("worst-case publish cost %s exceeds one second", worstCase)
	}
	if sarifReplaceStep <= 0 || sarifReplaceStep >= sarifReplaceBudget {
		t.Fatalf("step %s is not a usable fraction of the budget %s", sarifReplaceStep, sarifReplaceBudget)
	}
}

// holdWithoutWrite denies write and delete sharing, so both call sites fail:
// the mode-inheriting open cannot get write access and the rename cannot replace.
// This is the only way to observe the two budgets together.
func holdWithoutWrite(t *testing.T, path string) syscall.Handle {
	t.Helper()
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(p,
		syscall.GENERIC_READ,
		fileShareRead, // neither write nor delete
		nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("open %s read-only: %v", path, err)
	}
	t.Cleanup(func() { _ = syscall.CloseHandle(h) })
	return h
}

// TestP7_1BothCallSitesBlockedCostOneBudgetEach measures what the design budget
// only predicts: with both call sites blocked, a publish gives up in about two
// budgets and reports the real error. It also bounds the sleep inside the loop —
// a retry that ignores the step would blow past the ceiling.
func TestP7_1BothCallSitesBlockedCostOneBudgetEach(t *testing.T) {
	dir := t.TempDir()
	target, previous := seededDocument(t, dir)
	_ = holdWithoutWrite(t, target)

	started := time.Now()
	err := writeSARIFSideFile(target, nil)
	elapsed := time.Since(started)

	if err == nil {
		t.Fatal("a document held without write or delete sharing must fail the publish")
	}
	// Two budgets plus scheduling slack, and never the unbounded wait the retry
	// would become if the budget or the step were wrong.
	if ceiling := 2*sarifReplaceBudget + 400*time.Millisecond; elapsed > ceiling {
		t.Fatalf("giving up took %s, want <= %s", elapsed, ceiling)
	}
	if floor := sarifReplaceBudget / 2; elapsed < floor {
		t.Fatalf("gave up after %s, too fast to have retried at all (budget %s)", elapsed, sarifReplaceBudget)
	}
	t.Logf("both call sites blocked: gave up after %s (2 x %s budget)", elapsed, sarifReplaceBudget)

	got, readErr := os.ReadFile(target)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(got, previous) {
		t.Fatalf("a failed publish changed the document: %q", got)
	}
}

// TestP7_1GiveUpStaysWithinOneBudget measures the single-site case: the reader
// shares write access, so the mode-inheriting open succeeds and only the rename
// can be blocked. The observed cost must stay near one budget, not two.
func TestP7_1GiveUpStaysWithinOneBudget(t *testing.T) {
	dir := t.TempDir()
	target, previous := seededDocument(t, dir)
	reader := holdWithoutDelete(t, target)
	defer func() { _ = syscall.CloseHandle(reader) }()

	start := time.Now()
	err := writeSARIFSideFile(target, []domain.Capsule{{ID: "gfh_p71one", Status: domain.StatusConfirmed}})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("a held target must fail the publish")
	}
	t.Logf("gave up after %s (one budget is %s)", elapsed.Round(time.Millisecond), sarifReplaceBudget)
	// Slack covers the syscalls and the staging work, not a second budget.
	if elapsed > sarifReplaceBudget+time.Second {
		t.Fatalf("giving up cost %s; only the rename can be blocked here, so it must stay near one budget", elapsed)
	}
	got, readErr := os.ReadFile(target)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(got, previous) {
		t.Fatalf("a failed publish changed the existing document")
	}
	if names := leftovers(t, dir); len(names) != 0 {
		t.Fatalf("a failed publish left temporary entries behind: %v", names)
	}
}

// TestP7_1ClassifiesOnlyShareErrorsAsTransient: ERROR_ACCESS_DENIED is not
// always a race. A permanent failure — here ERROR_PATH_NOT_FOUND on a missing
// directory — must return without consuming the budget, or every broken path
// would stall a run for the whole retry window.
func TestP7_1ClassifiesOnlyShareErrorsAsTransient(t *testing.T) {
	for _, tc := range []struct {
		errno syscall.Errno
		want  bool
	}{
		{errAccessDenied, true},
		{errSharingViolation, true},
		{syscall.Errno(3), false},   // ERROR_PATH_NOT_FOUND
		{syscall.Errno(2), false},   // ERROR_FILE_NOT_FOUND
		{syscall.Errno(112), false}, // ERROR_DISK_FULL
	} {
		if got := transientShareErr(tc.errno); got != tc.want {
			t.Errorf("transientShareErr(%d) = %v, want %v", tc.errno, got, tc.want)
		}
	}

	// And the path really does fail fast: missing parent directory.
	dir := t.TempDir()
	start := time.Now()
	err := writeSARIFSideFile(filepath.Join(dir, "missing", "out.sarif"), nil)
	if err == nil {
		t.Fatal("a missing parent must fail the publish")
	}
	if elapsed := time.Since(start); elapsed > sarifReplaceBudget/2 {
		t.Fatalf("a permanent failure waited %s; only share errors may be retried", elapsed)
	}
}
