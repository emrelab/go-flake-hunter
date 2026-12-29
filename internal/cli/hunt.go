package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/capsule"
	"github.com/emrelab/go-flake-hunter/internal/compile"
	"github.com/emrelab/go-flake-hunter/internal/domain"
	"github.com/emrelab/go-flake-hunter/internal/evidence"
	"github.com/emrelab/go-flake-hunter/internal/facts"
	"github.com/emrelab/go-flake-hunter/internal/gotest"
	"github.com/emrelab/go-flake-hunter/internal/policy"
	"github.com/emrelab/go-flake-hunter/internal/probe"
	"github.com/emrelab/go-flake-hunter/internal/report"
)

// huntOptions are the flags shared by `hunt` and `repro`.
type huntOptions struct {
	format   string
	progress string
	// sarifPath (--sarif): a SARIF 2.1.0 document is written to this file in
	// addition to whatever --format prints. The GitHub Action needs both —
	// markdown for the job summary, SARIF for code scanning — from ONE run;
	// a second hunt would double the budget.
	sarifPath             string
	repeat                int
	dir                   string
	seeds                 int
	budget                int
	timeout               time.Duration
	runTimeout            time.Duration
	verbose               bool
	failOnFlake           bool
	race                  bool
	short                 bool
	fast                  bool // --fast (default true): run the built test binary directly
	assumeImmutableSource bool // --assume-immutable-source (hunt-only, experimental): reuse test binaries for one hunt
	// polluterPkg is the user-typed suspect for the two-binary engine (#6);
	// polluterDir is it resolved, empty when the flag is absent.
	polluterPkg string
	polluterDir string
}

// addFlags registers the shared flags on fs, so hunt and repro cannot drift
// apart in name, default or help text.
func (o *huntOptions) addFlags(fs *flag.FlagSet) {
	fs.StringVar(&o.progress, "progress", "auto", "progress on stderr: auto|plain|off (auto hides progress for structured formats)")
	fs.StringVar(&o.format, "format", "text", "output format: text|json|markdown|sarif")
	fs.StringVar(&o.sarifPath, "sarif", "", "also write a SARIF 2.1.0 document to this file (any --format)")
	fs.IntVar(&o.repeat, "repeat", probe.DefaultRepeatCount, "repeat count for -count")
	fs.StringVar(&o.dir, "capsule-dir", "", "capsule directory (default <pkg>/.go-flake-hunter)")
	fs.IntVar(&o.seeds, "seeds", 0, "shuffle seed count (0 = default 12)")
	fs.DurationVar(&o.timeout, "timeout", policy.DefaultMaxWall, "total time budget, checked between runs; 0 uses the default; one in-flight run may overshoot by its own --run-timeout")
	fs.DurationVar(&o.runTimeout, "run-timeout", 0, "per-run ceiling for one go test (0 = default 2m); raise it for packages whose own suite is slower")
	fs.IntVar(&o.budget, "budget", policy.DefaultMaxRuns, "total go test run budget (0 uses the default)")
	fs.BoolVar(&o.verbose, "v", false, "report every probe in detail")
	fs.BoolVar(&o.failOnFlake, "fail-on-flake", false, "exit 1 if a flake is found (CI gate)")
	// --race is NOT a search parameter: classification and shrinking always
	// run race-free; -race is applied to the found witness only, as a single
	// extra run (probe.ConfirmRace). The reverse would push the timing
	// witness below the verification threshold under race overhead — the flag
	// would hide the flake instead of adding evidence.
	fs.BoolVar(&o.race, "race", false, "verify the found witness once with -race (data race evidence)")
	// short is the operator's choice: every `go test` runs with -short.
	// Hunting a repo whose integration tests honor testing.Short() would
	// otherwise burn the wall budget re-running them once per shuffle seed
	// (self-hunt @ d92e895 learned this the expensive way).
	fs.BoolVar(&o.short, "short", false, "scan with -short (skip the target's short-skipping tests)")
	// fast runs the built test binary directly instead of one `go test` per run.
	// Default true; --fast=false for toolchain-identical execution. Witness
	// installs and -race always go through Exec regardless of this flag.
	fs.BoolVar(&o.fast, "fast", true, "run the built test binary directly instead of one `go test` per run (faster; --fast=false for toolchain-identical execution)")
	fs.StringVar(&o.polluterPkg, "polluter-pkg", "",
		"suspect polluter package (dir or import path): enables cross-binary order reproduction (#6)")
}

// resolvePolluter turns --polluter-pkg into a single directory, once per run.
// The module boundary is what makes import paths resolvable: like the CI log
// of repro --from-json, this runs where `go list` can see the repo.
func (o *huntOptions) resolvePolluter(ctx context.Context) error {
	o.polluterDir = ""
	if o.polluterPkg == "" {
		return nil
	}
	dirs, err := gotest.ExpandPatterns(ctx, []string{o.polluterPkg})
	if err != nil {
		return err
	}
	if len(dirs) != 1 {
		return domain.Wrap(domain.ErrUsage,
			"--polluter-pkg must resolve to exactly one package directory, got %d", len(dirs))
	}
	o.polluterDir = dirs[0]
	return nil
}

// scanner runs the probe registry over packages and writes the artifacts.
//
// one method, one place: hunt, repro and any future command must classify,
// budget and report identically or the product has three dialects of the same
// answer.
type scanner struct {
	progress    *scanProgress
	suspected   int
	brokenCount int
	o           huntOptions
	out         IO
	registry    *probe.Registry
	runner      gotest.Runner
	budget      *policy.Budget
	// only limits the scan to one test name ("" = every test).
	only  string
	found int
	// fresh is the number of flakes NOT in the baseline. The gate looks at this:
	// a CI gate that goes red because of a known flake makes the team silently
	// delete the baseline — the gate would break the very thing it protects
	// against.
	fresh int
	// when baseline is set (--baseline), ids are compared.
	baseline domain.Baseline
	// ids are the confirmed defect fingerprints found by this run (--write-baseline).
	ids []string
	// collected holds the capsules a json run emits at the end. A streaming
	// pretty-printer would produce one object per capsule — not JSON.
	collected []domain.Capsule
	results   []domain.PackageResult
	broken    bool
	// skipped names the packages this scan could not finish ("dir: reason").
	// A verdict that silently drops a third of the repository is the false
	// clean this project exists to prevent, so the summary has to carry them.
	skipped []string
	// skippedTests names the tests that did not run under the scan's flags
	// (t.Skip). They are not incomplete and not flakes: the report says so
	// instead of hiding them behind "no flake".
	skippedTests []string
	cwd          string
	// scanned counts the tests this run examined; the clean-scan summary is
	// one line per probe, so the count has to come from here, not from the
	// per-test blocks that no longer print (B13).
	scanned int
	started time.Time
	// tallies aggregate each probe's verdicts across tests for that summary.
	tallies    map[string]*probeTally
	tallyOrder []string
	// gitState memoizes the repo provenance per package directory: every
	// capsule a package yields shares it, and asking git again per capsule
	// doubled the subprocess count for no new information.
	gitMu    sync.Mutex
	gitState map[string]repoState

	// envCache memoizes GOFLAGS build tags and GOVERSION per workspace/module root,
	// shared across package worker scanners.
	envCache *targetEnvCache
	closeFn  func() error
}

