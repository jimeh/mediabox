//go:build unix

package native

import (
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jimeh/mediabox/internal/embedded"
	"github.com/jimeh/mediabox/internal/testbed"
	"github.com/jimeh/mediabox/internal/wire"
)

// The native program closes files that the caller has open and that every program
// inherits, such as those that a C library opened.
func TestInheritedFiles(t *testing.T) {
	built := embedded.Program(testbed.BuiltFiles(t))
	if errors.Is(built.Check(), embedded.ErrMissing) {
		testbed.Unbuilt(t, "the native program")
	}
	sum, err := built.Sum()
	if err != nil {
		t.Fatal(err)
	}
	p, err := FromFile(t.TempDir(), sum, built.Load)
	if err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// Go does not let programs inherit its files, but does not change this copy.
	inherited, err := unix.FcntlInt(w.Fd(), unix.F_DUPFD, 200)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" {
		look, err := FromPath(testbed.Program(t, "look"))
		if err != nil {
			t.Fatal(err)
		}
		process := started(t, look)
		seen, err := io.ReadAll(process)
		if code := process.Wait(); err != nil || code != 0 || !strings.Contains(string(seen), "file pipe:") {
			t.Errorf("another program did not inherit the file: %q, %d, %v", seen, code, err)
		}
	}

	process := started(t, p)
	if err := errors.Join(unix.Close(inherited), w.Close()); err != nil {
		t.Fatal(err)
	}
	// Now only the program can keep the pipe open, and it waits for its first frame.
	if err := r.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := r.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("the program has the file open: %d, %v", n, err)
	}
	if err := r.Close(); err != nil {
		t.Error(err)
	}
	start := wire.Start{Version: wire.Version, MaxPages: wire.MaxPages}
	if err := wire.WriteFrame(process, wire.KindStart, start.Encode()); err != nil {
		t.Error(err)
	}
	output, err := io.ReadAll(process)
	if code := process.Wait(); err != nil || code != 0 || len(output) == 0 || output[0] != byte(wire.KindHello) {
		t.Errorf("it wrote %q and ended with %d, %v", output, code, err)
	}
	closeProgram(t, p)
}
