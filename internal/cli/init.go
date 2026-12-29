package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

// workflowPath is where the generated CI job lives.
const workflowPath = ".github/workflows/go-flake-hunter.yml"

// Ordinary hunt jobs can use the published CLI. A replay workflow builds the
// consumer's pinned module instead, so it can use a reviewed local replacement
// before the first release supporting completed rounds.
const huntInstall = `GOBIN="$RUNNER_TEMP/go-flake-hunter-bin" go install github.com/emrelab/go-flake-hunter/cmd/go-flake-hunter@v0.5.2`
const replayInstall = `# Pin the completion-capable CLI in go.mod (a local replace is supported).
          mkdir -p "$RUNNER_TEMP/go-flake-hunter-bin"
          go build -mod=readonly -o "$RUNNER_TEMP/go-flake-hunter-bin/go-flake-hunter" github.com/emrelab/go-flake-hunter/cmd/go-flake-hunter`

// workflowTemplate is the job `init` writes.
//
// Deliberately narrow: it hints (`continue-on-error`) instead of gating, because
// a newly adopted flake hunter that turns CI red on day one gets removed on day
// two. `--fail-on-flake` is one line away in the file for teams that want a gate.
// Both hunt and replay invoke the installed binary directly.
const workflowTemplate = `# go-flake-hunter: flaky test hunting.
#
# Generated: go-flake-hunter init. Edit freely; this file is never
# written again (init does not touch an existing file).
name: go-flake-hunter

on:
  pull_request:
  workflow_dispatch:
  schedule:
    - cron: "0 3 * * 1" # weekly: so new flakes do not pile up silently

permissions:
  contents: read

jobs:
  hunt:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
      - uses: actions/setup-go@v7
        with:
          go-version-file: go.mod
          cache: false

      - name: install go-flake-hunter
        run: |
          ` + huntInstall + `

      # Note: soft mode on first adoption so CI is not broken. For a gate,
      # add --fail-on-flake and delete continue-on-error.
      - name: hunt flakes
        id: hunt
        continue-on-error: true
        run: |
          set -uo pipefail
          pipeline_status=(0 0)
          "$RUNNER_TEMP/go-flake-hunter-bin/go-flake-hunter" hunt ./... \
            --capsule-dir "$RUNNER_TEMP/capsules" --format markdown --budget 1000 --timeout 10m | tee go-flake-hunter-report.md || pipeline_status=("${PIPESTATUS[@]}")
          shopt -s nullglob
          capsules=("$RUNNER_TEMP"/capsules/gfh_*.json)
          if [ "${#capsules[@]}" -gt 0 ]; then echo "capsules=true" >> "$GITHUB_OUTPUT"; fi
          # Tee failure is a separate error condition: the report file is unreadable.
          if [ "${pipeline_status[1]}" -ne 0 ]; then
            echo "could not write the report to go-flake-hunter-report.md" >&2
            exit 10
          fi
          echo "report=true" >> "$GITHUB_OUTPUT"
          exit "${pipeline_status[0]}"

      - name: attach report
        if: always() && steps.hunt.outputs.report == 'true'
        run: cat go-flake-hunter-report.md >> "$GITHUB_STEP_SUMMARY"

      - name: store capsules
        if: always() && steps.hunt.outputs.capsules == 'true'
        uses: actions/upload-artifact@v7
        with:
          name: go-flake-hunter-capsules-${{ strategy.job-index || '0' }}-${{ github.run_attempt }}
          path: ${{ runner.temp }}/capsules/gfh_*.json
          if-no-files-found: error
`

