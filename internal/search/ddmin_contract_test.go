package search_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/domain"
	"github.com/emrelab/go-flake-hunter/internal/search"
)

// These tests pin the contract Minimize is allowed to advertise, because the
// docs used to promise a 1-minimal witness unconditionally.
//
// The audit's counter-example: a subset AB was verified 3/3, and A alone
// reproduced afterwards. A witness that reproduced N times therefore does not
// prove that every smaller subset fails. The predicate below is a scripted
// sequence of answers, not a random one, so the limit is shown deterministically
// instead of by a test that fails occasionally.

func nameSet(subset []domain.TestID) string {
	names := make([]string, 0, len(subset))
	for _, id := range subset {
		names = append(names, id.Name)
	}
	return strings.Join(names, ",")
}

func hasName(subset []domain.TestID, want string) bool {
	for _, id := range subset {
		if id.Name == want {
			return true
		}
	}
	return false
}

func candidates(t *testing.T, names ...string) []domain.TestID {
	t.Helper()
	out := make([]domain.TestID, 0, len(names))
	for _, n := range names {
		out = append(out, domain.TestID{Package: "example.com/p", Name: n})
	}
	return out
}

// TestMinimizeProbabilisticPredicateWithholdsMinimality shows the limit: the
// published set still reproduces, yet a smaller set reproduces too, so calling
// it 1-minimal would be false.
func TestMinimizeProbabilisticPredicateWithholdsMinimality(t *testing.T) {
	ctx := context.Background()
	input := candidates(t, "TestA", "TestB")

	// The search asks two questions for two candidates: {A} and {B} (when
	// len(chunks) == 2 complements are identical and skipped). Answer both "no"
	// — the way a probabilistic predicate misses a small reproduction — and tell
	// the truth from the verification rounds on.
	calls := 0
	pred := func(_ context.Context, subset []domain.TestID) (bool, error) {
		calls++
		if calls <= 2 {
			return false, nil
		}
		return hasName(subset, "TestA"), nil
	}

	got, err := search.Minimize(ctx, input, pred, 3)
	if err != nil {
		t.Fatalf("the witness reproduced in every verification round, so it must be published: %v", err)
	}
	if nameSet(got) != "TestA,TestB" {
		t.Fatalf("witness = %q, want the two-element set the scripted search stops at", nameSet(got))
	}
	if calls != 5 {
		t.Fatalf("predicate calls = %d, want 2 during the search and 3 verifications", calls)
	}

	// The truth the search could not see: A alone reproduces. The published
	// witness is therefore the smallest set THIS search found and verified, not
	// a 1-minimal one — which is what the documentation, the report and the
	// summary must say.
	alone, err := pred(ctx, candidates(t, "TestA"))
	if err != nil || !alone {
		t.Fatalf("the smaller reproduction must be observable for this test to mean anything: %v %v", alone, err)
	}
}

// The contrast: with a deterministic predicate the same candidates shrink to the
// single necessary member, so the 1-minimal claim is honest there.
func TestMinimizeDeterministicPredicateIsOneWiseMinimal(t *testing.T) {
	ctx := context.Background()
	input := candidates(t, "TestA", "TestB")
	pred := func(_ context.Context, subset []domain.TestID) (bool, error) {
		return hasName(subset, "TestA"), nil
	}
	got, err := search.Minimize(ctx, input, pred, 3)
	if err != nil {
		t.Fatal(err)
	}
	if nameSet(got) != "TestA" {
		t.Fatalf("witness = %q, want TestA", nameSet(got))
	}
	for i := range got {
		trimmed := append(append([]domain.TestID(nil), got[:i]...), got[i+1:]...)
		ok, err := pred(ctx, trimmed)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			t.Fatalf("dropping %s still reproduces: a deterministic witness must be 1-minimal", got[i].Name)
		}
	}
}

