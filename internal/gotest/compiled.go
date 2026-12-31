package gotest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/domain"
	"github.com/emrelab/go-flake-hunter/internal/policy"
)

// Compiled builds the test binary once with `go test -c` and executes it
// directly, piping stdout through `go tool test2json`. It is used ONLY when
// spec.Source == ""; witness installs (Source != "") fall back to Exec so the
// generated-witness path stays byte-identical to today.
//
// go test -c is already incremental via Go's build cache (0.05 s warm), so
// rebuilding before every run keeps Go's own invalidation and adds no staleness
// logic of our own.
type Compiled struct {
	Inner *Exec

	// ReuseBinaries opts into reusing each package's compiled test binary for
	// the lifetime of this runner (experimental --assume-immutable-source).
	// Call Close when finished to remove the private temp directory.
	ReuseBinaries bool

	importPathMu sync.Mutex
	importPaths  map[string]string

	builtMu sync.Mutex
	built   map[string]os.FileInfo

	// Stable test binary path per (package dir, tags) — same output path
	// lets Go reuse the link action; changing -o forces a full relink.
	binDirOnce sync.Once
	binDir     string
	binDirErr  error

	// Memoized test2json binary path; `go tool -n test2json` prints the binary
	// without running it. Fallback to "go tool test2json" if resolution fails.
	t2jOnce   sync.Once
	t2jPath   string
	t2jDirect bool

	// Effective GOFLAGS, resolved once per process and ONLY on success.
	// Test-runtime flags there (-skip, -run, ...) are forwarded by the go
	// command to the test binary; a direct binary run would silently drop
	// them, so such runs fall back to Exec instead.
	//
	// A failed or cancelled discovery is not cached: caching "" would claim
	// "no runtime flags" for the rest of the process on the strength of an
	// error, and caching it behind a sync.Once made the mistake permanent.
	goflagsMu    sync.Mutex
	goflagsValue string
	goflagsKnown bool
	goflagsWait  chan struct{}
}

var _ Runner = (*Compiled)(nil)

// Discover lists tests and seeds the importPath cache from the structured list output.
func (c *Compiled) Discover(ctx context.Context, pkgDir string) ([]domain.TestID, error) {
	tests, err := c.Inner.Discover(ctx, pkgDir)
	if err == nil && len(tests) > 0 && tests[0].Package != "" {
		key := filepath.Clean(pkgDir)
		c.importPathMu.Lock()
		if c.importPaths == nil {
			c.importPaths = make(map[string]string)
		}
		c.importPaths[key] = tests[0].Package
		c.importPathMu.Unlock()
	}
	return tests, err
}

