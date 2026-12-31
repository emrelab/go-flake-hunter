package gotest

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"github.com/emrelab/go-flake-hunter/internal/policy"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

var (
	hostGoEnvOnce  sync.Once
	hostGoCacheDir string
	hostGoPathDir  string
)

// isolatedCache points os.UserCacheDir at a throwaway directory, so the real
// user cache is never measured or cleaned by a test. Preserving GOCACHE and
// GOPATH avoids rebuilding the Go standard library from cold cache on every
// subprocess test run when HOME/XDG_CACHE_HOME/LocalAppData are redirected.
func isolatedCache(t *testing.T) string {
	t.Helper()
	hostGoEnvOnce.Do(func() {
		if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
			hostGoCacheDir = strings.TrimSpace(string(out))
		}
		if out, err := exec.Command("go", "env", "GOPATH").Output(); err == nil {
			hostGoPathDir = strings.TrimSpace(string(out))
		}
	})
	if hostGoCacheDir != "" {
		t.Setenv("GOCACHE", hostGoCacheDir)
	}
	if hostGoPathDir != "" {
		t.Setenv("GOPATH", hostGoPathDir)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("LocalAppData", filepath.Join(home, "AppData"))
	base, err := os.UserCacheDir()
	if err != nil {
		t.Fatalf("UserCacheDir: %v", err)
	}
	root := filepath.Join(base, "go-flake-hunter", "testbin")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

// cacheEntry writes a sparse file of the given size with an explicit mtime:
// st_size is what the pruner reads, and blocks stay free.
func cacheEntry(t *testing.T, dir, name string, size int64, age time.Duration) string {
	t.Helper()
	path := filepath.Join(dir, name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
	return path
}

func binPathFor(t *testing.T, pkg string) string {
	t.Helper()
	path, err := (&Compiled{Inner: &Exec{}}).binPath(pkg, nil)
	if err != nil {
		t.Fatalf("binPath: %v", err)
	}
	return path
}

// The cache is one entry per (package dir, tags): temp checkouts add entries
// forever (measured 4.1 MB each, none ever removed). Above the cap the oldest
// entries go first, and growth stops.
func TestBinCachePrunesOldEntriesAboveTheCap(t *testing.T) {
	root := isolatedCache(t)
	oldest := cacheEntry(t, root, "1.test", 100<<20, 3*time.Hour)
	middle := cacheEntry(t, root, "2.test", 100<<20, 2*time.Hour)
	newest := cacheEntry(t, root, "3.test", 100<<20, 1*time.Hour)

	binPathFor(t, t.TempDir())

	if _, err := os.Stat(oldest); !os.IsNotExist(err) {
		t.Fatalf("the oldest entry must be evicted above the cap: %v", err)
	}
	for _, keep := range []string{middle, newest} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("a newer entry was evicted before the capacity allowed it: %v", err)
		}
	}
	// 300 MiB - 100 MiB is under the 256 MiB cap: exactly one eviction.
	if _, err := os.Stat(middle); err != nil {
		t.Fatalf("the second entry must survive once the total fits: %v", err)
	}
}

// A binary written moments ago may belong to another go-flake-hunter that is
// building or executing it right now.
func TestBinCacheKeepsFreshEntries(t *testing.T) {
	root := isolatedCache(t)
	fresh := cacheEntry(t, root, "4.test", maxTestBinaryCacheBytes+1, 0)

	binPathFor(t, t.TempDir())

	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("an entry written inside the grace window was evicted: %v", err)
	}
}

// The entry this process is about to write is never a candidate, even when it
// is old and the cache is over the cap.
func TestBinCacheNeverEvictsItsOwnEntry(t *testing.T) {
	root := isolatedCache(t)
	c := &Compiled{Inner: &Exec{}}
	pkg := t.TempDir()
	// Materialise the path this package maps to, aged like a stale build.
	path, err := c.binPath(pkg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, 200<<20); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
	other := cacheEntry(t, root, "5.test", 200<<20, 48*time.Hour)

	// A second process (fresh Compiled) prunes while asking for the same entry.
	if _, err := (&Compiled{Inner: &Exec{}}).binPath(pkg, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the entry the caller is about to use was evicted: %v", err)
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatalf("the cache stayed over the cap: %v", err)
	}
}