func (s *scanner) close() {
	if s.closeFn != nil {
		_ = s.closeFn()
	}
}

type targetEnv struct {
	tags      []string
	goVersion string
}

type targetEnvCache struct {
	mu     sync.Mutex
	states map[string]targetEnv
}

// goEnvRoot returns the nearest ancestor containing go.mod, or dir itself.
// Caching per module avoids collapsing distinct modules under go.work when
// GOWORK=off or explicit workspace paths are active.
func goEnvRoot(dir string) string {
	cur := filepath.Clean(dir)
	for {
		if _, err := os.Stat(filepath.Join(cur, "go.mod")); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return filepath.Clean(dir)
}

func (s *scanner) targetEnvFor(ctx context.Context, dir string) targetEnv {
	if s.envCache == nil {
		s.envCache = &targetEnvCache{}
	}
	root := goEnvRoot(dir)
	s.envCache.mu.Lock()
	if cached, ok := s.envCache.states[root]; ok {
		s.envCache.mu.Unlock()
		return cached
	}
	s.envCache.mu.Unlock()

	tags, goVer, ok := gotest.TargetEnv(ctx, dir)
	if !ok {
		return targetEnv{}
	}
	entry := targetEnv{tags: tags, goVersion: goVer}
	s.envCache.mu.Lock()
	if s.envCache.states == nil {
		s.envCache.states = make(map[string]targetEnv)
	}
	s.envCache.states[root] = entry
	s.envCache.mu.Unlock()
	return entry
}

// newScanner wires a budgeted, cached runner and the probe registry.
func newScanner(out IO, o huntOptions, only string) *scanner {
	// Budget: every run counts. The cache is OUTSIDE the budget: a cached
	// result never ran, so it does not spend budget.
	budget := policy.New(o.budget, o.timeout)
	// Inner runner: Compiled (fast path) or Exec (toolchain-identical).
	// Witness installs and -race always fall back to Exec inside Compiled.
	inner := &gotest.Exec{Short: o.short, RunTimeout: o.runTimeout}
	var runner gotest.Runner = inner
	var closeFn func() error
	if o.fast {
		compiled := &gotest.Compiled{Inner: inner, ReuseBinaries: o.assumeImmutableSource}
		runner = compiled
		if o.assumeImmutableSource {
			closeFn = compiled.Close
		}
	}
	// Cache OUTSIDE the Compiled: a cached pass must not rebuild.
	// Budget OUTSIDE the Cache: a cached result still must not spend budget.
	runner = gotest.NewCache(gotest.Budgeted{Inner: runner, Budget: budget}, 0)
	// The probe set and its cost order live in probe.Default; the CLI only
	// supplies the flag values. That is what keeps the registry from drifting.
	registry := probe.Default(probe.Config{
		Repeat:      o.repeat,
		Seeds:       probe.SeedsN(o.seeds),
		PolluterDir: o.polluterDir,
	})
	cwd, _ := os.Getwd()
	return &scanner{o: o, out: out, registry: registry, runner: runner, budget: budget, only: only, cwd: cwd, started: time.Now(), envCache: &targetEnvCache{}, closeFn: closeFn}
}

// probeTally is one probe's verdicts across every test in the scan.
type probeTally struct {
	tried     int // ran, produced no evidence
	explained int // ran, found the witness
	skipped   int // ruled out statically, no build spent
}

func (s *scanner) tallyFor(name string) *probeTally {
	t := s.tallies[name]
	if t == nil {
		t = &probeTally{}
		if s.tallies == nil {
			s.tallies = map[string]*probeTally{}
		}
		s.tallies[name] = t
		s.tallyOrder = append(s.tallyOrder, name)
	}
	return t
}

func (s *scanner) noteAttempts(res *probe.Result) {
	if res == nil {
		return
	}
	for _, a := range res.Tried {
		t := s.tallyFor(a.Probe)
		switch {
		case a.Skipped:
			t.skipped++
		case a.Err == nil:
			t.explained++
		default:
			t.tried++
		}
	}
}

// writeCleanSummary answers "did it look, and where" in one block regardless of
// test count: a clean 100-test package used to print six lines per test, which
// buried the verdict. Per-test detail stays behind -v.
func (s *scanner) writeCleanSummary(w io.Writer, packages int) {
	noun := "packages"
	if packages == 1 {
		noun = "package"
	}
	scope := fmt.Sprintf("%d %s", packages, noun)
	if n := len(s.skipped); n > 0 {
		// The verdict covers what ran. "N packages" over a scan that lost one
		// reads as a complete clean, which is the one claim this tool must
		// never make by accident.
		scope = fmt.Sprintf("%d of %d %s (%d skipped)", packages-n, packages, noun, n)
	}
	// Zero scanned packages is not a clean scan: say that nothing was judged.
	headline := "flake not found"
	if packages-len(s.skipped) == 0 {
		headline = "no package could be scanned"
	}
	_, _ = fmt.Fprintf(w, "%s: %d tests in %s, %d/%d runs, %s\n",
		headline, s.scanned, scope, s.budget.Runs(), s.budget.MaxRuns,
		time.Since(s.started).Round(time.Millisecond))
	for _, name := range s.tallyOrder {
		t := s.tallies[name]
		_, _ = fmt.Fprintf(w, "  %-9s ", name)
		if t.tried+t.explained == 0 {
			_, _ = fmt.Fprintf(w, "not applicable %d\n", t.skipped)
			continue
		}
		_, _ = fmt.Fprintf(w, "tried %d, explained %d", t.tried+t.explained, t.explained)
		if t.skipped > 0 {
			_, _ = fmt.Fprintf(w, ", not applicable %d", t.skipped)
		}
		_, _ = fmt.Fprintln(w)
	}
	if len(s.skipped) > 0 {
		_, _ = fmt.Fprintf(w, "  skipped, not scanned to the end (exit %d):\n", domain.ExitPackageFailed)
		for _, sk := range s.skipped {
			_, _ = fmt.Fprintf(w, "    %s\n", sk)
		}
	}
	if len(s.skippedTests) > 0 {
		_, _ = fmt.Fprintf(w, "  skipped, did not run under these flags: %d test(s)\n", len(s.skippedTests))
		for _, name := range s.skippedTests {
			_, _ = fmt.Fprintf(w, "    %s\n", name)
		}
	}
}

// emit renders or collects one capsule.
func (s *scanner) emit(c domain.Capsule) error {
	// The machine-readable formats are one document per run: they collect and
	// write at flush, including on interrupted paths. A --sarif side file
	// collects too, whichever format streams.
	if s.o.format == "json" || s.o.format == "sarif" || s.o.sarifPath != "" {
		s.collected = append(s.collected, c)
	}
	if s.o.format == "json" || s.o.format == "sarif" {
		return nil
	}
	// Keep stored and machine-readable capsules unchanged; shorten only the
	// command shown in a human-readable report.
	c.Repro.Command = tuiDisplayPaths(c.Repro.Command, s.cwd)
	return writeCapsule(s.out, s.o.format, c)
}

// flush writes the single document a machine-readable run owes its consumer.
// Every path that produced capsules calls it, including the error paths: a
// partial run still has findings.
func (s *scanner) flush() error {
	switch s.o.format {
	case "json":
		if err := report.JSONRun(s.out.Stdout, s.collected, s.budget.Runs(), s.budget.MaxRuns, s.results); err != nil {
			return err
		}
	case "sarif":
		if err := report.SARIF(s.out.Stdout, s.collected, Version); err != nil {
			return err
		}
	}
	// --sarif is a side document "for any format", including --format=sarif:
	// skipping it there left the flag silently doing nothing while the run
	// exited 0.
	if s.o.sarifPath != "" {
		return writeSARIFSideFile(s.o.sarifPath, s.collected)
	}
	return nil
}

// writeSARIFSideFile replaces path atomically. A failed write must not leave a
// half document where the consumer expects one, nor destroy the last good one;
// a reader never observes a partial file. Same contract as the generated
// regression test (GFH-14).
func writeSARIFSideFile(path string, flakes []domain.Capsule) error {
	target, previous, err := sarifTarget(path)
	if err != nil {
		return fmt.Errorf("sarif file: %w", err)
	}
	// A private staging directory lets OpenFile apply the real process umask
	// at creation without exposing an incomplete document.
	stage, err := os.MkdirTemp(filepath.Dir(target), ".sarif-*")
	if err != nil {
		return fmt.Errorf("sarif file: %w", err)
	}
	defer func() { _ = os.Remove(stage) }()
	// Even a mask that removes owner permissions must allow private staging.
	if err := os.Chmod(stage, 0o700); err != nil {
		return fmt.Errorf("sarif file: %w", err)
	}
	tmp := filepath.Join(stage, "report")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return fmt.Errorf("sarif file: %w", err)
	}
	defer func() { _ = os.Remove(tmp) }()
	writeErr := report.SARIF(f, flakes, Version)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return fmt.Errorf("sarif file: %w", err)
	}

	// Another writer may have published a complete regular document here.
	// Honor its current permissions and keep the last successful rename.
	current, info, err := sarifTarget(path)
	if err != nil {
		return fmt.Errorf("sarif file: %w", err)
	}
	if current != target || (previous != nil && info == nil) {
		return fmt.Errorf("sarif file: target changed during write")
	}
	if info != nil {
		// Rename itself checks only directory permissions.
		existing, err := openExisting(target)
		if err != nil {
			return fmt.Errorf("sarif file: %w", err)
		}
		st, statErr := existing.Stat()
		if err := errors.Join(statErr, existing.Close()); err != nil {
			return fmt.Errorf("sarif file: %w", err)
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("sarif file: target changed during write")
		}
		if err := os.Chmod(tmp, st.Mode().Perm()); err != nil {
			return fmt.Errorf("sarif file: %w", err)
		}
	}
	// A replace, not a write: the new document appears only through a completed
	// rename, so a failed attempt never exposes a partial file. On Windows a
	// concurrent reader makes that rename fail (see replacePublish); elsewhere it
	// is the same single os.Rename.
	if err := replacePublish(tmp, target); err != nil {
		return fmt.Errorf("sarif file: %w", err)
	}
	return nil
}