// Run executes the compiled test binary directly.
func (c *Compiled) Run(ctx context.Context, spec domain.RunSpec) (*domain.RunResult, error) {
	// Three cases need the go tool itself:
	//   - witness installs (Source != ""): the generated file must be built by
	//     the same path as today, byte for byte.
	//   - -race: it needs its own build (`go test -c -race`), and the search
	//     never runs under race — this is one witness confirmation, not a hot
	//     path, so paying the tool's planning cost here is the right trade.
	//   - spec.Env non-empty: environment overrides may affect both build and
	//     runtime (e.g. GOFLAGS, CGO_ENABLED, GOEXPERIMENT), so Exec guarantees
	//     full parity without impacting the hot order/repeat/parallel paths.
	if spec.Source != "" || spec.Race || len(spec.Env) > 0 {
		return c.Inner.Run(ctx, spec)
	}
	// GOFLAGS can carry test-selection flags the go command forwards to the
	// test binary. Replaying the binary without them runs a different test set
	// (measured: GOFLAGS=-skip=TestX made the fast path report a flake the slow
	// path cannot even run). Parity beats speed here.
	slow, err := c.hasRuntimeTestFlags(ctx)
	if err != nil {
		return nil, err
	}
	if slow {
		return c.Inner.Run(ctx, spec)
	}

	// Fill defaults exactly like Exec.Run does.
	if spec.Timeout <= 0 && c.Inner.RunTimeout > 0 {
		spec.Timeout = c.Inner.RunTimeout
	}
	spec = spec.WithDefaults()

	// Lock the package directory.
	ctx, release, err := policy.Locked(ctx, spec.Package)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, domain.Wrap(domain.ErrInternal, "could not acquire lock: %v", err)
	}
	defer release()

	// Race is handled above by delegating to Exec: it needs its own build.
	// Stable binary path in user cache dir. The path must be stable across runs
	// or Go relinks (link cache is keyed by output path); the file is overwritten
	// in place, so nothing accumulates beyond one entry per package.
	bin, err := c.binPath(spec.Package, spec.Tags)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return c.Inner.Run(ctx, spec)
	}

	// Keep this cache entry leased from before the build through process cleanup.
	// Same-package runs are already serialized by policy.Locked above; a shared
	// stripe lease blocks pruneTestBinDir's exclusive lock without self-deadlocking
	// when a nested child run hashes to the same .lease-XX bucket as its parent.
	lease, err := policy.LockFileShared(ctx, binLockPath(bin), true)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return c.Inner.Run(ctx, spec)
	}
	defer func() { _ = lease.Close() }()

	// Build the test binary with `go test -c`, unless ReuseBinaries already
	// built this exact binary file for the current hunt.
	goBin := c.Inner.goBin()
	reuse := false
	if c.ReuseBinaries {
		c.builtMu.Lock()
		prev := c.built[bin]
		c.builtMu.Unlock()
		if prev != nil {
			if fi, stErr := os.Stat(bin); stErr == nil && os.SameFile(prev, fi) && fi.Size() == prev.Size() && fi.ModTime().Equal(prev.ModTime()) {
				reuse = true
			}
		}
	}
	if !reuse {
		buildArgs := []string{"test", "-c", "-o", bin, "."}
		if len(spec.Tags) > 0 {
			buildArgs = append(buildArgs, "-tags", formatBuildTags(spec.Tags))
		}
		build := commandContext(ctx, goBin, buildArgs...)
		build.Dir = spec.Package

		var buildBuf bytes.Buffer
		build.Stdout = &buildBuf
		build.Stderr = &buildBuf

		buildErr := build.Run()

		// Context cancellation takes precedence.
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		if buildErr != nil {
			var exitErr *exec.ExitError
			if !errors.As(buildErr, &exitErr) {
				// Could not start go at all (missing, bad dir).
				return nil, domain.Wrap(domain.ErrInternal, "could not start go test -c (%s)", spec.Package)
			}
			// Build failed (non-zero exit from go test -c). vet failures also appear here.
			return &domain.RunResult{
				Spec:        spec,
				BuildFailed: true,
				BuildOutput: Normalize(buildBuf.String()),
				State:       domain.RunIncomplete,
			}, nil
		}
		if c.ReuseBinaries {
			if fi, stErr := os.Stat(bin); stErr == nil {
				c.builtMu.Lock()
				if c.built == nil {
					c.built = make(map[string]os.FileInfo)
				}
				c.built[bin] = fi
				c.builtMu.Unlock()
			}
		}
	}

	// Prepare test binary arguments. -test.paniconexit0 is MANDATORY: without it
	// a test calling os.Exit(0) just ends the process, so the last round has no
	// terminal event at all. With it the call panics and the stack lands in the
	// output. test2json still emits no fail event for that panic (cmd/go
	// synthesizes it), which is why Run upgrades any started-but-unfinished
	// test below instead of trusting the stream.
	args := []string{
		// =test2json makes the framework mark its own result lines, so a test
		// that PRINTS "--- FAIL: TestX" stays an output event. Plain -test.v
		// let such output become a fail event (measured: a passing test read as
		// broken).
		"-test.v=test2json",
		"-test.paniconexit0",
		"-test.count", strconv.Itoa(spec.Count),
		"-test.timeout", spec.Timeout.String(),
	}
	if spec.RunRegex != "" {
		args = append(args, "-test.run", spec.RunRegex)
	}
	if spec.Parallel > 0 {
		args = append(args, "-test.parallel", strconv.Itoa(spec.Parallel))
	}
	if spec.CPU > 0 {
		args = append(args, "-test.cpu", strconv.Itoa(spec.CPU))
	}
	if spec.ShuffleSeed != 0 {
		args = append(args, "-test.shuffle", strconv.FormatInt(spec.ShuffleSeed, 10))
	}
	if c.Inner.Short || spec.Short {
		args = append(args, "-test.short")
	}

	// Run the test binary with a context that has slack so Go's own -timeout fires first.
	runCtx, cancel := context.WithTimeout(ctx, spec.Timeout+ctxSlack)
	defer cancel()

	run := commandContext(runCtx, bin, args...)
	run.Dir = spec.Package
	run.Env = append(os.Environ(), spec.Env...)

	var stdout, stderr bytes.Buffer
	run.Stdout = &stdout
	run.Stderr = &stderr

	start := time.Now()
	runErr := run.Run()
	elapsed := time.Since(start)

	// The run owns its process group: the direct child's exit says nothing
	// about what a test left running. Kill the group before returning, so a
	// descendant cannot reach the next run. On a finished tree this is a no-op.
	defer terminateRun(run)

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if errors.Is(runErr, exec.ErrWaitDelay) {
		return nil, domain.Wrap(domain.ErrIncomplete, "%s left output pipes open after exit", spec.Package)
	}

	exitCode := 0
	if runErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			return nil, domain.Wrap(domain.ErrInternal, "could not start go test binary (%s)", spec.Package)
		}
		exitCode = exitErr.ExitCode()
	}

	// testing's alarm panics before the outer context expires. Its stderr
	// traceback distinguishes that interruption from a test's own failure.
	timedOut := runCtx.Err() == context.DeadlineExceeded || exitCode == 2 &&
		bytes.Contains(stderr.Bytes(), []byte("panic: test timed out after "+spec.Timeout.String()+"\n")) &&
		bytes.Contains(stderr.Bytes(), []byte("\ntesting.(*M).startAlarm."))

	// Get import path for test2json -p flag (memoized via inner).
	ip, err := c.importPath(ctx, spec.Package)
	if err != nil {
		ip = ""
	}

	// Pipe ONLY stdout through test2json. go test pipes stdout to test2json and
	// passes stderr through untouched; combining them turns a test's stderr
	// writes into JSON frames. We keep stderr for BuildOutput/tail only.
	//
	// The binary's stdout is TEXT: only the conversion turns it into events.
	// A failed conversion therefore has no verdict at all — parsing the raw
	// text yields zero events and the exit code then reads as a green run.
	// (Measured: cancelling during conversion produced "missing results", and
	// exit 0 with no events read as passed.)
	if ip == "" {
		return nil, domain.Wrap(domain.ErrIncomplete, "%s: import path unknown; test2json conversion skipped", spec.Package)
	}
	t2jPath, direct := c.test2jsonPath()
	t2jCmd, t2jArgs := t2jPath, []string{"-p", ip}
	if !direct {
		t2jCmd, t2jArgs = goBin, []string{"tool", "test2json", "-p", ip}
	}
	// commandContext returns a platform-specific type (the Windows variant
	// carries a Job Object), so it is used inline rather than assigned to
	// *exec.Cmd.
	stream := new(eventCapture)
	// Keep test2json's own diagnostics, bounded. Without them the error said only
	// "conversion failed", which sent one investigation to the wrong layer: the
	// tool's stderr is what names the real cause.
	t2jErr := &cappedBuffer{limit: 2048}
	err = retryConverter(ctx, func() error {
		t2j := commandContext(ctx, t2jCmd, t2jArgs...)
		t2j.Dir = spec.Package
		t2j.Stdin = bytes.NewReader(stdout.Bytes())
		t2j.Stdout = stream
		t2j.Stderr = t2jErr
		return t2j.Run()
	})
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		detail := strings.TrimSpace(t2jErr.String())
		if detail == "" {
			detail = "no stderr"
		}
		return nil, domain.Wrap(domain.ErrIncomplete,
			"%s: test2json conversion failed; the run has no verdict (%v): %s",
			spec.Package, err, firstLines(detail, 3))
	}
	res, perr := stream.finish(spec, exitCode, elapsed, timedOut)
	if perr != nil {
		if errors.Is(perr, domain.ErrUsage) {
			return nil, perr
		}
		return nil, domain.Wrap(domain.ErrInternal, "could not read test2json output (%s): %s", spec.Package, tail(stderr.String(), 2))
	}
	if timedOut {
		return res, domain.Wrap(domain.ErrIncomplete, "%s: test timed out", spec.Package)
	}

	// test2json limitation: it does not emit a terminal event for a test the
	// binary never finished (panic, os.Exit, runtime.Goexit). cmd/go covers
	// those by synthesizing a failure for each started-but-unfinished test.
	// Use actual Started vs Terminal counts so completed passing tests from
	// earlier rounds are never turned into failures and unstarted rounds are
	// never invented.
	if exitCode != 0 {
		var unfinished []string
		for _, name := range res.Order {
			if started := stream.started(name); started > res.Terminal[name] {
				o := res.Outcomes[name]
				o.Status = domain.StatusFail
				res.Outcomes[name] = o
				res.Terminal[name] = started
				unfinished = append(unfinished, name)
			}
		}
		// Attach stderr panic diagnostics only when uniquely attributable to
		// one crashing test, never to unrelated passing tests.
		if diag := Normalize(strings.TrimSpace(stderr.String())); diag != "" {
			var target string
			if len(unfinished) == 1 {
				target = unfinished[0]
			} else if len(unfinished) == 0 && bytes.Contains(stderr.Bytes(), []byte("panic:")) {
				var failed []string
				for _, name := range res.Order {
					if res.Outcomes[name].Status == domain.StatusFail {
						failed = append(failed, name)
					}
				}
				if len(failed) == 1 {
					target = failed[0]
				}
			}
			if target != "" {
				o := res.Outcomes[target]
				if !strings.Contains(o.Output, diag) {
					if o.Output != "" && !strings.HasSuffix(o.Output, "\n") {
						o.Output += "\n"
					}
					o.Output += diag + "\n"
					res.Outcomes[target] = o
				}
			}
		}
	}
	// Recompute state if any test was upgraded to fail.
	for _, outcome := range res.Outcomes {
		if outcome.Status == domain.StatusFail {
			if res.State != domain.RunTestFailed && res.State != domain.RunPackageFailed {
				res.State = domain.RunTestFailed
			}
			break
		}
	}

	// test2json never emits a package-level event; cmd/go synthesizes it from
	// the process exit status. parseEvents therefore sees "incomplete" for every
	// Compiled run, and a TestMain that exits non-zero while every test passes
	// would read as "scan cut short" (exit 7, package skipped) instead of
	// "package failed" (exit 7, but with the verdict). Derive it the way cmd/go
	// does, and only when the run was not actually cut short.
	if res.State == domain.RunIncomplete && exitCode >= 0 {
		if exitCode == 0 {
			res.State = domain.RunPassed
		} else {
			res.State = domain.RunPackageFailed
			for _, outcome := range res.Outcomes {
				if outcome.Status == domain.StatusFail {
					res.State = domain.RunTestFailed
					break
				}
			}
		}
	}

	return finalizeRun(res, spec.Package, exitCode, timedOut, stderr.Bytes())
}

