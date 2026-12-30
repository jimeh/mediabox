package mediabox

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"sync"

	"github.com/jimeh/mediabox/internal/native"
	"github.com/jimeh/mediabox/internal/wire"
)

// process is a started native program. Read and Write are its output and input.
type process interface {
	io.ReadWriter
	// Kill ends it at any time, and every Read and Write.
	Kill()
	// Wait returns the exit code, after the last Read.
	Wait() int
}

// nativeRunner starts a process for each run.
type nativeRunner struct {
	start func(context.Context) (process, error)
	free  func() error
	// module is the checksum that the program has to name, or nil for any.
	module *[sha256.Size]byte
}

func (n *nativeRunner) close() error { return n.free() }

// newNative prepares the native program and starts it once.
func newNative(ctx context.Context, config Config, files builtFiles) (ready, error) {
	if config.Program != "" {
		program, err := native.FromPath(config.Program)
		if err != nil {
			return ready{}, &Error{Reason: ReasonStart, detail: "the path of the program is not valid", cause: err}
		}
		return startNative(ctx, program, nil, nil)
	}

	data, err := files.program.Load()
	if err != nil {
		return ready{}, loadError(err)
	}
	module, err := files.module.Sum()
	if err != nil {
		return ready{}, loadError(err)
	}
	known := knownText(files.module)
	// There are two ways to start it, and only Linux has the first.
	var inMemory error
	if program, err := native.FromMemory(data); err != nil {
		inMemory = err
	} else if got, err := startNative(ctx, program, &module, known); err == nil || !unavailable(err) {
		return got, err
	} else {
		inMemory = err
	}
	sum, err := files.program.Sum()
	if err != nil {
		return ready{}, loadError(err)
	}
	program, err := native.FromFile(config.ProgramDir, sum, files.program.Load)
	if err != nil {
		return ready{}, &Error{
			Reason: ReasonStart, detail: "the native program cannot be unpacked", cause: errors.Join(inMemory, err),
		}
	}
	return startNative(ctx, program, &module, known)
}

// knownText returns a function that says if a text is part of the module. It
// unpacks the module when it is first needed.
func knownText(module builtFile) func(string) bool {
	load := sync.OnceValue(func() []byte {
		data, err := module.Load()
		if err != nil {
			return nil
		}
		return data
	})
	return func(text string) bool { return bytes.Contains(load(), []byte(text)) }
}

// startNative starts the program once without a job. It closes the program if
// that fails.
func startNative(
	ctx context.Context, program *native.Program, module *[sha256.Size]byte, known func(string) bool,
) (ready, error) {
	runner := &nativeRunner{
		start: func(ctx context.Context) (process, error) {
			p, err := program.Start(ctx)
			if err != nil {
				return nil, err
			}
			return p, nil
		},
		free:   program.Close,
		module: module,
	}
	got, err := runner.check(ctx, known)
	if err != nil {
		// The program did not run, so what is left of it does not matter more
		// than why.
		_ = program.Close()
	}
	return got, err
}

func (n *nativeRunner) check(ctx context.Context, known func(string) bool) (ready, error) {
	r := newRun(ctx, Source{}, DefaultLimits(), newRecords(wire.JobCheck, false), nil)
	r.callerDone()
	hello := n.talk(r, wire.Start{Version: wire.Version, MaxPages: wire.MaxPages})
	if err := r.over(); err != nil {
		return ready{}, err
	}
	return ready{
		runner: n, backend: Native, version: newVersion(hello.FFmpeg, hello.Module), pages: hello.InitialPages, known: known,
	}, nil
}

func (n *nativeRunner) do(r *run, start wire.Start) { n.talk(r, start) }

// talk starts a process, does the job and ends the run. The process has ended
// when it returns.
func (n *nativeRunner) talk(r *run, start wire.Start) wire.Hello {
	if r.over() != nil {
		return wire.Hello{}
	}
	p, err := n.start(r.ctx)
	if err != nil {
		r.end(ReasonStart, "the native program cannot be started", err)
		return wire.Hello{}
	}
	stop := context.AfterFunc(r.ctx, p.Kill)
	c := conversation{r: r, in: bufio.NewReaderSize(p, 64<<10), out: p, start: start, module: n.module}
	end, broken := c.run()
	if broken {
		// Whatever was wrong ended the run, and with it the process, unless the
		// process ended first.
		code := p.Wait()
		if code == 0 {
			r.end(ReasonProtocol, "the native program ended without a result", nil)
		}
		r.end(ReasonCrash, "", nil)
		return c.hello
	}
	code := p.Wait()
	stop()
	if code != 0 {
		r.end(ReasonCrash, "", nil)
	}
	r.peak = int64(end.PeakPages) * wire.PageSize
	r.finish(outcome{code: end.Code, trapped: end.Trap != wire.TrapNone, refused: end.GrowthRefused})
	return c.hello
}

