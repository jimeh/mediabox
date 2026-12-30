package mediabox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jimeh/mediabox/internal/embedded"
	"github.com/jimeh/mediabox/internal/testbed"
	"github.com/jimeh/mediabox/internal/wire"
)

// damaged is a built file whose content is not that of the list.
type damaged struct{ listed file }

func (d damaged) Sum() ([32]byte, error) { return d.listed.Sum() }
func (damaged) Check() error             { return embedded.ErrDamaged }
func (damaged) Load() ([]byte, error)    { return nil, embedded.ErrDamaged }

func TestNew(t *testing.T) {
	guest, self, none := file(testbed.Guest), file(testbed.Self(t)), file(nil)
	broken := damaged{guest}
	// A program for no system.
	text := file("this is not a program")
	program := func(name string) Config { return Config{Program: testbed.Program(t, name)} }

	for _, test := range []struct {
		name     string
		config   Config
		files    builtFiles
		backend  Backend
		fallback bool
		reason   Reason
		text     string
	}{
		{"native", Config{}, builtFiles{guest, self}, Native, false, "", ""},
		{"a folder", Config{Backend: Native, ProgramDir: filepath.Join(t.TempDir(), "new")}, builtFiles{guest, self}, Native, false, "", ""},
		{"wazero", Config{Backend: Wazero}, builtFiles{guest, none}, Wazero, false, "", ""},
		{"no native program", Config{}, builtFiles{guest, none}, Wazero, true, "", ""},
		{"a native program that does not start", Config{}, builtFiles{guest, text}, Wazero, true, "", ""},
		{"the same without a fallback", Config{Backend: Native}, builtFiles{guest, text}, 0, false, ReasonStart, "cannot be started"},
		{"nothing works", Config{}, builtFiles{text, text}, 0, false, ReasonStart, "neither"},
		{"no files", Config{}, builtFiles{none, none}, 0, false, ReasonStart, "Config.Files has no built files"},
		{"a damaged program", Config{}, builtFiles{guest, damaged{self}}, 0, false, ReasonStart, "damaged"},
		{"a damaged module", Config{}, builtFiles{broken, self}, 0, false, ReasonStart, "damaged"},
		{"a damaged module with Native", Config{Backend: Native}, builtFiles{broken, self}, 0, false, ReasonStart, "damaged"},
		{"a damaged module with Wazero", Config{Backend: Wazero}, builtFiles{broken, none}, 0, false, ReasonStart, "damaged"},
		{"a damaged module and no program", Config{}, builtFiles{broken, none}, 0, false, ReasonStart, "damaged"},
		{"no module", Config{Backend: Native}, builtFiles{none, self}, 0, false, ReasonStart, "Config.Files has no built files"},
		{"a program made from another module", Config{}, builtFiles{file(testbed.WASI), self}, 0, false, ReasonProtocol, "another module"},
		{"a module that opens files", Config{Backend: Wazero}, builtFiles{file(testbed.WASI), none}, 0, false, ReasonStart, "wazero cannot start"},
		{"another program", program("other-module"), builtFiles{guest, self}, Native, false, "", ""},
		{"another program that crashes", program("crash"), builtFiles{guest, self}, 0, false, ReasonCrash, ""},
		{"another program of an old version", program("old"), builtFiles{guest, self}, 0, false, ReasonProtocol, "another version"},
		{"another program without address space", program("no-space"), builtFiles{guest, self}, 0, false, ReasonStart, "address space"},
		{"another program that is missing", Config{Program: filepath.Join(t.TempDir(), "missing")}, builtFiles{guest, self}, 0, false, ReasonStart, "cannot be started"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			e, err := newEngine(t.Context(), test.config, test.files)
			if test.reason != "" {
				var got *Error
				if !errors.As(err, &got) || got.Reason != test.reason || !strings.Contains(got.Error(), test.text) {
					t.Fatalf("got %v, want reason %q", err, test.reason)
				}
				return
			}
			if err != nil {
				t.Fatal(err, errors.Unwrap(err))
			}
			cleanUp(t, e)
			if e.Backend() != test.backend || (e.FallbackReason() != nil) != test.fallback {
				t.Errorf("got %v, fallback %v", e.Backend(), e.FallbackReason())
			}
			version := ffmpeg
			if test.backend == Native {
				version = testbed.FFmpeg // which the program says
			}
			if v := e.Version(); v.FFmpeg != version || len(v.ModuleSHA256) != 64 || v.Facts != factsVersion {
				t.Errorf("the version is %+v", v)
			}
		})
	}
}

// The files of the caller are checked before anything of them is used.
func TestConfigFiles(t *testing.T) {
	other := fstest.MapFS{embedded.ModulePath: {Data: []byte("of another version")}}
	for _, test := range []struct {
		name    string
		files   fs.FS
		backend Backend
		text    string
	}{
		{"none", nil, Auto, "Config.Files has no built files"},
		{"none with Native", nil, Native, "Config.Files has no built files"},
		{"none with Wazero", nil, Wazero, "Config.Files has no built files"},
		{"an empty folder", fstest.MapFS{}, Auto, "Config.Files has no built files"},
		{"of another version", other, Auto, "of another version"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := New(t.Context(), Config{Files: test.files, Backend: test.backend})
			var got *Error
			if !errors.As(err, &got) || got.Reason != ReasonStart || !strings.Contains(got.Error(), test.text) {
				t.Errorf("got %v", err)
			}
		})
	}
	// A program of the caller needs no files.
	e, err := New(t.Context(), Config{Program: testbed.Program(t, "script")})
	if err != nil {
		t.Fatal(err)
	}
	cleanUp(t, e)
}

