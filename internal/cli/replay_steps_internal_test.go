package cli

// The required-step contract is tested directly: a terminal event is not
// evidence that the step ran. The E2E tests in internal/cli/replay cover the
// paths through the real runner; this table pins the classification and the
// multi-polluter naming.

import (
	"errors"
	"strings"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/domain"
	"github.com/emrelab/go-flake-hunter/internal/gotest"
)

func TestRequirePollutersRan(t *testing.T) {
	steps := []domain.Step{
		{Label: domain.PolluterLabel("TestFirst")},
		{Label: domain.PolluterLabel("TestSecond")},
		{Label: domain.VictimLabel("TestVictim")},
	}

	for _, tc := range []struct {
		name    string
		status  map[string]domain.Status
		wantErr string
	}{
		{
			name: "both polluters pass",
			status: map[string]domain.Status{
				"TestFirst": domain.StatusPass, "TestSecond": domain.StatusPass,
			},
		},
		{
			name: "a failing polluter still ran",
			status: map[string]domain.Status{
				"TestFirst": domain.StatusFail, "TestSecond": domain.StatusPass,
			},
		},
		{
			name: "one of two polluters skips",
			status: map[string]domain.Status{
				"TestFirst": domain.StatusPass, "TestSecond": domain.StatusSkip,
			},
			wantErr: "polluter TestSecond skipped",
		},
		{
			name: "a polluter has no terminal event",
			status: map[string]domain.Status{
				"TestFirst": domain.StatusPass,
			},
			wantErr: "polluter TestSecond did not run",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := gotest.Result(domain.RunSpec{}, tc.status)
			err := requirePollutersRan(res, "", steps)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, domain.ErrIncomplete) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want ErrIncomplete containing %q", err, tc.wantErr)
			}
		})
	}

	t.Run("generated chain uses subtest names", func(t *testing.T) {
		res := gotest.Result(domain.RunSpec{}, map[string]domain.Status{
			"TestFlakeWitness/polluter/TestFirst":  domain.StatusPass,
			"TestFlakeWitness/polluter/TestSecond": domain.StatusSkip,
		})
		err := requirePollutersRan(res, "TestFlakeWitness", steps)
		if !errors.Is(err, domain.ErrIncomplete) || !strings.Contains(err.Error(), "polluter TestSecond skipped") {
			t.Fatalf("err = %v; the generated chain must be checked by subtest name", err)
		}

		topLevelOnly := gotest.Result(domain.RunSpec{}, map[string]domain.Status{
			"TestFirst": domain.StatusPass, "TestSecond": domain.StatusPass,
		})
		if err := requirePollutersRan(topLevelOnly, "TestFlakeWitness", steps); err == nil {
			t.Fatal("top-level outcomes must not satisfy a generated-chain polluter contract")
		}
	})

	t.Run("no polluter steps", func(t *testing.T) {
		res := gotest.Result(domain.RunSpec{}, map[string]domain.Status{"TestVictim": domain.StatusPass})
		if err := requirePollutersRan(res, "", []domain.Step{{Label: domain.VictimLabel("TestVictim")}}); err != nil {
			t.Fatalf("err = %v, want nil for a victim-only witness", err)
		}
	})
}