// A cleanup that cannot delete must not fail the run, and must not touch files
// this tool does not own.
func TestBinCacheCleanupIsBestEffortAndScoped(t *testing.T) {
	root := isolatedCache(t)
	foreign := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(foreign, []byte("user file"), 0o644); err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(root, "keepme")
	if err := os.Mkdir(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	cacheEntry(t, root, "6.test", maxTestBinaryCacheBytes+1, time.Hour)

	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })

	path := binPathFor(t, t.TempDir())
	if path == "" {
		t.Fatal("binPath must not fail because the cache cannot be cleaned")
	}
	for _, keep := range []string{foreign, subdir} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("cleanup touched a file it does not own: %v", err)
		}
	}
}

// Two engines over two packages share one cache directory. Each must build and
// run its own binary; neither may delete the other's work.
func TestCompiledConcurrentRunsShareTheCache(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	t.Setenv("GOFLAGS", "")
	isolatedCache(t)

	pkg := func(name string) string {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "go.mod"), "module "+name+"\n\ngo 1.21\n")
		writeFile(t, filepath.Join(dir, name+"_test.go"), fmt.Sprintf(`package %s

import "testing"

func TestPass(t *testing.T) {}
`, name))
		return dir
	}
	dirs := []string{pkg("conc1"), pkg("conc2")}

	var wg sync.WaitGroup
	errs := make([]error, len(dirs))
	for i, dir := range dirs {
		wg.Add(1)
		go func(i int, dir string) {
			defer wg.Done()
			c := &Compiled{Inner: &Exec{}}
			_, errs[i] = c.Run(context.Background(), domain.RunSpec{Package: dir, RunRegex: "^TestPass$", Count: 1})
		}(i, dir)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("concurrent run %d: %v", i, err)
		}
	}
}

// A build that fails must not leave the next run reading a stale or partial
// binary as a result.
func TestCompiledRecoversAfterABuildFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	t.Setenv("GOFLAGS", "")
	isolatedCache(t)
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module recover\n\ngo 1.21\n")
	testFile := filepath.Join(dir, "recover_test.go")
	writeFile(t, testFile, "package recover\n\nfunc TestBroken(t *testing.T) { thisIsASyntaxError }\n")

	spec := domain.RunSpec{Package: dir, RunRegex: "^TestPass$", Count: 1, Timeout: 60 * time.Second}
	res, err := (&Compiled{Inner: &Exec{}}).Run(context.Background(), spec)
	if err != nil {
		t.Fatalf("a build failure is data, not an error: %v", err)
	}
	if !res.BuildFailed {
		t.Fatalf("expected BuildFailed, got state=%s", res.State)
	}

	writeFile(t, testFile, "package recover\n\nimport \"testing\"\n\nfunc TestPass(t *testing.T) {}\n")
	res, err = (&Compiled{Inner: &Exec{}}).Run(context.Background(), spec)
	if err != nil {
		t.Fatalf("the run after the fix: %v", err)
	}
	if !res.Passed("TestPass") || res.State != domain.RunPassed {
		t.Fatalf("a stale binary was used: state=%s status=%v", res.State, res.Status("TestPass"))
	}
}

// The warm path must stay the same path: that is the whole reuse contract.
func TestBinCacheKeepsTheWarmPathStable(t *testing.T) {
	isolatedCache(t)
	pkg := t.TempDir()
	first := binPathFor(t, pkg)
	if err := os.WriteFile(first, []byte("warm"), 0o644); err != nil {
		t.Fatal(err)
	}
	second := binPathFor(t, pkg)
	if first != second {
		t.Fatalf("the same package and tags must map to the same path: %q vs %q", first, second)
	}
	if _, err := os.Stat(second); err != nil {
		t.Fatalf("the warm entry disappeared: %v", err)
	}
	if !strings.HasSuffix(second, ".test") && !strings.HasSuffix(second, ".test.exe") {
		t.Errorf("unexpected entry name %q", second)
	}
}

