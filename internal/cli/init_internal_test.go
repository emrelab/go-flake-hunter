package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

func TestInitDoesNotFollowDanglingWorkflowSymlink(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "must-not-create.yml")
	path := filepath.Join(root, workflowPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	var out bytes.Buffer
	_ = initCmd(context.Background(), []string{root}, IO{Stdout: &out, Stderr: &out})
	if _, err := os.Stat(outside); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("init wrote through a dangling workflow symlink")
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("init replaced the existing symlink")
	}
}

func TestAuditC3_ReplayScaffoldGatePreservesExitContract(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "go-flake-hunter-bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	for path, script := range map[string]string{
		filepath.Join(bin, "go-flake-hunter"): `#!/bin/sh
printf 'run    : %s\n' "$REPLAY_OBSERVATION"
if [ -n "$REPLAY_ROUNDS" ]; then printf 'rounds : %s\n' "$REPLAY_ROUNDS"; fi
if [ -n "$REPLAY_RESULT" ]; then printf 'result : %s\n' "$REPLAY_RESULT"; fi
exit "$REPLAY_STATUS"
`,
		filepath.Join(bin, "go"): "#!/bin/sh\nexit 0\n",
	} {
		if err := os.WriteFile(path, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	gate := replayGate(".go-flake-hunter/gfh_123.json")
	_, body, ok := strings.Cut(gate, "        run: |\n")
	if !ok {
		t.Fatal("no run block")
	}
	var lines []string
	for _, line := range strings.Split(body, "\n") {
		lines = append(lines, strings.TrimPrefix(line, "          "))
	}
	script := strings.Join(lines, "\n")
	for _, tc := range []struct {
		name                        string
		input, want                 int
		observation, rounds, result string
	}{
		{"deterministic", 0, 1, "3/3 reproduced", "3/3 completed", "deterministic"},
		{"probabilistic", 3, 1, "2/3 reproduced", "3/3 completed", "flaky (2/3) — probabilistic"},
		{"stale", 3, 0, "0/3 reproduced", "3/3 completed", "never reproduced — the flake may already be fixed (stale capsule)"},
		{"stale cross-binary", 3, 0, "0/3 reproduced", "3/3 completed", "not reproduced — the pollution may already be fixed"},
		{"no environment difference", 3, 0, "0/3 reproduced", "3/3 completed", "the environment comparison did not change the test outcome"},
		{"legacy without completed count", 3, 3, "0/3 reproduced", "", "never reproduced — the flake may already be fixed (stale capsule)"},
		{"short completed count", 3, 3, "0/3 reproduced", "2/3 completed", "never reproduced — the flake may already be fixed (stale capsule)"},
		{"isolation fails", 3, 3, "0/3 reproduced", "", "TestVictim fails in isolation"},
		{"isolation fails with completed count", 3, 3, "0/3 completed (0 reproduced)", "", "TestVictim fails in isolation"},
		{"missing result", 3, 3, "0/3 reproduced", "3/3 completed", ""},
		{"inconsistent success", 0, 3, "0/3 reproduced", "3/3 completed", "never reproduced — the flake may already be fixed (stale capsule)"},
		{"no rounds", 3, 3, "0/0 reproduced", "", ""},
		{"incomplete", 7, 7, "1/3 completed (1 reproduced)", "", ""},
		{"build failed", 6, 6, "0/3 reproduced", "", ""},
		{"interrupted", 130, 130, "0/3 reproduced", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("bash", "-c", script)
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "RUNNER_TEMP="+filepath.ToSlash(dir),
				"REPLAY_STATUS="+strconv.Itoa(tc.input), "REPLAY_OBSERVATION="+tc.observation,
				"REPLAY_ROUNDS="+tc.rounds, "REPLAY_RESULT="+tc.result)
			output, err := cmd.CombinedOutput()
			got := 0
			if err != nil {
				e, ok := err.(*exec.ExitError)
				if !ok {
					t.Fatal(err)
				}
				got = e.ExitCode()
			}
			if got != tc.want {
				t.Fatalf("replay %d -> gate %d, want %d: %s", tc.input, got, tc.want, output)
			}
		})
	}
}

// The hunt step and the replay gate must install the same CLI: the gate reads
// evidence that only the hunt's own version writes (P1-2).
func TestGeneratedWorkflowUsesOneCLIVersion(t *testing.T) {
	dir := t.TempDir()
	if err := initCmd(context.Background(), []string{dir, "--replay-capsule", "gfh_1.json"}, IO{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, workflowPath))
	if err != nil {
		t.Fatal(err)
	}
	w := string(b)
	if strings.Count(w, replayInstall) != 1 || strings.Contains(w, "go install") ||
		!strings.Contains(w, `"$RUNNER_TEMP/go-flake-hunter-bin/go-flake-hunter" hunt`) ||
		!strings.Contains(w, `"$RUNNER_TEMP/go-flake-hunter-bin/go-flake-hunter" replay`) {
		t.Fatal("hunt and replay must share the single build from the pinned module")
	}
}

// An installed CLI that cannot emit completion evidence must fail closed with a
// migration message, not read as a healthy replay or a fixed flake.
func TestGeneratedReplayGateExplainsLegacyCLI(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "go-flake-hunter-bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	binary := `#!/bin/sh
if [ "$1" = version ]; then echo "go-flake-hunter 0.4.0"; exit 0; fi
printf 'run    : 0/3 reproduced\n'
printf 'result : never reproduced — the flake may already be fixed (stale capsule)\n'
exit 3
`
	for path, script := range map[string]string{
		filepath.Join(bin, "go-flake-hunter"): binary,
		filepath.Join(bin, "go"):              "#!/bin/sh\nexit 0\n",
	} {
		if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	gate := replayGate(".go-flake-hunter/gfh_123.json")
	_, body, ok := strings.Cut(gate, "        run: |\n")
	if !ok {
		t.Fatal("no run block")
	}
	var lines []string
	for _, line := range strings.Split(body, "\n") {
		lines = append(lines, strings.TrimPrefix(line, "          "))
	}
	cmd := exec.Command("bash", "-c", strings.Join(lines, "\n"))
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "RUNNER_TEMP="+filepath.ToSlash(dir))
	output, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != domain.ExitNotReproduced {
		t.Fatalf("gate err=%v, want exit %d\n%s", err, domain.ExitNotReproduced, output)
	}
	for _, want := range []string{"no completed-round count", "go-flake-hunter 0.4.0", "replay completion protocol"} {
		if !strings.Contains(string(output), want) {
			t.Errorf("gate output must contain %q:\n%s", want, output)
		}
	}
}