// Re-verification bounds the published claim; it does not repair minimality. A
// set that only reproduces sometimes is refused, even though it was the smallest
// one the search reached.
func TestMinimizeRefusesAWitnessItCannotReproduce(t *testing.T) {
	ctx := context.Background()
	input := candidates(t, "TestA", "TestB")
	verifications := 0
	pred := func(_ context.Context, subset []domain.TestID) (bool, error) {
		if len(subset) >= 2 {
			// The two-element set reproduces once and then stops reproducing:
			// the shrink result is not a witness, however small it is.
			verifications++
			return verifications == 1, nil
		}
		return false, nil
	}
	got, err := search.Minimize(ctx, input, pred, 3)
	if err == nil {
		t.Fatalf("an unreproducible set must not be published (got %q)", nameSet(got))
	}
	if !strings.Contains(err.Error(), "verification") {
		t.Fatalf("the error must say the verification failed, not that nothing was found: %v", err)
	}
	if len(got) == 0 {
		t.Fatalf("the observed set must travel with the error so the report can quote it")
	}
}

// A cancelled context stops the search instead of returning a half-shrunk set as
// a witness.
func TestMinimizeCancellationDoesNotPublish(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	input := candidates(t, "TestA", "TestB", "TestC", "TestD")
	pred := func(_ context.Context, subset []domain.TestID) (bool, error) {
		cancel()
		return false, nil
	}
	got, err := search.Minimize(ctx, input, pred, 3)
	if err == nil {
		t.Fatalf("a cancelled search must not return a witness (got %q)", nameSet(got))
	}
}

// A predicate error (budget, cancellation, a build failure) propagates: the
// caller decides what to do with the observation, Minimize does not invent one.
func TestMinimizePropagatesPredicateErrors(t *testing.T) {
	ctx := context.Background()
	input := candidates(t, "TestA", "TestB", "TestC")
	sentinel := context.DeadlineExceeded
	pred := func(_ context.Context, _ []domain.TestID) (bool, error) {
		return false, sentinel
	}
	if _, err := search.Minimize(ctx, input, pred, 1); err == nil {
		t.Fatal("a predicate error must not be swallowed")
	}
}

func TestMinimizePreservesEvidenceWhenVerificationInterrupted(t *testing.T) {
	causes := []struct {
		name  string
		cause error
	}{
		{"budget", domain.ErrBudgetExceeded},
		{"canceled", context.Canceled},
		{"incomplete", domain.ErrIncomplete},
	}
	for _, tc := range causes {
		t.Run(tc.name, func(t *testing.T) {
			input := candidates(t, "TestA")
			verifyCalls := 0
			pred := func(_ context.Context, _ []domain.TestID) (bool, error) {
				verifyCalls++
				if verifyCalls <= 2 {
					return true, nil
				}
				return false, tc.cause
			}
			got, err := search.Minimize(context.Background(), input, pred, 3)
			if !errors.Is(err, tc.cause) {
				t.Fatalf("err = %v, want %v", err, tc.cause)
			}
			var ve *search.VerificationError
			if !errors.As(err, &ve) {
				t.Fatalf("expected *VerificationError, got %T (%v)", err, err)
			}
			if ve.Observation.Runs != 2 || ve.Observation.Failures != 2 {
				t.Fatalf("Observation = %+v, want 2/2", ve.Observation)
			}
			if len(got) != 1 || got[0].Name != "TestA" {
				t.Fatalf("returned subset = %v, want [TestA]", got)
			}
		})
	}
}

func TestMinimizeDoesNotWrapBuildOrInternalErrorAsVerificationError(t *testing.T) {
	for _, cause := range []error{domain.ErrBuildFailed, domain.ErrInternal} {
		input := candidates(t, "TestA")
		calls := 0
		pred := func(_ context.Context, _ []domain.TestID) (bool, error) {
			calls++
			if calls == 1 {
				return true, nil
			}
			return false, cause
		}
		got, err := search.Minimize(context.Background(), input, pred, 3)
		if !errors.Is(err, cause) {
			t.Fatalf("err = %v, want %v", err, cause)
		}
		var ve *search.VerificationError
		if errors.As(err, &ve) {
			t.Fatalf("cause %v must not be wrapped as VerificationError: %v", cause, err)
		}
		if got != nil {
			t.Fatalf("subset = %v, want nil on non-interruption error", got)
		}
	}
}