// Resolve each existing parent before interpreting a relative link (including
// '..'). The last component may be missing, just as it can be with os.Create.
func sarifTarget(path string) (string, os.FileInfo, error) {
	for range 40 {
		dir, name := filepath.Split(path)
		if name == "" || name == "." || name == ".." {
			return "", nil, fmt.Errorf("expected a file at %q", path)
		}
		if dir == "" {
			dir = "."
		}
		parent, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return "", nil, err
		}
		target := filepath.Join(parent, name)
		info, err := os.Lstat(target)
		if os.IsNotExist(err) {
			return target, nil, nil
		}
		if err != nil {
			return "", nil, err
		}
		if info.Mode().IsRegular() {
			return target, info, nil
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return "", nil, fmt.Errorf("expected a regular file at %q", target)
		}
		path, err = os.Readlink(target)
		if err != nil {
			return "", nil, err
		}
		if !filepath.IsAbs(path) {
			path = parent + string(os.PathSeparator) + path
		}
	}
	return "", nil, fmt.Errorf("too many symbolic links at %q", path)
}

// relDir is the package path as a command printed in the capsule can use it:
// relative to where the user invoked go-flake-hunter. Target.RelDir used to be an
// absolute path, so a capsule committed to a PR carried /Users/<name>/... and
// the reproduce command only worked on the machine that produced it.
func (s *scanner) relDir(dir string) string {
	if dir == "" || s.cwd == "" {
		return dir
	}
	rel, err := filepath.Rel(s.cwd, dir)
	if err != nil || rel == "" {
		return dir
	}
	// A directory outside ("../other/repo") is no more portable than an
	// absolute path; relative to cwd always produces the right command.
	return rel
}

// portablePath renders p for a command that ships inside an artifact (a capsule
// committed to a repository). Inside the invocation tree the relative form is
// portable; outside it, a chain of ".." is only harder to read, so the absolute
// path stays.
func portablePath(cwd, p string) string {
	if p == "" || cwd == "" {
		return p
	}
	rel, err := filepath.Rel(cwd, p)
	if err != nil || rel == "" {
		return p
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return p
	}
	return portableSlash(rel)
}

