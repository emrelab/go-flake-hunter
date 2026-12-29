# Command and CI reference

Real output from `testdata/fixtures/order-basic`:

```text
flake found: TestVictim
  package      : fixture/orderbasic
  class        : order
  polluter     : TestPolluter
  run          : 3/3 failed
  Wilson 95%   : 43.9%–100.0%
  reproduced   : all 3/3 runs
  evidence     : TestPolluter writes, TestVictim reads: seeded

  reproduce:
    go-flake-hunter replay ".go-flake-hunter/gfh_9d4a2c16eca3.json" --pkg "." -n 1

  capsule      : gfh_9d4a2c16eca3
  status       : confirmed
```

## Commands

### Interactive terminal

From your Go project, run `go-flake-hunter tui` for the full-screen workspace.
Running `go-flake-hunter` without arguments also opens it when stdin and stdout
are interactive terminals; scripts and CI retain the normal command interface.

The four views cover scan setup, searchable findings, live activity and settings.
Start a scan explicitly, inspect its witness, replay it three times, then preview
the generated regression test before confirming a write. Confirmed, suspected
and partial results keep their distinct statuses. Ctrl+C stops the current task
and preserves any partial evidence; leaving during a task asks for confirmation.

```sh
go-flake-hunter tui ./... --budget 300 --timeout 10m --jobs 4
```

Use arrows or `j`/`k`, Enter to select, Tab or `1`–`4` to switch views, `/` to
filter findings, `r` to replay, `g` to preview a regression and `?` for help.
The preview's `w` action asks for `y` before writing. On terminals supporting
bracketed paste, clipboard text only enters editors and cannot trigger actions.
`q` exits.

Native console support covers Linux, macOS and Windows, with no runtime
dependencies. `NO_COLOR=1` disables styling. A terminal of at least 60×20 is
required; the viewport is capped at 240×100. Settings apply to the current
session. See [the TUI guide](TUI.md) for behavior and validation details.

| Command | What it does | Runs tests? |
|---|---|---|
| `hunt <pkg...>` | scans packages, classifies, writes capsules | ✅ |
| `repro <pkg> [Test]` | shrinks one known suspect (the budget goes to a single test); `--from-json FILE\|-` takes a failed `go test -json` log instead of typing suspects | ✅ |
| `compile [id] [--verify]` | generates a permanent regression test from a capsule; `--verify` runs the artifact once | with `--verify` |
| `replay [id]` | runs the witness N times, verifies determinism | ✅ |
| `explain [id]` | renders a capsule as a text/JSON/markdown report | ❌ |
| `init [dir]` | writes a `.github/workflows/go-flake-hunter.yml` scaffold | ❌ |
| `doctor [pkg...]` | checks the selected Go toolchain, test package directories and write access | ❌ |

### Terminal and CI output

`go-flake-hunter help <command>` shows examples and options grouped by task.
Flags work before or after package arguments; `--` marks the end of flags.

`hunt` and `repro` show package progress, the active hypothesis, elapsed time
and the shared run budget on an interactive terminal. Diagnostics clear the
live line before printing. CI and redirected text output use ordinary progress
lines with no terminal control sequences. Choose `--progress plain` for logs
or `--progress off` for quiet progress. Automatic progress is disabled for
JSON, Markdown and SARIF; explicit progress still goes to stderr, never into
the report document.

Text hunts summarize confirmed findings, suspected findings, broken tests and
packages that could not finish separately. Confirmed, compilable witnesses
include the exact `compile --verify` command with their capsule and package
paths. A suspected finding is never summarized as a clean scan.

Before a long scan, run `go-flake-hunter doctor` (a bare command checks `./...`).
It checks prerequisites without compiling or executing the target tests, probes
write access with a temporary file that it removes, and reports optional
Git/race prerequisites.
Existing capsule directories are checked too. It does not create a capsule
directory or change configuration. `doctor --format json` emits one
`go-flake-hunter/doctor/v1` document; failed checks return exit 2, and cancellation
or a doctor timeout returns exit 130. Its checks do not certify that tests compile or pass.
Environment checks default to a 30-second timeout; use `doctor --timeout 2m`
when the selected toolchain needs a download.

