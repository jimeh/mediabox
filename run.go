package mediabox

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/jimeh/mediabox/internal/wire"
)

// run is one job. Both runners send every request of the module through it, so
// that the limits and the results are the same.
//
// The runner calls read, spend, record, warn and finish on one goroutine, which
// also owns the fields up to "peak".
type run struct {
	source Source
	limits Limits
	// ctx ends when the run ends, and never before. It has the values of the
	// caller's context.
	ctx context.Context

	records  *records
	warnings warnings
	requests int64
	bytes    int64
	output   int64
	written  int64
	code     int32
	peak     int64 // in bytes, -1 if unknown
	// buffer is what Source.ReadAt writes to. After a read that did not return,
	// it belongs to that read, and the run has ended.
	buffer []byte

	caller context.Context
	cancel context.CancelFunc

	// mu guards the fields below. Only end sets ended, reason and cause, once and
	// together, so the first reason stays. Whoever does something for the module
	// after a wait looks at ended first.
	mu         sync.Mutex
	ended      bool
	reason     Reason // empty after a good end
	detail     string
	cause      error
	started    time.Time
	waiting    *time.Duration // the one below that the run waits for, or nil
	since      time.Time
	storage    time.Duration
	writing    time.Duration
	total      time.Duration // set by end
	workTimer  *time.Timer
	totalTimer *time.Timer
	detach     func() bool
}

func newRun(caller context.Context, source Source, limits Limits, records *records, known func(string) bool) *run {
	r := &run{
		source: source, limits: limits, records: records, caller: caller,
		warnings: warnings{known: known}, peak: -1, started: time.Now(),
	}
	// The caller's context ends the run through end, so that the reason is set
	// before anything sees that ctx is done.
	r.ctx, r.cancel = context.WithCancel(context.WithoutCancel(caller))
	r.mu.Lock()
	defer r.mu.Unlock()
	r.workTimer = time.AfterFunc(limits.Work, r.workDone)
	r.totalTimer = time.AfterFunc(limits.Total, func() { r.end(ReasonTime, "", nil) })
	r.detach = context.AfterFunc(caller, r.callerDone)
	return r
}

// end ends the run for a reason, or with a good end if the reason is empty. It
// does nothing if the run has ended.
func (r *run) end(reason Reason, detail string, cause error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.endLocked(reason, detail, cause)
}

func (r *run) endLocked(reason Reason, detail string, cause error) {
	if r.ended {
		return
	}
	now := time.Now()
	if r.waiting != nil {
		*r.waiting += now.Sub(r.since)
	}
	r.total = now.Sub(r.started)
	r.ended, r.reason, r.detail, r.cause = true, reason, detail, cause
	r.workTimer.Stop()
	r.totalTimer.Stop()
	r.detach()
	r.cancel()
}

// callerDone ends the run if the caller's context has ended.
func (r *run) callerDone() {
	if err := r.caller.Err(); err != nil {
		r.end(contextReason(err), "", err)
	}
}

// contextReason returns the reason for the error of a context.
func contextReason(err error) Reason {
	if errors.Is(err, context.DeadlineExceeded) {
		return ReasonTime
	}
	return ReasonCanceled
}

// workDone is called by the timer. It does nothing if the timer fired while the
// run began to wait, because then the time is not over.
func (r *run) workDone() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.waiting == nil && r.workLeft(time.Now()) <= 0 {
		r.endLocked(ReasonWork, "", nil)
	}
}

// workLeft must not be called while the run waits.
func (r *run) workLeft(now time.Time) time.Duration {
	return r.limits.Work - (now.Sub(r.started) - r.storage - r.writing)
}

// overdue ends the run if the caller's context or a time is over, and returns the
// error of a run that has ended. The callbacks do the same, but can come late, so
// the run asks here before it goes on after a wait and before a good end.
func (r *run) overdue() error {
	r.callerDone()
	r.mu.Lock()
	now := time.Now()
	switch {
	case r.ended:
	case now.Sub(r.started) >= r.limits.Total:
		r.endLocked(ReasonTime, "", nil)
	case r.waiting == nil && r.workLeft(now) <= 0:
		r.endLocked(ReasonWork, "", nil)
	}
	r.mu.Unlock()
	return r.over()
}

// over returns the error of a run that has ended, and nil before and after a
// good end.
func (r *run) over() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ended || r.reason == "" {
		return nil
	}
	return &Error{Reason: r.reason, detail: r.detail, cause: r.cause}
}

// wait stops the clock for work while the storage or the writer does something, and
// counts the time for it.
func (r *run) wait(who *time.Duration) error {
	if err := r.overdue(); err != nil {
		return err
	}
	r.mu.Lock()
	if !r.ended {
		r.workTimer.Stop()
		r.waiting, r.since = who, time.Now()
	}
	r.mu.Unlock()
	return r.over()
}

