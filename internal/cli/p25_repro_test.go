package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestP25_GeneratedWorkflowPipelineErrorHandling(t *testing.T) {
	root := t.TempDir()
	var out bytes.Buffer
	if err := initCmd(context.Background(), []string{root}, IO{Stdout: &out, Stderr: &out}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, workflowPath))
	if err != nil {
		t.Fatal(err)
	}
	_, step, ok := strings.Cut(string(data), "      - name: hunt flakes\n")
	if !ok {
		t.Fatal("missing hunt")
	}
	_, body, ok := strings.Cut(step, "        run: |\n")
	if !ok {
		t.Fatal("missing run block")
	}
	body, _, _ = strings.Cut(body, "\n      - name:")
	bin := filepath.Join(root, "go-flake-hunter-bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
echo report
mkdir -p "$RUNNER_TEMP/capsules"
touch "$RUNNER_TEMP/capsules/gfh_test.json"
exit "$CLI_STATUS"
`
	if err := os.WriteFile(filepath.Join(bin, "go-flake-hunter"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, code := range []int{0, 1, 2, 3, 4, 5, 6, 7, 10, 130} {
		for _, teeFails := range []bool{false, true} {
			t.Run(fmt.Sprintf("exit%d_teeFails%t", code, teeFails), func(t *testing.T) {
				dir := t.TempDir()
				output := filepath.Join(dir, "output")
				if teeFails {
					if err := os.Mkdir(filepath.Join(dir, "go-flake-hunter-report.md"), 0700); err != nil {
						t.Fatal(err)
					}
				}
				cmd := exec.Command("bash", "-eu", "-o", "pipefail", "-c", body)
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "RUNNER_TEMP="+root, "GITHUB_OUTPUT="+output, "CLI_STATUS="+strconv.Itoa(code))
				b, err := cmd.CombinedOutput()
				if cmd.ProcessState == nil {
					t.Fatal(err)
				}
				want := code
				if teeFails {
					want = 10
				}
				if got := cmd.ProcessState.ExitCode(); got != want {
					t.Fatalf("exit %d want %d: %s", got, want, b)
				}
				outputs, err := os.ReadFile(output)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(outputs), "capsules=true\n") || strings.Contains(string(outputs), "report=true\n") == teeFails {
					t.Fatalf("wrong step outputs %q", outputs)
				}
			})
		}
	}
}
