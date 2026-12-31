// Package testbed has what the tests of several packages need: two small
// modules, a native program that does the same, and the built files. Only tests
// use it, and it may open files and start processes for them.
package testbed

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/jimeh/mediabox/internal/wire"
)

// Guest is a module that does what the offered file says, which is a Script.
//
//go:embed guest.wasm
var Guest []byte

// WASI is a module with an import that no guest may have.
//
//go:embed wasi.wasm
var WASI []byte

// Script is a list of commands for Guest and for Serve. Each method returns the
// list with one more. At the end of the list, the job is done without an error.
type Script []byte

// add copies the list, so that several lists can have the same start.
func (s Script) add(b ...byte) Script { return append(s[:len(s):len(s)], b...) }

// Record writes a record.
func (s Script) Record(kind wire.RecordKind, data string) Script {
	return s.text('o', byte(kind), data)
}

// Parameters writes a record with the first bytes of the parameters of the job.
// Those that the job does not have are 0.
func (s Script) Parameters(kind wire.RecordKind, length uint32) Script {
	return binary.LittleEndian.AppendUint32(s.add('p', byte(kind)), length)
}

// Warn writes a warning.
func (s Script) Warn(level uint8, component, template string) Script {
	return s.text('w', level, component+"\x00"+template)
}

func (s Script) text(command, first byte, data string) Script {
	return append(binary.LittleEndian.AppendUint32(s.add(command, first), uint32(len(data))), data...)
}

// Read asks for a part of the file and ignores it.
func (s Script) Read(offset int64, length uint32) Script {
	return append(s.add('r'), wire.Read{Offset: offset, Length: length}.Encode()...)
}

// Again goes back to the first command, for ever.
func (s Script) Again() Script { return s.add('a') }

// Grow takes memory until the host refuses it.
func (s Script) Grow() Script { return s.add('g') }

// Code ends the job with a code.
func (s Script) Code(code int32) Script {
	return binary.LittleEndian.AppendUint32(s.add('c'), uint32(code))
}

// Loop computes for ever.
func (s Script) Loop() Script { return s.add('l') }

// Depth calls itself for ever.
func (s Script) Depth() Script { return s.add('d') }

// Trap runs an instruction that is not allowed.
func (s Script) Trap() Script { return s.add('t') }

// ReadOutside asks for bytes at an address that the module does not have.
func (s Script) ReadOutside() Script { return s.add('R') }

// RecordOutside writes a record from an address that the module does not have.
func (s Script) RecordOutside() Script { return s.add('O') }

// WarnOutside writes a warning from an address that the module does not have.
func (s Script) WarnOutside() Script { return s.add('W') }

// Peer is a native program. It returns its exit code.
type Peer func(in io.Reader, out io.Writer) int

// peers are the programs that Program can make.
var peers = map[string]Peer{
	"script": Serve,
	// Ends before it said anything.
	"crash": func(io.Reader, io.Writer) int { return 7 },
	// Only waits.
	"mute": func(in io.Reader, _ io.Writer) int {
		if _, err := io.Copy(io.Discard, in); err != nil {
			return 4
		}
		return 3
	},
	"old": func(in io.Reader, out io.Writer) int {
		return Greet(in, out, wire.Hello{Version: wire.Version + 1})
	},
	"no-space": func(in io.Reader, out io.Writer) int {
		return Greet(in, out, wire.Hello{Version: wire.Version, Status: wire.StatusNoAddressSpace})
	},
	// Says what it got from its parent.
	"look": func(_ io.Reader, out io.Writer) int {
		return look(out)
	},
	"other-module": func(in io.Reader, out io.Writer) int {
		return Greet(in, out, wire.Hello{Version: wire.Version, InitialPages: 1, FFmpeg: FFmpeg})
	},
}

// Main runs the tests of a package, or is the native program if the test binary
// was started as that.
func Main(m *testing.M) {
	if os.Args[0] != "mediabox" {
		os.Exit(m.Run())
	}
	peer := Serve
	if path, err := os.Executable(); err == nil {
		name, _, _ := strings.Cut(filepath.Base(path), ".")
		if named, ok := peers[strings.TrimPrefix(name, "fake-")]; ok {
			peer = named
		}
	}
	// With the race detector, os.Exit would wait for a second.
	syscall.Exit(peer(os.Stdin, os.Stdout))
}

