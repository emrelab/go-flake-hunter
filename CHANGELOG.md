# Changelog

All notable changes to this project are documented here.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/);
this project adheres to [Semantic Versioning](https://semver.org/).

## [Unreleased]

## [0.6.0] — 2026-12-29

### Added

- **One-command demo (`go-flake-hunter demo`)**: runs a real `hunt --fast=false`
  and `replay -n 2` against a self-contained flaky test in an isolated temporary
  directory without touching the caller's project, baseline, `GOENV`/`GOWORK`/
  `GOFLAGS`, or persistent `testbin` cache.
- **Experimental `hunt --assume-immutable-source`**: opt-in flag (default
  `false`, requires `--fast`) that reuses each package's compiled test binary
  within a single hunt in a private temporary directory, cleaned up on normal
  exit or cancellation.
- **`domain.RunBuildFailed` status**: package-level build failures are now
  reported distinctly from `package-failed` in JSON `packages` output.

### Changed

- **GitHub Action and `init` default run budget aligned to `1000`** (keeping the
  10m wall-clock limit on shared CI runners), so Demo Shop's 203 runs complete
  cleanly instead of hitting exit 4.
- **CI workflow streamlining**: added PR `concurrency` cancellation to `ci.yml`
  and removed the redundant `internal/cli/...` `-count=1` repeat step. Added
  `concurrency` and a 90m timeout to `nightly.yml`'s `self-hunt-full`.
- **`docs-drift` matches whole phrases**: the "no release exists" check looked
  for the fragment "cut yet", which matched the middle of the Turkish word
  "mevcut" and failed CI on a roadmap that never mentioned releases.
- **Action metadata matches the product**: the Marketplace description claimed
  a 1-minimal witness unconditionally (deterministic witnesses are 1-minimal;
  probabilistic ones are the smallest set the search found — the limitation
  every other surface states), `format` lists `sarif`, and a SARIF document is
  no longer pasted into the job summary as raw JSON.
- **`CONTRIBUTING` describes the CI matrix it has**: the race suite runs on all
  three operating systems with Go 1.26 and 1.27, not 1.27 on Linux only.
- **README first impression**: leads with what the tool does, a two-command
  install/run path, and a real `hunt` output snippet; pins prepared release
  references to `v0.6.0`.

### Performance

- **`Compiled.Discover` seeds the `importPath` cache** from structured
  `go test -json -list` output (Demo Shop: `go list -f` `14 → 1`).
- **`scanner.envCache` caches `gotest.TargetEnv` (`GOFLAGS`, `GOVERSION`) per
  module root** (Demo Shop: `go env` `17 → 4` with `--fast=true`, `16 → 3` with
  `--fast=false`).
- **DDMin skips redundant complement evaluations** when `len(chunks) == 2`.
- **Opt-in `--assume-immutable-source`** (Apple M4, warm 5-run alternating
  medians, `--budget 1000 --jobs 4 --fast=true`):
  - Demo Shop: `7.52s → 3.23s` (**2.33×**), `go test -c` `195 → 13`, CPU
    `50.19s → 12.89s`.
  - 100-test parallel fixture: `26.07s → 8.79s` (**2.97×**), `go test -c`
    `313 → 1`, CPU `58.93s → 6.56s`.
  - Default `--fast=true` wall time is unchanged (`7.52s → 7.55s`) because
    `go test -c` dominates.

### Fixed

- **Structured test discovery (`go test -json -list`)**: distinguishes
  `TestMain` panics/exits (`package-failed`, exit 7) from real build failures
  (`build-failed`, exit 6), rejects truncated JSON streams as incomplete, and
  no longer skips a valid `func TestMain(t *testing.T)`.
- **Verification evidence preservation**: interrupted or budget-stopped
  verifications keep measured `suspected` evidence and accurate completed-run
  counts instead of discarding evidence or confirming incomplete runs.
- **Runner parity (`Compiled` vs `Exec`)**: `Count > 1` panics/`os.Exit` never
  convert earlier passing rounds into failures; non-empty `spec.Env` delegates
  to `Exec`; unavailable binary cache safely falls back to `Exec`; `doctor`
  warns when a regular file blocks cache creation.
- **`GOFLAGS` `-tags` parity**: matches Go's `tagsFlag.Set` parsing (quoted
  space-separated and comma-separated forms) and preserves literal commas across
  `PackageFiles`, `Exec`, and `Compiled`.
- **`facts.Scan` signature validation**: matches `cmd/go/internal/load/test.go`
  `isTestFunc("T")` (supports valid `type T = testing.T` alias chains, rejects
  `*SharedT`/fake/defined types, handles alias cycles safely) and flags
  mixed-clause duplicate test names as `ErrUnsupportedTest`.
