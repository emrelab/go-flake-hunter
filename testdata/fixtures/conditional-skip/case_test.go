package conditionalskip

// The skip is a property of the RUN, not of the test: these tests are only
// measurable at -parallel=1, which is what order and env use. The repeat probe
// runs the package at its default parallelism, where both victims skip.
// A registry that generalises that one SKIP to every hypothesis never sees the
// order or env witness that HEAD finds (Codex final audit, P1-1).

import (
	"flag"
	"os"
	"testing"
)

var dirty bool

func parallelWidth() string { return flag.Lookup("test.parallel").Value.String() }

func TestPolluter(t *testing.T) { dirty = true }

func TestVictim(t *testing.T) {
	if parallelWidth() != "1" {
		t.Skip("only measured under -parallel=1")
	}
	if dirty {
		t.Fatal("order dependency")
	}
}

func TestEnv(t *testing.T) {
	if parallelWidth() != "1" {
		t.Skip("only measured under -parallel=1")
	}
	if os.Getenv("GFH_AUDIT_MODE") == "trigger" {
		t.Fatal("env-specific failure")
	}
}
