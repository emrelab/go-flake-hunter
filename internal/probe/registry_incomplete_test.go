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

type stubProbe struct {
	name  string
	kind  domain.Kind
	w     *domain.Witness
	err   error
	calls int
}

func (p *stubProbe) Name() string      { return p.name }
func (p *stubProbe) Kind() domain.Kind { return p.kind }
func (p *stubProbe) Probe(context.Context, probe.Target, gotest.Runner) (*domain.Witness, error) {
	p.calls++
	return p.w, p.err
}

func suspectedWitness() *domain.Witness {
	obs := domain.Observe(3, 2)
	return &domain.Witness{
		Kind:         domain.KindOrder,
		Victim:       victim(),
		Runs:         3,
		Verification: &obs,
	}
}

func TestRegistryIncompleteAndUnreproducibleTransitions(t *testing.T) {
	tgt := probe.Target{Test: victim(), Dir: "dir"}

	t.Run("suspected + incomplete preserves witness and returns incomplete", func(t *testing.T) {
		p1 := &stubProbe{name: "order", kind: domain.KindOrder, w: suspectedWitness(), err: domain.ErrNotReproducible}
		p2 := &stubProbe{name: "parallel", kind: domain.KindParallel, err: domain.ErrIncomplete}
		res, err := probe.NewRegistry(p1, p2).Run(context.Background(), tgt, &gotest.Fake{})
		if !errors.Is(err, domain.ErrIncomplete) {
			t.Fatalf("err = %v, want ErrIncomplete", err)
		}
		if res == nil || res.Suspected == nil || res.Suspected.Verification == nil || res.Suspected.Verification.Failures != 2 {
			t.Fatalf("suspected witness lost: %+v", res)
		}
	})

	t.Run("broken + incomplete returns incomplete", func(t *testing.T) {
		p1 := &stubProbe{name: "repeat", kind: domain.KindRepeat, err: domain.ErrBrokenTest}
		p2 := &stubProbe{name: "env", kind: domain.KindEnv, err: domain.ErrIncomplete}
		_, err := probe.NewRegistry(p1, p2).Run(context.Background(), tgt, &gotest.Fake{})
		if !errors.Is(err, domain.ErrIncomplete) {
			t.Fatalf("err = %v, want ErrIncomplete", err)
		}
	})

	t.Run("skip + incomplete returns incomplete", func(t *testing.T) {
		p1 := &skipProbe{}
		p2 := &stubProbe{name: "order", kind: domain.KindOrder, err: domain.ErrIncomplete}
		_, err := probe.NewRegistry(p1, p2).Run(context.Background(), tgt, &gotest.Fake{})
		if !errors.Is(err, domain.ErrIncomplete) {
			t.Fatalf("err = %v, want ErrIncomplete", err)
		}
	})

	t.Run("confirmed + incomplete returns confirmed witness", func(t *testing.T) {
		p1 := &stubProbe{name: "order", kind: domain.KindOrder, err: domain.ErrIncomplete}
		p2 := &witnessProbe{}
		res, err := probe.NewRegistry(p1, p2).Run(context.Background(), tgt, &gotest.Fake{})
		if err != nil || res == nil || res.Witness == nil {
			t.Fatalf("res=%+v err=%v, want confirmed witness", res, err)
		}
	})

	t.Run("ErrNotReproducible with nil witness continues to later probe", func(t *testing.T) {
		p1 := &stubProbe{name: "repeat", kind: domain.KindRepeat, err: domain.ErrNotReproducible}
		p2 := &witnessProbe{}
		res, err := probe.NewRegistry(p1, p2).Run(context.Background(), tgt, &gotest.Fake{})
		if err != nil || res == nil || res.Witness == nil {
			t.Fatalf("res=%+v err=%v, want later witness", res, err)
		}
		if p2.calls != 1 {
			t.Errorf("later probe calls = %d, want 1", p2.calls)
		}
	})

	t.Run("ErrNotReproducible with nil witness alone ends NotReproduced", func(t *testing.T) {
		p1 := &stubProbe{name: "repeat", kind: domain.KindRepeat, err: domain.ErrNotReproducible}
		p2 := &countingProbe{}
		_, err := probe.NewRegistry(p1, p2).Run(context.Background(), tgt, &gotest.Fake{})
		if !errors.Is(err, domain.ErrNotReproduced) {
			t.Fatalf("err = %v, want ErrNotReproduced", err)
		}
		if p2.calls != 1 {
			t.Errorf("later probe calls = %d, want 1", p2.calls)
		}
	})
}

func TestRunIncompleteMessageDescribesRun(t *testing.T) {
	tgt := probe.Target{Test: victim(), Dir: "dir"}
	fake := &gotest.Fake{RunFn: func(s domain.RunSpec) (*domain.RunResult, error) {
		s.Timeout = 45 * time.Second
		return &domain.RunResult{Spec: s, State: domain.RunIncomplete}, domain.Wrap(domain.ErrIncomplete, "dir")
	}}
	_, err := probe.NewRegistry(probe.Repeat{Count: 5}).Run(context.Background(), tgt, fake)
	if !errors.Is(err, domain.ErrIncomplete) {
		t.Fatalf("err = %v, want ErrIncomplete", err)
	}
	msg := err.Error()
	for _, want := range []string{"repeat probe could not finish", "count 5", "timeout 45s"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q missing %q", msg, want)
		}
	}
}