func retryConverter(ctx context.Context, run func() error) error {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := run()
		var pathErr *os.PathError
		if attempt == 3 || !errors.As(err, &pathErr) || pathErr.Op != "fork/exec" || !isTextBusy(err) {
			return err
		}
		// shortcut: brief cache writes only, use a stable private copy if contention persists.
		timer := time.NewTimer(20 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// TestBinCachePath returns the compiled runner's binary cache directory path
// without creating it.
func TestBinCachePath() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "go-flake-hunter", "testbin"), nil
}

// binPath returns a stable binary path in the user cache directory for the
// given package and tags. Same (dir, tags) -> same path, so Go reuses the
// link action. Different (dir, tags) -> different paths.
func (c *Compiled) binPath(pkgDir string, tags []string) (string, error) {
	h := fnv.New64a()
	h.Write([]byte(filepath.Clean(pkgDir)))
	h.Write([]byte{0})
	h.Write([]byte(strings.Join(tags, ",")))
	name := fmt.Sprintf("%x.test", h.Sum64())
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	c.binDirOnce.Do(func() {
		if c.ReuseBinaries {
			root, err := os.MkdirTemp("", "gfh-hunt-bin-*")
			if err != nil {
				c.binDirErr = err
				return
			}
			if err := os.Chmod(root, 0o700); err != nil {
				_ = os.RemoveAll(root)
				c.binDirErr = err
				return
			}
			c.binDir = root
			return
		}
		root, err := TestBinCachePath()
		if err != nil {
			c.binDirErr = err
			return
		}
		if err := os.MkdirAll(root, 0o700); err != nil {
			c.binDirErr = err
			return
		}
		c.binDir = root
		// Best-effort prune on first cache access (no active binary to protect yet).
		pruneTestBinDir(root, filepath.Join(root, name))
	})
	if c.binDirErr != nil {
		return "", c.binDirErr
	}
	return filepath.Join(c.binDir, name), nil
}

