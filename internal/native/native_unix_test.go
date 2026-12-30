//go:build unix

package native

import (
	"testing"

	"golang.org/x/sys/unix"

	"github.com/jimeh/mediabox/internal/testbed"
)

// Ctrl-C in a terminal ends the whole group of the caller at once. If the program
// were in it, a run could end as a crash before the caller cancels it.
func TestOwnGroup(t *testing.T) {
	p, err := FromPath(testbed.Program(t, "mute"))
	if err != nil {
		t.Fatal(err)
	}
	process := started(t, p)
	pid := process.cmd.Process.Pid
	if group, err := unix.Getpgid(pid); err != nil || group != pid {
		t.Errorf("the process %d is in the group %d, %v", pid, group, err)
	}
	process.Kill()
	process.Wait()
	closeProgram(t, p)
}
