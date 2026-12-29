# go-flake-hunter

[![CI](https://github.com/emrelab/go-flake-hunter/actions/workflows/ci.yml/badge.svg)](https://github.com/emrelab/go-flake-hunter/actions/workflows/ci.yml)
[![Marketplace](https://img.shields.io/badge/marketplace-go--flake--hunter-brightgreen.svg)](https://github.com/marketplace/actions/go-flake-hunter)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

**Find why a Go test flakes, shrink it to a minimal witness, and keep a permanent regression test.**

`go-flake-hunter` reproduces failures caused by **test order, repetition, parallelism, and environment variables** as a single binary with **zero external Go dependencies**. Deterministic order witnesses are 1-minimal; probabilistic witnesses are the smallest set found by the search, not a guaranteed global minimum.

## Install and try it

Go 1.26 or newer (prebuilt binaries with checksums are on the [releases page](https://github.com/emrelab/go-flake-hunter/releases)):

```sh
go install github.com/emrelab/go-flake-hunter/cmd/go-flake-hunter@v0.6.0
go-flake-hunter hunt ./...
```

*(Note: `v0.6.0` is prepared on this branch and not yet tagged; until it is released, install `@v0.5.2` or build from `main`.)*

From source (`main`, included in `v0.6.0`), try a real end-to-end flaky-test walkthrough in a temporary directory without touching your project:

```sh
go build ./cmd/go-flake-hunter
./go-flake-hunter demo
```

## What a real finding looks like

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
    go-flake-hunter replay "<capsule-path>" --pkg "." -n 1

  capsule      : gfh_9d4a2c16eca3
  status       : confirmed

  next: go-flake-hunter compile "<capsule-path>" --pkg "." --verify
```

Then turn the capsule into a build-tagged regression test (`goflakehunter`) that fails while the bug exists and guards against it after the fix:

```sh
go-flake-hunter replay <capsule-path> --pkg <package-dir> -n 3
go-flake-hunter compile <capsule-path> --pkg <package-dir> --verify
```

Capsules record environment keys, never values. The scan timeout is checked **between** runs, so an in-flight test may overshoot the wall-clock budget by up to its own run timeout. In `v0.6.0` (from source until tagged), `hunt --assume-immutable-source` (experimental, requires `--fast`) reuses each package's built test binary for that single hunt; any change during the hunt — including files mutated by tests themselves — can produce stale results.

![CLI scan and regression preview](docs/go-flake-hunter-demo.gif)

## Interactive terminal

```sh
go-flake-hunter tui ./...
```

Start a scan, inspect findings, replay with `r`, preview a regression test with `g`, and confirm writes with `w`. See the [TUI guide](docs/TUI.md).

![Interactive terminal workflow](docs/tui-demo.gif)

## GitHub Actions

```yaml
- uses: emrelab/go-flake-hunter@v0.6.0
  with:
    paths: ./...
    format: markdown
    budget: "1000"
    # fail-on-flake: "true"
```

Defaults to a non-blocking report. See the [CI reproduction guide](docs/CI-REPRO.md) to shrink an already-failing `go test -json` log into a witness.

## Commands

| Command | Purpose |
|---|---|
| `hunt` | Scan packages and save findings as capsules. |
| `repro` | Investigate a known suspect or failures from a `go test -json` log. |
| `replay` | Repeat a saved witness. |
| `compile` | Generate a build-tagged regression test; `--verify` runs it. |
| `explain` | Show a saved finding without running tests. |
| `doctor` | Check prerequisites and write access. |
| `init` | Create a GitHub Actions workflow. |
| `tui` | Open the interactive workspace. |
| `demo` | Run a real flaky-test walkthrough in a temp directory (`v0.6.0` / source). |

Run `go-flake-hunter help <command>` or see the [command and CI reference](docs/REFERENCE.md) for flags, exit codes, baselines, and limitations.

## Evidence and limitations

Tested against targeted upstream flakes including [jamf-cli](docs/real-world/jamf-cli/README.md), [slug](docs/real-world/README.md), and Kubernetes cases ([real-world validation](docs/real-world/README.md), [scan notes](docs/VALIDATION-NOTES.md)); these do not establish a general detection or false-positive rate.

External services, clocks, and databases are outside the tool's control. See [capabilities and limitations](docs/REFERENCE.md#what-it-can-and-cannot-find). Want a larger multi-package sample? Try [Demo Shop](examples/demo-shop/README.md).

## Docs and development

- [Command and CI reference](docs/REFERENCE.md) · [Architecture](docs/ARCHITECTURE.md) · [Performance](docs/PERFORMANCE.md)
- [TUI guide](docs/TUI.md) · [Roadmap](ROADMAP.md) · [Contributing](CONTRIBUTING.md)

```sh
make test    # go test -race ./...
make build   # build ./go-flake-hunter
```

Apache-2.0 — [LICENSE](LICENSE).