// Close removes the private temporary binary directory created by ReuseBinaries.
func (c *Compiled) Close() error {
	c.builtMu.Lock()
	clear(c.built)
	c.builtMu.Unlock()
	if !c.ReuseBinaries || c.binDir == "" {
		return nil
	}
	return os.RemoveAll(c.binDir)
}

// maxTestBinaryCacheBytes bounds the compiled runner's binary cache.
//
// One entry per (package dir, tags) means every temporary checkout adds an
// entry forever: measured 4.1 MB per checkout on this repository, 12.4 MB after
// three — none of them ever removed. The cache earns its keep (a warm rebuild
// reuses Go's link action), so the answer is a bound, not a removal.
const maxTestBinaryCacheBytes = 256 << 20

// Keep recent entries warm even when they are idle.
const binCacheGrace = 15 * time.Minute

// A bounded set of permanent lock files shares the binary cache namespace
// across processes, including processes with different temporary directories.
func binLockPath(bin string) string {
	key, _, _ := strings.Cut(filepath.Base(bin), ".")
	name := "0" + key
	return filepath.Join(filepath.Dir(bin), ".lease-"+name[len(name)-2:])
}

// pruneTestBinDir keeps the cache under maxTestBinaryCacheBytes by deleting the
// least recently written entries, oldest first. Best effort on purpose: a cache
// that cannot be cleaned costs disk space, never a run. keep is the entry this
// process is about to write; foreign files and non-regular entries are left
// alone.
func pruneTestBinDir(dir, keep string) {
	// One snapshot at a time prevents concurrent pruners from over-evicting.
	pruner, err := policy.LockFile(context.Background(), filepath.Join(dir, ".prune"), false)
	if err != nil || pruner == nil {
		return
	}
	defer func() { _ = pruner.Close() }()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type entry struct {
		path string
		size int64
		info os.FileInfo
	}
	var files []entry
	var total int64
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || (!strings.HasSuffix(name, ".test") && !strings.HasSuffix(name, ".test.exe")) {
			continue
		}
		// Only the lower-case hexadecimal keys emitted by binPath are ours.
		key := strings.TrimSuffix(strings.TrimSuffix(name, ".exe"), ".test")
		hash, err := strconv.ParseUint(key, 16, 64)
		if err != nil || strconv.FormatUint(hash, 16) != key {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		fullPath := filepath.Join(dir, name)
		files = append(files, entry{fullPath, info.Size(), info})
		total += info.Size()
	}
	if total <= maxTestBinaryCacheBytes {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].info.ModTime().Before(files[j].info.ModTime()) })
	cutoff := time.Now().Add(-binCacheGrace)
	for _, f := range files {
		if total <= maxTestBinaryCacheBytes {
			return
		}
		if f.path == keep || f.info.ModTime().After(cutoff) {
			continue
		}
		lease, err := policy.LockFile(context.Background(), binLockPath(f.path), false)
		if err != nil || lease == nil {
			continue
		}
		current, err := os.Lstat(f.path)
		if err == nil && os.SameFile(f.info, current) && current.Size() == f.size &&
			current.ModTime().Equal(f.info.ModTime()) && os.Remove(f.path) == nil {
			total -= f.size
		}
		_ = lease.Close()
	}
}