// An OS process holding a cache lease can disappear without running any defer.
// Waiters must still be able to cancel, then acquire the same lease after death.
func TestBinLeaseSurvivesOwnerDeath(t *testing.T) {
	if bin := os.Getenv("GFH_TEST_LEASE_OWNER"); bin != "" {
		f, err := policy.LockFile(t.Context(), binLockPath(bin), true)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		fmt.Println("lease ready")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	bin := filepath.Join(isolatedCache(t), "abcd.test")
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBinLeaseSurvivesOwnerDeath$")
	cmd.Env = append(os.Environ(), "GFH_TEST_LEASE_OWNER="+bin)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	scanner := bufio.NewScanner(out)
	if !scanner.Scan() || scanner.Text() != "lease ready" {
		t.Fatal("child failed before acquiring lease")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if f, err := policy.LockFile(ctx, binLockPath(bin), true); !errors.Is(err, context.DeadlineExceeded) {
		if f != nil {
			_ = f.Close()
		}
		t.Fatalf("contested lease: %v", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("child survived Kill")
	}
	ctx, cancel = context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	f, err := policy.LockFile(ctx, binLockPath(bin), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// Nested self-hunts can hash a child fixture into the same .lease-XX stripe the
// parent test binary holds. Shared reader leases let parent and child proceed
// concurrently while still blocking pruneTestBinDir's exclusive eviction lock
// until every active reader closes its lease.
func TestBinLeaseSharedAllowsNestedHoldersAndBlocksPruner(t *testing.T) {
	root := isolatedCache(t)
	parentBin := filepath.Join(root, "10aa.test")
	childBin := filepath.Join(root, "20aa.test")
	if binLockPath(parentBin) != binLockPath(childBin) {
		t.Fatalf("expected colliding lease stripe: %q vs %q", binLockPath(parentBin), binLockPath(childBin))
	}
	staleSameStripe := cacheEntry(t, root, "30aa.test", maxTestBinaryCacheBytes+1, 2*time.Hour)
	staleOtherStripe := cacheEntry(t, root, "30bb.test", maxTestBinaryCacheBytes+1, 3*time.Hour)

	parentLease, err := policy.LockFileShared(t.Context(), binLockPath(parentBin), true)
	if err != nil {
		t.Fatalf("parent shared lease: %v", err)
	}
	defer func() { _ = parentLease.Close() }()

	childCtx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	childLease, err := policy.LockFileShared(childCtx, binLockPath(childBin), true)
	if err != nil {
		t.Fatalf("nested child shared lease deadlocked on parent stripe: %v", err)
	}
	defer func() { _ = childLease.Close() }()

	// Pruning while both readers hold .lease-aa must evict the unheld .lease-bb
	// entry and keep the active .lease-aa entry intact.
	pruneTestBinDir(root, parentBin)
	if _, err := os.Stat(staleOtherStripe); !os.IsNotExist(err) {
		t.Fatalf("unheld stripe entry should be evicted: %v", err)
	}
	if _, err := os.Stat(staleSameStripe); err != nil {
		t.Fatalf("active shared-lease stripe entry was evicted while both readers held it: %v", err)
	}

	// Closing only one reader must still keep the stripe protected.
	if err := parentLease.Close(); err != nil {
		t.Fatal(err)
	}
	pruneTestBinDir(root, parentBin)
	if _, err := os.Stat(staleSameStripe); err != nil {
		t.Fatalf("active shared-lease stripe entry was evicted while child reader still held it: %v", err)
	}

	// Once the last reader closes its lease, pruning can acquire LOCK_EX and evict.
	if err := childLease.Close(); err != nil {
		t.Fatal(err)
	}
	pruneTestBinDir(root, parentBin)
	if _, err := os.Stat(staleSameStripe); !os.IsNotExist(err) {
		t.Fatalf("entry survived pruning after all shared leases closed: %v", err)
	}
}
