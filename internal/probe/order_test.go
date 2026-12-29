package probe_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/domain"
	"github.com/emrelab/go-flake-hunter/internal/facts"
	"github.com/emrelab/go-flake-hunter/internal/gotest"
	"github.com/emrelab/go-flake-hunter/internal/probe"
)

// Cross-clause tests share one binary and are replayed by top-level selection.
func TestOrderReproducesCrossClauseSelection(t *testing.T) {
	tgt := probe.Target{
		Test: domain.TestID{Package: "p", Name: "TestVictim"},
		Dir:  t.TempDir(),
		Facts: facts.PkgFacts{Clause: map[string]string{
			"TestVictim":        "p_test",
			"TestInnerPolluter": "p",
		}},
	}

	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		if s.RunRegex == "^TestVictim$" {
			return gotest.Result(s, map[string]domain.Status{"TestVictim": domain.StatusPass}), nil
		}
		// Whole package: the inner-package test runs first, the victim fails.
		res := gotest.Result(s, map[string]domain.Status{
			"TestInnerPolluter": domain.StatusPass,
			"TestVictim":        domain.StatusFail,
		})
		res.Order = []string{"TestInnerPolluter", "TestVictim"}
		return res, nil
	}}

	w, err := probe.Order{Seeds: []int64{1}}.Probe(context.Background(), tgt, fake)
	if err != nil || w == nil || !w.CrossClause || w.CrossBinary || w.Func != "" {
		t.Fatalf("cross-clause witness = %+v, %v", w, err)
	}
	for _, run := range fake.Runs() {
		if strings.Contains(run.RunRegex, "TestFlakeWitness") {
			t.Fatal("cross-clause witness used a generated chain")
		}
	}

}

// Same-clause candidates exist but none reproduces the failure, and the
// package does contain tests from the other clause: the missing ingredient is
// across the visibility boundary. Top-level selection still reproduces it.
func TestOrderFallsBackToCrossClauseSelection(t *testing.T) {
	tgt := probe.Target{
		Test: domain.TestID{Package: "p", Name: "TestVictim"},
		Dir:  t.TempDir(),
		Facts: facts.PkgFacts{Clause: map[string]string{
			"TestVictim":        "p_test",
			"TestSibling":       "p_test",
			"TestInnerPolluter": "p",
		}},
	}

	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		switch {
		case s.RunRegex == "^TestVictim$":
			return gotest.Result(s, map[string]domain.Status{"TestVictim": domain.StatusPass}), nil
		case strings.HasPrefix(s.RunRegex, "^TestFlakeWitness"):
			// The victim inside the witness passes: same-clause candidates do not explain it.
			return gotest.Result(s, nil), nil
		default:
			res := gotest.Result(s, map[string]domain.Status{
				"TestSibling":       domain.StatusPass,
				"TestInnerPolluter": domain.StatusPass,
				"TestVictim":        domain.StatusFail,
			})
			res.Order = []string{"TestSibling", "TestInnerPolluter", "TestVictim"}
			return res, nil
		}
	}}

	w, err := probe.Order{Seeds: []int64{1}}.Probe(context.Background(), tgt, fake)
	if err != nil || w == nil || !w.CrossClause {
		t.Fatalf("cross-clause fallback = %+v, %v", w, err)
	}

}

// Single-clause packages must behave unchanged: the same-clause polluter is found.
func TestOrderSingleClauseStillFindsPolluter(t *testing.T) {
	tgt := probe.Target{
		Test: domain.TestID{Package: "p", Name: "TestVictim"},
		Dir:  t.TempDir(),
		Facts: facts.PkgFacts{Clause: map[string]string{
			"TestVictim":   "p",
			"TestPolluter": "p",
		}},
	}

	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		switch {
		case s.RunRegex == "^TestVictim$":
			return gotest.Result(s, map[string]domain.Status{"TestVictim": domain.StatusPass}), nil
		case strings.HasPrefix(s.RunRegex, "^TestFlakeWitness"):
			// The witness brings the victim down.
			name := strings.Trim(s.RunRegex, "^$")
			res := gotest.Result(s, nil)
			res.Outcomes[domain.WitnessSubtest(name, "TestVictim")] = domain.Outcome{Status: domain.StatusFail}
			return res, nil
		default:
			res := gotest.Result(s, map[string]domain.Status{
				"TestPolluter": domain.StatusPass,
				"TestVictim":   domain.StatusFail,
			})
			res.Order = []string{"TestPolluter", "TestVictim"}
			return res, nil
		}
	}}

	w, err := probe.Order{Seeds: []int64{1}}.Probe(context.Background(), tgt, fake)
	if err != nil {
		t.Fatalf("a witness was expected: %v", err)
	}
	if len(w.Polluters) != 1 || w.Polluters[0].Name != "TestPolluter" {
		t.Fatalf("polluter = %+v", w.Polluters)
	}
}

