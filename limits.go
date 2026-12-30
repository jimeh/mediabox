package mediabox

import (
	"cmp"
	"errors"
	"time"

	"github.com/jimeh/mediabox/internal/wire"
)

// Limits end a run that needs more than the caller wants to give. A field that
// is zero has the value of DefaultLimits. There is no way to turn a limit off.
type Limits struct {
	// Memory is the memory of the module, in bytes. It is rounded down to 64 KiB
	// and can be at most 1 GiB. The runner itself needs some more. With Wazero, a
	// run can take up to twice this and about 160 MiB from the caller's process,
	// see Engine. With Native, nothing of it is in the caller's process.
	Memory int64
	// ReadBytes is how much is read from the file. Bytes that are read twice
	// count twice.
	ReadBytes int64
	// Requests is how often Source.ReadAt is called.
	Requests int64
	// Output is the size of everything that the module returns, in the form that
	// it returns it, with its warnings.
	Output int64
	// Work is the time without waiting for Source.ReadAt.
	Work time.Duration
	// Total is the whole time.
	Total time.Duration
}

// DefaultLimits returns limits that are enough to probe nearly every file:
// 256 MiB of memory, 64 MiB in 1,000 requests, 8 MiB of output, 30 seconds of
// work and 5 minutes in all.
func DefaultLimits() Limits {
	return Limits{
		Memory:    256 << 20,
		ReadBytes: 64 << 20,
		Requests:  1000,
		Output:    8 << 20,
		Work:      30 * time.Second,
		Total:     5 * time.Minute,
	}
}

// complete fills in the defaults, and refuses limits that no run can have.
// pages is the memory that the module starts with.
func (l Limits) complete(pages uint32) (Limits, error) {
	if min(l.Memory, l.ReadBytes, l.Requests, l.Output, int64(l.Work), int64(l.Total)) < 0 {
		return l, errors.New("mediabox: a limit is negative")
	}
	d := DefaultLimits()
	l = Limits{
		Memory:    cmp.Or(l.Memory, d.Memory),
		ReadBytes: cmp.Or(l.ReadBytes, d.ReadBytes),
		Requests:  cmp.Or(l.Requests, d.Requests),
		Output:    cmp.Or(l.Output, d.Output),
		Work:      cmp.Or(l.Work, d.Work),
		Total:     cmp.Or(l.Total, d.Total),
	}
	if l.Memory > wire.MaxPages*wire.PageSize {
		return l, errors.New("mediabox: the memory limit is above 1 GiB")
	}
	if l.Memory/wire.PageSize < int64(pages) {
		return l, errors.New("mediabox: the memory limit is below what the module starts with")
	}
	return l, nil
}