// portableSlash makes a path safe to store in a capsule. Windows separators
// become forward slashes, which the go tool, the shell and this tool all accept,
// so a capsule recorded there reproduces on Linux and macOS. On Unix this is
// identity — a backslash is a legal filename character and filepath.ToSlash
// leaves it alone.
//
// An absolute path is returned untouched. It names one machine's filesystem, so
// there is no portable spelling to produce; rewriting its separators bought no
// portability and broke the stronger invariant the store relies on — that a
// capsule's command names exactly the path the store wrote, which on Windows is
// spelled with backslashes. Caught by the Windows CI job on
// TestAuditC6_PrintedReplayRunsFromCleanCheckout.
func portableSlash(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.ToSlash(p)
}

// polluterRel is the --polluter-pkg directory in the same run-relative form
// relDir produces; empty when the cross-binary engine (#6) was not enabled.
func (s *scanner) polluterRel() string {
	if s.o.polluterDir == "" {
		return ""
	}
	return s.relDir(s.o.polluterDir)
}

// recordPackageError records a package-scoped discovery/build failure in
// s.results so JSON reports name the failed package without duplicating it.
func (s *scanner) recordPackageError(pkg, test string, err error) {
	switch {
	case errors.Is(err, domain.ErrPackageFailed):
		s.results = append(s.results, domain.PackageResult{Package: pkg, Test: test, Status: domain.RunPackageFailed})
	case errors.Is(err, domain.ErrBuildFailed):
		s.results = append(s.results, domain.PackageResult{Package: pkg, Test: test, Status: domain.RunBuildFailed})
	case errors.Is(err, domain.ErrIncomplete):
		s.results = append(s.results, domain.PackageResult{Package: pkg, Test: test, Status: domain.RunIncomplete})
	}
}

// pkg scans one package directory.
func (s *scanner) pkg(ctx context.Context, pkgArg string) error {
	dir, err := filepath.Abs(pkgArg)
	if err != nil {
		return domain.Wrap(domain.ErrUsage, "%s", pkgArg)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return domain.Wrap(domain.ErrUsage, "%s is not a directory", pkgArg)
	}
	relDir := s.relDir(dir)
	s.progress.update(relDir, "discovering tests")

	// Crash leftover: if the previous run was killed, a witness file remains
	// and breaks every build in this package.
	//
	// The lock is REQUIRED: the install contract says "the directory is
	// locked while a witness is on disk". An unlocked cleanup would delete the
	// LIVE witness of another go-flake-hunter running on the same package; that run
	// would later report "0/5 failed". Discover runs under the same lock: a
	// witness installed in between would enter the list as a user-owned test.
	lockCtx, unlock, lerr := policy.Locked(ctx, dir)
	if lerr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return domain.Wrap(domain.ErrInternal, "could not acquire lock: %v", lerr)
	}
	if removed, err := cleanupWitnesses(dir); err == nil && len(removed) > 0 && s.o.verbose {
		_, _ = fmt.Fprintf(s.out.Stderr, "cleaned: %s\n", tuiDisplayPaths(strings.Join(removed, ", "), s.cwd))
	}

	tests, err := s.runner.Discover(lockCtx, dir)
	unlock()
	if err != nil {
		s.recordPackageError(relDir, "", err)
		return err
	}
	if s.only != "" {
		tests = filterTests(tests, s.only)
		if len(tests) == 0 {
			return domain.Wrap(domain.ErrUsage, "%s has no test %q", pkgArg, s.only)
		}
	}
	if len(tests) == 0 {
		_, _ = fmt.Fprintf(s.out.Stderr, "%s: no tests found\n", tuiDisplayPaths(pkgArg, s.cwd))
		return nil
	}

	s.progress.update(relDir, "analyzing source")
	env := s.targetEnvFor(ctx, dir)
	tags := env.tags
	files, err := gotest.PackageFiles(ctx, dir, tags)
	if err != nil {
		s.recordPackageError(relDir, "", err)
		return err
	}
	pkgFacts, err := facts.Scan(dir, files)
	if err != nil {
		return domain.Wrap(domain.ErrUsage, "could not read %s", pkgArg)
	}

	if len(pkgFacts.ExternalDependencies) > 0 {
		_, _ = fmt.Fprintf(s.out.Stderr, "%s: external dependencies (static, package-wide): %s; clock/network/database control is outside go-flake-hunter; reproduction probes still run\n", tuiDisplayPaths(pkgArg, s.cwd), strings.Join(pkgFacts.ExternalDependencies, "; "))
	}
	for _, t := range tests {
		s.scanned++
		res, err := s.registry.Run(ctx, probe.Target{Test: t, Dir: dir, Facts: pkgFacts, Progress: func(phase string) { s.progress.update(relDir, phase+" / "+t.Name) }}, s.runner)
		s.noteAttempts(res)
		// stopCause is set when the scan must stop but a measured candidate is
		// written first; the capsule is emitted on the normal path below.
		var stopCause error
		switch {
		case errors.Is(err, domain.ErrBrokenTest):
			s.broken = true
			s.brokenCount++
			s.results = append(s.results, domain.PackageResult{Package: t.Package, Test: t.Name, Status: domain.RunBroken})
			writer := s.out.Stdout
			if s.o.format == "json" || s.o.format == "sarif" {
				writer = s.out.Stderr
			}
			_, _ = fmt.Fprintf(writer, "%s:%s: broken (fails in isolation)\n", t.Package, t.Name)
			continue
		case errors.Is(err, domain.ErrIncomplete):
			s.recordPackageError(t.Package, t.Name, err)
			if res != nil && res.Suspected != nil {
				res.Witness = res.Suspected
				stopCause = err
				break
			}
			return err
		case errors.Is(err, domain.ErrPackageFailed), errors.Is(err, domain.ErrBuildFailed):
			s.recordPackageError(t.Package, t.Name, err)
			return err
		case errors.Is(err, domain.ErrNotReproducible) && res != nil && res.Suspected != nil:
			res.Witness = res.Suspected
		case errors.Is(err, domain.ErrTestSkipped):
			// The test does not run under these flags (typically --short): no
			// hypothesis can observe it, so it is a verdict about the test, not
			// an unfinished scan. Its one observation run is already counted.
			s.results = append(s.results, domain.PackageResult{Package: t.Package, Test: t.Name, Status: domain.RunSkipped})
			s.skippedTests = append(s.skippedTests, t.Package+":"+t.Name)
			_, _ = fmt.Fprintf(s.out.Stderr, "%s:%s: skipped (did not run under these flags)\n", t.Package, t.Name)
			continue
		case errors.Is(err, probe.ErrNotReproduced):
			// Always write: "no flake" alone hides the difference between
			// "nothing is wrong" and "this probe cannot see this class".
			// The user must see what was tried. A full scan aggregates the
			// same fact into one block at the end (B13); a single asked-about
			// test (repro, repro --from-json) keeps its own detail.
			if s.o.verbose || s.only != "" {
				writeNoFlake(s.out, s.o, t, res)
			}
			continue
		case stopped(ctx, err):
			// A budget/cancel stop does not erase what was already measured: a
			// 2/3 candidate is real evidence. Write it as suspected (never
			// confirmed), then let the stop decide the exit code. With no
			// candidate the old behaviour stands: an empty partial capsule.
			if res != nil && res.Suspected != nil {
				res.Witness = res.Suspected
				stopCause = err
				break
			}
			// Budget/cancel: not finding the thing is not an answer, it is an
			// interruption. A partial capsule is written and the exit code says so.
			return s.writePartial(ctx, t, dir, relDir, res, err)
		case err != nil:
			return err
		}
		if res == nil || res.Witness == nil {
			continue
		}

		// --race is the single extra run: the search above was race-free; the
		// witness found here is tested once with -race. The evidence label then
		// tells the truth — "scanned in race mode" would not be enough.
		note := ""
		if s.o.race && res.Witness.Verification == nil {
			s.progress.update(relDir, "verifying with race detector / "+t.Name)
			race, raceNote, rerr := probe.ConfirmRace(ctx,
				probe.Target{Test: t, Dir: dir, Facts: pkgFacts}, res.Witness, s.runner)
			if rerr != nil {
				if stopped(ctx, rerr) {
					return s.writePartial(ctx, t, dir, relDir, res, rerr)
				}
				return rerr
			}
			res.Witness.Flags.Race = race
			note = raceNote
		}

		res.Witness.Flags.Short = s.o.short
		res.Witness.Flags.Tags = tags
		c := buildCapsule(res.Witness, dir, s.repoStateFor(ctx, dir), pkgFacts, relDir, s.polluterRel())
		c.Tool.TargetGo = env.goVersion
		c.Note = note
		if c.Witness.Flags.Race {
			c.Note = "witness reproduced under -race"
		}
		if c.Status == domain.StatusSuspected {
			s.suspected++
			c.Note = "partial reproduction; not confirmed and excluded from the CI flake gate and baseline"
			if stopCause != nil {
				// Both facts matter: the evidence is real, and the scan did not
				// finish. Neither one replaces the other.
				c.Note = fmt.Sprintf("partial reproduction; not confirmed and excluded from the CI flake gate and baseline (scan stopped: %s)",
					partialNote(stopCause, s.o))
			}
		}
		store := capsule.NewStore(capsuleDir(s.o.dir, dir))
		// Everything the command names is rendered relative to the invocation
		// directory: a capsule is committed and shared, so an absolute path
		// from the machine that produced it is not a reproduce command for
		// anyone else. A path outside the invocation tree stays absolute — a
		// chain of ".." is no more portable, only harder to read.
		c.Repro.Command = reproCommand(c,
			portablePath(s.cwd, store.Path(c.ID)),
			portablePath(s.cwd, dir),
			portablePath(s.cwd, s.o.polluterDir))
		path, err := store.Write(c)
		if err != nil {
			return err
		}
		if c.Status == domain.StatusConfirmed {
			s.found++
			fingerprint := capsule.Fingerprint(c.Witness, c.Repo.Module)
			s.ids = append(s.ids, fingerprint)
			// A known flake is reported but not counted; silently swallowing it
			// would let the user say "clean". stderr: in text mode stdout is the
			// witness report, in json mode the one-document rule applies.
			if len(s.baseline.IDs) > 0 {
				if s.baseline.Contains(fingerprint) {
					_, _ = fmt.Fprintf(s.out.Stderr, "known flake: %s (%s:%s)\n",
						c.ID, c.Target.Package, c.Target.Victim)
				} else {
					s.fresh++
				}
			} else {
				s.fresh++
			}
		}
		if err := s.emit(c); err != nil {
			return err
		}
		if stopCause != nil {
			return stopCause
		}
		if (s.o.format == "" || s.o.format == "text") && c.Status == domain.StatusConfirmed && !c.Witness.CrossBinary && !c.Witness.CrossClause {
			_, _ = fmt.Fprintf(s.out.Stdout, "\n  next: go-flake-hunter compile %s --pkg %s --verify\n", quoteArg(tuiDisplayPaths(path, s.cwd)), quoteArg(tuiDisplayPaths(dir, s.cwd)))
		}
		if s.o.verbose {
			_, _ = fmt.Fprintf(s.out.Stderr, "\n  written: %s\n", tuiDisplayPaths(path, s.cwd))
		}
	}
	return nil
}

