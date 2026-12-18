package probe_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/domain"
	"github.com/emrelab/go-flake-hunter/internal/gotest"
	"github.com/emrelab/go-flake-hunter/internal/probe"
)

// incompleteProbe models a probe whose own run did not finish: a whole-package
// control run that outlived the per-run timeout on a large package.
type incompleteProbe struct{ calls int }

func (p *incompleteProbe) Name() string      { return "stalled" }
func (p *incompleteProbe) Kind() domain.Kind { return domain.KindParallel }
func (p *incompleteProbe) Probe(context.Context, probe.Target, gotest.Runner) (*domain.Witness, error) {
	p.calls++
	return nil, domain.Wrap(domain.ErrIncomplete, "whole package at parallel 1, timeout 1m0s: test timed out")
}

// A probe that could not finish must not end the scan: later hypotheses still
// get to speak.
func TestRegistryContinuesAfterIncompleteProbe(t *testing.T) {
	tgt := probe.Target{Test: victim(), Dir: "dir"}
	stalled := &incompleteProbe{}
	second := &countingProbe{}
	reg := probe.NewRegistry(stalled, second)

	_, err := reg.Run(context.Background(), tgt, &gotest.Fake{})
	if second.calls != 1 {
		t.Fatalf("the later hypothesis ran %d time(s), want 1", second.calls)
	}
	if !errors.Is(err, domain.ErrIncomplete) {
		t.Fatalf("err = %v, want ErrIncomplete: an unfinished probe is not a clean package", err)
	}
	if !strings.Contains(err.Error(), "stalled probe could not finish") {
		t.Errorf("err = %v; the message must name the probe that stalled", err)
	}
	if !strings.Contains(err.Error(), "whole package at parallel 1") {
		t.Errorf("err = %v; the message must describe the run that stalled", err)
	}
}

// A witness found by a later probe is strong evidence; it wins over an earlier
// probe that could not be evaluated.
func TestRegistryWitnessWinsOverIncompleteProbe(t *testing.T) {
	tgt := probe.Target{Test: victim(), Dir: "dir"}
	stalled := &incompleteProbe{}
	winner := &witnessProbe{}
	reg := probe.NewRegistry(stalled, winner)

	res, err := reg.Run(context.Background(), tgt, &gotest.Fake{})
	if err != nil || res.Witness == nil {
		t.Fatalf("res=%+v err=%v; a witness must not be lost because an earlier probe stalled", res, err)
	}
	if winner.calls != 1 {
		t.Errorf("the witness hypothesis ran %d time(s), want 1", winner.calls)
	}
}

// Global cancellation is not a probe-local gap: it must stop the scan at once.
func TestRegistryCancellationStillStopsAfterIncompleteProbe(t *testing.T) {
	tgt := probe.Target{Test: victim(), Dir: "dir"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	second := &countingProbe{}
	reg := probe.NewRegistry(&incompleteProbe{}, second)

	_, err := reg.Run(ctx, tgt, &gotest.Fake{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if second.calls != 0 {
		t.Errorf("a later probe ran after the scan was cancelled: %d call(s)", second.calls)
	}
}

// The diagnostic names what was actually requested: whole-package vs a test
// selection, parallelism, shuffle seed, count and timeout.
func TestRunIncompleteMessageDescribesTheRun(t *testing.T) {
	tgt := probe.Target{Test: victim(), Dir: "dir"}
	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		return nil, domain.Wrap(domain.ErrIncomplete, "test timed out")
	}}
	_, err := probe.NewRegistry(probe.Repeat{Count: 2}).Run(context.Background(), tgt, fake)
	if !errors.Is(err, domain.ErrIncomplete) {
		t.Fatalf("err = %v, want ErrIncomplete", err)
	}
	for _, want := range []string{"repeat probe could not finish", "test selection ^TestA$", "count 2", "timeout 2m0s"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v; missing %q", err, want)
		}
	}
}

// The effective timeout (--run-timeout) is filled into the result's spec by the
// runner; the message must name that value, not the raw spec's zero default.
func TestRunIncompleteMessagePrefersObservedTimeout(t *testing.T) {
	tgt := probe.Target{Test: victim(), Dir: "dir"}
	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		res := gotest.Result(s, nil)
		res.Spec.Timeout = 45 * time.Second
		return res, domain.Wrap(domain.ErrIncomplete, "test timed out")
	}}
	_, err := probe.NewRegistry(probe.Repeat{Count: 1}).Run(context.Background(), tgt, fake)
	if !errors.Is(err, domain.ErrIncomplete) {
		t.Fatalf("err = %v, want ErrIncomplete", err)
	}
	if want := "timeout 45s"; !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v; missing %q", err, want)
	}
}