Shared flags: `--format text|json|markdown|sarif` · `--budget N` · `--timeout 10m` ·
`--run-timeout 2m` · `--seeds N` · `--repeat N` · `--capsule-dir DIR` · `--fail-on-flake` · `--race`
· `-v` · `--debug` (internal error detail) · `--short` (scan with `-short`:
the target's own short-skipping tests do not spend the budget) · `--fast`
(default; build the test binary once per run with `go test -c` and execute it
directly instead of paying the go tool's fixed cost on every run — measured
1.7× faster on a 14-test package, and more on packages whose own tests are
quick; `--fast=false` for toolchain-identical execution). `hunt` also
takes `--assume-immutable-source` (experimental, default `false`, requires
`--fast`: reuses each package's compiled test binary within a single hunt in a
private temporary directory; any source or build-input change during the hunt —
including files mutated by tests themselves — can produce stale results) · `--changed` ·
`--base REF` · `--baseline FILE` · `--write-baseline` · `--polluter-pkg PKG`
(cross-binary suspect, see below) · `--sarif FILE` (write SARIF 2.1.0 alongside
any format — one hunt feeds both the job summary and code scanning). `compile`
also takes `--pkg DIR`, `--print`, `--dry-run` and `--verify`.

When present, `.go-flake-hunter/baseline.json` is loaded from the working
directory. `--baseline FILE` selects a different file.

Baselines use commit-independent defect fingerprints (`go-flake-hunter/baseline/v2`),
so an unrelated commit does not turn a known flake into a new finding. The
fingerprint covers module, victim package/name, class, polluter identities,
environment keys and same-/cross-process shape; run flags and provenance stay
in the capsule. Legacy v1 baselines must be regenerated explicitly with
`go-flake-hunter hunt ./... --write-baseline` (add `--baseline FILE` for a custom
path). Scan every previously baselined package: v1 hashes cannot be migrated
without their witnesses. Corrupt baseline files are refused, including during
`--write-baseline`.

New regression files include the victim name, for example
`checkout_TestVictim_goflakehunter_test.go`. Compiling a second victim from the
same source file preserves the first. Recompiling one victim updates that
victim's regression; an existing legacy generated file is reused for its own
victim to avoid duplicate declarations. User-owned output files are never
overwritten.

`compile --verify` keeps three verdicts apart — `verified` (the red reproduced),
`green-not-reproduced` and `skipped-missing-env` — records the one it got in
the capsule's `verifyStatus`, and exits 3 unless the artifact actually turned
red. A skipped run is never a green verification.

`replay` makes the same distinction on the other side of the contract: a witness
that no longer fails is exit 3 ("may already be fixed"), a witness whose package
no longer **compiles** is exit 6. Reading the second as the first is how a
mid-refactor tree deletes a real capsule. The witness function name comes from
the capsule, so a package that already defines `TestFlakeWitness` replays under
the name the hunt actually used (`TestFlakeWitness_2`).

`--race` never narrows the search: the witness is found without race, then
verified once with `-race`. If it does not reproduce, the capsule's `"race"`
field stays `false` and the report adds a "not reproduced under a race run"
note — evidence is never invented.

`--format json` produces **a single document** (`flakes: []` on a clean run):

```json
{ "schema": "go-flake-hunter/v2", "flakes": [ { "id": "gfh_…", "kind": "order", … } ],
  "runs": 42, "maxRuns": 1000, "packages": [] }
```

Package-level failures, incomplete runs, and broken tests appear in `packages`
without stopping the rest of the scan, so the same document also carries every
finding from the packages that did run. Build failures also appear in `packages`
and stop the scan with exit 6.
Partial capsules carry `"conclusion": "inconclusive"` in reports.

`go-flake-hunter init --replay-capsule .go-flake-hunter/gfh_ID.json` adds a regression
gate for a committed capsule. A reproduced failure turns CI red. The gate turns
green after replay reports three completed rounds with no reproduction. An
incomplete replay or a binary without an explicit completion count, including
v0.4.0, leaves a zero-reproduction result unknown and exits
nonzero. The replay workflow builds both steps’ shared CLI from the module pinned
in your go.mod. Pin a revision with replay completion support, or use a local
`replace` pointing to a committed copy of that source before release. Ordinary
hunt-only workflows install the published CLI. Cross-binary capsules replay both stages without a generated test.

`hunt --jobs N` scans up to N package directories concurrently (default
`min(NumCPU, 4)`). All workers share one run/time budget and reports merge in
package order. Use `--jobs 1` for repositories whose different packages share
external state. `--polluter-pkg` scans are serialized so their two-stage
sequences cannot overlap sibling package scans. `repro` remains serial.

| Capsule status | Meaning | CI behavior |
|---|---|---|
| `confirmed` | every verification round reproduced | eligible for `--fail-on-flake`, baseline and compile |
| `suspected` | some verification rounds reproduced; reports include k/n and Wilson 95% interval | advisory SARIF review/note; excluded from gate/baseline; compile refuses |
| `partial` | scan stopped before a verdict | exit 4 for budget, 130 for cancellation |

A suspected-only hunt returns 0 with its findings; a suspected-only `repro`
returns 3 because strict reproduction was not achieved. `replay` can gather new
observations from a suspected capsule without promoting its stored status.
Intervals summarize the small observed sample; they do not promise a future
failure rate. The Action's `flakes` output counts confirmed findings only, in
every `format`: suspected, partial and broken results are reported and uploaded
but never counted, and a known baseline flake stays counted while the gate stays
green.

## Exit codes

CI scripts bind to these; no path fails silently with 0.

| Code | Meaning |
|---|---|
| `0` | completed `hunt` (including advisory suspected findings), or confirmed reproduction (gate off) |
| `1` | new confirmed flake or test that fails in isolation (`--fail-on-flake`) |
| `2` | usage error |
| `3` | `repro`: the requested test did not reproduce within budget; `compile --verify`: the artifact stayed green **or was skipped for a missing env var** |
| `4` | budget exceeded (partial capsule written) |
| `5` | unsupported witness form or compile of a non-confirmed/cross-clause/cross-binary capsule |
| `6` | package does not build |
| `7` | a package failed independently of its tests or its run did not complete; the scan still covers the other packages and names this one as skipped |
| `10` | internal error (detail with `--debug`) |
| `130` | cancelled (SIGINT) |

## What it can and cannot find

| Class | Status | Witness |
|---|---|---|
| `repeat` — repeats in the same process | ✅ | `-count=N` |
| `order` — another test runs first | ✅ | polluter→victim chain, shrunk with ddmin |
| `parallel` — only when concurrent | ✅ | witness with `t.Parallel()` on every step + `-parallel=N` |
| `env` — depends on an env var | ✅ | the key is stored in the capsule, **never the value** |
| subtests (`t.Run` tree) | ✅ | the parent test is called; verdicts fold onto subtests |
| `TestMain` | ✅ | the witness is installed in the same package, `TestMain` runs too |
| internal/external test clauses in one directory | ✅ order | one test binary, top-level `-run` selection and recorded shuffle seed; replay supported, compile refuses because one generated file cannot call both clauses |
| pollution across separate package processes | ⚠️ `--polluter-pkg` | only state that **survives the process boundary** (files, ports): hunt names the two-stage command `go test <polluter> && go test <victim>`, `replay` runs both stages. In-memory globals cannot cross two binaries — no witness is claimed. `compile` refuses these honestly (exit 5) and prints the runnable command |
| time/network/DB dependent | ⚠️ advisory detection | static clock/network/database/random calls are named on stderr before probing; external services are not controlled or emulated |

Dependency call sites are package-wide syntax hints, not proof of a cause or
an excuse to skip a reproducible test. Aliased imports are recognized, values
are never captured, and dynamic dispatch may be invisible. A synctest bubble
virtualizes its clock but does not make external I/O deterministic. Literal env
differences continue to record keys only and give the concrete replay input.

The application-global fixture matrix in
[`testdata/fixtures/app-globals`](../testdata/fixtures/app-globals) measures a static
evidence gap in all three shapes, with no witness recall loss in those three
cases. Deeper production-code analysis remains deferred pending measured need.

## GitHub Actions

Listed on the Marketplace as
[**go-flake-hunter**](https://github.com/marketplace/actions/go-flake-hunter) —
the same name as the repository, so the listing and the `uses:` line below
match.

```yaml
- uses: emrelab/go-flake-hunter@v0.5.2
  with:
    paths: ./...
    format: markdown
    budget: "200"
    # fail-on-flake: "true"   # if you want the gate
```

**Budget defaults differ by surface, on purpose.** Local `hunt` starts at 1000
runs / 5m — a laptop can afford the coverage of `./...`; the Action and the
`go-flake-hunter init` scaffold start at 200 runs / 10m, because a shared runner's
wall clock is the scarce resource and ten minutes is what a job can spend on one
hunt before it looks hung. Pass `budget:`/`--budget` and `timeout:`/`--timeout`
when you want the same shape on both.

The action prefers the prebuilt binary of its own tag (verified against
`SHA256SUMS`) and falls back to building its own source from
`GITHUB_ACTION_PATH`: pinning a release tag is what says which version is
running, with no waiting on the proxy. Pin a tag, never a branch — `@main`
means every run of your CI silently executes whatever landed this morning.
Go 1.26+ is required
(`actions/setup-go` is on you).

Turn an already-red `go test` log into a PR comment — `repro --from-json` shrinks
the log's own failures to a witness, no re-scan: [`docs/CI-REPRO.md`](CI-REPRO.md).

`go-flake-hunter init` writes this file into your repo (it never overwrites an
existing one). The default is soft mode: a newly adopted flake hunter that
turns CI red on day one gets removed on day two.