// outcome is the exit decision shared by hunt and repro.
//
// A clean hunt is exit 0: "I looked and found nothing" is a successful scan,
// and README has always documented 0 as clean. Only `repro`, whose entire job
// is one named suspect, treats "not reproduced" as a failed request (3) — there
// the caller asked a question and did not get an answer.
func (s *scanner) outcome(notFoundIsError bool) error {
	switch {
	case (s.fresh > 0 || s.broken) && s.o.failOnFlake:
		return domain.ErrFlakeFound
	case s.found > 0:
		return nil
	case notFoundIsError:
		return domain.ErrNotReproduced
	default:
		return nil
	}
}

// writeCapsule renders one capsule in the requested format.
func writeCapsule(out IO, format string, c domain.Capsule) error {
	switch format {
	case "json":
		return report.JSON(out.Stdout, c)
	case "markdown", "md":
		return report.Markdown(out.Stdout, c)
	case "text", "":
		return report.Text(out.Stdout, c)
	default:
		return domain.Wrap(domain.ErrUsage, "unknown format %q (text|json|markdown|sarif — sarif is a run format, see hunt)", format)
	}
}

func validateRunFormat(format string) error {
	switch format {
	case "", "text", "json", "markdown", "md", "sarif":
		return nil
	default:
		return domain.Wrap(domain.ErrUsage, "unknown format %q (text|json|markdown|sarif)", format)
	}
}

// filterTests keeps the named test, accepting either "TestX" or a
// "package:TestX" identity as printed by the report.
func filterTests(tests []domain.TestID, name string) []domain.TestID {
	if i := strings.LastIndex(name, ":"); i >= 0 {
		name = name[i+1:]
	}
	var out []domain.TestID
	for _, t := range tests {
		if t.Name == name {
			out = append(out, t)
		}
	}
	return out
}

