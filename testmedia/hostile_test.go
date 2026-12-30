package testmedia

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jimeh/mediabox"
)

// A hostile file ends within its limits, and does not disturb others in the same
// engine.
func TestHostileFiles(t *testing.T) {
	files := media(t, "hostile")
	healthy := medium{name: "healthy", path: filepath.Join(filepath.Dir(files[0].path), "..", "files", "chapter-listed-late.mkv")}
	healthy.size = int64(len(read(t, healthy.path)))
	limits := mediabox.Limits{Work: 10 * time.Second}
	for _, m := range files {
		for _, backend := range backends {
			t.Run(strings.TrimSuffix(m.name, filepath.Ext(m.name))+"/"+backend.String(), func(t *testing.T) {
				t.Parallel()
				e := engine(t, backend)
				beside, stop := context.WithCancel(t.Context())
				done := make(chan int)
				once := make(chan struct{})
				go func() {
					runs := 0
					defer func() { done <- runs }()
					for beside.Err() == nil {
						if _, report, err := e.Probe(t.Context(), healthy.open(t), mediabox.ProbeOptions{}); err != nil {
							t.Errorf("the healthy file failed: %v %+v", err, report)
						}
						if runs++; runs == 1 {
							close(once)
						}
						select {
						case <-time.After(20 * time.Millisecond): // leaves the processors to the other one
						case <-beside.Done():
						}
					}
				}()
				<-once // so that both run at the same time
				start := time.Now()
				_, report, err := e.Probe(t.Context(), m.open(t), mediabox.ProbeOptions{Limits: limits, Tags: true})
				took := time.Since(start)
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

// acceptable says if a file may end a run for this reason.
func acceptable(reason mediabox.Reason) bool {
	switch reason {
	case "", mediabox.ReasonInvalid, mediabox.ReasonUnsupported, mediabox.ReasonFailed,
		mediabox.ReasonMemory, mediabox.ReasonBytes, mediabox.ReasonRequests, mediabox.ReasonOutput,
		mediabox.ReasonWork, mediabox.ReasonTime:
		return true
	case mediabox.ReasonTrap, mediabox.ReasonCrash, mediabox.ReasonProtocol, mediabox.ReasonOutside,
		mediabox.ReasonStart, mediabox.ReasonStorage, mediabox.ReasonCanceled, mediabox.ReasonClosed:
	}
	return false
}

// exceeded says if a run took more than its limits allow. A run ends a little
// after its time is over, and the machine can be busy.
func exceeded(r mediabox.Report, took time.Duration) bool {
	const late = 2 * time.Second
	return r.PeakMemory > r.Limits.Memory || r.ReadBytes > r.Limits.ReadBytes || r.Requests > r.Limits.Requests ||
		r.OutputBytes > r.Limits.Output || r.Work > r.Limits.Work+late || took > r.Limits.Total+late ||
		took-r.Storage > r.Limits.Work+late
}