// Only a program that cannot start on this system is a reason to use wazero.
func TestFallback(t *testing.T) {
	for _, test := range []struct {
		peer string
		want bool
	}{{"no-space", true}, {"crash", true}, {"old", false}} {
		config := Config{Program: testbed.Program(t, test.peer)}
		_, err := newEngine(t.Context(), config, builtFiles{})
		if got := unavailable(err); got != test.want {
			t.Errorf("%s: %v for %v", test.peer, got, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, backend := range []Backend{Auto, Native, Wazero} {
		_, err := newEngine(ctx, Config{Backend: backend}, builtFiles{file(testbed.Guest), file("no program")})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%v: got %v", backend, err)
		}
	}
}

func TestWrongArguments(t *testing.T) {
	e := pipedEngine(t, testbed.Serve) // starts with 8 pages
	source := scriptSource(oneStream)
	for name, test := range map[string]struct {
		source Source
		limits Limits
	}{
		"no function":         {Source{Size: 1}, Limits{}},
		"a negative size":     {FromReaderAt(bytes.NewReader(nil), -1), Limits{}},
		"a negative limit":    {source, Limits{Work: -1}},
		"too little memory":   {source, Limits{Memory: 8*wire.PageSize - 1}},
		"more memory than 1G": {source, Limits{Memory: 1<<30 + 1}},
	} {
		probe, report, err := e.Probe(t.Context(), test.source, ProbeOptions{Limits: test.limits})
		var of *Error
		if probe != nil || err == nil || errors.As(err, &of) || report.Reason != "" || report.Requests != 0 {
			t.Errorf("%s: got %v and %+v", name, err, report)
		}
	}
	_, report, err := e.Probe(t.Context(), source, ProbeOptions{Limits: Limits{Memory: 8 * wire.PageSize}})
	wantReason(t, "", report, err)
	for _, config := range []Config{{Backend: 7}, {Backend: Wazero, Program: "x"}} {
		if _, err := New(t.Context(), config); err == nil {
			t.Errorf("%+v is accepted", config)
		}
	}
}

// Close ends a run that waits for a storage function which does not return.
func TestClose(t *testing.T) {
	for _, name := range []string{"piped", "wazero"} {
		t.Run(name, func(t *testing.T) {
			var e *Engine
			if name == "piped" {
				e = pipedEngine(t, testbed.Serve)
			} else {
				e = newTestEngine(t, Config{Backend: Wazero}, builtFiles{module: file(testbed.Guest)})
			}
			reading, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			source := Source{Size: 1, ReadAt: func(context.Context, []byte, int64) (int, error) {
				close(reading)
				<-release
				return 0, io.EOF
			}}
			type result struct {
				report Report
				err    error
			}
			done := make(chan result, 1)
			go func() {
				_, report, err := e.Probe(context.Background(), source, ProbeOptions{})
				done <- result{report, err}
			}()
			<-reading
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-done:
				wantReason(t, ReasonClosed, got.report, got.err)
			case <-time.After(10 * time.Second):
				t.Fatal("the run did not end")
			}
			_, report, err := e.Probe(t.Context(), source, ProbeOptions{})
			wantReason(t, ReasonClosed, report, err)
			if err := e.Close(); err != nil {
				t.Errorf("the second Close: %v", err)
			}
		})
	}
}

// brokenRunner cannot be closed.
type brokenRunner struct {
	runner
	err error
}

func (b brokenRunner) close() error { return b.err }

// The system names the path in its errors.
func TestCloseThatFails(t *testing.T) {
	cause := &fs.PathError{Op: "unlinkat", Path: "/secret/path", Err: fs.ErrPermission}
	e := ready{runner: brokenRunner{err: cause}}.engine(nil)
	for range 2 {
		err := e.Close()
		var got *fs.PathError
		if !errors.Is(err, fs.ErrPermission) || !errors.As(err, &got) || got != cause {
			t.Errorf("%v does not wrap the cause", err)
		}
		if err != nil && err.Error() != "mediabox: what the engine used could not be removed" {
			t.Errorf("the text is %q", err)
		}
	}
}

// Runs that fail must not disturb others of the same engine.
func TestRunsAtTheSameTime(t *testing.T) {
	for _, e := range []*Engine{
		newTestEngine(t, Config{}, builtFiles{file(testbed.Guest), file(testbed.Self(t))}),
		newTestEngine(t, Config{Backend: Wazero}, builtFiles{module: file(testbed.Guest)}),
	} {
		t.Run(e.Backend().String(), func(t *testing.T) {
			scripts := []testbed.Script{oneStream, testbed.Script(nil).Trap(), testbed.Script(nil).Read(-1, 1)}
			reasons := []Reason{"", ReasonTrap, ReasonOutside}
			var group sync.WaitGroup
			for i := range 24 {
				group.Go(func() {
					_, report, err := e.Probe(context.Background(), scriptSource(scripts[i%3]), ProbeOptions{})
					if report.Reason != reasons[i%3] {
						t.Errorf("run %d ended with %v", i, err)
					}
				})
			}
			group.Wait()
		})
	}
}
