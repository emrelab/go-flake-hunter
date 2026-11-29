package probe_test

// P2-1 regressions (Codex final audit): a candidate measured as 2/3 must not
// disappear because a LATER seed ran out of budget. The audit's counterexample
// is reproduced verbatim (same shutdown order: baseline fail, first order
// verified 2/3, next seed hits the budget) and then extended to 1/3, no
// candidate, cancellation, a stronger later candidate and the normal path.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/domain"
	"github.com/emrelab/go-flake-hunter/internal/facts"
	"github.com/emrelab/go-flake-hunter/internal/gotest"
	"github.com/emrelab/go-flake-hunter/internal/probe"
)

// ctxRunner is a Runner whose script sees the call context; gotest.Fake does
// not, and cancellation is one of the paths under test.
type ctxRunner struct {
	run func(ctx context.Context, spec domain.RunSpec) (*domain.RunResult, error)
}

func (f *ctxRunner) Discover(context.Context, string) ([]domain.TestID, error) { return nil, nil }

func (f *ctxRunner) Run(ctx context.Context, spec domain.RunSpec) (*domain.RunResult, error) {
	return f.run(ctx, spec)
}

// orderPlan scripts one Order.Probe execution.
type orderPlan struct {
	// verification[i] is the outcome of the i-th ddmin verification round
	// (true = victim failed).
	verification []bool
	// baselineFails is the whole-package source-order run. When false the
	// source order passes, so no candidate is ever measured.
	baselineFails bool
	// shuffle answers the seed runs.
	shuffle func(seed int64) (*domain.RunResult, error)
}

func orderRunner(t *testing.T, plan orderPlan) *ctxRunner {
	t.Helper()
	verify := 0
	return &ctxRunner{run: func(ctx context.Context, spec domain.RunSpec) (*domain.RunResult, error) {
		switch {
		case spec.Source != "":
			name := domain.WitnessSubtest(strings.Trim(spec.RunRegex, "^$"), "TestVictim")
			if verify >= len(plan.verification) {
				t.Fatalf("verification round %d beyond the script (%d)", verify+1, len(plan.verification))
			}
			status := domain.StatusPass
			if plan.verification[verify] {
				status = domain.StatusFail
			}
			verify++
			return gotest.Result(spec, map[string]domain.Status{name: status}), nil
		case spec.RunRegex == "^TestVictim$":
			// Isolation control: the victim passes alone.
			return gotest.Result(spec, map[string]domain.Status{"TestVictim": domain.StatusPass}), nil
		case spec.ShuffleSeed != 0:
			return plan.shuffle(spec.ShuffleSeed)
		default:
			status := domain.StatusPass
			if plan.baselineFails {
				status = domain.StatusFail
			}
			res := gotest.Result(spec, map[string]domain.Status{"TestVictim": status})
			res.Order = []string{"TestPolluter", "TestVictim"}
			return res, nil
		}
	}}
}

// failOrder is a seed run whose source order puts the polluter first.
func failOrder(spec domain.RunSpec) (*domain.RunResult, error) {
	res := gotest.Result(spec, map[string]domain.Status{"TestVictim": domain.StatusFail})
	res.Order = []string{"TestPolluter", "TestVictim"}
	return res, nil
}

func orderTarget(t *testing.T) probe.Target {
	t.Helper()
	return probe.Target{
		Dir:  t.TempDir(),
		Test: domain.TestID{Package: "p", Name: "TestVictim"},
		Facts: facts.PkgFacts{Clause: map[string]string{
			"TestVictim": "p", "TestPolluter": "p",
		}},
	}
}

// The audit's exact counterexample: a 2/3 candidate is followed by a seed that
// cannot run. The stop must not erase the measurement.
func TestOrderKeepsTwoOfThreeCandidateWhenTheNextSeedExhaustsTheBudget(t *testing.T) {
	fake := orderRunner(t, orderPlan{verification: []bool{true, true, false}, baselineFails: true,
		shuffle: func(int64) (*domain.RunResult, error) { return nil, domain.ErrBudgetExceeded }})
	w, err := (probe.Order{Seeds: []int64{7}, Verify: 3}).Probe(context.Background(), orderTarget(t), fake)
	if !errors.Is(err, domain.ErrBudgetExceeded) {
		t.Fatalf("error = %v, want the budget error (never hidden)", err)
	}
	if w == nil || w.Verification == nil {
		t.Fatalf("witness = %+v; the measured 2/3 candidate must survive the stop", w)
	}
	if w.Verification.Failures != 2 || w.Verification.Runs != 3 {
		t.Fatalf("verification = %d/%d, want 2/3", w.Verification.Failures, w.Verification.Runs)
	}
	if len(w.Polluters) != 1 || w.Polluters[0].Name != "TestPolluter" {
		t.Fatalf("polluters = %v, want [TestPolluter]", w.Polluters)
	}
	if w.Kind != domain.KindOrder {
		t.Errorf("kind = %s, want order", w.Kind)
	}
}