// resume starts the clock for work again, unless the run is over by now.
func (r *run) resume() error {
	r.mu.Lock()
	if !r.ended {
		now := time.Now()
		*r.waiting += now.Sub(r.since)
		r.waiting = nil
		r.workTimer.Reset(r.workLeft(now))
	}
	r.mu.Unlock()
	return r.overdue()
}

// read returns a part of the file. The bytes are only valid until the next read.
func (r *run) read(offset int64, length uint32) ([]byte, error) {
	size := int64(length)
	switch {
	case size == 0 || size > wire.MaxRead || offset < 0 || offset > r.source.Size-size:
		r.end(ReasonOutside, "", nil)
	case r.requests >= r.limits.Requests:
		r.end(ReasonRequests, "", nil)
	case size > r.limits.ReadBytes-r.bytes:
		r.end(ReasonBytes, "", nil)
	}
	if err := r.wait(&r.storage); err != nil {
		return nil, err
	}
	r.requests++
	r.bytes += size
	if int64(cap(r.buffer)) < size {
		r.buffer = make([]byte, size)
	}
	buffer := r.buffer[:size:size]

	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := r.source.ReadAt(r.ctx, buffer, offset)
		done <- result{n, err}
	}()
	var got result
	select {
	case got = <-done:
	case <-r.ctx.Done():
	}
	if err := r.resume(); err != nil {
		return nil, err
	}

	if got.n == len(buffer) && (got.err == nil || errors.Is(got.err, io.EOF)) {
		return buffer, nil
	}
	switch {
	case got.n < 0 || got.n > len(buffer):
		r.end(ReasonStorage, "it returned an impossible count", got.err)
	case got.err == nil || errors.Is(got.err, io.EOF):
		r.end(ReasonStorage, "it is shorter than its size", io.ErrUnexpectedEOF)
	default:
		r.end(ReasonStorage, "", got.err)
	}
	return nil, r.over()
}

// write hands bytes to the caller's writer, which gets one part after another. If the
// run ends before the writer returns, the bytes belong to the writer from then on.
func (r *run) write(data []byte) error {
	if len(data) == 0 {
		return r.over()
	}
	if err := r.wait(&r.writing); err != nil {
		return err
	}
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := r.records.writer.Write(data)
		done <- result{n, err}
	}()
	var got result
	select {
	case got = <-done:
	case <-r.ctx.Done():
	}
	r.written += int64(min(max(got.n, 0), len(data)))
	if err := r.resume(); err != nil {
		return err
	}
	switch {
	case got.n < 0 || got.n > len(data):
		r.end(ReasonWriter, "it returned an impossible count", got.err)
	case got.err != nil:
		r.end(ReasonWriter, "", got.err)
	case got.n < len(data):
		r.end(ReasonWriter, "it took too little", io.ErrShortWrite)
	}
	return r.over()
}

// spend counts a frame with this payload as output. It is called before anything
// is allocated for the payload.
func (r *run) spend(size int) error {
	cost := int64(wire.HeaderSize + size)
	if cost > r.limits.Output-r.output {
		r.end(ReasonOutput, "", nil)
	}
	if err := r.over(); err != nil {
		return err
	}
	r.output += cost
	return nil
}

// record takes a record after spend.
func (r *run) record(kind wire.RecordKind, data []byte) error {
	if err := r.records.add(kind, data); err != nil {
		r.end(ReasonProtocol, err.Error(), nil)
		return r.over()
	}
	return r.write(r.records.checked())
}

// outcome is what a runner knows after the module returned.
type outcome struct {
	code    int32
	trapped bool
	// refused says that the module wanted more memory than its limit.
	refused bool
}

// finish ends the run after the module returned, unless it has ended before.
func (r *run) finish(o outcome) {
	if r.overdue() != nil {
		return
	}
	switch {
	case o.trapped && o.refused:
		r.end(ReasonMemory, "", nil)
	case o.trapped:
		r.end(ReasonTrap, "", nil)
	case o.code > 0:
		r.end(ReasonProtocol, "the module returned a code that is not an error", nil)
	case o.code < 0:
		r.code = o.code
		r.end(codeReason(o.code), "", nil)
	default:
		if err := r.records.complete(); err != nil {
			r.end(ReasonProtocol, err.Error(), nil)
		}
		r.end("", "", nil)
	}
}

// fill writes what the run knows into a report. The runner must have returned.
func (r *run) fill(report *Report) {
	r.mu.Lock()
	defer r.mu.Unlock()
	report.Reason = r.reason
	report.FFmpegCode = r.code
	report.Limits = r.limits
	report.Requests = r.requests
	report.ReadBytes = r.bytes
	report.OutputBytes = r.output
	report.Total = r.total
	report.Work = r.total - r.storage - r.writing
	report.Storage = r.storage
	report.Writing = r.writing
	report.WrittenBytes = r.written
	report.PeakMemory = r.peak
	report.Warnings = r.warnings.list
	report.DroppedWarnings = r.warnings.dropped
}
