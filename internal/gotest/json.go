package gotest

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

// event is one test2json record (`go test -json`).
type event struct {
	Action  string  `json:"Action"`
	Package string  `json:"Package"`
	Test    string  `json:"Test"`
	Elapsed float64 `json:"Elapsed"`
	Output  string  `json:"Output"`
}

const maxEventLine = 8 * 1024 * 1024

// eventStream folds stdout as os/exec drains it. Only the line split across
// writes needs buffering. finish runs after the command's output copy ends.
// Repeat runs keep the worst status. Order contains only the first run of each
// top-level test, since repeated runs and interleaved subtests do not define it.
type eventStream struct {
	line          []byte
	lineTooLong   bool
	event         event
	result        *domain.RunResult
	outputs       map[string]*strings.Builder
	pkgOutput     map[string]*strings.Builder
	started       map[string]int
	packageAction string
}

func newEventStream() *eventStream {
	return &eventStream{
		result: &domain.RunResult{
			Outcomes: make(map[string]domain.Outcome),
			Terminal: make(map[string]int),
		},
		outputs:   make(map[string]*strings.Builder),
		pkgOutput: make(map[string]*strings.Builder),
		started:   make(map[string]int),
	}
}

func (s *eventStream) Write(data []byte) (int, error) {
	size := len(data)
	for len(data) > 0 && !s.lineTooLong {
		end := bytes.IndexByte(data, '\n')
		if end < 0 {
			end = len(data)
		}
		// Match Scanner's former ceiling, which includes the line delimiter.
		if end >= maxEventLine-len(s.line) {
			s.lineTooLong = true
			s.line = nil
			break
		}
		if end == len(data) {
			s.line = append(s.line, data...)
			break
		}
		if len(s.line) != 0 {
			s.line = append(s.line, data[:end]...)
			s.foldLine(s.line)
			s.line = s.line[:0]
		} else {
			s.foldLine(data[:end])
		}
		data = data[end+1:]
	}
	// Drain stdout after a malformed long line so the child still runs to
	// completion and its process status takes precedence over parser errors.
	return size, nil
}

func (s *eventStream) foldLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return // `go test` may print non-JSON noise before the stream
	}
	ev := &s.event
	*ev = event{}
	if err := json.Unmarshal(line, ev); err != nil {
		return // a single corrupt record must not sink the whole run
	}
	if ev.Test == "" {
		switch ev.Action {
		case "pass", "fail", "skip":
			s.packageAction = ev.Action
		case "build-fail":
			s.result.BuildFailed = true
		}
		// Package-level events. Build errors arrive here
		// (Action:"output", Test:"") and are kept for BuildOutput.
		if ev.Action == "output" && ev.Output != "" {
			b := s.pkgOutput[ev.Package]
			if b == nil {
				b = &strings.Builder{}
				s.pkgOutput[ev.Package] = b
			}
			b.WriteString(ev.Output)
		}
		return
	}

	switch ev.Action {
	case "run":
		s.started[ev.Test]++
		if s.started[ev.Test] == 1 && !strings.Contains(ev.Test, "/") {
			s.result.Order = append(s.result.Order, ev.Test)
		}
	case "output":
		b := s.outputs[ev.Test]
		if b == nil {
			b = &strings.Builder{}
			s.outputs[ev.Test] = b
		}
		b.WriteString(ev.Output)
	case "pass", "fail", "skip":
		s.result.Terminal[ev.Test]++
		st := statusOf(ev.Action)
		prev, ok := s.result.Outcomes[ev.Test]
		o := domain.Outcome{
			Status:  worst(prev.Status, st, ok),
			Elapsed: time.Duration(ev.Elapsed * float64(time.Second)),
		}
		s.result.Outcomes[ev.Test] = o
	}
}

func (s *eventStream) finish(spec domain.RunSpec, exitCode int, elapsed time.Duration, timedOut bool) (*domain.RunResult, error) {
	if s.lineTooLong {
		return nil, fmt.Errorf("json stream: %w", bufio.ErrTooLong)
	}
	if len(s.line) != 0 {
		s.foldLine(s.line)
	}
	res := s.result
	res.Spec = spec
	res.ExitCode = exitCode
	res.Duration = elapsed
	res.TimedOut = timedOut
	// Normalize once, after the stream: doing it per terminal event re-scanned
	// the whole accumulated output each round (quadratic on -count=N).
	for name, o := range res.Outcomes {
		if b := s.outputs[name]; b != nil {
			o.Output = Normalize(b.String())
			res.Outcomes[name] = o
		}
	}

	// Build/setup output: merge into the BuildOutput field.
	for _, b := range s.pkgOutput {
		res.BuildOutput += b.String()
	}
	res.BuildOutput = Normalize(res.BuildOutput)

	switch {
	case timedOut || s.packageAction == "" || exitCode < 0:
		res.State = domain.RunIncomplete
	case s.packageAction == "fail" && exitCode != 0:
		res.State = domain.RunPackageFailed
		for _, outcome := range res.Outcomes {
			if outcome.Status == domain.StatusFail {
				res.State = domain.RunTestFailed
				break
			}
		}
	case (s.packageAction == "pass" || s.packageAction == "skip") && exitCode == 0:
		res.State = domain.RunPassed
	default:
		res.State = domain.RunIncomplete
	}
	for name, runs := range s.started {
		if res.Terminal[name] < runs {
			res.State = domain.RunIncomplete
			break
		}
	}

	// Attach output to outcomes that never got a terminal event (timeout case).
	for name, b := range s.outputs {
		if _, ok := res.Outcomes[name]; ok {
			continue
		}
		res.Outcomes[name] = domain.Outcome{Status: domain.StatusSkip, Output: Normalize(b.String())}
	}
	return res, nil
}

