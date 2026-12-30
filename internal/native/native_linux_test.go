package native

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
