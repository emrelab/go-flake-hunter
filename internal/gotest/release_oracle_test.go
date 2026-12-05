package gotest

// This test-only oracle preserves the v0.5.1 parser and normalizer from
// 31eb9474d0624369d394a0f625550e187f4dad71. Only names were isolated.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

type releaseEvent struct {
	Action  string  `json:"Action"`
	Package string  `json:"Package"`
	Test    string  `json:"Test"`
	Elapsed float64 `json:"Elapsed"`
	Output  string  `json:"Output"`
}

// releaseParseEvents folds the JSON stream into a RunResult.
//
// Two details that matter:
//   - with -count=N a test emits run/pass|fail N times; the WORST status wins so
//     a test that passes then fails is reported as failed (repeat probe depends
//     on this).
//   - Order keeps only top-level tests in "run" releaseEvent order, because subtests
//     interleave and would corrupt the sequence.
func releaseParseEvents(data []byte, spec domain.RunSpec, exitCode int, elapsed time.Duration, timedOut bool) (*domain.RunResult, error) {
	res := &domain.RunResult{
		Spec:     spec,
		Outcomes: make(map[string]domain.Outcome),
		Terminal: make(map[string]int),
		ExitCode: exitCode,
		Duration: elapsed,
		TimedOut: timedOut,
	}
	outputs := make(map[string]*strings.Builder)
	pkgOutput := make(map[string]*strings.Builder)

	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024) // test output lines can be long

	seen := make(map[string]bool)
	started := make(map[string]int)
	var packageAction string
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue // `go test` may print non-JSON noise before the stream
		}
		var ev releaseEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			continue // a single corrupt record must not sink the whole run
		}
		if ev.Test == "" {
			switch ev.Action {
			case "pass", "fail", "skip":
				packageAction = ev.Action
			case "build-fail":
				res.BuildFailed = true
			}
			// Package-level events. Build errors arrive here
			// (Action:"output", Test:"") and are kept for BuildOutput.
			if ev.Action == "output" && ev.Output != "" {
				b := pkgOutput[ev.Package]
				if b == nil {
					b = &strings.Builder{}
					pkgOutput[ev.Package] = b
				}
				b.WriteString(ev.Output)
			}
			continue
		}

		switch ev.Action {
		case "run":
			started[ev.Test]++
			if !strings.Contains(ev.Test, "/") && !seen[ev.Test] {
				seen[ev.Test] = true
				res.Order = append(res.Order, ev.Test)
			}
		case "output":
			if outputs[ev.Test] == nil {
				outputs[ev.Test] = &strings.Builder{}
			}
			outputs[ev.Test].WriteString(ev.Output)
		case "pass", "fail", "skip":
			res.Terminal[ev.Test]++
			st := releaseStatusOf(ev.Action)
			prev, ok := res.Outcomes[ev.Test]
			o := domain.Outcome{
				Status:  releaseWorst(prev.Status, st, ok),
				Elapsed: time.Duration(ev.Elapsed * float64(time.Second)),
			}
			res.Outcomes[ev.Test] = o
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("json stream: %w", err)
	}
	// releaseNormalize once, after the stream: doing it per terminal releaseEvent re-scanned
	// the whole accumulated output each round (quadratic on -count=N).
	for name, o := range res.Outcomes {
		if b := outputs[name]; b != nil {
			o.Output = releaseNormalize(b.String())
			res.Outcomes[name] = o
		}
	}

	// Build/setup output: merge into the BuildOutput field.
	for _, b := range pkgOutput {
		res.BuildOutput += b.String()
	}
	res.BuildOutput = releaseNormalize(res.BuildOutput)

	switch {
	case timedOut || packageAction == "" || exitCode < 0:
		res.State = domain.RunIncomplete
	case packageAction == "fail" && exitCode != 0:
		res.State = domain.RunPackageFailed
		for _, outcome := range res.Outcomes {
			if outcome.Status == domain.StatusFail {
				res.State = domain.RunTestFailed
				break
			}
		}
	case (packageAction == "pass" || packageAction == "skip") && exitCode == 0:
		res.State = domain.RunPassed
	default:
		res.State = domain.RunIncomplete
	}
	for name, runs := range started {
		if res.Terminal[name] < runs {
			res.State = domain.RunIncomplete
			break
		}
	}

	// Attach output to outcomes that never got a terminal releaseEvent (timeout case).
	for name, b := range outputs {
		if _, ok := res.Outcomes[name]; ok {
			continue
		}
		res.Outcomes[name] = domain.Outcome{Status: domain.StatusSkip, Output: releaseNormalize(b.String())}
	}
	return res, nil
}

func releaseStatusOf(action string) domain.Status {
	switch action {
	case "pass":
		return domain.StatusPass
	case "fail":
		return domain.StatusFail
	default:
		return domain.StatusSkip
	}
}

// releaseWorst returns the more severe status. fail > pass > skip.
// Callers pass prev zero-value with ok=false for the first releaseEvent.
func releaseWorst(prev, next domain.Status, havePrev bool) domain.Status {
	if !havePrev {
		return next
	}
	if prev == domain.StatusFail || next == domain.StatusFail {
		return domain.StatusFail
	}
	if prev == domain.StatusPass || next == domain.StatusPass {
		return domain.StatusPass
	}
	return domain.StatusSkip
}

// Patterns that differ between two runs of the same failing test. Left in place
// they make every failure look unique and break "same defect" grouping.
var releaseNormalizers = []*regexp.Regexp{
	regexp.MustCompile(`\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}(\.\d+)?`),   // 2026/11/02 01:04:33
	regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?Z?`), // RFC3339
	regexp.MustCompile(`/var/folders/[^\s:]+`),                          // macOS tmp
	regexp.MustCompile(`/tmp/[^\s:]+`),                                  // linux tmp
	regexp.MustCompile(`/private/var/folders/[^\s:]+`),
	regexp.MustCompile(`0x[0-9a-fA-F]{6,}`),           // pointers
	regexp.MustCompile(`\b\d+(\.\d+)?(ns|µs|ms|s)\b`), // durations
	regexp.MustCompile(`127\.0\.0\.1:\d+`),            // ephemeral ports
	regexp.MustCompile(`\[::1\]:\d+`),
}

// Replacements keep the text readable while collapsing the varying part.
var releaseReplacements = []string{
	"<ts>", "<ts>", "<tmp>", "<tmp>", "<tmp>", "<ptr>", "<dur>", "<addr>", "<addr>",
}

// releaseNormalize collapses run-to-run noise so two failures of the same defect have
// the same normalized text.
func releaseNormalize(s string) string {
	if s == "" {
		return ""
	}
	out := s
	for i, re := range releaseNormalizers {
		// ReplaceAllString copies the input even when nothing matches.
		matches := re.FindAllStringIndex(out, -1)
		if len(matches) == 0 {
			continue
		}
		var b strings.Builder
		b.Grow(len(out))
		last := 0
		for _, match := range matches {
			b.WriteString(out[last:match[0]])
			b.WriteString(releaseReplacements[i])
			last = match[1]
		}
		b.WriteString(out[last:])
		out = b.String()
	}
	return out
}
