package search

import (
	"context"
	"fmt"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

// Predicate answers "does this subset still reproduce the failure?".
//
// It is allowed to be expensive (it runs a build) and it may answer from a
// single observation, so its "no" can be wrong. Minimize re-verifies the set it
// publishes and refuses one it cannot reproduce, but it cannot undo a reduction
// it never took: a wrong "no" leaves a larger witness behind. A deterministic
// predicate supports the 1-minimal claim; a probabilistic one does not — see
// Minimize.
type Predicate func(ctx context.Context, subset []domain.TestID) (bool, error)

// Minimize shrinks candidates to a small subset the predicate still accepts, and
// confirms that subset by re-running the predicate verify times.
//
// What the result guarantees depends on the predicate:
//
//   - Deterministic: the result is 1-minimal — no single member can be dropped
//     and still satisfy the predicate. The final granularity step tests every
//     single-member removal before the loop stops, and a deterministic "no" is
//     evidence. It is still NOT a global minimum: ddmin can stop at AB while a
//     lone D would also reproduce, because order-probe predicates are
//     non-monotone.
//   - Probabilistic: minimality is NOT guaranteed. One observation's "no" does
//     not show that a smaller set fails, so a drop rejected during the search may
//     reproduce on the next run. What is published is the smallest subset this
//     search happened to find and then observe reproducing verify times. The
//     re-runs bound a different claim — "this set reproduces" — and prove
//     nothing about "no smaller set does". Reports and the UI must say that
//     rather than promise a minimal witness.
//
// verify < 1 is coerced to 1: publishing an unverified witness is the one
// outcome worse than finding nothing.
func Minimize(ctx context.Context, candidates []domain.TestID, pred Predicate, verify int) ([]domain.TestID, error) {
	if len(candidates) == 0 {
		return nil, fmt.Errorf("%w: no candidates", domain.ErrInternal)
	}
	if verify < 1 {
		verify = 1
	}

	min, err := ddmin(ctx, candidates, pred)
	if err != nil {
		return nil, err
	}

	failures, firstMiss := 0, 0
	for i := 0; i < verify; i++ {
		ok, err := pred(domain.FreshRuns(ctx), min)
		if err != nil {
			if failures > 0 && domain.IsInterruption(err) {
				return min, &VerificationError{Observation: domain.Observe(i, failures), FirstMiss: i + 1, Cause: err}
			}
			return nil, err
		}
		if ok {
			failures++
		} else if firstMiss == 0 {
			firstMiss = i + 1
		}
	}
	if failures != verify {
		return min, &VerificationError{Observation: domain.Observe(verify, failures), FirstMiss: firstMiss}
	}
	return min, nil
}

// ddmin is the classic Zeller delta-debugging loop.
//
// n starts at 2 and doubles only when neither a subset nor its complement
// reduces; every accepted reduction resets n to 2 because the problem got
// smaller. Complexity is O(n²) predicate calls worst case, O(n log n) typical —
// for the ≤ 50 candidates the order probe considers, that is tens of builds.
func ddmin(ctx context.Context, candidates []domain.TestID, pred Predicate) ([]domain.TestID, error) {
	cur := append([]domain.TestID(nil), candidates...)
	n := 2

	for len(cur) >= 2 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		chunks := split(cur, n)
		reduced := false

		// 1) Is any single chunk enough?
		for _, c := range chunks {
			ok, err := pred(ctx, c)
			if err != nil {
				return nil, err
			}
			if ok {
				cur, n, reduced = c, 2, true
				break
			}
		}
		if reduced {
			continue
		}

		// 2) Is dropping one chunk still enough?
		// When len(chunks) <= 2, every complement equals the other chunk
		// already tested in step 1. Skipping it avoids redundant builds (for
		// probabilistic predicates it trades away an accidental second try on
		// the same half, which verification—not search—is responsible for).
		if len(chunks) > 2 {
			for i := range chunks {
				comp := complement(chunks, i)
				if len(comp) == 0 {
					continue
				}
				ok, err := pred(ctx, comp)
				if err != nil {
					return nil, err
				}
				if ok {
					cur, reduced = comp, true
					if n > 2 {
						n--
					}
					break
				}
			}
			if reduced {
				continue
			}
		}

		// 3) Neither worked: refine the granularity.
		if n >= len(cur) {
			break
		}
		n = min(n*2, len(cur))
	}
	return cur, nil
}

// split divides xs into at most n contiguous chunks.
func split(xs []domain.TestID, n int) [][]domain.TestID {
	if n > len(xs) {
		n = len(xs)
	}
	out := make([][]domain.TestID, 0, n)
	size := (len(xs) + n - 1) / n
	for i := 0; i < len(xs); i += size {
		end := min(i+size, len(xs))
		out = append(out, xs[i:end])
	}
	return out
}

// complement returns every chunk except the i-th, concatenated.
func complement(chunks [][]domain.TestID, i int) []domain.TestID {
	total := 0
	for j, c := range chunks {
		if j != i {
			total += len(c)
		}
	}
	out := make([]domain.TestID, 0, total)
	for j, c := range chunks {
		if j == i {
			continue
		}
		out = append(out, c...)
	}
	return out
}

// VerificationError retains observations without weakening the strict confirmation gate.
type VerificationError struct {
	Observation domain.Observation
	FirstMiss   int
	// Cause is non-nil when verification was interrupted (budget, cancellation,
	// incomplete run) after at least one reproduction was observed.
	Cause error
}

func (e *VerificationError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("verification interrupted after %d/%d reproduced: %v", e.Observation.Failures, e.Observation.Runs, e.Cause)
	}
	return fmt.Sprintf("%s: verification %d/%d failed after shrinking (%d/%d reproduced)", domain.ErrNotReproducible, e.FirstMiss, e.Observation.Runs, e.Observation.Failures, e.Observation.Runs)
}
func (e *VerificationError) Unwrap() error {
	if e.Cause != nil {
		return e.Cause
	}
	return domain.ErrNotReproducible
}
