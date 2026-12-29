package gotest

import (
	"bytes"
	"io"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

// A small capture uses bytes.Buffer's ReaderFrom so os/exec can drain the pipe
// without decoding on the copy goroutine or allocating a generic copy buffer.
// Once the prefix fills, folding keeps the remaining raw JSON out of memory.
const eventCaptureLimit = 32 << 10

type eventCapture struct {
	prefix bytes.Buffer
	stream *eventStream
}

func (c *eventCapture) startStream() {
	c.stream = newEventStream()
	_, _ = c.stream.Write(c.prefix.Bytes())
	c.prefix = bytes.Buffer{}
}

func (c *eventCapture) Write(data []byte) (int, error) {
	if c.stream == nil {
		if len(data) < eventCaptureLimit-c.prefix.Len() {
			return c.prefix.Write(data)
		}
		c.startStream()
	}
	return c.stream.Write(data)
}

func (c *eventCapture) ReadFrom(r io.Reader) (int64, error) {
	var buffered int64
	if c.stream == nil {
		var err error
		buffered, err = c.prefix.ReadFrom(io.LimitReader(r, int64(eventCaptureLimit-c.prefix.Len())))
		if err != nil || c.prefix.Len() < eventCaptureLimit {
			return buffered, err
		}
		c.startStream()
	}
	streamed, err := io.Copy(c.stream, r)
	return buffered + streamed, err
}

func (c *eventCapture) finish(spec domain.RunSpec, exitCode int, elapsed time.Duration, timedOut bool) (*domain.RunResult, error) {
	if c.stream == nil {
		c.startStream()
	}
	return c.stream.finish(spec, exitCode, elapsed, timedOut)
}

func (c *eventCapture) started(name string) int {
	if c.stream == nil {
		return 0
	}
	return c.stream.started[name]
}
