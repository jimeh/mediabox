package testmedia

import (
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jimeh/mediabox"
	"github.com/jimeh/mediabox/internal/testbed"
)

// allowed are the system calls that the native program may make once it runs:
// for its pipes, memory, second thread, signals, limits and end, and to close what
// it has inherited. None opens or connects anything.
var allowed = []string{
	"close_range", "read", "write", "brk", "mmap", "munmap", "mprotect", "madvise",
	"arch_prctl", "set_tid_address", "futex", "prlimit64",
	"rt_sigaction", "rt_sigprocmask", "rt_sigreturn", "sigaltstack",
	"sched_getaffinity", // the allocator asks how many processors there are
	"exit", "exit_group",
}

// The native program opens no file or connection and starts no process, also if
// the module does everything wrong.
func TestIsolation(t *testing.T) {
	turned, damaged := find(t, "files", "mp4-turned.mp4"), find(t, "hostile", "sizes-missing.mp4")
	strace, err := exec.LookPath("strace")
	if err != nil {
		t.Skip("there is no strace here, run: mise run test:media")
	}
	folder := t.TempDir()
	hostile := filepath.Join(folder, "hostile")
	if err := os.WriteFile(hostile, testbed.HostileProgram(t), 0o700); err != nil {
		t.Fatal(err)
	}
	// The size of the file says what the hostile module does.
	sized := func(size int) string {
		path := filepath.Join(folder, strconv.Itoa(size))
		if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, test := range []struct {
		name, path, program string
		want                mediabox.Reason
	}{
		{turned.name, turned.path, "", ""},
		{damaged.name, damaged.path, "", mediabox.ReasonInvalid},
		{"endless output", sized(6), hostile, mediabox.ReasonOutput},
		{"unreachable", sized(13), hostile, mediabox.ReasonTrap},
	} {
		t.Run(test.name, func(t *testing.T) {
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(t.TempDir(), "calls")
			command := exec.CommandContext(t.Context(), strace,
				"-f", "-qq", "-s", "64", "-o", log, self, "-test.run=^TestOneRun$", "-test.v")
			command.Env = append(os.Environ(), "MEDIABOX_ONE_RUN="+test.path, "MEDIABOX_ONE_REASON="+string(test.want),
				"MEDIABOX_ONE_PROGRAM="+test.program)
			out, err := command.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "--- PASS: TestOneRun") {
				t.Fatalf("the run failed: %v\n%s", err, out)
			}
			// The engine starts it once without a job.
			if started := programCalls(t, read(t, log), cmp.Or(test.program, "/proc/self/fd/")); started != 2 {
				t.Errorf("the program was started %d times", started)
			}
		})
	}
}

// TestOneRun is what TestIsolation watches: an engine that reads one file with
// the native program.
func TestOneRun(t *testing.T) {
	path := os.Getenv("MEDIABOX_ONE_RUN")
	if path == "" {
		t.Skip("only TestIsolation needs this")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	m := medium{name: filepath.Base(path), path: path, size: info.Size()}
	config := mediabox.Config{
		Files: testbed.BuiltFiles(t), Backend: mediabox.Native, Program: os.Getenv("MEDIABOX_ONE_PROGRAM"),
	}
	e, err := mediabox.New(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	// The output is less than the first large record of the hostile module.
	options := mediabox.ProbeOptions{Tags: true, Limits: mediabox.Limits{Output: 60_000}}
	_, report, err := e.Probe(t.Context(), m.open(t), options)
	if want := mediabox.Reason(os.Getenv("MEDIABOX_ONE_REASON")); report.Reason != want {
		t.Errorf("got %v, want the reason %q", err, want)
	}
}

var (
	called = regexp.MustCompile(`^(\d+) +(\w+)\((.*)$`)
	// A call that another one interrupted is on two lines.
	resumed = regexp.MustCompile(`^(\d+) +<\.\.\. (\w+) resumed>(.*)$`)
	thread  = regexp.MustCompile(`= (\d+)$`)
)

// programCalls checks every call that the native program made after its start,
// and returns how often it was started. Its path has to start with this one.
func programCalls(t *testing.T, log, path string) (started int) {
	t.Helper()
	threads := map[string]bool{} // of native programs
	starting := map[string]string{}
	calls := 0
	for line := range strings.Lines(log) {
		line = strings.TrimSpace(line)
		var id, name, rest string
		again := false
		if found := called.FindStringSubmatch(line); found != nil {
			id, name, rest = found[1], found[2], found[3]
		} else if found := resumed.FindStringSubmatch(line); found != nil {
			id, name, rest, again = found[1], found[2], found[3], true
		} else {
			continue // a signal or an exit
		}
		if name == "execve" && !threads[id] {
			if !again {
				starting[id] = rest
			}
			if strings.HasSuffix(rest, " = 0") && strings.Contains(starting[id], `["mediabox"]`) {
				if !strings.HasPrefix(starting[id], `"`+path) || !strings.Contains(starting[id], "/* 0 vars */") {
					t.Errorf("it was not started as %s, or not with an empty environment: %s", path, starting[id])
				}
				threads[id] = true
				started++
			}
			continue
		}
		if !threads[id] {
			continue
		}
		calls++
		switch {
		case name == "clone" || name == "clone3":
			// The flags are on the first of two lines, the number of the thread is on
			// the second one.
			if !again && !strings.Contains(rest, "CLONE_THREAD") {
				t.Errorf("it started a process: %s", line)
			}
			if found := thread.FindStringSubmatch(rest); found != nil {
				threads[found[1]] = true
			}
		case !slices.Contains(allowed, name):
			t.Errorf("a system call that is not expected: %s", line)
		}
	}
	if calls == 0 {
		t.Error("no system call of the program was seen")
	}
	return started
}
