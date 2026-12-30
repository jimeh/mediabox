package mediabox

import (
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jimeh/mediabox/internal/testbed"
	"github.com/jimeh/mediabox/internal/wire"
)

// A storage function that does not return must not keep the run, and its late
// result must not get anywhere.
func TestStorageThatHangs(t *testing.T) {
	deadline := func(ctx context.Context) (context.Context, context.CancelFunc) {
		return context.WithTimeout(ctx, time.Minute)
	}
	canceled := func(ctx context.Context) (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(ctx)
		time.AfterFunc(time.Minute, cancel)
		return ctx, cancel
	}
	for _, test := range []struct {
		name    string
		context func(context.Context) (context.Context, context.CancelFunc)
		limits  Limits
		reason  Reason
		cause   error
	}{
		{"until the total time is over", nil, Limits{Total: time.Minute}, ReasonTime, nil},
		{"until the deadline of the caller", deadline, Limits{}, ReasonTime, context.DeadlineExceeded},
		{"until the caller cancels", canceled, Limits{}, ReasonCanceled, context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				if test.context != nil {
					var cancel context.CancelFunc
					ctx, cancel = test.context(ctx)
					defer cancel()
				}
				release, returned := make(chan struct{}), make(chan struct{})
				contexts := make(chan context.Context, 1)
				source := Source{Size: 10, ReadAt: func(ctx context.Context, p []byte, _ int64) (int, error) {
					contexts <- ctx
					<-release
					clear(p)
					close(returned)
					return len(p), nil
				}}
				_, report, err := pipedEngine(t, testbed.Serve).Probe(ctx, source, ProbeOptions{Limits: test.limits})
				wantReason(t, test.reason, report, err)
				if test.cause != nil && !errors.Is(err, test.cause) {
					t.Errorf("%v does not wrap %v", err, test.cause)
				}
				if report.Total != time.Minute || report.Storage != time.Minute || report.Work != 0 {
					t.Errorf("total %v, storage %v, work %v", report.Total, report.Storage, report.Work)
				}
				if (<-contexts).Err() == nil {
					t.Error("the context of the read has not ended")
				}
				close(release)
				<-returned
			})
		})
	}
}

// Waiting for the storage is not work, and work is not waiting.
func TestWorkIsNotWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		script := testbed.Script(nil).Read(0, 1).Read(0, 1).Loop()
		source := scriptSource(script)
		read := source.ReadAt
		source.ReadAt = func(ctx context.Context, p []byte, off int64) (int, error) {
			time.Sleep(40 * time.Second)
			return read(ctx, p, off)
		}
		_, report, err := pipedEngine(t, testbed.Serve).Probe(t.Context(), source, ProbeOptions{})
		wantReason(t, ReasonWork, report, err)
		if report.Storage != 2*time.Minute || report.Work != 30*time.Second || report.Total != 150*time.Second {
			t.Errorf("total %v, storage %v, work %v", report.Total, report.Storage, report.Work)
		}
		if report.PeakMemory != -1 {
			t.Errorf("a killed program has a peak of %d", report.PeakMemory)
		}
	})
}

func TestStorageThatFails(t *testing.T) {
	broken := errors.New("disk /secret/path is on fire")
	for _, test := range []struct {
		name  string
		read  func(p []byte) (int, error)
		cause error
	}{
		{"an error", func([]byte) (int, error) { return 0, broken }, broken},
		{"an error with all bytes", func(p []byte) (int, error) { return len(p), broken }, broken},
		{"a short read", func(p []byte) (int, error) { return len(p) - 1, nil }, io.ErrUnexpectedEOF},
		{"an early end", func(p []byte) (int, error) { return len(p) - 1, io.EOF }, io.ErrUnexpectedEOF},
		{"too many bytes", func(p []byte) (int, error) { return len(p) + 1, nil }, nil},
		{"a negative count", func([]byte) (int, error) { return -1, nil }, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := Source{Size: 10, ReadAt: func(_ context.Context, p []byte, _ int64) (int, error) { return test.read(p) }}
			_, report, err := pipedEngine(t, testbed.Serve).Probe(t.Context(), source, ProbeOptions{})
			wantReason(t, ReasonStorage, report, err)
			if test.cause != nil && !errors.Is(err, test.cause) {
				t.Errorf("%v does not wrap %v", err, test.cause)
			}
			if text := err.Error(); text != "mediabox: the file could not be read" &&
				text != "mediabox: the file could not be read: it is shorter than its size" &&
				text != "mediabox: the file could not be read: it returned an impossible count" {
				t.Errorf("the text is %q", text)
			}
		})
	}
}

