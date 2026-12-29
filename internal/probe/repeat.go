package probe

import (
	"context"
	"fmt"

	"github.com/emrelab/go-flake-hunter/internal/domain"
	"github.com/emrelab/go-flake-hunter/internal/gotest"
)

// Repeat detects state that survives between executions of the same test in one
// process: `go test -count=1` passes, `-count=N` fails on a later round.
//
// This is the cheapest probe by an order of magnitude — one extra invocation —
// so it runs first. A global counter, a reused temp path, a closed channel and
// a leaked goroutine all surface here without any ordering logic.
type Repeat struct {
	// Count is how many times to run the test in-process. 0 -> DefaultRepeatCount.
	Count int
}

// DefaultRepeatCount is enough for accumulation bugs and still fast.
const DefaultRepeatCount = 10

// Name implements Probe.
func (Repeat) Name() string { return "repeat" }

// Kind implements Probe.
func (Repeat) Kind() domain.Kind { return domain.KindRepeat }

// Probe implements Probe.
//
// Cost discipline: a clean test costs ONE run, not four. The repeat run comes
// first, because `-count=N` also covers the "fails always" case — a test that
// is simply broken fails there too, and only that path pays for the extra
// baseline that distinguishes "broken" from "flaky". With ~100 tests in a real
// package, the order of these two calls is the difference between a 5 second
// scan and a 20 second one.
func (p Repeat) Probe(ctx context.Context, tgt Target, r gotest.Runner) (*domain.Witness, error) {
	count := p.Count
	if count <= 0 {
		count = DefaultRepeatCount
	}
	regex := "^" + tgt.Test.Name + "$"

	// Repeated: state accumulates in-process.
	rep, err := runFor(ctx, r, tgt.Test.Name, domain.RunSpec{
		Package:  tgt.Dir,
		RunRegex: regex,
		Count:    count,
	})
	if err != nil {
		return nil, err
	}
	if rep.BuildFailed {
		return nil, buildFailed(tgt, rep)
	}
	if !rep.Failed(tgt.Test.Name) {
		// Only a measured PASS rules the class out. A SKIP or a missing result
		// is not a pass; it is absence of evidence.
		if rep.Passed(tgt.Test.Name) {
			return nil, ErrNotReproduced
		}
		// Measured SKIP: the test did not run under these flags. Do not claim
		// any other hypothesis will see the same absence — it may use a
		// different parallelism or count — so report the condition, not a
		// universal verdict.
		return nil, fmt.Errorf("%s skipped with -count=%d at the default parallelism: %w", tgt.Test.Name, count, domain.ErrTestSkipped)
	}

	// It failed. Broken or flaky? A single run decides: broken tests fail
	// alone too, and no ordering edit or repeat count will help them.
	base, err := runFor(ctx, r, tgt.Test.Name, domain.RunSpec{
		Package:  tgt.Dir,
		RunRegex: regex,
		Count:    1,
	})
	if err != nil {
		return nil, err
	}
	if base.BuildFailed {
		return nil, buildFailed(tgt, base)
	}
	if base.Failed(tgt.Test.Name) {
		// Fails on its own too: not a flake, a broken test.
		return nil, domain.ErrBrokenTest
	}
	if !base.Passed(tgt.Test.Name) {
		// The single-run baseline skipped: "it fails only when repeated" cannot
		// be established from an unobserved baseline.
		return nil, domain.Wrap(domain.ErrNotReproduced, "%s skipped in the single-run baseline", tgt.Test.Name)
	}

	// Confirm determinism with two independent post-discovery verification runs.
	// Discovery itself is conditioned on failing and must not be counted as one
	// of the verification trials. Only measured PASS/FAIL rounds count toward
	// Observation.Runs; SKIP is absence of measurement, never a pass.
	const verifyRounds = 2
	verifyCtx := domain.FreshRuns(ctx)
	measured, failures, skipped := 0, 0, 0
	for i := 0; i < verifyRounds; i++ {
		again, err := runFor(verifyCtx, r, tgt.Test.Name, domain.RunSpec{
			Package:  tgt.Dir,
			RunRegex: regex,
			Count:    count,
		})
		if err != nil {
			if failures > 0 && domain.IsInterruption(err) {
				return repeatWitness(tgt, count, measured, failures, true), err
			}
			return nil, err
		}
		if again.BuildFailed {
			return nil, buildFailed(tgt, again)
		}
		switch st, ok := measuredStatus(again, tgt.Test.Name); {
		case ok && st == domain.StatusFail:
			measured++
			failures++
		case ok:
			measured++
		default:
			skipped++
		}
	}
	if measured == verifyRounds && failures == verifyRounds {
		return repeatWitness(tgt, count, verifyRounds, verifyRounds, false), nil
	}
	if failures > 0 {
		return repeatWitness(tgt, count, measured, failures, true),
			domain.Wrap(domain.ErrNotReproducible, "%s reproduced in %d/%d measured verification -count=%d runs", tgt.Test.Name, failures, measured, count)
	}
	if measured == 0 && skipped > 0 {
		return nil, domain.Wrap(domain.ErrNotReproducible, "%s skipped on verification -count=%d runs", tgt.Test.Name, count)
	}
	return nil, domain.Wrap(domain.ErrNotReproducible, "%s did not fail on verification -count=%d runs", tgt.Test.Name, count)
}

func repeatWitness(tgt Target, count, runs, failures int, suspected bool) *domain.Witness {
	w := &domain.Witness{
		Kind:   domain.KindRepeat,
		Victim: tgt.Test,
		Flags:  domain.Flags{Count: count},
		Runs:   runs,
	}
	if suspected {
		obs := domain.Observe(runs, failures)
		w.Verification = &obs
	}
	return w
}
