package terminal

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unsafe"
)

// consoleBufferInfo mirrors CONSOLE_SCREEN_BUFFER_INFO: two COORDs of int16,
// a WORD of attributes, an inclusive SMALL_RECT, then the maximum window COORD.
type consoleBufferInfo struct {
	SizeX, SizeY, CursorX, CursorY       int16
	Attributes                           uint16
	Left, Top, Right, Bottom, MaxX, MaxY int16
}

// windowDimsFrom is the oracle: the visible window is inclusive on both edges.
func windowDimsFrom(info consoleBufferInfo) (int, int) {
	return int(info.Right - info.Left + 1), int(info.Bottom - info.Top + 1)
}

var setWindow = console.NewProc("SetConsoleWindowInfo")
var getWindow = console.NewProc("GetConsoleWindow")

// The oracle has to be right, or the contract check above proves nothing. These
// are the two mistakes Size() could make: returning the buffer, or forgetting
// that srWindow is inclusive.
func TestSizeOracleRejectsBufferAndOffByOne(t *testing.T) {
	cases := []struct {
		name         string
		info         consoleBufferInfo
		wantW, wantH int
	}{
		{"buffer wider than window", consoleBufferInfo{SizeX: 110, SizeY: 30, Right: 79, Bottom: 24}, 80, 25},
		{"window fills buffer", consoleBufferInfo{SizeX: 80, SizeY: 25, Right: 79, Bottom: 24}, 80, 25},
		{"window offset in the buffer", consoleBufferInfo{SizeX: 200, SizeY: 100, Left: 5, Top: 10, Right: 84, Bottom: 34}, 80, 25},
		{"single cell", consoleBufferInfo{SizeX: 1, SizeY: 1}, 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, h := windowDimsFrom(tc.info)
			if w != tc.wantW || h != tc.wantH {
				t.Fatalf("oracle = %dx%d, want %dx%d", w, h, tc.wantW, tc.wantH)
			}
			// The buffer answer must not be what the oracle returns.
			if int(tc.info.SizeX) == tc.wantW && int(tc.info.SizeY) == tc.wantH {
				return
			}
			if w == int(tc.info.SizeX) && h == int(tc.info.SizeY) {
				t.Fatalf("oracle returned the buffer %dx%d", w, h)
			}
		})
	}
}

