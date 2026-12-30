package native

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jimeh/mediabox/internal/testbed"
	"github.com/jimeh/mediabox/internal/wire"
)

func TestMain(m *testing.M) {
	if path := os.Getenv("MEDIABOX_TEST_CHILD"); path != "" {
		if err := beParent(path); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
	testbed.Main(m)
}

func started(t *testing.T, p *Program) *Process {
	t.Helper()
	process, err := p.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return process
}

// wantWorks fails the test unless the program, which is the test binary, runs.
func wantWorks(t *testing.T, p *Program) {
	t.Helper()
	process := started(t, p)
	start := wire.Start{Version: wire.Version, MaxPages: wire.MaxPages}
	if err := wire.WriteFrame(process, wire.KindStart, start.Encode()); err != nil {
		t.Error(err)
	}
	output, err := io.ReadAll(process)
	if code := process.Wait(); err != nil || code != 0 || len(output) == 0 || output[0] != byte(wire.KindHello) {
		t.Errorf("it wrote %q and ended with %d, %v", output, code, err)
	}
}

func closeProgram(t *testing.T, p *Program) {
	t.Helper()
	if err := p.Close(); err != nil {
		t.Error(err)
	}
}

func TestFile(t *testing.T) {
	self := testbed.Self(t)
	sum := sha256.Sum256(self)
	loads := 0
	load := func() ([]byte, error) { loads++; return self, nil }
	folder := filepath.Join(t.TempDir(), "a", "b")
	open := func() *Program {
		t.Helper()
		p, err := FromFile(folder, sum, load)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	wantLoads := func(want int, when string) {
		t.Helper()
		if loads != want {
			t.Errorf("%s, it was written %d times, want %d", when, loads, want)
		}
	}

	p := open()
	wantWorks(t, p)
	wantWorks(t, open())
	wantLoads(1, "for the second engine")

	if err := os.Remove(p.path); err != nil {
		t.Fatal(err)
	}
	wantWorks(t, p)
	wantLoads(2, "after it was deleted")

	if err := os.RemoveAll(filepath.Dir(folder)); err != nil {
		t.Fatal(err)
	}
	wantWorks(t, p)
	wantLoads(3, "after its folder was deleted")
	wantPrivate(t, folder)

	// Afterwards it has the same rights as before, with which Windows does not
	// replace a file.
	if err := errors.Join(
		os.Chmod(p.path, 0o700), os.WriteFile(p.path, self[:1000], 0o700), os.Chmod(p.path, 0o500),
	); err != nil {
		t.Fatal(err)
	}
	wantWorks(t, open())
	wantLoads(4, "after it was damaged")

	if runtime.GOOS != "windows" {
		if err := os.Chmod(p.path, 0o600); err != nil {
			t.Fatal(err)
		}
		wantWorks(t, open())
		wantLoads(5, "after it was made unusable")
	}

	closeProgram(t, p)
	files, err := os.ReadDir(folder)
	if err != nil || len(files) != 1 {
		t.Errorf("the folder has %v, %v", files, err)
	}
}

func wantPrivate(t *testing.T, folder string) {
	t.Helper()
	info, err := os.Stat(folder)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("others can use the folder: %v", info.Mode())
	}
}

// temporaryFile returns a program in a private folder, and the folder with all
// of those. The program cannot be written while broken has an error.
func temporaryFile(t *testing.T, broken *error) (*Program, string) {
	t.Helper()
	all := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, all)
	}
	self := testbed.Self(t)
	p, err := FromFile("", sha256.Sum256(self), func() ([]byte, error) { return self, *broken })
	if err != nil {
		t.Fatal(err)
	}
	return p, all
}

// wantFolders fails the test unless the folder has just these.
func wantFolders(t *testing.T, all string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(all)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range entries {
		got = append(got, filepath.Join(all, entry.Name()))
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("there are %q, want %q", got, want)
	}
}

func TestTemporaryFile(t *testing.T) {
	var broken error
	p, all := temporaryFile(t, &broken)
	wantPrivate(t, p.temporary)
	wantWorks(t, p)
	wantFolders(t, all, p.temporary)
	closeProgram(t, p)
	wantFolders(t, all)
}

// Somebody else can take the name of a folder that is gone, so the program does
// not go back there.
func TestTemporaryFileThatIsGone(t *testing.T) {
	var broken error
	p, all := temporaryFile(t, &broken)
	old := p.temporary
	if err := errors.Join(os.RemoveAll(old), os.Mkdir(old, 0o700),
		os.WriteFile(filepath.Join(old, "other"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}

	broken = errors.New("broken")
	if _, err := p.Start(t.Context()); !errors.Is(err, broken) {
		t.Errorf("got %v", err)
	}
	wantFolders(t, all, old)

	broken = nil
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() { wantWorks(t, p) })
	}
	group.Wait()
	if p.temporary == old {
		t.Error("it uses the old name again")
	}
	wantPrivate(t, p.temporary)
	wantFolders(t, all, old, p.temporary)
	closeProgram(t, p)
	wantFolders(t, all, old)
}