// initCmd writes the CI scaffolding a repository needs.
//
// It refuses to overwrite: a team that edited the workflow (added a matrix,
// changed the gate) must not lose that on a second run. Re-running is therefore
// safe and idempotent.
func initCmd(ctx context.Context, args []string, out IO) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(out.Stderr)
	var replayCapsule string
	fs.StringVar(&replayCapsule, "replay-capsule", "", "add a CI regression gate for a committed capsule JSON (repo-relative path)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if replayCapsule != "" {
		if filepath.IsAbs(replayCapsule) || strings.HasPrefix(filepath.Clean(replayCapsule), "..") || !strings.HasSuffix(replayCapsule, ".json") {
			return domain.Wrap(domain.ErrUsage, "--replay-capsule must be a repo-relative JSON path")
		}
		for _, r := range replayCapsule {
			allowed := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("./_-", r)
			if !allowed {
				return domain.Wrap(domain.ErrUsage, "--replay-capsule path may contain only letters, digits, dot, slash, underscore and hyphen")
			}
		}
	}

	dir := "."
	switch rest := fs.Args(); {
	case len(rest) > 1:
		return domain.Wrap(domain.ErrUsage, "at most one directory")
	case len(rest) == 1:
		dir = rest[0]
	}

	path := filepath.Join(dir, workflowPath)
	if _, err := os.Stat(path); err == nil {
		_, _ = fmt.Fprintf(out.Stdout, "already exists, untouched: %s\n", path)
		return nil
	} else if !errors.Is(err, iofs.ErrNotExist) {
		return domain.Wrap(domain.ErrUsage, "could not read %s: %v", path, err)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return domain.Wrap(domain.ErrInternal, "could not create directory: %v", err)
	}
	workflow := workflowTemplate
	if replayCapsule != "" {
		workflow = strings.Replace(workflow, huntInstall, replayInstall, 1)
		workflow = strings.Replace(workflow, "      - name: attach report", replayGate(replayCapsule)+"      - name: attach report", 1)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, os.ErrExist) {
		_, _ = fmt.Fprintf(out.Stdout, "already exists, untouched: %s\n", path)
		return nil
	}
	if err != nil {
		return domain.Wrap(domain.ErrInternal, "could not write %s: %v", path, err)
	}
	created, statErr := f.Stat()
	_, writeErr := io.WriteString(f, workflow)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		// init never touches an existing file, so a half-written workflow
		// would be permanent: every retry prints "already exists, untouched"
		// and CI keeps parsing a truncated file. Delete what this call
		// created, unless another writer replaced it in the meantime.
		if statErr == nil {
			if cur, lerr := os.Lstat(path); lerr == nil && os.SameFile(created, cur) {
				_ = os.Remove(path)
			}
		}
		return domain.Wrap(domain.ErrInternal, "could not write %s: %v", path, err)
	}

	_, _ = fmt.Fprintf(out.Stdout, "written: %s\n", path)
	_, _ = fmt.Fprintln(out.Stdout, "\nNext step: go-flake-hunter hunt ./... (run it once locally, see the output)")
	return nil
}

// replayGate preserves infrastructure errors while turning a reproduced
// capsule RED and a non-reproducing (fixed) capsule GREEN. Replay reinstalls
// the appropriate witness, including the two-process cross-binary sequence.
func replayGate(path string) string {
	return fmt.Sprintf(`      - name: guard recorded flake
        run: |
          set +e
          report=$("$RUNNER_TEMP/go-flake-hunter-bin/go-flake-hunter" replay %s -n 3)
          status=$?
          printf '%%s\n' "$report"
          if [ "$status" = 0 ] || [ "$status" = 3 ]; then
            observation=$(printf '%%s\n' "$report" | sed -n 's/^run *: \([0-9][0-9]*\/[0-9][0-9]*\) reproduced$/\1/p')
            case "$observation" in
              0/3)
                # Older replay builds can report 0/3 even when the victim skipped.
                if [ "$status" = 3 ] &&
                  printf '%%s\n' "$report" | grep -Eq '^rounds *: 3/3 completed$' &&
                  printf '%%s\n' "$report" | grep -Eq '^result *: (never reproduced — the flake may already be fixed \(stale capsule\)|not reproduced — the pollution may already be fixed|the environment comparison did not change the test outcome)$'; then
                  echo "Recorded flake did not reproduce"
                  exit 0
                fi ;;
              [123]/3) echo "Recorded flake reproduced"; exit 1 ;;
            esac
          fi
          if [ "$status" = 3 ] && ! printf '%%s\n' "$report" | grep -Eq '^rounds *:'; then
            echo "Recorded flake status unknown: replay reported no completed-round count."
            echo "Installed CLI: $("$RUNNER_TEMP/go-flake-hunter-bin/go-flake-hunter" version 2>/dev/null || echo unknown)"
            echo "A zero-reproduction result needs 'rounds : N/N completed'; a CLI that predates"
            echo "the replay completion protocol cannot tell a clean round from a skipped one."
            echo "Pin a release that supports it (the next minor) before trusting this gate."
          fi
          echo "Recorded flake status unknown"
          [ "$status" = 0 ] && status=3
          exit "$status"


`, quoteArg(path))
}