func TestWindowsConsoleIntegration(t *testing.T) {
	if os.Getenv("GFH_CONSOLE_HELPER") != "1" {
		if testing.Short() {
			t.Skip("native Windows console subprocess")
		}
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestWindowsConsoleIntegration$")
		cmd.Env = append(os.Environ(), "GFH_CONSOLE_HELPER=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("native console: %v\n%s", err, output)
		}
		return
	}
	// Detach only this helper, preserving the runner's redirected stdio.
	_, _, _ = console.NewProc("FreeConsole").Call()
	if err := consoleCall(console.NewProc("AllocConsole")); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = consoleCall(console.NewProc("FreeConsole")) }()
	in, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile("CONOUT$", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	readMode := func(f *os.File) uint32 {
		t.Helper()
		var mode uint32
		if err := consoleCall(getMode, f.Fd(), uintptr(unsafe.Pointer(&mode))); err != nil {
			t.Fatal(err)
		}
		return mode
	}
	inputMode, outputMode := readMode(in), readMode(out)
	// Repeat opening/restoring to expose retained modes and native handles.
	for range 3 {
		session, err := Open(in, out)
		if err != nil {
			t.Fatal(err)
		}
		func() {
			defer func() {
				if err := session.Close(); err != nil {
					t.Error(err)
				}
			}()
			if readMode(in)&(0x1|0x2|0x4|0x40) != 0 {
				t.Error("processed/line/echo/quick-edit mode still active")
			}
			if readMode(out)&0x4 == 0 {
				t.Error("VT output disabled")
			}
			// Size() must report the WINDOW rectangle, not the buffer.
			//
			// CONSOLE_SCREEN_BUFFER_INFO carries both: dwSize is the buffer,
			// srWindow is the visible window with inclusive bounds. A buffer-sized
			// or off-by-one answer is a real bug, and the oracle below catches
			// either one on every host, resizable or not.
			oracle := func() consoleBufferInfo {
				t.Helper()
				var info consoleBufferInfo
				if err := consoleCall(getSize, out.Fd(), uintptr(unsafe.Pointer(&info))); err != nil {
					t.Fatal(err)
				}
				return info
			}
			checkSize := func(info consoleBufferInfo) {
				t.Helper()
				wantW, wantH := windowDimsFrom(info)
				w, h, err := session.Size()
				if err != nil {
					t.Fatal(err)
				}
				if w != wantW || h != wantH {
					t.Fatalf("Size() = %dx%d, srWindow = %dx%d", w, h, wantW, wantH)
				}
				if (int(info.SizeX) != wantW || int(info.SizeY) != wantH) && w == int(info.SizeX) && h == int(info.SizeY) {
					t.Fatalf("Size() returned the buffer %dx%d, not the window %dx%d", info.SizeX, info.SizeY, wantW, wantH)
				}
			}
			info := oracle()
			checkSize(info)

			// Resizing is the host's business. Microsoft documents that
			// SetConsoleWindowInfo fails when the rectangle leaves the screen
			// buffer; here it stays inside, so a TRUE return means it was applied.
			// A console with no window (pseudoconsole) or a maximized one can still
			// ignore it — measured on windows-2025, where srWindow stayed 110x30.
			// That is recorded as a host limitation; the Size() contract above is
			// still enforced, so a wrong size cannot pass on any host.
			applied := 0
			for _, dimensions := range [][2]int16{{80, 25}, {70, 20}} {
				window := struct{ Left, Top, Right, Bottom int16 }{Right: dimensions[0] - 1, Bottom: dimensions[1] - 1}
				if err := consoleCall(setWindow, out.Fd(), 1, uintptr(unsafe.Pointer(&window))); err != nil {
					t.Fatalf("SetConsoleWindowInfo(%dx%d): %v", dimensions[0], dimensions[1], err)
				}
				info = oracle()
				w, h := windowDimsFrom(info)
				if w == int(dimensions[0]) && h == int(dimensions[1]) {
					applied++
					checkSize(info)
					continue
				}
				hwnd, _, _ := getWindow.Call()
				t.Logf("console host ignored %dx%d: srWindow=%dx%d buffer=%dx%d hwnd=%#x",
					dimensions[0], dimensions[1], w, h, info.SizeX, info.SizeY, hwnd)
				checkSize(info)
			}
			if applied == 0 {
				t.Logf("no resize was observable on this console host; Size() was still verified against srWindow")
			}

			records := []consoleRecord{
				keyRecord(0, 'ş', 3, 0), keyRecord(0, 0xD83D, 2, 0), keyRecord(0, 0xDE00, 2, 0),
				keyRecord(0x26, 0, 2, 0), keyRecord(0x28, 0, 1, 0), keyRecord(0x27, 0, 1, 0), keyRecord(0x25, 0, 1, 0),
				keyRecord(9, 9, 1, 0x10), keyRecord('C', 3, 1, 0x8),
			}
			if err := consoleCall(console.NewProc("FlushConsoleInputBuffer"), in.Fd()); err != nil {
				t.Fatal(err)
			}
			var written uint32
			if err := consoleCall(console.NewProc("WriteConsoleInputW"), in.Fd(), uintptr(unsafe.Pointer(&records[0])), uintptr(len(records)), uintptr(unsafe.Pointer(&written))); err != nil {
				t.Fatal(err)
			}
			if int(written) != len(records) {
				t.Fatal("short console input write")
			}
			want := "şşş😀😀\x1b[A\x1b[A\x1b[B\x1b[C\x1b[D\x1b[Z\x03"
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var got strings.Builder
			for got.Len() < len(want) {
				data, err := session.Read(ctx)
				if err != nil {
					t.Fatal(err)
				}
				got.Write(data)
			}
			if got.String() != want {
				t.Fatalf("native input = %q, want %q", got.String(), want)
			}
			cancelCtx, cancelRead := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { _, err := session.Read(cancelCtx); done <- err }()
			cancelRead()
			// Read is a bounded poll; retry after an idle read to observe cancellation.
			select {
			case err := <-done:
				if err == nil {
					_, err = session.Read(cancelCtx)
				}
				if !errors.Is(err, context.Canceled) {
					t.Errorf("read cancellation: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("console reader survived cancellation")
			}
		}()
		if readMode(in) != inputMode || readMode(out) != outputMode {
			t.Fatal("console modes were not restored")
		}
	}
}