// Ctrl-C mid-search must leave no witness file: leftover debris breaks every
// later build in the package and the user has to delete it by hand.
func TestOrderCancelLeavesNoWitnessFile(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tgt := probe.Target{
		Test: domain.TestID{Package: "p", Name: "TestVictim"},
		Dir:  dir,
		Facts: facts.PkgFacts{Clause: map[string]string{
			"TestVictim":   "p",
			"TestPolluter": "p",
		}},
	}

	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		switch {
		case s.RunRegex == "^TestVictim$":
			return gotest.Result(s, map[string]domain.Status{"TestVictim": domain.StatusPass}), nil
		case strings.HasPrefix(s.RunRegex, "^TestFlakeWitness"):
			cancel() // the user pressed Ctrl-C
			return nil, context.Canceled
		default:
			res := gotest.Result(s, map[string]domain.Status{
				"TestPolluter": domain.StatusPass,
				"TestVictim":   domain.StatusFail,
			})
			res.Order = []string{"TestPolluter", "TestVictim"}
			return res, nil
		}
	}}

	_, err := probe.Order{Seeds: []int64{1}}.Probe(ctx, tgt, fake)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected a cancellation error, got %v", err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(dir, "zz_goflakehunter_witness_*"))
	if len(leftovers) > 0 {
		t.Errorf("witness files left behind: %v", leftovers)
	}
}

func TestOrderRetainsPartialVerificationAsSuspected(t *testing.T) {
	for _, failures := range []int{0, 2, 3} {
		t.Run(fmt.Sprint(failures), func(t *testing.T) {
			rounds := 0
			tgt := probe.Target{Dir: t.TempDir(), Test: domain.TestID{Package: "p", Name: "TestVictim"}, Facts: facts.PkgFacts{Clause: map[string]string{"TestVictim": "p", "TestPolluter": "p"}}}
			fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
				if s.RunRegex == "^TestVictim$" {
					return gotest.Result(s, map[string]domain.Status{"TestVictim": domain.StatusPass}), nil
				}
				if strings.Contains(s.RunRegex, "TestFlakeWitness") {
					rounds++
					name := strings.Trim(s.RunRegex, "^$")
					status := domain.StatusPass
					if rounds <= failures {
						status = domain.StatusFail
					}
					return gotest.Result(s, map[string]domain.Status{domain.WitnessSubtest(name, "TestVictim"): status}), nil
				}
				if s.ShuffleSeed != 0 {
					res := gotest.Result(s, map[string]domain.Status{"TestVictim": domain.StatusPass})
					res.Order = []string{"TestVictim", "TestPolluter"}
					return res, nil
				}
				res := gotest.Result(s, map[string]domain.Status{"TestVictim": domain.StatusFail})
				res.Order = []string{"TestPolluter", "TestVictim"}
				return res, nil
			}}
			w, err := probe.Order{Seeds: []int64{1}, Verify: 3}.Probe(context.Background(), tgt, fake)
			if rounds != 3 {
				t.Fatalf("verification stopped early: %d", rounds)
			}
			switch failures {
			case 0:
				if w != nil || !errors.Is(err, domain.ErrNotReproduced) {
					t.Fatalf("zero reproduction retained: %+v %v", w, err)
				}
			case 2:
				if w == nil || w.Verification == nil || w.Verification.Failures != 2 || !errors.Is(err, domain.ErrNotReproducible) {
					t.Fatalf("partial=%+v %v", w, err)
				}
			case 3:
				if w == nil || w.Verification != nil || err != nil {
					t.Fatalf("confirmed=%+v %v", w, err)
				}
			}
		})
	}
}