// test2jsonPath resolves the test2json binary path once. `go tool -n test2json`
// prints the binary path without running it. If resolution fails, it falls back
// to running test2json through the go binary (direct=false).
//
// The argument order is load-bearing: `go -n tool ...` is not a valid command
// (Go 1.26+: "flag provided but not defined: -n"), so the old spelling left
// every run on the slow fallback and the documented speed-up never shipped.
// Resolution runs on Background on purpose: the result is memoized for the
// whole process, so one caller's cancellation must not poison it.
func (c *Compiled) test2jsonPath() (path string, direct bool) {
	c.t2jOnce.Do(func() {
		goBin := c.Inner.goBin()
		cmd := commandContext(context.Background(), goBin, "tool", "-n", "test2json")
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		if cmd.Run() == nil {
			p := strings.TrimSpace(out.String())
			if p != "" {
				if _, err := os.Stat(p); err == nil {
					c.t2jPath = p
					c.t2jDirect = true
					return
				}
			}
		}
		c.t2jDirect = false
	})
	return c.t2jPath, c.t2jDirect
}

// hasRuntimeTestFlags reports whether the effective GOFLAGS carries a flag that
// the direct binary path cannot prove it preserves. Selection flags and -exec
// are known counterexamples, while malformed and toolchain-specific flags can
// also make `go test` fail differently from `go test -c`. Correctness wins over
// the fast path: any non-empty GOFLAGS is delegated to the go command, which
// parses, validates and applies the complete option set itself.
//
// A discovery failure is not an answer: it returns the context error when the
// caller was cancelled, and asks for the slow path when the value simply could
// not be read.
func (c *Compiled) hasRuntimeTestFlags(ctx context.Context) (bool, error) {
	flags, known, err := c.effectiveGOFLAGS(ctx)
	if err != nil {
		return false, err
	}
	if !known {
		// `go env` failed for its own reasons (not a cancellation): we cannot
		// prove the direct binary run is equivalent, so do not take it.
		return true, nil
	}
	tokens, err := splitGOFLAGS(flags)
	if err != nil {
		// An unterminated quote makes the go command itself reject the
		// command; a direct binary run would instead ignore the flags. Be
		// conservative: let the go command produce its own error.
		return true, nil
	}
	return len(tokens) > 0, nil
}

