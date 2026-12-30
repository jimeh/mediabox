//go:build unix

package testbed

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// Fifo makes a named pipe, which has no writer, and returns its path.
func Fifo(t testing.TB) string {
	name := filepath.Join(t.TempDir(), "pipe")
	if err := unix.Mkfifo(name, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}
