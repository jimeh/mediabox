package mediabox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"sync"
	"testing"

	"github.com/jimeh/mediabox/internal/embedded"
	"github.com/jimeh/mediabox/internal/testbed"
	"github.com/jimeh/mediabox/internal/wire"
)

func TestMain(m *testing.M) { testbed.Main(m) }

// file is a builtFile for tests. A nil file is missing.
type file []byte

func (f file) Sum() ([32]byte, error) { return sha256.Sum256(f), nil }

func (f file) Check() error {
	_, err := f.Load()
	return err
}

func (f file) Load() ([]byte, error) {
	if f == nil {
		return nil, embedded.ErrMissing
	}
	return f, nil
}

// piped is a native program that runs on a goroutine, so that it can be used
// with testing/synctest.
type piped struct {
	io.Reader
	io.Writer
	kill func()
	code chan int
}

func (p *piped) Kill()     { p.kill() }
func (p *piped) Wait() int { return <-p.code }

func startPiped(peer testbed.Peer) *piped {
	fromHost, toPeer := io.Pipe()
	fromPeer, toHost := io.Pipe()
	p := &piped{Reader: fromPeer, Writer: toPeer, code: make(chan int, 1)}
	p.kill = sync.OnceFunc(func() {
		for _, end := range []io.Closer{fromHost, toPeer, fromPeer, toHost} {
			if err := end.Close(); err != nil {
				panic(err)
			}
		}
	})
	go func() {
		code := peer(fromHost, toHost)
		// The system closes the pipes of a process that ends, but what it wrote
		// can still be read. Every write to an io.Pipe was read already.
		if err := errors.Join(toHost.Close(), fromHost.Close()); err != nil {
			panic(err)
		}
		p.code <- code
	}()
	return p
}

// pipedEngine returns an engine whose native programs are peer.
func pipedEngine(t testing.TB, peer testbed.Peer) *Engine {
	t.Helper()
	runner := &nativeRunner{
		start: func(context.Context) (process, error) { return startPiped(peer), nil },
		free:  func() error { return nil },
	}
	got, err := runner.check(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return cleanUp(t, got.engine(nil))
}

func cleanUp(t testing.TB, e *Engine) *Engine {
	t.Cleanup(func() {
		if err := e.Close(); err != nil {
			t.Error(err)
		}
	})
	return e
}

func newTestEngine(t testing.TB, config Config, files builtFiles) *Engine {
	t.Helper()
	e, err := newEngine(t.Context(), config, files)
	if err != nil {
		t.Fatalf("no engine: %v (%v)", err, errors.Unwrap(err))
	}
	return cleanUp(t, e)
}

func scriptSource(s testbed.Script) Source { return FromReaderAt(bytes.NewReader(s), int64(len(s))) }

// wantReason fails the test unless the run ended for this reason, and the report
// says the same.
func wantReason(t testing.TB, want Reason, report Report, err error) {
	t.Helper()
	var e *Error
	if want == "" {
		if err != nil {
			t.Fatalf("the run failed: %v", err)
		}
	} else if !errors.As(err, &e) {
		t.Fatalf("got the error %v, want reason %q", err, want)
	} else if e.Reason != want {
		t.Fatalf("got reason %q (%v), want %q", e.Reason, err, want)
	}
	if report.Reason != want {
		t.Errorf("the report has reason %q, want %q", report.Reason, want)
	}
}

// oneStream is a healthy result.
var oneStream = testbed.Script(nil).
	Record(wire.RecordFile, `{"format":"wav","duration_us":1500000,"duration_from":"container","streams":1,"chapters":0}`).
	Record(wire.RecordStream, `{"index":0,"kind":"audio","codec":"pcm_s16le","audio":{"sample_rate":48000,"channels":2}}`)
