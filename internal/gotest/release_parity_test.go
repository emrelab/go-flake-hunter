package gotest

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

func TestReleaseParserParity(t *testing.T) {
	cases := []struct {
		name, data string
		exit       int
		timeout    bool
	}{
		{"repeated failure", streamPassThenFail, 1, false},
		{"subtests", streamWithSubtests, 0, false},
		{"malformed mixed records", "diagnostic\r\n" + streamOnePassOneFail + "{\"Action\":42,\"Test\":\"stale\"}\r\n" + `{"Action":"output","Output":"κ 12ms /tmp/slot"}`, 1, false},
		{"skip", "{\"Action\":\"run\",\"Test\":\"TestA\"}\n{\"Action\":\"skip\",\"Test\":\"TestA\"}\n{\"Action\":\"skip\"}", 0, false},
		{"incomplete", "{\"Action\":\"run\",\"Test\":\"TestA\"}\n{\"Action\":\"output\",\"Test\":\"TestA\",\"Output\":\"0xdeadbeef\"}\n{\"Action\":\"fail\"}", 1, false},
		{"timeout", streamOnePassOneFail, 1, true},
		{"signal", streamOnePassOneFail, -1, false},
		{"package failure", "{\"Action\":\"output\",\"Output\":\"TestMain failed\"}\n{\"Action\":\"fail\"}", 1, false},
		{"build failure", "{\"Action\":\"output\",\"Output\":\"compiler failed\"}\n{\"Action\":\"build-fail\"}", 1, false},
		{"large valid record", `{"Action":"output","Test":"TestA","Output":"` + strings.Repeat("x", 512<<10) + "\"}\n{\"Action\":\"pass\",\"Test\":\"TestA\"}\n{\"Action\":\"pass\"}", 0, false},
		{"record just under limit", strings.Repeat(" ", maxEventLine-1) + "\n" + streamWithSubtests, 0, false},
		{"record at limit", strings.Repeat(" ", maxEventLine) + "\n" + streamWithSubtests, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(tc.data)
			spec := domain.RunSpec{Package: ".", Count: 2}
			want, wantErr := releaseParseEvents(data, spec, tc.exit, time.Second, tc.timeout)
			widths := []int{1, 19, 32 << 10}
			if len(data) > 64<<10 {
				widths = []int{4093, 32 << 10}
			}
			for _, width := range widths {
				stream := newEventStream()
				for chunk := range slices.Chunk(data, width) {
					if n, err := stream.Write(chunk); n != len(chunk) || err != nil {
						t.Fatalf("width %d: Write = %d, %v", width, n, err)
					}
				}
				got, err := stream.finish(spec, tc.exit, time.Second, tc.timeout)
				requireReleaseParity(t, got, err, want, wantErr)
			}
			capture := new(eventCapture)
			if n, err := capture.ReadFrom(bytes.NewReader(data)); n != int64(len(data)) || err != nil {
				t.Fatalf("ReadFrom = %d, %v", n, err)
			}
			got, err := capture.finish(spec, tc.exit, time.Second, tc.timeout)
			requireReleaseParity(t, got, err, want, wantErr)
		})
	}
}

func requireReleaseParity(t *testing.T, got *domain.RunResult, gotErr error, want *domain.RunResult, wantErr error) {
	t.Helper()
	if !errors.Is(gotErr, errors.Unwrap(wantErr)) || (gotErr == nil) != (wantErr == nil) {
		t.Fatalf("got error %v, release error %v", gotErr, wantErr)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("result differs from v0.5.1 for a valid record stream")
	}
}

func FuzzReleaseNormalizeParity(f *testing.F) {
	for _, seed := range []string{"", "clean", "2026/11/02 01:04:33.1", "2026-11-02T01:04:33.001Z",
		"0xdeadBEEF 127.0.0.1:5432 [::1]:55 42µs", "/private/var/folders/a /tmp/run:42 12ns", "a9ms 9s e\xff"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		if got, want := Normalize(input), releaseNormalize(input); got != want {
			t.Fatalf("Normalize(%q) = %q, release = %q", input, got, want)
		}
	})
}
