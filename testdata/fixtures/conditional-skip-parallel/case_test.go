package conditionalskipparallel

// The repeat probe runs at the default parallelism and sees a SKIP; the
// parallel probe's control runs use -parallel=1 and its search uses one slot
// per subtest (3). Only that last condition exposes the barrier failure.
// Fork of the audit's skippedparallel fixture; the skip condition covers every
// width that is neither control nor search, so the fixture does not depend on
// the machine's GOMAXPROCS except for the repeat observation itself.

import (
	"flag"
	"testing"
)

var (
	started  = make(chan struct{})
	finished = make(chan struct{})
)

func width() string { return flag.Lookup("test.parallel").Value.String() }

func TestPolluter(t *testing.T) {
	if width() != "3" {
		return
	}
	t.Parallel()
	<-started
	close(finished)
}

func TestVictim(t *testing.T) {
	switch width() {
	case "1":
		return
	case "3":
		t.Parallel()
		close(started)
		<-finished
		t.Fatal("parallel-only failure")
	default:
		t.Skip("only measured at -parallel=1 or 3")
	}
}

func TestThird(t *testing.T) {}