func TestCrossClauseKeepsObservedShuffleSeed(t *testing.T) {
	tgt := probe.Target{Dir: t.TempDir(), Test: domain.TestID{Name: "TestVictim"}, Facts: facts.PkgFacts{Clause: map[string]string{"TestVictim": "p_test", "TestPolluter": "p"}}}
	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		status := domain.StatusPass
		if s.ShuffleSeed == 21 {
			status = domain.StatusFail
		}
		res := gotest.Result(s, map[string]domain.Status{"TestVictim": status})
		res.Order = []string{"TestPolluter", "TestVictim"}
		return res, nil
	}}
	w, err := probe.Order{Seeds: []int64{21}}.Probe(context.Background(), tgt, fake)
	if err != nil || w == nil || !w.CrossClause || w.Seed != 21 {
		t.Fatalf("seeded witness=%+v %v", w, err)
	}
	var isolated, selected int
	for _, s := range fake.Runs() {
		switch s.RunRegex {
		case "^TestVictim$":
			isolated++
			if s.ShuffleSeed != 0 {
				t.Fatalf("isolation unexpectedly shuffled: %+v", s)
			}
		case domain.SelectionRegex(*w):
			selected++
			if s.ShuffleSeed != 21 {
				t.Fatalf("selected replay lost seed: %+v", s)
			}
		case "":
		default:
			t.Fatalf("unexpected selector: %+v", s)
		}
	}
	if isolated != 1 || selected != 3 {
		t.Fatalf("wanted one isolation run and three verification rounds, got %d and %d", isolated, selected)
	}
}

func TestOrderRequiresAnIsolatedPassBeforeConfirmingShuffle(t *testing.T) {
	tgt := probe.Target{Dir: t.TempDir(), Test: domain.TestID{Name: "TestVictim"}, Facts: facts.PkgFacts{
		Clause: map[string]string{"TestVictim": "p", "TestPolluter": "p"},
	}}
	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		if s.RunRegex == "^TestVictim$" {
			return gotest.Result(s, map[string]domain.Status{"TestVictim": domain.StatusSkip}), nil
		}
		if s.Source != "" {
			return gotest.Result(s, map[string]domain.Status{
				domain.WitnessSubtest(domain.WitnessFuncName, "TestVictim"): domain.StatusFail,
			}), nil
		}
		status, order := domain.StatusPass, []string{"TestVictim", "TestPolluter"}
		if s.ShuffleSeed != 0 {
			status, order = domain.StatusFail, []string{"TestPolluter", "TestVictim"}
		}
		res := gotest.Result(s, map[string]domain.Status{"TestVictim": status})
		res.Order = order
		return res, nil
	}}
	w, err := (probe.Order{Seeds: []int64{1}}).Probe(t.Context(), tgt, fake)
	if w != nil || !errors.Is(err, domain.ErrNotReproduced) {
		t.Fatalf("shuffled failure with skipped isolation yielded witness=%+v err=%v", w, err)
	}
}

func TestOrderReportsBrokenWhenIsolationFails(t *testing.T) {
	tgt := probe.Target{
		Test:  domain.TestID{Package: "p", Name: "TestVictim"},
		Dir:   t.TempDir(),
		Facts: facts.PkgFacts{Clause: map[string]string{"TestPolluter": "p", "TestVictim": "p"}},
	}
	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		res := gotest.Result(s, map[string]domain.Status{"TestVictim": domain.StatusFail})
		res.Order = []string{"TestPolluter", "TestVictim"}
		return res, nil
	}}
	_, err := (probe.Order{Seeds: []int64{1}}).Probe(t.Context(), tgt, fake)
	if !errors.Is(err, domain.ErrBrokenTest) {
		t.Fatalf("err = %v, want ErrBrokenTest", err)
	}
}