// Failures extracts the failing tests from a complete `go test -json` log.
//
// This is the suspect list `repro --from-json` shrinks one by one: CI already
// paid for the discovery, and re-running a full hunt to rediscover what the
// log says is waste. Subtest failures ("TestX/sub") become the parent test —
// repro reproduces whole test functions, and a subtest cannot be named by
// -run without running its parent anyway.
//
// A line that is not JSON is skipped (build noise around the stream); an input
// with NO JSON records at all is an error, because "the file is not a test2json
// log" must never read as "the log had no failures".
// A complete log with a build failure can still supply suspects from other packages.
func Failures(data []byte) ([]domain.TestID, error) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)

	seen := map[domain.TestID]bool{}
	pending := map[string]map[string]int{}
	legacyBuildFailure := map[string]bool{}
	testsObserved := map[string]bool{}
	// A package-level fail (TestMain exiting non-zero, a panic in the suite
	// harness) is a verdict of its own. It is NOT a build failure, and when no
	// named test failed it is not "nothing to reproduce" either (measured: a
	// TestMain exit made `repro --from-json` report exit 3 about a log that
	// records a failure).
	packageFailed := map[string]bool{}
	namedFailed := map[string]bool{}
	tail := bytes.TrimSpace(data[bytes.LastIndexByte(data, '\n')+1:])
	anyRecord := false
	var failedBuild string
	var out []domain.TestID
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev struct {
			event
			ImportPath  string `json:"ImportPath"`
			FailedBuild string `json:"FailedBuild"`
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			if bytes.Equal(line, tail) && err.Error() == "unexpected end of JSON input" {
				return nil, domain.Wrap(domain.ErrUsage, "the test log is truncated: partial JSON record")
			}
			continue
		}
		open := pending[ev.Package]
		if ev.Test != "" {
			testsObserved[ev.Package] = true
		}
		switch ev.Action {
		case "start", "run":
			anyRecord = true
			if open == nil {
				open = make(map[string]int)
				pending[ev.Package] = open
			}
			open[ev.Test]++
			continue
		case "build-fail":
			anyRecord = true
			failedBuild = cmp.Or(failedBuild, ev.ImportPath, ev.Package, "unknown package")
			continue
		case "output":
			if ev.Test == "" && ev.Package != "" {
				if line := strings.TrimSpace(ev.Output); line == "FAIL\t"+ev.Package+" [build failed]" ||
					line == "FAIL\t"+ev.Package+" [setup failed]" {
					legacyBuildFailure[ev.Package] = true
				}
			}
			continue
		case "pass", "fail", "skip", "bench":
			anyRecord = true
			if open[ev.Test] == 1 {
				delete(open, ev.Test)
			} else if open[ev.Test] > 1 {
				open[ev.Test]--
			}
		default:
			continue
		}
		if ev.Test == "" {
			// Go may emit only the package terminal for successful benchmarks.
			for name := range open {
				if strings.HasPrefix(name, "Benchmark") {
					delete(open, name)
				}
			}
			if ev.Action == "fail" && failedBuild == "" {
				failedBuild = ev.FailedBuild
				if failedBuild == "" && legacyBuildFailure[ev.Package] && !testsObserved[ev.Package] {
					failedBuild = ev.Package
				}
				if failedBuild == "" {
					packageFailed[ev.Package] = true
				}
			}
			delete(legacyBuildFailure, ev.Package)
			delete(testsObserved, ev.Package)
			continue
		}
		if ev.Action != "fail" {
			continue
		}
		namedFailed[ev.Package] = true
		name, _, _ := strings.Cut(ev.Test, "/")
		id := domain.TestID{Package: ev.Package, Name: name}
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%w: json stream: %v (a single line over 8 MiB cannot be parsed; split or filter the log)", domain.ErrUsage, err)
	}
	if !anyRecord {
		return nil, fmt.Errorf("%w: no test2json records found", domain.ErrUsage)
	}
	var missing string
	for pkg, tests := range pending {
		for test := range tests {
			name := (domain.TestID{Package: pkg, Name: test}).String()
			if test == "" {
				name = fmt.Sprintf("package %q", pkg)
			}
			if missing == "" || name < missing {
				missing = name
			}
		}
	}
	if missing != "" {
		return nil, domain.Wrap(domain.ErrUsage, "the test log is truncated: missing terminal event for %s", missing)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Package != out[j].Package {
			return out[i].Package < out[j].Package
		}
		return out[i].Name < out[j].Name
	})
	if failedBuild != "" {
		return out, domain.Wrap(domain.ErrBuildFailed, "the test log records a build failure for %s", failedBuild)
	}
	// A package whose terminal fail has no failing named test did not fail
	// through a test: the suite harness did (TestMain exit, a panic outside a
	// test). Reporting "no failing tests" here is how a CI artifact with a real
	// failure was rejected as empty.
	var failedPackages []string
	for pkg := range packageFailed {
		if !namedFailed[pkg] {
			failedPackages = append(failedPackages, pkg)
		}
	}
	sort.Strings(failedPackages)
	if len(failedPackages) > 0 {
		return out, domain.Wrap(domain.ErrPackageFailed,
			"the test log records a package-level failure for %s", strings.Join(failedPackages, ", "))
	}
	return out, nil
}

func statusOf(action string) domain.Status {
	switch action {
	case "pass":
		return domain.StatusPass
	case "fail":
		return domain.StatusFail
	default:
		return domain.StatusSkip
	}
}

// worst returns the more severe status. fail > pass > skip.
// Callers pass prev zero-value with ok=false for the first event.
func worst(prev, next domain.Status, havePrev bool) domain.Status {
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