// splitGOFLAGS parses $GOFLAGS the way the go command does
// (cmd/internal/quoted.Split): fields split on space, tab, newline or CR, and a
// field that STARTS with ' or " runs to the matching quote. There is no
// unescaping inside quotes.
//
// strings.Fields was not that parser. `GOFLAGS='-exec=/shim'` — a form the go
// command accepts — reached the check with the quotes still attached, so it did
// not look like a flag, the fast path ran the binary directly, and the wrapper
// (which sets an env var the test reads) was silently skipped: measured, that
// produced a false confirmed env capsule where `go test` reports a failure.
func splitGOFLAGS(s string) ([]string, error) {
	isSpace := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
	var fields []string
	for len(s) > 0 {
		for len(s) > 0 && isSpace(s[0]) {
			s = s[1:]
		}
		if len(s) == 0 {
			break
		}
		if s[0] == '"' || s[0] == '\'' {
			quote := s[0]
			s = s[1:]
			i := 0
			for i < len(s) && s[i] != quote {
				i++
			}
			if i >= len(s) {
				return nil, fmt.Errorf("unterminated %c string", quote)
			}
			fields = append(fields, s[:i])
			s = s[i+1:]
			continue
		}
		i := 0
		for i < len(s) && !isSpace(s[i]) {
			i++
		}
		fields = append(fields, s[:i])
		s = s[i:]
	}
	return fields, nil
}

