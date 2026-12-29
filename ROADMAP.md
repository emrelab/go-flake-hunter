# Roadmap

The goal of go-flake-hunter is to turn a flaky Go test into a failure
you can reproduce locally and a regression test you can keep.

The sections below describe priorities. Their order may change as we
learn from real projects. There are no fixed release dates.

## Now — Make scan results trustworthy

Developers should be able to tell what ran, what failed, and what
remains unknown from a single CI report.

- Distinguish build errors, package failures, and tests that never ran.
- Make incomplete scans visible in terminal output, JSON, and CI summaries.
- Verify that both runners agree on which tests ran and how they finished.
- Measure missed failures and false alarms against known flaky and stable tests.

## Next — Reduce the cost of a scan

Use the same test cases to compare speed, memory use, and findings
before and after each optimization.

- Reuse package information across tests in the same scan.
- Reuse compiled binaries when their build inputs are unchanged.
- Keep confirmation runs independent so a cached result never counts
  as another reproduction.
- Process large CI logs incrementally to limit memory use.
- Share scan and reporting logic across commands to keep behavior consistent.

## Later — Make the first investigation easier

The first run should take a developer from a failing test to a
reproduction command they can share with a teammate.

- Offer a one-command demo with a known failure and a working fix.
- Preview scan scope and estimated cost before running a large suite.
- Let users resume interrupted investigations when the checkout is unchanged.
- Show the next replay or regression-test command in CI summaries.
- Simplify installation and upgrades through package managers.

## Future — Ideas to explore

These ideas depend on feedback from teams using the tool in CI.

- Compare scan history locally to spot recurring failures.
- Open a saved finding in an editor and jump to the relevant test.
- Share a self-contained report that a reviewer can read offline.

## What would make v1.0 ready?

Teams should be able to upgrade the tool without rewriting their CI
workflows or losing the ability to replay saved failures.

- Document stable CLI flags, exit codes, and machine-readable formats.
- Verify compatibility with saved capsules from earlier releases.
- Test installation, scanning, replay, and regression generation on
  Linux, macOS, and Windows.
- Show reproducible results on independent Go projects, including
  cases where the tool cannot isolate a failure.
- Keep the core tool local, with no required service or external Go modules.
