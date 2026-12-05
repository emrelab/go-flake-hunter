package gotest

import (
	"bufio"
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

func parseEvents(data []byte, spec domain.RunSpec, exitCode int, elapsed time.Duration, timedOut bool) (*domain.RunResult, error) {
	stream := newEventStream()
	_, _ = stream.Write(data)
	return stream.finish(spec, exitCode, elapsed, timedOut)
}

// A sample trimmed from a real `go test -json` stream: one test passes, one
// fails, with subtest and package-level events in between.
const streamOnePassOneFail = `{"Time":"2026-11-02T01:00:00Z","Action":"start","Package":"fixture/x"}
{"Action":"run","Package":"fixture/x","Test":"TestPass"}
{"Action":"output","Package":"fixture/x","Test":"TestPass","Output":"=== RUN   TestPass\n"}
{"Action":"pass","Package":"fixture/x","Test":"TestPass","Elapsed":0.01}
{"Action":"run","Package":"fixture/x","Test":"TestFail"}
{"Action":"output","Package":"fixture/x","Test":"TestFail","Output":"    x_test.go:9: blew up\n"}
{"Action":"fail","Package":"fixture/x","Test":"TestFail","Elapsed":0.02}
{"Action":"fail","Package":"fixture/x","Elapsed":0.04}
`

func TestParseEventsBasic(t *testing.T) {
	spec := domain.RunSpec{Package: "./x", Count: 1}
	res, err := parseEvents([]byte(streamOnePassOneFail), spec, 1, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Passed("TestPass") {
		t.Error("TestPass should have passed")
	}
	if !res.Failed("TestFail") {
		t.Error("TestFail should have failed")
	}
	if got, want := len(res.Order), 2; got != want {
		t.Errorf("Order = %v, want %d elements", res.Order, want)
	}
	if res.Order[0] != "TestPass" || res.Order[1] != "TestFail" {
		t.Errorf("wrong Order sequence: %v", res.Order)
	}
	if res.Outcomes["TestFail"].Output == "" {
		t.Error("failing test output must be recorded")
	}
}

// -count=2: the same test passes first, then fails. The WORST status must win,
// or the repeat probe misses the flake.
const streamPassThenFail = `{"Action":"run","Test":"TestAccum"}
{"Action":"pass","Test":"TestAccum","Elapsed":0.01}
{"Action":"run","Test":"TestAccum"}
{"Action":"fail","Test":"TestAccum","Elapsed":0.01}
`

func TestParseEventsWorstStatusWins(t *testing.T) {
	res, err := parseEvents([]byte(streamPassThenFail), domain.RunSpec{Count: 2}, 1, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Failed("TestAccum") {
		t.Fatalf("a test failing in round 2 must be fail, got: %v", res.Outcomes["TestAccum"].Status)
	}
	if len(res.Order) != 1 {
		t.Errorf("the same test must not be added to Order twice: %v", res.Order)
	}
}

// Subtests must stay out of Order: parallel tests scramble the sequence.
const streamWithSubtests = `{"Action":"run","Test":"TestParent"}
{"Action":"run","Test":"TestParent/alt1"}
{"Action":"pass","Test":"TestParent/alt1"}
{"Action":"pass","Test":"TestParent"}
`

func TestParseEventsSkipsSubtestsInOrder(t *testing.T) {
	res, err := parseEvents([]byte(streamWithSubtests), domain.RunSpec{Count: 1}, 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Order) != 1 || res.Order[0] != "TestParent" {
		t.Errorf("Order must contain only top-level tests: %v", res.Order)
	}
	if !res.Passed("TestParent/alt1") {
		t.Error("subtest result must be recorded (just not in Order)")
	}
}

func TestParseEventsSkipsNoise(t *testing.T) {
	// `go test` may print plain text before the JSON; a corrupt line must not crash the stream.
	in := "warning: something\n{broken json\n" + streamOnePassOneFail
	res, err := parseEvents([]byte(in), domain.RunSpec{Count: 1}, 1, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Outcomes) != 2 {
		t.Errorf("corrupt lines must be skipped, found %d results", len(res.Outcomes))
	}
}

// Failures is the suspect-list reader for `repro --from-json` (#5). The
// contract it must never break: valid log without failures is NOT an error,
// and non-log input is NOT reported as "no failures".
func TestFailuresReadsSuspectList(t *testing.T) {
	log := strings.Join([]string{
		"go: downloading github.com/x/y v0.1.0", // build noise before the stream
		`{"Action":"start","Package":"example.com/a"}`,
		`{"Action":"run","Package":"example.com/a","Test":"TestGood"}`,
		`{"Action":"pass","Package":"example.com/a","Test":"TestGood"}`,
		`{"Action":"fail","Package":"example.com/a","Test":"TestBad/sub"}`, // subtest → parent
		`{"Action":"fail","Package":"example.com/a","Test":"TestBad"}`,     // duplicate → deduped
		`{not json}`, // corrupt record skipped
		`{"Action":"fail","Package":"example.com/b","Test":"TestOther"}`,
		`{"Action":"fail","Package":"example.com/a"}`,
		`{"Action":"fail","Package":"example.com/c"}`, // package-level fail without a named test
	}, "\n")

	got, err := Failures([]byte(log))
	// example.com/c failed at the package level with no failing named test
	// (TestMain style). That is a verdict, not silence: P2-7. The suspects from
	// the other packages are still returned — both facts travel together.
	if !errors.Is(err, domain.ErrPackageFailed) {
		t.Fatalf("err = %v, want ErrPackageFailed for example.com/c", err)
	}
	if !strings.Contains(err.Error(), "example.com/c") {
		t.Errorf("the message must name the failing package: %v", err)
	}
	want := []domain.TestID{
		{Package: "example.com/a", Name: "TestBad"},
		{Package: "example.com/b", Name: "TestOther"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("Failures = %v, want %v", got, want)
	}
}

// A green log has an empty list, not an error; a file that is not a test2json
// log at all is an error. Swapping the two would tell a CI "nothing failed"
// when it handed us a truncated artifact.
func TestFailuresDistinguishesEmptyFromGarbage(t *testing.T) {
	ids, err := Failures([]byte(`{"Action":"pass","Package":"p","Test":"T"}` + "\n"))
	if err != nil || len(ids) != 0 {
		t.Errorf("clean log: got %v, %v; want empty, nil", ids, err)
	}
	_, err = Failures([]byte("panic: runtime error: something\n\n/tmp/x_test.go:12\n"))
	if !errors.Is(err, domain.ErrUsage) {
		t.Errorf("non-log input: err = %v, want ErrUsage", err)
	}
}

// A JSON object with no test2json action is not evidence of a test log, and a
// stream that starts tests without ever finishing them is truncated. Both used
// to read as "the log has no failing tests", i.e. a clean CI artifact.
func TestFailuresRejectsNonRecordsAndTruncatedStreams(t *testing.T) {
	if _, err := Failures([]byte("{}\n")); !errors.Is(err, domain.ErrUsage) {
		t.Errorf("empty object: err = %v, want ErrUsage", err)
	}
	truncated := strings.Join([]string{
		`{"Action":"start","Package":"p"}`,
		`{"Action":"run","Package":"p","Test":"TestX"}`,
		`{"Action":"output","Package":"p","Test":"TestX","Output":"=== RUN   TestX\n"}`,
	}, "\n")
	if _, err := Failures([]byte(truncated)); !errors.Is(err, domain.ErrUsage) {
		t.Errorf("truncated stream: err = %v, want ErrUsage", err)
	}
	// Control: the same run with a terminal event is a valid, failure-free log.
	complete := truncated + "\n" + `{"Action":"pass","Package":"p","Test":"TestX"}
{"Action":"pass","Package":"p"}`
	if ids, err := Failures([]byte(complete)); err != nil || len(ids) != 0 {
		t.Errorf("complete log: ids=%v err=%v, want empty, nil", ids, err)
	}
	partial := complete + "\n" + `{"Action":"start","Package":"next`
	if _, err := Failures([]byte(partial)); !errors.Is(err, domain.ErrUsage) ||
		!strings.Contains(err.Error(), "partial JSON record") {
		t.Errorf("partial final record: err=%v, want truncated log", err)
	}
}

func TestFailuresMatchesTestAndPackageTerminals(t *testing.T) {
	for _, tc := range []struct{ name, log, missing string }{
		{"same name in another package", `{"Action":"start","Package":"a"}
{"Action":"start","Package":"b"}
{"Action":"run","Package":"a","Test":"TestX"}
{"Action":"run","Package":"b","Test":"TestX"}
{"Action":"pass","Package":"b","Test":"TestX"}
{"Action":"pass","Package":"b"}
{"Action":"fail","Package":"a"}`, "a.TestX"},
		{"different subtest", `{"Action":"start","Package":"p"}
{"Action":"run","Package":"p","Test":"TestX/first"}
{"Action":"pass","Package":"p","Test":"TestX/second"}
{"Action":"fail","Package":"p"}`, "p.TestX/first"},
		{"terminal before start", `{"Action":"pass","Package":"p","Test":"TestX"}
{"Action":"run","Package":"p","Test":"TestX"}`, "p.TestX"},
		{"package never finished", `{"Action":"start","Package":"p"}
{"Action":"run","Package":"p","Test":"TestX"}
{"Action":"pass","Package":"p","Test":"TestX"}`, `package "p"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ids, err := Failures([]byte(tc.log))
			if !errors.Is(err, domain.ErrUsage) || !strings.Contains(err.Error(), tc.missing) || len(ids) != 0 {
				t.Fatalf("Failures = %v, %v; want truncated log naming %s", ids, err, tc.missing)
			}
		})
	}
}

func TestFailuresSeparatesBuildFailureFromTests(t *testing.T) {
	const tests = `{"Action":"start","Package":"testpkg"}
{"Action":"run","Package":"testpkg","Test":"TestBad"}
{"Action":"fail","Package":"testpkg","Test":"TestBad"}
{"Action":"fail","Package":"testpkg"}`
	for _, tc := range []struct{ name, log string }{
		{"build event", `{"ImportPath":"broken [broken.test]","Action":"build-fail"}`},
		{"test package failed build", `{"Action":"start","Package":"broken"}
{"Action":"fail","Package":"broken","FailedBuild":"broken [broken.test]"}`},
		{"legacy build summary", `{"Action":"start","Package":"broken"}
{"Action":"output","Package":"broken","Output":"FAIL\tbroken [build failed]\n"}
{"Action":"fail","Package":"broken"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ids, err := Failures([]byte(tc.log + "\n" + tests))
			if !errors.Is(err, domain.ErrBuildFailed) || !strings.Contains(err.Error(), "broken") ||
				len(ids) != 1 || ids[0] != (domain.TestID{Package: "testpkg", Name: "TestBad"}) {
				t.Fatalf("Failures = %v, %v; want TestBad and build failure for broken", ids, err)
			}
		})
	}
}

func TestFailuresAcceptsInterleavedTestsAndBenchmarks(t *testing.T) {
	log := `{"Action":"start","Package":"a"}
{"Action":"start","Package":"b"}
{"Action":"run","Package":"a","Test":"TestX"}
{"Action":"run","Package":"b","Test":"BenchmarkProbe"}
{"Action":"pass","Package":"a","Test":"TestX"}
{"Action":"run","Package":"a","Test":"TestX"}
{"Action":"bench","Package":"b","Test":"BenchmarkProbe"}
{"Action":"pass","Package":"b"}
{"Action":"fail","Package":"a","Test":"TestX"}
{"Action":"output","Package":"a","Output":"FAIL\ta [build failed]\n"}
{"Action":"fail","Package":"a"}`
	ids, err := Failures([]byte(log))
	if err != nil || len(ids) != 1 || ids[0] != (domain.TestID{Package: "a", Name: "TestX"}) {
		t.Fatalf("Failures = %v, %v; want a.TestX", ids, err)
	}
}

func TestFailuresAcceptsBenchmarksFromGoTestJSON(t *testing.T) {
	// Go can close successful benchmark runs with only the package terminal.
	log := `{"Action":"start","Package":"benchpkg"}
{"Action":"run","Package":"benchpkg","Test":"BenchmarkNested"}
{"Action":"run","Package":"benchpkg","Test":"BenchmarkNested/inner"}
{"Action":"output","Package":"benchpkg","Test":"BenchmarkNested/inner","Output":"BenchmarkNested/inner-10\t1\t41.00 ns/op\n"}
{"Action":"run","Package":"benchpkg","Test":"BenchmarkBroken"}
{"Action":"fail","Package":"benchpkg","Test":"BenchmarkBroken"}
{"Action":"fail","Package":"benchpkg"}`
	ids, err := Failures([]byte(log))
	if err != nil || len(ids) != 1 || ids[0] != (domain.TestID{Package: "benchpkg", Name: "BenchmarkBroken"}) {
		t.Fatalf("Failures = %v, %v; want the failed benchmark", ids, err)
	}
	unclosed := `{"Action":"fail","Package":"other"}
` + strings.TrimSuffix(log, `{"Action":"fail","Package":"benchpkg"}`)
	if _, err := Failures([]byte(unclosed)); !errors.Is(err, domain.ErrUsage) ||
		!strings.Contains(err.Error(), "benchpkg") {
		t.Errorf("interrupted benchmark log: err=%v, want missing package or benchmark terminal", err)
	}
}

// A log line beyond the scanner buffer is a usage problem with an actionable
// message, not an internal error (measured: exit 10 "token too long").
func TestFailuresOversizedLineIsUsage(t *testing.T) {
	huge := `{"Action":"fail","Package":"p","Test":"T","Output":"` + strings.Repeat("A", 9<<20) + `"}`
	_, err := Failures([]byte(huge))
	if !errors.Is(err, domain.ErrUsage) {
		t.Fatalf("err = %v, want ErrUsage", err)
	}
	if err == nil || !strings.Contains(err.Error(), "8 MiB") {
		t.Errorf("the message should name the limit: %v", err)
	}
}

func TestEventStreamSplitRecords(t *testing.T) {
	data := []byte("noise\r\n" + strings.ReplaceAll(streamOnePassOneFail, "\n", "\r\n") +
		"{\"Action\":50,\"Test\":\"Corrupt\"}\n{\"Action\":\"output\",\"Output\":\"κ\"}")
	spec := domain.RunSpec{Package: "./x", Count: 1}
	want, err := parseEvents(data, spec, 1, time.Second, false)
	if err != nil {
		t.Fatal(err)
	}
	if want.BuildOutput != "κ" || !want.Failed("TestFail") {
		t.Fatalf("unexpected fixture result: %+v", want)
	}
	for size := 1; size <= len(data); size++ {
		s := newEventStream()
		for part := range slices.Chunk(data, size) {
			if n, err := s.Write(part); n != len(part) || err != nil {
				t.Fatalf("chunk size %d: Write returned %d, %v", size, n, err)
			}
		}
		got, err := s.finish(spec, 1, time.Second, false)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("chunk size %d: got %+v, %v", size, got, err)
		}
	}
}

func TestEventStreamLineLimitMatchesScanner(t *testing.T) {
	for _, size := range []int{maxEventLine - 1, maxEventLine, maxEventLine + 1} {
		for _, delimiter := range []string{"", "\n", "\r\n"} {
			data := append(bytes.Repeat([]byte{'x'}, size), delimiter...)
			sc := bufio.NewScanner(bytes.NewReader(data))
			sc.Buffer(nil, maxEventLine)
			for sc.Scan() {
			}
			s := newEventStream()
			for part := range slices.Chunk(data, 32*1024) {
				if n, err := s.Write(part); n != len(part) || err != nil {
					t.Fatalf("expected writer to drain stdout, got %d, %v", n, err)
				}
			}
			_, err := s.finish(domain.RunSpec{}, 0, 0, false)
			if !errors.Is(err, sc.Err()) {
				t.Fatalf("size %d delimiter %q: got %v, want %v", size, delimiter, err, sc.Err())
			}
		}
	}
}