// hunt scans one or more package directories and reports the flakes it finds.
func hunt(ctx context.Context, args []string, out IO) error {
	var o huntOptions
	jobs := min(runtime.NumCPU(), 4)
	fs := flag.NewFlagSet("hunt", flag.ContinueOnError)
	fs.SetOutput(out.Stderr)
	o.addFlags(fs)
	fs.IntVar(&jobs, "jobs", jobs, "maximum packages scanned concurrently (shared total budget)")
	// --changed is hunt-only: repro already targets one test, where a
	// "changed packages" set has no meaning. Putting it in HuntOptions would
	// ship a flag to both commands that repro never uses.
	var (
		changed bool
		base    string
		// --baseline: the known-flake list. Empty = no baseline (today's
		// behavior is preserved exactly).
		baselinePath string
		// --write-baseline: write what this run found to the baseline.
		writeBaseline bool
	)
	fs.BoolVar(&changed, "changed", false, "scan only packages changed in git diff")
	fs.StringVar(&base, "base", "", "change base (default origin/main, else HEAD~1)")
	fs.StringVar(&baselinePath, "baseline", "", "known flake list (gate goes red only on NEW flakes)")
	fs.BoolVar(&writeBaseline, "write-baseline", false,
		"write the ids found by this run to the baseline file (default .go-flake-hunter/baseline.json)")
	fs.BoolVar(&o.assumeImmutableSource, "assume-immutable-source", false,
		"experimental: reuse each package's built test binary for this hunt only (requires --fast; stale if any source or build input changes)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if o.assumeImmutableSource && !o.fast {
		return domain.Wrap(domain.ErrUsage, "--assume-immutable-source requires --fast")
	}
	if err := validateRunFormat(o.format); err != nil {
		return err
	}
	if err := validateProgress(o.progress); err != nil {
		return err
	}
	if jobs < 1 {
		return domain.Wrap(domain.ErrUsage, "--jobs must be positive")
	}
	if o.polluterPkg != "" {
		jobs = 1
	}
	if err := o.resolvePolluter(ctx); err != nil {
		return err
	}
	pkgs := fs.Args()
	if len(pkgs) == 0 {
		pkgs = []string{"."}
	}

	var dirs []string
	taban := ""
	if changed {
		cwd, _ := os.Getwd()
		all, used, err := changedPackages(ctx, cwd, base)
		if err != nil {
			return err
		}
		taban = used
		dirs, err = restrictToArgs(ctx, all, fs.Args())
		if err != nil {
			return err
		}
	} else {
		var err error
		dirs, err = gotest.ExpandPatterns(ctx, pkgs)
		if err != nil {
			return err
		}
	}

	s := newScanner(out, o, "")
	defer s.close()
	if baselinePath == "" {
		path := capsule.DefaultBaselinePath(s.cwd)
		if writeBaseline || !baselineMissing(path) {
			baselinePath = path
		}
	}
	// The baseline loads BEFORE the scan: if the file is corrupt, say it now,
	// not after a 10-second scan.
	if baselinePath != "" && !writeBaseline {
		bl, err := capsule.LoadBaseline(baselinePath)
		if err != nil {
			return err
		}
		s.baseline = bl
	}
	if changed {
		// The count shows with --v: "--changed scanned nothing" and "no package
		// changed" must not vanish into the same silence.
		if o.verbose {
			_, _ = fmt.Fprintf(out.Stderr, "--changed: base %s, packages to scan: %d\n", taban, len(dirs))
			for _, d := range dirs {
				_, _ = fmt.Fprintf(out.Stderr, "  %s\n", s.relDir(d))
			}
		}
		if len(dirs) == 0 {
			_, _ = fmt.Fprintf(out.Stderr, "--changed: no test package to scan in %s...HEAD\n", taban)
		}
	}

	stopProgress := s.startProgress(len(dirs), "Packages")
	defer stopProgress()
	runErr := s.packages(ctx, dirs, jobs)
	stopProgress()
	// JSON is one document: keep the findings of an interrupted run inside.
	if err := s.flush(); err != nil {
		return err
	}
	// A package-scoped failure is a verdict about that package: the rest of the
	// scan ran and its output belongs to the user, so the error is returned
	// below the summary instead of here. A global failure (budget, cancel,
	// usage) is not a scan result. --write-baseline never records a scan that
	// lost a package.
	if runErr != nil && (!packageScoped(runErr) || writeBaseline) {
		return runErr
	}
	if writeBaseline {
		return writeBaselineFile(ctx, out, s, baselinePath)
	}
	// One summary line: the answer to "why is the gate green" must appear in
	// the report, or the user thinks the flake was not found.
	if len(s.baseline.IDs) > 0 {
		_, _ = fmt.Fprintf(out.Stderr, "baseline: %d known, %d new\n",
			s.found-s.fresh, s.fresh)
	}
	// A clean scan is a verdict, not N test-by-test reports: one block, then
	// exit. -v keeps the per-test detail for "what did it actually try".
	if o.format == "" || o.format == "text" {
		if !o.verbose && s.found == 0 && s.suspected == 0 && !s.broken {
			s.writeCleanSummary(out.Stdout, len(dirs))
		} else {
			_, _ = fmt.Fprintf(out.Stdout, "\nScan summary: %d confirmed, %d suspected, %d broken; %d packages incomplete\n  %d tests, %d/%d runs, %s\n", s.found, s.suspected, s.brokenCount, len(s.skipped), s.scanned, s.budget.Runs(), s.budget.MaxRuns, time.Since(s.started).Round(time.Millisecond))
			for _, skipped := range s.skipped {
				_, _ = fmt.Fprintf(out.Stdout, "  incomplete: %s\n", skipped)
			}
			if len(s.skippedTests) > 0 {
				_, _ = fmt.Fprintf(out.Stdout, "  skipped, did not run under these flags: %d test(s)\n", len(s.skippedTests))
				for _, name := range s.skippedTests {
					_, _ = fmt.Fprintf(out.Stdout, "    %s\n", name)
				}
			}
		}
	}
	// The gate speaks first: a run that found a flake has something to act on
	// even when another package was skipped. Otherwise the skipped packages
	// decide the exit code — a partial scan is never a clean one.
	if err := s.outcome(false); err != nil {
		return err
	}
	return runErr
}

// writeBaselineFile records this run's ids, keeping the ones already known.
//
// Union: `--write-baseline` naturally means "add these findings to the list".
// Ignoring the existing file would delete the first package's baseline while
// writing the second one's.
//
// The gate is CLOSED for this run: a run that writes the baseline judging
// itself by the very list it wrote is circular.
func writeBaselineFile(ctx context.Context, out IO, s *scanner, path string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	path = filepath.Join(canonical(filepath.Dir(path)), filepath.Base(path))
	_, unlock, err := policy.Locked(ctx, path)
	if err != nil {
		return err
	}
	defer unlock()
	ids := append([]string(nil), s.ids...)
	if existing, err := capsule.LoadBaseline(path); err == nil {
		ids = append(ids, existing.IDs...)
	} else if errors.Is(err, capsule.ErrLegacyBaseline) {
		_, _ = fmt.Fprintln(out.Stderr, "replacing baseline v1 with fingerprints from this scan; rescan every previously baselined package")
	} else if !baselineMissing(path) {
		return err
	}
	if err := capsule.WriteBaseline(path, ids); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out.Stderr, "baseline written: %s (%d ids)\n", path, len(s.ids))
	return nil
}