- **Per-module `envCache` isolation**: `goEnvRoot` keys strictly on the nearest
  `go.mod` so distinct modules under `go.work` never share cached `GOFLAGS` or
  `GOVERSION` when `GOWORK=off` or explicit workspace paths are used.
- **GitHub Action reliability**: handles multiline `FS_PATHS` safely under
  Bash 3.2 `set -u` with globbing disabled, sanitizes `FS_FORMAT` report
  extensions, emits `sarif` output only after a file is produced, and fixes the
  Windows source-build fallback (`mkdir -p` + `.exe`).
- **CLI and Markdown UX**: removed bogus `go test` argument placeholder from
  `--fast` help, aligned `--debug` in top-level help, and qualified
  cross-binary polluter names with a `witness | cross-binary` row in Markdown
  reports.
- **A committed capsule's reproduce command carries only paths a reader can
  use**: `hunt` rendered `repro.command` with absolute paths while
  `target.relDir` and `target.polluterRelDir` were already relative, so a
  capsule shared from another machine reproduced nothing. Paths inside the
  invocation tree are now relative; a path outside it stays absolute, because a
  chain of `..` is no more portable, only harder to read.
- **`compile` keeps the capsule's recorded directory**: the command assigned the
  resolved package directory to `Target.RelDir`, so every `compile`/`compile
  --verify` wrote a machine-specific absolute path into the committed regression
  test's "Reproduce" header and into the stored capsule (whose id did not
  change, so the evidence changed silently). The capsule keeps what its hunt
  recorded; rendering uses the invocation directory.
- **A clean scan names the tests that never ran**: the skipped-test list was
  written on the package worker and dropped when the worker's result merged
  into the scan, so the text summary said only "flake not found" for a package
  whose tests all skipped. JSON output was already correct.