// conversation is the exchange of frames with one process.
type conversation struct {
	r      *run
	in     io.Reader
	out    io.Writer
	start  wire.Start
	module *[sha256.Size]byte
	hello  wire.Hello
	buffer []byte // for the payload of the last frame
}

// run returns the last frame. It returns true if there was none that counts,
// because the run has ended or the process has closed a pipe.
func (c *conversation) run() (wire.End, bool) {
	if wire.WriteFrame(c.out, wire.KindStart, c.start.Encode()) != nil || !c.greet() {
		return wire.End{}, true
	}
	for {
		header, ok := c.header()
		if !ok {
			return wire.End{}, true
		}
		if header.Kind != wire.KindEnd && c.start.Job == wire.JobCheck {
			return wire.End{}, c.refuse("it worked without a job")
		}
		if header.Kind == wire.KindRecord || header.Kind == wire.KindWarn {
			if c.r.spend(header.Size) != nil {
				return wire.End{}, true
			}
		}
		payload, ok := c.payload(header.Size)
		if !ok {
			return wire.End{}, true
		}
		switch header.Kind {
		case wire.KindRecord:
			ok = c.r.record(wire.RecordKind(payload[0]), payload[1:]) == nil
		case wire.KindWarn:
			c.r.warnings.add(uint32(payload[0]), payload[1:])
		case wire.KindRead:
			ok = c.answer(payload)
		case wire.KindEnd:
			return c.end(payload)
		case wire.KindStart, wire.KindData, wire.KindHello:
			ok = !c.refuse("a frame in the wrong order")
		}
		if !ok {
			return wire.End{}, true
		}
	}
}

// refuse ends the run because of what the process sent, and returns true.
func (c *conversation) refuse(detail string) bool {
	c.r.end(ReasonProtocol, detail, nil)
	return true
}

func (c *conversation) header() (wire.Header, bool) {
	header, err := wire.ReadHeader(c.in)
	if errors.Is(err, wire.ErrInvalid) {
		c.refuse("a frame that is not valid")
	}
	return header, err == nil && c.r.over() == nil
}

// payload reads the rest of a frame, whose size was checked.
func (c *conversation) payload(size int) ([]byte, bool) {
	if cap(c.buffer) < size {
		c.buffer = make([]byte, size)
	}
	b := c.buffer[:size]
	_, err := io.ReadFull(c.in, b)
	return b, err == nil
}

// greet reads the hello, and says if the program is the right one and ready.
func (c *conversation) greet() bool {
	header, ok := c.header()
	if !ok {
		return false
	}
	if header.Kind != wire.KindHello {
		return !c.refuse("the first frame is not a hello")
	}
	payload, ok := c.payload(header.Size)
	if !ok {
		return false
	}
	hello, err := wire.DecodeHello(payload)
	switch {
	case err != nil:
		return !c.refuse("a hello that is not valid")
	case hello.Version != wire.Version:
		return !c.refuse("the native program has another version of the protocol")
	case c.module != nil && hello.Module != *c.module:
		return !c.refuse("the native program was made from another module")
	}
	switch hello.Status {
	case wire.StatusReady:
		c.hello = hello
		return true
	case wire.StatusNoAddressSpace:
		c.r.end(ReasonStart, "the system does not give the native program enough address space", nil)
	case wire.StatusLimitTooLow, wire.StatusOther:
		c.r.end(ReasonStart, "the native program is not ready", nil)
	}
	return false
}

func (c *conversation) answer(payload []byte) bool {
	want, err := wire.DecodeRead(payload)
	if err != nil {
		return !c.refuse("a request that is not valid")
	}
	data, err := c.r.read(want.Offset, want.Length)
	return err == nil && wire.WriteFrame(c.out, wire.KindData, data) == nil
}

// end reads the last frame and checks that nothing comes after it.
func (c *conversation) end(payload []byte) (wire.End, bool) {
	end, err := wire.DecodeEnd(payload)
	if err != nil {
		return end, c.refuse("an end that is not valid")
	}
	if end.PeakPages > c.start.MaxPages {
		return end, c.refuse("it used more memory than its limit")
	}
	_, err = io.ReadFull(c.in, make([]byte, 1))
	if err == nil {
		return end, c.refuse("a frame after the last one")
	}
	return end, !errors.Is(err, io.EOF)
}