func TestFileThatCannotBeWritten(t *testing.T) {
	broken := errors.New("broken")
	_, err := FromFile(t.TempDir(), [32]byte{}, func() ([]byte, error) { return nil, broken })
	if !errors.Is(err, broken) {
		t.Errorf("got %v", err)
	}
	occupied := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(occupied, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := FromFile(occupied, [32]byte{}, nil); err == nil {
		t.Error("a file was used as a folder")
	}
}

func TestProgramGetsNothing(t *testing.T) {
	t.Setenv("MEDIABOX_TEST_SECRET", "x")
	p, err := FromPath(testbed.Program(t, "look"))
	if err != nil {
		t.Fatal(err)
	}
	process := started(t, p)
	output, err := io.ReadAll(process)
	if code := process.Wait(); err != nil || code != 0 || len(output) != 0 {
		t.Errorf("it got %q, and ended with %d, %v", output, code, err)
	}
}

func TestKill(t *testing.T) {
	p, err := FromPath(testbed.Program(t, "mute"))
	if err != nil {
		t.Fatal(err)
	}
	process := started(t, p)
	time.AfterFunc(0, process.Kill)
	if n, err := process.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Errorf("a read returned %d, %v", n, err)
	}
	if code := process.Wait(); code == 0 {
		t.Error("the program ended well")
	}
	process.Kill()
}

// When the parent dies, nobody is left who could end the program.
func TestParentIsKilled(t *testing.T) {
	hostile := func(t *testing.T) string {
		path := filepath.Join(t.TempDir(), "hostile.exe")
		if err := os.WriteFile(path, testbed.HostileProgram(t), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	fake := func(t *testing.T) string { return testbed.Program(t, "script") }
	for _, test := range []struct {
		name    string
		program func(*testing.T) string
		size    int
		answer  string // to the first request, if the program shall make one
		reads   bool
	}{
		{"while the program waits", fake, 1, "", true},
		{"while the program computes", fake, 1, "l", true},
		{"while the hostile program waits", hostile, 17, "", true},
		{"while the hostile program computes", hostile, 1, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			parent := exec.Command(self)
			parent.Env = append(
				os.Environ(), "MEDIABOX_TEST_CHILD="+test.program(t), "MEDIABOX_TEST_SIZE="+strconv.Itoa(test.size),
				"MEDIABOX_TEST_ANSWER="+test.answer, "MEDIABOX_TEST_READS="+strconv.FormatBool(test.reads),
			)
			parent.Stderr = os.Stderr
			output, err := parent.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := parent.Start(); err != nil {
				t.Fatal(err)
			}
			line := make([]byte, 20)
			n, err := output.Read(line)
			pid, numberErr := strconv.Atoi(strings.TrimSpace(string(line[:n])))
			if err != nil || numberErr != nil {
				t.Fatalf("the parent said %q, %v", line[:n], err)
			}
			child, err := os.FindProcess(pid)
			if err != nil {
				t.Fatal(err)
			}
			if err := parent.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = parent.Wait() // says that it was killed
			if !ended(child) {
				t.Errorf("the program %d still runs", pid)
				_ = child.Kill()
			}
		})
	}
}

// beParent starts the program at path, brings it to where the test wants it,
// writes its number and then waits to be killed.
func beParent(path string) error {
	p, err := FromPath(path)
	if err != nil {
		return err
	}
	process, err := p.Start(context.Background())
	if err != nil {
		return err
	}
	size, err := strconv.ParseInt(os.Getenv("MEDIABOX_TEST_SIZE"), 10, 64)
	if err != nil {
		return err
	}
	start := wire.Start{
		Version: wire.Version, Job: wire.JobProbe, MaxPages: 4096, Size: size, ReadBytes: 1 << 20, Requests: 100,
	}
	if err := wire.WriteFrame(process, wire.KindStart, start.Encode()); err != nil {
		return err
	}
	want := []wire.Kind{wire.KindHello}
	if os.Getenv("MEDIABOX_TEST_READS") == "true" {
		want = append(want, wire.KindRead)
	}
	for _, kind := range want {
		header, err := wire.ReadHeader(process)
		if err != nil {
			return err
		}
		if header.Kind != kind {
			return fmt.Errorf("got frame %c, want %c", header.Kind, kind)
		}
		if _, err := io.CopyN(io.Discard, process, int64(header.Size)); err != nil {
			return err
		}
	}
	if answer := os.Getenv("MEDIABOX_TEST_ANSWER"); answer != "" {
		if err := wire.WriteFrame(process, wire.KindData, []byte(answer)); err != nil {
			return err
		}
	}
	fmt.Println(process.cmd.Process.Pid)
	_, err = process.Read(make([]byte, 1))
	return fmt.Errorf("the program went on: %w", err)
}

// ended waits for the end of a process that is not a child of this one.
func ended(p *os.Process) bool {
	const limit = 10 * time.Second
	if runtime.GOOS == "windows" {
		done := make(chan error, 1)
		go func() {
			_, err := p.Wait()
			done <- err
		}()
		select {
		case err := <-done:
			return err == nil
		case <-time.After(limit):
			return false
		}
	}
	// Unix only tells the parent, so this has to ask again and again.
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if p.Signal(syscall.Signal(0)) != nil {
			return true
		}
		// On Linux, a process that nobody has asked about yet has ended too.
		state, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", p.Pid))
		if err == nil && bytes.Contains(state, []byte(") Z ")) {
			return true
		}
	}
	return false
}
