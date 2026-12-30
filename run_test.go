package mediabox

import (
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jimeh/mediabox/internal/testbed"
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
		"123456789": 0, "t s": 0, "é": 0, "..ts": 0,
	} {
		if got := (Source{Extension: text}).extension(); got != want {
			t.Errorf("%q is %#x, want %#x", text, got, want)
		}
	}
}
