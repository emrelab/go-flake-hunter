# cancellation

A package that intentionally takes a long time to scan.

Every other fixture finishes in about a second, which makes the TUI's Ctrl+C
check a race: on a fast runner the scan completed before the key arrived, the
TUI correctly showed its result, and the "Stopped" screen never appeared
(measured on a GitHub arm64 runner, stage 7).

Each test here sleeps for over a second, so a single `go test` round takes
several seconds and the first probe needs a minute at `-count=10`. Waiting for
one of these tests to be *executing* is therefore a readiness signal rather than
a sleep guess: a key sent at that moment cannot arrive after the scan ended.

Nothing here is flaky — the tests always pass — so a scan of this package is
only ever stopped by cancellation, which is exactly the property the check needs.
