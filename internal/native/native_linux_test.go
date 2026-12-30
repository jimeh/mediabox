package native

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/jimeh/mediabox/internal/testbed"
)

func TestMemory(t *testing.T) {
	p, err := FromMemory(testbed.Self(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.image.WriteAt([]byte("x"), 0); !errors.Is(err, unix.EPERM) {
		t.Errorf("the program can be changed: %v", err)
	}
	wantWorks(t, p)
	wantWorks(t, p)
	closeProgram(t, p)
}

// A start that fails because the process has too many open files must not leave
// one more open, however far it got.
func TestTooManyOpenFiles(t *testing.T) {
	p, err := FromPath(testbed.Program(t, "script"))
	if err != nil {
		t.Fatal(err)
	}
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	// The garbage collector would close what was forgotten.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	defer func() {
		if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
			t.Error(err)
		}
	}()
	few := unix.Rlimit{Cur: 64, Max: limit.Max}
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &few); err != nil {
		t.Fatal(err)
	}
	// fill opens files until there can be no more.
	fill := func() (files []int) {
		for {
			fd, err := unix.Open("/dev/null", unix.O_RDONLY|unix.O_CLOEXEC, 0)
			if errors.Is(err, unix.EMFILE) {
				return files
			}
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, fd)
		}
	}
	empty := func(files []int) {
		for _, fd := range files {
			if err := unix.Close(fd); err != nil {
				t.Fatal(err)
			}
		}
	}
	files := fill()
	for free := 0; ; free++ {
		if free == len(files) {
			t.Fatal("it never started")
		}
		empty(files[:free])
		process, err := p.Start(t.Context())
		if err == nil {
			process.Kill()
			process.Wait()
			empty(files[free:])
			if free < 4 {
				t.Errorf("it started with only %d files", free)
			}
			return
		}
		if !errors.Is(err, unix.EMFILE) {
			t.Errorf("with %d files, it failed with %v", free, err)
		}
		again := fill()
		if len(again) != free {
			t.Errorf("with %d files, %d are still open", free, free-len(again))
		}
		empty(again)
		empty(files[free:])
		files = fill()
	}
}

// A file that is open for writing cannot be started, which passes.
func TestBusyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "program")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(testbed.Self(t)); err != nil {
		t.Fatal(err)
	}
	p, err := FromPath(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("it did not try again: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	wantWorks(t, p)
}