// The storage often sees the end of the caller's context before the run does.
func TestStorageThatReturnsTheContextError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	source := Source{Size: 10, ReadAt: func(context.Context, []byte, int64) (int, error) {
		cancel()
		return 0, ctx.Err()
	}}
	_, report, err := pipedEngine(t, testbed.Serve).Probe(ctx, source, ProbeOptions{})
	wantReason(t, ReasonCanceled, report, err)
}

// lateContext is a context whose end nobody is told, like one whose callbacks
// have not run yet.
type lateContext struct{ context.Context }

func (lateContext) AfterFunc(func()) func() bool { return func() bool { return true } }

// Value hides the context inside, which the package context would use directly.
func (lateContext) Value(any) any { return nil }

// A run that is over does not go on after a read, and does not end well, also if
// no callback or timer has ended it yet.
func TestEndThatNobodyWasTold(t *testing.T) {
	type state struct {
		run    *run
		cancel context.CancelFunc
	}
	for _, test := range []struct {
		name   string
		limits Limits
		end    func(state)
		reason Reason
		cause  error
	}{
		{"canceled", DefaultLimits(), func(s state) { s.cancel() }, ReasonCanceled, context.Canceled},
		{"the total time", Limits{Total: time.Second, Work: time.Hour}, func(state) { time.Sleep(time.Second) }, ReasonTime, nil},
		// Only work counts here, so it is over before or after a read.
		{"the time for work", Limits{Total: time.Hour, Work: time.Second}, func(state) { time.Sleep(time.Second) }, ReasonWork, nil},
	} {
		begin := func(t *testing.T, during func(state)) state {
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			limits := test.limits
			limits.Requests, limits.ReadBytes = 10, 10
			records := newRecords(wire.JobPackets, false)
			s := state{cancel: cancel}
			source := Source{Size: 1, ReadAt: func(_ context.Context, p []byte, _ int64) (int, error) {
				during(s)
				return len(p), nil
			}}
			s.run = newRun(lateContext{ctx}, source, limits, records, nil)
			s.run.totalTimer.Stop()
			s.run.workTimer.Stop()
			return s
		}
		want := func(t *testing.T, s state) {
			t.Helper()
			var report Report
			s.run.fill(&report)
			err := s.run.over()
			wantReason(t, test.reason, report, err)
			if test.cause != nil && !errors.Is(err, test.cause) {
				t.Errorf("%v does not wrap %v", err, test.cause)
			}
		}
		t.Run(test.name+" before a read", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := begin(t, func(state) { t.Error("it read") })
				test.end(s)
				if data, err := s.run.read(0, 1); err == nil {
					t.Errorf("the read returned %q", data)
				}
				want(t, s)
			})
		})
		if test.reason != ReasonWork {
			t.Run(test.name+" during a read", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s := begin(t, test.end)
					if data, err := s.run.read(0, 1); err == nil {
						t.Errorf("the read returned %q", data)
					}
					want(t, s)
				})
			})
		}
		t.Run(test.name+" before the end", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := begin(t, nil)
				test.end(s)
				s.run.finish(outcome{})
				want(t, s)
			})
		})
	}
}

func TestFullReadWithEOF(t *testing.T) {
	source := scriptSource(oneStream)
	source.ReadAt = func(_ context.Context, p []byte, off int64) (int, error) {
		return copy(p, oneStream[off:]), io.EOF
	}
	_, report, err := pipedEngine(t, testbed.Serve).Probe(t.Context(), source, ProbeOptions{})
	wantReason(t, "", report, err)
}

func TestExtension(t *testing.T) {
	for text, want := range map[string]uint64{
		"": 0, "ts": 0x7374, ".TS": 0x7374, "mp4": 0x34706d, "12345678": 0x3837363534333231,
		"123456789": 0, "t s": 0, "é": 0, "..ts": 0, "mP4": 0x34706d,
		// The small letters of these two are "k" and "i" with a dot.
		"m\u212av": 0, "\u212a": 0, "av\u0130": 0,
	} {
		if got := (Source{Extension: text}).extension(); got != want {
			t.Errorf("%q is %#x, want %#x", text, got, want)
		}
	}
}
