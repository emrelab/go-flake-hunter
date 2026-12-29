# go-flake-hunter

[![CI](https://github.com/emrelab/go-flake-hunter/actions/workflows/ci.yml/badge.svg)](https://github.com/emrelab/go-flake-hunter/actions/workflows/ci.yml)
[![Nightly](https://github.com/emrelab/go-flake-hunter/actions/workflows/nightly.yml/badge.svg)](https://github.com/emrelab/go-flake-hunter/actions/workflows/nightly.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/emrelab/go-flake-hunter.svg)](https://pkg.go.dev/github.com/emrelab/go-flake-hunter)
[![Marketplace](https://img.shields.io/badge/marketplace-go--flake--hunter-brightgreen.svg)](https://github.com/marketplace/actions/go-flake-hunter)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

Reproduce flaky Go tests, shrink the failure to a witness, and generate a regression test you can keep.

The tool investigates failures caused by **test order, repetition, parallelism and environment variables**. It runs locally as a single binary with no external Go module dependencies. A witness is evidence of the observed failure, not a diagnosis or a fix. Deterministic order witnesses are 1-minimal; probabilistic witnesses are the smallest set found by the search, not a guaranteed global minimum.

![CLI scan and regression preview](docs/go-flake-hunter-demo.gif)

## Install

Go 1.26 or newer:

```sh
go install github.com/emrelab/go-flake-hunter/cmd/go-flake-hunter@v0.5.2
```

Prebuilt binaries and checksums for Linux, macOS and Windows are available on the [releases page](https://github.com/emrelab/go-flake-hunter/releases).

## Quick start

In a Go project:

```sh
# Scan all packages.
go-flake-hunter hunt ./...

# Replay or generate a regression using the commands in the finding report.
go-flake-hunter replay <capsule-path> --pkg <package-dir> -n 3
go-flake-hunter compile <capsule-path> --pkg <package-dir> --verify
```

The generated test has the `goflakehunter` build tag and is expected to fail while the bug remains. Run it with `go test -tags goflakehunter`; after the fix, the same test guards against regression. The capsule records environment keys, never their values.

The scan timeout is checked **between** runs, so an in-flight test may overshoot the wall-clock budget by up to its own run timeout.

For large scans where sources and build inputs stay unchanged throughout the run, `hunt --assume-immutable-source` (experimental, requires `--fast`) reuses each package's built test binary for that single hunt; any change during the hunt — including files mutated by tests themselves — can produce stale results.

Want a project to try first? [Demo Shop](examples/demo-shop/README.md) contains an HTTP service and three deliberately flaky tests.

## Interactive terminal

```sh
go-flake-hunter tui ./...
```

Start a scan, open a finding, replay it with `r`, and preview its regression test with `g`. Use Tab to switch views and `?` for help; writing a test requires confirmation. See the [TUI guide](docs/TUI.md) for all controls and terminal requirements.

![Interactive terminal workflow](docs/tui-demo.gif)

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

Run `go-flake-hunter help <command>` for options. The [command and CI reference](docs/REFERENCE.md) covers flags, output formats, exit codes, baselines and limitations.

## GitHub Actions

```yaml
- uses: emrelab/go-flake-hunter@v0.5.2
  with:
    paths: ./...
    format: markdown
    budget: "1000"
    # fail-on-flake: "true"
```

The action defaults to a non-blocking report. See the [CI reproduction guide](docs/CI-REPRO.md) for turning an existing failing test log into a witness.

## Evidence and limitations

The tool has been tested against targeted, previously reported upstream flakes, including [jamf-cli](docs/real-world/jamf-cli/README.md), [slug](docs/real-world/README.md) and Kubernetes cases. The [real-world validation](docs/real-world/README.md) and [scan notes](docs/VALIDATION-NOTES.md) include revisions, commands and results; they do not establish a general detection or false-positive rate.

External services, clocks and databases are not controlled by the tool. Cross-process and mixed-package-clause witnesses can be replayed in supported cases but cannot always become a generated test. See [capabilities and limitations](docs/REFERENCE.md#what-it-can-and-cannot-find).

## Documentation and development

- [Command and CI reference](docs/REFERENCE.md) · [TUI guide](docs/TUI.md) · [Architecture](docs/ARCHITECTURE.md)
- [Real-world evidence](docs/real-world/README.md) · [Performance](docs/PERFORMANCE.md) · [Roadmap](ROADMAP.md) · [Contributing](CONTRIBUTING.md)

```sh
make test    # go test -race ./...
make build   # build ./go-flake-hunter
```

Apache-2.0 — [LICENSE](LICENSE).