// stopped reports a hunt that ended because it ran out of budget or the user
// interrupted it. Both are outcomes to report, not errors to swallow: the exit
// code must differ from "no flake" or CI reads a cut-short hunt as a clean one.
func stopped(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, domain.ErrBudgetExceeded) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		ctx.Err() != nil
}

// writePartial records what a stopped hunt managed to rule out.
//
// The capsule is written before the error is returned, so the user keeps
// something to inspect; a bare exit code 4 would throw away the work already
// done. Note carries the reason because Status alone cannot distinguish "budget
// exhausted" from "Ctrl-C".
func (s *scanner) writePartial(ctx context.Context, t domain.TestID, dir, relDir string,
	res *probe.Result, cause error) error {

	note := partialNote(cause, s.o)
	c := buildPartialCapsule(t, s.repoStateFor(ctx, dir), relDir, note)
	c.Tool.TargetGo = s.targetEnvFor(ctx, dir).goVersion

	infos := attemptInfos(res)
	path, err := capsule.NewStore(capsuleDir(s.o.dir, dir)).Write(c)
	if err != nil {
		return err
	}
	// Every machine-readable surface must collect the partial capsule too:
	// --format json, --format sarif and the --sarif side file all promise ONE
	// document, and a partial result is a finding. Printing the human summary
	// to stdout for these formats produced two documents — the leading prose
	// made the JSON/SARIF unparseable.
	if s.o.format == "json" || s.o.format == "sarif" || s.o.sarifPath != "" {
		if err := s.emit(c); err != nil {
			return err
		}
	}
	if s.o.format == "json" || s.o.format == "sarif" {
		// The single document is written by flush; the note belongs on stderr
		// so the artifact stays clean.
		_, _ = fmt.Fprintf(s.out.Stderr, "%s: inconclusive (%s)\n", c.Target.Victim, c.Note)
		return cause
	}
	if s.o.format == "markdown" {
		if err := report.Markdown(s.out.Stdout, c); err != nil {
			return err
		}
		return cause
	}
	if err := report.Partial(s.out.Stdout, c, infos, tuiDisplayPaths(path, s.cwd), partialHint(cause)); err != nil {
		return err
	}
	// Keep the error: the exit code (4 / 130) comes from here.
	return cause
}

// partialNote turns the cause into the one sentence a user reads first.
func partialNote(cause error, o huntOptions) string {
	switch {
	case errors.Is(cause, domain.ErrBudgetExceeded):
		return strings.TrimSuffix(cause.Error(), ": "+domain.ErrBudgetExceeded.Error())
	case errors.Is(cause, context.Canceled), errors.Is(cause, context.DeadlineExceeded):
		return "cancelled (SIGINT); attempts saved"
	default:
		return cause.Error()
	}
}

// partialHint is the one action that helps for this particular ending. For an
// interrupt there is none: the user already knows how to start again.
func partialHint(cause error) string {
	if errors.Is(cause, domain.ErrBudgetExceeded) {
		return "raise the budget: --budget N --timeout 10m"
	}
	return ""
}

// buildPartialCapsule is the artifact of a hunt that produced no witness.
func buildPartialCapsule(t domain.TestID, st repoState, relDir, note string) domain.Capsule {
	base := baseCapsule(st)
	target := domain.Target{Package: t.Package, RelDir: portableSlash(relDir), Victim: t.Name}
	c := base
	c.Target = target
	c.Status = domain.StatusPartial
	c.Note = note
	c.ID = capsule.PartialID(target, domain.StatusPartial, note, base.Repo.Module, base.Repo.Commit)
	return c
}

// writeNoFlake explains an empty result instead of printing nothing.
//
// Only in text mode does it go to stdout. A machine-readable run (json,
// markdown) must emit exactly one document; prose in the middle of it is how a
// JSON consumer starts failing on "flake not found." — a bug that looks like
// the tool's, not the caller's.
func writeNoFlake(out IO, o huntOptions, t domain.TestID, res *probe.Result) {
	if res == nil {
		return
	}
	infos := attemptInfos(res)
	if o.format != "text" && o.format != "" {
		if o.verbose {
			_, _ = fmt.Fprintf(out.Stderr, "%s:%s: no flake\n", t.Package, t.Name)
		}
		return
	}
	_, _ = fmt.Fprintf(out.Stdout, "%s:%s", t.Package, t.Name)
	_ = report.NoFlake(out.Stdout, infos)
}

func attemptInfos(res *probe.Result) []report.AttemptInfo {
	if res == nil {
		return nil
	}
	infos := make([]report.AttemptInfo, 0, len(res.Tried))
	for _, a := range res.Tried {
		infos = append(infos, report.AttemptInfo{
			Probe:         a.Probe,
			Err:           a.Err,
			NotReproduced: errors.Is(a.Err, domain.ErrNotReproduced),
			BuildFailed:   errors.Is(a.Err, domain.ErrBuildFailed),
			Skipped:       a.Skipped,
			Reason:        a.Reason,
		})
	}
	return infos
}

// buildCapsule assembles the artifact from the verified witness plus whatever
// static evidence the AST scan can supply.
func buildCapsule(w *domain.Witness, dir string, st repoState, f facts.PkgFacts, relDir, polluterRelDir string) domain.Capsule {
	c := baseCapsule(st)
	c.Target = domain.Target{Package: w.Victim.Package, RelDir: portableSlash(relDir), Victim: w.Victim.Name}
	if pos, ok := f.TestPos[w.Victim.Name]; ok && pos.Line > 0 {
		c.Target.VictimFile = filepath.Base(pos.File)
		c.Target.VictimLine = pos.Line
	}
	if w.CrossBinary {
		c.Target.PolluterRelDir = portableSlash(polluterRelDir)
	}
	c.Kind = w.Kind
	c.Witness = domain.Witness{
		Kind:         w.Kind,
		Victim:       w.Victim,
		Polluters:    w.Polluters,
		Flags:        w.Flags,
		EnvDiff:      w.EnvDiff,
		Runs:         w.Runs,
		Func:         w.Func,
		CrossBinary:  w.CrossBinary,
		CrossClause:  w.CrossClause,
		Seed:         w.Seed,
		Verification: w.Verification,
	}
	c.Observation = domain.Observe(w.Runs, w.Runs)
	c.Evidence = evidence.Build(w, f)
	c.Status = domain.StatusConfirmed
	if w.Verification != nil {
		c.Status = domain.StatusSuspected
		c.Observation = *w.Verification
		c.Witness.Runs = w.Verification.Runs
	}
	c.Witness.Steps = stepsFor(w)
	c.ID = capsule.ID(c.Witness, st.Module, st.Commit)
	c.Repro.GeneratedTest = compile.OutputName(dir, targetSourceFile(dir, w.Victim.Name), w.Victim.Name)
	if c.Status != domain.StatusConfirmed || w.CrossClause || w.CrossBinary {
		c.Repro.GeneratedTest = ""
	}
	return c
}