// look writes a line for each argument, variable and open file of the process,
// except for its pipes and what the Go runtime has opened.
func look(out io.Writer) int {
	var seen []string
	for _, argument := range os.Args[1:] {
		seen = append(seen, "argument "+argument)
	}
	for _, variable := range os.Environ() {
		// Windows needs the first one, so Go gives it to every process. Windows
		// itself adds the second one on arm64.
		name, _, _ := strings.Cut(variable, "=")
		if runtime.GOOS == "windows" && (name == "SYSTEMROOT" || name == "PROCESSOR_ARCHITECTURE") {
			continue
		}
		seen = append(seen, "variable "+variable)
	}
	files, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		files = nil // not Linux
	}
	for _, file := range files {
		// The folder itself is closed by now.
		target, err := os.Readlink("/proc/self/fd/" + file.Name())
		if err == nil && file.Name() > "2" &&
			!strings.HasPrefix(target, "anon_inode:") && !strings.HasPrefix(target, "/sys/fs/cgroup/") {
			seen = append(seen, "file "+target)
		}
	}
	if _, err := io.WriteString(out, strings.Join(seen, "\n")); err != nil {
		return 3
	}
	return 0
}

// Program returns the path of a native program: "script" does what the offered
// file says, "look" says what it got from its parent, and "crash", "mute",
// "old", "no-space" and "other-module" do not get to the file. The package of
// the test must use Main.
func Program(t testing.TB, name string) string {
	t.Helper()
	if _, ok := peers[name]; !ok {
		t.Fatalf("no program %q", name)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "fake-"+name)
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	if os.Link(self, path) != nil {
		if err := os.WriteFile(path, Self(t), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// Self returns the content of the test binary, which is a native program that
// runs a Script.
func Self(t testing.TB) []byte {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// Greet answers the first frame with a hello and ends.
func Greet(in io.Reader, out io.Writer, hello wire.Hello) int {
	if _, err := next(in, wire.KindStart); err != nil {
		return 3
	}
	if wire.WriteFrame(out, wire.KindHello, hello.Encode()) != nil ||
		wire.WriteFrame(out, wire.KindEnd, wire.End{}.Encode()) != nil {
		return 3
	}
	return 0
}

// next reads a frame of one kind.
func next(in io.Reader, kind wire.Kind) ([]byte, error) {
	header, err := wire.ReadHeader(in)
	if err != nil {
		return nil, err
	}
	if header.Kind != kind {
		return nil, wire.ErrInvalid
	}
	payload := make([]byte, header.Size)
	_, err = io.ReadFull(in, payload)
	return payload, err
}

// FFmpeg is the version that Serve names. No module has it.
const FFmpeg = "1.2.3"

// guestPages is the memory that Guest starts with.
const guestPages = 8

// errGone means that the parent has closed the pipes.
type errGone struct{}

func (errGone) Error() string { return "the parent is gone" }

// Serve is a native program that does what Guest does. It never computes for
// ever, but waits instead.
func Serve(in io.Reader, out io.Writer) int {
	payload, err := next(in, wire.KindStart)
	if err != nil {
		return 3
	}
	start, err := wire.DecodeStart(payload)
	if err != nil || start.Version != wire.Version {
		return 4
	}
	hello := wire.Hello{
		Version: wire.Version, InitialPages: guestPages, Module: sha256.Sum256(Guest), FFmpeg: FFmpeg,
	}
	if wire.WriteFrame(out, wire.KindHello, hello.Encode()) != nil {
		return 3
	}
	s := served{out: out, start: start, end: wire.End{PeakPages: guestPages}, answers: make(chan []byte)}
	if start.Job != wire.JobCheck {
		done := make(chan struct{})
		defer close(done)
		go func() {
			defer close(s.answers)
			for {
				data, err := next(in, wire.KindData)
				if err != nil {
					return
				}
				select {
				case s.answers <- data:
				case <-done:
					return
				}
			}
		}()
		if s.run() != nil {
			return 3
		}
	}
	if wire.WriteFrame(out, wire.KindEnd, s.end.Encode()) != nil {
		return 3
	}
	return 0
}

// served is a job of Serve.
type served struct {
	out     io.Writer
	start   wire.Start
	end     wire.End
	answers chan []byte // closed when the parent is gone
}

func (s *served) read(offset int64, length uint32) ([]byte, error) {
	err := wire.WriteFrame(s.out, wire.KindRead, wire.Read{Offset: offset, Length: length}.Encode())
	if err != nil {
		return nil, err
	}
	data, ok := <-s.answers
	if !ok {
		return nil, errGone{}
	}
	return data, nil
}

func (s *served) run() error {
	var script []byte
	for int64(len(script)) < s.start.Size {
		data, err := s.read(int64(len(script)), uint32(min(s.start.Size-int64(len(script)), 1<<16)))
		if err != nil {
			return err
		}
		script = append(script, data...)
	}
	for at := 0; at < len(script); {
		command, rest := script[at], script[at+1:]
		at++
		switch command {
		case 'o', 'w':
			size := int(binary.LittleEndian.Uint32(rest[1:]))
			at += 5 + size
			kind := wire.KindRecord
			if command == 'w' {
				kind = wire.KindWarn
			}
			text := append([]byte{rest[0]}, rest[5:5+size]...)
			if err := wire.WriteFrame(s.out, kind, text); err != nil {
				return err
			}
		case 'p':
			parameters := []byte{rest[0]}
			for _, p := range s.start.Parameters {
				parameters = binary.LittleEndian.AppendUint64(parameters, uint64(p))
			}
			parameters = append(parameters, make([]byte, 8*wire.MaxParameters)...)
			record := parameters[:1+binary.LittleEndian.Uint32(rest[1:])]
			if err := wire.WriteFrame(s.out, wire.KindRecord, record); err != nil {
				return err
			}
			at += 5
		case 'r':
			read, err := wire.DecodeRead(rest[:12])
			if err != nil {
				return err
			}
			if _, err := s.read(read.Offset, read.Length); err != nil {
				return err
			}
			at += 12
		case 'a':
			at = 0
		case 'g':
			s.end.PeakPages += (s.start.MaxPages - s.end.PeakPages) / 16 * 16
			s.end.GrowthRefused = true
		case 'c':
			s.end.Code = int32(binary.LittleEndian.Uint32(rest))
			return nil
		case 'l':
			<-s.answers
			return errGone{}
		case 'd':
			s.end.Trap = wire.TrapDepth
			return nil
		case 'O', 'R', 'W':
			s.end.Trap = wire.TrapMemory
			return nil
		default:
			s.end.Trap = wire.TrapOther
			return nil
		}
	}
	return nil
}

// HostileModule returns the built module that breaks every rule. It skips the
// test if it is not built.
func HostileModule(t testing.TB) []byte {
	t.Helper()
	return hostile(t, "module/mediabox.wasm.gz")
}

// HostileProgram returns the native program made of HostileModule. It skips the
// test if that is not built.
func HostileProgram(t testing.TB) []byte {
	t.Helper()
	name := runtime.GOOS + "_" + runtime.GOARCH + "/mediabox"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return hostile(t, name+".gz")
}

// BuiltFiles returns what mediabox.Config.Files needs, as the build wrote it. It
// skips the test if the module is not built. A program can still be missing.
func BuiltFiles(t testing.TB) fs.FS {
	t.Helper()
	files := os.DirFS(filepath.Join(root(t), "internal", "embedded", "files"))
	if _, err := fs.Stat(files, "module/mediabox.wasm.gz"); errors.Is(err, fs.ErrNotExist) {
		Unbuilt(t, "the module")
	} else if err != nil {
		t.Fatal(err)
	}
	return files
}

// root returns the root of the repository.
func root(t testing.TB) string {
	t.Helper()
	folder, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(folder, "go.mod")); err == nil {
			return folder
		}
		if filepath.Dir(folder) == folder {
			t.Fatal("the root of the repository was not found")
		}
		folder = filepath.Dir(folder)
	}
}

func hostile(t testing.TB, name string) []byte {
	t.Helper()
	packed, err := os.ReadFile(filepath.Join(root(t), "internal", "hostile", "files", filepath.FromSlash(name)))
	if err != nil {
		Unbuilt(t, "the hostile module")
	}
	unpacker, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(unpacker)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// Unbuilt skips a test that needs built files, or fails it if the variable
// MEDIABOX_REQUIRE_BUILT is 1.
func Unbuilt(t testing.TB, what string) {
	t.Helper()
	if os.Getenv("MEDIABOX_REQUIRE_BUILT") == "1" {
		t.Fatalf("%s is not built, run: mise run build", what)
	}
	t.Skipf("%s is not built, run: mise run build", what)
}
