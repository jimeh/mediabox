// Package native unpacks and starts the native program. It is the only package
// that may open files and start processes.
package native

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// Program is a program that can be started many times, also at the same time.
type Program struct {
	// image keeps a program in memory that has no file.
	image *os.File
	// file says how to write the program. It is nil if the file is not ours.
	file *file

	// mu guards the fields below, and is held while a missing file is written.
	mu   sync.Mutex
	path string
	// temporary is a folder to remove at the end, if there is one.
	temporary string
}

// file is what a file has to be.
type file struct {
	dir  string // or empty for a private temporary one
	sum  [sha256.Size]byte
	load func() ([]byte, error)
}

// FromPath returns a program that somebody else put at path.
func FromPath(path string) (*Program, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	return &Program{path: path}, nil
}

// FromFile keeps the program as a file in dir, named by its checksum, and uses a
// file that is already there if it has the right content. Without a dir it makes
// a private temporary one. It calls load whenever it has to write the file.
func FromFile(dir string, sum [sha256.Size]byte, load func() ([]byte, error)) (*Program, error) {
	if dir != "" {
		var err error
		if dir, err = filepath.Abs(dir); err != nil {
			return nil, err
		}
	}
	p := &Program{file: &file{dir: dir, sum: sum, load: load}}
	if dir != "" {
		p.path = p.file.in(dir)
		if matches(p.path, sum) {
			return p, nil
		}
	}
	if err := p.write(); err != nil {
		return nil, err
	}
	return p, nil
}

// in returns the path of the file in a folder.
func (f *file) in(dir string) string {
	path := filepath.Join(dir, "mediabox-"+hex.EncodeToString(f.sum[:]))
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	return path
}

// write writes the file, and makes its folder if that is missing. Without a
// folder of the caller, it always takes a new one: in a folder that others can
// write to, somebody else may have made one with the name of ours since it is
// gone.
func (p *Program) write() error {
	dir := p.file.dir
	var err error
	if dir == "" {
		dir, err = os.MkdirTemp("", "mediabox-")
	} else {
		err = os.MkdirAll(dir, 0o700)
	}
	if err != nil {
		return err
	}
	path := p.file.in(dir)
	data, err := p.file.load()
	if err == nil {
		err = replace(path, p.file.sum, data)
	}
	if p.file.dir != "" {
		return err
	}
	if err != nil {
		return errors.Join(err, os.RemoveAll(dir))
	}
	if p.temporary != "" {
		// It is empty if it is still ours, and otherwise it stays.
		_ = os.Remove(p.temporary)
	}
	p.path, p.temporary = path, dir
	return nil
}

// restore writes the file again if the one at path, which could not be started,
// is gone and nobody else has done it since.
func (p *Program) restore(path string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.path != path {
		return nil
	}
	if p.file.dir != "" {
		// Another engine with the same folder may have written it.
		if _, err := os.Stat(path); err == nil {
			return nil
		}
	}
	return p.write()
}

// where returns the path of the program.
func (p *Program) where() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.path
}

// matches says if path is a file with this content that can be started.
func matches(path string, sum [sha256.Size]byte) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o100 == 0 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	return errors.Join(err, f.Close()) == nil && [sha256.Size]byte(h.Sum(nil)) == sum
}

// replace writes the file under another name first, so that nobody can start a
// part of it.
func replace(path string, sum [sha256.Size]byte, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "new-*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Chmod(f.Name(), 0o500)
	}
	if err == nil {
		if runtime.GOOS == "windows" {
			// Windows does not replace a file that is read-only, as Chmod has made
			// the last one. There may be none, and Rename says what is wrong.
			_ = os.Chmod(path, 0o600)
		}
		err = os.Rename(f.Name(), path)
	}
	if err == nil {
		return nil
	}
	err = errors.Join(err, os.Remove(f.Name()))
	// Windows does not replace a program that runs. Then another process has
	// just written the same one.
	if matches(path, sum) {
		return nil
	}
	return err
}

// busyTries limits how often a program is started that is "busy", which takes
// up to a second in all.
const busyTries = 10

// Start starts a process. It has no environment, no arguments and no open files
// but its pipes. On Windows it still gets SYSTEMROOT, which Go adds, and on arm64
// PROCESSOR_ARCHITECTURE, which Windows adds.
func (p *Program) Start(ctx context.Context) (*Process, error) {
	wait := 2 * time.Millisecond
	restored := false
	for try := 1; ; try++ {
		path := p.where()
		process, err := p.start(path)
		switch {
		case err == nil:
			return process, nil
		case errors.Is(err, fs.ErrNotExist) && p.file != nil && !restored:
			restored = true
			if err := p.restore(path); err != nil {
				return nil, err
			}
		// A process that another goroutine starts at the same time can hold the
		// new file open for writing until it has become its own program.
		case errors.Is(err, errBusy) && try < busyTries:
			timer := time.NewTimer(wait)
			wait *= 2
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			}
		default:
			return nil, err
		}
	}
}

func (p *Program) start(path string) (*Process, error) {
	cmd := &exec.Cmd{
		Path:        path,
		Args:        []string{"mediabox"},
		Env:         []string{},
		SysProcAttr: attributes(),
	}
	if runtime.GOOS != "windows" {
		cmd.Dir = "/"
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		// Start returns this error, and closes both ends of the first pipe.
		cmd.Err = err
		return nil, cmd.Start()
	}
	// Start closes the pipes if it fails.
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	runtime.KeepAlive(p.image)
	return &Process{cmd: cmd, in: in, out: out}, nil
}

// Close removes what the program needed. No process of it may run any more.
func (p *Program) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var err error
	if p.image != nil {
		err = p.image.Close()
	}
	if p.temporary != "" {
		err = errors.Join(err, os.RemoveAll(p.temporary))
	}
	return err
}

// Process is a running program. Read and Write are its standard output and
// input.
type Process struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out io.ReadCloser
}

// Read reads what the process writes.
func (p *Process) Read(b []byte) (int, error) { return p.out.Read(b) }

// Write writes what the process reads.
func (p *Process) Write(b []byte) (int, error) { return p.in.Write(b) }

// Kill ends the process and every Read and Write. It can be called at any time.
func (p *Process) Kill() {
	// The errors only say that the process or the pipe has ended already.
	_ = p.cmd.Process.Kill()
	_ = p.in.Close()
	_ = p.out.Close()
}

// Wait waits for the end of the process and returns its exit code, or -1 if it
// did not exit by itself. No Read may be active. It must be called once.
func (p *Process) Wait() int {
	// The exit code says the same as the error.
	_ = p.cmd.Wait()
	return p.cmd.ProcessState.ExitCode()
}