// TestOrderStopsWhenPermutationSpaceIsExhausted verifies the early-stop when
// all n! permutations have been observed. With 2 tests, n! = 2. The fake
// returns the baseline order for seed=0 (baseline run) and for the first
// seed, then the other permutation for the second seed. The victim never
// fails. The loop must stop after seeing both distinct permutations:
// 1 baseline + 2 seed runs = 3 total.
func TestOrderStopsWhenPermutationSpaceIsExhausted(t *testing.T) {
	tgt := probe.Target{
		Test: domain.TestID{Package: "p", Name: "TestA"},
		Dir:  t.TempDir(),
		Facts: facts.PkgFacts{Clause: map[string]string{
			"TestA": "p",
			"TestB": "p",
		}},
	}

	seedCount := 0
	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		if s.RunRegex == "^TestA$" {
			return gotest.Result(s, map[string]domain.Status{"TestA": domain.StatusPass}), nil
		}
		var order []string
		if s.ShuffleSeed == 0 {
			// Baseline run (no shuffle)
			order = []string{"TestA", "TestB"}
		} else {
			seedCount++
			if seedCount%2 == 1 {
				// First seed returns same as baseline
				order = []string{"TestA", "TestB"}
			} else {
				// Second seed returns the other permutation
				order = []string{"TestB", "TestA"}
			}
		}
		res := gotest.Result(s, map[string]domain.Status{"TestA": domain.StatusPass, "TestB": domain.StatusPass})
		res.Order = order
		return res, nil
	}}

	_, err := probe.Order{Seeds: probe.DefaultSeeds}.Probe(context.Background(), tgt, fake)
	if !errors.Is(err, domain.ErrNotReproduced) {
		t.Fatalf("expected ErrNotReproduced, got %v", err)
	}
	if fake.CallCount() != 3 {
		t.Fatalf("expected 3 runs (1 baseline + 2 seeds), got %d", fake.CallCount())
	}
}

// TestOrderSkipsShuffleForSingleTest verifies that with n=1 (only one test
// in the package), the seed loop is skipped entirely because 1! = 1 and the
// baseline run already covers the only permutation.
func TestOrderSkipsShuffleForSingleTest(t *testing.T) {
	tgt := probe.Target{
		Test: domain.TestID{Package: "p", Name: "TestA"},
		Dir:  t.TempDir(),
		Facts: facts.PkgFacts{Clause: map[string]string{
			"TestA": "p",
		}},
	}

	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		if s.RunRegex == "^TestA$" {
			return gotest.Result(s, map[string]domain.Status{"TestA": domain.StatusPass}), nil
		}
		res := gotest.Result(s, map[string]domain.Status{"TestA": domain.StatusPass})
		res.Order = []string{"TestA"}
		return res, nil
	}}

	_, err := probe.Order{Seeds: probe.DefaultSeeds}.Probe(context.Background(), tgt, fake)
	if !errors.Is(err, domain.ErrNotReproduced) {
		t.Fatalf("expected ErrNotReproduced, got %v", err)
	}
	if fake.CallCount() != 1 {
		t.Fatalf("expected 1 run (baseline only, no shuffle), got %d", fake.CallCount())
	}
	runs := fake.Runs()
	if len(runs) != 1 || runs[0].ShuffleSeed != 0 {
		t.Fatalf("expected single baseline run with ShuffleSeed=0, got %+v", runs)
	}
}

// TestOrderDoesNotStopWhilePermutationsRemain verifies that the early-stop
// does NOT trigger when distinct permutations observed < n!. With 3 tests,
// n! = 6. The fake always returns the same order. All 12 seeds must be tried:
// 1 baseline + 12 seeds = 13 total runs.
func TestOrderDoesNotStopWhilePermutationsRemain(t *testing.T) {
	tgt := probe.Target{
		Test: domain.TestID{Package: "p", Name: "TestA"},
		Dir:  t.TempDir(),
		Facts: facts.PkgFacts{Clause: map[string]string{
			"TestA": "p",
			"TestB": "p",
			"TestC": "p",
		}},
	}

	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		if s.RunRegex == "^TestA$" {
			return gotest.Result(s, map[string]domain.Status{"TestA": domain.StatusPass}), nil
		}
		res := gotest.Result(s, map[string]domain.Status{"TestA": domain.StatusPass, "TestB": domain.StatusPass, "TestC": domain.StatusPass})
		res.Order = []string{"TestA", "TestB", "TestC"}
		return res, nil
	}}

	_, err := probe.Order{Seeds: probe.DefaultSeeds}.Probe(context.Background(), tgt, fake)
	if !errors.Is(err, domain.ErrNotReproduced) {
		t.Fatalf("expected ErrNotReproduced, got %v", err)
	}
	if fake.CallCount() != 13 {
		t.Fatalf("expected 13 runs (1 baseline + 12 seeds), got %d", fake.CallCount())
	}
}