- **A `TestMain` that dies before listing is a package failure, not a build
  failure**: the package compiles and the test binary runs, so exit 6 ("package
  does not build") sent the reader looking for a compiler error that is not
  there. It now reports exit 7 with the package named, matching the exit-code
  contract and `repro --from-json`'s existing split.
- **A corrupt capsule is a usage error**: a truncated download, merge conflict
  or hand edit was classified as an internal error — exit 2 with an "internal
  error" sentence, which tells the user to file a bug for their own artifact.
  The class check below it already stated the rule.
- **The jamf-cli recording's file links resolve**: its capsule keeps the
  pre-rename `fs_` prefix (the transcripts are evidence and stay untouched), but
  the README linked a `gfh_` file that does not exist.
- **A relative capsule path recorded on Windows replays elsewhere**: the
  relative forms of `relDir`, `polluterRelDir` and the reproduce command now use
  forward slashes, which the go tool, the shell and this CLI all accept. A
  capsule produced on Windows used to carry `sub\pkg`, which Linux and macOS read
  as one literal directory name. An absolute path keeps its native separators:
  it names one machine's filesystem, so it has no portable spelling, and
  rewriting it broke the invariant that the reproduce command names exactly the
  path the store wrote.
- **Two Action invocations in one job no longer share a file**: the report and
  SARIF paths were fixed names under `$RUNNER_TEMP`, so a matrix or a workflow
  that used the action twice overwrote the first run's report, and the summary
  and upload steps published whichever file survived. Each invocation now writes
  into its own directory and publishes the path as a step output; the SARIF file
  also no longer collides with `--format sarif`'s own report name.
- **`doctor` names the fix when a directory has no tests of its own**:
  `doctor .` on a directory whose tests live in subpackages reported
  "matched no test packages" and nothing else. It now suggests `./...`, which is
  the pattern that actually covers the checkout.

## [0.5.2] — 2026-12-06

### Performance

- Buffer small test JSON streams and decode larger streams as they arrive. Skip
  normalization searches when their required characters are absent.
- On an Apple M4, three paired high-output runs per mode measured 27% and 33%
  lower paired median wall time with the compiled runner and Go driver,
  respectively. Median peak RSS fell by 22% and 40%. One compiled pair was slower.
  Five warm pairs of a 1,200-test clean scan had a paired median difference of
  about 0%, and a single cold pair was 2% slower. The cause of earlier clean-scan
  slowdowns remains unresolved.

### Changed

- Pin installation instructions and the generated GitHub Actions workflow to
  v0.5.2.

## [0.5.1] — 2026-12-05

### Fixed
- **`go install …@vX` reports the real version**: the linker stamp is empty on
  that path (the Go command cannot pass `-ldflags`), so the binary called
  itself `dev` while the module was v0.5.0 — in `version` output, in the SARIF
  driver name and in every capsule's `tool.version`, which is the field a
  shared capsule uses to say where its evidence came from. The version now
  resolves as: explicit linker stamp, then the main module version Go records
  in the build info, then `dev`. Pre-release and pseudo-version suffixes are
  preserved (`v0.5.1-rc.1` → `0.5.1-rc.1`); `(devel)` and a missing build info
  still report `dev`. Release binaries and the Action's prebuilt fast path are
  unchanged: they pass `-ldflags` and the stamp still wins. A plain `go build`
  in a tagged or committed checkout now reports what Go recorded
  (the tag or a pseudo-version) instead of `dev`; `-buildvcs=false` still
  yields `dev`.

## [0.5.0] — 2026-12-04

### Changed
- **Minimality is claimed only where it is earned**: `search.Minimize` now
  documents the contract per predicate. A deterministic predicate still yields a
  1-minimal set (and never a global minimum); a probabilistic one yields "the
  smallest set this search found and then observed reproducing N times", with no
  minimality guarantee — re-verification bounds the reproduction claim, it does
  not repair a reduction the search never took. The README, `docs/ARCHITECTURE.md`
  and `domain.Witness` said otherwise.
- **Go baseline**: module `go` directive moved from 1.24 to 1.26. Building from
  source now needs Go 1.26+; prebuilt binaries and `go install` under the
  default `GOTOOLCHAIN=auto` are unaffected. The floor for *target* repos stays
  at 1.24 — that one lives in `doctor`, not in `go.mod`.
- **Fast runner parity**: the compiled runner now runs the test binary with
  `-test.v=test2json`, so a test that prints `--- FAIL: TestX` stays an output
  event instead of becoming a failure. `GOFLAGS` carrying test-runtime flags
  (`-skip`, `-run`, `-short`, ...) delegates to the `go test` path, because the
  direct binary run cannot honour them.
- **test2json resolution**: fixed the argument order to `go tool -n test2json`.
  The old spelling exits 2 on Go 1.26+, so every run silently used the slow
  `go tool` fallback the performance document claimed was gone.

### Fixed
- **The Action reports the real flake count in every format**: `flakes` was read
  out of the rendered report with a text pattern, and a SARIF document matched
  none of them, so a scan with a confirmed flake reported `flakes=0` while the
  gate correctly exited 1. It is now counted from the capsule store — the
  format-independent record — with the documented contract (confirmed findings
  only; suspected, partial and broken are reported but never counted) and a hard
  error instead of a silent zero when a capsule cannot be read.
- **The TUI summary states skipped tests**: it counted broken tests only, so a
  package whose tests all skipped read as a clean scan. The line now names its
  two units ("… findings; … broken, … skipped tests") and a conditional SKIP that
  another hypothesis explained stays out of the skipped count.
- **A measured order candidate survives a budget stop**: the order probe keeps
  the strongest witness it has already observed (k/n reproduced) when a later
  seed runs out of budget or the context is cancelled, the registry carries it
  out with the stop, and the scanner writes it as a `suspected` capsule instead
  of an empty `partial` one. The stop still decides the exit code (4/130) and
  the capsule is never promoted to `confirmed`.
- **GOFLAGS is parsed the way `go` parses it**: quoted whole-token forms
  (`'-exec=/shim'`) are no longer invisible to the fast runner's safety check,
  so a wrapper that the go command would apply is not silently skipped (measured:
  a false confirmed env capsule). Unparseable or unreadable GOFLAGS falls back to
  the `go test` path instead of guessing.
- **GOFLAGS discovery honours cancellation**: `go env GOFLAGS` runs on the
  caller's context, cancellation and deadlines keep their identity, and only a
  successful read is memoized — a failed read is retried and never reported as
  "no runtime flags".
- **A package-level failure is not "no failing tests"**: `repro --from-json`
  now reports a log whose TestMain (or suite harness) failed the package as
  exit 7 (`package failed`), while named suspects from a mixed log are still
  processed. Build failures keep exit 6.
- **A SKIP no longer cancels the other hypotheses**: order and env run the
  package at `-parallel=1` and parallel uses its own width, so a test that skips
  at repeat's default parallelism can still fail under those conditions. The
  registry records the skip per observation and reports `skipped` only when no
  hypothesis measured a PASS or FAIL; a budget that cannot pay for the remaining
  conditions is an incomplete scan (exit 4), never a clean one.
- **Replay requires the polluter to have run**: a skipped polluter emits a
  terminal event, which used to count as a completed round and turn a cross-
  binary, cross-clause or same-package replay into `0/3 reproduced, 3/3
  completed` (exit 3) — read by the generated CI gate as a fixed flake. A
  skipped or missing required step is now an incomplete round (exit 7), and a
  failed polluter stage is no longer reported as "not reproduced".
- **Generated CI workflow**: hunt preserves its CLI exit code and publishes
  capsules after a failing run. Report write failures return 10. Workflows
  with a replay gate build one CLI from the consumer's pinned Go module for
  both steps. A legacy CLI without a completion count still fails closed.
- **SKIP is not PASS**: the repeat and env probes now require a measured PASS or
  FAIL on both sides of a comparison. A skip-then-fail sequence no longer
  confirms a repeat witness, and a value-dependent env flake that fails in
  isolation is no longer reported as `broken` — the registry keeps a broken
  verdict but lets the remaining hypotheses explain it first.
- **Cross-binary clean start**: every candidate round re-checks that the victim
  passes before the polluter stage, so leftover state cannot confirm an
  innocent polluter.
- **Order seeds**: a permutation whose failure cannot be shrunk no longer ends
  the shuffle sweep; the next seed is tried.
- **`os.Exit` tests**: the compiled path synthesizes the missing terminal events
  from a non-zero exit, so a test that kills the process is a failure, not an
  unfinished run.
- **`TestMain` that exits non-zero for `-list`**: `Discover` keeps the printed
  test list instead of reporting a build failure (a package that tests fine was
  skipped with exit 6).
- **Oversized log lines**: a `--from-json` line beyond the 8 MiB buffer is a
  usage error naming the limit, not an internal error.
- **Replay/compile attribution**: an unverified "victim fails in isolation"
  precondition now rejects witnesses whose victim fails on its own, instead of
  reporting an unrelated breakage as a reproduced flake.
- **`repro --from-json`**: `{}` no longer counts as evidence of a test log, and
  a stream that starts tests without a terminal event is refused as truncated
  instead of reading as "no failing tests".
- **Env replay**: `--env KEY=<value redacted>` is rejected as a usage error
  instead of producing the false "stale capsule" verdict.
- **Report sanitisation**: capsule-supplied text (note, reproduce command,
  evidence) is stripped of terminal control sequences in text and markdown
  output; a shared capsule can no longer script the reader's terminal.
- **Multi-package exit code**: a run-wide budget/cancel failure now decides the
  exit code even when an earlier package failed on its own.
- **TUI replay/preview/compile** pass the selected package with `--pkg`, so a
  capsule listed from another checkout resolves in that checkout.
- **Action**: a report the `tee` step cannot write now fails the step instead
  of publishing an empty report path with exit 0.
- **`make test-repeat`**: raised the package timeout to 45m (the cli
  subprocess-heavy packages exceed Go's 10m default at `-count=10`).
- **Docs**: `Minimize`'s claim is corrected to 1-minimal (not a global
  minimum) in the README, ARCHITECTURE and ddmin comments.

## [0.4.0] — 2026-11-20

### Added
- **CI artifact reliability**: Artifact ID-based download in quality job eliminates intermittent download failures in PR CI (`.github/workflows/ci.yml`)
- **PERFORMANCE.md documentation**: Corrected SpecKey benchmark claims and dense normalization trade-off disclosure
- **CI artifact reliability fix**: Artifact ID-based download using upload step's `artifact-id` output

### Changed
- **Nightly CI exit code**: Budget exhaustion (exit 4) now correctly preserved instead of converted to success
- **Benchmark fixture naming**: `gen_%03d_test.go` → `gen%03d_test.go` to avoid Go architecture suffix conflicts
- **CI artifact download**: Switched from name-based to ID-based download for deterministic artifact retrieval
- **Performance documentation**: Corrected SpecKey benchmark claims (baseline already ~100 ns/op on Go 1.27.4) and dense normalization trade-off (increased allocation count, similar bytes)

### Fixed
- **Nightly CI exit code 4 → 0**: Budget-exhausted self-hunts now correctly report exit 4 instead of silently succeeding
- **Benchmark fixture exclusion**: Files like `gen_386_test.go` no longer excluded on non-386 architectures
- **CI artifact download failures**: Intermittent "Artifact not found" errors eliminated via ID-based download

### Performance
- **AST scanning**: ~40-45% latency reduction and ~45% allocation reduction at 400 files (25.5 ms → 14.8 ms, 17.4 MB → 9.5 MB) through `parser.SkipObjectResolution` and AST reuse
- **Log normalization**: Clean inputs allocate 0 bytes (was 724 B/op); noisy logs allocate 50-70% fewer bytes; dense synthetic workloads trade allocation count (5041 vs 80) for similar bytes
- **Cache key generation**: Optimized with single `strings.Builder` and standard integer formatting

## [0.3.0] — 2026-11-13