// The same stop with a single reproduced round: weaker evidence, still evidence.
func TestOrderKeepsOneOfThreeCandidateWhenTheNextSeedExhaustsTheBudget(t *testing.T) {
	fake := orderRunner(t, orderPlan{verification: []bool{true, false, false}, baselineFails: true,
		shuffle: func(int64) (*domain.RunResult, error) { return nil, domain.ErrBudgetExceeded }})
	w, err := (probe.Order{Seeds: []int64{7}, Verify: 3}).Probe(context.Background(), orderTarget(t), fake)
	if !errors.Is(err, domain.ErrBudgetExceeded) {
		t.Fatalf("error = %v, want the budget error", err)
	}
	if w == nil || w.Verification == nil || w.Verification.Failures != 1 || w.Verification.Runs != 3 {
		t.Fatalf("witness = %+v; the measured 1/3 candidate must survive", w)
	}
}

// Nothing measured, budget gone: no witness may be invented.
func TestOrderReturnsNoWitnessWhenTheBudgetEndsBeforeAnyCandidate(t *testing.T) {
	// The source order passes, so nothing is measured; the first seed then
	// runs out of budget.
	fake := orderRunner(t, orderPlan{baselineFails: false,
		shuffle: func(int64) (*domain.RunResult, error) { return nil, domain.ErrBudgetExceeded }})
	w, err := (probe.Order{Seeds: []int64{7}, Verify: 3}).Probe(context.Background(), orderTarget(t), fake)
	if !errors.Is(err, domain.ErrBudgetExceeded) {
		t.Fatalf("error = %v, want the budget error", err)
	}
	if w != nil {
		t.Fatalf("witness = %+v; an unmeasured run must not produce one", w)
	}
}

// Cancellation is a stop too, and it keeps its own identity (context.Canceled,
// not a budget error) while the candidate stays.
func TestOrderKeepsCandidateWhenTheContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake := orderRunner(t, orderPlan{verification: []bool{true, true, false}, baselineFails: true,
		shuffle: func(int64) (*domain.RunResult, error) {
			cancel()
			return nil, ctx.Err()
		}})
	w, err := (probe.Order{Seeds: []int64{7, 8}, Verify: 3}).Probe(ctx, orderTarget(t), fake)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if w == nil || w.Verification == nil || w.Verification.Failures != 2 {
		t.Fatalf("witness = %+v; cancellation must not drop the 2/3 candidate", w)
	}
}

// A later seed that measures MORE reproduced rounds replaces the earlier,
// weaker candidate; the stop then reports the stronger one.
func TestOrderKeepsTheStrongestCandidateAcrossSeeds(t *testing.T) {
	// Seed 1 measures 1/3 and seed 2 measures 2/3; seed 3 hits the budget.
	fake := orderRunner(t, orderPlan{baselineFails: true,
		verification: []bool{true, false, false, true, true, false},
		shuffle: func(seed int64) (*domain.RunResult, error) {
			if seed == 2 {
				return nil, domain.ErrBudgetExceeded
			}
			return failOrder(domain.RunSpec{ShuffleSeed: seed})
		}})
	w, err := (probe.Order{Seeds: []int64{1, 2, 3}, Verify: 3}).Probe(context.Background(), orderTarget(t), fake)
	if !errors.Is(err, domain.ErrBudgetExceeded) {
		t.Fatalf("error = %v, want the budget error", err)
	}
	if w == nil || w.Verification == nil || w.Verification.Failures != 2 {
		t.Fatalf("witness = %+v; the stronger 2/3 candidate must win over 1/3", w)
	}
}

// The normal path is untouched: a fully verified witness is confirmed and no
// error is returned.
func TestOrderStillConfirmsAFullyVerifiedWitness(t *testing.T) {
	fake := orderRunner(t, orderPlan{verification: []bool{true, true, true}, baselineFails: true,
		shuffle: func(int64) (*domain.RunResult, error) {
			t.Fatal("a confirmed witness must end the search before the next seed")
			return nil, nil
		}})
	w, err := (probe.Order{Seeds: []int64{7}, Verify: 3}).Probe(context.Background(), orderTarget(t), fake)
	if err != nil || w == nil || w.Verification != nil {
		t.Fatalf("witness = %+v, err = %v; want a confirmed witness", w, err)
	}
}

// The registry carries the measured candidate out with the stop, so the
// scanner can write it instead of an empty partial capsule.
func TestRegistryCarriesTheCandidateAlongWithTheStop(t *testing.T) {
	stop := domain.ErrBudgetExceeded
	measured := &domain.Witness{
		Kind: domain.KindOrder, Victim: victim(),
		Verification: &domain.Observation{Runs: 3, Failures: 2},
	}
	reg := probe.NewRegistry(&stopProbe{err: stop, witness: measured})
	res, err := reg.Run(context.Background(), probe.Target{Test: victim(), Dir: "dir"}, &gotest.Fake{})
	if !errors.Is(err, domain.ErrBudgetExceeded) {
		t.Fatalf("error = %v, want the budget error", err)
	}
	if res == nil || res.Suspected == nil || res.Suspected.Verification == nil {
		t.Fatalf("result = %+v; the candidate must be carried out", res)
	}
	if res.Suspected.Verification.Failures != 2 {
		t.Errorf("carried failures = %d, want 2", res.Suspected.Verification.Failures)
	}
}

type stopProbe struct {
	err     error
	witness *domain.Witness
}

func (p *stopProbe) Name() string      { return "stop" }
func (p *stopProbe) Kind() domain.Kind { return domain.KindOrder }
func (p *stopProbe) Probe(context.Context, probe.Target, gotest.Runner) (*domain.Witness, error) {
	return p.witness, p.err
}
