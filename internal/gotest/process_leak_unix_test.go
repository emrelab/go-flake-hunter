//go:build darwin || linux

package gotest

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/emrelab/go-flake-hunter/internal/domain"
)

// leakPkg spawns a child that inherits the run's stdout and outlives the test
// binary. That is the shape a runner must clean up: the direct child exits, a
// descendant stays alive holding the pipe, and without a process-group kill it
// keeps running into the next test.
const leakPkg = `package leak

import (
	"net"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"
)

func TestLeak(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestChild$")
	cmd.Env = append(os.Environ(), "GFH_LEAK_CHILD=1")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Return once the child holds the inherited pipe; never wait for it.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(os.Getenv("GFH_LEAK_DIR") + "/child.pid"); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("child never became ready")
}

func TestChild(t *testing.T) {
	if os.Getenv("GFH_LEAK_CHILD") == "" {
		return
	}
	conn, err := net.Dial("tcp", os.Getenv("GFH_LEAK_ADDR"))
	if err != nil {
		os.Exit(3)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("ready " + strconv.Itoa(os.Getpid()) + "\n"))
	_ = os.WriteFile(os.Getenv("GFH_LEAK_DIR")+"/child.pid", []byte(strconv.Itoa(os.Getpid())), 0o644)
	// Sleep instead of select{}: a live timer keeps the deadlock detector quiet.
	time.Sleep(time.Hour)
}
`

// Both engines hand the run its own process group. When the run ends — timeout,
// ErrWaitDelay or a package failure — anything still in that group is a
// descendant the verdict does not account for, and it must not survive.
func TestRunKillsDescendantsLeftBehind(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: runs real go test")
	}
	t.Setenv("GOFLAGS", "")
	for _, tc := range []struct {
		name   string
		runner Runner
	}{
		{"compiled", &Compiled{Inner: &Exec{}}},
		{"exec", &Exec{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "go.mod"), "module leak\n\ngo 1.21\n")
			writeFile(t, filepath.Join(dir, "leak_test.go"), leakPkg)

			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = listener.Close() }()

			spec := domain.RunSpec{
				Package: dir,
				Count:   1,
				Timeout: 5 * time.Second,
				Env:     []string{"GFH_LEAK_ADDR=" + listener.Addr().String(), "GFH_LEAK_DIR=" + t.TempDir()},
			}
			if _, err := tc.runner.Run(context.Background(), spec); err == nil {
				t.Fatal("a run whose descendant holds the pipe did not finish cleanly")
			}

			// The child connected before the run ended; it must be gone now.
			// TCP EOF is the liveness proof — no PID-reuse race.
			_ = listener.(*net.TCPListener).SetDeadline(time.Now().Add(15 * time.Second))
			conn, err := listener.Accept()
			if err != nil {
				t.Fatalf("descendant never connected: %v", err)
			}
			defer func() { _ = conn.Close() }()
			reader := bufio.NewReader(conn)
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("descendant handshake: %q %v", line, err)
			}
			var pid int
			if _, err := fmt.Sscanf(strings.TrimSpace(line), "ready %d", &pid); err != nil {
				t.Fatalf("descendant handshake: %q %v", line, err)
			}
			_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
			if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) && !cancellationReset(err) {
				// Still alive: clean up before failing so the test leaks nothing.
				_ = syscall.Kill(pid, syscall.SIGKILL)
				t.Fatalf("descendant %d survived the run: %v", pid, err)
			}
		})
	}
}

// A command that never started has no process; the cleanup must not dereference it.
func TestTerminateRunIgnoresUnstartedCommand(t *testing.T) {
	cmd := commandContext(context.Background(), "go", "version")
	terminateRun(cmd)
	if cmd.Process != nil {
		t.Fatal("test bug: the command was started")
	}
}
