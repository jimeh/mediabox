package testmedia

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jimeh/mediabox"
)

// A hostile file ends within its limits, and does not disturb others in the same
// engine.
func TestHostileFiles(t *testing.T) {
	files := media(t, "hostile")
	healthy := read(t, find(t, "files", "chapter-listed-late.mkv").path)
	limits := mediabox.Limits{Work: 10 * time.Second}
	for _, m := range files {
		for _, backend := range backends {
			t.Run(strings.TrimSuffix(m.name, filepath.Ext(m.name))+"/"+backend.String(), func(t *testing.T) {
				t.Parallel()
				e := engine(t, backend)
				beside, stop := context.WithCancel(t.Context())
				done := make(chan int)
				// Each run waits in its first read until the other one is there, too.
				hostileReads, healthyReads := newMeeting(), newMeeting()
				go func() {
					runs := 0
					defer func() { done <- runs }()
					defer healthyReads.arrive()
					for beside.Err() == nil {
						source := mediabox.FromReaderAt(strings.NewReader(healthy), int64(len(healthy)))
						source.Extension = ".mkv"
						if _, report, err := e.Probe(t.Context(), meet(source, healthyReads, hostileReads), mediabox.ProbeOptions{}); err != nil {
							t.Errorf("the healthy file failed: %v %+v", err, report)
						}
						runs++
						select {
						case <-time.After(20 * time.Millisecond): // leaves the processors to the other one
						case <-beside.Done():
						}
					}
				}()
				start := time.Now()
				_, report, err := e.Probe(t.Context(), meet(m.open(t), hostileReads, healthyReads), mediabox.ProbeOptions{Limits: limits, Tags: true, CodecHeaders: true})
				took := time.Since(start)
				hostileReads.arrive() // if it did not read at all
				stop()
				runs := <-done
				t.Logf("%s: %q after %v, %v work, %d MiB of memory, %d MiB in %d requests, %d healthy runs", m.name, report.Reason,
					took.Round(time.Millisecond), report.Work.Round(time.Millisecond), report.PeakMemory>>20,
					report.ReadBytes>>20, report.Requests, runs)
				if !acceptable(report.Reason) {
					t.Errorf("it ended with %v", err)
				}
				if exceeded(report, took) {
					t.Errorf("a limit was exceeded: it took %v, %+v", took, report)
				}
			})
		}
	}
}

// The same files, when only their key frames are asked for. The other limits are those
// that a caller has.
func TestHostileFilesKeyFrames(t *testing.T) {
	files := media(t, "hostile")
	for _, m := range files {
		for _, backend := range backends {
			t.Run(strings.TrimSuffix(m.name, filepath.Ext(m.name))+"/"+backend.String(), func(t *testing.T) {
				t.Parallel()
				options := mediabox.KeyFrameOptions{Limits: mediabox.Limits{Work: 10 * time.Second}}
				e := engine(t, backend)
				start := time.Now()
				_, report, err := e.KeyFrames(t.Context(), m.open(t), options)
				took := time.Since(start)
				t.Logf("%s: %q after %v, %v work, %d MiB of memory, %d MiB in %d requests", m.name, report.Reason,
					took.Round(time.Millisecond), report.Work.Round(time.Millisecond), report.PeakMemory>>20,
					report.ReadBytes>>20, report.Requests)
				if !acceptable(report.Reason) {
					t.Errorf("it ended with %v", err)
				}
				if exceeded(report, took) {
					t.Errorf("a limit was exceeded: it took %v, %+v", took, report)
				}
			})
		}
	}
}

// meeting is a place where a run arrives once.
type meeting struct {
	arrive  func()
	arrived chan struct{}
}

func newMeeting() meeting {
	arrived := make(chan struct{})
	return meeting{arrive: sync.OnceFunc(func() { close(arrived) }), arrived: arrived}
}

// meet returns a source whose reads arrive at one meeting, and then wait until
// somebody has arrived at the other one.
func meet(source mediabox.Source, here, there meeting) mediabox.Source {
	readAt := source.ReadAt
	source.ReadAt = func(ctx context.Context, b []byte, offset int64) (int, error) {
		here.arrive()
		select {
		case <-there.arrived:
			return readAt(ctx, b, offset)
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	return source
}

// acceptable says if a file may end a run for this reason.
func acceptable(reason mediabox.Reason) bool {
	switch reason {
	case "", mediabox.ReasonInvalid, mediabox.ReasonNoStream, mediabox.ReasonUnsupported, mediabox.ReasonFailed,
		mediabox.ReasonMemory, mediabox.ReasonBytes, mediabox.ReasonRequests, mediabox.ReasonOutput,
		mediabox.ReasonWork, mediabox.ReasonTime:
		return true
	case mediabox.ReasonTrap, mediabox.ReasonCrash, mediabox.ReasonProtocol, mediabox.ReasonOutside,
		mediabox.ReasonStart, mediabox.ReasonStorage, mediabox.ReasonWriter, mediabox.ReasonCanceled, mediabox.ReasonClosed:
	}
	return false
}

// exceeded says if a run took more than its limits allow. A run ends a little
// after its time is over, and the machine can be busy. took is only the time of this run.
func exceeded(r mediabox.Report, took time.Duration) bool {
	const late = 2 * time.Second
	return r.PeakMemory > r.Limits.Memory || r.ReadBytes > r.Limits.ReadBytes || r.Requests > r.Limits.Requests ||
		r.OutputBytes > r.Limits.Output || r.Work > r.Limits.Work+late || took > r.Limits.Total+late ||
		took-r.Storage-r.Writing > r.Limits.Work+late
}
