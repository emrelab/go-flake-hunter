package probe

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/emrelab/go-flake-hunter/internal/domain"
	"github.com/emrelab/go-flake-hunter/internal/facts"
	"github.com/emrelab/go-flake-hunter/internal/gotest"
)

// Target is what a probe investigates.
type Target struct {
	Test  domain.TestID
	Dir   string // package directory (the probe's cwd for go test)
	Facts facts.PkgFacts
	// Progress observes the active hypothesis; it never changes the verdict.
	Progress func(string)
}

// Probe is one hypothesis. Implementations must be safe to call with a target
// they cannot explain: returning ErrNotReproduced is a normal answer, not a
// failure.
type Probe interface {
	// Name is stable; it appears in reports and in the registry order.
	Name() string
	// Kind is the classification this probe is looking for.
	Kind() domain.Kind
	Probe(ctx context.Context, tgt Target, r gotest.Runner) (*domain.Witness, error)
}

// Gate is an optional interface: a probe that can rule itself out from the
// static facts alone, without spending a single build.
//
// The distinction matters to the user. "No t.Parallel() in this package" is a
// fact about their code; "tried it, does not explain" is a fact about our search. Merging
// them into one "not this class" line hides which of the two happened, and that
// is exactly the confusion this tool exists to remove.
type Gate interface {
	Applicable(tgt Target) bool
}

// GateReason is an optional companion to Gate: the one sentence explaining why
// the probe cannot apply, shown in the "tried" list.
type GateReason interface {
	InapplicableReason(tgt Target) string
}

// ErrNotReproduced means "this hypothesis does not explain the flake".
// It is deliberately distinct from a real error so the registry can continue.
var ErrNotReproduced = domain.ErrNotReproduced

// Registry holds probes in cost order.
type Registry struct{ probes []Probe }

// NewRegistry returns the default probe order.
func NewRegistry(ps ...Probe) *Registry { return &Registry{probes: ps} }

// Probes returns the registered probes in order.
func (r *Registry) Probes() []Probe {
	out := make([]Probe, len(r.probes))
	copy(out, r.probes)
	return out
}

// Result is what a full hunt produced.
type Result struct {
	Witness   *domain.Witness
	Suspected *domain.Witness
	// Tried lists every probe name that ran, in order, with its outcome.
	Tried []Attempt
}

// Attempt records one probe's verdict, so a "not found" report can be honest
// about what was actually tried instead of a bare empty answer.
type Attempt struct {
	Probe string
	Kind  domain.Kind
	Err   error
	// Skipped is set when the probe ruled itself out statically (Gate): no
	// build was spent, and Reason says why.
	Skipped bool
	Reason  string
}

