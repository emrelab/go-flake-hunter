package probe_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/domain"
	"github.com/emrelab/go-flake-hunter/internal/gotest"
	"github.com/emrelab/go-flake-hunter/internal/probe"
)

// countingProbe records whether the registry reached it.
type countingProbe struct{ calls int }

func (p *countingProbe) Name() string      { return "second" }
func (p *countingProbe) Kind() domain.Kind { return domain.KindOrder }
func (p *countingProbe) Probe(context.Context, probe.Target, gotest.Runner) (*domain.Witness, error) {
	p.calls++
	return nil, probe.ErrNotReproduced
}

type skipProbe struct{ calls int }

func (p *skipProbe) Name() string      { return "skip" }
func (p *skipProbe) Kind() domain.Kind { return domain.KindOrder }
func (p *skipProbe) Probe(context.Context, probe.Target, gotest.Runner) (*domain.Witness, error) {
	p.calls++
	return nil, fmt.Errorf("skipped under -count=10: %w", domain.ErrTestSkipped)
}

type witnessProbe struct{ calls int }

func (p *witnessProbe) Name() string      { return "witness" }
func (p *witnessProbe) Kind() domain.Kind { return domain.KindOrder }
func (p *witnessProbe) Probe(context.Context, probe.Target, gotest.Runner) (*domain.Witness, error) {
	p.calls++
	return &domain.Witness{Kind: domain.KindOrder, Victim: victim()}, nil
}

// A measured SKIP belongs to the RunSpec that observed it. The registry must
// not report the test as "never runs" before the hypotheses that use a
// different condition (order/env at -parallel=1, parallel at its own width)
// have spoken — that short circuit hid real order and env witnesses
// (Codex final audit, P1-1) and left a --fail-on-flake CI gate green.
func TestRegistryKeepsGoingAfterAMeasuredSkip(t *testing.T) {
	tgt := probe.Target{Test: victim(), Dir: "dir"}
	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		return gotest.Result(s, map[string]domain.Status{"TestA": domain.StatusSkip}), nil
	}}
	second := &countingProbe{}
	reg := probe.NewRegistry(probe.Repeat{}, second)

	_, err := reg.Run(context.Background(), tgt, fake)
	if !errors.Is(err, probe.ErrNotReproduced) {
		t.Fatalf("err = %v, want ErrNotReproduced from the hypothesis that measured the test", err)
	}
	if second.calls != 1 {
		t.Errorf("the later hypothesis ran %d time(s), want 1", second.calls)
	}
}

// A later hypothesis may still explain the flake; the skip must not win.
func TestRegistrySkipDoesNotCancelALaterWitness(t *testing.T) {
	tgt := probe.Target{Test: victim(), Dir: "dir"}
	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		return gotest.Result(s, map[string]domain.Status{"TestA": domain.StatusSkip}), nil
	}}
	winner := &witnessProbe{}
	reg := probe.NewRegistry(probe.Repeat{}, winner)

	res, err := reg.Run(context.Background(), tgt, fake)
	if err != nil || res.Witness == nil {
		t.Fatalf("res=%+v err=%v; a skip under one condition must not cancel a later witness", res, err)
	}
	if winner.calls != 1 {
		t.Errorf("the witness hypothesis ran %d time(s), want 1", winner.calls)
	}
}

// The "skipped" verdict is still earned: every applicable hypothesis measured
// a SKIP and none observed a PASS or FAIL.
func TestRegistryReportsSkipOnlyWhenNoHypothesisMeasured(t *testing.T) {
	tgt := probe.Target{Test: victim(), Dir: "dir"}
	first, second := &skipProbe{}, &skipProbe{}
	reg := probe.NewRegistry(first, second)

	_, err := reg.Run(context.Background(), tgt, &gotest.Fake{})
	if !errors.Is(err, domain.ErrTestSkipped) {
		t.Fatalf("err = %v, want ErrTestSkipped when every hypothesis skipped", err)
	}
	if first.calls != 1 || second.calls != 1 {
		t.Errorf("probe calls = %d, %d; want 1, 1", first.calls, second.calls)
	}
}