// TestOrderIgnoresShortPermutation proves a seed run that reports FEWER tests
// than the baseline (an aborted/partial run) does not count toward exhaustion.
// 2 tests => space 2. Baseline order [TestA TestB]. Seed 1 returns only
// [TestA] (truncated). Seed 2 returns [TestB TestA]. With the guard: 3 runs
// total (baseline + 2 seeds). Without the guard the truncated order would be
// counted as a distinct permutation, seen would hit 2 and the loop would stop
// after 2 runs.
func TestOrderIgnoresShortPermutation(t *testing.T) {
	tgt := probe.Target{
		Test: domain.TestID{Package: "p", Name: "TestA"},
		Dir:  t.TempDir(),
		Facts: facts.PkgFacts{Clause: map[string]string{
			"TestA": "p",
			"TestB": "p",
		}},
	}

	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		if s.RunRegex == "^TestA$" {
			return gotest.Result(s, map[string]domain.Status{"TestA": domain.StatusPass}), nil
		}
		var order []string
		if s.ShuffleSeed == 0 {
			// Baseline run
			order = []string{"TestA", "TestB"}
		} else if s.ShuffleSeed <= 1 {
			// Seed 1: truncated run (only TestA ran)
			order = []string{"TestA"}
		} else {
			// Seed 2+: the other full permutation
			order = []string{"TestB", "TestA"}
		}
		res := gotest.Result(s, map[string]domain.Status{"TestA": domain.StatusPass, "TestB": domain.StatusPass})
		res.Order = order
		return res, nil
	}}

	_, err := probe.Order{Seeds: probe.DefaultSeeds}.Probe(context.Background(), tgt, fake)
	if !errors.Is(err, domain.ErrNotReproduced) {
		t.Fatalf("expected ErrNotReproduced, got %v", err)
	}
	if fake.CallCount() != 3 {
		t.Fatalf("expected 3 runs (baseline + 2 seeds), got %d", fake.CallCount())
	}
}

// A seed whose failure cannot be shrunk (here: the victim ran first, so there
// is no candidate before it) must not end the search. Measured: an unrelated
// first-seed failure hid the real polluter that a later seed orders correctly.
func TestOrderTriesNextSeedAfterUnshrinkableFailure(t *testing.T) {
	tgt := probe.Target{
		Test: domain.TestID{Package: "p", Name: "TestVictim"},
		Dir:  t.TempDir(),
		Facts: facts.PkgFacts{Clause: map[string]string{
			"TestVictim":   "p",
			"TestPolluter": "p",
		}},
	}
	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		switch {
		case strings.HasPrefix(s.RunRegex, "^TestFlakeWitness"):
			return gotest.Result(s, map[string]domain.Status{
				"TestFlakeWitness/victim/TestVictim": domain.StatusFail,
			}), nil
		case s.RunRegex == "^TestVictim$":
			return gotest.Result(s, map[string]domain.Status{"TestVictim": domain.StatusPass}), nil
		case s.ShuffleSeed == 1:
			res := gotest.Result(s, map[string]domain.Status{"TestVictim": domain.StatusFail})
			res.Order = []string{"TestVictim", "TestPolluter"} // victim first: unshrinkable
			return res, nil
		case s.ShuffleSeed == 2:
			res := gotest.Result(s, map[string]domain.Status{"TestVictim": domain.StatusFail})
			res.Order = []string{"TestPolluter", "TestVictim"}
			return res, nil
		}
		return gotest.Result(s, map[string]domain.Status{
			"TestPolluter": domain.StatusPass,
			"TestVictim":   domain.StatusPass,
		}), nil
	}}

	w, err := probe.Order{Seeds: []int64{1, 2}, Verify: 2}.Probe(context.Background(), tgt, fake)
	if err != nil {
		t.Fatalf("the second seed must still be tried: %v", err)
	}
	if len(w.Polluters) != 1 || w.Polluters[0].Name != "TestPolluter" {
		t.Fatalf("polluters = %v, want [TestPolluter]", w.Polluters)
	}
}