// Run applies probes in order and returns the first verified witness.
func (r *Registry) Run(ctx context.Context, tgt Target, runner gotest.Runner) (*Result, error) {
	res := &Result{}
	var refusal error   // a probe that found the shape but cannot express it (#6)
	var broken error    // a probe observed the victim failing alone
	var undecided error // a probe's own run did not finish; not proof of a clean package
	var skipped bool    // a probe measured a SKIP under its own run conditions
	var measured bool   // a probe ran the test and ruled its class out
	for _, p := range r.probes {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if g, ok := p.(Gate); ok && !g.Applicable(tgt) {
			reason := "statically impossible"
			if gr, ok := p.(GateReason); ok {
				reason = gr.InapplicableReason(tgt)
			}
			res.Tried = append(res.Tried, Attempt{
				Probe: p.Name(), Kind: p.Kind(), Skipped: true, Reason: reason,
			})
			continue
		}

		if tgt.Progress != nil {
			tgt.Progress(p.Name())
		}
		w, err := p.Probe(ctx, tgt, runner)
		res.Tried = append(res.Tried, Attempt{Probe: p.Name(), Kind: p.Kind(), Err: err})
		if err != nil {
			// A witness returned alongside an error is measured evidence: the
			// probe ran out of budget/cancel/time after observing k/n rounds.
			// Keep the strongest one so the scanner can write it as suspected;
			// the error still decides the exit code.
			if w != nil && w.Verification != nil {
				if res.Suspected == nil || w.Verification.Failures > res.Suspected.Verification.Failures {
					res.Suspected = w
				}
			}
			// A SKIP is a fact about the RunSpec this probe observed, not about
			// the test under every condition: order and env run at -parallel=1,
			// parallel uses its own width, and repeat uses the default. A test
			// that skips at the default width can still fail at -parallel=1
			// (measured). Record the skip and let the other conditions speak.
			if errors.Is(err, domain.ErrTestSkipped) {
				skipped = true
				continue
			}
			if errors.Is(err, domain.ErrNotReproducible) {
				measured = true
				continue
			}
			if errors.Is(err, domain.ErrBrokenTest) {
				// "Fails in isolation" is not proof that no other class
				// explains it: a test that needs an environment value fails
				// alone unless that value is set (measured: an env flake read
				// as broken, and the env probe never ran). Keep the verdict
				// and let the remaining hypotheses speak first.
				broken = err
				continue
			}
			if isNotReproduced(err) {
				// The probe observed a real run outcome (PASS/FAIL) and its
				// class does not explain the flake.
				measured = true
				continue
			}
			// Preserve an unsupported shape while trying later hypotheses.
			if errors.Is(err, domain.ErrUnsupportedTest) {
				refusal = err
				continue
			}
			// A probe-local run that timed out or lost its result is not a
			// verdict about the test, and it must not kill the scan: let the
			// remaining hypotheses speak. If none confirms a witness, the scan
			// still ends incomplete (exit 7), preserving any suspected evidence.
			if errors.Is(err, domain.ErrIncomplete) {
				if cerr := ctx.Err(); cerr != nil {
					return res, cerr
				}
				if undecided == nil {
					undecided = domain.Wrap(err, "%s probe could not finish", p.Name())
				}
				continue
			}
			return res, err // real failure (build error, budget, ctx) stops the hunt
		}
		if w == nil {
			continue
		}
		res.Witness = w
		return res, nil
	}
	if undecided != nil {
		// No hypothesis confirmed the test, and at least one could not finish.
		// Never hide an incomplete scan behind exit 0; any suspected witness
		// stays attached to res so the caller can preserve it.
		return res, undecided
	}
	if res.Suspected != nil {
		return res, domain.ErrNotReproducible
	}
	if broken != nil {
		// Nothing explained it, and the victim does fail on its own: report
		// the broken verdict instead of a generic "not reproduced".
		return res, broken
	}
	if refusal != nil {
		return res, refusal
	}
	if skipped && !measured {
		// Every applicable hypothesis saw a SKIP and none measured a PASS or
		// FAIL: the test did not run under any condition this scan tested.
		// This is the old "skipped" verdict, now earned instead of inferred
		// from one probe's conditions.
		return res, domain.Wrap(domain.ErrTestSkipped, "no hypothesis could observe the test")
	}
	return res, ErrNotReproduced
}

func isNotReproduced(err error) bool {
	return err != nil && errors.Is(err, domain.ErrNotReproduced)
}

// measuredStatus returns the outcome only when it was actually observed as
// PASS or FAIL. SKIP and a missing outcome are NOT evidence.
func measuredStatus(res *domain.RunResult, name string) (domain.Status, bool) {
	if res == nil {
		return domain.StatusSkip, false
	}
	switch st := res.Status(name); st {
	case domain.StatusPass, domain.StatusFail:
		return st, true
	default:
		return domain.StatusSkip, false
	}
}

// skippedResult reports a measured SKIP: the run produced the test's terminal
// event, but the test only called t.Skip. A missing terminal is NOT a skip —
// a truncated stream must stay "incomplete", never "this test never runs".
func skippedResult(res *domain.RunResult, name string, count int) bool {
	return res != nil && res.Completed(name, count) && res.Status(name) == domain.StatusSkip
}

// runFor rejects a real run that lacks a terminal result for the probe's victim.
func runFor(ctx context.Context, r gotest.Runner, name string, spec domain.RunSpec) (*domain.RunResult, error) {
	res, err := r.Run(ctx, spec)
	if err == nil && !res.BuildFailed && res.Terminal != nil && !res.Completed(name, spec.WithDefaults().Count) {
		err = domain.Wrap(domain.ErrIncomplete, "missing results for %s", name)
	}
	if err != nil && errors.Is(err, domain.ErrIncomplete) {
		observed := spec
		if res != nil && res.Spec.Timeout > 0 {
			observed = res.Spec
		}
		err = domain.Wrap(err, "%s", describeRun(observed))
	}
	return res, err
}

func describeRun(spec domain.RunSpec) string {
	spec = spec.WithDefaults()
	var b strings.Builder
	if spec.RunRegex == "" {
		b.WriteString("whole package")
	} else {
		b.WriteString("test selection " + spec.RunRegex)
	}
	if spec.Parallel > 0 {
		fmt.Fprintf(&b, " at parallel %d", spec.Parallel)
	}
	if spec.ShuffleSeed != 0 {
		fmt.Fprintf(&b, ", shuffle seed %d", spec.ShuffleSeed)
	}
	if spec.Count > 1 {
		fmt.Fprintf(&b, ", count %d", spec.Count)
	}
	fmt.Fprintf(&b, ", timeout %s", spec.Timeout)
	return b.String()
}
