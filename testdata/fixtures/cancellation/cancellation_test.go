package cancellation

// A package that cannot finish a scan quickly, used to test CANCELLATION.
//
// Every other fixture finishes in about a second, which makes a Ctrl+C test a
// race: on a fast runner the scan completed before the key arrived and the
// "Stopped" screen never appeared (measured on a GitHub arm64 runner,
// stage 7). Nothing here is flaky — the tests always pass — the package is just
// slow enough that a key sent while a test is executing is guaranteed to land
// mid-scan.
//
// The sleep is per test, so a single `go test` round (one hypothesis run) takes
// several seconds: with -count=10 the first probe alone needs a minute. Tests
// are independent, so the scan never finds a witness and only cancellation can
// stop it.

import (
	"testing"
	"time"
)

const slow = 1200 * time.Millisecond

func TestSlow0(t *testing.T) { time.Sleep(slow) }
func TestSlow1(t *testing.T) { time.Sleep(slow) }
func TestSlow2(t *testing.T) { time.Sleep(slow) }
func TestSlow3(t *testing.T) { time.Sleep(slow) }
func TestSlow4(t *testing.T) { time.Sleep(slow) }
func TestSlow5(t *testing.T) { time.Sleep(slow) }