func TestOrderContinuesAfterUnconfirmedShuffle(t *testing.T) {
	for _, tc := range []struct {
		name          string
		firstFailures int
		laterConfirms bool
	}{
		{"zero then confirmed", 0, true},
		{"partial then confirmed", 1, true},
		{"partial survives", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tgt := probe.Target{Dir: t.TempDir(), Test: domain.TestID{Name: "TestVictim"}, Facts: facts.PkgFacts{
				Clause: map[string]string{"TestVictim": "p", "TestFirst": "p", "TestSecond": "p"},
			}}
			firstRounds := 0
			triedSecond := false
			fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
				if s.Source != "" {
					src, err := os.ReadFile(filepath.Join(tgt.Dir, domain.WitnessFileName("search")))
					if err != nil {
						return nil, err
					}
					status := domain.StatusFail
					if strings.Contains(string(src), domain.PolluterLabel("TestFirst")) {
						firstRounds++
						if firstRounds > tc.firstFailures {
							status = domain.StatusPass
						}
					}
					return gotest.Result(s, map[string]domain.Status{
						domain.WitnessSubtest(domain.WitnessFuncName, "TestVictim"): status,
					}), nil
				}
				status, order := domain.StatusPass, []string{"TestVictim", "TestFirst", "TestSecond"}
				switch s.ShuffleSeed {
				case 1:
					status, order = domain.StatusFail, []string{"TestFirst", "TestVictim", "TestSecond"}
				case 2:
					triedSecond = true
					order = []string{"TestSecond", "TestVictim", "TestFirst"}
					if tc.laterConfirms {
						status = domain.StatusFail
					}
				}
				res := gotest.Result(s, map[string]domain.Status{"TestVictim": status})
				res.Order = order
				return res, nil
			}}
			w, err := (probe.Order{Seeds: []int64{1, 2}, Verify: 2}).Probe(t.Context(), tgt, fake)
			if !triedSecond || firstRounds != 2 || w == nil || len(w.Polluters) != 1 {
				t.Fatalf("second seed tried=%t, first verification rounds=%d, witness=%+v, err=%v", triedSecond, firstRounds, w, err)
			}
			if tc.laterConfirms {
				if err != nil || w.Verification != nil || w.Polluters[0].Name != "TestSecond" {
					t.Fatalf("want confirmed second witness, got %+v, err=%v", w, err)
				}
			} else if !errors.Is(err, domain.ErrNotReproducible) || w.Polluters[0].Name != "TestFirst" ||
				w.Verification == nil || w.Verification.Runs != 2 || w.Verification.Failures != 1 {
				t.Fatalf("want first witness with 1/2 verification, got %+v, err=%v", w, err)
			}
		})
	}
}

// A skip is a fact about the conditions this probe observed. When every
// measured permutation skipped, order reports the skip instead of "this class
// does not explain it"; the registry needs that distinction to keep the
// "skipped" report status without cancelling other hypotheses.
func TestOrderReportsSkipAfterEveryMeasuredOrderSkipped(t *testing.T) {
	tgt := probe.Target{
		Test: domain.TestID{Package: "p", Name: "TestVictim"},
		Dir:  t.TempDir(),
		Facts: facts.PkgFacts{Clause: map[string]string{
			"TestVictim": "p", "TestFirst": "p", "TestSecond": "p",
		}},
	}
	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		return gotest.Result(s, map[string]domain.Status{
			"TestVictim": domain.StatusSkip, "TestFirst": domain.StatusPass, "TestSecond": domain.StatusPass,
		}), nil
	}}
	w, err := (probe.Order{Seeds: []int64{1}}).Probe(t.Context(), tgt, fake)
	if w != nil || !errors.Is(err, domain.ErrTestSkipped) {
		t.Fatalf("witness=%+v err=%v; an all-skip order sweep is a skip", w, err)
	}
}

// The baseline skip must not be generalised to the shuffle seeds: an order that
// runs the test and passes means the class was measured and ruled out.
func TestOrderBaselineSkipDoesNotCancelAShuffleRun(t *testing.T) {
	tgt := probe.Target{
		Test: domain.TestID{Package: "p", Name: "TestVictim"},
		Dir:  t.TempDir(),
		Facts: facts.PkgFacts{Clause: map[string]string{
			"TestVictim": "p", "TestFirst": "p", "TestSecond": "p",
		}},
	}
	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		status := domain.StatusPass
		if s.ShuffleSeed == 0 {
			status = domain.StatusSkip
		}
		return gotest.Result(s, map[string]domain.Status{
			"TestVictim": status, "TestFirst": domain.StatusPass, "TestSecond": domain.StatusPass,
		}), nil
	}}
	w, err := (probe.Order{Seeds: []int64{1}}).Probe(t.Context(), tgt, fake)
	if w != nil || !errors.Is(err, domain.ErrNotReproduced) {
		t.Fatalf("witness=%+v err=%v; a shuffled PASS means the test did run", w, err)
	}
	if errors.Is(err, domain.ErrTestSkipped) {
		t.Fatal("the baseline SKIP was generalised over a measured PASS")
	}
}