// effectiveGOFLAGS returns the value `go env` reports, memoized only after a
// successful read. known=false means "could not read"; the caller must then
// behave as if the value were unknown rather than empty.
func (c *Compiled) effectiveGOFLAGS(ctx context.Context) (value string, known bool, err error) {
	for {
		c.goflagsMu.Lock()
		if c.goflagsKnown {
			value := c.goflagsValue
			c.goflagsMu.Unlock()
			return value, true, nil
		}
		if wait := c.goflagsWait; wait != nil {
			c.goflagsMu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return "", false, ctx.Err()
			}
		}
		if err := ctx.Err(); err != nil {
			c.goflagsMu.Unlock()
			return "", false, err
		}
		wait := make(chan struct{})
		c.goflagsWait = wait
		c.goflagsMu.Unlock()

		cmd := commandContext(ctx, c.Inner.goBin(), "env", "GOFLAGS")
		out, runErr := cmd.Output()

		c.goflagsMu.Lock()
		if runErr == nil {
			c.goflagsValue = strings.TrimSpace(string(out))
			c.goflagsKnown = true
		}
		value, known = c.goflagsValue, c.goflagsKnown
		c.goflagsWait = nil
		close(wait)
		c.goflagsMu.Unlock()

		if runErr != nil {
			if err := ctx.Err(); err != nil {
				// Cancellation and deadline keep their identity and are never
				// cached: the next caller may run with a live context.
				return "", false, err
			}
			return "", false, nil
		}
		return value, known, nil
	}
}

// importPath resolves and memoizes the module import path for a directory,
// delegating to the inner Exec's exported helper.
func (c *Compiled) importPath(ctx context.Context, pkgDir string) (string, error) {
	key := filepath.Clean(pkgDir)
	c.importPathMu.Lock()
	if c.importPaths == nil {
		c.importPaths = make(map[string]string)
	}
	if ip, ok := c.importPaths[key]; ok {
		c.importPathMu.Unlock()
		return ip, nil
	}
	c.importPathMu.Unlock()

	ip, err := c.Inner.importPath(ctx, pkgDir)
	if err != nil {
		return "", err
	}

	c.importPathMu.Lock()
	c.importPaths[key] = ip
	c.importPathMu.Unlock()
	return ip, nil
}

// cappedBuffer keeps the first limit bytes written to it and remembers that it
// dropped the rest. It always reports a full write: a child that saw a short
// write would fail for our reason, not its own.
type cappedBuffer struct {
	buf     bytes.Buffer
	limit   int
	dropped bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	room := c.limit - c.buf.Len()
	if room <= 0 {
		c.dropped = true
		return len(p), nil
	}
	if len(p) > room {
		c.buf.Write(p[:room])
		c.dropped = true
		return len(p), nil
	}
	c.buf.Write(p)
	return len(p), nil
}

func (c *cappedBuffer) String() string {
	if c.dropped {
		return c.buf.String() + " [truncated]"
	}
	return c.buf.String()
}