// baseCapsule fills the fields every capsule shares, whatever its status.
//
// st is the provenance read once per package (repoStateFor): module, commit and
// the dirty flag are facts about the run, not about the capsule, and re-reading
// them per capsule spent four git subprocesses on the same answer.
func baseCapsule(st repoState) domain.Capsule {
	return domain.Capsule{
		Schema:    domain.SchemaVersion,
		CreatedAt: time.Now(),
		Repo:      domain.Repo{Module: st.Module, Commit: st.Commit, Dirty: st.Dirty},
		Tool: domain.Tool{
			Version: Version,
			Go:      runtime.Version(),
			OS:      runtime.GOOS,
			Arch:    runtime.GOARCH,
		},
	}
}

// stepsFor renders the witness as the t.Run chain the harness will emit.
//
// The probe's own steps win when present: they carry per-step facts the
// polluter list cannot reconstruct (WrapParallel). Rebuilding them from names
// silently dropped that bit, so a parallel capsule replayed from disk rendered
// a serial witness.
func stepsFor(w *domain.Witness) []domain.Step {
	if len(w.Steps) > 0 {
		return append([]domain.Step(nil), w.Steps...)
	}
	steps := make([]domain.Step, 0, len(w.Polluters)+1)
	for _, p := range w.Polluters {
		steps = append(steps, domain.Step{Label: domain.PolluterLabel(p.Name), Test: p})
	}
	steps = append(steps, domain.Step{Label: domain.VictimLabel(w.Victim.Name), Test: w.Victim})
	return steps
}

func reproCommand(c domain.Capsule, path, dir, polluterDir string) string {
	// Forward slashes: the command is stored in a capsule that may be read on
	// another OS, and every consumer here (go tool, shell, this CLI) accepts
	// them. filepath.ToSlash is identity where the separator already is "/".
	command := "go-flake-hunter replay " + quoteArg(portableSlash(path)) + " --pkg " + quoteArg(portableSlash(dir)) + " -n 1"
	if c.Witness.CrossBinary && polluterDir != "" {
		command += " --polluter-pkg " + quoteArg(portableSlash(polluterDir))
	}
	if c.Kind == domain.KindEnv && len(c.Witness.EnvDiff) > 0 {
		command += " --env " + quoteArg(c.Witness.EnvDiff[0]+"="+policy.RedactionPlaceholder)
	}
	return command
}

// reorderFlags moves flags in front of positional arguments.
//
// Go's flag package stops at the first non-flag argument, so `hunt . -v` would
// silently treat -v as a package. Users type flags after the target constantly;
// a usage error there reads as a bug in the tool, not in their command.
//
// Whether a flag swallows the next token is asked of the FlagSet itself
// (IsBoolFlag), never a hardcoded list: the old list silently misparsed every
// new boolean flag (`--short --budget 200` handed "200" to -short and left
// --budget facing --timeout — found when self-hunt's CI step added --short).
func reorderFlags(fs *flag.FlagSet, args []string) []string {
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			flags = append(flags, "--")
			positional = append(positional, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			// A flag written as "-name value" takes the next token with it.
			if !strings.Contains(a, "=") && i+1 < len(args) && takesValue(fs, a) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		positional = append(positional, a)
	}
	return append(flags, positional...)
}

// takesValue reports whether the flag needs a following argument. Boolean
// flags and unknown names (flag.Parse will produce the usage error) do not
// consume the next token.
func takesValue(fs *flag.FlagSet, name string) bool {
	trimmed := strings.TrimLeft(name, "-")
	if i := strings.Index(trimmed, "="); i >= 0 {
		return false
	}
	f := fs.Lookup(trimmed)
	if f == nil {
		return false // unknown flag: reorder it verbatim; Parse reports it
	}
	bf, ok := f.Value.(interface{ IsBoolFlag() bool })
	return !ok || !bf.IsBoolFlag()
}

// targetSourceFile picks the file the regression test is named after: the file
// that actually declares the victim, so `compile` writing TestVictim's test
// lands in checkout_goflakehunter_test.go rather than next to an unrelated file.
//
// go-flake-hunter's own output is never a candidate. Naming a generated file again
// compounds the suffix (checkout_go-flake-hunter_goflakehunter_test.go) and, worse,
// leaves two files declaring the same function — the package stops compiling.
func targetSourceFile(dir, victim string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "goflakehunter"
	}
	fallback := ""
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, domain.PersistentFileSuffix) {
			continue
		}
		if victim != "" {
			if src, err := os.ReadFile(filepath.Join(dir, name)); err == nil &&
				strings.Contains(string(src), "func "+victim+"(") {
				return name
			}
		}
		if fallback == "" {
			fallback = name
		}
	}
	if fallback != "" {
		return fallback
	}
	return "goflakehunter"
}

func capsuleDir(flagValue, pkgDir string) string {
	if flagValue != "" {
		if filepath.IsAbs(flagValue) {
			return flagValue
		}
		return filepath.Join(pkgDir, flagValue)
	}
	return filepath.Join(pkgDir, domain.CapsuleDir)
}

func modulePath(dir string) string {
	cur := dir
	for {
		if _, err := os.Stat(filepath.Join(cur, "go.mod")); err == nil {
			if data, err := os.ReadFile(filepath.Join(cur, "go.mod")); err == nil {
				for _, line := range strings.Split(string(data), "\n") {
					line = strings.TrimSpace(line)
					if strings.HasPrefix(line, "module ") {
						return strings.TrimSpace(strings.TrimPrefix(line, "module "))
					}
				}
			}
			return ""
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

func baselineMissing(path string) bool {
	_, err := os.Stat(path)
	return os.IsNotExist(err)
}

// quoteArg renders one argument of a printed command so it survives the three
// shells a user may paste it into: sh, cmd and PowerShell all strip double
// quotes; POSIX single quotes are literal characters in cmd, which turned
// `replay '<abs path>'` into a directory that does not exist (H-T1).
//
// shortcut: a path containing a double quote stays unquotable on Windows,
// render per-shell once such a path exists in the wild.
func quoteArg(s string) string { return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"` }
